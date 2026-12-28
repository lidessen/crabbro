package bunruntime

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func buildVariantZip(t *testing.T, target platformTarget, version, marker string) ([]byte, string) {
	t.Helper()
	script := append(append([]byte{}, fakeBunScript(version, false)...), []byte("# "+marker+"\n")...)
	return buildZipBytes(t, []testZipEntry{{
		Name: archiveEntryName(target),
		Data: script,
		Mode: 0o755,
	}})
}

func TestInstallPathIncludesDigestPrefix(t *testing.T) {
	shaA := strings.Repeat("a", 64)
	shaB := strings.Repeat("b", 64)
	specA := candidateSpec{Version: "1.5.0", Target: "darwin-arm64", SHA256: shaA, BinaryName: "bun"}
	specB := candidateSpec{Version: "1.5.0", Target: "darwin-arm64", SHA256: shaB, BinaryName: "bun"}
	pathA := installPath("/managed", specA)
	pathB := installPath("/managed", specB)
	wantA := filepath.Join("/managed", "versions", "1.5.0", "darwin-arm64", strings.Repeat("a", 16), "bun")
	if pathA != wantA {
		t.Fatalf("installPath = %q, want %q", pathA, wantA)
	}
	if pathA == pathB {
		t.Fatalf("different checksums share install path %q", pathA)
	}
	// Uppercase digests resolve to the same canonical digest directory.
	specUpper := candidateSpec{Version: "1.5.0", Target: "darwin-arm64", SHA256: strings.ToUpper(shaA), BinaryName: "bun"}
	if got := installPath("/managed", specUpper); got != pathA {
		t.Fatalf("uppercase digest path = %q, want %q", got, pathA)
	}
}

func TestSameVersionDifferentDigestUsesSeparateInstallPaths(t *testing.T) {
	requireUnixFake(t)
	setupCleanEnv(t)
	target := testTarget(t)
	version := "1.5.0-same"
	dataA, shaA := buildVariantZip(t, target, version, "variant-a")
	dataB, shaB := buildVariantZip(t, target, version, "variant-b")
	if shaA == shaB {
		t.Fatal("test variants must have different checksums")
	}
	srv := newArchiveServer(t, map[string][]byte{
		"/archive-a.zip": dataA,
		"/archive-b.zip": dataB,
	})
	root := filepath.Join(t.TempDir(), "bun")
	m := NewManager(Options{Dir: root, BaseURL: srv.URL})
	ctx := context.Background()

	first, err := m.Update(ctx, UpdateRequest{Version: version, SHA256: shaA, URL: srv.URL + "/archive-a.zip"})
	if err != nil {
		t.Fatalf("initial same-version Update(A): %v", err)
	}
	pathA := expectedInstallPath(root, version, shaA, target)
	pathB := expectedInstallPath(root, version, shaB, target)
	if first.Current == nil || first.Current.Path != pathA {
		t.Fatalf("initial current = %+v, want path %q", first.Current, pathA)
	}
	assertFileContains(t, pathA, "variant-a")

	failing := NewManager(Options{
		Dir:     root,
		BaseURL: srv.URL,
		TrialRun: func(context.Context, string) error {
			return errors.New("injected variant-b trial failure")
		},
	})
	failed, err := failing.Update(ctx, UpdateRequest{Version: version, SHA256: shaB, URL: srv.URL + "/archive-b.zip"})
	if err == nil || !strings.Contains(err.Error(), "injected variant-b trial failure") {
		t.Fatalf("same-version failed Update error = %v", err)
	}
	if failed.Current == nil || failed.Current.Path != pathA || failed.Previous != nil {
		t.Fatalf("failed same-version Update changed state: current=%+v previous=%+v", failed.Current, failed.Previous)
	}
	assertFileContains(t, pathA, "variant-a")
	if _, err := os.Stat(pathB); !os.IsNotExist(err) {
		t.Fatalf("failed same-version candidate remains at %s: %v", pathB, err)
	}

	switched, err := m.Update(ctx, UpdateRequest{Version: version, SHA256: shaB, URL: srv.URL + "/archive-b.zip"})
	if err != nil {
		t.Fatalf("successful same-version Update(B): %v", err)
	}
	if switched.Current == nil || switched.Current.Path != pathB {
		t.Fatalf("switched current = %+v, want path %q", switched.Current, pathB)
	}
	if switched.Previous == nil || switched.Previous.Path != pathA || switched.Previous.Version != version {
		t.Fatalf("switched previous = %+v, want same-version path %q", switched.Previous, pathA)
	}
	assertFileContains(t, pathA, "variant-a")
	assertFileContains(t, pathB, "variant-b")

	rolledBack, err := m.Rollback(ctx)
	if err != nil {
		t.Fatalf("Rollback after same-version switch: %v", err)
	}
	if rolledBack.Current == nil || rolledBack.Current.Path != pathA {
		t.Fatalf("rollback current = %+v, want path %q", rolledBack.Current, pathA)
	}
	if rolledBack.Previous == nil || rolledBack.Previous.Path != pathB {
		t.Fatalf("rollback previous = %+v, want path %q", rolledBack.Previous, pathB)
	}
	assertFileContains(t, pathA, "variant-a")
}

func assertFileContains(t *testing.T, path, substr string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	if !strings.Contains(string(data), substr) {
		t.Fatalf("%s does not contain %q", path, substr)
	}
}
