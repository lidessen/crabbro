package settings

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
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
	if _, err := SaveFile(dir, doc); err != nil {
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

func TestSaveFileDetectsConcurrentConflicts(t *testing.T) {
	dir := t.TempDir()

	// Two writers load the same absent base state.
	loadedA, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	loadedB, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	docA, _, err := ApplyPatch(loadedA.File, map[string]any{KeyGatewayCaptureMode: "metadata-only"})
	if err != nil {
		t.Fatal(err)
	}
	docB, _, err := ApplyPatch(loadedB.File, map[string]any{KeyGatewayCaptureMode: "off"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := SaveFile(dir, docA); err != nil {
		t.Fatalf("first SaveFile: %v", err)
	}
	if _, err := SaveFile(dir, docB); !errors.Is(err, ErrConfigConflict) {
		t.Fatalf("stale SaveFile error = %v, want ErrConfigConflict", err)
	} else if !strings.Contains(err.Error(), "changed since it was loaded") {
		t.Fatalf("conflict error = %v, want actionable message", err)
	}
	// The successful write is preserved and no temp files remain.
	data, err := os.ReadFile(Path(dir))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "metadata-only") || strings.Contains(string(data), "off") {
		t.Fatalf("config content overwritten by stale writer:\n%s", data)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.Contains(entry.Name(), ".tmp-") {
			t.Fatalf("temporary file left behind: %s", entry.Name())
		}
	}

	// Both writers load the same existing config; the second save conflicts.
	loadedC, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	loadedD, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	docC, _, err := ApplyPatch(loadedC.File, map[string]any{KeyGatewayCaptureMode: "preview"})
	if err != nil {
		t.Fatal(err)
	}
	docD, _, err := ApplyPatch(loadedD.File, map[string]any{KeyHistoryRetention: "7d"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := SaveFile(dir, docC); err != nil {
		t.Fatalf("SaveFile C: %v", err)
	}
	if _, err := SaveFile(dir, docD); !errors.Is(err, ErrConfigConflict) {
		t.Fatalf("stale SaveFile D error = %v, want ErrConfigConflict", err)
	}
	data, err = os.ReadFile(Path(dir))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "preview") || strings.Contains(string(data), "7d") {
		t.Fatalf("stale writer D overwrote config C:\n%s", data)
	}
}

func TestSaveFileSequentialSaveRefreshesRevisionAndIsolatesSiblings(t *testing.T) {
	dir := t.TempDir()
	loaded, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	doc, _, err := ApplyPatch(loaded.File, map[string]any{KeyGatewayCaptureMode: "metadata-only"})
	if err != nil {
		t.Fatal(err)
	}
	sibling, _, err := ApplyPatch(loaded.File, map[string]any{KeyGatewayCaptureMode: "off"})
	if err != nil {
		t.Fatal(err)
	}
	saved, err := SaveFile(dir, doc)
	if err != nil {
		t.Fatalf("first SaveFile: %v", err)
	}
	if saved.base == nil || !saved.base.exists {
		t.Fatalf("saved base was not refreshed: %+v", saved.base)
	}
	if sibling.base != loaded.File.base {
		t.Fatalf("sibling base pointer mutated by saving another clone")
	}

	next, _, err := ApplyPatch(saved, map[string]any{KeyHistoryRetention: "7d"})
	if err != nil {
		t.Fatalf("ApplyPatch after save: %v", err)
	}
	saved2, err := SaveFile(dir, next)
	if err != nil {
		t.Fatalf("sequential SaveFile: %v", err)
	}
	if saved2.base == nil || saved2.base == saved.base || !saved2.base.exists {
		t.Fatalf("sequential save did not issue a fresh base revision: %+v", saved2.base)
	}
	final, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	res := Resolve(final, nil)
	if res.Values.GatewayCaptureMode != "metadata-only" || res.Values.HistoryRetention != 7*24*time.Hour {
		t.Fatalf("sequential saves lost values: %+v", res.Values)
	}

	if _, err := SaveFile(dir, sibling); !errors.Is(err, ErrConfigConflict) {
		t.Fatalf("saved sibling error = %v, want ErrConfigConflict", err)
	}
	if sibling.base != loaded.File.base {
		t.Fatalf("sibling base pointer mutated by conflict check")
	}
}

func TestSaveFileSerializesConcurrentWriters(t *testing.T) {
	dir := t.TempDir()
	loaded, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	initial, _, err := ApplyPatch(loaded.File, map[string]any{KeyGatewayCaptureMode: "preview"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := SaveFile(dir, initial); err != nil {
		t.Fatal(err)
	}

	const workers = 8
	start := make(chan struct{})
	errs := make(chan error, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		base, err := Load(dir)
		if err != nil {
			t.Fatal(err)
		}
		doc, _, err := ApplyPatch(base.File, map[string]any{KeyHistoryMaxRows: 100 + i})
		if err != nil {
			t.Fatal(err)
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, err := SaveFile(dir, doc)
			errs <- err
		}()
	}
	close(start)
	wg.Wait()
	close(errs)

	successes, conflicts := 0, 0
	for err := range errs {
		switch {
		case err == nil:
			successes++
		case errors.Is(err, ErrConfigConflict):
			conflicts++
		default:
			t.Fatalf("unexpected SaveFile error: %v", err)
		}
	}
	if successes != 1 || conflicts != workers-1 {
		t.Fatalf("successes=%d conflicts=%d, want 1 and %d", successes, conflicts, workers-1)
	}
}

func TestLoadEmitsLegacyDeprecationWarnings(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "mitm.yaml"), []byte("version: 1\nenabled: true\nallow:\n  - api.anthropic.com\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := gwconfig.SaveServerConfig(filepath.Join(dir, "gateway"), gwconfig.ServerConfig{ListenAddr: "0.0.0.0:23881"}); err != nil {
		t.Fatal(err)
	}

	oldStderr := os.Stderr
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr = w
	_, loadErr := Load(dir)
	_ = w.Close()
	os.Stderr = oldStderr
	output, readErr := io.ReadAll(r)
	_ = r.Close()
	if loadErr != nil {
		t.Fatalf("Load: %v", loadErr)
	}
	if readErr != nil {
		t.Fatal(readErr)
	}
	text := string(output)
	for _, want := range []string{"mitm.yaml", "server.yaml", "deprecated", "config.yaml"} {
		if !strings.Contains(text, want) {
			t.Fatalf("legacy warning missing %q: %q", want, text)
		}
	}
	if strings.Count(text, "deprecated") < 2 {
		t.Fatalf("expected warnings for both legacy files: %q", text)
	}
}

func TestResolveEnvPrecedenceAndFailClosed(t *testing.T) {
	doc, _, err := ApplyPatch(File{Version: 1}, map[string]any{
		KeyProxyAddr:      "127.0.0.1:24880",
		KeyHistoryMaxRows: 500,
	})
	if err != nil {
		t.Fatal(err)
	}
	loaded := Loaded{File: doc}
	env := map[string]string{
		"CRABBRO_PROXY_ADDR":       "127.0.0.1:25880",
		"CRABBRO_HISTORY_MAX_ROWS": "750",
	}
	lookup := func(key string) (string, bool) {
		v, ok := env[key]
		return v, ok
	}
	res, err := ResolveEnv(loaded, map[string]any{KeyProxyAddr: "127.0.0.1:26880"}, lookup)
	if err != nil {
		t.Fatal(err)
	}
	if res.Values.ProxyAddr != "127.0.0.1:26880" {
		t.Fatalf("flag should beat env: %q", res.Values.ProxyAddr)
	}
	if res.Values.HistoryMaxRows != 750 || res.ByKey[KeyHistoryMaxRows].Source != SourceEnv {
		t.Fatalf("env should beat config: %+v", res.ByKey[KeyHistoryMaxRows])
	}
	env["CRABBRO_PROXY_ADDR"] = "127.0.0.1:25880"
	res, err = ResolveEnv(loaded, nil, lookup)
	if err != nil {
		t.Fatal(err)
	}
	if res.Values.ProxyAddr != "127.0.0.1:25880" || res.ByKey[KeyProxyAddr].Source != SourceEnv {
		t.Fatalf("env should be effective without flag: %+v", res.ByKey[KeyProxyAddr])
	}

	env["CRABBRO_HISTORY_ENABLED"] = ""
	if _, err := ResolveEnv(loaded, nil, lookup); err == nil {
		t.Fatal("empty explicit env bool must fail closed")
	}
	env["CRABBRO_HISTORY_ENABLED"] = "maybe"
	if _, err := ResolveEnv(loaded, nil, lookup); err == nil {
		t.Fatal("invalid env bool must fail closed")
	}
	env["CRABBRO_HISTORY_ENABLED"] = "off"
	res, err = ResolveEnv(loaded, nil, lookup)
	if err != nil || res.Values.HistoryEnabled {
		t.Fatalf("explicit false env not honored: %+v err=%v", res.Values, err)
	}
	if EnvVarForSetting(KeyProxyAddr) != "CRABBRO_PROXY_ADDR" {
		t.Fatalf("EnvVarForSetting = %q", EnvVarForSetting(KeyProxyAddr))
	}
}
