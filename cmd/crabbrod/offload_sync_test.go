package main

import (
	"context"
	"github.com/lidessen/crabbro/internal/api"
	"github.com/lidessen/crabbro/internal/gateway"
	"github.com/lidessen/crabbro/internal/rule"
	"os"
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
	if _, err := c.Start(context.Background(), ""); err != nil {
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
