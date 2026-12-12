package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/egoist/mygo"
	"github.com/lidessen/crabbro/pkg/api"
	"github.com/lidessen/crabbro/pkg/client"
)

func TestOfflineSnapshot(t *testing.T) {
	b := &Bridge{ctx: context.Background(), client: client.New(client.Options{UDS: t.TempDir() + "/missing.sock"})}
	p, err := b.Snapshot()
	if err != nil || p.Connected || p.Error == "" {
		t.Fatalf("unexpected offline snapshot: %+v, %v", p, err)
	}
}
func TestEmbeddedFrontend(t *testing.T) {
	sub, err := fs.Sub(frontend, "dist")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fs.ReadFile(sub, "index.html"); err != nil {
		t.Fatal(err)
	}
	mygo.SetFrontend(sub)
}

func TestGeneratedBindingProtocol(t *testing.T) {
	mygo.Bind(&Bridge{ctx: context.Background(), client: client.New(client.Options{UDS: t.TempDir() + "/missing.sock"})})
	src, err := mygo.GenerateTypeScript()
	if err != nil {
		t.Fatal(err)
	}
	for _, binding := range []string{
		`import { bind } from "mygo-runtime";`,
		`snapshot: bind<[], SnapshotPayload>("Bridge.Snapshot", () => [])`,
		`getRequest: bind<[string], RequestDetailResponse>("Bridge.GetRequest", (id: string) => [id])`,
		`setRuleEnabled: bind<[string, boolean], Rule>("Bridge.SetRuleEnabled", (id: string, enabled: boolean) => [id, enabled])`,
		`replayRequest: bind<[string], VerifyResult>("Bridge.ReplayRequest", (id: string) => [id])`,
		`gatewaySnapshot: bind<[string], GatewayPayload>("Bridge.GatewaySnapshot", (window: string) => [window])`,
		`gatewayAction: bind<[string, GatewayActionPayload], void>("Bridge.GatewayAction", (kind: string, payload: GatewayActionPayload) => [kind, payload])`,
		`listSecrets: bind<[], SecretSummary[]>("Bridge.ListSecrets", () => [])`,
	} {
		if !strings.Contains(string(src), binding) {
			t.Errorf("missing generated binding %s", binding)
		}
	}
}

type bridgeTransport http.HandlerFunc

func (f bridgeTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	w := httptest.NewRecorder()
	f(w, req)
	return w.Result(), nil
}

func TestGatewaySnapshotPartialAnswer(t *testing.T) {
	b := &Bridge{ctx: context.Background(), client: client.New(client.Options{
		BaseURL: "http://crabbrod.test",
		Transport: bridgeTransport(func(w http.ResponseWriter, req *http.Request) {
			switch req.URL.Path {
			case "/v1/gateway/status":
				fmt.Fprint(w, `{"enabled":true}`)
			case "/v1/gateway/plans":
				fmt.Fprint(w, `{"plans":[{"id":"test","enabled":true,"healthy":true,"hasSecret":true,"keyState":{"ref":"primary","present":true,"healthy":true},"windows":[{"remainingRatio":0.1,"source":"local"}]}]}`)
			case "/v1/gateway/routes":
				http.Error(w, "temporarily unavailable", http.StatusServiceUnavailable)
			case "/v1/gateway/usage":
				if req.URL.Query().Get("window") != "7d" {
					t.Error("incorrect usage window")
				}
				fmt.Fprint(w, `{"window":"7d"}`)
			default:
				http.NotFound(w, req)
			}
		}),
	})}
	payload, err := b.GatewaySnapshot("7d")
	if err != nil {
		t.Fatal(err)
	}
	if !payload.Status.Enabled || payload.StatusFreshness != api.FreshnessFresh || payload.RoutesFreshness != api.FreshnessUnknown || payload.Usage.Window != "7d" {
		t.Fatalf("unexpected partial answer: %+v", payload)
	}
	plan := payload.Plans[0]
	if plan.State != api.PlanReady || plan.KeyState == nil || plan.KeyState.State != api.KeyReady || plan.QuotaWindows[0].State != api.QuotaCritical {
		t.Fatalf("unexpected plan view: %+v", plan)
	}
	body, err := json.Marshal(payload)
	if err != nil || !strings.Contains(string(body), `"routesFreshness":"unknown"`) || !strings.Contains(string(body), `"plansFreshness":"fresh"`) {
		t.Fatalf("unexpected freshness encoding %s, %v", body, err)
	}
}

func TestGatewayActionDispatch(t *testing.T) {
	var requests int
	b := &Bridge{ctx: context.Background(), client: client.New(client.Options{
		BaseURL: "http://crabbrod.test",
		Transport: bridgeTransport(func(w http.ResponseWriter, req *http.Request) {
			requests++
			if req.Method != http.MethodPost || req.URL.Path != "/v1/gateway/plans/demo/reset-cooldown" {
				t.Errorf("unexpected request %s %s", req.Method, req.URL.Path)
			}
			w.WriteHeader(http.StatusNoContent)
		}),
	})}
	if err := b.GatewayAction("resetPlanCooldown", GatewayActionPayload{Plan: "demo"}); err != nil {
		t.Fatal(err)
	}
	if err := b.GatewayAction("unsupported", GatewayActionPayload{}); err == nil || requests != 1 {
		t.Fatal("unknown action should fail without a daemon request")
	}
}
