package config

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/lidessen/crabbro/internal/configstage"
	"github.com/lidessen/crabbro/internal/gateway/clientid"
	"github.com/lidessen/crabbro/internal/gateway/provider"
	"github.com/lidessen/crabbro/internal/shared"
)

// Store manages ~/.crabbro/gateway/{models.yaml,{plans,routes}/*.yaml} and publishes
// immutable snapshots atomically.
type Store struct {
	RootDir  string
	Registry *provider.Registry
	OnChange func(*Snapshot)

	mu                sync.Mutex
	gen               uint64
	lastValidCatalog  *ModelCatalog
	lastValidPlans    map[string]*Plan
	lastValidRoutes   map[string]*Route
	lastValidPolicies *PolicySet
	lastValidClients  *clientid.Resolver
	snap              atomic.Pointer[Snapshot]
}

// Open opens or initializes a gateway config Store at rootDir (~/.crabbro/gateway)
// using provider.DefaultRegistry.
func Open(rootDir string) *Store {
	return OpenWithRegistry(rootDir, provider.DefaultRegistry)
}

// OpenWithRegistry opens or initializes a gateway config Store at rootDir using reg
// (defaulting to provider.DefaultRegistry when nil).
func OpenWithRegistry(rootDir string, reg *provider.Registry) *Store {
	if reg == nil {
		reg = provider.DefaultRegistry
	}
	s := &Store{
		RootDir:         rootDir,
		Registry:        reg,
		lastValidPlans:  map[string]*Plan{},
		lastValidRoutes: map[string]*Route{},
	}
	empty := &Snapshot{
		Plans:    map[string]*Plan{},
		AllPlans: map[string]*Plan{},
		Policies: emptyPolicySet(),
	}
	s.snap.Store(empty)
	_, _ = s.Reload()
	return s
}

func (s *Store) registry() *provider.Registry {
	if s != nil && s.Registry != nil {
		return s.Registry
	}
	return provider.DefaultRegistry
}

// Snapshot returns the current immutable configuration snapshot without locking.
func (s *Store) Snapshot() *Snapshot {
	if s == nil {
		return &Snapshot{Plans: map[string]*Plan{}, AllPlans: map[string]*Plan{}, Policies: emptyPolicySet()}
	}
	if cur := s.snap.Load(); cur != nil {
		return cur
	}
	return &Snapshot{Plans: map[string]*Plan{}, AllPlans: map[string]*Plan{}, Policies: emptyPolicySet()}
}

func (s *Store) dirForKind(kind string) (string, error) {
	if s == nil || strings.TrimSpace(s.RootDir) == "" {
		return "", fmt.Errorf("gateway config directory is not configured")
	}
	switch kind {
	case KindPlan:
		return filepath.Join(s.RootDir, "plans"), nil
	case KindRoute:
		return filepath.Join(s.RootDir, "routes"), nil
	case KindPolicy:
		return s.RootDir, nil
	default:
		return "", fmt.Errorf("unknown gateway config kind %q", kind)
	}
}

// Status reports live files, drafts, and per-file diagnostics for plans and routes.
func (s *Store) Status() ([]FileStatus, bool, error) {
	if s == nil || s.RootDir == "" {
		return nil, true, nil
	}
	s.mu.Lock()
	snap := s.Snapshot()
	s.mu.Unlock()

	var out []FileStatus
	complete := true

	for _, kind := range []string{KindPlan, KindRoute} {
		dir, _ := s.dirForKind(kind)
		entries, err := os.ReadDir(dir)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return out, false, err
		}
		byID := map[string]*FileStatus{}
		ensure := func(id string) *FileStatus {
			if st, ok := byID[id]; ok {
				return st
			}
			st := &FileStatus{Kind: kind, ID: id}
			byID[id] = st
			return st
		}
		for _, ent := range entries {
			name := ent.Name()
			if ent.IsDir() || strings.HasPrefix(name, ".") {
				continue
			}
			info, err := os.Lstat(filepath.Join(dir, name))
			if err != nil {
				continue
			}
			if info.Mode()&os.ModeSymlink != 0 {
				complete = false
				st := ensure(name)
				st.Diagnostics = append(st.Diagnostics, shared.Diagnostic{File: name, Path: "$", Message: "symlink"})
				continue
			}
			switch {
			case strings.HasSuffix(name, ".yaml.draft"):
				id := strings.TrimSuffix(name, ".yaml.draft")
				st := ensure(id)
				st.Draft = true
				diags := s.ValidateFile(kind, id)
				st.Diagnostics = append(st.Diagnostics, diags...)
			case strings.HasSuffix(name, ".yaml"):
				id := strings.TrimSuffix(name, ".yaml")
				st := ensure(id)
				st.Live = true
				b, err := os.ReadFile(filepath.Join(dir, name))
				if err != nil {
					complete = false
					st.Diagnostics = append(st.Diagnostics, shared.Diagnostic{File: name, Path: "$", Message: "unreadable"})
					continue
				}
				if kind == KindPlan {
					p, diags := ValidatePlanBytesWithCatalog(name, id, b, s.registry(), snap.ModelsCatalog)
					if len(diags) > 0 {
						complete = false
						st.Diagnostics = append(st.Diagnostics, diags...)
					} else {
						st.Enabled = p.IsEnabled()
					}
				} else {
					r, diags := ValidateRouteBytes(name, id, b)
					if r == nil {
						complete = false
						st.Diagnostics = append(st.Diagnostics, diags...)
					} else {
						st.Enabled = r.IsEnabled()
						st.Diagnostics = append(st.Diagnostics, diags...)
					}
				}
			}
		}
		// Attach cross-file diagnostics for live files from current snapshot.
		for _, d := range snap.Diagnostics {
			id := strings.TrimSuffix(d.File, ".yaml")
			if st, ok := byID[id]; ok && st.Live {
				st.Diagnostics = append(st.Diagnostics, d)
			}
		}
		ids := make([]string, 0, len(byID))
		for id := range byID {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			out = append(out, *byID[id])
		}
	}
	if st, ok, completeOK := s.policyStatus(snap); ok {
		if !completeOK {
			complete = false
		}
		out = append(out, *st)
	}
	return out, complete && !HasBlockingDiagnostic(snap.Diagnostics), nil
}

func (s *Store) policyStatus(snap *Snapshot) (*FileStatus, bool, bool) {
	dir := s.RootDir
	livePath := filepath.Join(dir, PoliciesFile)
	draftPath := livePath + ".draft"
	_, liveErr := os.Lstat(livePath)
	_, draftErr := os.Lstat(draftPath)
	live := liveErr == nil
	draft := draftErr == nil
	if !live && !draft {
		return nil, false, true
	}
	st := &FileStatus{Kind: KindPolicy, ID: PoliciesID, Live: live, Draft: draft}
	ok := true
	for _, item := range []struct {
		path   string
		isLive bool
	}{{draftPath, false}, {livePath, true}} {
		if _, err := os.Lstat(item.path); err != nil {
			continue
		}
		info, err := os.Lstat(item.path)
		if err != nil {
			continue
		}
		if info.Mode()&os.ModeSymlink != 0 {
			ok = false
			st.Diagnostics = append(st.Diagnostics, shared.Diagnostic{File: filepath.Base(item.path), Path: "$", Message: "symlink"})
			continue
		}
		data, err := os.ReadFile(item.path)
		if err != nil {
			ok = false
			st.Diagnostics = append(st.Diagnostics, shared.Diagnostic{File: filepath.Base(item.path), Path: "$", Message: "unreadable"})
			continue
		}
		set, diags := ValidatePoliciesBytes(filepath.Base(item.path), data)
		if len(diags) > 0 {
			ok = false
			st.Diagnostics = append(st.Diagnostics, diags...)
			continue
		}
		if item.isLive {
			st.Enabled = len(set.Enabled()) > 0
		}
	}
	for _, d := range snap.Diagnostics {
		if d.File == PoliciesFile && live {
			st.Diagnostics = append(st.Diagnostics, d)
		}
	}
	return st, true, ok
}

// Reload reads optional models.yaml, scans plans/ and routes/, validates each
// file + cross-file links, preserves last-known-good definitions on broken edits,
// and publishes a new Snapshot atomically when valid.
func (s *Store) Reload() ([]shared.Diagnostic, bool) {
	if s == nil || s.RootDir == "" {
		return nil, true
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	var diags []shared.Diagnostic
	complete := true

	nextCatalog, cDiags, cOK := LoadModelCatalog(s.RootDir)
	diags = append(diags, cDiags...)
	if !cOK {
		complete = false
		nextCatalog = s.lastValidCatalog
	}

	nextPlans, planBroken, pDiags, pOK := s.loadPlansLocked(nextCatalog)
	diags = append(diags, pDiags...)
	if !pOK {
		complete = false
	}
	// Keep last-known-good plan for files that still exist on disk but failed edit.
	for _, id := range planBroken {
		if prev, ok := s.lastValidPlans[id]; ok {
			nextPlans[id] = prev
		}
	}

	nextRoutes, routeBroken, rDiags, rOK := s.loadRoutesLocked()
	diags = append(diags, rDiags...)
	if !rOK {
		complete = false
	}
	for _, id := range routeBroken {
		if prev, ok := s.lastValidRoutes[id]; ok {
			nextRoutes[id] = prev
		}
	}

	nextPolicies, polDiags, polOK := LoadPoliciesFile(s.RootDir)
	diags = append(diags, polDiags...)
	if !polOK {
		complete = false
		if s.lastValidPolicies != nil {
			nextPolicies = s.lastValidPolicies
		} else {
			nextPolicies = emptyPolicySet()
		}
	}

	nextClients, clDiags, clOK := clientid.LoadFile(s.RootDir)
	diags = append(diags, clDiags...)
	if !clOK {
		complete = false
		if s.lastValidClients != nil {
			nextClients = s.lastValidClients
		} else {
			nextClients = clientid.DefaultResolver()
		}
	}

	crossDiags := ValidateCrossFile(nextPlans, nextRoutes)
	if len(crossDiags) > 0 {
		diags = append(diags, crossDiags...)
		if HasBlockingDiagnostic(crossDiags) {
			complete = false
			// Keep previous active routing snapshot when cross-file validation fails,
			// while exposing the new diagnostics via Snapshot.Diagnostics.
			prev := s.Snapshot()
			if prev.Generation > 0 {
				cp := *prev
				cp.Diagnostics = append([]shared.Diagnostic(nil), diags...)
				s.snap.Store(&cp)
				return diags, false
			}
		}
	}

	s.lastValidCatalog = nextCatalog
	s.lastValidPlans = nextPlans
	s.lastValidRoutes = nextRoutes
	s.lastValidPolicies = nextPolicies
	s.lastValidClients = nextClients
	s.gen++

	enabledPlans := make(map[string]*Plan, len(nextPlans))
	allPlans := make(map[string]*Plan, len(nextPlans))
	for id, p := range nextPlans {
		allPlans[id] = p
		if p.IsEnabled() {
			enabledPlans[id] = p
		}
	}

	allRoutes := make([]*Route, 0, len(nextRoutes))
	enabledRoutes := make([]*Route, 0, len(nextRoutes))
	for _, r := range nextRoutes {
		allRoutes = append(allRoutes, r)
		if r.IsEnabled() {
			enabledRoutes = append(enabledRoutes, r)
		}
	}
	sortRoutes(allRoutes)
	sortRoutes(enabledRoutes)

	s.warnContextWindowFallbacks(nextPlans, nextCatalog)
	snap := &Snapshot{
		Generation:    s.gen,
		Plans:         enabledPlans,
		AllPlans:      allPlans,
		Routes:        enabledRoutes,
		AllRoutes:     allRoutes,
		ModelsCatalog: nextCatalog,
		Policies:      nextPolicies,
		Clients:       nextClients,
		Diagnostics:   append([]shared.Diagnostic(nil), diags...),
	}
	s.snap.Store(snap)
	if s.OnChange != nil {
		s.OnChange(snap)
	}
	return diags, complete
}

func (s *Store) warnContextWindowFallbacks(plans map[string]*Plan, catalog *ModelCatalog) {
	for _, id := range sortedKeys(plans) {
		p := plans[id]
		if p == nil || !p.IsEnabled() {
			continue
		}
		for _, modelID := range sortedKeys(p.Models) {
			ms := p.Models[modelID]
			if ms == nil || !ms.contextWindowFallback {
				continue
			}
			registered := false
			if catalog != nil {
				defFamily, defExact, prov := catalog.lookup(p.Provider, modelID)
				registered = defFamily != nil || defExact != nil || prov != nil
			}
			if registered {
				log.Printf("gateway config warning: model %q on enabled plan %q has no contextWindow metadata in %s; falling back to default contextWindow %d (set contextWindow under models.yaml or in the plan model to avoid misrouting long-context requests)", modelID, p.ID, ModelsCatalogFile, provider.DefaultModelContextWindow)
				continue
			}
			log.Printf("gateway config warning: model %q on enabled plan %q is not registered in %s; falling back to default contextWindow %d (add contextWindow metadata under models.yaml or in the plan model to avoid misrouting long-context requests)", modelID, p.ID, ModelsCatalogFile, provider.DefaultModelContextWindow)
		}
	}
}

func (s *Store) loadPlansLocked(catalog *ModelCatalog) (plans map[string]*Plan, broken []string, diags []shared.Diagnostic, complete bool) {
	plans = map[string]*Plan{}
	complete = true
	dir, _ := s.dirForKind(KindPlan)
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return plans, nil, nil, true
		}
		return plans, nil, []shared.Diagnostic{{Path: "$", Message: "plans directory unreadable"}}, false
	}
	count := 0
	for _, ent := range entries {
		name := ent.Name()
		if ent.IsDir() || strings.HasPrefix(name, ".") || !strings.HasSuffix(name, ".yaml") {
			continue
		}
		id := strings.TrimSuffix(name, ".yaml")
		full := filepath.Join(dir, name)
		fi, err := os.Lstat(full)
		if err != nil || fi.Mode()&os.ModeSymlink != 0 {
			complete = false
			diags = append(diags, shared.Diagnostic{File: name, Path: "$", Message: "symlink"})
			broken = append(broken, id)
			continue
		}
		if count >= MaxPlans {
			complete = false
			diags = append(diags, shared.Diagnostic{File: name, Path: "$", Message: "plans directory exceeds limit"})
			broken = append(broken, id)
			continue
		}
		b, err := os.ReadFile(full)
		if err != nil {
			complete = false
			diags = append(diags, shared.Diagnostic{File: name, Path: "$", Message: "unreadable"})
			broken = append(broken, id)
			continue
		}
		p, pDiags := ValidatePlanBytesWithCatalog(name, id, b, s.registry(), catalog)
		if len(pDiags) > 0 {
			complete = false
			diags = append(diags, pDiags...)
			broken = append(broken, id)
			continue
		}
		count++
		plans[id] = p
	}
	return plans, broken, diags, complete
}

func (s *Store) loadRoutesLocked() (routes map[string]*Route, broken []string, diags []shared.Diagnostic, complete bool) {
	routes = map[string]*Route{}
	complete = true
	dir, _ := s.dirForKind(KindRoute)
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return routes, nil, nil, true
		}
		return routes, nil, []shared.Diagnostic{{Path: "$", Message: "routes directory unreadable"}}, false
	}
	count := 0
	for _, ent := range entries {
		name := ent.Name()
		if ent.IsDir() || strings.HasPrefix(name, ".") || !strings.HasSuffix(name, ".yaml") {
			continue
		}
		id := strings.TrimSuffix(name, ".yaml")
		full := filepath.Join(dir, name)
		fi, err := os.Lstat(full)
		if err != nil || fi.Mode()&os.ModeSymlink != 0 {
			complete = false
			diags = append(diags, shared.Diagnostic{File: name, Path: "$", Message: "symlink"})
			broken = append(broken, id)
			continue
		}
		if count >= MaxRoutes {
			complete = false
			diags = append(diags, shared.Diagnostic{File: name, Path: "$", Message: "routes directory exceeds limit"})
			broken = append(broken, id)
			continue
		}
		b, err := os.ReadFile(full)
		if err != nil {
			complete = false
			diags = append(diags, shared.Diagnostic{File: name, Path: "$", Message: "unreadable"})
			broken = append(broken, id)
			continue
		}
		r, rDiags := ValidateRouteBytes(name, id, b)
		if r == nil {
			complete = false
			diags = append(diags, rDiags...)
			broken = append(broken, id)
			continue
		}
		diags = append(diags, rDiags...)
		count++
		routes[id] = r
	}
	return routes, broken, diags, complete
}

// Draft writes a staged .yaml.draft file without affecting the live Snapshot.
func (s *Store) Draft(kind, id string, body []byte) error {
	if kind == KindPolicy && id != PoliciesID {
		return fmt.Errorf("policy config id must be %q", PoliciesID)
	}
	if !idPattern.MatchString(id) {
		return fmt.Errorf("invalid id %q", id)
	}
	if int64(len(body)) > MaxFileBytes {
		return fmt.Errorf("file exceeds 256 KiB")
	}
	dir, err := s.dirForKind(kind)
	if err != nil {
		return err
	}
	return configstage.WriteDraft(dir, id, body)
}

// ValidateFile checks the draft if present, otherwise the live file, including cross-file checks.
func (s *Store) ValidateFile(kind, id string) []shared.Diagnostic {
	if kind == KindPolicy && id != PoliciesID {
		return []shared.Diagnostic{{Path: "$.id", Message: fmt.Sprintf("policy config id must be %q", PoliciesID)}}
	}
	if !idPattern.MatchString(id) {
		return []shared.Diagnostic{{Path: "$.id", Message: "invalid id"}}
	}
	dir, err := s.dirForKind(kind)
	if err != nil {
		return []shared.Diagnostic{{Path: "$", Message: err.Error()}}
	}
	path, b, err := configstage.ReadDraftOrLive(dir, id)
	if err != nil {
		return []shared.Diagnostic{{File: filepath.Base(path), Path: "$", Message: "unreadable"}}
	}
	return s.validateBytes(kind, id, filepath.Base(path), b)
}

func (s *Store) validateBytes(kind, id, name string, b []byte) []shared.Diagnostic {
	snap := s.Snapshot()
	plansCopy := make(map[string]*Plan, len(snap.AllPlans)+1)
	for k, v := range snap.AllPlans {
		plansCopy[k] = v
	}
	routesCopy := make(map[string]*Route, len(snap.AllRoutes)+1)
	for _, r := range snap.AllRoutes {
		routesCopy[r.ID] = r
	}

	switch kind {
	case KindPlan:
		p, diags := ValidatePlanBytesWithCatalog(name, id, b, s.registry(), snap.ModelsCatalog)
		if len(diags) > 0 {
			return diags
		}
		plansCopy[id] = p
		return filterDiagsByFile(ValidateCrossFile(plansCopy, routesCopy), "")
	case KindRoute:
		r, diags := ValidateRouteBytes(name, id, b)
		if r == nil {
			return diags
		}
		routesCopy[id] = r
		return append(diags, filterDiagsByFile(ValidateCrossFile(plansCopy, routesCopy), id+".yaml")...)
	case KindPolicy:
		if id != PoliciesID {
			return []shared.Diagnostic{{File: name, Path: "$.id", Message: fmt.Sprintf("policy config id must be %q", PoliciesID)}}
		}
		_, diags := ValidatePoliciesBytes(name, b)
		return diags
	default:
		return []shared.Diagnostic{{Path: "$", Message: "unknown config kind"}}
	}
}

func filterDiagsByFile(diags []shared.Diagnostic, file string) []shared.Diagnostic {
	if file == "" {
		return diags
	}
	var out []shared.Diagnostic
	for _, d := range diags {
		if d.File == file {
			out = append(out, d)
		}
	}
	return out
}

// Commit validates the draft, promotes it atomically over the live file, and reloads Snapshot.
func (s *Store) Commit(kind, id string) error {
	if kind == KindPolicy && id != PoliciesID {
		return fmt.Errorf("policy config id must be %q", PoliciesID)
	}
	if !idPattern.MatchString(id) {
		return fmt.Errorf("invalid id %q", id)
	}
	dir, err := s.dirForKind(kind)
	if err != nil {
		return err
	}
	err = configstage.CommitFile(dir, id, func(name string, body []byte) error {
		for _, d := range s.validateBytes(kind, id, name, body) {
			if !IsWarningDiagnostic(d) {
				return fmt.Errorf("%s: %s", d.Path, d.Message)
			}
		}
		return nil
	})
	if e, ok := err.(*os.PathError); ok && e.Path == filepath.Join(dir, id+".yaml.draft") {
		if e.Op == "open" {
			return fmt.Errorf("no draft for %q", id)
		}
		if e.Op == "remove" {
			err = nil
		}
	}
	if err != nil {
		return err
	}
	s.Reload()
	return nil
}

// Discard removes a staged draft without altering live config.
func (s *Store) Discard(kind, id string) error {
	if kind == KindPolicy && id != PoliciesID {
		return fmt.Errorf("policy config id must be %q", PoliciesID)
	}
	if !idPattern.MatchString(id) {
		return fmt.Errorf("invalid id %q", id)
	}
	dir, err := s.dirForKind(kind)
	if err != nil {
		return err
	}
	return configstage.DiscardDraft(dir, id)
}

// SetSnapshot directly installs an in-memory snapshot (useful in unit tests).
func (s *Store) SetSnapshot(snap *Snapshot) {
	if s == nil || snap == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.gen++
	snap.Generation = s.gen
	s.snap.Store(snap)
	if s.OnChange != nil {
		s.OnChange(snap)
	}
}

func sortRoutes(routes []*Route) {
	sort.Slice(routes, func(i, j int) bool {
		if routes[i].Priority != routes[j].Priority {
			return routes[i].Priority < routes[j].Priority
		}
		return routes[i].ID < routes[j].ID
	})
}
