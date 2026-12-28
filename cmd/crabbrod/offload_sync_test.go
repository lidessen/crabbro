package main

import (
	"context"
	"github.com/lidessen/crabbro/internal/api"
	"github.com/lidessen/crabbro/internal/gateway"
	"github.com/lidessen/crabbro/internal/gateway/provider"
	"github.com/lidessen/crabbro/internal/plugin"
	"github.com/lidessen/crabbro/internal/rule"
	"github.com/lidessen/crabbro/internal/secret"
	"github.com/lidessen/crabbro/internal/shared"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestGatewayOffloadSyncLifecycle(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "plans")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "test.yaml")
	plan := `version: 1
id: test
credential: test
endpoints:
  openai-responses:
    baseUrl: https://example.com/v1
models:
  model:
    endpoints: [openai-responses]
offload:
  - protocol: responses
    model: model
`
	if err := os.WriteFile(path, []byte(plan), 0600); err != nil {
		t.Fatal(err)
	}
	store := rule.NewRuleStore()
	c := &gatewayController{addr: "127.0.0.1:0", bridge: &offloadBridge{}, api: &api.Server{}, rules: store, options: gateway.Options{RootDir: root, CaptureMode: "off"}}
	if _, err := c.Start(context.Background(), api.GatewayStartRequest{}); err != nil {
		if strings.Contains(err.Error(), "operation not permitted") {
			t.Logf("listener unavailable; checking initialization without listener: %v", err)
			opts := c.options
			opts.OnConfigChange = c.syncOffloadRules
			gw, initErr := gateway.New(opts, nil, nil)
			if initErr != nil {
				t.Fatal(initErr)
			}
			c.gw = gw
		} else {
			t.Fatal(err)
		}
	}
	defer c.Stop(context.Background())
	r, err := store.Get("plan-test-0")
	if err != nil || r.Version != 1 {
		t.Fatalf("initial: %+v %v", r, err)
	}
	if err := os.WriteFile(path, []byte(strings.Replace(plan, "model: model\n", "model: route\n", 1)), 0600); err != nil {
		t.Fatal(err)
	}
	if diags, ok := c.gw.Reload(); !ok {
		t.Fatalf("reload: %+v", diags)
	}
	r, err = store.Get("plan-test-0")
	if err != nil || r.Version != 2 {
		t.Fatalf("reload: %+v %v", r, err)
	}
	if _, err := c.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if store.Count() != 0 {
		t.Fatal("managed rules remain after stop")
	}
}

func TestGatewayOffloadSyncCollisionSurfacedInDiagnostics(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "plans")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	plan := `version: 1
id: test
credential: test
endpoints:
  openai-responses:
    baseUrl: https://example.com/v1
models:
  model:
    endpoints: [openai-responses]
offload:
  - protocol: responses
    model: model
`
	if err := os.WriteFile(filepath.Join(dir, "test.yaml"), []byte(plan), 0o600); err != nil {
		t.Fatal(err)
	}
	store := rule.NewRuleStore()
	if err := store.UpsertFile(&shared.Rule{ID: "plan-test-0", Name: "conflicting file rule", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	c := &gatewayController{addr: "127.0.0.1:0", bridge: &offloadBridge{}, api: &api.Server{}, rules: store, options: gateway.Options{RootDir: root, CaptureMode: "off"}}
	st, err := c.Start(context.Background(), api.GatewayStartRequest{})
	if err != nil {
		if strings.Contains(err.Error(), "operation not permitted") {
			t.Skip("listener unavailable")
		}
		t.Fatal(err)
	}
	defer c.Stop(context.Background())
	found := false
	for _, d := range st.Diagnostics {
		if d.Path == "$.offload" && strings.Contains(d.Message, "offload rule sync failed") {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected offload sync failure in gateway diagnostics, got %+v", st.Diagnostics)
	}
}

func TestGatewayControllerPluginProviderLifecycle(t *testing.T) {
	if _, err := exec.LookPath("npm"); err != nil {
		t.Skip("npm is not installed")
	}
	home := t.TempDir()
	gwDir := filepath.Join(home, "gateway")
	plansDir := filepath.Join(gwDir, "plans")
	if err := os.MkdirAll(plansDir, 0o700); err != nil {
		t.Fatal(err)
	}
	planYAML := `version: 1
id: plug-plan
provider: plug-vendor
credential: plug_key
models: [plug-m1]
`
	if err := os.WriteFile(filepath.Join(plansDir, "plug-plan.yaml"), []byte(planYAML), 0o600); err != nil {
		t.Fatal(err)
	}

	sec := secret.New(filepath.Join(home, "secrets"))
	mgr, err := plugin.NewManager(filepath.Join(home, "plugins"), sec)
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Close()

	reg := provider.NewRegistry()
	c := &gatewayController{
		addr:      "127.0.0.1:0",
		bridge:    &offloadBridge{},
		api:       &api.Server{},
		providers: reg,
		options:   gateway.Options{RootDir: gwDir, CaptureMode: "off"},
		secrets:   sec,
	}
	if err := mgr.BindProviderRegistry(reg, c.reloadGateway); err != nil {
		t.Fatal(err)
	}

	src := t.TempDir()
	pkgJSON := `{
		"name": "daemon-plug",
		"version": "1.0.0",
		"type": "module",
		"crabbro": {
			"id": "daemon-plug",
			"api": "1.0.0",
			"entry": "index.mjs",
			"providers": [{
				"id": "plug-vendor",
				"displayName": "Plug Vendor",
				"authMethods": [{"kind": "api-key"}],
				"endpoints": {"openai-chat": {"baseUrl": "https://plug.example/v1"}},
				"models": {"plug-m1": {"tier": "fast", "contextWindow": 32768}}
			}]
		}
	}`
	for name, body := range map[string]string{
		"package.json":      pkgJSON,
		"package-lock.json": `{"name":"x","version":"1.0.0","lockfileVersion":3,"requires":true,"packages":{"":{"name":"x","version":"1.0.0"}}}`,
		"index.mjs":         `export default {}`,
	} {
		if err := os.WriteFile(filepath.Join(src, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := mgr.Install(src, true); err != nil {
		t.Fatal(err)
	}

	st, err := c.Start(context.Background(), api.GatewayStartRequest{})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Stop(context.Background())
	if st.PlanCount != 1 || len(st.Diagnostics) != 0 {
		t.Fatalf("expected clean plug-plan load on startup, got %+v", st)
	}

	// Disable plugin -> reloadGateway surfaces $.provider diagnostic and keeps lastValidPlans.
	if err := mgr.SetEnabled("daemon-plug", false); err != nil {
		t.Fatal(err)
	}
	snap := c.gw.Config.Snapshot()
	if snap.Plans["plug-plan"] == nil || len(snap.Diagnostics) == 0 || snap.Diagnostics[0].Path != "$.provider" {
		t.Fatalf("expected preserved plan and $.provider diagnostic after disable, got plans=%+v diags=%+v", snap.Plans, snap.Diagnostics)
	}
	if _, ok := reg.Lookup("openai"); !ok {
		t.Fatal("built-in provider missing after plugin disable")
	}

	// Re-enable -> reloadGateway clears diagnostic.
	if err := mgr.SetEnabled("daemon-plug", true); err != nil {
		t.Fatal(err)
	}
	snap = c.gw.Config.Snapshot()
	if len(snap.Diagnostics) != 0 {
		t.Fatalf("expected diagnostics cleared on re-enable, got %+v", snap.Diagnostics)
	}

	// Repeated Stop and Close are safe.
	if _, err := c.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	mgr.Close()
	mgr.Close()
}
