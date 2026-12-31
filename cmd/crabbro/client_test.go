package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func isolateTokenEnv(t *testing.T) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("CRABBRO_API_TOKEN", "")
}

func writeTokenFile(t *testing.T, path, token string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

func TestAPITokenDefaultFileFailsClosedOnLoosePermissions(t *testing.T) {
	isolateTokenEnv(t)
	dir := t.TempDir()
	tokenPath := filepath.Join(dir, "api.token")
	writeTokenFile(t, tokenPath, "secret-token-value", 0o644)
	cfg := &clientConfig{UDS: filepath.Join(dir, "proxy.sock")}

	_, err := cfg.apiToken()
	if err == nil {
		t.Fatal("apiToken accepted a group/world-readable token file")
	}
	if !strings.Contains(err.Error(), "chmod 600") {
		t.Fatalf("error = %v, want chmod 600 hint", err)
	}
	if strings.Contains(err.Error(), "secret-token-value") {
		t.Fatalf("error leaked token value: %v", err)
	}
	if c, err := cfg.apiClient(); err == nil || c != nil {
		t.Fatalf("apiClient = (%v, %v), want nil error result", c, err)
	}
	if _, err := doRequest(cfg, "GET", "/v1/status", nil); err == nil || !strings.Contains(err.Error(), "chmod 600") {
		t.Fatalf("doRequest error = %v, want chmod 600 hint", err)
	}
	info, statErr := os.Stat(tokenPath)
	if statErr != nil {
		t.Fatal(statErr)
	}
	if got := info.Mode().Perm(); got != 0o644 {
		t.Fatalf("read path silently changed token file mode to %o", got)
	}
}

func TestAPITokenResolutionPrecedence(t *testing.T) {
	isolateTokenEnv(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := t.TempDir()
	defaultPath := filepath.Join(dir, "api.token")
	writeTokenFile(t, defaultPath, "default-token", 0o600)
	explicitPath := filepath.Join(t.TempDir(), "explicit.token")
	writeTokenFile(t, explicitPath, "file-token", 0o600)

	// Programmatic token wins over everything.
	cfg := &clientConfig{UDS: filepath.Join(dir, "proxy.sock"), Token: "programmatic", TokenFile: explicitPath}
	t.Setenv("CRABBRO_API_TOKEN", "env-token")
	if tok, err := cfg.apiToken(); err != nil || tok != "programmatic" {
		t.Fatalf("programmatic apiToken = %q, %v", tok, err)
	}
	// --api-token-file wins over env and default file.
	cfg.Token = ""
	if tok, err := cfg.apiToken(); err != nil || tok != "file-token" {
		t.Fatalf("token-file apiToken = %q, %v", tok, err)
	}
	// Env wins over default api.token next to the socket.
	cfg.TokenFile = ""
	if tok, err := cfg.apiToken(); err != nil || tok != "env-token" {
		t.Fatalf("env apiToken = %q, %v", tok, err)
	}
	// Default api.token next to the socket is used when env is unset.
	t.Setenv("CRABBRO_API_TOKEN", "")
	if tok, err := cfg.apiToken(); err != nil || tok != "default-token" {
		t.Fatalf("default apiToken = %q, %v", tok, err)
	}
}

func TestAPITokenFileExplicitErrors(t *testing.T) {
	isolateTokenEnv(t)
	dir := t.TempDir()
	loose := filepath.Join(dir, "loose.token")
	writeTokenFile(t, loose, "secret-file-value", 0o640)
	empty := filepath.Join(dir, "empty.token")
	if err := os.WriteFile(empty, []byte("\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	for name, tc := range map[string]struct {
		path string
		want string
	}{
		"loose":   {loose, "chmod 600"},
		"missing": {filepath.Join(dir, "missing.token"), "no such file"},
		"empty":   {empty, "is empty"},
		"symlink": {filepath.Join(dir, "sym.token"), "regular file"},
		"world":   {loose, "chmod 600"},
	} {
		t.Run(name, func(t *testing.T) {
			if name == "symlink" {
				if err := os.Symlink(loose, tc.path); err != nil {
					t.Fatal(err)
				}
			}
			cfg := &clientConfig{TokenFile: tc.path}
			_, err := cfg.apiToken()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("apiToken error = %v, want %q", err, tc.want)
			}
			if strings.Contains(err.Error(), "secret-file-value") {
				t.Fatalf("error leaked token value: %v", err)
			}
		})
	}
}

func TestAPIExplicitEmptyTokenFileDoesNotFallBack(t *testing.T) {
	isolateTokenEnv(t)
	t.Setenv("CRABBRO_API_TOKEN", "env-token")
	cfg := &clientConfig{TokenFileExplicit: true}
	if _, err := cfg.apiToken(); err == nil || !strings.Contains(err.Error(), "requires a non-empty path") {
		t.Fatalf("explicit empty --api-token-file error = %v", err)
	}
	cfg.TokenFile = "   "
	if _, err := cfg.apiToken(); err == nil || !strings.Contains(err.Error(), "requires a non-empty path") {
		t.Fatalf("explicit whitespace --api-token-file error = %v", err)
	}
}

func TestRejectPlaintextAPITokenFlag(t *testing.T) {
	for _, args := range [][]string{
		{"--api-token", "super-secret"},
		{"--api-token=super-secret", "status"},
		{"-api-token", "super-secret"},
		{"--uds-path", "/tmp/x", "--api-token=super-secret"},
	} {
		err := rejectPlaintextFlag(args, "api-token", "--api-token-file <path> or the CRABBRO_API_TOKEN environment variable")
		if err == nil {
			t.Fatalf("accepted %v", args)
		}
		if !strings.Contains(err.Error(), "--api-token-file") {
			t.Fatalf("error = %v, want actionable --api-token-file hint", err)
		}
		if strings.Contains(err.Error(), "super-secret") {
			t.Fatalf("error echoed secret: %v", err)
		}
	}
	if err := rejectPlaintextFlag([]string{"--api-token-file", "/tmp/tok", "status"}, "api-token", "x"); err != nil {
		t.Fatalf("rejected --api-token-file: %v", err)
	}
	if err := rejectPlaintextFlag([]string{"--", "--api-token"}, "api-token", "x"); err != nil {
		t.Fatalf("rejected after -- terminator: %v", err)
	}
}
