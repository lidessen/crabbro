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
	if err == nil || !strings.Contains(err.Error(), "requires a gateway token") || !strings.Contains(err.Error(), "CRABBRO_GATEWAY_TOKEN") {
		t.Fatalf("expected fail-closed non-loopback error, got %v", err)
	}
	if strings.Contains(err.Error(), "requires --gateway-token") {
		t.Fatalf("error still recommends plaintext --gateway-token: %v", err)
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
	t.Setenv("CRABBRO_GATEWAY_TOKEN", "")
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
	tokFile := fs.String("gateway-token-file", "", "")
	tp := fs.String("gateway-trusted-proxies", "", "")
	_ = fs.Parse(nil)
	got, err := resolveGatewayStartup(fs, home, gwRoot, *addr, *tok, *tp)
	if err != nil {
		t.Fatalf("resolveGatewayStartup: %v", err)
	}
	if got.Addr != "0.0.0.0:23881" || got.Token != "file-token" || len(got.TrustedProxies) != 1 || got.TrustedProxies[0] != "127.0.0.1" {
		t.Fatalf("unexpected startup config: %+v", got)
	}

	// Explicit flags override server.yaml + gateway.token; plaintext tokens are rejected.
	explicitTokenPath := filepath.Join(home, "explicit.token")
	if err := os.WriteFile(explicitTokenPath, []byte("cli-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CRABBRO_GATEWAY_TOKEN", "env-token")
	fs2 := flag.NewFlagSet("test2", flag.ContinueOnError)
	addr2 := fs2.String("gateway-addr", "127.0.0.1:23881", "")
	tok2 := fs2.String("gateway-token", "", "")
	tokFile2 := fs2.String("gateway-token-file", "", "")
	tp2 := fs2.String("gateway-trusted-proxies", "", "")
	_ = fs2.Parse([]string{"--gateway-addr", "127.0.0.1:23881", "--gateway-token-file", explicitTokenPath, "--gateway-trusted-proxies", "10.0.0.0/8"})
	got2, err := resolveGatewayStartup(fs2, home, gwRoot, *addr2, *tok2, *tp2)
	if err != nil {
		t.Fatalf("resolveGatewayStartup override: %v", err)
	}
	if got2.Addr != "127.0.0.1:23881" || got2.Token != "cli-token" || len(got2.TrustedProxies) != 1 || got2.TrustedProxies[0] != "10.0.0.0/8" {
		t.Fatalf("unexpected override config: %+v", got2)
	}
	_ = tokFile
	_ = tokFile2

	fs3 := flag.NewFlagSet("test3", flag.ContinueOnError)
	addr3 := fs3.String("gateway-addr", "", "")
	tok3 := fs3.String("gateway-token", "", "")
	_ = fs3.Parse([]string{"--gateway-token", "plaintext-token"})
	if _, err := resolveGatewayStartup(fs3, home, gwRoot, *addr3, *tok3, ""); err == nil || !strings.Contains(err.Error(), "plaintext --gateway-token is rejected") {
		t.Fatalf("plaintext --gateway-token error = %v", err)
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

func TestResolveDaemonStartupGatewayTokenChannels(t *testing.T) {
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, gatewayTokenFile), []byte("file-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	newFlags := func() (*flag.FlagSet, *string, *string) {
		fs := flag.NewFlagSet("test", flag.ContinueOnError)
		tokFile := fs.String("gateway-token-file", "", "")
		tok := fs.String("gateway-token", "", "")
		return fs, tokFile, tok
	}

	// File fallback when env is unset.
	t.Setenv("CRABBRO_GATEWAY_TOKEN", "")
	fs, tokFile, _ := newFlags()
	fv := daemonFlagValues{}
	_ = fs.Parse(nil)
	fv.gatewayTokenFile = *tokFile
	got, err := resolveDaemonStartup(fs, home, fv)
	if err != nil {
		t.Fatal(err)
	}
	if got.GatewayToken != "file-token" {
		t.Fatalf("file token = %q", got.GatewayToken)
	}

	// Controlled environment channel wins over the file.
	t.Setenv("CRABBRO_GATEWAY_TOKEN", "env-token")
	fs, tokFile, _ = newFlags()
	fv = daemonFlagValues{}
	_ = fs.Parse(nil)
	fv.gatewayTokenFile = *tokFile
	got, err = resolveDaemonStartup(fs, home, fv)
	if err != nil {
		t.Fatal(err)
	}
	if got.GatewayToken != "env-token" {
		t.Fatalf("env token = %q", got.GatewayToken)
	}

	// Explicit token file wins over env, and empty explicit paths fail closed.
	explicitPath := filepath.Join(home, "explicit.token")
	if err := os.WriteFile(explicitPath, []byte("cli-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fs, tokFile, _ = newFlags()
	_ = fs.Parse([]string{"--gateway-token-file", explicitPath})
	fv = daemonFlagValues{gatewayTokenFile: *tokFile}
	got, err = resolveDaemonStartup(fs, home, fv)
	if err != nil {
		t.Fatal(err)
	}
	if got.GatewayToken != "cli-token" {
		t.Fatalf("explicit file token = %q", got.GatewayToken)
	}

	fs, tokFile, _ = newFlags()
	_ = fs.Parse([]string{"--gateway-token-file", ""})
	fv = daemonFlagValues{gatewayTokenFile: *tokFile}
	if _, err := resolveDaemonStartup(fs, home, fv); err == nil || !strings.Contains(err.Error(), "requires a path") {
		t.Fatalf("empty --gateway-token-file error = %v", err)
	}

	// Plaintext --gateway-token is rejected outright.
	fs, _, tok := newFlags()
	_ = fs.Parse([]string{"--gateway-token", "cli-token"})
	fv = daemonFlagValues{gatewayToken: *tok}
	if _, err := resolveDaemonStartup(fs, home, fv); err == nil || !strings.Contains(err.Error(), "plaintext --gateway-token is rejected") {
		t.Fatalf("plaintext --gateway-token error = %v", err)
	}
}

func TestGatewayTokenFilePermissionsFailClosed(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, gatewayTokenFile)
	if err := os.WriteFile(path, []byte("gateway-secret-value\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if tok, err := loadOptionalGatewayToken(path); err != nil || tok != "gateway-secret-value" {
		t.Fatalf("loadOptionalGatewayToken = %q, %v", tok, err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := loadOptionalGatewayToken(path)
	if err == nil || !strings.Contains(err.Error(), "chmod 600") {
		t.Fatalf("loose permission error = %v, want chmod 600 hint", err)
	}
	if strings.Contains(err.Error(), "gateway-secret-value") {
		t.Fatalf("error leaked token: %v", err)
	}
	if tok, err := loadOptionalGatewayToken(filepath.Join(dir, "missing")); err != nil || tok != "" {
		t.Fatalf("missing token = %q, %v", tok, err)
	}
	t.Setenv("CRABBRO_GATEWAY_TOKEN", "")
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	fv := daemonFlagValues{}
	_ = fs.Parse(nil)
	if _, err := resolveDaemonStartup(fs, filepath.Dir(path), fv); err == nil || !strings.Contains(err.Error(), "chmod 600") {
		t.Fatalf("resolveDaemonStartup loose token error = %v", err)
	}
}

func TestLoadOrCreateAPITokenFailsClosedAndCreates0600(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "api.token")
	tok, err := loadOrCreateToken(path)
	if err != nil || tok == "" {
		t.Fatalf("create token = %q, %v", tok, err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("api.token mode = %o, want 0600", got)
	}
	tok2, err := loadOrCreateToken(path)
	if err != nil || tok2 != tok {
		t.Fatalf("reload token = %q, %v; want %q", tok2, err, tok)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := loadOrCreateToken(path); err == nil || !strings.Contains(err.Error(), "chmod 600") {
		t.Fatalf("loose api.token error = %v", err)
	} else if strings.Contains(err.Error(), tok) {
		t.Fatal("error leaked api token")
	}
}
