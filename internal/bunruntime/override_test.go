package bunruntime

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestEnsureValidCRABBROBunOverride(t *testing.T) {
	requireUnixFake(t)
	setupCleanEnv(t)
	dir := t.TempDir()
	bin := filepath.Join(dir, "custom-bun")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(t.TempDir(), "must-not-exist")
	t.Setenv("CRABBRO_BUN", "  "+bin+"  ")
	t.Setenv("CRABBRO_BUN_DIR", root)

	got, err := Ensure(context.Background())
	if err != nil {
		t.Fatalf("Ensure with valid CRABBRO_BUN: %v", err)
	}
	if got != bin {
		t.Fatalf("Ensure = %q, want %q", got, bin)
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatalf("managed runtime root was created despite override: %v", err)
	}

	m := NewManager(Options{Dir: root})
	got, err = m.Ensure(context.Background())
	if err != nil || got != bin {
		t.Fatalf("Manager.Ensure with valid override = %q, %v; want %q, nil", got, err, bin)
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatalf("Manager.Ensure created managed runtime root despite override: %v", err)
	}
}

func TestEnsureInvalidCRABBROBunOverrideRejected(t *testing.T) {
	setupCleanEnv(t)
	dir := t.TempDir()
	missing := filepath.Join(dir, "missing-bun")
	if err := os.WriteFile(filepath.Join(dir, "plain"), []byte("plain"), 0o644); err != nil {
		t.Fatal(err)
	}
	nonExec := filepath.Join(dir, "plain")
	_ = os.Chmod(nonExec, 0o644)

	cases := []struct {
		name   string
		value  string
		substr string
	}{
		{name: "missing", value: missing, substr: "does not exist"},
		{name: "directory", value: dir, substr: "directory"},
		{name: "non-executable", value: nonExec, substr: "not executable"},
		{name: "whitespace", value: " \t  ", substr: "whitespace"},
	}
	if !requireUnixPerms() {
		cases = cases[:2]
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setupCleanEnv(t)
			t.Setenv("CRABBRO_BUN", tc.value)
			t.Setenv("CRABBRO_BUN_DIR", filepath.Join(t.TempDir(), "managed"))
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			_, err := Ensure(ctx)
			if err == nil {
				t.Fatal("Ensure accepted invalid CRABBRO_BUN")
			}
			if !strings.Contains(err.Error(), "CRABBRO_BUN") || !strings.Contains(err.Error(), tc.substr) {
				t.Fatalf("Ensure error = %q, want CRABBRO_BUN and %q", err, tc.substr)
			}
		})
	}
}

func TestInvalidOverrideNeverFallsBackToDownload(t *testing.T) {
	setupCleanEnv(t)
	target := testTarget(t)
	version := "1.5.0-test"
	data, sha := buildBunZip(t, target, version, false)
	srv := newArchiveServer(t, map[string][]byte{
		archiveRequestPath(version, target.Archive): data,
	})
	cases := map[string]string{
		"missing":    filepath.Join(t.TempDir(), "does-not-exist"),
		"whitespace": " \t ",
	}
	for name, override := range cases {
		t.Run(name, func(t *testing.T) {
			t.Setenv("CRABBRO_BUN", override)
			root := filepath.Join(t.TempDir(), "managed")
			m := NewManager(Options{Dir: root, BaseURL: srv.URL, Version: version, SHA256: sha})
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			path, err := m.Ensure(ctx)
			if err == nil || path != "" {
				t.Fatalf("Ensure with invalid override = %q, %v; want error", path, err)
			}
			if name == "whitespace" && !strings.Contains(err.Error(), "whitespace") {
				t.Fatalf("whitespace override error = %v", err)
			}
			if srv.TotalHits() != 0 {
				t.Fatalf("invalid override triggered %d download requests, want 0", srv.TotalHits())
			}
			if _, statErr := os.Stat(root); !os.IsNotExist(statErr) {
				t.Fatalf("invalid override created managed root: %v", statErr)
			}
		})
	}
}
