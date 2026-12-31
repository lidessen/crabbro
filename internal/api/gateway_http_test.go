package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lidessen/crabbro/internal/gateway"
	"github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/gateway/ledger"
	"github.com/lidessen/crabbro/internal/proxy"
	"github.com/lidessen/crabbro/internal/secret"
	"github.com/lidessen/crabbro/internal/shared"
	wire "github.com/lidessen/crabbro/pkg/api"
)

func TestGatewayHTTPControlAndConfigWorkflow(t *testing.T) {
	s := testMITMServer(t)
	sec := secret.New(t.TempDir())
	if err := sec.Set("glm_key", "sk-test-glm-secret"); err != nil {
		t.Fatal(err)
	}
	gw, err := gateway.New(gateway.Options{
		RootDir:    t.TempDir(),
		ListenAddr: "127.0.0.1:0",
	}, sec, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = gw.Stop() }()
	s.Secrets = sec
	s.Gateway = gw

	// /v1/status reflects GatewayEnabled & GatewayAddr.
	req := httptest.NewRequest(http.MethodGet, "/v1/status", nil)
	w := httptest.NewRecorder()
	s.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /v1/status = %d: %s", w.Code, w.Body.String())
	}
	var stResp shared.StatusResponse
	if err := json.Unmarshal(w.Body.Bytes(), &stResp); err != nil {
		t.Fatal(err)
	}
	if !stResp.GatewayEnabled || stResp.GatewayAddr == "" {
		t.Fatalf("unexpected gateway fields in /v1/status: %+v", stResp)
	}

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
      thinking: true
      promptCache: true
`
	// Draft -> Validate -> Commit plan.
	req = httptest.NewRequest(http.MethodPost, "/v1/config/draft?kind=gateway-plan&id=glm-coding", strings.NewReader(planYAML))
	w = httptest.NewRecorder()
	s.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("draft plan = %d: %s", w.Code, w.Body.String())
	}

	req = httptest.NewRequest(http.MethodGet, "/v1/config/validate?kind=gateway-plan&id=glm-coding", nil)
	w = httptest.NewRecorder()
	s.ServeHTTP(w, req)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"ok":true`) {
		t.Fatalf("validate plan = %d: %s", w.Code, w.Body.String())
	}

	req = httptest.NewRequest(http.MethodPost, "/v1/config/commit?kind=gateway-plan&id=glm-coding", nil)
	w = httptest.NewRecorder()
	s.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("commit plan = %d: %s", w.Code, w.Body.String())
	}

	// Draft -> Validate warning-only balanced route (ok: true, diagnostic preserved)
	// vs fatal route (ok: false), then Discard bad route.
	warnRouteYAML := "version: 1\nid: warn-route\nfamily: generative\nmatch:\n  protocols: [anthropic]\n  models: [group/warn]\ntargets:\n  - plan: glm-coding\n    model: glm-4.7\n    priority: 10\n"
	req = httptest.NewRequest(http.MethodPost, "/v1/config/draft?kind=gateway-route&id=warn-route", strings.NewReader(warnRouteYAML))
	w = httptest.NewRecorder()
	s.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("draft warn route = %d: %s", w.Code, w.Body.String())
	}
	req = httptest.NewRequest(http.MethodGet, "/v1/config/validate?kind=gateway-route&id=warn-route", nil)
	w = httptest.NewRecorder()
	s.ServeHTTP(w, req)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"ok":true`) || !strings.Contains(w.Body.String(), "warning:") {
		t.Fatalf("validate warn route = %d: %s", w.Code, w.Body.String())
	}
	req = httptest.NewRequest(http.MethodPost, "/v1/config/discard?kind=gateway-route&id=warn-route", nil)
	w = httptest.NewRecorder()
	s.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("discard warn route = %d: %s", w.Code, w.Body.String())
	}

	// Draft -> Discard bad route, then Draft -> Commit good route.
	req = httptest.NewRequest(http.MethodPost, "/v1/config/draft?kind=gateway-route&id=coding-main", strings.NewReader("version: 99\n"))
	w = httptest.NewRecorder()
	s.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("draft bad route = %d: %s", w.Code, w.Body.String())
	}
	req = httptest.NewRequest(http.MethodGet, "/v1/config/validate?kind=gateway-route&id=coding-main", nil)
	w = httptest.NewRecorder()
	s.ServeHTTP(w, req)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"ok":false`) {
		t.Fatalf("validate bad route = %d: %s", w.Code, w.Body.String())
	}
	req = httptest.NewRequest(http.MethodPost, "/v1/config/discard?kind=gateway-route&id=coding-main", nil)
	w = httptest.NewRecorder()
	s.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("discard route = %d: %s", w.Code, w.Body.String())
	}

	routeYAML := `version: 1
id: coding-main
enabled: true
priority: 10
family: generative
match:
  protocols: [anthropic]
  models: ["coding-main"]
policy:
  preset: balanced
targets:
  - plan: glm-coding
    model: glm-4.7
    priority: 10
`
	req = httptest.NewRequest(http.MethodPost, "/v1/config/draft?kind=gateway-route&id=coding-main", strings.NewReader(routeYAML))
	w = httptest.NewRecorder()
	s.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("draft route = %d: %s", w.Code, w.Body.String())
	}
	req = httptest.NewRequest(http.MethodPost, "/v1/config/commit?kind=gateway-route&id=coding-main", nil)
	w = httptest.NewRecorder()
	s.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("commit route = %d: %s", w.Code, w.Body.String())
	}

	// GET /v1/config/status?kind=gateway
	req = httptest.NewRequest(http.MethodGet, "/v1/config/status?kind=gateway", nil)
	w = httptest.NewRecorder()
	s.ServeHTTP(w, req)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"glm-coding"`) || !strings.Contains(w.Body.String(), `"coding-main"`) {
		t.Fatalf("config status = %d: %s", w.Code, w.Body.String())
	}

	// /v1/gateway/plans, /v1/gateway/routes, /v1/gateway/status
	req = httptest.NewRequest(http.MethodGet, "/v1/gateway/plans", nil)
	w = httptest.NewRecorder()
	s.ServeHTTP(w, req)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"glm-coding"`) {
		t.Fatalf("plans = %d: %s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "sk-test-glm-secret") {
		t.Fatal("gateway plans leaked secret")
	}

	req = httptest.NewRequest(http.MethodGet, "/v1/gateway/routes", nil)
	w = httptest.NewRecorder()
	s.ServeHTTP(w, req)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"coding-main"`) {
		t.Fatalf("routes = %d: %s", w.Code, w.Body.String())
	}

	// POST /v1/gateway/preview
	prevBody, _ := json.Marshal(shared.GatewayPreviewRequest{
		Protocol: "anthropic",
		Model:    "coding-main",
		Tools:    true,
	})
	req = httptest.NewRequest(http.MethodPost, "/v1/gateway/preview", bytes.NewReader(prevBody))
	w = httptest.NewRecorder()
	s.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("preview = %d: %s", w.Code, w.Body.String())
	}
	var prevResp shared.GatewayPreviewResponse
	if err := json.Unmarshal(w.Body.Bytes(), &prevResp); err != nil {
		t.Fatal(err)
	}
	if !prevResp.Matched || prevResp.RouteID != "coding-main" || prevResp.Decision == nil || len(prevResp.Decision.Candidates) != 1 || prevResp.Decision.Candidates[0].Plan != "glm-coding" {
		t.Fatalf("unexpected preview response: %+v", prevResp)
	}

	// POST /v1/gateway/plans/{id}/reset-cooldown & /v1/gateway/reload & /v1/gateway/usage
	req = httptest.NewRequest(http.MethodPost, "/v1/gateway/plans/glm-coding/reset-cooldown", nil)
	w = httptest.NewRecorder()
	s.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("reset-cooldown = %d: %s", w.Code, w.Body.String())
	}

	req = httptest.NewRequest(http.MethodPost, "/v1/gateway/reload", nil)
	w = httptest.NewRecorder()
	s.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("reload = %d: %s", w.Code, w.Body.String())
	}

	req = httptest.NewRequest(http.MethodGet, "/v1/gateway/usage?window=24h", nil)
	w = httptest.NewRecorder()
	s.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("usage = %d: %s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), `"trend"`) {
		t.Fatalf("default usage response should omit trend: %s", w.Body.String())
	}

	req = httptest.NewRequest(http.MethodGet, "/v1/gateway/usage?window=24h&include=foo", nil)
	w = httptest.NewRecorder()
	s.ServeHTTP(w, req)
	if w.Code != http.StatusOK || strings.Contains(w.Body.String(), `"trend"`) {
		t.Fatalf("unrelated include should omit trend: code=%d body=%s", w.Code, w.Body.String())
	}

	for _, tc := range []struct {
		query       string
		wantWindow  string
		wantBuckets int
		wantStepMs  int64
	}{
		{query: "include=trend", wantWindow: "24h", wantBuckets: 48, wantStepMs: 30 * 60 * 1000},
		{query: "window=1h&include=trend", wantWindow: "1h", wantBuckets: 60, wantStepMs: 60 * 1000},
		{query: "window=24h&include=foo,trend", wantWindow: "24h", wantBuckets: 48, wantStepMs: 30 * 60 * 1000},
		{query: "window=7d&include=trend", wantWindow: "7d", wantBuckets: 56, wantStepMs: 3 * 60 * 60 * 1000},
	} {
		req = httptest.NewRequest(http.MethodGet, "/v1/gateway/usage?"+tc.query, nil)
		w = httptest.NewRecorder()
		s.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("usage(%s) = %d: %s", tc.query, w.Code, w.Body.String())
		}
		var usage shared.GatewayUsageResponse
		if err := json.Unmarshal(w.Body.Bytes(), &usage); err != nil {
			t.Fatalf("decode usage(%s): %v", tc.query, err)
		}
		if usage.Window != tc.wantWindow || usage.Trend == nil || len(usage.Trend.Current) != tc.wantBuckets || usage.Trend.StepMs != tc.wantStepMs {
			t.Fatalf("unexpected trend for %s: %+v", tc.query, usage)
		}
		if usage.Trend.Previous != nil {
			t.Fatalf("expected previous omitted with no prior records for %s: %+v", tc.query, usage.Trend)
		}
	}

	// Unsupported window still works without include=trend, but is rejected with include=trend.
	req = httptest.NewRequest(http.MethodGet, "/v1/gateway/usage?window=5h", nil)
	w = httptest.NewRecorder()
	s.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("usage(5h) = %d: %s", w.Code, w.Body.String())
	}
	req = httptest.NewRequest(http.MethodGet, "/v1/gateway/usage?window=5h&include=trend", nil)
	w = httptest.NewRecorder()
	s.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("usage(5h, trend) = %d, want 400: %s", w.Code, w.Body.String())
	}

	// Disabled gateway degrades gracefully with totals only and no trend.
	s.SetGateway(nil)
	req = httptest.NewRequest(http.MethodGet, "/v1/gateway/usage?window=24h&include=trend", nil)
	w = httptest.NewRecorder()
	s.ServeHTTP(w, req)
	if w.Code != http.StatusOK || strings.Contains(w.Body.String(), `"trend"`) {
		t.Fatalf("nil gateway usage(trend) = %d: %s", w.Code, w.Body.String())
	}
}

func TestWriteGatewayUsageTrendDegradation(t *testing.T) {
	var logs bytes.Buffer
	origOut := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(origOut) })

	summary := shared.GatewayUsageResponse{
		Window: "24h",
		Totals: shared.GatewayUsageBucket{Requests: 4, Retries: 1, Errors: 1, TotalTokens: 900},
		Buckets: []shared.GatewayUsageBucket{
			{Plan: "p1", Model: "m1", Requests: 4, Retries: 1, Errors: 1, TotalTokens: 900},
		},
	}
	trendErr := fmt.Errorf("%w: %w", ledger.ErrTrendUnavailable, errors.New("trend boom"))

	w := httptest.NewRecorder()
	writeGatewayUsage(w, "24h", true, summary, trendErr)
	if w.Code != http.StatusOK {
		t.Fatalf("degraded status = %d, want 200: %s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), `"trend"`) || strings.Contains(w.Body.String(), "trend boom") {
		t.Fatalf("degraded response should omit trend and internal error details: %s", w.Body.String())
	}
	var got shared.GatewayUsageResponse
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Trend != nil || got.Totals != summary.Totals || len(got.Buckets) != 1 {
		t.Fatalf("unexpected degraded response: %+v", got)
	}
	if logMsg := logs.String(); !strings.Contains(logMsg, "gateway usage trend unavailable") || !strings.Contains(logMsg, "window=24h") || !strings.Contains(logMsg, "trend boom") {
		t.Fatalf("expected explicit safe log record, got %q", logMsg)
	}

	// Non-trend errors preserve the existing HTTP 400 error path.
	w = httptest.NewRecorder()
	writeGatewayUsage(w, "24h", true, shared.GatewayUsageResponse{}, errors.New("aggregate failed"))
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "aggregate failed") {
		t.Fatalf("aggregate error status = %d body=%s", w.Code, w.Body.String())
	}

	// Trend error when trend was not requested does not degrade silently.
	w = httptest.NewRecorder()
	writeGatewayUsage(w, "24h", false, summary, trendErr)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("unexpected degradation without include=trend: %d %s", w.Code, w.Body.String())
	}
}

func TestGatewayQuotaResetEndpoint(t *testing.T) {
	var mu sync.Mutex
	useCalls := 0
	drained := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/monitor/usage/quota/limit":
			fmt.Fprint(w, `{"code":0,"data":{"level":"lite","limits":[{"unit":3,"usage":100,"remaining":100}]}}`)
		case "/api/biz/customer-package-reset/list":
			mu.Lock()
			empty := drained
			mu.Unlock()
			if empty {
				fmt.Fprint(w, `{"code":200,"success":true,"data":{}}`)
				return
			}
			fmt.Fprintf(w, `{"code":200,"success":true,"data":{"fiveHourResets":[{"recordId":4242,"grantType":"DIRECT","expireTime":%q,"available":true}]}}`,
				time.Now().In(time.FixedZone("CST", 8*3600)).Add(time.Hour).Format("2006-01-02 15:04:05"))
		case "/api/biz/customer-package-reset/use":
			mu.Lock()
			useCalls++
			drained = true
			mu.Unlock()
			fmt.Fprint(w, `{"code":200,"msg":"ok","success":true,"data":1}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	s := testMITMServer(t)
	sec := secret.New(t.TempDir())
	if err := sec.Set("zcode_key", "sk-zcode-test"); err != nil {
		t.Fatal(err)
	}
	gw, err := gateway.New(gateway.Options{RootDir: t.TempDir()}, sec, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = gw.Stop() }()
	s.Gateway = gw
	snap := gw.Config.Snapshot()
	snap.AllPlans["zcode"] = &config.Plan{
		ID:         "zcode",
		Credential: "zcode_key",
		Endpoints:  map[string]*config.EndpointSpec{"anthropic": {BaseURL: server.URL}},
	}

	snap.AllPlans["zcode"].AutoReset = config.AutoResetSpec{
		Enabled: true, Safeguard: config.SafeguardSpec{Enabled: true, LeadTime: "40m", MinUsedPercent: 85},
	}
	snap.AllPlans["zcode"].QuotaReminder = config.QuotaReminderSpec{LeadTime: "8h"}
	snap.AllPlans["other"] = &config.Plan{ID: "other"}
	projection := httptest.NewRecorder()
	s.ServeHTTP(projection, httptest.NewRequest(http.MethodGet, "/v1/gateway/plans", nil))
	var plans shared.GatewayPlanListResponse
	if err := json.Unmarshal(projection.Body.Bytes(), &plans); err != nil || projection.Code != http.StatusOK || len(plans.Plans) != 2 {
		t.Fatalf("plans = %d %s, err = %v", projection.Code, projection.Body, err)
	}
	other, zcode := plans.Plans[0], plans.Plans[1]
	if other.SupportsReset || len(other.SupportedResetScopes) != 0 || !zcode.SupportsReset ||
		strings.Join(zcode.SupportedResetScopes, ",") != "fiveHour,weekly" ||
		zcode.AutoReset == nil || zcode.AutoReset.Safeguard != (wire.PlanResetSafeguardSpec{Enabled: true, LeadTime: "40m", MinUsedPercent: 85}) ||
		zcode.QuotaReminder.LeadTime != "8h" {
		t.Fatalf("plan projections = %+v", plans.Plans)
	}

	post := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/v1/gateway/quotas/reset", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		s.ServeHTTP(w, req)
		return w
	}

	// Dry run selects without spending.
	w := post(`{"plan":"zcode","scope":"fiveHour","dryRun":true}`)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"redeemed":false`) || !strings.Contains(w.Body.String(), `"couponsAvailable":1`) {
		t.Fatalf("dry-run = %d %s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "4242") || strings.Contains(w.Body.String(), "recordId") ||
		strings.Contains(w.Body.String(), "grantType") || strings.Contains(w.Body.String(), "DIRECT") {
		t.Fatalf("dry-run leaked a coupon identifier: %s", w.Body.String())
	}
	mu.Lock()
	calls := useCalls
	mu.Unlock()
	if calls != 0 {
		t.Fatalf("dry run spent a coupon (%d /use calls)", calls)
	}

	// Real redemption clears cooling and reports the refreshed snapshot.
	gw.Health.EnterPlanCooldown("zcode", "plan", "quota exhausted (429)", 5*time.Minute, time.Now().UTC())
	w = post(`{"plan":"zcode"}`)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"redeemed":true`) || !strings.Contains(w.Body.String(), `"scope":"fiveHour"`) {
		t.Fatalf("reset = %d %s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "4242") || strings.Contains(w.Body.String(), "recordId") ||
		strings.Contains(w.Body.String(), "grantType") || strings.Contains(w.Body.String(), "DIRECT") {
		t.Fatalf("reset leaked a coupon identifier: %s", w.Body.String())
	}
	var resp shared.GatewayQuotaResetResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Status == nil || resp.Status.CooldownUntil != nil {
		t.Fatalf("plan status after reset = %+v", resp.Status)
	}
	mu.Lock()
	calls = useCalls
	mu.Unlock()
	if calls != 1 {
		t.Fatalf("/use called %d times, want 1", calls)
	}

	// Drained inventory reports the failure without spending again.
	w = post(`{"plan":"zcode","scope":"weekly"}`)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"error"`) {
		t.Fatalf("drained reset = %d %s", w.Code, w.Body.String())
	}

	// Validation and unknown-plan handling.
	if w := post(`{"plan":"zcode","scope":" "}`); w.Code != http.StatusBadRequest {
		t.Fatalf("invalid scope = %d %s", w.Code, w.Body.String())
	}
	if w := post(`{"scope":"fiveHour"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("missing plan = %d %s", w.Code, w.Body.String())
	}
	if w := post(`{"plan":"ghost"}`); w.Code != http.StatusNotFound {
		t.Fatalf("unknown plan = %d %s", w.Code, w.Body.String())
	}
	if req := httptest.NewRequest(http.MethodGet, "/v1/gateway/quotas/reset", nil); func() *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		s.ServeHTTP(w, req)
		return w
	}().Code != http.StatusMethodNotAllowed {
		t.Fatal("GET /v1/gateway/quotas/reset must be rejected")
	}
}

func TestGatewayQuotaRefreshProjectsFailure(t *testing.T) {
	s := testMITMServer(t)
	gw, err := gateway.New(gateway.Options{RootDir: t.TempDir()}, secret.New(t.TempDir()), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer gw.Stop()
	s.Gateway = gw
	snap := gw.Config.Snapshot()
	snap.AllPlans["zcode"] = &config.Plan{ID: "zcode", Credential: "missing"}
	req := httptest.NewRequest(http.MethodPost, "/v1/gateway/quotas/refresh", nil)
	w := httptest.NewRecorder()
	s.ServeHTTP(w, req)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"remoteQuota"`) || !strings.Contains(w.Body.String(), `"stale":true`) {
		t.Fatalf("refresh: %d %s", w.Code, w.Body.String())
	}
	req = httptest.NewRequest(http.MethodGet, "/v1/gateway/plans", nil)
	w = httptest.NewRecorder()
	s.ServeHTTP(w, req)
	if !strings.Contains(w.Body.String(), `"provider sync failed"`) {
		t.Fatalf("plans: %s", w.Body.String())
	}
}

func TestGatewayPlansSIWCProjection(t *testing.T) {
	s := testMITMServer(t)
	sec := secret.New(t.TempDir())
	gw, err := gateway.New(gateway.Options{RootDir: t.TempDir(), ListenAddr: "127.0.0.1:0"}, sec, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer gw.Stop()
	gw.Config.SetSnapshot(&config.Snapshot{AllPlans: map[string]*config.Plan{
		"siwc": {ID: "siwc", SIWC: &config.SIWCSpec{SessionRef: "session-ref", HostIDRef: "host-ref"}},
		"key":  {ID: "key", Credential: "key-ref"},
	}})
	s.Gateway = gw
	w := httptest.NewRecorder()
	s.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/v1/gateway/plans", nil))
	if w.Code != http.StatusOK {
		t.Fatal(w.Code)
	}
	var out struct {
		Plans []struct {
			ID   string          `json:"id"`
			SIWC json.RawMessage `json:"siwc"`
		} `json:"plans"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	for _, p := range out.Plans {
		switch p.ID {
		case "key":
			if string(p.SIWC) != "null" {
				t.Fatal("missing explicit null")
			}
		case "siwc":
			if string(p.SIWC) != `{"sessionRef":"session-ref","hostIdRef":"host-ref"}` {
				t.Fatalf("incorrect projection: %s", p.SIWC)
			}
		default:
			t.Fatal("unexpected plan")
		}
	}
	if len(out.Plans) != 2 {
		t.Fatal("missing plans")
	}
}

func TestStatusBoundListeners(t *testing.T) {
	for _, host := range []string{"127.0.0.1", "::1"} {
		t.Run(host, func(t *testing.T) {
			address := net.JoinHostPort(host, "0")
			p := &proxy.Proxy{ListenAddr: address}
			if err := p.Start(); err != nil {
				if host == "::1" {
					t.Skipf("IPv6 unavailable: %v", err)
				}
				t.Fatal(err)
			}
			defer p.Stop()
			g, err := gateway.New(gateway.Options{RootDir: t.TempDir(), ListenAddr: address}, secret.New(t.TempDir()), nil)
			if err != nil {
				t.Fatal(err)
			}
			defer g.Stop()
			if err := g.Start(); err != nil {
				t.Fatal(err)
			}
			s := testMITMServer(t)
			s.ProxyAddr, s.Gateway = p.Addr(), g
			w := httptest.NewRecorder()
			s.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/v1/status", nil))
			var result shared.StatusResponse
			if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
			if !result.GatewayEnabled || result.ProxyAddr != p.Addr() || result.GatewayAddr != g.Addr() || result.ProxyAddr == result.GatewayAddr {
				t.Fatalf("status = %s", w.Body.String())
			}
			for _, addr := range []string{result.ProxyAddr, result.GatewayAddr} {
				h, port, err := net.SplitHostPort(addr)
				if err != nil || h != host || port == "0" || port == "" {
					t.Fatalf("bound address = %q, %v", addr, err)
				}
			}
			s.Gateway = nil
			w = httptest.NewRecorder()
			s.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/v1/status", nil))
			if strings.Contains(w.Body.String(), "gatewayAddr") || !strings.Contains(w.Body.String(), `"gatewayEnabled":false`) {
				t.Fatalf("disabled status = %s", w.Body.String())
			}
		})
	}
}

func TestGatewayOccupiedPortFails(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	g, err := gateway.New(gateway.Options{RootDir: t.TempDir(), ListenAddr: ln.Addr().String()}, secret.New(t.TempDir()), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer g.Stop()
	if err := g.Start(); err == nil {
		t.Fatal("occupied port accepted")
	}
}

func TestGatewayLifecycleHandlers(t *testing.T) {
	s := testMITMServer(t)
	start := func(body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		s.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/v1/gateway/start", strings.NewReader(body)))
		return w
	}
	if got := start("").Code; got != 501 {
		t.Fatalf("unavailable: %d", got)
	}
	var lastReq GatewayStartRequest
	s.StartGateway = func(ctx context.Context, req GatewayStartRequest) (shared.GatewayStatusResponse, error) {
		lastReq = req
		if req.ListenAddr == "bad" {
			return shared.GatewayStatusResponse{}, ErrInvalidGatewayAddress
		}
		if req.ListenAddr == "running" {
			return shared.GatewayStatusResponse{}, ErrGatewayRunning
		}
		return shared.GatewayStatusResponse{Enabled: true, ListenAddr: req.ListenAddr}, nil
	}
	for _, tc := range []struct {
		body string
		code int
	}{{"", 200}, {`{"listenAddr":"127.0.0.1:0"}`, 200}, {`{"listenAddr":"bad"}`, 400}, {`{"listenAddr":"running"}`, 409}, {"{", 400}} {
		if got := start(tc.body).Code; got != tc.code {
			t.Fatalf("%q: got %d want %d", tc.body, got, tc.code)
		}
	}
	if got := start(`{"listenAddr":"127.0.0.1:0","trustedProxies":["127.0.0.1","10.0.0.0/8"]}`); got.Code != 200 {
		t.Fatalf("trustedProxies start: %d", got.Code)
	}
	if len(lastReq.TrustedProxies) != 2 || lastReq.TrustedProxies[0] != "127.0.0.1" || lastReq.TrustedProxies[1] != "10.0.0.0/8" {
		t.Fatalf("trustedProxies not forwarded: %+v", lastReq)
	}
	s.StopGateway = func(context.Context) (shared.GatewayStatusResponse, error) {
		return shared.GatewayStatusResponse{}, nil
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/v1/gateway/stop", nil))
	if w.Code != 200 {
		t.Fatal(w.Code)
	}
}
func TestConcurrentGatewayAccess(t *testing.T) {
	s := testMITMServer(t)
	gw := &gateway.Gateway{}
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 1000; j++ {
				s.SetGateway(gw)
				_ = s.currentGateway()
				s.SetGateway(nil)
			}
		}()
	}
	wg.Wait()
}
func TestEventsStopUnblocks(t *testing.T) {
	s := testMITMServer(t)
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/v1/events", nil))
	}()
	time.Sleep(20 * time.Millisecond)
	if err := s.Stop(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("events did not stop")
	}
}

func TestGatewayKeyHealthAndActions(t *testing.T) {
	s := testMITMServer(t)
	sec := secret.New(t.TempDir())
	if err := sec.Set("first", "test-value"); err != nil {
		t.Fatal(err)
	}
	gw, err := gateway.New(gateway.Options{RootDir: t.TempDir(), ListenAddr: "127.0.0.1:0"}, sec, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer gw.Stop()
	gw.Config.SetSnapshot(&config.Snapshot{AllPlans: map[string]*config.Plan{
		"single": {ID: "single", Credential: "first"},
	}})
	s.Gateway = gw
	now := time.Now().UTC()
	gw.Health.EnterKeyCooldownWithReason("single", "first", "limited", time.Hour, now)
	gw.Health.EnterKeyModelCooldown("single", "first", "m1", "model limit", time.Hour, now)
	gw.Health.EnterKeyModelCooldown("single", "first", "m2", "model limit", time.Hour, now)
	post := func(path, body string, want int) {
		t.Helper()
		w := httptest.NewRecorder()
		s.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/v1/gateway/plans/"+path, strings.NewReader(body)))
		if w.Code != want {
			t.Fatalf("%s: got %d, want %d: %s", path, w.Code, want, w.Body.String())
		}
	}
	get := func() shared.GatewayPlanStatus {
		t.Helper()
		w := httptest.NewRecorder()
		s.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/v1/gateway/plans", nil))
		var result shared.GatewayPlanListResponse
		if w.Code != http.StatusOK {
			t.Fatal(w.Code)
		}
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		return result.Plans[0]
	}
	state := get()
	if state.KeyState == nil || !state.KeyState.Present || state.KeyState.Healthy || len(state.KeyState.CoolingModels) != 2 || state.CooldownUntil == nil {
		t.Fatalf("health = %+v", state)
	}
	post("single/reset-cooldown", `{"credentialRef":"first","model":"m1"}`, http.StatusOK)
	state = get()
	if len(state.KeyState.CoolingModels) != 1 || state.KeyState.CoolingModels[0].Model != "m2" || state.KeyState.CooldownUntil == nil {
		t.Fatalf("model reset = %+v", state.KeyState)
	}
	post("single/keys/disable", `{"credentialRef":"first"}`, http.StatusOK)
	post("single/reset-cooldown", `{"credentialRef":"first"}`, http.StatusOK)
	state = get()
	if !state.KeyState.Disabled || state.KeyState.CooldownUntil != nil || len(state.KeyState.CoolingModels) != 0 {
		t.Fatalf("key reset = %+v", state.KeyState)
	}
	post("single/reset-cooldown", "", http.StatusOK)
	state = get()
	if !state.KeyState.Disabled {
		t.Fatalf("plan reset = %+v", state.KeyState)
	}
	post("single/keys/enable", `{"credentialRef":"first"}`, http.StatusOK)
	if state = get(); !state.KeyState.Healthy {
		t.Fatalf("enable = %+v", state.KeyState)
	}
	post("single/reset-cooldown", `{`, http.StatusBadRequest)
	post("single/reset-cooldown", `{} {}`, http.StatusBadRequest)
	post("single/keys/disable", `{}`, http.StatusBadRequest)
	post("single/keys/disable", `{"credentialRef":"unknown"}`, http.StatusNotFound)
	post("unknown/reset-cooldown", `{"credentialRef":"first"}`, http.StatusNotFound)
}

func TestGatewayResetHistoryAndGuardsEndpoints(t *testing.T) {
	const voucherID = "519293846571029384"
	const grant = "PRIVATE_GRANT_VALUE"
	const historyPath = "/v1/gateway/quotas/reset-history"
	const guardsPath = "/v1/gateway/quotas/reset-guards"
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/biz/customer-package-reset/list":
			fmt.Fprintf(w, `{"code":200,"data":{"fiveHourResets":[{"recordId":%s,"grantType":%q,"available":true}]}}`, voucherID, grant)
		case "/api/biz/customer-package-reset/use":
			close(entered)
			<-release
			w.WriteHeader(http.StatusBadGateway)
			fmt.Fprint(w, voucherID+grant)
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()
	defer unblock()
	sec := secret.New(t.TempDir())
	if err := sec.Set("zcode_key", "test-key"); err != nil {
		t.Fatal(err)
	}
	gw, err := gateway.New(gateway.Options{RootDir: t.TempDir()}, sec, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = gw.Stop() })
	gw.Config.Snapshot().AllPlans["zcode"] = &config.Plan{
		ID: "zcode", Credential: "zcode_key",
		Endpoints: map[string]*config.EndpointSpec{"anthropic": {BaseURL: upstream.URL}},
	}
	s := testMITMServer(t)
	s.Gateway = gw
	request := func(method, path, body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		s.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
		return w
	}
	checkPublic := func(w *httptest.ResponseRecorder, status int) {
		t.Helper()
		body := w.Body.String()
		if w.Code != status || strings.Contains(body, voucherID) || strings.Contains(body, grant) ||
			strings.Contains(body, "recordId") || strings.Contains(body, "grantType") {
			t.Fatalf("response = %d %s, want %d and redacted data", w.Code, body, status)
		}
	}
	history := func(query string) []wire.GatewayResetHistoryEntry {
		t.Helper()
		w := request(http.MethodGet, historyPath+query, "")
		checkPublic(w, http.StatusOK)
		var resp wire.GatewayResetHistoryResponse
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		return resp.Attempts
	}
	guards := func() []wire.GatewayResetGuard {
		t.Helper()
		w := request(http.MethodGet, guardsPath, "")
		checkPublic(w, http.StatusOK)
		var resp wire.GatewayResetGuardsResponse
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		return resp.Guards
	}

	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		done <- request(http.MethodPost, "/v1/gateway/quotas/reset", `{"plan":"zcode"}`)
	}()
	select {
	case <-entered:
	case w := <-done:
		t.Fatalf("redemption ended before upstream /use: %s", w.Body)
	case <-time.After(3 * time.Second):
		t.Fatal("upstream /use did not start")
	}
	active := guards()
	if len(active) != 1 || !active[0].Active || active[0].Plan != "zcode" || active[0].Scope != "fiveHour" {
		t.Fatalf("active guards = %+v", active)
	}
	guardPath := guardsPath + "/" + active[0].ID
	checkPublic(request(http.MethodDelete, guardPath, ""), http.StatusConflict)
	pending := history("?plan=zcode&limit=1")
	if len(pending) != 1 || pending[0].Outcome != "pending" || pending[0].CompletedAt != nil {
		t.Fatalf("pending history = %+v", pending)
	}
	unblock()
	checkPublic(<-done, http.StatusOK)
	stuck := guards()
	if len(stuck) != 1 || stuck[0].Active || stuck[0].ID != active[0].ID {
		t.Fatalf("stuck guards = %+v", stuck)
	}
	retry := request(http.MethodPost, "/v1/gateway/quotas/reset", `{"plan":"zcode"}`)
	checkPublic(retry, http.StatusOK)
	if !strings.Contains(retry.Body.String(), "reset guard requires manual clearance") {
		t.Fatalf("ambiguous attempt was not guarded: %s", retry.Body)
	}
	completed := history("")
	if len(completed) != 1 || completed[0].ID != pending[0].ID || completed[0].Outcome != "unverified" || completed[0].CompletedAt == nil {
		t.Fatalf("completed history = %+v", completed)
	}
	if got := history("?plan=unknown"); len(got) != 0 {
		t.Fatalf("plan filter returned %+v", got)
	}
	if got := history(fmt.Sprintf("?before=%d", completed[0].ID)); len(got) != 0 {
		t.Fatalf("history before cursor returned %+v", got)
	}
	checkPublic(request(http.MethodPost, historyPath, "{}"), http.StatusMethodNotAllowed)
	checkPublic(request(http.MethodGet, historyPath+"?limit=501", ""), http.StatusBadRequest)
	checkPublic(request(http.MethodDelete, guardPath, ""), http.StatusNoContent)
	if got := guards(); len(got) != 0 {
		t.Fatalf("guards after clear = %+v", got)
	}
	checkPublic(request(http.MethodDelete, guardPath, ""), http.StatusNotFound)
	if got := history(""); len(got) != 1 || got[0].Outcome != "unverified" {
		t.Fatalf("history after clear = %+v", got)
	}
}
