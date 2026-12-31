package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func noEnv(string) string { return "" }

func TestResolveWebAPITokenPrecedence(t *testing.T) {
	dir := t.TempDir()
	uds := filepath.Join(dir, "proxy.sock")
	writeWebToken(t, filepath.Join(dir, "api.token"), "default-token", 0o600)
	explicit := filepath.Join(t.TempDir(), "explicit.token")
	writeWebToken(t, explicit, "file-token", 0o600)
	env := func(key string) string {
		if key == "CRABBRO_API_TOKEN" {
			return "env-token"
		}
		return ""
	}

	if tok, err := resolveWebAPIToken(uds, explicit, env); err != nil || tok != "file-token" {
		t.Fatalf("token file = %q, %v", tok, err)
	}
	if tok, err := resolveWebAPIToken(uds, "", env); err != nil || tok != "env-token" {
		t.Fatalf("env token = %q, %v", tok, err)
	}
	if tok, err := resolveWebAPIToken(uds, "", noEnv); err != nil || tok != "default-token" {
		t.Fatalf("default token = %q, %v", tok, err)
	}
	if tok, err := resolveWebAPIToken(filepath.Join(t.TempDir(), "missing.sock"), "", noEnv); err != nil || tok != "" {
		t.Fatalf("missing default token = %q, %v", tok, err)
	}
}

func TestResolveWebAPITokenExplicitEmptyFileFailsClosed(t *testing.T) {
	dir := t.TempDir()
	uds := filepath.Join(dir, "proxy.sock")
	writeWebToken(t, filepath.Join(dir, "api.token"), "default-token", 0o600)
	env := func(string) string { return "env-token" }
	if _, err := resolveWebAPITokenChecked(uds, "", true, env); err == nil || !strings.Contains(err.Error(), "requires a non-empty path") {
		t.Fatalf("explicit empty --api-token-file error = %v", err)
	}
	if tok, err := resolveWebAPITokenChecked(uds, "", false, env); err != nil || tok != "env-token" {
		t.Fatalf("non-explicit empty token file = %q, %v", tok, err)
	}
}

func TestResolveWebAPITokenFailsClosed(t *testing.T) {
	dir := t.TempDir()
	uds := filepath.Join(dir, "proxy.sock")
	loose := filepath.Join(dir, "api.token")
	writeWebToken(t, loose, "web-secret-token", 0o644)

	_, err := resolveWebAPIToken(uds, "", noEnv)
	if err == nil || !strings.Contains(err.Error(), "chmod 600") {
		t.Fatalf("loose default token error = %v", err)
	}
	if strings.Contains(err.Error(), "web-secret-token") {
		t.Fatalf("error leaked token: %v", err)
	}
	_, err = resolveWebAPIToken(uds, loose, noEnv)
	if err == nil || !strings.Contains(err.Error(), "chmod 600") {
		t.Fatalf("loose explicit token error = %v", err)
	}
	symlink := filepath.Join(dir, "sym.token")
	if err := os.Symlink(loose, symlink); err != nil {
		t.Fatal(err)
	}
	_, err = resolveWebAPIToken(uds, symlink, noEnv)
	if err == nil || !strings.Contains(err.Error(), "regular file") {
		t.Fatalf("symlink token error = %v", err)
	}
	empty := filepath.Join(dir, "empty.token")
	if err := os.WriteFile(empty, []byte("\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = resolveWebAPIToken(uds, empty, noEnv)
	if err == nil || !strings.Contains(err.Error(), "is empty") {
		t.Fatalf("empty token error = %v", err)
	}
	info, statErr := os.Stat(loose)
	if statErr != nil {
		t.Fatal(statErr)
	}
	if got := info.Mode().Perm(); got != 0o644 {
		t.Fatalf("read path silently changed token file mode to %o", got)
	}
}

func TestRejectPlaintextAPITokenFlagWeb(t *testing.T) {
	for _, args := range [][]string{
		{"--api-token", "web-secret-value"},
		{"--api-token=web-secret-value"},
		{"--uds-path", "/tmp/x", "-api-token=web-secret-value"},
	} {
		err := rejectPlaintextAPITokenFlag(args)
		if err == nil {
			t.Fatalf("accepted %v", args)
		}
		if !strings.Contains(err.Error(), "--api-token-file") || strings.Contains(err.Error(), "web-secret-value") {
			t.Fatalf("error = %v", err)
		}
	}
	if err := rejectPlaintextAPITokenFlag([]string{"--api-token-file", "/tmp/token"}); err != nil {
		t.Fatalf("rejected --api-token-file: %v", err)
	}
}

func writeWebToken(t *testing.T, path, token string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}
