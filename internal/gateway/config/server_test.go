package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestServerConfigSaveAndLoad(t *testing.T) {
	root := t.TempDir()

	cfg, exists, err := LoadServerConfig(root)
	if err != nil || exists || cfg.Version != 1 || cfg.ListenAddr != "" {
		t.Fatalf("missing file load = (%+v, %t, %v)", cfg, exists, err)
	}

	want := ServerConfig{
		ListenAddr:     "0.0.0.0:23881",
		TrustedProxies: []string{"127.0.0.1", "10.0.0.0/8"},
	}
	if err := SaveServerConfig(root, want); err != nil {
		t.Fatalf("SaveServerConfig: %v", err)
	}
	got, exists, err := LoadServerConfig(root)
	if err != nil || !exists {
		t.Fatalf("LoadServerConfig after save = (%+v, %t, %v)", got, exists, err)
	}
	if got.Version != 1 || got.ListenAddr != want.ListenAddr || len(got.TrustedProxies) != 2 {
		t.Fatalf("loaded mismatch: got %+v, want %+v", got, want)
	}

	// Reject unknown fields and invalid address/CIDR.
	if err := SaveServerConfig(root, ServerConfig{ListenAddr: "not-a-host-port"}); err == nil {
		t.Fatal("expected error for invalid listenAddr")
	}
	if err := SaveServerConfig(root, ServerConfig{ListenAddr: "127.0.0.1:23881", TrustedProxies: []string{"bad-cidr"}}); err == nil {
		t.Fatal("expected error for invalid trustedProxies")
	}
	if err := os.WriteFile(filepath.Join(root, ServerConfigFile), []byte("version: 1\nunknownField: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := LoadServerConfig(root); err == nil {
		t.Fatal("expected error for unknown YAML field in server.yaml")
	}
}
