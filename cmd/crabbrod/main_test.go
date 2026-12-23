package main

import (
	"context"
	"strings"
	"testing"

	"github.com/lidessen/crabbro/internal/api"
	"github.com/lidessen/crabbro/internal/gateway"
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
