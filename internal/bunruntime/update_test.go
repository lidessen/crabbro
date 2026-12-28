package bunruntime

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func newVersionedServer(t *testing.T, target platformTarget, specs map[string]bool) (*archiveServer, map[string]string) {
	t.Helper()
	files := make(map[string][]byte, len(specs))
	shas := make(map[string]string, len(specs))
	for version, failEval := range specs {
		data, sha := buildBunZip(t, target, version, failEval)
		files[archiveRequestPath(version, target.Archive)] = data
		shas[version] = sha
	}
	return newArchiveServer(t, files), shas
}

func versionBinaryPath(root, version string, target platformTarget) string {
	return filepath.Join(root, "versions", version, target.Target, target.BinaryName)
}

func TestUpdateTrialFailureKeepsPreviousActive(t *testing.T) {
	requireUnixFake(t)
	setupCleanEnv(t)
	target := testTarget(t)
	v1 := "1.5.0-v1"
	v2 := "1.5.0-v2"
	srv, shas := newVersionedServer(t, target, map[string]bool{v1: false, v2: true})
	root := filepath.Join(t.TempDir(), "bun")
	m := NewManager(Options{Dir: root, BaseURL: srv.URL})

	first, err := m.Update(context.Background(), UpdateRequest{Version: v1, SHA256: shas[v1]})
	if err != nil {
		t.Fatalf("initial Update(v1): %v", err)
	}
	v1Path := first.Current.Path
	if v1Path != versionBinaryPath(root, v1, target) {
		t.Fatalf("v1 path = %q", v1Path)
	}

	state, err := m.Update(context.Background(), UpdateRequest{Version: v2, SHA256: shas[v2]})
	if err == nil {
		t.Fatal("Update with failing trial run succeeded")
	}
	if !strings.Contains(err.Error(), "simulated trial failure") {
		t.Fatalf("trial failure error = %v", err)
	}
	if state.Current == nil || state.Current.Version != v1 || state.Current.Path != v1Path {
		t.Fatalf("failed Update changed current state: %+v", state.Current)
	}
	if state.Previous != nil {
		t.Fatalf("failed Update changed previous state: %+v", state.Previous)
	}
	if state.LastError == "" || !strings.Contains(state.LastError, "simulated trial failure") {
		t.Fatalf("LastError = %q", state.LastError)
	}
	persisted, err := m.Status()
	if err != nil {
		t.Fatal(err)
	}
	if persisted.Current == nil || persisted.Current.Version != v1 || persisted.LastError == "" {
		t.Fatalf("persisted state after failed Update = %+v", persisted)
	}
	if _, err := os.Stat(v1Path); err != nil {
		t.Fatalf("previous active binary disappeared: %v", err)
	}
	v2Path := versionBinaryPath(root, v2, target)
	if _, err := os.Stat(v2Path); !os.IsNotExist(err) {
		t.Fatalf("failed candidate binary still exists: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "versions", v2)); !os.IsNotExist(err) {
		t.Fatalf("failed candidate version directory still exists: %v", err)
	}
	if leftovers := findLeftoverTempFiles(t, root); len(leftovers) != 0 {
		t.Fatalf("failed Update left temp files: %v", leftovers)
	}
	if srv.Hits(archiveRequestPath(v2, target.Archive)) != 1 {
		t.Fatalf("v2 download hits = %d, want 1", srv.Hits(archiveRequestPath(v2, target.Archive)))
	}
}

func TestEnsureUpgradeFailuresFallBackToPrevious(t *testing.T) {
	requireUnixFake(t)
	setupCleanEnv(t)
	target := testTarget(t)
	v1 := "1.5.0-v1"
	v2 := "1.5.0-v2"
	srv, shas := newVersionedServer(t, target, map[string]bool{v1: false, v2: true})
	root := filepath.Join(t.TempDir(), "bun")

	m1 := NewManager(Options{Dir: root, BaseURL: srv.URL, Version: v1, SHA256: shas[v1]})
	v1Path, err := m1.Ensure(context.Background())
	if err != nil {
		t.Fatalf("initial Ensure(v1): %v", err)
	}

	t.Run("trial failure", func(t *testing.T) {
		m2 := NewManager(Options{Dir: root, BaseURL: srv.URL, Version: v2, SHA256: shas[v2]})
		got, err := m2.Ensure(context.Background())
		if err != nil {
			t.Fatalf("Ensure(v2) should fall back without error: %v", err)
		}
		if got != v1Path {
			t.Fatalf("Ensure(v2) fallback = %q, want %q", got, v1Path)
		}
		state, err := m2.Status()
		if err != nil {
			t.Fatal(err)
		}
		if state.Current == nil || state.Current.Version != v1 || state.Current.Path != v1Path {
			t.Fatalf("fallback state current = %+v, want v1", state.Current)
		}
		if !strings.Contains(state.LastError, "simulated trial failure") {
			t.Fatalf("LastError = %q, want trial failure", state.LastError)
		}
		if _, err := os.Stat(versionBinaryPath(root, v2, target)); !os.IsNotExist(err) {
			t.Fatalf("failed v2 candidate was not removed: %v", err)
		}
	})

	t.Run("checksum failure", func(t *testing.T) {
		wrong := strings.Repeat("f", 64)
		if wrong == shas[v2] {
			t.Fatal("test checksum accidentally matches")
		}
		m3 := NewManager(Options{Dir: root, BaseURL: srv.URL, Version: v2, SHA256: wrong})
		got, err := m3.Ensure(context.Background())
		if err != nil {
			t.Fatalf("Ensure(v2) checksum failure should fall back without error: %v", err)
		}
		if got != v1Path {
			t.Fatalf("checksum fallback = %q, want %q", got, v1Path)
		}
		state, err := m3.Status()
		if err != nil {
			t.Fatal(err)
		}
		if state.Current == nil || state.Current.Version != v1 {
			t.Fatalf("checksum fallback state current = %+v, want v1", state.Current)
		}
		if !strings.Contains(state.LastError, "checksum mismatch") {
			t.Fatalf("LastError = %q, want checksum mismatch", state.LastError)
		}
	})

	out, err := os.ReadFile(v1Path)
	if err != nil {
		t.Fatalf("v1 active binary missing after failed upgrades: %v", err)
	}
	if string(out) != string(fakeBunScript(v1, false)) {
		t.Fatal("v1 active binary was modified by failed upgrade")
	}
	if leftovers := findLeftoverTempFiles(t, root); len(leftovers) != 0 {
		t.Fatalf("failed upgrades left temp files: %v", leftovers)
	}
}

func TestEnsurePromotesPreviousWhenCurrentMissing(t *testing.T) {
	requireUnixFake(t)
	setupCleanEnv(t)
	target := testTarget(t)
	v1 := "1.5.0-v1"
	v2 := "1.5.0-v2"
	srv, shas := newVersionedServer(t, target, map[string]bool{v1: false, v2: false})
	root := filepath.Join(t.TempDir(), "bun")
	m := NewManager(Options{Dir: root, BaseURL: srv.URL})
	if _, err := m.Update(context.Background(), UpdateRequest{Version: v1, SHA256: shas[v1]}); err != nil {
		t.Fatalf("Update(v1): %v", err)
	}
	state, err := m.Update(context.Background(), UpdateRequest{Version: v2, SHA256: shas[v2]})
	if err != nil {
		t.Fatalf("Update(v2): %v", err)
	}
	v1Path := versionBinaryPath(root, v1, target)
	v2Path := state.Current.Path
	if state.Previous == nil || state.Previous.Version != v1 {
		t.Fatalf("Previous = %+v, want v1", state.Previous)
	}
	if err := os.Remove(v2Path); err != nil {
		t.Fatalf("remove active v2 binary: %v", err)
	}

	mBroken := NewManager(Options{
		Dir:     root,
		BaseURL: srv.URL,
		Version: v2,
		SHA256:  strings.Repeat("e", 64),
	})
	got, err := mBroken.Ensure(context.Background())
	if err != nil {
		t.Fatalf("Ensure should promote previous working install: %v", err)
	}
	if got != v1Path {
		t.Fatalf("Ensure promoted path = %q, want %q", got, v1Path)
	}
	state, err = mBroken.Status()
	if err != nil {
		t.Fatal(err)
	}
	if state.Current == nil || state.Current.Version != v1 || state.Current.Path != v1Path {
		t.Fatalf("promoted current = %+v, want v1", state.Current)
	}
	if state.Previous != nil {
		t.Fatalf("broken current must not remain as previous: %+v", state.Previous)
	}
	if state.LastError == "" {
		t.Fatal("LastError must record failed reinstall")
	}
}

func TestRollbackSwitchesToPrevious(t *testing.T) {
	requireUnixFake(t)
	setupCleanEnv(t)
	target := testTarget(t)
	v1 := "1.5.0-v1"
	v2 := "1.5.0-v2"
	srv, shas := newVersionedServer(t, target, map[string]bool{v1: false, v2: false})
	root := filepath.Join(t.TempDir(), "bun")
	m := NewManager(Options{Dir: root, BaseURL: srv.URL})
	first, err := m.Update(context.Background(), UpdateRequest{Version: v1, SHA256: shas[v1]})
	if err != nil {
		t.Fatalf("Update(v1): %v", err)
	}
	second, err := m.Update(context.Background(), UpdateRequest{Version: v2, SHA256: shas[v2]})
	if err != nil {
		t.Fatalf("Update(v2): %v", err)
	}
	if second.Previous == nil || second.Previous.Version != v1 {
		t.Fatalf("Previous after v2 = %+v, want v1", second.Previous)
	}

	rolledBack, err := m.Rollback(context.Background())
	if err != nil {
		t.Fatalf("Rollback: %v", err)
	}
	if rolledBack.Current == nil || rolledBack.Current.Version != v1 || rolledBack.Current.Path != first.Current.Path {
		t.Fatalf("Rollback current = %+v, want %+v", rolledBack.Current, first.Current)
	}
	if rolledBack.Previous == nil || rolledBack.Previous.Version != v2 || rolledBack.Previous.Path != second.Current.Path {
		t.Fatalf("Rollback previous = %+v, want v2", rolledBack.Previous)
	}
	if rolledBack.LastError != "" {
		t.Fatalf("Rollback LastError = %q", rolledBack.LastError)
	}
	persisted, err := m.Status()
	if err != nil {
		t.Fatal(err)
	}
	if persisted.Current == nil || persisted.Current.Version != v1 {
		t.Fatalf("persisted Rollback current = %+v, want v1", persisted.Current)
	}

	again, err := m.Rollback(context.Background())
	if err != nil {
		t.Fatalf("second Rollback: %v", err)
	}
	if again.Current == nil || again.Current.Version != v2 || again.Previous == nil || again.Previous.Version != v1 {
		t.Fatalf("second Rollback state = %+v", again)
	}
}

func TestRollbackTrialFailureKeepsCurrent(t *testing.T) {
	requireUnixFake(t)
	setupCleanEnv(t)
	target := testTarget(t)
	v1 := "1.5.0-v1"
	v2 := "1.5.0-v2"
	srv, shas := newVersionedServer(t, target, map[string]bool{v1: false, v2: false})
	root := filepath.Join(t.TempDir(), "bun")
	m := NewManager(Options{Dir: root, BaseURL: srv.URL})
	if _, err := m.Update(context.Background(), UpdateRequest{Version: v1, SHA256: shas[v1]}); err != nil {
		t.Fatalf("Update(v1): %v", err)
	}
	state, err := m.Update(context.Background(), UpdateRequest{Version: v2, SHA256: shas[v2]})
	if err != nil {
		t.Fatalf("Update(v2): %v", err)
	}
	v2Path := state.Current.Path

	mFail := NewManager(Options{
		Dir:     root,
		BaseURL: srv.URL,
		TrialRun: func(_ context.Context, bunPath string) error {
			if strings.Contains(bunPath, v1) {
				return errors.New("injected rollback trial failure")
			}
			return nil
		},
		TrialTimeout: 5 * time.Second,
	})
	rolledBack, err := mFail.Rollback(context.Background())
	if err == nil {
		t.Fatal("Rollback succeeded despite failing trial run")
	}
	if !strings.Contains(err.Error(), "injected rollback trial failure") {
		t.Fatalf("Rollback error = %v", err)
	}
	if rolledBack.Current == nil || rolledBack.Current.Version != v2 || rolledBack.Current.Path != v2Path {
		t.Fatalf("failed Rollback changed current: %+v", rolledBack.Current)
	}
	if rolledBack.LastError == "" {
		t.Fatal("failed Rollback must record LastError")
	}
	persisted, err := mFail.Status()
	if err != nil {
		t.Fatal(err)
	}
	if persisted.Current == nil || persisted.Current.Version != v2 || persisted.LastError == "" {
		t.Fatalf("persisted state after failed Rollback = %+v", persisted)
	}
	if _, err := os.Stat(v2Path); err != nil {
		t.Fatalf("current binary disappeared after failed Rollback: %v", err)
	}
}

func TestRollbackWithoutPreviousFails(t *testing.T) {
	requireUnixFake(t)
	setupCleanEnv(t)
	target := testTarget(t)
	v1 := "1.5.0-v1"
	srv, shas := newVersionedServer(t, target, map[string]bool{v1: false})
	root := filepath.Join(t.TempDir(), "bun")
	m := NewManager(Options{Dir: root, BaseURL: srv.URL})
	if _, err := m.Update(context.Background(), UpdateRequest{Version: v1, SHA256: shas[v1]}); err != nil {
		t.Fatalf("Update(v1): %v", err)
	}
	rolledBack, err := m.Rollback(context.Background())
	if err == nil || !strings.Contains(err.Error(), "no previous") {
		t.Fatalf("Rollback without previous = %+v, %v; want no-previous error", rolledBack, err)
	}
	if rolledBack.Current == nil || rolledBack.Current.Version != v1 {
		t.Fatalf("Rollback without previous changed current: %+v", rolledBack.Current)
	}
}
