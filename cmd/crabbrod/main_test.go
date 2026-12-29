package main

import (
	"context"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lidessen/crabbro/internal/api"
	"github.com/lidessen/crabbro/internal/gateway"
	"github.com/lidessen/crabbro/internal/gateway/config"
)

func newTestGatewayController(root string, opts gateway.Options) *gatewayController {
	opts.RootDir = root
	if opts.CaptureMode == "" {
		opts.CaptureMode = "off"
	}
	return &gatewayController{
		addr:    "127.0.0.1:0",
		bridge:  &offloadBridge{},
		api:     &api.Server{},
		options: opts,
	}
}

func TestGatewayControllerNonLoopbackFailClosed(t *testing.T) {
	c := newTestGatewayController(t.TempDir(), gateway.Options{ListenAddr: "0.0.0.0:0"})
	_, err := c.Start(context.Background(), api.GatewayStartRequest{ListenAddr: "0.0.0.0:0"})
	if err == nil || !strings.Contains(err.Error(), "requires --gateway-token") {
		t.Fatalf("expected fail-closed non-loopback error, got %v", err)
	}
	if c.gw != nil {
		t.Fatal("gateway should not be started")
	}
}

func TestGatewayControllerNonLoopbackWithToken(t *testing.T) {
	c := newTestGatewayController(t.TempDir(), gateway.Options{
		ListenAddr:     "0.0.0.0:0",
		Token:          "lan-token",
		TrustedProxies: []string{"127.0.0.1", "10.0.0.0/8"},
	})
	st, err := c.Start(context.Background(), api.GatewayStartRequest{})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Stop(context.Background())
	if !st.Enabled || c.gw.Token != "lan-token" {
		t.Fatalf("unexpected status %+v", st)
	}

	// A start request with invalid trusted proxies is rejected rather than
	// silently falling back to the daemon's configured list.
	c2 := newTestGatewayController(t.TempDir(), gateway.Options{ListenAddr: "127.0.0.1:0"})
	if _, err := c2.Start(context.Background(), api.GatewayStartRequest{
		ListenAddr:     "127.0.0.1:0",
		TrustedProxies: []string{"not-an-ip"},
	}); err == nil {
		t.Fatal("expected invalid trusted proxy error")
	}
}

func TestSplitGatewayList(t *testing.T) {
	got := splitGatewayList(" 127.0.0.1/32 , , 10.0.0.0/8 , ::1 ")
	want := []string{"127.0.0.1/32", "10.0.0.0/8", "::1"}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
	if len(splitGatewayList("")) != 0 {
		t.Fatal("empty list must yield no entries")
	}
}

func TestResolveGatewayStartupPrecedence(t *testing.T) {
	home := t.TempDir()
	gwRoot := filepath.Join(home, "gateway")
	if err := config.SaveServerConfig(gwRoot, config.ServerConfig{
		ListenAddr:     "0.0.0.0:23881",
		TrustedProxies: []string{"127.0.0.1"},
	}); err != nil {
		t.Fatalf("SaveServerConfig: %v", err)
	}
	if err := os.WriteFile(filepath.Join(home, gatewayTokenFile), []byte("file-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// No flags -> inherits server.yaml + gateway.token
	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	addr := fs.String("gateway-addr", "127.0.0.1:23881", "")
	tok := fs.String("gateway-token", "", "")
	tp := fs.String("gateway-trusted-proxies", "", "")
	_ = fs.Parse(nil)
	got, err := resolveGatewayStartup(fs, home, gwRoot, *addr, *tok, *tp)
	if err != nil {
		t.Fatalf("resolveGatewayStartup: %v", err)
	}
	if got.Addr != "0.0.0.0:23881" || got.Token != "file-token" || len(got.TrustedProxies) != 1 || got.TrustedProxies[0] != "127.0.0.1" {
		t.Fatalf("unexpected startup config: %+v", got)
	}

	// Explicit flags override server.yaml + gateway.token
	fs2 := flag.NewFlagSet("test2", flag.ContinueOnError)
	addr2 := fs2.String("gateway-addr", "127.0.0.1:23881", "")
	tok2 := fs2.String("gateway-token", "", "")
	tp2 := fs2.String("gateway-trusted-proxies", "", "")
	_ = fs2.Parse([]string{"--gateway-addr", "127.0.0.1:23881", "--gateway-token", "cli-token", "--gateway-trusted-proxies", "10.0.0.0/8"})
	got2, err := resolveGatewayStartup(fs2, home, gwRoot, *addr2, *tok2, *tp2)
	if err != nil {
		t.Fatalf("resolveGatewayStartup override: %v", err)
	}
	if got2.Addr != "127.0.0.1:23881" || got2.Token != "cli-token" || len(got2.TrustedProxies) != 1 || got2.TrustedProxies[0] != "10.0.0.0/8" {
		t.Fatalf("unexpected override config: %+v", got2)
	}
}

func TestGatewayControllerHotRestartPersistAndRollback(t *testing.T) {
	root := t.TempDir()
	c := newTestGatewayController(root, gateway.Options{ListenAddr: "127.0.0.1:0"})
	st, err := c.Start(context.Background(), api.GatewayStartRequest{ListenAddr: "127.0.0.1:0"})
	if err != nil {
		t.Fatalf("initial start: %v", err)
	}
	defer c.Stop(context.Background())
	if !st.Enabled {
		t.Fatal("expected gateway enabled")
	}

	// Hot-restart to non-loopback without auth token must fail AND roll back to running loopback!
	if _, err := c.Start(context.Background(), api.GatewayStartRequest{
		ListenAddr: "0.0.0.0:0",
		Restart:    true,
		Persist:    true,
	}); err == nil {
		t.Fatal("expected non-loopback restart without token to fail")
	}
	if c.gw == nil {
		t.Fatal("expected rollback to keep gateway running")
	}
	if _, exists, err := config.LoadServerConfig(root); err != nil || exists {
		t.Fatalf("failed restart must not persist server.yaml: exists=%t err=%v", exists, err)
	}

	// Now give a master token and hot-restart + persist to 0.0.0.0:0.
	c.options.Token = "lan-secret"
	st2, err := c.Start(context.Background(), api.GatewayStartRequest{
		ListenAddr: "0.0.0.0:0",
		Restart:    true,
		Persist:    true,
	})
	if err != nil {
		t.Fatalf("hot-restart with token: %v", err)
	}
	if !st2.Enabled {
		t.Fatal("expected gateway enabled after hot-restart")
	}
	saved, exists, err := config.LoadServerConfig(root)
	if err != nil || !exists || saved.ListenAddr != "0.0.0.0:0" {
		t.Fatalf("expected persisted server.yaml, got (%+v, %t, %v)", saved, exists, err)
	}
}
