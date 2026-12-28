package bunruntime

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestEnsureIgnoresZipSlipEntries(t *testing.T) {
	requireUnixFake(t)
	setupCleanEnv(t)
	target := testTarget(t)
	version := "1.5.0-zipslip"
	evilName := fmt.Sprintf("evil-%d.txt", time.Now().UnixNano())
	script := fakeBunScript(version, false)
	zipData, sha := buildZipBytes(t, []testZipEntry{
		{Name: "../" + evilName, Data: []byte("escaped"), Mode: 0o644},
		{Name: "../../bun", Data: []byte("malicious bun"), Mode: 0o755},
		{Name: archiveEntryName(target), Data: script, Mode: 0o755},
	})
	srv := newArchiveServer(t, map[string][]byte{
		archiveRequestPath(version, target.Archive): zipData,
	})
	base := t.TempDir()
	root := filepath.Join(base, "bun")
	m := NewManager(Options{Dir: root, BaseURL: srv.URL, Version: version, SHA256: sha})
	path, err := m.Ensure(context.Background())
	if err != nil {
		t.Fatalf("Ensure with zip-slip decoy entries: %v", err)
	}
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != string(script) {
		t.Fatal("extracted binary does not match the safe archive entry")
	}
	installDir := filepath.Dir(path)
	possibleEscapes := []string{
		filepath.Join(base, evilName),
		filepath.Join(filepath.Dir(base), evilName),
		filepath.Join(root, evilName),
		filepath.Join(root, "versions", version, evilName),
		filepath.Join(root, "versions", version, target.Target, evilName),
		filepath.Join(installDir, evilName),
		filepath.Join(filepath.Dir(installDir), evilName),
		filepath.Join(root, "versions", evilName),
	}
	for _, candidate := range possibleEscapes {
		if _, err := os.Stat(candidate); !os.IsNotExist(err) {
			t.Fatalf("zip-slip entry escaped to %s: %v", candidate, err)
		}
	}
	if matches := countMatchingFiles(t, root, func(_ string, entry os.DirEntry) bool {
		return entry.Name() == evilName
	}); len(matches) != 0 {
		t.Fatalf("zip-slip entry was extracted inside root: %v", matches)
	}
}

func TestEnsureRejectsArchiveWithOnlyUnsafeBunEntry(t *testing.T) {
	requireUnixFake(t)
	setupCleanEnv(t)
	target := testTarget(t)
	version := "1.5.0-unsafe"
	zipData, sha := buildZipBytes(t, []testZipEntry{
		{Name: "../bun", Data: fakeBunScript(version, false), Mode: 0o755},
		{Name: "../../nested/bun", Data: fakeBunScript(version, false), Mode: 0o755},
	})
	srv := newArchiveServer(t, map[string][]byte{
		archiveRequestPath(version, target.Archive): zipData,
	})
	root := filepath.Join(t.TempDir(), "bun")
	m := NewManager(Options{Dir: root, BaseURL: srv.URL, Version: version, SHA256: sha})
	path, err := m.Ensure(context.Background())
	if err == nil || path != "" {
		t.Fatalf("Ensure with only unsafe bun entries = %q, %v; want error", path, err)
	}
	if !strings.Contains(err.Error(), "does not contain a safe") {
		t.Fatalf("unsafe archive error = %v", err)
	}
	installed := countMatchingFiles(t, root, func(_ string, entry os.DirEntry) bool {
		return entry.Name() == target.BinaryName
	})
	if len(installed) != 0 {
		t.Fatalf("unsafe archive installed binaries: %v", installed)
	}
	if leftovers := findLeftoverTempFiles(t, root); len(leftovers) != 0 {
		t.Fatalf("unsafe archive left temp files: %v", leftovers)
	}
}

func TestEnsureRejectsAmbiguousBunEntries(t *testing.T) {
	requireUnixFake(t)
	setupCleanEnv(t)
	target := testTarget(t)
	version := "1.5.0-ambiguous"
	zipData, sha := buildZipBytes(t, []testZipEntry{
		{Name: "a/" + target.BinaryName, Data: fakeBunScript(version, false), Mode: 0o755},
		{Name: "b/" + target.BinaryName, Data: fakeBunScript(version, false), Mode: 0o755},
	})
	srv := newArchiveServer(t, map[string][]byte{
		archiveRequestPath(version, target.Archive): zipData,
	})
	root := filepath.Join(t.TempDir(), "bun")
	m := NewManager(Options{Dir: root, BaseURL: srv.URL, Version: version, SHA256: sha})
	_, err := m.Ensure(context.Background())
	if err == nil || !strings.Contains(err.Error(), "multiple") {
		t.Fatalf("ambiguous archive error = %v", err)
	}
}

func TestEnsureMissingLoaderDiagnostic(t *testing.T) {
	requireUnixFake(t)
	setupCleanEnv(t)
	target := testTarget(t)
	version := "1.5.0-badloader"
	zipData, sha := buildZipBytes(t, []testZipEntry{{
		Name: archiveEntryName(target),
		Data: []byte("#!/nonexistent/crabbro-bun-loader\n"),
		Mode: 0o755,
	}})
	srv := newArchiveServer(t, map[string][]byte{
		archiveRequestPath(version, target.Archive): zipData,
	})
	root := filepath.Join(t.TempDir(), "bun")
	m := NewManager(Options{Dir: root, BaseURL: srv.URL, Version: version, SHA256: sha})
	_, err := m.Ensure(context.Background())
	if err == nil {
		t.Fatal("Ensure accepted binary with missing dynamic loader")
	}
	if !strings.Contains(err.Error(), "dynamic loader") || !strings.Contains(err.Error(), target.Target) {
		t.Fatalf("missing loader diagnostic lacks platform context: %v", err)
	}
	if leftovers := findLeftoverTempFiles(t, root); len(leftovers) != 0 {
		t.Fatalf("failed trial left temp files: %v", leftovers)
	}
}

func TestStatusWithoutState(t *testing.T) {
	setupCleanEnv(t)
	root := filepath.Join(t.TempDir(), "missing-bun-root")
	state, err := NewManager(Options{Dir: root}).Status()
	if err != nil {
		t.Fatalf("Status without state: %v", err)
	}
	if state.Current != nil || state.Previous != nil || state.LastError != "" {
		t.Fatalf("Status without state = %+v, want zero state", state)
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatalf("Status created runtime root: %v", err)
	}
}
