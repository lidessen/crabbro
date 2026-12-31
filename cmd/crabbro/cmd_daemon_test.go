package main

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/lidessen/crabbro/internal/shared"
)

func TestDaemonStartArgsGatewayFlags(t *testing.T) {
	cfg := &clientConfig{UDS: "/tmp/crabbro-test.sock", TCP: "127.0.0.1:23882", TCPExplicit: true}
	tokenPath := filepath.Join(t.TempDir(), "gateway.token")
	writeTokenFile(t, tokenPath, "lan-token", 0o600)
	spec, err := daemonStartSpecFor(cfg, []string{
		"--proxy-addr", shared.DefaultProxyAddr,
		"--gateway-addr", "0.0.0.0:23881",
		"--gateway-token-file", tokenPath,
		"--gateway-trusted-proxies", "127.0.0.1/32, 10.0.0.0/8",
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"--uds-path", cfg.UDS,
		"--tcp-addr", cfg.TCP,
		"--gateway-addr", "0.0.0.0:23881",
		"--gateway-trusted-proxies", "127.0.0.1/32, 10.0.0.0/8",
		"--proxy-addr", shared.DefaultProxyAddr,
	}
	if !reflect.DeepEqual(spec.argv, want) {
		t.Fatalf("argv = %v, want %v", spec.argv, want)
	}
	for _, arg := range spec.argv {
		if strings.Contains(arg, "lan-token") || arg == tokenPath {
			t.Fatalf("argv leaks token or secret file path: %v", spec.argv)
		}
	}
	wantEnv := []string{"CRABBRO_GATEWAY_TOKEN=lan-token"}
	if !reflect.DeepEqual(spec.env, wantEnv) {
		t.Fatalf("env = %v, want %v", spec.env, wantEnv)
	}
	merged := mergeEnv([]string{"PATH=/bin", "CRABBRO_GATEWAY_TOKEN=old"}, spec.env)
	var seen int
	for _, entry := range merged {
		if strings.HasPrefix(entry, "CRABBRO_GATEWAY_TOKEN=") {
			seen++
			if entry != "CRABBRO_GATEWAY_TOKEN=lan-token" {
				t.Fatalf("merged env = %v", merged)
			}
		}
	}
	if seen != 1 {
		t.Fatalf("merged env has %d token entries: %v", seen, merged)
	}
}

func TestDaemonStartArgsRejectsPlaintextGatewayToken(t *testing.T) {
	cfg := &clientConfig{UDS: "/tmp/crabbro-test.sock"}
	for _, args := range [][]string{
		{"--gateway-token", "lan-secret-value"},
		{"--gateway-token=lan-secret-value"},
		{"--gateway-addr", "0.0.0.0:23881", "--gateway-token", "lan-secret-value"},
	} {
		_, err := daemonStartSpecFor(cfg, args)
		if err == nil {
			t.Fatalf("accepted plaintext gateway token args %v", args)
		}
		if !strings.Contains(err.Error(), "--gateway-token-file") {
			t.Fatalf("error = %v, want --gateway-token-file hint", err)
		}
		if strings.Contains(err.Error(), "lan-secret-value") {
			t.Fatalf("error echoed secret: %v", err)
		}
	}
}

func TestDaemonStartArgsGatewayTokenFileFailClosed(t *testing.T) {
	cfg := &clientConfig{UDS: "/tmp/crabbro-test.sock"}
	dir := t.TempDir()
	loose := filepath.Join(dir, "loose.token")
	writeTokenFile(t, loose, "secret-gateway-token", 0o644)
	empty := filepath.Join(dir, "empty.token")
	if err := os.WriteFile(empty, []byte("\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	symlink := filepath.Join(dir, "sym.token")
	if err := os.Symlink(loose, symlink); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		path string
		want string
	}{
		"loose":      {loose, "chmod 600"},
		"missing":    {filepath.Join(dir, "missing.token"), "no such file"},
		"empty":      {empty, "is empty"},
		"empty-path": {"", "requires a path"},
		"symlink":    {symlink, "regular file"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := daemonStartSpecFor(cfg, []string{"--gateway-token-file", tc.path})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want %q", err, tc.want)
			}
			if strings.Contains(err.Error(), "secret-gateway-token") {
				t.Fatalf("error leaked secret: %v", err)
			}
		})
	}
}

func TestDaemonStartRejectsPlaintextTokenBeforeLoadingSettings(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte("version: [invalid\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := &clientConfig{UDS: filepath.Join(dir, "proxy.sock")}
	err := cmdDaemonStart(cfg, []string{"--gateway-token", "lan-secret-value"})
	if err == nil || !strings.Contains(err.Error(), "plaintext --gateway-token is rejected") {
		t.Fatalf("cmdDaemonStart error = %v, want plaintext token rejection before settings load", err)
	}
	if strings.Contains(err.Error(), "lan-secret-value") {
		t.Fatalf("error echoed secret: %v", err)
	}
}

func TestDaemonStartArgsDefaults(t *testing.T) {
	cfg := &clientConfig{UDS: "/tmp/crabbro-test.sock", TCP: shared.DefaultTCPAddr}
	argv, err := daemonStartArgs(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Default invocation must NOT forward --proxy-addr, --tcp-addr, or --gateway-*
	// so crabbrod honors ~/.crabbro/config.yaml cleanly.
	want := []string{"--uds-path", cfg.UDS}
	if !reflect.DeepEqual(argv, want) {
		t.Fatalf("argv = %v, want %v", argv, want)
	}
}
