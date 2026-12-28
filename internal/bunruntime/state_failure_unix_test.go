//go:build unix

package bunruntime

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func requireWritableRootFailure(t *testing.T) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root bypasses directory write permissions")
	}
}

func TestSameVersionStateWriteFailurePreservesActiveAndPrevious(t *testing.T) {
	requireWritableRootFailure(t)
	setupCleanEnv(t)
	target := testTarget(t)
	baseVersion := "1.5.0-base"
	version := "1.5.0-same"
	dataBase, shaBase := buildVariantZip(t, target, baseVersion, "base")
	dataA, shaA := buildVariantZip(t, target, version, "variant-a")
	dataB, shaB := buildVariantZip(t, target, version, "variant-b")
	srv := newArchiveServer(t, map[string][]byte{
		"/base.zip": dataBase,
		"/a.zip":    dataA,
		"/b.zip":    dataB,
	})
	root := filepath.Join(t.TempDir(), "bun")
	ctx := context.Background()
	m := NewManager(Options{Dir: root, BaseURL: srv.URL})

	if _, err := m.Update(ctx, UpdateRequest{Version: baseVersion, SHA256: shaBase, URL: srv.URL + "/base.zip"}); err != nil {
		t.Fatalf("Update(base): %v", err)
	}
	installed, err := m.Update(ctx, UpdateRequest{Version: version, SHA256: shaA, URL: srv.URL + "/a.zip"})
	if err != nil {
		t.Fatalf("Update(A): %v", err)
	}
	pathBase := expectedInstallPath(root, baseVersion, shaBase, target)
	pathA := expectedInstallPath(root, version, shaA, target)
	pathB := expectedInstallPath(root, version, shaB, target)
	if installed.Current == nil || installed.Current.Path != pathA ||
		installed.Previous == nil || installed.Previous.Path != pathBase {
		t.Fatalf("unexpected setup state: current=%+v previous=%+v", installed.Current, installed.Previous)
	}

	t.Cleanup(func() { _ = os.Chmod(root, 0o700) })
	failing := NewManager(Options{
		Dir:     root,
		BaseURL: srv.URL,
		TrialRun: func(context.Context, string) error {
			return os.Chmod(root, 0o500)
		},
	})
	state, err := failing.Update(ctx, UpdateRequest{Version: version, SHA256: shaB, URL: srv.URL + "/b.zip"})
	if err == nil || !strings.Contains(err.Error(), "save Bun runtime state") {
		t.Fatalf("Update with failing state write error = %v", err)
	}
	if err := os.Chmod(root, 0o700); err != nil {
		t.Fatalf("restore root permissions: %v", err)
	}
	if state.Current == nil || state.Current.Path != pathA ||
		state.Previous == nil || state.Previous.Path != pathBase {
		t.Fatalf("failed state write corrupted returned state: current=%+v previous=%+v", state.Current, state.Previous)
	}

	persisted, err := m.Status()
	if err != nil {
		t.Fatalf("Status after failed state write: %v", err)
	}
	if persisted.Current == nil || persisted.Current.Path != pathA ||
		persisted.Previous == nil || persisted.Previous.Path != pathBase {
		t.Fatalf("persisted state changed after failed write: current=%+v previous=%+v", persisted.Current, persisted.Previous)
	}
	if persisted.LastError != "" {
		t.Fatalf("failed state write unexpectedly persisted LastError: %q", persisted.LastError)
	}
	assertFileContains(t, pathA, "variant-a")
	assertFileContains(t, pathBase, "base")
	if _, err := os.Stat(pathB); !os.IsNotExist(err) {
		t.Fatalf("failed candidate remains at %s: %v", pathB, err)
	}
	if leftovers := findLeftoverTempFiles(t, root); len(leftovers) != 0 {
		t.Fatalf("failed state write left temp files: %v", leftovers)
	}
}

func TestEnsureFallbackStateSaveErrorIsReturned(t *testing.T) {
	requireWritableRootFailure(t)
	setupCleanEnv(t)
	target := testTarget(t)
	version := "1.5.0-current"
	data, sha := buildVariantZip(t, target, version, "current")
	srv := newArchiveServer(t, map[string][]byte{"/current.zip": data})
	root := filepath.Join(t.TempDir(), "bun")
	ctx := context.Background()
	m := NewManager(Options{Dir: root, BaseURL: srv.URL})
	installed, err := m.Update(ctx, UpdateRequest{Version: version, SHA256: sha, URL: srv.URL + "/current.zip"})
	if err != nil {
		t.Fatalf("Update: %v", err)
	}
	currentPath := installed.Current.Path

	t.Cleanup(func() { _ = os.Chmod(root, 0o700) })
	if err := os.Chmod(root, 0o500); err != nil {
		t.Fatalf("make root read-only: %v", err)
	}
	mUpgrade := NewManager(Options{
		Dir:     root,
		BaseURL: srv.URL,
		Version: "1.5.0-next",
		SHA256:  strings.Repeat("a", 64),
	})
	got, err := mUpgrade.Ensure(ctx)
	if err == nil || !strings.Contains(err.Error(), "persist Bun runtime fallback state") {
		t.Fatalf("Ensure fallback state save error = path %q, err %v", got, err)
	}
	if got != "" {
		t.Fatalf("Ensure returned path %q together with fallback state save error", got)
	}
	if err := os.Chmod(root, 0o700); err != nil {
		t.Fatalf("restore root permissions: %v", err)
	}

	persisted, err := mUpgrade.Status()
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if persisted.Current == nil || persisted.Current.Path != currentPath {
		t.Fatalf("persisted current changed after failed fallback save: %+v", persisted.Current)
	}
	assertFileContains(t, currentPath, "current")
}

func TestEnsurePromoteStateSaveErrorIsReturned(t *testing.T) {
	requireWritableRootFailure(t)
	setupCleanEnv(t)
	target := testTarget(t)
	oldVersion := "1.5.0-old"
	newVersion := "1.5.0-new"
	dataOld, shaOld := buildVariantZip(t, target, oldVersion, "old")
	dataNew, shaNew := buildVariantZip(t, target, newVersion, "new")
	srv := newArchiveServer(t, map[string][]byte{
		"/old.zip": dataOld,
		"/new.zip": dataNew,
	})
	root := filepath.Join(t.TempDir(), "bun")
	ctx := context.Background()
	m := NewManager(Options{Dir: root, BaseURL: srv.URL})
	if _, err := m.Update(ctx, UpdateRequest{Version: oldVersion, SHA256: shaOld, URL: srv.URL + "/old.zip"}); err != nil {
		t.Fatalf("Update(old): %v", err)
	}
	installed, err := m.Update(ctx, UpdateRequest{Version: newVersion, SHA256: shaNew, URL: srv.URL + "/new.zip"})
	if err != nil {
		t.Fatalf("Update(new): %v", err)
	}
	oldPath := expectedInstallPath(root, oldVersion, shaOld, target)
	newPath := expectedInstallPath(root, newVersion, shaNew, target)
	if err := os.Remove(newPath); err != nil {
		t.Fatalf("remove current binary: %v", err)
	}

	t.Cleanup(func() { _ = os.Chmod(root, 0o700) })
	if err := os.Chmod(root, 0o500); err != nil {
		t.Fatalf("make root read-only: %v", err)
	}
	mPromote := NewManager(Options{
		Dir:     root,
		BaseURL: srv.URL,
		Version: newVersion,
		SHA256:  shaNew,
	})
	got, err := mPromote.Ensure(ctx)
	if err == nil || !strings.Contains(err.Error(), "persist Bun runtime fallback state") {
		t.Fatalf("Ensure promote state save error = path %q, err %v", got, err)
	}
	if got != "" {
		t.Fatalf("Ensure returned path %q together with promote state save error", got)
	}
	if err := os.Chmod(root, 0o700); err != nil {
		t.Fatalf("restore root permissions: %v", err)
	}

	persisted, err := mPromote.Status()
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if persisted.Current == nil || persisted.Current.Version != newVersion || persisted.Current.Path != newPath {
		t.Fatalf("persisted current changed after failed promote save: %+v", persisted.Current)
	}
	if persisted.Previous == nil || persisted.Previous.Path != oldPath {
		t.Fatalf("persisted previous changed after failed promote save: %+v", persisted.Previous)
	}
	assertFileContains(t, oldPath, "old")
	if installed.Current == nil || installed.Current.Path != newPath {
		t.Fatalf("setup state unexpected: %+v", installed.Current)
	}
}
