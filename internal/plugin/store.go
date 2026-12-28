package plugin

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/lidessen/crabbro/internal/bunruntime"
	"github.com/lidessen/crabbro/internal/gateway/provider"
)

// packageIDPattern is what a package id may be: an npm name, optionally
// scoped. It becomes a directory name, so nothing that climbs or is absolute
// can pass.
var packageIDPattern = regexp.MustCompile(`^(@[a-z0-9][a-z0-9._-]*/)?[a-z0-9][a-z0-9._-]*$`)

// knownPermissions are the grants a manifest may declare.
var knownPermissions = map[string]bool{
	"net": true, "net:private": true, "fs:data": true, "history:read": true, "secrets:read": true, "native": true,
}

// InstanceRecord is one named configuration of a package.
type InstanceRecord struct {
	Plugin      string            `json:"plugin"`
	Name        string            `json:"name"`
	Enabled     bool              `json:"enabled"`
	Config      map[string]any    `json:"config,omitempty"`
	Credentials map[string]string `json:"credentials,omitempty"`
}

// QuotaProbeSpec declares a Go-executed HTTP quota probe for a plugin provider.
type QuotaProbeSpec struct {
	Endpoint      string `json:"endpoint"`
	Method        string `json:"method,omitempty"`
	AuthHeader    string `json:"authHeader,omitempty"`
	AuthPrefix    string `json:"authPrefix,omitempty"`
	PlanTierField string `json:"planTierField,omitempty"`
	BalanceField  string `json:"balanceField,omitempty"`
	UsagePctField string `json:"usagePctField,omitempty"`
	ResetAtField  string `json:"resetAtField,omitempty"`
}

// ProviderRuntime declares optional JS hook flags, declarative quota probe metadata,
// and supported reset coupon scopes.
type ProviderRuntime struct {
	HasAttemptHook       bool            `json:"hasAttemptHook,omitempty"`
	HasQuotaProbe        bool            `json:"hasQuotaProbe,omitempty"`
	HasAuthHook          bool            `json:"hasAuthHook,omitempty"`
	QuotaProbe           *QuotaProbeSpec `json:"quotaProbe,omitempty"`
	SupportedResetScopes []string        `json:"supportedResetScopes,omitempty"`
}

type diskState struct {
	Packages        []PackageRecord                       `json:"packages"`
	Instances       []InstanceRecord                      `json:"instances"`
	Providers       map[string][]provider.ProviderSpec    `json:"providers,omitempty"`
	ProviderRuntime map[string]map[string]ProviderRuntime `json:"providerRuntime,omitempty"`
}

func (m *Manager) load() error {
	b, err := os.ReadFile(m.statePath())
	if err != nil {
		if os.IsNotExist(err) {
			m.state = diskState{}
			return m.reconcileInterruptedInstalls()
		}
		return err
	}
	if err := json.Unmarshal(b, &m.state); err != nil {
		return err
	}
	return m.reconcileInterruptedInstalls()
}

func backupDirPrefix(id string) string {
	return ".backup-" + url.PathEscape(id) + "-"
}

func backupIDFromDirName(name string) (string, bool) {
	rest, ok := strings.CutPrefix(name, ".backup-")
	if !ok {
		return "", false
	}
	dash := strings.LastIndex(rest, "-")
	if dash <= 0 {
		return "", false
	}
	id, err := url.PathUnescape(rest[:dash])
	if err != nil || id == "" {
		return "", false
	}
	return id, true
}

// reconcileInterruptedInstalls cleans up transient staging and backup
// directories left behind by a crash, restoring the package recorded in
// installed.json when an interrupted install had not been committed.
func (m *Manager) reconcileInterruptedInstalls() error {
	pkgRoot := filepath.Join(m.Dir, "packages")
	entries, err := os.ReadDir(pkgRoot)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	var errs []error
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		name := entry.Name()
		path := filepath.Join(pkgRoot, name)
		switch {
		case strings.HasPrefix(name, ".staging-"):
			if err := os.RemoveAll(path); err != nil {
				errs = append(errs, fmt.Errorf("remove interrupted staging %s: %w", name, err))
			}
		case strings.HasPrefix(name, ".backup-"):
			if err := m.reconcileBackupDir(pkgRoot, path, name); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

func (m *Manager) reconcileBackupDir(pkgRoot, backupDir, name string) error {
	backupPkg := filepath.Join(backupDir, "pkg")
	info, err := os.Stat(backupPkg)
	if err != nil || !info.IsDir() {
		return os.RemoveAll(backupDir)
	}
	id, ok := backupIDFromDirName(name)
	if !ok {
		return nil
	}
	rec := m.packageByID(id)
	if rec == nil {
		return os.RemoveAll(backupDir)
	}
	dest := filepath.Join(pkgRoot, rec.ID)
	if _, err := os.Stat(dest); err != nil {
		if !os.IsNotExist(err) {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
			return err
		}
		if err := os.Rename(backupPkg, dest); err != nil {
			return fmt.Errorf("restore interrupted install %s: %w", rec.ID, err)
		}
		return os.RemoveAll(backupDir)
	}
	if rec.Digest != "" {
		if destDigest, err := fileDigest(filepath.Join(dest, "package.json")); err == nil && destDigest == rec.Digest {
			// The install had already been committed; the backup is stale.
			return os.RemoveAll(backupDir)
		}
		backupDigest, err := fileDigest(filepath.Join(backupPkg, "package.json"))
		if err != nil || backupDigest != rec.Digest {
			// Neither tree matches the persisted record; keep the backup for
			// inspection instead of discarding the only remaining copy.
			return nil
		}
	}
	failedDest := filepath.Join(backupDir, "failed")
	if err := os.Rename(dest, failedDest); err != nil {
		return fmt.Errorf("set aside uncommitted install %s: %w", rec.ID, err)
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
		_ = os.Rename(failedDest, dest)
		return err
	}
	if err := os.Rename(backupPkg, dest); err != nil {
		_ = os.Rename(failedDest, dest)
		return fmt.Errorf("restore committed package %s: %w", rec.ID, err)
	}
	return os.RemoveAll(backupDir)
}

func (m *Manager) save() error {
	if err := os.MkdirAll(m.Dir, 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(m.state, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(m.Dir, ".installed-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	fail := func(err error) error {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		return fail(err)
	}
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		return fail(err)
	}
	if err := tmp.Sync(); err != nil {
		return fail(err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, m.statePath()); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}

func (m *Manager) statePath() string {
	return filepath.Join(m.Dir, "installed.json")
}

// Install copies a local package into the store and installs its dependencies
// with the managed Bun runtime. A bun.lock, bun.lockb, or package-lock.json is
// required. Lifecycle scripts are never run.
func (m *Manager) Install(src string, enable bool) (PackageRecord, error) {
	bunLock := hasBunLockfile(src)
	if !bunLock && !fileExists(filepath.Join(src, "package-lock.json")) {
		return PackageRecord{}, fmt.Errorf("a lockfile is required (bun.lock, bun.lockb, or package-lock.json)")
	}
	meta, err := readPackage(src)
	if err != nil {
		return PackageRecord{}, err
	}
	if err := checkAPI(meta.API); err != nil {
		return PackageRecord{}, err
	}
	pkgRoot := filepath.Join(m.Dir, "packages")
	dest := filepath.Join(pkgRoot, meta.ID)
	if rel, err := filepath.Rel(pkgRoot, dest); err != nil || rel == "." || strings.HasPrefix(rel, "..") {
		return PackageRecord{}, fmt.Errorf("invalid package id")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	bun, err := bunruntime.Ensure(ctx)
	if err != nil {
		return PackageRecord{}, fmt.Errorf("bun runtime unavailable: %w", err)
	}
	if err := os.MkdirAll(pkgRoot, 0o700); err != nil {
		return PackageRecord{}, err
	}
	staging, err := os.MkdirTemp(pkgRoot, ".staging-")
	if err != nil {
		return PackageRecord{}, err
	}
	defer os.RemoveAll(staging)
	if err := copyTree(src, staging); err != nil {
		return PackageRecord{}, err
	}
	if err := runBunInstall(ctx, bun, m.Dir, staging, bunLock); err != nil {
		return PackageRecord{}, err
	}
	// Native addons live in dependencies, which exist only after bun install,
	// so the scan runs on the installed tree.
	if err := rejectNative(staging, meta.Permissions); err != nil {
		return PackageRecord{}, err
	}
	sum, _ := fileDigest(filepath.Join(staging, "package.json"))
	rec := PackageRecord{
		ID: meta.ID, Name: meta.Name, Version: meta.Version, Path: dest, Entry: meta.Entry,
		API: meta.API, Enabled: enable, Priority: 100, FailureMode: "fail-open",
		Isolation: meta.Isolation, Permissions: meta.Permissions, Activation: meta.Activation,
		Digest: sum, Match: meta.Match,
	}
	if hasPerm(meta.Permissions, "native") {
		rec.Isolation = "process"
	}
	m.mu.Lock()
	// Move the existing package aside so a failed swap or state save can put it
	// back untouched.
	backupDir := ""
	if _, err := os.Stat(dest); err == nil {
		backupDir, err = os.MkdirTemp(pkgRoot, backupDirPrefix(meta.ID))
		if err != nil {
			m.mu.Unlock()
			return PackageRecord{}, err
		}
		if err := os.Rename(dest, filepath.Join(backupDir, "pkg")); err != nil {
			_ = os.RemoveAll(backupDir)
			m.mu.Unlock()
			return PackageRecord{}, err
		}
	}
	restoreFiles := func() error {
		var errs []error
		// Detach the newly installed tree before restoring the backup. A
		// successful rename reuses the staging path, so the deferred cleanup
		// removes the failed tree once Install returns.
		_ = os.RemoveAll(staging)
		if err := os.Rename(dest, staging); err != nil && !os.IsNotExist(err) {
			errs = append(errs, fmt.Errorf("detach failed package: %w", err))
			if backupDir != "" {
				// Refuse to delete the backup when its destination is still
				// occupied; leave both trees for inspection.
				return errors.Join(errs...)
			}
		}
		if backupDir != "" {
			if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
				errs = append(errs, fmt.Errorf("prepare package destination: %w", err))
				return errors.Join(errs...)
			}
			if err := os.Rename(filepath.Join(backupDir, "pkg"), dest); err != nil {
				errs = append(errs, fmt.Errorf("restore previous package: %w", err))
				// Never remove backupDir when restore did not succeed.
				return errors.Join(errs...)
			}
			if err := os.RemoveAll(backupDir); err != nil {
				errs = append(errs, fmt.Errorf("remove package backup: %w", err))
			}
			return errors.Join(errs...)
		}
		if err := os.RemoveAll(dest); err != nil {
			errs = append(errs, fmt.Errorf("remove failed package: %w", err))
		}
		return errors.Join(errs...)
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
		if rollbackErr := restoreFiles(); rollbackErr != nil {
			err = errors.Join(err, fmt.Errorf("rollback failed: %w", rollbackErr))
		}
		m.mu.Unlock()
		return PackageRecord{}, err
	}
	if err := os.Rename(staging, dest); err != nil {
		if rollbackErr := restoreFiles(); rollbackErr != nil {
			err = errors.Join(err, fmt.Errorf("rollback failed: %w", rollbackErr))
		}
		m.mu.Unlock()
		return PackageRecord{}, err
	}
	prevPackages := append([]PackageRecord(nil), m.state.Packages...)
	prevProviders, hadPrevProviders := m.state.Providers[rec.ID]
	prevRuntime, hadPrevRuntime := m.state.ProviderRuntime[rec.ID]
	if m.state.Providers == nil {
		m.state.Providers = make(map[string][]provider.ProviderSpec)
	}
	if m.state.ProviderRuntime == nil {
		m.state.ProviderRuntime = make(map[string]map[string]ProviderRuntime)
	}
	m.state.Providers[rec.ID] = meta.Providers
	if len(meta.ProviderRuntime) > 0 {
		m.state.ProviderRuntime[rec.ID] = meta.ProviderRuntime
	} else {
		delete(m.state.ProviderRuntime, rec.ID)
	}
	replaced := false
	for i := range m.state.Packages {
		if m.state.Packages[i].ID == rec.ID {
			m.state.Packages[i] = rec
			replaced = true
		}
	}
	if !replaced {
		m.state.Packages = append(m.state.Packages, rec)
	}
	restoreState := func() {
		m.state.Packages = prevPackages
		if hadPrevProviders {
			m.state.Providers[rec.ID] = prevProviders
		} else {
			delete(m.state.Providers, rec.ID)
		}
		if hadPrevRuntime {
			m.state.ProviderRuntime[rec.ID] = prevRuntime
		} else {
			delete(m.state.ProviderRuntime, rec.ID)
		}
	}
	reg := m.reg
	if reg != nil {
		if enable {
			if err := reg.ReplacePluginModules(rec.ID, m.buildModulesLocked(rec.ID)); err != nil {
				restoreState()
				if rollbackErr := restoreFiles(); rollbackErr != nil {
					err = errors.Join(err, fmt.Errorf("rollback failed: %w", rollbackErr))
				}
				m.mu.Unlock()
				return PackageRecord{}, err
			}
		} else {
			reg.UnregisterPlugin(rec.ID)
		}
	}
	if err := m.save(); err != nil {
		restoreState()
		if rollbackErr := restoreFiles(); rollbackErr != nil {
			err = errors.Join(err, fmt.Errorf("rollback failed: %w", rollbackErr))
		}
		if reg != nil {
			prevPkg := m.packageByID(rec.ID)
			if prevPkg != nil && prevPkg.Enabled {
				if regErr := reg.ReplacePluginModules(rec.ID, m.buildModulesLocked(rec.ID)); regErr != nil {
					err = errors.Join(err, fmt.Errorf("rollback registration failed: %w", regErr))
				}
			} else {
				reg.UnregisterPlugin(rec.ID)
			}
		}
		m.mu.Unlock()
		return PackageRecord{}, err
	}
	_ = os.RemoveAll(backupDir)
	m.mu.Unlock()
	if replaced || !enable {
		m.deactivateIfRunning(rec.ID)
	}
	m.notifyProviderSync()
	return rec, nil
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

func hasBunLockfile(src string) bool {
	return fileExists(filepath.Join(src, "bun.lock")) || fileExists(filepath.Join(src, "bun.lockb"))
}

// runBunInstall installs dependencies in staging with a private cache and home
// directory so the user's Bun state is never read or written. Lifecycle
// scripts are disabled for both the package and its dependencies.
func runBunInstall(ctx context.Context, bun, storeDir, staging string, frozen bool) error {
	cacheDir := filepath.Join(storeDir, "bun-cache")
	homeDir := filepath.Join(storeDir, "bun-home")
	for _, dir := range []string{cacheDir, homeDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
	}
	args := []string{"install", "--ignore-scripts"}
	if frozen {
		args = append(args, "--frozen-lockfile")
	}
	cmd := exec.CommandContext(ctx, bun, args...)
	cmd.Dir = staging
	cmd.Env = []string{
		"PATH=/usr/bin:/bin:/usr/sbin:/sbin",
		"HOME=" + homeDir,
		"BUN_INSTALL_CACHE_DIR=" + cacheDir,
		"npm_config_ignore_scripts=true",
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		if msg := strings.TrimSpace(string(out)); msg != "" {
			return fmt.Errorf("bun install failed: %w: %s", err, msg)
		}
		return fmt.Errorf("bun install failed: %w", err)
	}
	return nil
}

// SetEnabled enables or disables an installed plugin, syncing its providers and
// terminating its worker when disabled.
func (m *Manager) SetEnabled(id string, enabled bool) error {
	m.mu.Lock()
	pkg := m.packageByID(id)
	if pkg == nil {
		m.mu.Unlock()
		return fmt.Errorf("plugin %q is not installed", id)
	}
	prevEnabled := pkg.Enabled
	pkg.Enabled = enabled
	reg := m.reg
	if reg != nil {
		if enabled {
			if err := reg.ReplacePluginModules(id, m.buildModulesLocked(id)); err != nil {
				pkg.Enabled = prevEnabled
				m.mu.Unlock()
				return err
			}
		} else {
			reg.UnregisterPlugin(id)
		}
	}
	if err := m.save(); err != nil {
		pkg.Enabled = prevEnabled
		if reg != nil {
			if prevEnabled {
				_ = reg.ReplacePluginModules(id, m.buildModulesLocked(id))
			} else {
				reg.UnregisterPlugin(id)
			}
		}
		m.mu.Unlock()
		return err
	}
	m.mu.Unlock()
	if !enabled {
		m.deactivateIfRunning(id)
	}
	m.notifyProviderSync()
	return nil
}

// Uninstall removes a package and its instances.
func (m *Manager) Uninstall(id string) error {
	m.mu.Lock()
	prevPackages := append([]PackageRecord(nil), m.state.Packages...)
	prevInstances := append([]InstanceRecord(nil), m.state.Instances...)
	prevProviders, hadPrevProviders := m.state.Providers[id]
	prevRuntime, hadPrevRuntime := m.state.ProviderRuntime[id]
	var path string
	next := make([]PackageRecord, 0, len(m.state.Packages))
	for _, p := range m.state.Packages {
		if p.ID == id {
			path = p.Path
			continue
		}
		next = append(next, p)
	}
	m.state.Packages = next
	delete(m.state.Providers, id)
	delete(m.state.ProviderRuntime, id)
	inst := make([]InstanceRecord, 0, len(m.state.Instances))
	for _, in := range m.state.Instances {
		if in.Plugin != id {
			inst = append(inst, in)
		}
	}
	m.state.Instances = inst
	if err := m.save(); err != nil {
		m.state.Packages = prevPackages
		m.state.Instances = prevInstances
		if hadPrevProviders {
			m.state.Providers[id] = prevProviders
		}
		if hadPrevRuntime {
			m.state.ProviderRuntime[id] = prevRuntime
		}
		m.mu.Unlock()
		return err
	}
	reg := m.reg
	m.mu.Unlock()
	if reg != nil {
		reg.UnregisterPlugin(id)
	}
	m.deactivateIfRunning(id)
	if path != "" {
		_ = os.RemoveAll(path)
	}
	m.notifyProviderSync()
	return nil
}

// AddInstance records a named instance. Credential values are file names, not secrets.
func (m *Manager) AddInstance(pluginID, name string, config map[string]any, creds map[string]string) error {
	if name == "" || pluginID == "" {
		return fmt.Errorf("plugin and instance are required")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.packageByID(pluginID) == nil {
		return fmt.Errorf("plugin is not installed")
	}
	for _, v := range creds {
		if strings.Contains(v, "/") || strings.Contains(v, "..") {
			return fmt.Errorf("credential ref is a file name")
		}
	}
	rec := InstanceRecord{Plugin: pluginID, Name: name, Enabled: true, Config: config, Credentials: creds}
	for i := range m.state.Instances {
		if m.state.Instances[i].Plugin == pluginID && m.state.Instances[i].Name == name {
			m.state.Instances[i] = rec
			return m.save()
		}
	}
	m.state.Instances = append(m.state.Instances, rec)
	return m.save()
}

func (m *Manager) SetInstanceEnabled(pluginID, name string, enabled bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.state.Instances {
		if m.state.Instances[i].Plugin == pluginID && m.state.Instances[i].Name == name {
			m.state.Instances[i].Enabled = enabled
			return m.save()
		}
	}
	return fmt.Errorf("instance not found")
}

func (m *Manager) RemoveInstance(pluginID, name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	next := m.state.Instances[:0]
	found := false
	for _, in := range m.state.Instances {
		if in.Plugin == pluginID && in.Name == name {
			found = true
			continue
		}
		next = append(next, in)
	}
	if !found {
		return fmt.Errorf("instance not found")
	}
	m.state.Instances = next
	return m.save()
}

func (m *Manager) packageByID(id string) *PackageRecord {
	for i := range m.state.Packages {
		if m.state.Packages[i].ID == id {
			return &m.state.Packages[i]
		}
	}
	return nil
}

func (m *Manager) instanceByName(pluginID, name string) *InstanceRecord {
	for i := range m.state.Instances {
		if m.state.Instances[i].Plugin == pluginID && m.state.Instances[i].Name == name {
			return &m.state.Instances[i]
		}
	}
	return nil
}

type packageMeta struct {
	ID              string
	Name            string
	Version         string
	Entry           string
	API             string
	Isolation       string
	Permissions     []string
	Activation      []string
	Match           Match
	Providers       []provider.ProviderSpec
	ProviderRuntime map[string]ProviderRuntime
}

type rawProviderDecl struct {
	provider.ProviderSpec
	ProviderRuntime
}

func validateQuotaProbeSpec(providerID string, qp *QuotaProbeSpec) error {
	if qp == nil {
		return nil
	}
	u, err := url.Parse(strings.TrimSpace(qp.Endpoint))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.Fragment != "" {
		return fmt.Errorf("provider %q has invalid quotaProbe.endpoint", providerID)
	}
	if qp.Method != "" {
		m := strings.ToUpper(strings.TrimSpace(qp.Method))
		if m != "GET" && m != "POST" {
			return fmt.Errorf("provider %q has invalid quotaProbe.method %q", providerID, qp.Method)
		}
		qp.Method = m
	}
	if qp.AuthHeader != "" && !validHeaderName(qp.AuthHeader) {
		return fmt.Errorf("provider %q has invalid quotaProbe.authHeader %q", providerID, qp.AuthHeader)
	}
	return nil
}

func validateSupportedResetScopes(providerID string, raw []string) ([]string, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	seen := make(map[string]struct{}, len(raw))
	out := make([]string, 0, len(raw))
	for _, scope := range raw {
		if !validResetScopeIdentifier(scope) {
			return nil, fmt.Errorf("provider %q has invalid supportedResetScopes entry %q", providerID, scope)
		}
		if _, dup := seen[scope]; dup {
			continue
		}
		seen[scope] = struct{}{}
		out = append(out, scope)
	}
	return out, nil
}

func validHeaderName(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("!#$%&'*+-.^_`|~", c)) {
			return false
		}
	}
	return true
}

func readPackage(dir string) (packageMeta, error) {
	b, err := os.ReadFile(filepath.Join(dir, "package.json"))
	if err != nil {
		return packageMeta{}, fmt.Errorf("package.json is missing")
	}
	var raw struct {
		Name    string `json:"name"`
		Version string `json:"version"`
		Crabbro struct {
			ID          string            `json:"id"`
			API         string            `json:"api"`
			Entry       string            `json:"entry"`
			Isolation   string            `json:"isolation"`
			Permissions []string          `json:"permissions"`
			Activation  []string          `json:"activation"`
			Match       Match             `json:"match"`
			Providers   []rawProviderDecl `json:"providers"`
		} `json:"crabbro"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return packageMeta{}, fmt.Errorf("package.json is not valid JSON")
	}
	id := raw.Crabbro.ID
	if id == "" {
		id = raw.Name
	}
	if !packageIDPattern.MatchString(id) {
		return packageMeta{}, fmt.Errorf("package id must be an npm package name")
	}
	for _, perm := range raw.Crabbro.Permissions {
		if !knownPermissions[perm] {
			return packageMeta{}, fmt.Errorf("unknown permission %q", perm)
		}
	}
	registry := provider.NewRegistry()
	specs := make([]provider.ProviderSpec, 0, len(raw.Crabbro.Providers))
	runtimes := make(map[string]ProviderRuntime, len(raw.Crabbro.Providers))
	for _, decl := range raw.Crabbro.Providers {
		p := decl.ProviderSpec
		if err := registry.RegisterPluginProvider(id, p); err != nil {
			return packageMeta{}, fmt.Errorf("invalid provider declaration: %w", err)
		}
		rt := decl.ProviderRuntime
		if err := validateQuotaProbeSpec(p.ID, rt.QuotaProbe); err != nil {
			return packageMeta{}, fmt.Errorf("invalid provider declaration: %w", err)
		}
		scopes, err := validateSupportedResetScopes(p.ID, rt.SupportedResetScopes)
		if err != nil {
			return packageMeta{}, fmt.Errorf("invalid provider declaration: %w", err)
		}
		rt.SupportedResetScopes = scopes
		specs = append(specs, p)
		if rt.HasAttemptHook || rt.HasQuotaProbe || rt.HasAuthHook || rt.QuotaProbe != nil || len(rt.SupportedResetScopes) > 0 {
			runtimes[p.ID] = rt
		}
	}
	entry := raw.Crabbro.Entry
	if entry == "" || strings.Contains(entry, "..") || filepath.IsAbs(entry) {
		return packageMeta{}, fmt.Errorf("crabbro.entry is required and must be a relative path")
	}
	if _, err := os.Stat(filepath.Join(dir, entry)); err != nil {
		return packageMeta{}, fmt.Errorf("plugin entry is missing")
	}
	iso := raw.Crabbro.Isolation
	if iso == "" {
		iso = "worker"
	}
	act := raw.Crabbro.Activation
	if len(act) == 0 {
		act = []string{"onRequest"}
	}
	return packageMeta{
		ID: id, Name: raw.Name, Version: raw.Version, Entry: entry, API: raw.Crabbro.API,
		Isolation: iso, Permissions: raw.Crabbro.Permissions, Activation: act, Match: raw.Crabbro.Match,
		Providers: specs, ProviderRuntime: runtimes,
	}, nil
}

func checkAPI(v string) error {
	parts := strings.Split(v, ".")
	if len(parts) < 2 || parts[0] != "1" {
		return fmt.Errorf("plugin api major must be 1")
	}
	return nil
}

func rejectNative(dir string, perms []string) error {
	if hasPerm(perms, "native") {
		return nil
	}
	err := filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return nil
		}
		if strings.HasSuffix(path, ".node") {
			return fmt.Errorf("native addon refused")
		}
		return nil
	})
	return err
}

func hasPerm(perms []string, want string) bool {
	for _, p := range perms {
		if p == want {
			return true
		}
	}
	return false
}

func copyTree(src, dest string) error {
	return filepath.Walk(src, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return os.MkdirAll(dest, 0o700)
		}
		base := filepath.Base(path)
		if base == "node_modules" || base == ".git" || strings.HasPrefix(base, ".") {
			if info.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("symlink refused")
		}
		target := filepath.Join(dest, rel)
		if info.IsDir() {
			return os.MkdirAll(target, 0o700)
		}
		return copyFile(path, target)
	})
}

func copyFile(src, dest string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
		return err
	}
	out, err := os.OpenFile(dest, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer out.Close()
	_, err = io.Copy(out, in)
	return err
}

func fileDigest(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
