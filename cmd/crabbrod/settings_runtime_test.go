package main

import (
	"context"
	"flag"
	"os"
	"path/filepath"
	"testing"

	"github.com/lidessen/crabbro/internal/api"
	"github.com/lidessen/crabbro/internal/gateway"
	"github.com/lidessen/crabbro/internal/mitm"
	"github.com/lidessen/crabbro/internal/settings"
)

func TestResolveDaemonStartupHistoryAndPrecedence(t *testing.T) {
	home := t.TempDir()
	doc, _, err := settings.ApplyPatch(settings.File{Version: 1}, map[string]any{
		settings.KeyProxyAddr:         "127.0.0.1:24880",
		settings.KeyHistoryEnabled:    false,
		settings.KeyGatewayListenAddr: "0.0.0.0:23881",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := settings.SaveFile(home, doc); err != nil {
		t.Fatal(err)
	}

	// Default flags (not visited) must honor config.yaml.
	fs := flag.NewFlagSet("t1", flag.ContinueOnError)
	fv := daemonFlagValues{}
	fs.StringVar(&fv.proxyAddr, "proxy-addr", "localhost:23880", "")
	fs.StringVar(&fv.historyPath, "history", "", "")
	fs.StringVar(&fv.gatewayAddr, "gateway-addr", "127.0.0.1:23881", "")
	_ = fs.Parse(nil)
	got, err := resolveDaemonStartup(fs, home, fv)
	if err != nil {
		t.Fatal(err)
	}
	if got.Resolved.Values.ProxyAddr != "127.0.0.1:24880" || got.HistoryPath != "" || got.Resolved.Values.GatewayListenAddr != "0.0.0.0:23881" {
		t.Fatalf("unexpected resolved startup: %+v (hist=%q)", got.Resolved.Values, got.HistoryPath)
	}

	// Explicit --history /custom.db overrides history.enabled=false.
	fs2 := flag.NewFlagSet("t2", flag.ContinueOnError)
	fv2 := daemonFlagValues{}
	fs2.StringVar(&fv2.historyPath, "history", "", "")
	_ = fs2.Parse([]string{"--history", "/tmp/custom.db"})
	got2, err := resolveDaemonStartup(fs2, home, fv2)
	if err != nil {
		t.Fatal(err)
	}
	if !got2.Resolved.Values.HistoryEnabled || got2.HistoryPath != "/tmp/custom.db" {
		t.Fatalf("expected explicit --history path to enable history, got enabled=%t path=%q",
			got2.Resolved.Values.HistoryEnabled, got2.HistoryPath)
	}
}

func TestSettingsControllerPatchApplyRollbackAndOff(t *testing.T) {
	home := t.TempDir()
	gwRoot := filepath.Join(home, "gateway")
	if err := os.MkdirAll(gwRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	ca, err := mitm.GenerateCA()
	if err != nil {
		t.Fatal(err)
	}
	mitmH := mitm.NewMITMHandler(ca, 32)
	published := 0

	gwCtrl := newTestGatewayController(gwRoot, gateway.Options{ListenAddr: "127.0.0.1:0"})
	if _, err := gwCtrl.Start(context.Background(), api.GatewayStartRequest{ListenAddr: "127.0.0.1:0"}); err != nil {
		t.Fatal(err)
	}
	defer gwCtrl.Stop(context.Background())

	ctrl := &settingsController{
		homeDir:       home,
		flagOverrides: map[string]any{},
		mitmHandler:   mitmH,
		publishMITM:   func() { published++ },
		gwCtrl:        gwCtrl,
	}

	// 1. Live MITM + restart-required proxy.addr.
	resp, err := ctrl.Patch(context.Background(), map[string]any{
		settings.KeyMITMEnabled: true,
		settings.KeyMITMAllow:   []string{"api.anthropic.com"},
		settings.KeyProxyAddr:   "127.0.0.1:24880",
	})
	if err != nil {
		t.Fatalf("Patch live+restart: %v", err)
	}
	if !mitmH.Enabled() || published != 1 {
		t.Fatalf("expected live MITM apply, enabled=%t published=%d", mitmH.Enabled(), published)
	}
	if len(resp.RestartRequired) != 1 || resp.RestartRequired[0] != settings.KeyProxyAddr {
		t.Fatalf("unexpected restartRequired: %v", resp.RestartRequired)
	}

	// 2. Non-loopback without token must fail, roll back running gateway, and NOT write config.yaml.
	if _, err := ctrl.Patch(context.Background(), map[string]any{
		settings.KeyGatewayListenAddr: "0.0.0.0:0",
	}); err == nil {
		t.Fatal("expected non-loopback patch without token to fail")
	}
	if gwCtrl.gw == nil {
		t.Fatal("expected rollback to keep gateway running")
	}
	saved, _, err := settings.LoadFile(home)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Gateway != nil && saved.Gateway.ListenAddr != nil {
		t.Fatalf("failed patch must not persist gateway.listen_addr, got %q", *saved.Gateway.ListenAddr)
	}

	// 3. Setting gateway.listen_addr=off must stop the running gateway (never bind loopback!).
	if _, err := ctrl.Patch(context.Background(), map[string]any{
		settings.KeyGatewayListenAddr: "off",
	}); err != nil {
		t.Fatalf("Patch listen_addr=off: %v", err)
	}
	if gwCtrl.gw != nil {
		t.Fatal("expected gateway.listen_addr=off to stop running gateway")
	}

	// 4. Updating gateway.capture_mode while gateway is off updates options without starting it.
	if _, err := ctrl.Patch(context.Background(), map[string]any{
		settings.KeyGatewayCaptureMode: "metadata-only",
	}); err != nil {
		t.Fatalf("Patch capture_mode while off: %v", err)
	}
	if gwCtrl.gw != nil || gwCtrl.options.CaptureMode != "metadata-only" {
		t.Fatalf("unexpected state after capture_mode patch while off: gw=%v mode=%q", gwCtrl.gw, gwCtrl.options.CaptureMode)
	}
}
