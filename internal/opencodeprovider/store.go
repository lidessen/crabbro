package opencodeprovider

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/lidessen/crabbro/internal/gateway/provider"
	"github.com/lidessen/crabbro/internal/secret"
)

const loginSessionInfoTTL = 10 * time.Minute

type accountKey struct {
	PackageID     string
	ProviderID    string
	PlanID        string
	CredentialRef string
}

type eligibilityEntry struct {
	list      []string
	fetchedAt time.Time
}

type eligibilityCall struct {
	done    chan struct{}
	gen     uint64
	provGen uint64
	list    []string
	err     error
}

type loginSessionInfo struct {
	PackageID  string
	ProviderID string
	StartedAt  time.Time
	host       *bunHost
	timer      *time.Timer
	completing bool
}

// Manager installs explicitly trusted OpenCode v1 provider packages, brokers
// credentials through internal/secret, and drives the isolated Bun host.
type Manager struct {
	Dir       string
	Secrets   *secret.Store
	ensureBun BunEnsurer

	mu             sync.Mutex
	state          diskState
	reg            *provider.Registry
	onProviderSync func()
	host           *bunHost
	handles        map[accountKey]string
	handleKeys     map[string]accountKey
	credOwners     map[string]accountOwner
	closed         bool

	pkgMuLock sync.Mutex
	pkgLocks  map[string]*sync.Mutex

	loginMu       sync.Mutex
	loginSessions map[string]*loginSessionInfo

	eligMu      sync.Mutex
	elig        map[string]eligibilityEntry
	eligGen     map[string]uint64
	providerGen map[string]uint64
	eligCalls   map[string]*eligibilityCall
}

// NewManager opens or creates a trusted OpenCode provider directory.
func NewManager(dir string, secrets *secret.Store, opts ...Option) (*Manager, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, errors.New("opencode provider directory is required")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create opencode provider directory")
	}
	_ = os.Chmod(dir, 0o700)
	if secrets == nil {
		secrets = secret.New(filepath.Join(filepath.Dir(dir), "secrets"))
	}
	m := &Manager{
		Dir:           dir,
		Secrets:       secrets,
		ensureBun:     defaultEnsureBun,
		handles:       make(map[accountKey]string),
		handleKeys:    make(map[string]accountKey),
		credOwners:    make(map[string]accountOwner),
		pkgLocks:      make(map[string]*sync.Mutex),
		loginSessions: make(map[string]*loginSessionInfo),
		elig:          make(map[string]eligibilityEntry),
		eligGen:       make(map[string]uint64),
		providerGen:   make(map[string]uint64),
		eligCalls:     make(map[string]*eligibilityCall),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(m)
		}
	}
	m.host = newBunHost(m.ensureBun, m.Secrets, m.onAuthPersist)
	if err := m.loadLocked(); err != nil {
		return nil, err
	}
	return m, nil
}

func (m *Manager) pkgLock(id string) *sync.Mutex {
	m.pkgMuLock.Lock()
	defer m.pkgMuLock.Unlock()
	mu, ok := m.pkgLocks[id]
	if !ok {
		mu = &sync.Mutex{}
		m.pkgLocks[id] = mu
	}
	return mu
}

// Close stops the isolated host, kills any active ephemeral login subprocesses,
// and unregisters all provider modules.
func (m *Manager) Close() error {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil
	}
	m.closed = true
	reg := m.reg
	var ids []string
	for _, rec := range m.state.Packages {
		ids = append(ids, rec.ID)
	}
	m.handles = make(map[accountKey]string)
	m.handleKeys = make(map[string]accountKey)
	m.credOwners = make(map[string]accountOwner)
	m.mu.Unlock()

	m.loginMu.Lock()
	var loginHosts []*bunHost
	for id, info := range m.loginSessions {
		if info.timer != nil {
			info.timer.Stop()
		}
		if info.host != nil {
			loginHosts = append(loginHosts, info.host)
		}
		delete(m.loginSessions, id)
	}
	m.loginMu.Unlock()
	for _, lh := range loginHosts {
		_ = lh.killNow()
	}

	_ = m.host.Close()
	if reg != nil {
		for _, id := range ids {
			reg.UnregisterPlugin("opencode:" + id)
		}
	}
	return nil
}

func (m *Manager) trustedPath() string {
	return filepath.Join(m.Dir, trustedFileName)
}

func (m *Manager) packagesRoot() string {
	return filepath.Join(m.Dir, packagesDirName)
}

func (m *Manager) loadLocked() error {
	p := m.trustedPath()
	b, err := os.ReadFile(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			m.state = diskState{}
			return nil
		}
		return fmt.Errorf("read opencode trusted packages")
	}
	_ = os.Chmod(p, 0o600)
	var st diskState
	if err := json.Unmarshal(b, &st); err != nil {
		return fmt.Errorf("parse opencode trusted packages")
	}
	for i := range st.Packages {
		if !st.Packages[i].Trusted {
			st.Packages[i].Enabled = false
		}
	}
	m.state = st
	return nil
}

func (m *Manager) saveLocked() error {
	if err := os.MkdirAll(m.Dir, 0o700); err != nil {
		return fmt.Errorf("create opencode provider directory")
	}
	b, err := json.MarshalIndent(m.state, "", "  ")
	if err != nil {
		return fmt.Errorf("encode opencode trusted packages")
	}
	b = append(b, '\n')
	tmp, err := os.CreateTemp(m.Dir, ".trusted-*.tmp")
	if err != nil {
		return fmt.Errorf("write opencode trusted packages")
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write opencode trusted packages")
	}
	if _, err := tmp.Write(b); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write opencode trusted packages")
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write opencode trusted packages")
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("write opencode trusted packages")
	}
	if err := os.Rename(tmpPath, m.trustedPath()); err != nil {
		return fmt.Errorf("write opencode trusted packages")
	}
	cleanup = false
	return nil
}

// List returns copies of all installed trusted package records.
func (m *Manager) List() []TrustedPackageRecord {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]TrustedPackageRecord, 0, len(m.state.Packages))
	for _, rec := range m.state.Packages {
		out = append(out, rec.clone())
	}
	return out
}

// Get returns one installed package by package id.
func (m *Manager) Get(id string) (TrustedPackageRecord, bool) {
	if m == nil {
		return TrustedPackageRecord{}, false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, rec := range m.state.Packages {
		if rec.ID == id {
			return rec.clone(), true
		}
	}
	return TrustedPackageRecord{}, false
}

// FindByProvider returns the package that declares providerID.
func (m *Manager) FindByProvider(providerID string) (TrustedPackageRecord, bool) {
	if m == nil {
		return TrustedPackageRecord{}, false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, rec := range m.state.Packages {
		if rec.ProviderID == providerID {
			return rec.clone(), true
		}
	}
	return TrustedPackageRecord{}, false
}

func (m *Manager) resolveRecord(pkgOrProviderID string) (TrustedPackageRecord, bool) {
	if rec, ok := m.Get(pkgOrProviderID); ok {
		return rec, true
	}
	return m.FindByProvider(pkgOrProviderID)
}

// Install installs and inspects a trusted provider package from a local
// directory, local .tgz tarball, or npm package specifier.
// Installs for the same package ID are serialized, staged into a unique
// immutable revision directory, and committed by atomically swapping
// trusted.json before deleting the previous revision directory.
func (m *Manager) Install(ctx context.Context, req InstallRequest) (TrustedPackageRecord, error) {
	if !req.Trust {
		return TrustedPackageRecord{}, ErrTrustRequired
	}
	source := strings.TrimSpace(req.Source)
	if source == "" {
		return TrustedPackageRecord{}, fmt.Errorf("%w: opencode provider source is required", ErrInvalidInput)
	}
	if m.host == nil {
		return TrustedPackageRecord{}, errors.New("opencode provider manager is closed")
	}
	if err := os.MkdirAll(m.packagesRoot(), 0o700); err != nil {
		return TrustedPackageRecord{}, fmt.Errorf("create opencode provider package directory")
	}
	workDir, err := os.MkdirTemp(m.packagesRoot(), ".stage-*")
	if err != nil {
		return TrustedPackageRecord{}, fmt.Errorf("create opencode provider staging directory")
	}
	_ = os.Chmod(workDir, 0o700)
	defer os.RemoveAll(workDir)
	pkgRoot := filepath.Join(workDir, "package")
	if err := os.MkdirAll(pkgRoot, 0o700); err != nil {
		return TrustedPackageRecord{}, fmt.Errorf("create opencode provider staging directory")
	}

	manifest, err := m.preparePackage(ctx, source, workDir, pkgRoot)
	if err != nil {
		return TrustedPackageRecord{}, err
	}
	if err := m.installDependencies(ctx, pkgRoot, workDir, manifest); err != nil {
		return TrustedPackageRecord{}, err
	}
	entry, err := resolveEntry(pkgRoot, manifest)
	if err != nil {
		return TrustedPackageRecord{}, err
	}
	id := packageIDFor(manifest.Name, source)

	pkgMu := m.pkgLock(id)
	pkgMu.Lock()
	defer pkgMu.Unlock()

	revTok, err := randomToken()
	if err != nil {
		return TrustedPackageRecord{}, fmt.Errorf("generate opencode provider revision id")
	}
	dest := filepath.Join(m.packagesRoot(), id+"-rev-"+revTok[:12])
	if rel, err := filepath.Rel(m.packagesRoot(), dest); err != nil || rel == "." || strings.HasPrefix(rel, "..") {
		return TrustedPackageRecord{}, fmt.Errorf("%w: invalid package id", ErrInvalidInput)
	}
	if err := os.Rename(pkgRoot, dest); err != nil {
		return TrustedPackageRecord{}, fmt.Errorf("stage opencode provider package")
	}
	cleanupDest := true
	defer func() {
		if cleanupDest {
			_ = os.RemoveAll(dest)
		}
	}()

	entryPath := filepath.Join(dest, filepath.FromSlash(entry))
	options := cloneMap(req.Options)
	inspect, err := m.host.InspectPackage(ctx, entryPath, options)
	if err != nil {
		return TrustedPackageRecord{}, err
	}
	if strings.TrimSpace(inspect.BaseURL) == "" {
		return TrustedPackageRecord{}, errors.New("opencode provider package did not declare a baseURL")
	}
	u, err := url.Parse(inspect.BaseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return TrustedPackageRecord{}, errors.New("opencode provider package declared an invalid baseURL")
	}
	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	rec := TrustedPackageRecord{
		ID:                id,
		Name:              manifest.Name,
		Version:           manifest.Version,
		Source:            source,
		Path:              dest,
		Entry:             entry,
		Trusted:           true,
		Enabled:           enabled,
		Options:           options,
		ProviderID:        inspect.ProviderID,
		DisplayName:       inspect.DisplayName,
		BaseURL:           inspect.BaseURL,
		Models:            inspect.Models,
		AuthMethods:       inspect.AuthMethods,
		HasUsage:          inspect.HasUsage,
		HasModelFilter:    inspect.HasModelFilter,
		RawProviderConfig: inspect.RawProviderConfig,
		InstalledAt:       time.Now().UTC(),
	}
	if rec.DisplayName == "" {
		rec.DisplayName = rec.ProviderID
	}
	if err := provider.ValidatePluginProvider(specForRecord(rec)); err != nil {
		return TrustedPackageRecord{}, fmt.Errorf("opencode provider metadata invalid: %w", err)
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return TrustedPackageRecord{}, errors.New("opencode provider manager is closed")
	}
	previousState := append([]TrustedPackageRecord(nil), m.state.Packages...)
	var obsoletePath string
	var oldProviderID string
	replaced := false
	for i := range m.state.Packages {
		if m.state.Packages[i].ID == id {
			oldProviderID = m.state.Packages[i].ProviderID
			if m.state.Packages[i].Path != "" && m.state.Packages[i].Path != dest {
				obsoletePath = m.state.Packages[i].Path
			}
			m.state.Packages[i] = rec
			replaced = true
			break
		}
	}
	if !replaced {
		m.state.Packages = append(m.state.Packages, rec)
	}
	if err := m.saveLocked(); err != nil {
		m.state.Packages = previousState
		m.mu.Unlock()
		return TrustedPackageRecord{}, err
	}
	cleanupDest = false
	m.mu.Unlock()

	// Delete the previous immutable revision dir ONLY after trusted.json is committed.
	if obsoletePath != "" && m.isInsidePackagesRoot(obsoletePath) {
		_ = os.RemoveAll(obsoletePath)
	}
	m.forgetPolicyHandles(ctx, func(k accountKey) bool { return k.PackageID == id })
	m.invalidateEligibilityForPackage(rec.ProviderID)
	if oldProviderID != "" && oldProviderID != rec.ProviderID {
		m.invalidateEligibilityForPackage(oldProviderID)
	}
	if err := m.syncBound(); err != nil {
		return rec.clone(), err
	}
	m.notifyProviderSync()
	return rec.clone(), nil
}

func (m *Manager) isInsidePackagesRoot(path string) bool {
	rel, err := filepath.Rel(m.packagesRoot(), path)
	return err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func (m *Manager) preparePackage(ctx context.Context, source, workDir, pkgRoot string) (packageManifest, error) {
	info, statErr := os.Stat(source)
	switch {
	case statErr == nil && info.IsDir():
		if err := copyTree(source, pkgRoot); err != nil {
			return packageManifest{}, fmt.Errorf("copy opencode provider package: %w", err)
		}
	case statErr == nil && info.Mode().IsRegular():
		rawDir := filepath.Join(workDir, "extract")
		if err := os.MkdirAll(rawDir, 0o700); err != nil {
			return packageManifest{}, fmt.Errorf("extract opencode provider package")
		}
		if err := extractTarball(source, rawDir); err != nil {
			return packageManifest{}, err
		}
		root, err := locatePackageRoot(rawDir)
		if err != nil {
			return packageManifest{}, err
		}
		if err := copyTree(root, pkgRoot); err != nil {
			return packageManifest{}, fmt.Errorf("copy opencode provider package: %w", err)
		}
	case statErr != nil && errors.Is(statErr, os.ErrNotExist):
		if err := m.installNPMPackage(ctx, source, workDir, pkgRoot); err != nil {
			return packageManifest{}, err
		}
	default:
		return packageManifest{}, errors.New("opencode provider source is not readable")
	}
	manifest, err := readManifest(pkgRoot)
	if err != nil {
		return packageManifest{}, err
	}
	if manifest.Name == "" {
		manifest.Name = packageIDFor("", source)
	}
	return manifest, nil
}

func (m *Manager) installNPMPackage(ctx context.Context, spec, workDir, pkgRoot string) error {
	name := npmPackageName(spec)
	if name == "" || strings.Contains(name, "..") || strings.HasPrefix(name, "/") {
		return errors.New("invalid npm package specifier")
	}
	bunPath, err := m.ensureBun(ctx)
	if err != nil {
		return err
	}
	npmDir := filepath.Join(workDir, "npm")
	if err := os.MkdirAll(npmDir, 0o700); err != nil {
		return errors.New("create npm install directory")
	}
	initPkg := []byte("{\"name\":\"crabbro-opencode-install\",\"private\":true}\n")
	if err := os.WriteFile(filepath.Join(npmDir, "package.json"), initPkg, 0o600); err != nil {
		return errors.New("create npm install directory")
	}
	iso := filepath.Join(workDir, "npm-iso")
	home := filepath.Join(iso, "home")
	config := filepath.Join(iso, "config")
	data := filepath.Join(iso, "data")
	cache := filepath.Join(iso, "cache")
	tmp := filepath.Join(iso, "tmp")
	for _, d := range []string{home, config, data, cache, tmp} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return errors.New("create npm install sandbox")
		}
	}
	cmd := exec.CommandContext(ctx, bunPath, "add", "--no-save", "--ignore-scripts", spec)
	cmd.Dir = npmDir
	cmd.Env = isolatedHostEnv(home, config, data, cache, tmp)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("install npm package with bun: %s", bunOutputTail(out))
	}
	nodeModules := filepath.Join(npmDir, "node_modules")
	installed := filepath.Join(nodeModules, filepath.FromSlash(name))
	fi, err := os.Stat(installed)
	if err != nil || !fi.IsDir() {
		return errors.New("installed npm package not found")
	}
	if err := copyTree(installed, pkgRoot); err != nil {
		return fmt.Errorf("copy installed npm package: %w", err)
	}
	if err := copyNodeModuleDeps(nodeModules, name, pkgRoot); err != nil {
		return fmt.Errorf("copy npm package dependencies: %w", err)
	}
	return nil
}

func copyNodeModuleDeps(nodeModules, targetName, pkgRoot string) error {
	destNM := filepath.Join(pkgRoot, "node_modules")
	entries, err := os.ReadDir(nodeModules)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".") || !entry.IsDir() {
			continue
		}
		full := filepath.Join(nodeModules, name)
		if strings.HasPrefix(name, "@") {
			children, err := os.ReadDir(full)
			if err != nil {
				return err
			}
			for _, child := range children {
				if strings.HasPrefix(child.Name(), ".") || !child.IsDir() {
					continue
				}
				rel := name + "/" + child.Name()
				if rel == targetName {
					continue
				}
				if err := copyTree(filepath.Join(full, child.Name()), filepath.Join(destNM, name, child.Name())); err != nil {
					return err
				}
			}
			continue
		}
		if name == targetName {
			continue
		}
		if err := copyTree(full, filepath.Join(destNM, name)); err != nil {
			return err
		}
	}
	return nil
}

func (m *Manager) installDependencies(ctx context.Context, pkgRoot, workDir string, manifest packageManifest) error {
	if len(manifest.Dependencies) == 0 && len(manifest.OptionalDependencies) == 0 {
		return nil
	}
	if fi, err := os.Stat(filepath.Join(pkgRoot, "node_modules")); err == nil && fi.IsDir() {
		return nil
	}
	bunPath, err := m.ensureBun(ctx)
	if err != nil {
		return err
	}
	iso := filepath.Join(workDir, "deps-iso")
	home := filepath.Join(iso, "home")
	config := filepath.Join(iso, "config")
	data := filepath.Join(iso, "data")
	cache := filepath.Join(iso, "cache")
	tmp := filepath.Join(iso, "tmp")
	for _, d := range []string{home, config, data, cache, tmp} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return errors.New("create dependency install sandbox")
		}
	}
	cmd := exec.CommandContext(ctx, bunPath, "install", "--ignore-scripts", "--production")
	cmd.Dir = pkgRoot
	cmd.Env = isolatedHostEnv(home, config, data, cache, tmp)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("install provider dependencies with bun: %s", bunOutputTail(out))
	}
	return nil
}

func bunOutputTail(out []byte) string {
	s := strings.TrimSpace(string(out))
	if len(s) > 300 {
		s = s[len(s)-300:]
	}
	s = strings.ReplaceAll(s, "\x00", "")
	if s == "" {
		return "command failed"
	}
	return s
}

func npmPackageName(spec string) string {
	spec = strings.TrimSpace(spec)
	if spec == "" || strings.HasPrefix(spec, "file:") || strings.HasPrefix(spec, ".") || strings.HasPrefix(spec, "/") {
		return ""
	}
	if strings.HasPrefix(spec, "@") {
		body := spec[1:]
		slash := strings.IndexByte(body, '/')
		if slash <= 0 {
			return ""
		}
		scope := body[:slash]
		rest := body[slash+1:]
		name := rest
		if at := strings.IndexByte(rest, '@'); at >= 0 {
			name = rest[:at]
		}
		if name == "" || strings.Contains(name, "/") {
			return ""
		}
		return "@" + scope + "/" + name
	}
	name := spec
	if at := strings.IndexByte(name, '@'); at >= 0 {
		name = name[:at]
	}
	if name == "" || strings.ContainsAny(name, "/\\") {
		return ""
	}
	return name
}

func readManifest(pkgRoot string) (packageManifest, error) {
	rawBytes, err := os.ReadFile(filepath.Join(pkgRoot, "package.json"))
	if err != nil {
		return packageManifest{}, errors.New("opencode provider package is missing package.json")
	}
	var raw map[string]any
	if err := json.Unmarshal(rawBytes, &raw); err != nil {
		return packageManifest{}, errors.New("opencode provider package.json is invalid")
	}
	mf := packageManifest{
		Name:    stringField(raw, "name"),
		Version: stringField(raw, "version"),
		Type:    stringField(raw, "type"),
		Main:    stringField(raw, "main"),
		Module:  stringField(raw, "module"),
		Exports: raw["exports"],
		Raw:     raw,
	}
	mf.Dependencies = stringMapField(raw["dependencies"])
	mf.OptionalDependencies = stringMapField(raw["optionalDependencies"])
	return mf, nil
}

func stringField(raw map[string]any, key string) string {
	v, _ := raw[key].(string)
	return strings.TrimSpace(v)
}

func stringMapField(v any) map[string]string {
	m, ok := v.(map[string]any)
	if !ok || len(m) == 0 {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, val := range m {
		if s, ok := val.(string); ok {
			out[k] = s
		}
	}
	return out
}

func locatePackageRoot(dir string) (string, error) {
	if fi, err := os.Stat(filepath.Join(dir, "package.json")); err == nil && fi.Mode().IsRegular() {
		return dir, nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", errors.New("extract opencode provider package")
	}
	var found string
	for _, entry := range entries {
		if !entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		candidate := filepath.Join(dir, entry.Name())
		if fi, err := os.Stat(filepath.Join(candidate, "package.json")); err == nil && fi.Mode().IsRegular() {
			if found != "" {
				return "", errors.New("opencode provider tarball has multiple package roots")
			}
			found = candidate
		}
	}
	if found == "" {
		return "", errors.New("opencode provider tarball is missing package.json")
	}
	return found, nil
}

func extractTarball(tgzPath, dest string) error {
	f, err := os.Open(tgzPath)
	if err != nil {
		return errors.New("open opencode provider tarball")
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return errors.New("open opencode provider tarball")
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	var total int64
	entries := 0
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return errors.New("extract opencode provider tarball")
		}
		entries++
		if entries > 20000 {
			return errors.New("opencode provider tarball is too large")
		}
		switch hdr.Typeflag {
		case tar.TypeXHeader, tar.TypeXGlobalHeader, tar.TypeGNULongName, tar.TypeGNULongLink:
			continue
		}
		name := strings.TrimPrefix(hdr.Name, "./")
		if name == "" || name == "." {
			continue
		}
		clean := filepath.Clean(filepath.FromSlash(name))
		if filepath.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
			return errors.New("opencode provider tarball contains an unsafe path")
		}
		target := filepath.Join(dest, clean)
		rel, err := filepath.Rel(dest, target)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return errors.New("opencode provider tarball contains an unsafe path")
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o700); err != nil {
				return errors.New("extract opencode provider tarball")
			}
		case tar.TypeReg, tar.TypeRegA:
			if hdr.Size < 0 || hdr.Size > 128<<20 || total+hdr.Size > 512<<20 {
				return errors.New("opencode provider tarball is too large")
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
				return errors.New("extract opencode provider tarball")
			}
			mode := os.FileMode(hdr.Mode) & 0o777
			if mode == 0 {
				mode = 0o644
			}
			mode |= 0o600
			out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
			if err != nil {
				return errors.New("extract opencode provider tarball")
			}
			n, copyErr := io.Copy(out, io.LimitReader(tr, hdr.Size))
			closeErr := out.Close()
			if copyErr != nil || closeErr != nil {
				return errors.New("extract opencode provider tarball")
			}
			total += n
		default:
			return errors.New("opencode provider tarball contains unsupported entries")
		}
	}
	return nil
}

func copyTree(src, dst string) error {
	return filepath.WalkDir(src, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return os.MkdirAll(dst, 0o700)
		}
		target := filepath.Join(dst, rel)
		if d.Type()&os.ModeSymlink != 0 {
			return errors.New("symlinks are not allowed in provider packages")
		}
		if d.IsDir() {
			if d.Name() == ".git" {
				return filepath.SkipDir
			}
			return os.MkdirAll(target, 0o700)
		}
		if !d.Type().IsRegular() {
			return errors.New("unsupported file type in provider package")
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			return err
		}
		in, err := os.Open(path)
		if err != nil {
			return err
		}
		mode := info.Mode().Perm() | 0o600
		out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
		if err != nil {
			_ = in.Close()
			return err
		}
		_, copyErr := io.Copy(out, in)
		_ = in.Close()
		closeErr := out.Close()
		if copyErr != nil {
			return copyErr
		}
		return closeErr
	})
}

type packageManifest struct {
	Name                 string
	Version              string
	Type                 string
	Main                 string
	Module               string
	Exports              any
	Raw                  map[string]any
	Dependencies         map[string]string
	OptionalDependencies map[string]string
}

func resolveEntry(pkgRoot string, mf packageManifest) (string, error) {
	rel := ""
	if mf.Exports != nil {
		rel = resolveExports(mf.Exports)
	}
	if rel == "" {
		rel = mf.Module
	}
	if rel == "" {
		rel = mf.Main
	}
	if rel == "" {
		for _, cand := range []string{"index.mjs", "index.js", "index.cjs"} {
			if fi, err := os.Stat(filepath.Join(pkgRoot, cand)); err == nil && fi.Mode().IsRegular() {
				rel = cand
				break
			}
		}
	}
	if rel == "" {
		return "", errors.New("opencode provider package has no ESM entry point")
	}
	rel = strings.TrimPrefix(strings.TrimSpace(rel), "./")
	clean := filepath.Clean(filepath.FromSlash(rel))
	if clean == "." || filepath.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", errors.New("opencode provider entry path is invalid")
	}
	full := filepath.Join(pkgRoot, clean)
	relCheck, err := filepath.Rel(pkgRoot, full)
	if err != nil || relCheck == ".." || strings.HasPrefix(relCheck, ".."+string(filepath.Separator)) {
		return "", errors.New("opencode provider entry path is invalid")
	}
	fi, err := os.Stat(full)
	if err == nil && fi.IsDir() {
		for _, cand := range []string{"index.mjs", "index.js", "index.cjs"} {
			if cfi, err := os.Stat(filepath.Join(full, cand)); err == nil && cfi.Mode().IsRegular() {
				full = filepath.Join(full, cand)
				clean = filepath.Join(clean, cand)
				fi = cfi
				err = nil
				break
			}
		}
	}
	if err != nil || fi == nil || !fi.Mode().IsRegular() {
		return "", errors.New("opencode provider entry file not found")
	}
	return filepath.ToSlash(clean), nil
}

func resolveExports(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case []any:
		for _, item := range x {
			if s := resolveExports(item); s != "" {
				return s
			}
		}
	case map[string]any:
		if dot, ok := x["."]; ok {
			return resolveExports(dot)
		}
		var subpaths []string
		for k := range x {
			if strings.HasPrefix(k, ".") {
				subpaths = append(subpaths, k)
			}
		}
		if len(subpaths) > 0 {
			sort.Strings(subpaths)
			for _, k := range subpaths {
				if s := resolveExports(x[k]); s != "" {
					return s
				}
			}
		}
		for _, cond := range []string{"import", "bun", "default", "node", "require"} {
			if val, ok := x[cond]; ok {
				if s := resolveExports(val); s != "" {
					return s
				}
			}
		}
	}
	return ""
}

func packageIDFor(name, source string) string {
	if id := sanitizePackageID(name); id != "" {
		return id
	}
	sum := sha256.Sum256([]byte(source))
	return "provider-" + hex.EncodeToString(sum[:4])
}

func sanitizePackageID(name string) string {
	s := strings.ToLower(strings.TrimSpace(name))
	if s == "" {
		return ""
	}
	s = strings.TrimPrefix(s, "@")
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '.', r == '_', r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), ".-_")
	if out == "" {
		return ""
	}
	if len(out) > 64 {
		out = strings.TrimRight(out[:64], ".-_")
	}
	return out
}

// SetEnabled enables or disables an installed trusted package.
func (m *Manager) SetEnabled(id string, enabled bool) error {
	if m == nil {
		return errors.New("opencode provider manager is nil")
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return errors.New("opencode provider manager is closed")
	}
	idx := -1
	for i := range m.state.Packages {
		if m.state.Packages[i].ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		m.mu.Unlock()
		return fmt.Errorf("%w: %q", ErrNotFound, id)
	}
	if enabled && !m.state.Packages[idx].Trusted {
		m.mu.Unlock()
		return ErrTrustRequired
	}
	m.state.Packages[idx].Enabled = enabled
	if err := m.saveLocked(); err != nil {
		m.mu.Unlock()
		return err
	}
	m.mu.Unlock()
	if err := m.syncBound(); err != nil {
		return err
	}
	m.notifyProviderSync()
	return nil
}

// Uninstall removes a provider package and unregisters it from the registry.
func (m *Manager) Uninstall(id string) error {
	if m == nil {
		return errors.New("opencode provider manager is nil")
	}
	pkgMu := m.pkgLock(id)
	pkgMu.Lock()
	defer pkgMu.Unlock()

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return errors.New("opencode provider manager is closed")
	}
	idx := -1
	for i := range m.state.Packages {
		if m.state.Packages[i].ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		m.mu.Unlock()
		return fmt.Errorf("%w: %q", ErrNotFound, id)
	}
	rec := m.state.Packages[idx]
	m.state.Packages = append(m.state.Packages[:idx], m.state.Packages[idx+1:]...)
	if err := m.saveLocked(); err != nil {
		m.mu.Unlock()
		return err
	}
	m.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	m.forgetPolicyHandles(ctx, func(k accountKey) bool { return k.PackageID == id || k.ProviderID == rec.ProviderID })
	m.invalidateEligibilityForPackage(rec.ProviderID)
	if rec.Path != "" && m.isInsidePackagesRoot(rec.Path) {
		_ = os.RemoveAll(rec.Path)
	}
	m.mu.Lock()
	reg := m.reg
	m.mu.Unlock()
	if reg != nil {
		reg.UnregisterPlugin("opencode:" + id)
	}
	if err := m.syncBound(); err != nil {
		return err
	}
	m.notifyProviderSync()
	return nil
}

// StartLogin begins an OAuth/API authorization flow for a trusted package in a
// dedicated ephemeral Bun login subprocess so CancelLogin, timeout, or
// completion kills the subprocess immediately and closes any loopback HTTP
// listener at the OS level.
func (m *Manager) StartLogin(ctx context.Context, pkgOrProviderID string, methodIndex int) (LoginStartResult, error) {
	rec, ok := m.resolveRecord(pkgOrProviderID)
	if !ok {
		return LoginStartResult{}, ErrNotFound
	}
	if !rec.Trusted {
		return LoginStartResult{}, ErrTrustRequired
	}
	loginHost := newBunHost(m.ensureBun, nil, nil)
	resp, err := loginHost.AuthStart(ctx, hostAuthStartRequest{
		PackageID:   rec.ID,
		EntryPath:   rec.EntryPath(),
		Options:     rec.Options,
		MethodIndex: methodIndex,
	})
	if err != nil {
		_ = loginHost.killNow()
		return LoginStartResult{}, err
	}
	providerID := resp.ProviderID
	if providerID == "" {
		providerID = rec.ProviderID
	}
	m.pruneLoginSessions()
	info := &loginSessionInfo{
		PackageID:  rec.ID,
		ProviderID: providerID,
		StartedAt:  time.Now(),
		host:       loginHost,
	}
	sessionID := resp.SessionID
	info.timer = time.AfterFunc(loginSessionInfoTTL, func() {
		m.loginMu.Lock()
		cur := m.loginSessions[sessionID]
		if cur == info {
			delete(m.loginSessions, sessionID)
		}
		m.loginMu.Unlock()
		if cur == info {
			_ = info.host.killNow()
		}
	})
	m.loginMu.Lock()
	m.loginSessions[sessionID] = info
	m.loginMu.Unlock()
	return LoginStartResult{
		SessionID:    sessionID,
		URL:          resp.URL,
		Instructions: resp.Instructions,
		Method:       resp.Method,
		ProviderID:   providerID,
		PackageID:    rec.ID,
	}, nil
}

func (m *Manager) pruneLoginSessions() {
	cutoff := time.Now().Add(-loginSessionInfoTTL)
	var expired []*loginSessionInfo
	m.loginMu.Lock()
	for id, info := range m.loginSessions {
		if !info.completing && info.StartedAt.Before(cutoff) {
			delete(m.loginSessions, id)
			expired = append(expired, info)
		}
	}
	m.loginMu.Unlock()
	for _, info := range expired {
		if info.timer != nil {
			info.timer.Stop()
		}
		if info.host != nil {
			_ = info.host.killNow()
		}
	}
}

func (m *Manager) lookupLoginSessionForComplete(sessionID string) (*loginSessionInfo, bool) {
	m.loginMu.Lock()
	defer m.loginMu.Unlock()
	info, ok := m.loginSessions[sessionID]
	if !ok || info.completing {
		return nil, false
	}
	info.completing = true
	return info, true
}

func (m *Manager) removeLoginSession(sessionID string, match *loginSessionInfo) *loginSessionInfo {
	m.loginMu.Lock()
	defer m.loginMu.Unlock()
	info, ok := m.loginSessions[sessionID]
	if !ok {
		return nil
	}
	if match != nil && info != match {
		return nil
	}
	delete(m.loginSessions, sessionID)
	if info.timer != nil {
		info.timer.Stop()
	}
	return info
}

// CompleteLogin finishes an authorization flow, stores the returned credential
// only in internal/secret (serialized with any concurrent refresh write), kills
// the ephemeral Bun login subprocess, and returns the non-secret account
// summary plus account-eligible models when the provider supports filtering.
func (m *Manager) CompleteLogin(ctx context.Context, sessionID, providerID, planID, input string) (LoginCompleteResult, error) {
	if strings.TrimSpace(sessionID) == "" {
		return LoginCompleteResult{}, fmt.Errorf("%w: login session is required", ErrInvalidInput)
	}
	if strings.TrimSpace(planID) == "" {
		return LoginCompleteResult{}, fmt.Errorf("%w: plan id is required", ErrInvalidInput)
	}
	info, ok := m.lookupLoginSessionForComplete(sessionID)
	if !ok {
		return LoginCompleteResult{}, ErrSessionNotFound
	}
	defer func() {
		m.removeLoginSession(sessionID, info)
		if info.host != nil {
			_ = info.host.killNow()
		}
	}()
	rec, ok := m.Get(info.PackageID)
	if !ok {
		return LoginCompleteResult{}, ErrNotFound
	}
	if providerID == "" {
		providerID = info.ProviderID
	} else if info.ProviderID != "" && providerID != info.ProviderID {
		return LoginCompleteResult{}, fmt.Errorf("%w: provider id does not match login session", ErrInvalidInput)
	}
	if providerID == "" {
		providerID = rec.ProviderID
	}
	if providerID != rec.ProviderID {
		return LoginCompleteResult{}, fmt.Errorf("%w: provider id does not match installed package", ErrInvalidInput)
	}
	resp, err := info.host.AuthComplete(ctx, sessionID, input)
	if err != nil {
		return LoginCompleteResult{}, err
	}
	if !resp.OK || resp.Result.Type != "success" {
		return LoginCompleteResult{}, ErrAuthFailed
	}
	credType := "oauth"
	if resp.Result.Key != "" && resp.Result.Access == "" && resp.Result.Refresh == "" {
		credType = "api"
	}
	providerName := resp.Result.Provider
	if providerName == "" {
		providerName = providerID
	}
	credential := OAuthCredential{
		Type:      credType,
		Refresh:   resp.Result.Refresh,
		Access:    resp.Result.Access,
		Expires:   resp.Result.Expires,
		AccountID: resp.Result.AccountID,
		Key:       resp.Result.Key,
		Provider:  providerName,
		UpdatedAt: time.Now().UTC().Format(time.RFC3339),
	}
	encoded, err := MarshalOAuthCredential(credential)
	if err != nil {
		return LoginCompleteResult{}, fmt.Errorf("%w: authorization returned no usable credential", ErrAuthFailed)
	}
	if m.Secrets == nil {
		return LoginCompleteResult{}, errors.New("secret store is unavailable")
	}
	credRef := SecretRefForPlan(providerID, planID)

	// Serialize credential replacement with in-flight refresh writes for credRef.
	// Revoke any old handle inside the lock before writing the new credential so
	// an older handle's /internal/auth/set can never overwrite the new login.
	host, credMu, err := m.credLockFor(credRef)
	if err != nil {
		return LoginCompleteResult{}, err
	}
	credMu.Lock()
	detachedHandles := m.detachPolicyHandlesLocal(func(k accountKey) bool {
		return k.CredentialRef == credRef
	})
	if err := m.Secrets.Set(credRef, encoded); err != nil {
		credMu.Unlock()
		return LoginCompleteResult{}, errors.New("store credential failed")
	}
	m.invalidateEligibility(providerID, credRef)
	credMu.Unlock()

	for _, handle := range detachedHandles {
		if ctx.Err() == nil {
			_ = host.InvalidateAccount(ctx, handle)
		}
	}

	// Kill the ephemeral login subprocess before returning.
	m.removeLoginSession(sessionID, info)
	if info.host != nil {
		_ = info.host.killNow()
	}

	summary, _ := SafeSummary(encoded)
	result := LoginCompleteResult{
		CredentialRef:  credRef,
		Account:        summary,
		HasModelFilter: rec.HasModelFilter,
	}
	if rec.HasModelFilter {
		models, err := m.eligibleModelsFor(ctx, rec, planID, credRef, true)
		if err != nil {
			result.EligibleModelsError = err.Error()
		} else {
			result.EligibleModels = models
		}
	}
	return result, nil
}

// CancelLogin immediately kills the ephemeral Bun login subprocess for
// sessionID, closing any loopback HTTP listener at the OS level.
func (m *Manager) CancelLogin(ctx context.Context, sessionID string) error {
	if strings.TrimSpace(sessionID) == "" {
		return fmt.Errorf("%w: login session is required", ErrInvalidInput)
	}
	info := m.removeLoginSession(sessionID, nil)
	if info == nil {
		return ErrSessionNotFound
	}
	if info.host != nil {
		_ = info.host.killNow()
	}
	return nil
}

// Logout deletes a plan credential and invalidates all account-scoped caches
// and host plugin instances, serialized against in-flight credential refreshes.
func (m *Manager) Logout(ctx context.Context, providerID, planID, credRef string) error {
	if strings.TrimSpace(credRef) == "" {
		if strings.TrimSpace(providerID) == "" || strings.TrimSpace(planID) == "" {
			return fmt.Errorf("%w: credential reference is required", ErrInvalidInput)
		}
		credRef = SecretRefForPlan(providerID, planID)
	}
	if err := secret.ValidRef(credRef); err != nil {
		return fmt.Errorf("%w: invalid credential reference", ErrInvalidInput)
	}
	host, credMu, err := m.credLockFor(credRef)
	if err != nil {
		return err
	}
	credMu.Lock()
	detachedHandles := m.detachPolicyHandlesLocal(func(k accountKey) bool {
		if k.CredentialRef != credRef {
			return false
		}
		if providerID != "" && k.ProviderID != providerID {
			return false
		}
		if planID != "" && k.PlanID != planID {
			return false
		}
		return true
	})
	if m.Secrets != nil {
		if err := m.Secrets.Delete(credRef); err != nil && !errors.Is(err, os.ErrNotExist) {
			credMu.Unlock()
			return errors.New("delete credential failed")
		}
	}
	m.invalidateEligibility(providerID, credRef)
	credMu.Unlock()

	for _, handle := range detachedHandles {
		if ctx.Err() == nil {
			_ = host.InvalidateAccount(ctx, handle)
		}
	}
	return nil
}

func (m *Manager) credLockFor(credRef string) (*bunHost, *sync.Mutex, error) {
	if m == nil {
		return nil, nil, errors.New("opencode provider manager is closed")
	}
	m.mu.Lock()
	closed := m.closed
	host := m.host
	m.mu.Unlock()
	if closed || host == nil {
		return nil, nil, errors.New("opencode provider manager is closed")
	}
	return host, host.credLock(credRef), nil
}

// EligibleModelsForAccount returns account-eligible model ids for one plan
// credential, using the per-(provider, credential) cache unless forced.
func (m *Manager) EligibleModelsForAccount(ctx context.Context, pkgOrProviderID, planID, credRef string, forceRefresh bool) ([]string, error) {
	rec, ok := m.resolveRecord(pkgOrProviderID)
	if !ok {
		return nil, ErrNotFound
	}
	if !rec.Trusted {
		return nil, ErrTrustRequired
	}
	if !rec.HasModelFilter {
		return nil, nil
	}
	if strings.TrimSpace(credRef) == "" {
		if strings.TrimSpace(planID) == "" {
			return nil, fmt.Errorf("%w: plan id is required", ErrInvalidInput)
		}
		credRef = SecretRefForPlan(rec.ProviderID, planID)
	}
	if err := secret.ValidRef(credRef); err != nil {
		return nil, fmt.Errorf("%w: invalid credential reference", ErrInvalidInput)
	}
	return m.eligibleModelsFor(ctx, rec, planID, credRef, forceRefresh)
}

func (m *Manager) eligibleModelsFor(ctx context.Context, rec TrustedPackageRecord, planID, credRef string, force bool) ([]string, error) {
	if m.Secrets == nil || !m.Secrets.Has(credRef) {
		return nil, errors.New("credential not found")
	}
	key := eligibilityKey(rec.ProviderID, credRef)
	m.eligMu.Lock()
	curGen := m.eligGen[key]
	curProvGen := m.providerGen[rec.ProviderID]
	if !force {
		if entry, ok := m.elig[key]; ok && time.Since(entry.fetchedAt) < modelCacheTTL {
			list := append([]string(nil), entry.list...)
			m.eligMu.Unlock()
			return list, nil
		}
	}
	if call, ok := m.eligCalls[key]; ok && call.gen == curGen && call.provGen == curProvGen {
		m.eligMu.Unlock()
		select {
		case <-call.done:
			if call.err != nil {
				return nil, call.err
			}
			return append([]string(nil), call.list...), nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	call := &eligibilityCall{
		done:    make(chan struct{}),
		gen:     curGen,
		provGen: curProvGen,
	}
	m.eligCalls[key] = call
	m.eligMu.Unlock()

	list, err := m.fetchEligibleModels(ctx, rec, planID, credRef)

	m.eligMu.Lock()
	call.list = append([]string(nil), list...)
	call.err = err
	// Only populate cache when neither the (provider, credRef) nor package
	// generation has advanced since this probe began.
	if err == nil && m.eligGen[key] == call.gen && m.providerGen[rec.ProviderID] == call.provGen {
		m.elig[key] = eligibilityEntry{
			list:      append([]string(nil), list...),
			fetchedAt: time.Now(),
		}
	}
	if cur, ok := m.eligCalls[key]; ok && cur == call {
		delete(m.eligCalls, key)
	}
	close(call.done)
	m.eligMu.Unlock()
	if err != nil {
		return nil, err
	}
	return list, nil
}

func (m *Manager) fetchEligibleModels(ctx context.Context, rec TrustedPackageRecord, planID, credRef string) ([]string, error) {
	handle, err := m.accountHandle(rec.ID, rec.ProviderID, planID, credRef)
	if err != nil {
		return nil, err
	}
	return m.host.Models(ctx, hostModelsRequest{
		PackageID:     rec.ID,
		EntryPath:     rec.EntryPath(),
		Options:       rec.Options,
		ProviderID:    rec.ProviderID,
		AccountHandle: handle,
	}, credRef)
}

// AccountStatus reports credential presence and non-secret metadata.
func (m *Manager) AccountStatus(providerID, planID, credRef string) AccountStatus {
	if strings.TrimSpace(credRef) == "" {
		if strings.TrimSpace(providerID) != "" && strings.TrimSpace(planID) != "" {
			credRef = SecretRefForPlan(providerID, planID)
		}
	}
	out := AccountStatus{
		ProviderID:    providerID,
		PlanID:        planID,
		CredentialRef: credRef,
	}
	if m.Secrets == nil || credRef == "" || secret.ValidRef(credRef) != nil {
		return out
	}
	raw, err := m.Secrets.Get(credRef)
	if err != nil || raw == "" {
		return out
	}
	out.Present = true
	if summary, ok := SafeSummary(raw); ok {
		out.Summary = summary
	}
	return out
}

func (m *Manager) onAuthPersist(providerID, credRef string) {
	m.invalidateEligibility(providerID, credRef)
}

func eligibilityKey(providerID, credRef string) string {
	return providerID + "\x00" + credRef
}

func (m *Manager) invalidateEligibility(providerID, credRef string) {
	if providerID == "" && credRef == "" {
		return
	}
	m.eligMu.Lock()
	defer m.eligMu.Unlock()
	if providerID != "" && credRef != "" {
		key := eligibilityKey(providerID, credRef)
		m.eligGen[key]++
		delete(m.elig, key)
		return
	}
	if providerID != "" && credRef == "" {
		m.providerGen[providerID]++
	}
	for key := range m.elig {
		p, c, ok := strings.Cut(key, "\x00")
		if !ok {
			continue
		}
		if (providerID == "" || p == providerID) && (credRef == "" || c == credRef) {
			m.eligGen[key]++
			delete(m.elig, key)
		}
	}
}

func (m *Manager) invalidateEligibilityForPackage(providerID string) {
	m.invalidateEligibility(providerID, "")
}

func (m *Manager) accountHandle(pkgID, providerID, planID, credRef string) (string, error) {
	if m == nil || m.host == nil {
		return "", errors.New("opencode provider manager is not running")
	}
	key := accountKey{
		PackageID:     pkgID,
		ProviderID:    providerID,
		PlanID:        planID,
		CredentialRef: credRef,
	}
	owner := accountOwner{
		PackageID:  pkgID,
		ProviderID: providerID,
		PlanID:     planID,
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return "", errors.New("opencode provider manager is closed")
	}
	if existingOwner, ok := m.credOwners[credRef]; ok && existingOwner != owner {
		m.mu.Unlock()
		return "", fmt.Errorf("%w: credential is already bound to another account", ErrConflict)
	}
	if handle, ok := m.handles[key]; ok {
		m.mu.Unlock()
		return handle, nil
	}
	m.mu.Unlock()
	handle, err := randomToken()
	if err != nil {
		return "", errors.New("generate account handle")
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return "", errors.New("opencode provider manager is closed")
	}
	if existingOwner, ok := m.credOwners[credRef]; ok && existingOwner != owner {
		m.mu.Unlock()
		return "", fmt.Errorf("%w: credential is already bound to another account", ErrConflict)
	}
	if existing, ok := m.handles[key]; ok {
		m.mu.Unlock()
		return existing, nil
	}
	if err := m.host.bindAccount(handle, accountBinding{
		PackageID:     pkgID,
		ProviderID:    providerID,
		PlanID:        planID,
		CredentialRef: credRef,
	}); err != nil {
		m.mu.Unlock()
		return "", err
	}
	m.handles[key] = handle
	m.handleKeys[handle] = key
	m.credOwners[credRef] = owner
	m.mu.Unlock()
	return handle, nil
}

func (m *Manager) detachPolicyHandlesLocal(match func(accountKey) bool) []string {
	m.mu.Lock()
	var handles []string
	var affectedCreds []string
	for key, handle := range m.handles {
		if match(key) {
			delete(m.handles, key)
			delete(m.handleKeys, handle)
			m.host.unbindAccount(handle)
			handles = append(handles, handle)
			affectedCreds = append(affectedCreds, key.CredentialRef)
		}
	}
	for _, credRef := range affectedCreds {
		stillUsed := false
		for k := range m.handles {
			if k.CredentialRef == credRef {
				stillUsed = true
				break
			}
		}
		if !stillUsed {
			delete(m.credOwners, credRef)
		}
	}
	m.mu.Unlock()
	return handles
}

func (m *Manager) forgetAccountHandle(ctx context.Context, key accountKey) {
	handles := m.detachPolicyHandlesLocal(func(k accountKey) bool { return k == key })
	for _, handle := range handles {
		if ctx.Err() == nil {
			_ = m.host.InvalidateAccount(ctx, handle)
		}
	}
}

func (m *Manager) forgetPolicyHandles(ctx context.Context, match func(accountKey) bool) {
	handles := m.detachPolicyHandlesLocal(match)
	for _, handle := range handles {
		if ctx.Err() == nil {
			_ = m.host.InvalidateAccount(ctx, handle)
		}
	}
}

// BindProviderRegistry attaches r and synchronizes all trusted enabled packages.
func (m *Manager) BindProviderRegistry(r *provider.Registry, onSync func()) error {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	m.reg = r
	m.onProviderSync = onSync
	m.mu.Unlock()
	if r == nil {
		return nil
	}
	return m.SyncProviders(r)
}

// SyncProviders synchronizes enabled trusted packages into the provider registry
// under the isolated "opencode:<packageId>" owner namespace.
func (m *Manager) SyncProviders(r *provider.Registry) error {
	if m == nil || r == nil {
		return nil
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return errors.New("opencode provider manager is closed")
	}
	records := make([]TrustedPackageRecord, 0, len(m.state.Packages))
	for _, rec := range m.state.Packages {
		records = append(records, rec.clone())
	}
	m.mu.Unlock()
	var errs []error
	for _, rec := range records {
		owner := "opencode:" + rec.ID
		if !rec.Trusted || !rec.Enabled {
			r.UnregisterPlugin(owner)
			continue
		}
		mod := newOpencodeModule(m, rec)
		if err := r.ReplacePluginModules(owner, []provider.Module{mod}); err != nil {
			errs = append(errs, fmt.Errorf("opencode provider %q: %w", rec.ID, err))
		}
	}
	return errors.Join(errs...)
}

func (m *Manager) syncBound() error {
	m.mu.Lock()
	reg := m.reg
	m.mu.Unlock()
	if reg == nil {
		return nil
	}
	return m.SyncProviders(reg)
}

func (m *Manager) notifyProviderSync() {
	m.mu.Lock()
	cb := m.onProviderSync
	m.mu.Unlock()
	if cb != nil {
		cb()
	}
}
