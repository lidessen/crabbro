package client

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lidessen/crabbro/internal/api"
	"github.com/lidessen/crabbro/internal/capture"
	"github.com/lidessen/crabbro/internal/gateway"
	"github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/ring"
	"github.com/lidessen/crabbro/internal/rule"
	"github.com/lidessen/crabbro/internal/secret"
	"github.com/lidessen/crabbro/internal/shared"
	pkgapi "github.com/lidessen/crabbro/pkg/api"
)

func TestClientGatewayResetBank(t *testing.T) {
	const plan = "zcode"
	var redemptions atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/biz/customer-package-reset/list":
			fmt.Fprint(w, `{"code":200,"data":{"fiveHourResets":[{"recordId":42,"available":true}]}}`)
		case "/api/biz/customer-package-reset/use":
			redemptions.Add(1)
			w.WriteHeader(http.StatusBadGateway)
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	secrets := secret.New(t.TempDir())
	if err := secrets.Set("zcode_key", "fixture-value"); err != nil {
		t.Fatal(err)
	}
	gw, err := gateway.New(gateway.Options{RootDir: t.TempDir()}, secrets, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = gw.Stop() }()
	gw.Config.Snapshot().AllPlans[plan] = &config.Plan{
		ID: plan, Credential: "zcode_key",
		Endpoints: map[string]*config.EndpointSpec{"anthropic": {BaseURL: upstream.URL}},
	}
	srv := api.New("", "", nil, nil, nil, nil, rule.NewRuleStore(), rule.NewRuleEngine(), "", nil)
	srv.Gateway = gw
	ts := httptest.NewServer(srv)
	defer ts.Close()
	c := New(Options{BaseURL: ts.URL})
	ctx := context.Background()

	req := pkgapi.GatewayQuotaResetRequest{Plan: plan, Scope: "fiveHour", DryRun: true}
	dryRun, err := c.ResetGatewayQuota(ctx, req)
	if err != nil || !dryRun.DryRun || dryRun.Redeemed || dryRun.Error != "" ||
		dryRun.Plan != plan || dryRun.Scope != req.Scope || dryRun.CouponsAvailable != 1 || redemptions.Load() != 0 {
		t.Fatalf("dry run = %+v, err = %v, upstream redemptions = %d", dryRun, err, redemptions.Load())
	}
	history, err := c.GatewayResetHistory(ctx, "", 0, 0)
	if err != nil || len(history.Attempts) != 0 {
		t.Fatalf("history after dry run = %+v, err = %v", history, err)
	}

	req.DryRun = false
	failed, err := c.ResetGatewayQuota(ctx, req)
	if err != nil || failed.DryRun || failed.Redeemed || failed.Error != "reset redemption could not be verified" ||
		failed.Status == nil || failed.Status.ID != plan || redemptions.Load() != 1 {
		t.Fatalf("failed redemption = %+v, err = %v, upstream redemptions = %d", failed, err, redemptions.Load())
	}
	history, err = c.GatewayResetHistory(ctx, plan, 0, 1)
	if err != nil || len(history.Attempts) != 1 {
		t.Fatalf("filtered history = %+v, err = %v", history, err)
	}
	attempt := history.Attempts[0]
	if attempt.ID <= 0 || attempt.Plan != plan || attempt.Scope != req.Scope ||
		attempt.Outcome != "unverified" || attempt.Automatic || attempt.StartedAt.IsZero() || attempt.CompletedAt == nil {
		t.Fatalf("attempt = %+v", attempt)
	}
	history, err = c.GatewayResetHistory(ctx, plan, attempt.ID, 1)
	if err != nil || len(history.Attempts) != 0 {
		t.Fatalf("history before %d = %+v, err = %v", attempt.ID, history, err)
	}
	history, err = c.GatewayResetHistory(ctx, "other & plan", 0, 0)
	if err != nil || len(history.Attempts) != 0 {
		t.Fatalf("history for another plan = %+v, err = %v", history, err)
	}
	var apiErr *APIError
	if _, err := c.GatewayResetHistory(ctx, "", 0, 501); !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusBadRequest {
		t.Fatalf("out-of-range history limit error = %v", err)
	}

	guards, err := c.ListGatewayResetGuards(ctx)
	if err != nil || len(guards) != 1 || guards[0].ID == "" ||
		guards[0].Plan != plan || guards[0].Scope != req.Scope || guards[0].Active {
		t.Fatalf("guards = %+v, err = %v", guards, err)
	}
	id := guards[0].ID
	if err := c.ClearGatewayResetGuard(ctx, id); err != nil {
		t.Fatalf("clear guard: %v", err)
	}
	guards, err = c.ListGatewayResetGuards(ctx)
	if err != nil || len(guards) != 0 {
		t.Fatalf("guards after clear = %+v, err = %v", guards, err)
	}
	if err := c.ClearGatewayResetGuard(ctx, id); !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusNotFound {
		t.Fatalf("second clear error = %v", err)
	}
}

func TestClientGatewayAndSecrets(t *testing.T) {
	dir := t.TempDir()
	rb := ring.NewRequestBuffer(32)
	bc := capture.NewBodyCache(1<<20, 64*1024)
	hub := capture.NewEventHub()
	sec := secret.New(filepath.Join(dir, "secrets"))
	sink := capture.NewDefaultSink(rb, bc, hub, nil, nil)
	gw, err := gateway.New(gateway.Options{
		ListenAddr: "127.0.0.1:0",
		RootDir:    filepath.Join(dir, "gateway"),
	}, sec, sink)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = gw.Stop() }()

	// Seed one proxy and one gateway request via the shared sink.
	r1 := sink.Start(&shared.Request{
		Kind: "proxy", Method: "GET", Scheme: "https", Host: "example.com", Path: "/", URL: "https://example.com/", Status: 200, StartedAt: time.Now().UTC(),
	})
	sink.Complete(r1)
	r2 := sink.Start(&shared.Request{
		Kind: "gateway", Method: "POST", Scheme: "http", Host: "127.0.0.1:8081", Path: "/v1/messages", URL: "http://127.0.0.1:8081/v1/messages", Status: 200, StartedAt: time.Now().UTC(),
		Gateway: &shared.GatewayTrace{RouteID: "coding", ChosenPlan: "glm-coding", ChosenModel: "glm-4.7"},
	})
	sink.Complete(r2)

	srv := api.New("", "", rb, bc, hub, nil, rule.NewRuleStore(), rule.NewRuleEngine(), "127.0.0.1:8080", nil)
	srv.Secrets = sec
	srv.Gateway = gw
	ts := httptest.NewServer(srv)
	defer ts.Close()

	c := New(Options{BaseURL: ts.URL, Timeout: 5 * time.Second})
	ctx := context.Background()

	// Secrets CRUD.
	if err := c.SetSecret(ctx, "glm_key", "sk-client-test-secret"); err != nil {
		t.Fatalf("SetSecret: %v", err)
	}
	secs, err := c.ListSecrets(ctx)
	if err != nil {
		t.Fatalf("ListSecrets: %v", err)
	}
	if len(secs) != 1 || secs[0].Name != "glm_key" {
		t.Fatalf("ListSecrets = %+v", secs)
	}

	// Config draft -> validate -> commit (plan & route) + draft -> discard.
	planYAML := `version: 1
id: glm-coding
enabled: true
credential: glm_key
endpoints:
  anthropic:
    baseUrl: https://example.com/anthropic
models:
  glm-4.7:
    tier: strong
    codingScore: 0.85
    contextWindow: 200000
    capabilities:
      tools: true
`
	if err := c.DraftConfig(ctx, "gateway-plan", "glm-coding", []byte(planYAML)); err != nil {
		t.Fatalf("DraftConfig plan: %v", err)
	}
	ok, diags, err := c.ValidateConfig(ctx, "gateway-plan", "glm-coding")
	if err != nil || !ok || len(diags) > 0 {
		t.Fatalf("ValidateConfig plan = ok=%t diags=%+v err=%v", ok, diags, err)
	}
	if err := c.CommitConfig(ctx, "gateway-plan", "glm-coding"); err != nil {
		t.Fatalf("CommitConfig plan: %v", err)
	}

	routeYAML := `version: 1
id: coding
enabled: true
priority: 10
family: generative
match:
  protocols: [anthropic]
  models: ["coding"]
policy:
  preset: balanced
targets:
  - plan: glm-coding
    model: glm-4.7
`
	if err := c.DraftConfig(ctx, "gateway-route", "bad-route", []byte("version: 2\n")); err != nil {
		t.Fatalf("DraftConfig bad route: %v", err)
	}
	if err := c.DiscardConfig(ctx, "gateway-route", "bad-route"); err != nil {
		t.Fatalf("DiscardConfig: %v", err)
	}
	if err := c.DraftConfig(ctx, "gateway-route", "coding", []byte(routeYAML)); err != nil {
		t.Fatalf("DraftConfig route: %v", err)
	}
	if err := c.CommitConfig(ctx, "gateway-route", "coding"); err != nil {
		t.Fatalf("CommitConfig route: %v", err)
	}

	gw.Health.EnterKeyModelCooldown("glm-coding", "glm_key", "model", "limited", time.Hour, time.Now())
	if err := c.ResetGatewayKeyCooldown(ctx, "glm-coding", "glm_key", "model"); err != nil {
		t.Fatal(err)
	}
	if gw.Health.IsKeyModelCooling("glm-coding", "glm_key", "model", time.Now()) {
		t.Fatal("model cooldown not reset")
	}
	if err := c.SetGatewayKeyDisabled(ctx, "glm-coding", "glm_key", true); err != nil {
		t.Fatal(err)
	}
	if !gw.Health.IsKeyDisabled("glm-coding", "glm_key") {
		t.Fatal("key not disabled")
	}
	if err := c.SetGatewayKeyDisabled(ctx, "glm-coding", "glm_key", false); err != nil {
		t.Fatal(err)
	}
	if gw.Health.IsKeyDisabled("glm-coding", "glm_key") {
		t.Fatal("key not enabled")
	}
	if err := c.ResetGatewayKeyCooldown(ctx, "glm-coding", "unknown", ""); err == nil {
		t.Fatal("missing key accepted")
	}

	// Gateway runtime endpoints.
	st, err := c.GatewayStatus(ctx)
	if err != nil || !st.Enabled || st.PlanCount != 1 || st.RouteCount != 1 {
		t.Fatalf("GatewayStatus = %+v, err=%v", st, err)
	}
	plans, err := c.ListGatewayPlans(ctx)
	if err != nil || len(plans) != 1 || plans[0].ID != "glm-coding" || !plans[0].HasSecret {
		t.Fatalf("ListGatewayPlans = %+v, err=%v", plans, err)
	}
	routes, err := c.ListGatewayRoutes(ctx)
	if err != nil || len(routes) != 1 || routes[0].ID != "coding" {
		t.Fatalf("ListGatewayRoutes = %+v, err=%v", routes, err)
	}
	prev, err := c.PreviewGatewayRoute(ctx, pkgapi.GatewayPreviewRequest{
		Protocol: "anthropic",
		Model:    "coding",
		Tools:    true,
	})
	if err != nil || !prev.Matched || prev.RouteID != "coding" {
		t.Fatalf("PreviewGatewayRoute = %+v, err=%v", prev, err)
	}
	if err := c.ResetGatewayPlanCooldown(ctx, "glm-coding"); err != nil {
		t.Fatalf("ResetGatewayPlanCooldown: %v", err)
	}
	usage, err := c.GatewayUsage(ctx, "24h", "glm-coding")
	if err != nil || usage.Window != "24h" || usage.Trend != nil {
		t.Fatalf("GatewayUsage = %+v, err=%v", usage, err)
	}
	usageTrend, err := c.GatewayUsageWithTrend(ctx, "24h", "glm-coding")
	if err != nil || usageTrend.Window != "24h" || usageTrend.Trend == nil || len(usageTrend.Trend.Current) != 48 || usageTrend.Trend.StepMs != 30*60*1000 {
		t.Fatalf("GatewayUsageWithTrend = %+v, err=%v", usageTrend, err)
	}
	if complete, _, err := c.ReloadGateway(ctx); err != nil || !complete {
		t.Fatalf("ReloadGateway = complete=%t, err=%v", complete, err)
	}

	// RequestQuery Kind filter.
	gwReqs, err := c.ListRequests(ctx, RequestQuery{Kind: "gateway"})
	if err != nil || len(gwReqs.Requests) != 1 || gwReqs.Requests[0].ID != r2.ID {
		t.Fatalf("ListRequests(Kind=gateway) = %+v, err=%v", gwReqs, err)
	}

	// Delete secret.
	if err := c.DeleteSecret(ctx, "glm_key"); err != nil {
		t.Fatalf("DeleteSecret: %v", err)
	}
}

func TestGatewayUsageTrendQueryAndOldDaemonFallback(t *testing.T) {
	ctx := context.Background()
	var gotInclude []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotInclude = append(gotInclude, r.URL.Query().Get("include"))
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"window":"1h","totals":{"requests":5,"errors":1,"totalTokens":1200,"retries":2},"buckets":[]}`)
	}))
	defer srv.Close()

	c := New(Options{BaseURL: srv.URL})
	if _, err := c.GatewayUsage(ctx, "1h", ""); err != nil {
		t.Fatal(err)
	}
	resp, err := c.GatewayUsageWithTrend(ctx, "1h", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(gotInclude) != 2 || gotInclude[0] != "" || gotInclude[1] != "trend" {
		t.Fatalf("include params = %v, want [\"\", \"trend\"]", gotInclude)
	}
	if resp.Trend != nil || resp.Totals.Requests != 5 || resp.Totals.Retries != 2 || resp.Totals.TotalTokens != 1200 {
		t.Fatalf("unexpected old daemon response: %+v", resp)
	}
}
