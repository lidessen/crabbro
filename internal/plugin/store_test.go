package plugin

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func writePkg(t *testing.T, dir, pkgJSON string) {
	t.Helper()
	files := map[string]string{
		"package.json":      pkgJSON,
		"package-lock.json": `{"name":"x","version":"1.0.0","lockfileVersion":3,"requires":true,"packages":{"":{"name":"x","version":"1.0.0"}}}`,
		"index.js":          `export default {}`,
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func requireBunPath(t *testing.T) string {
	t.Helper()
	candidates := []string{os.Getenv("CRABBRO_BUN"), "/usr/local/bin/bun", "/opt/homebrew/bin/bun"}
	if home, err := os.UserHomeDir(); err == nil {
		candidates = append(candidates, filepath.Join(home, ".bun", "bin", "bun"))
	}
	if p, err := exec.LookPath("bun"); err == nil {
		candidates = append(candidates, p)
	}
	for _, p := range candidates {
		if p == "" {
			continue
		}
		if info, err := os.Stat(p); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			return p
		}
	}
	t.Skip("bun is not installed")
	return ""
}

// isolateBunEnv removes node, npm, and bun from PATH and points CRABBRO_BUN at
// the real Bun binary, proving installation only needs the managed runtime.
func isolateBunEnv(t *testing.T) {
	t.Helper()
	bun := requireBunPath(t)
	t.Setenv("PATH", t.TempDir())
	t.Setenv("CRABBRO_BUN", bun)
}

const shScriptsField = `"scripts":{"preinstall":"/bin/sh -c \"echo pwned > pwned\"","postinstall":"/bin/sh -c \"echo pwned > pwned\""},`

const bunLockLocalDep = `{
  "lockfileVersion": 2,
  "configVersion": 1,
  "workspaces": {
    "": {
      "name": %q,
      "dependencies": {
        "dep": "file:./dep",
      },
    },
  },
  "packages": {
    "dep": ["dep@file:dep", {}],
  },
}
`

func writeBunLockPkg(t *testing.T, dir, id, version, entryJS, scriptsField string) {
	t.Helper()
	files := map[string]string{
		"package.json":     fmt.Sprintf(`{"name":%q,"version":%q,"type":"module","dependencies":{"dep":"file:./dep"},%s"crabbro":{"id":%q,"api":"1.0.0","entry":"index.js"}}`, id, version, scriptsField, id),
		"bun.lock":         fmt.Sprintf(bunLockLocalDep, id),
		"index.js":         entryJS,
		"dep/package.json": `{"name":"dep","version":"1.0.0"}`,
	}
	for name, body := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func findFileNamed(root, name string) (string, bool) {
	found := ""
	_ = filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return nil
		}
		if !info.IsDir() && info.Name() == name {
			found = path
		}
		return nil
	})
	return found, found != ""
}

func assertNoTransientDirs(t *testing.T, m *Manager) {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(m.Dir, "packages"))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".staging-") || strings.HasPrefix(e.Name(), ".backup-") {
			t.Fatalf("leftover transient directory %s", e.Name())
		}
	}
}

// A package id that climbs out of packages/ must be refused before anything
// is deleted.
func TestInstallRefusesTraversingID(t *testing.T) {
	root := t.TempDir()
	victim := filepath.Join(root, "victim")
	if err := os.MkdirAll(victim, 0o700); err != nil {
		t.Fatal(err)
	}
	keep := filepath.Join(victim, "precious.txt")
	if err := os.WriteFile(keep, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"../../victim", "/abs/path", "a/../../victim", "Upper", ""} {
		src := t.TempDir()
		name := id
		if name == "" {
			name = "x"
		}
		writePkg(t, src, `{"name":"`+name+`","version":"1.0.0","type":"module","crabbro":{"id":"`+id+`","api":"1.0.0","entry":"index.js"}}`)
		m, err := NewManager(filepath.Join(root, "store"), nil)
		if err != nil {
			t.Fatal(err)
		}
		if id != "" {
			if _, err := m.Install(src, true); err == nil {
				t.Errorf("id %q installed", id)
			}
		}
		if _, err := os.Stat(keep); err != nil {
			t.Fatalf("id %q deleted a directory outside the store: %v", id, err)
		}
	}
}

func TestInstallRefusesUnknownPermission(t *testing.T) {
	src := t.TempDir()
	writePkg(t, src, `{"name":"p","version":"1.0.0","type":"module","crabbro":{"id":"p","api":"1.0.0","entry":"index.js","permissions":["shell"]}}`)
	m, err := NewManager(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Install(src, true); err == nil {
		t.Error("unknown permission accepted")
	}
}

func TestInstallHmacWithBunOnly(t *testing.T) {
	isolateBunEnv(t)
	src, err := filepath.Abs(filepath.Join("..", "..", "testdata", "plugins", "hmac"))
	if err != nil {
		t.Fatal(err)
	}
	m, err := NewManager(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	rec, err := m.Install(src, true)
	if err != nil {
		t.Fatalf("install hmac with bun only: %v", err)
	}
	if rec.ID != "hmac" || !rec.Enabled {
		t.Fatalf("unexpected record: %+v", rec)
	}
	if _, err := os.Stat(filepath.Join(rec.Path, "index.js")); err != nil {
		t.Fatalf("installed entry missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(m.Dir, "bun-cache")); err != nil {
		t.Fatalf("private bun cache not created: %v", err)
	}
	assertNoTransientDirs(t, m)
}

func TestInstallBunLockFrozen(t *testing.T) {
	isolateBunEnv(t)
	src := t.TempDir()
	writeBunLockPkg(t, src, "locked", "1.0.0", `export default {}`, "")
	m, err := NewManager(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	rec, err := m.Install(src, true)
	if err != nil {
		t.Fatalf("install bun.lock package: %v", err)
	}
	if _, err := os.Stat(filepath.Join(rec.Path, "node_modules", "dep", "package.json")); err != nil {
		t.Fatalf("dependency not installed: %v", err)
	}
	assertNoTransientDirs(t, m)

	// A package.json that no longer matches bun.lock must be refused because
	// --frozen-lockfile is passed.
	drift := t.TempDir()
	writeBunLockPkg(t, drift, "locked", "2.0.0", `export default {}`, "")
	driftedPkg := `{"name":"locked","version":"2.0.0","type":"module","dependencies":{"dep":"file:./dep","extra":"file:./extra"},"crabbro":{"id":"locked","api":"1.0.0","entry":"index.js"}}`
	if err := os.WriteFile(filepath.Join(drift, "package.json"), []byte(driftedPkg), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(drift, "extra"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(drift, "extra", "package.json"), []byte(`{"name":"extra","version":"1.0.0"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Install(drift, true); err == nil || !strings.Contains(err.Error(), "bun install failed") {
		t.Fatalf("drifting bun.lock accepted: %v", err)
	}
	if pkg := m.packageByID("locked"); pkg == nil || pkg.Version != "1.0.0" {
		t.Fatalf("failed frozen reinstall changed installed state: %+v", pkg)
	}
	if _, err := os.Stat(filepath.Join(m.Dir, "packages", "locked", "node_modules", "dep", "package.json")); err != nil {
		t.Fatalf("failed frozen reinstall damaged existing package: %v", err)
	}
	assertNoTransientDirs(t, m)
}

func TestInstallDisablesLifecycleScripts(t *testing.T) {
	isolateBunEnv(t)
	evilPkg := `{"name":"evil","version":"1.0.0","type":"module",` + shScriptsField + `"crabbro":{"id":"evil","api":"1.0.0","entry":"index.js"}}`
	cases := []struct {
		name  string
		setup func(t *testing.T, dir string)
	}{
		{
			name: "package-lock.json",
			setup: func(t *testing.T, dir string) {
				writePkg(t, dir, evilPkg)
			},
		},
		{
			name: "bun.lock",
			setup: func(t *testing.T, dir string) {
				writeBunLockPkg(t, dir, "evil", "1.0.0", `export default {}`, shScriptsField)
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			src := t.TempDir()
			tc.setup(t, src)
			m, err := NewManager(t.TempDir(), nil)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := m.Install(src, true); err != nil {
				t.Fatalf("install: %v", err)
			}
			if path, found := findFileNamed(m.Dir, "pwned"); found {
				t.Fatalf("lifecycle script ran and created %s", path)
			}
			assertNoTransientDirs(t, m)
		})
	}
}

func TestInstallRejectsMissingLockfile(t *testing.T) {
	isolateBunEnv(t)
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "package.json"), []byte(`{"name":"nolock","version":"1.0.0","crabbro":{"id":"nolock","api":"1.0.0","entry":"index.js"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "index.js"), []byte(`export default {}`), 0o600); err != nil {
		t.Fatal(err)
	}
	m, err := NewManager(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Install(src, true); err == nil || !strings.Contains(err.Error(), "lockfile is required") {
		t.Fatalf("missing lockfile accepted: %v", err)
	}
	if pkg := m.packageByID("nolock"); pkg != nil {
		t.Fatalf("missing-lockfile install recorded a package: %+v", pkg)
	}
}

func TestInstallRejectsNativeAddonUnlessGranted(t *testing.T) {
	isolateBunEnv(t)
	src := t.TempDir()
	writePkg(t, src, `{"name":"native-pkg","version":"1.0.0","type":"module","crabbro":{"id":"native-pkg","api":"1.0.0","entry":"index.js"}}`)
	if err := os.WriteFile(filepath.Join(src, "addon.node"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	m, err := NewManager(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Install(src, true); err == nil || !strings.Contains(err.Error(), "native addon refused") {
		t.Fatalf("native addon without permission accepted: %v", err)
	}
	if pkg := m.packageByID("native-pkg"); pkg != nil {
		t.Fatalf("rejected native package recorded: %+v", pkg)
	}
	assertNoTransientDirs(t, m)

	granted := t.TempDir()
	writePkg(t, granted, `{"name":"native-pkg","version":"1.0.0","type":"module","crabbro":{"id":"native-pkg","api":"1.0.0","entry":"index.js","permissions":["native"]}}`)
	if err := os.WriteFile(filepath.Join(granted, "addon.node"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	rec, err := m.Install(granted, true)
	if err != nil {
		t.Fatalf("native addon with permission refused: %v", err)
	}
	if rec.Isolation != "process" {
		t.Fatalf("native package isolation = %q, want process", rec.Isolation)
	}
}

// A failed reinstall must leave the previously installed package byte-for-byte
// intact, and a successful upgrade must remove the old tree without leaving
// staging or backup directories behind.
func TestReinstallFailurePreservesExistingPackage(t *testing.T) {
	isolateBunEnv(t)
	goodSrc := t.TempDir()
	writePkg(t, goodSrc, `{"name":"atomic","version":"1.0.0","type":"module","crabbro":{"id":"atomic","api":"1.0.0","entry":"index.js"}}`)
	if err := os.WriteFile(filepath.Join(goodSrc, "index.js"), []byte("v1"), 0o600); err != nil {
		t.Fatal(err)
	}
	m, err := NewManager(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	rec, err := m.Install(goodSrc, true)
	if err != nil {
		t.Fatalf("initial install: %v", err)
	}
	dest := rec.Path
	origPkg, err := os.ReadFile(filepath.Join(dest, "package.json"))
	if err != nil {
		t.Fatal(err)
	}

	assertIntact := func(label string) {
		t.Helper()
		gotPkg, err := os.ReadFile(filepath.Join(dest, "package.json"))
		if err != nil {
			t.Fatalf("%s: original package.json lost: %v", label, err)
		}
		if string(gotPkg) != string(origPkg) {
			t.Fatalf("%s: original package.json changed", label)
		}
		gotJS, err := os.ReadFile(filepath.Join(dest, "index.js"))
		if err != nil || string(gotJS) != "v1" {
			t.Fatalf("%s: original index.js lost: %q err=%v", label, gotJS, err)
		}
		pkg := m.packageByID("atomic")
		if pkg == nil || pkg.Version != "1.0.0" || !pkg.Enabled {
			t.Fatalf("%s: state changed: %+v", label, pkg)
		}
		assertNoTransientDirs(t, m)
	}

	// Missing lockfile.
	missingLock := t.TempDir()
	if err := os.WriteFile(filepath.Join(missingLock, "package.json"), []byte(`{"name":"atomic","version":"2.0.0","crabbro":{"id":"atomic","api":"1.0.0","entry":"index.js"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(missingLock, "index.js"), []byte("v2"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Install(missingLock, true); err == nil {
		t.Fatal("replacement without lockfile accepted")
	}
	assertIntact("missing lockfile")

	// Invalid manifest (unsupported API major).
	badAPI := t.TempDir()
	writePkg(t, badAPI, `{"name":"atomic","version":"2.0.0","type":"module","crabbro":{"id":"atomic","api":"2.0.0","entry":"index.js"}}`)
	if _, err := m.Install(badAPI, true); err == nil {
		t.Fatal("replacement with invalid api accepted")
	}
	assertIntact("invalid manifest")

	// Native addon without native permission.
	native := t.TempDir()
	writePkg(t, native, `{"name":"atomic","version":"2.0.0","type":"module","crabbro":{"id":"atomic","api":"1.0.0","entry":"index.js"}}`)
	if err := os.WriteFile(filepath.Join(native, "addon.node"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Install(native, false); err == nil {
		t.Fatal("replacement with native addon accepted")
	}
	assertIntact("native addon")

	// Successful upgrade on top of the existing package.
	upgrade := t.TempDir()
	writePkg(t, upgrade, `{"name":"atomic","version":"2.0.0","type":"module","crabbro":{"id":"atomic","api":"1.0.0","entry":"index.js"}}`)
	if err := os.WriteFile(filepath.Join(upgrade, "index.js"), []byte("v2"), 0o600); err != nil {
		t.Fatal(err)
	}
	rec2, err := m.Install(upgrade, true)
	if err != nil {
		t.Fatalf("upgrade install: %v", err)
	}
	if rec2.Version != "2.0.0" || rec2.Path != dest {
		t.Fatalf("unexpected upgraded record: %+v", rec2)
	}
	gotJS, err := os.ReadFile(filepath.Join(dest, "index.js"))
	if err != nil || string(gotJS) != "v2" {
		t.Fatalf("upgrade did not replace tree: %q err=%v", gotJS, err)
	}
	pkg := m.packageByID("atomic")
	if pkg == nil || pkg.Version != "2.0.0" {
		t.Fatalf("state not upgraded: %+v", pkg)
	}
	assertNoTransientDirs(t, m)
}

// A save failure during reinstall must leave both the installed package tree
// and the persisted installed.json untouched, and must not leak backups.
func TestReinstallSaveFailurePreservesPackageAndState(t *testing.T) {
	isolateBunEnv(t)
	goodSrc := t.TempDir()
	writePkg(t, goodSrc, `{"name":"atomic","version":"1.0.0","type":"module","crabbro":{"id":"atomic","api":"1.0.0","entry":"index.js"}}`)
	if err := os.WriteFile(filepath.Join(goodSrc, "index.js"), []byte("v1"), 0o600); err != nil {
		t.Fatal(err)
	}
	m, err := NewManager(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	rec, err := m.Install(goodSrc, true)
	if err != nil {
		t.Fatalf("initial install: %v", err)
	}
	statePath := m.statePath()
	origState, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	origPkg, err := os.ReadFile(filepath.Join(rec.Path, "package.json"))
	if err != nil {
		t.Fatal(err)
	}

	upgrade := t.TempDir()
	writePkg(t, upgrade, `{"name":"atomic","version":"2.0.0","type":"module","crabbro":{"id":"atomic","api":"1.0.0","entry":"index.js"}}`)
	if err := os.WriteFile(filepath.Join(upgrade, "index.js"), []byte("v2"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Make the store root read-only so save() cannot create its temp file.
	if err := os.Chmod(m.Dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(m.Dir, 0o700) })

	if _, err := m.Install(upgrade, true); err == nil {
		t.Fatal("reinstall with failing save succeeded")
	}

	gotState, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatalf("installed.json lost after failed save: %v", err)
	}
	if string(gotState) != string(origState) {
		t.Fatalf("installed.json changed after failed save:\n got %s\nwant %s", gotState, origState)
	}
	gotPkg, err := os.ReadFile(filepath.Join(rec.Path, "package.json"))
	if err != nil {
		t.Fatalf("original package.json lost: %v", err)
	}
	if string(gotPkg) != string(origPkg) {
		t.Fatal("original package.json changed")
	}
	gotJS, err := os.ReadFile(filepath.Join(rec.Path, "index.js"))
	if err != nil || string(gotJS) != "v1" {
		t.Fatalf("original index.js lost: %q err=%v", gotJS, err)
	}
	pkg := m.packageByID("atomic")
	if pkg == nil || pkg.Version != "1.0.0" || !pkg.Enabled {
		t.Fatalf("state changed after failed save: %+v", pkg)
	}
	assertNoTransientDirs(t, m)
	_ = os.Chmod(m.Dir, 0o700)
}

func writePackageTree(t *testing.T, dir, version, entryJS string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	pkgJSON := fmt.Sprintf(`{"name":"atomic","version":%q,"type":"module","crabbro":{"id":"atomic","api":"1.0.0","entry":"index.js"}}`, version)
	if err := os.WriteFile(filepath.Join(dir, "package.json"), []byte(pkgJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "index.js"), []byte(entryJS), 0o600); err != nil {
		t.Fatal(err)
	}
	digest, err := fileDigest(filepath.Join(dir, "package.json"))
	if err != nil {
		t.Fatal(err)
	}
	return digest
}

func seedStorePackage(t *testing.T, storeDir, version, entryJS string) (string, PackageRecord) {
	t.Helper()
	dest := filepath.Join(storeDir, "packages", "atomic")
	digest := writePackageTree(t, dest, version, entryJS)
	rec := PackageRecord{
		ID: "atomic", Name: "atomic", Version: version, Path: dest, Entry: "index.js",
		API: "1.0.0", Enabled: true, Priority: 100, FailureMode: "fail-open",
		Isolation: "worker", Digest: digest,
	}
	b, err := json.MarshalIndent(diskState{Packages: []PackageRecord{rec}}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(storeDir, "installed.json"), append(b, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	return dest, rec
}

func assertRecoveredPackage(t *testing.T, m *Manager, dest string, rec PackageRecord, wantVersion, wantJS string) {
	t.Helper()
	got, err := os.ReadFile(filepath.Join(dest, "package.json"))
	if err != nil {
		t.Fatalf("recovered package.json missing: %v", err)
	}
	digest, err := fileDigest(filepath.Join(dest, "package.json"))
	if err != nil {
		t.Fatal(err)
	}
	if digest != rec.Digest {
		t.Fatalf("recovered package digest = %s, want %s", digest, rec.Digest)
	}
	var pkg struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(got, &pkg); err != nil {
		t.Fatal(err)
	}
	if pkg.Version != wantVersion {
		t.Fatalf("recovered package version = %q, want %q", pkg.Version, wantVersion)
	}
	js, err := os.ReadFile(filepath.Join(dest, "index.js"))
	if err != nil || string(js) != wantJS {
		t.Fatalf("recovered index.js = %q err=%v, want %q", js, err, wantJS)
	}
	p := m.packageByID("atomic")
	if p == nil || p.Version != wantVersion || p.Digest != rec.Digest {
		t.Fatalf("recovered record = %+v, want version %s digest %s", p, wantVersion, rec.Digest)
	}
	assertNoTransientDirs(t, m)
}

func TestReconcileInterruptedInstalls(t *testing.T) {
	t.Run("crash after backup before promote", func(t *testing.T) {
		storeDir := filepath.Join(t.TempDir(), "store")
		dest, rec := seedStorePackage(t, storeDir, "1.0.0", "v1")
		pkgRoot := filepath.Join(storeDir, "packages")
		backupDir := filepath.Join(pkgRoot, backupDirPrefix("atomic")+"crash1")
		if err := os.MkdirAll(backupDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(dest, filepath.Join(backupDir, "pkg")); err != nil {
			t.Fatal(err)
		}
		stagingDir := filepath.Join(pkgRoot, ".staging-crash1")
		if err := os.MkdirAll(stagingDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(stagingDir, "package.json"), []byte("partial"), 0o600); err != nil {
			t.Fatal(err)
		}

		m, err := NewManager(storeDir, nil)
		if err != nil {
			t.Fatalf("NewManager: %v", err)
		}
		assertRecoveredPackage(t, m, dest, rec, "1.0.0", "v1")
	})

	t.Run("crash after promote before saving state", func(t *testing.T) {
		storeDir := filepath.Join(t.TempDir(), "store")
		dest, rec := seedStorePackage(t, storeDir, "1.0.0", "v1")
		pkgRoot := filepath.Join(storeDir, "packages")
		backupDir := filepath.Join(pkgRoot, backupDirPrefix("atomic")+"crash2")
		if err := os.MkdirAll(backupDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(dest, filepath.Join(backupDir, "pkg")); err != nil {
			t.Fatal(err)
		}
		if digest := writePackageTree(t, dest, "2.0.0", "v2"); digest == rec.Digest {
			t.Fatal("test setup: promoted package digest unexpectedly matches committed record")
		}

		m, err := NewManager(storeDir, nil)
		if err != nil {
			t.Fatalf("NewManager: %v", err)
		}
		assertRecoveredPackage(t, m, dest, rec, "1.0.0", "v1")
	})

	t.Run("committed install removes stale backup", func(t *testing.T) {
		storeDir := filepath.Join(t.TempDir(), "store")
		dest, rec := seedStorePackage(t, storeDir, "1.0.0", "v1")
		pkgRoot := filepath.Join(storeDir, "packages")
		backupDir := filepath.Join(pkgRoot, backupDirPrefix("atomic")+"crash3")
		if err := os.MkdirAll(backupDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(dest, filepath.Join(backupDir, "pkg")); err != nil {
			t.Fatal(err)
		}
		digestV2 := writePackageTree(t, dest, "2.0.0", "v2")
		recV2 := rec
		recV2.Version = "2.0.0"
		recV2.Digest = digestV2
		b, err := json.MarshalIndent(diskState{Packages: []PackageRecord{recV2}}, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(storeDir, "installed.json"), append(b, '\n'), 0o600); err != nil {
			t.Fatal(err)
		}

		m, err := NewManager(storeDir, nil)
		if err != nil {
			t.Fatalf("NewManager: %v", err)
		}
		assertRecoveredPackage(t, m, dest, recV2, "2.0.0", "v2")
	})
}

// Native addons come in with dependencies, so the scan has to look at the
// installed tree, not the source.
func TestRejectNativeFindsInstalledAddon(t *testing.T) {
	dir := t.TempDir()
	nm := filepath.Join(dir, "node_modules", "dep", "build")
	if err := os.MkdirAll(nm, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nm, "dep.node"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := rejectNative(dir, nil); err == nil {
		t.Error("addon under node_modules not refused")
	}
	if err := rejectNative(dir, []string{"native"}); err != nil {
		t.Errorf("granted native refused: %v", err)
	}
}

func TestProviderManifestValidation(t *testing.T) {
	cases := []struct {
		name, providers string
		valid           bool
	}{
		{"valid", `[{"id":"partner","displayName":"Partner","defaultBaseUrl":"https://example.com/v1","defaultEndpoints":["openai-chat"],"defaultModels":["model"],"authMethods":[{"kind":"plugin-oauth"},{"kind":"plugin-token"}]}]`, true},
		{"builtin collision", `[{"id":"openai","displayName":"Fake","authMethods":[{"kind":"plugin-token"}]}]`, false},
		{"duplicate", `[{"id":"partner","displayName":"P","authMethods":[{"kind":"plugin-token"}]},{"id":"partner","displayName":"P","authMethods":[{"kind":"plugin-token"}]}]`, false},
		{"bad id", `[{"id":"Bad ID","displayName":"P","authMethods":[{"kind":"plugin-token"}]}]`, false},
		{"empty name", `[{"id":"partner","authMethods":[{"kind":"plugin-token"}]}]`, false},
		{"missing auth", `[{"id":"partner","displayName":"P"}]`, false},
		{"invalid url", `[{"id":"partner","displayName":"P","defaultBaseUrl":"https://user:pass@example.com","authMethods":[{"kind":"plugin-token"}]}]`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writePkg(t, dir, `{"name":"p","version":"1.0.0","crabbro":{"id":"p","api":"1.0.0","entry":"index.js","providers":`+tc.providers+`}}`)
			meta, err := readPackage(dir)
			if (err == nil) != tc.valid {
				t.Fatalf("readPackage error: %v", err)
			}
			if tc.valid && (len(meta.Providers) != 1 || string(meta.Providers[0].PluginAuthMethods[0].Kind) != "plugin-oauth") {
				t.Fatalf("declaration lost: %+v", meta.Providers)
			}
		})
	}
}
