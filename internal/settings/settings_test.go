package settings

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	gwconfig "github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/shared"
)

func TestDefaultsMatchSharedConstants(t *testing.T) {
	d := DefaultValues()
	if d.ProxyAddr != shared.DefaultProxyAddr ||
		d.APITCPAddr != shared.DefaultTCPAddr ||
		d.RingBufferSize != shared.DefaultRingBufferCapacity ||
		d.HistoryRetention != shared.DefaultHistoryRetention ||
		d.HistoryMaxRows != shared.DefaultHistoryMaxRows ||
		d.GatewayListenAddr != shared.DefaultGatewayAddr ||
		d.GatewayMaxRequestBody != shared.DefaultMaxGatewayRequestBody ||
		d.GatewayUsageRetention != shared.DefaultGatewayUsageRetention {
		t.Fatalf("defaults drifted from shared constants: %+v", d)
	}
}

func TestSaveLoadPrecedenceAndLegacyFallback(t *testing.T) {
	dir := t.TempDir()

	// Seed legacy mitm.yaml and gateway/server.yaml.
	mitmYAML := "version: 1\nenabled: true\nallow:\n  - api.anthropic.com\n"
	if err := os.WriteFile(filepath.Join(dir, "mitm.yaml"), []byte(mitmYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	gwDir := filepath.Join(dir, "gateway")
	if err := gwconfig.SaveServerConfig(gwDir, gwconfig.ServerConfig{
		ListenAddr:     "0.0.0.0:23881",
		TrustedProxies: []string{"127.0.0.1"},
	}); err != nil {
		t.Fatal(err)
	}

	// Without config.yaml, legacy files are read-only fallbacks.
	loaded, err := Load(dir)
	if err != nil {
		t.Fatalf("Load legacy: %v", err)
	}
	res := Resolve(loaded, nil)
	if !res.Values.MITMEnabled || len(res.Values.MITMAllow) != 1 || res.Values.MITMAllow[0] != "api.anthropic.com" {
		t.Fatalf("expected legacy mitm fallback, got %+v", res.Values)
	}
	if res.Values.GatewayListenAddr != "0.0.0.0:23881" || res.ByKey[KeyGatewayListenAddr].Source != SourceLegacy {
		t.Fatalf("expected legacy gateway fallback, got %+v", res.ByKey[KeyGatewayListenAddr])
	}

	// Patch and save config.yaml -> config.yaml overrides legacy.
	doc, touched, err := ApplyPatch(loaded.File, map[string]any{
		KeyGatewayListenAddr:  "127.0.0.1:23881",
		KeyMITMAllow:          []string{"api.openai.com"},
		KeyGatewayCaptureMode: "metadata-only",
		KeyHistoryRetention:   "14d",
	})
	if err != nil {
		t.Fatalf("ApplyPatch: %v", err)
	}
	if len(touched) != 4 {
		t.Fatalf("expected 4 touched keys, got %v", touched)
	}
	if err := SaveFile(dir, doc); err != nil {
		t.Fatalf("SaveFile: %v", err)
	}

	loaded2, err := Load(dir)
	if err != nil {
		t.Fatalf("Load after save: %v", err)
	}
	// Explicit CLI flag still wins over config.yaml.
	res2 := Resolve(loaded2, map[string]any{
		KeyGatewayListenAddr: "0.0.0.0:29999",
	})
	if res2.Values.GatewayListenAddr != "0.0.0.0:29999" || res2.ByKey[KeyGatewayListenAddr].Source != SourceFlag {
		t.Fatalf("expected flag override to win, got %+v", res2.ByKey[KeyGatewayListenAddr])
	}
	if res2.ByKey[KeyGatewayListenAddr].Saved != "127.0.0.1:23881" {
		t.Fatalf("expected saved value preserved under flag override, got %+v", res2.ByKey[KeyGatewayListenAddr])
	}
	if res2.Values.HistoryRetention != 14*24*time.Hour || res2.Values.GatewayCaptureMode != "metadata-only" {
		t.Fatalf("unexpected saved values: %+v", res2.Values)
	}
	if len(res2.Values.MITMAllow) != 1 || res2.Values.MITMAllow[0] != "api.openai.com" {
		t.Fatalf("config.yaml mitm.allow should override legacy mitm.yaml, got %v", res2.Values.MITMAllow)
	}

	// Unset restores default/fallback cleanly.
	doc3, _, err := ApplyPatch(loaded2.File, map[string]any{KeyGatewayCaptureMode: nil})
	if err != nil {
		t.Fatalf("unset: %v", err)
	}
	if doc3.Gateway == nil || doc3.Gateway.CaptureMode != nil {
		t.Fatalf("expected capture_mode unset, got %+v", doc3.Gateway)
	}
}

func TestValidationRejectsInvalidValues(t *testing.T) {
	badPatches := []map[string]any{
		{"unknown.key": "x"},
		{KeyProxyAddr: "not-a-port"},
		{KeyGatewayListenAddr: "bad:99999"},
		{KeyGatewayTrustedProxies: []string{"not-a-cidr"}},
		{KeyGatewayNoAuthCIDRs: []string{"not-a-cidr"}},
		{KeyGatewayNoAuthCIDRs: []string{"0.0.0.0/0"}},
		{KeyGatewayNoAuthCIDRs: []string{"::/0"}},
		{KeyGatewayCaptureMode: "bogus"},
		{KeyMITMAllow: []string{"bad host!"}},
		{KeyHistoryRetention: "-5m"},
		{KeyRingBufferSize: 0},
	}
	for _, p := range badPatches {
		if _, _, err := ApplyPatch(File{Version: 1}, p); err == nil {
			t.Fatalf("expected validation error for patch %+v", p)
		}
	}
}
