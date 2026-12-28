package bunruntime

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func findRealBun(t *testing.T) string {
	t.Helper()
	var candidates []string
	if override := strings.TrimSpace(os.Getenv("CRABBRO_BUN")); override != "" {
		candidates = append(candidates, override)
	}
	candidates = append(candidates, "/usr/local/bin/bun")
	if path, err := exec.LookPath("bun"); err == nil {
		candidates = append(candidates, path)
	}
	if home, err := os.UserHomeDir(); err == nil {
		candidates = append(candidates, filepath.Join(home, ".bun", "bin", "bun"))
	}
	for _, candidate := range candidates {
		abs, err := filepath.Abs(candidate)
		if err != nil {
			continue
		}
		if isExecutableFile(abs) != nil {
			continue
		}
		out, err := exec.Command(abs, "--version").Output()
		if err != nil || !looksLikeBunVersion(strings.TrimSpace(string(out))) {
			continue
		}
		return abs
	}
	t.Skip("no real local Bun binary found at CRABBRO_BUN, /usr/local/bin/bun, PATH, or ~/.bun/bin/bun")
	return ""
}

func TestRealBunIsolatedEnsureUpdateAndRollback(t *testing.T) {
	bunPath := findRealBun(t)
	target := testTarget(t)
	versionOutput, err := exec.Command(bunPath, "--version").Output()
	if err != nil {
		t.Fatalf("real Bun --version: %v", err)
	}
	realVersion := strings.TrimSpace(string(versionOutput))

	cleanPath := t.TempDir()
	t.Setenv("PATH", cleanPath)
	t.Setenv("CRABBRO_BUN", "")
	t.Setenv("CRABBRO_BUN_DIR", "")
	for _, tool := range []string{"bun", "node", "npm"} {
		if found, err := exec.LookPath(tool); err == nil {
			t.Fatalf("test PATH still resolves %s at %s", tool, found)
		}
	}

	root := filepath.Join(t.TempDir(), "bun")
	zipPath := filepath.Join(t.TempDir(), "real-bun.zip")
	sha := buildZipFileFromFile(t, bunPath, archiveEntryName(target), zipPath)
	srv := newFileArchiveServer(t, zipPath)

	v1 := "1.5.0-real1"
	v2 := "1.5.0-real2"
	ctx := context.Background()

	m1 := NewManager(Options{Dir: root, BaseURL: srv.URL, Version: v1, SHA256: sha})
	path1, err := m1.Ensure(ctx)
	if err != nil {
		t.Fatalf("Ensure real Bun v1: %v", err)
	}
	if path1 != expectedInstallPath(root, v1, sha, target) {
		t.Fatalf("real Bun v1 path = %q", path1)
	}
	assertRunsRealBun(t, path1, realVersion)

	injectedFailure := errors.New("injected real-bun v2 trial failure")
	failV2Trial := func(_ context.Context, candidate string) error {
		if strings.Contains(candidate, v2) {
			return injectedFailure
		}
		return nil
	}

	mUpgradeFail := NewManager(Options{
		Dir:      root,
		BaseURL:  srv.URL,
		Version:  v2,
		SHA256:   sha,
		TrialRun: failV2Trial,
	})
	got, err := mUpgradeFail.Ensure(ctx)
	if err != nil {
		t.Fatalf("Ensure upgrade with failing trial should fall back: %v", err)
	}
	if got != path1 {
		t.Fatalf("Ensure upgrade fallback = %q, want %q", got, path1)
	}
	state, err := mUpgradeFail.Status()
	if err != nil {
		t.Fatal(err)
	}
	if state.Current == nil || state.Current.Version != v1 || state.Current.Path != path1 {
		t.Fatalf("real Bun fallback current = %+v", state.Current)
	}
	if !strings.Contains(state.LastError, injectedFailure.Error()) {
		t.Fatalf("real Bun fallback LastError = %q", state.LastError)
	}
	if _, err := os.Stat(expectedInstallPath(root, v2, sha, target)); !os.IsNotExist(err) {
		t.Fatalf("failed real Bun v2 candidate remains: %v", err)
	}

	mUpdateFail := NewManager(Options{Dir: root, BaseURL: srv.URL, TrialRun: failV2Trial})
	state, err = mUpdateFail.Update(ctx, UpdateRequest{Version: v2, SHA256: sha})
	if err == nil || !strings.Contains(err.Error(), injectedFailure.Error()) {
		t.Fatalf("real Bun failing Update error = %v", err)
	}
	if state.Current == nil || state.Current.Version != v1 || state.Current.Path != path1 {
		t.Fatalf("real Bun failing Update changed current: %+v", state.Current)
	}
	if state.LastError == "" {
		t.Fatal("real Bun failing Update did not record LastError")
	}
	if _, err := os.Stat(expectedInstallPath(root, v2, sha, target)); !os.IsNotExist(err) {
		t.Fatalf("failed real Bun v2 candidate remains after Update: %v", err)
	}
	assertRunsRealBun(t, path1, realVersion)

	mSuccess := NewManager(Options{Dir: root, BaseURL: srv.URL})
	state, err = mSuccess.Update(ctx, UpdateRequest{Version: v2, SHA256: sha})
	if err != nil {
		t.Fatalf("real Bun successful Update: %v", err)
	}
	path2 := expectedInstallPath(root, v2, sha, target)
	if state.Current == nil || state.Current.Version != v2 || state.Current.Path != path2 {
		t.Fatalf("real Bun Update current = %+v, want v2", state.Current)
	}
	if state.Previous == nil || state.Previous.Version != v1 || state.Previous.Path != path1 {
		t.Fatalf("real Bun Update previous = %+v, want v1", state.Previous)
	}
	if state.LastError != "" {
		t.Fatalf("real Bun Update LastError = %q", state.LastError)
	}
	assertRunsRealBun(t, path2, realVersion)

	state, err = mSuccess.Rollback(ctx)
	if err != nil {
		t.Fatalf("real Bun Rollback: %v", err)
	}
	if state.Current == nil || state.Current.Version != v1 || state.Current.Path != path1 {
		t.Fatalf("real Bun Rollback current = %+v, want v1", state.Current)
	}
	if state.Previous == nil || state.Previous.Version != v2 || state.Previous.Path != path2 {
		t.Fatalf("real Bun Rollback previous = %+v, want v2", state.Previous)
	}
	assertRunsRealBun(t, path1, realVersion)

	if hits := srv.hits.Load(); hits != 4 {
		t.Fatalf("real Bun download hits = %d, want 4 (initial, failed Ensure upgrade, failed Update, successful Update)", hits)
	}
	if leftovers := findLeftoverTempFiles(t, root); len(leftovers) != 0 {
		t.Fatalf("real Bun test left temp files: %v", leftovers)
	}
}

func assertRunsRealBun(t *testing.T, binary, wantVersion string) {
	t.Helper()
	out, err := exec.Command(binary, "--version").Output()
	if err != nil {
		t.Fatalf("%s --version: %v", binary, err)
	}
	if got := strings.TrimSpace(string(out)); got != wantVersion {
		t.Fatalf("%s --version = %q, want %q", binary, got, wantVersion)
	}
	out, err = exec.Command(binary, "-e", `console.log(JSON.stringify({version: Bun.version}))`).Output()
	if err != nil {
		t.Fatalf("%s Bun.version probe: %v", binary, err)
	}
	if !strings.Contains(string(out), `"version"`) || !strings.Contains(string(out), wantVersion) {
		t.Fatalf("%s Bun.version output = %q, want version %q", binary, out, wantVersion)
	}
}
