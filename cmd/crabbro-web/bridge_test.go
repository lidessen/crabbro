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
	"time"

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
	if err := validateFrontend(sub); err != nil {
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
		`resetQuota: bind<[string, string, boolean], ResetQuotaResult>("Bridge.ResetQuota", (plan: string, scope: string, dryRun: boolean) => [plan, scope, dryRun])`,
		`listSecrets: bind<[], SecretView[]>("Bridge.ListSecrets", () => [])`,
		`Bridge.ListPluginsSnapshot`,
		`Bridge.GetOpenCodeProvider`,
		`Bridge.InstallOpenCodeProvider`,
		`Bridge.SetOpenCodeProviderEnabled`,
		`Bridge.UninstallOpenCodeProvider`,
		`Bridge.StartOpenCodeAuth`,
		`Bridge.CompleteOpenCodeAuth`,
		`Bridge.CancelOpenCodeAuth`,
		`Bridge.LogoutOpenCodeAuth`,
		`Bridge.GetOpenCodeModels`,
		`Bridge.ListOpenCodeAccounts`,
		`openCaptureBrowser: bind<[string], CaptureBrowserResult>("Bridge.OpenCaptureBrowser", (rawURL: string) => [rawURL])`,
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
			switch req.URL.EscapedPath() {
			case "/v1/gateway/status":
				fmt.Fprint(w, `{"enabled":true}`)
			case "/v1/gateway/plans":
				fmt.Fprint(w, `{"plans":[{"id":"test","provider":"deepseek","endpoints":["openai-chat"],"enabled":true,"healthy":true,"hasSecret":true,"keyState":{"ref":"primary","present":true,"healthy":true},"windows":[{"remainingRatio":0.1,"source":"local"}]}]}`)
			case "/v1/gateway/routes":
				http.Error(w, "temporarily unavailable", http.StatusServiceUnavailable)
			case "/v1/gateway/usage":
				if req.URL.Query().Get("window") != "7d" || req.URL.Query().Get("include") != "trend" {
					t.Errorf("incorrect usage query: %s", req.URL.RawQuery)
				}
				fmt.Fprint(w, `{"window":"7d","totals":{"requests":3,"errors":1,"totalTokens":500,"retries":1}}`)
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
	if payload.UsageFreshness != api.FreshnessFresh || payload.Usage.Trend != nil || payload.Usage.Totals.Requests != 3 || payload.Usage.Totals.TotalTokens != 500 {
		t.Fatalf("expected graceful degradation without trend: %+v (%v)", payload.Usage, payload.UsageFreshness)
	}
	plan := payload.Plans[0]
	if plan.State != api.PlanReady || plan.Provider == nil || *plan.Provider != "deepseek" || plan.KeyState == nil || plan.KeyState.State != api.KeyReady || plan.QuotaWindows[0].State != api.QuotaCritical {
		t.Fatalf("unexpected plan view: %+v", plan)
	}
	body, err := json.Marshal(payload)
	if err != nil || !strings.Contains(string(body), `"routesFreshness":"unknown"`) || !strings.Contains(string(body), `"plansFreshness":"fresh"`) {
		t.Fatalf("unexpected freshness encoding %s, %v", body, err)
	}
}

func TestGatewaySnapshotProviderPresenceTriState(t *testing.T) {
	b := &Bridge{ctx: context.Background(), client: client.New(client.Options{
		BaseURL: "http://crabbrod.test",
		Transport: bridgeTransport(func(w http.ResponseWriter, req *http.Request) {
			switch req.URL.EscapedPath() {
			case "/v1/gateway/status":
				fmt.Fprint(w, `{"enabled":true}`)
			case "/v1/gateway/plans":
				fmt.Fprint(w, `{"plans":[`+
					`{"id":"team-ds","provider":"deepseek","endpoints":["openai-chat"],"enabled":true,"healthy":true,"hasSecret":true},`+
					`{"id":"deepseek-relay","provider":"","endpoints":["openai-chat"],"enabled":true,"healthy":true,"hasSecret":true},`+
					`{"id":"deepseek-legacy","endpoints":["openai-chat"],"enabled":true,"healthy":true,"hasSecret":true}`+
					`]}`)
			case "/v1/gateway/routes":
				fmt.Fprint(w, `{"routes":[]}`)
			case "/v1/gateway/usage":
				fmt.Fprint(w, `{"window":"24h","buckets":[],"totals":{}}`)
			case "/v1/gateway/quotas/resets", "/v1/gateway/quotas/guards":
				fmt.Fprint(w, `{}`)
			default:
				http.NotFound(w, req)
			}
		}),
	})}

	payload, err := b.GatewaySnapshot("24h")
	if err != nil {
		t.Fatal(err)
	}
	if len(payload.Plans) != 3 {
		t.Fatalf("expected 3 plans, got %d", len(payload.Plans))
	}
	if payload.Plans[0].Provider == nil || *payload.Plans[0].Provider != "deepseek" {
		t.Fatalf("expected known provider deepseek, got %+v", payload.Plans[0].Provider)
	}
	if payload.Plans[1].Provider == nil || *payload.Plans[1].Provider != "" {
		t.Fatalf("expected non-nil empty provider for checked-unknown plan, got %+v", payload.Plans[1].Provider)
	}
	if payload.Plans[2].Provider != nil {
		t.Fatalf("expected nil provider for legacy plan without field, got %q", *payload.Plans[2].Provider)
	}

	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		Plans []map[string]any `json:"plans"`
	}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if got, ok := decoded.Plans[0]["provider"]; !ok || got != "deepseek" {
		t.Fatalf("known plan JSON provider = (%v, %v), want (deepseek, true)", got, ok)
	}
	if got, ok := decoded.Plans[1]["provider"]; !ok || got != "" {
		t.Fatalf("checked-unknown plan JSON provider = (%v, %v), want (\"\", true)", got, ok)
	}
	if got, ok := decoded.Plans[2]["provider"]; ok {
		t.Fatalf("legacy plan JSON must omit provider field, got %#v", got)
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

func TestGatewaySnapshotResetBankFieldsAndPartialAnswers(t *testing.T) {
	b := &Bridge{ctx: context.Background(), client: client.New(client.Options{
		BaseURL: "http://crabbrod.test",
		Transport: bridgeTransport(func(w http.ResponseWriter, req *http.Request) {
			switch req.URL.EscapedPath() {
			case "/v1/gateway/status":
				fmt.Fprint(w, `{"enabled":true}`)
			case "/v1/gateway/plans":
				fmt.Fprint(w, `{"plans":[{
					"id":"bank",
					"enabled":true,
					"healthy":true,
					"hasSecret":true,
					"supportsReset":true,
					"supportedResetScopes":["fiveHour","weekly"],
					"quotaReminder":{"leadTime":"24h"},
					"autoReset":{
						"enabled":true,
						"scopes":["fiveHour"],
						"expiringWithin":"12h",
						"minInterval":"30m",
						"safeguard":{"enabled":true,"leadTime":"6h","minUsedPercent":90}
					},
					"remoteQuota":{
						"resetsRemaining":2,
						"soonestResetExpiry":"2026-12-30T12:00:00Z",
						"resetListError":"partial list warning",
						"resets":[
							{"scope":"fiveHour","expiresAt":"2026-12-30T12:00:00Z"},
							{"scope":"weekly"}
						],
						"reminders":[
							{"planId":"bank","kind":"expiring_coupon","scope":"fiveHour","message":"Coupon expires soon","expiresAt":"2026-12-30T12:00:00Z","remainingPct":15}
						]
					}
				}]}`)
			case "/v1/gateway/routes":
				fmt.Fprint(w, `{"routes":[]}`)
			case "/v1/gateway/usage":
				fmt.Fprint(w, `{"window":"24h"}`)
			case "/v1/gateway/quotas/reset-history":
				if req.URL.Query().Get("limit") != "20" {
					t.Errorf("unexpected reset-history limit: %q", req.URL.Query().Get("limit"))
				}
				fmt.Fprint(w, `{"attempts":[{
					"id":7,
					"startedAt":"2026-12-24T01:00:00Z",
					"completedAt":"2026-12-24T01:00:02Z",
					"plan":"bank",
					"scope":"fiveHour",
					"automatic":false,
					"couponExpiresAt":"2026-12-30T12:00:00Z",
					"outcome":"redeemed"
				}]}`)
			case "/v1/gateway/quotas/reset-guards":
				fmt.Fprint(w, `{"guards":[{"id":"guard/1","plan":"bank","scope":"fiveHour","active":false}]}`)
			default:
				http.NotFound(w, req)
			}
		}),
	})}
	payload, err := b.GatewaySnapshot("24h")
	if err != nil {
		t.Fatal(err)
	}
	if payload.ResetHistoryFreshness != api.FreshnessFresh || len(payload.ResetHistory) != 1 || payload.ResetHistory[0].Outcome != "redeemed" {
		t.Fatalf("unexpected resetHistory: %+v (%v)", payload.ResetHistory, payload.ResetHistoryFreshness)
	}
	if payload.ResetGuardsFreshness != api.FreshnessFresh || len(payload.ResetGuards) != 1 || payload.ResetGuards[0].ID != "guard/1" || payload.ResetGuards[0].Active {
		t.Fatalf("unexpected resetGuards: %+v (%v)", payload.ResetGuards, payload.ResetGuardsFreshness)
	}
	plan := payload.Plans[0]
	if !plan.SupportsReset || len(plan.SupportedResetScopes) != 2 || plan.ResetsRemaining != 2 {
		t.Fatalf("unexpected reset capabilities: %+v", plan)
	}
	if plan.SoonestResetExpiry != "2026-12-30T12:00:00Z" || plan.ResetListError != "partial list warning" {
		t.Fatalf("unexpected reset metadata: %+v", plan)
	}
	if len(plan.Resets) != 2 || plan.Resets[0].ExpiresAt != "2026-12-30T12:00:00Z" || plan.Resets[1].ExpiresAt != "" {
		t.Fatalf("unexpected resets: %+v", plan.Resets)
	}
	if len(plan.ResetScopes) != 2 || plan.ResetScopes[0] != "fiveHour" || plan.ResetScopes[1] != "weekly" {
		t.Fatalf("unexpected backward-compatible resetScopes: %+v", plan.ResetScopes)
	}
	if len(plan.Reminders) != 1 || plan.Reminders[0].RemainingPct == nil || *plan.Reminders[0].RemainingPct != 15 {
		t.Fatalf("unexpected reminders: %+v", plan.Reminders)
	}
	if plan.AutoReset == nil || !plan.AutoReset.Enabled || !plan.AutoReset.Safeguard.Enabled || plan.AutoReset.Safeguard.MinUsedPercent != 90 {
		t.Fatalf("unexpected autoReset: %+v", plan.AutoReset)
	}
	if plan.QuotaReminder.LeadTime != "24h" {
		t.Fatalf("unexpected quotaReminder: %+v", plan.QuotaReminder)
	}

	// Failing reset-history and reset-guards degrades only those freshness fields.
	partial := &Bridge{ctx: context.Background(), client: client.New(client.Options{
		BaseURL: "http://crabbrod.test",
		Transport: bridgeTransport(func(w http.ResponseWriter, req *http.Request) {
			switch req.URL.EscapedPath() {
			case "/v1/gateway/status":
				fmt.Fprint(w, `{"enabled":true}`)
			case "/v1/gateway/plans":
				fmt.Fprint(w, `{"plans":[]}`)
			case "/v1/gateway/routes":
				fmt.Fprint(w, `{"routes":[]}`)
			case "/v1/gateway/usage":
				fmt.Fprint(w, `{"window":"24h"}`)
			default:
				http.Error(w, "unavailable", http.StatusServiceUnavailable)
			}
		}),
	})}
	partialPayload, err := partial.GatewaySnapshot("24h")
	if err != nil {
		t.Fatal(err)
	}
	if partialPayload.PlansFreshness != api.FreshnessFresh || partialPayload.ResetHistoryFreshness != api.FreshnessUnknown || partialPayload.ResetGuardsFreshness != api.FreshnessUnknown {
		t.Fatalf("expected partial degradation for reset bank queries, got %+v", partialPayload)
	}
}

func TestGatewayResetQuotaDryRunAndConcreteErrors(t *testing.T) {
	var call int
	b := &Bridge{ctx: context.Background(), client: client.New(client.Options{
		BaseURL: "http://crabbrod.test",
		Transport: bridgeTransport(func(w http.ResponseWriter, req *http.Request) {
			call++
			switch req.URL.EscapedPath() {
			case "/v1/gateway/quotas/reset":
				var body api.GatewayQuotaResetRequest
				if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
					t.Errorf("decode reset request: %v", err)
				}
				switch call {
				case 1:
					if !body.DryRun || body.Plan != "bank" || body.Scope != "fiveHour" {
						t.Errorf("unexpected dry-run request: %+v", body)
					}
					fmt.Fprint(w, `{"plan":"bank","scope":"fiveHour","dryRun":true,"redeemed":false,"couponsAvailable":2,"couponExpiresAt":"2026-12-30T12:00:00Z"}`)
				case 2:
					fmt.Fprint(w, `{"plan":"bank","scope":"fiveHour","dryRun":false,"redeemed":false,"couponsAvailable":2,"error":"weekly usage below safeguard threshold"}`)
				case 3:
					fmt.Fprint(w, `{"plan":"bank","scope":"weekly","dryRun":false,"redeemed":false,"error":"no matching coupon available"}`)
				case 4:
					w.WriteHeader(http.StatusConflict)
					fmt.Fprint(w, `{"error":{"code":"conflict","message":"reset already in progress"}}`)
				}
			case "/v1/gateway/quotas/reset-guards/guard%2F1":
				if req.Method != http.MethodDelete {
					t.Errorf("unexpected method: %s", req.Method)
				}
				w.WriteHeader(http.StatusNoContent)
			case "/v1/gateway/quotas/reset-guards/active":
				w.WriteHeader(http.StatusConflict)
				fmt.Fprint(w, `{"error":{"code":"conflict","message":"guard is active: reset in progress"}}`)
			default:
				http.NotFound(w, req)
			}
		}),
	})}

	preview, err := b.ResetQuota("bank", "fiveHour", true)
	if err != nil {
		t.Fatal(err)
	}
	if !preview.DryRun || preview.Redeemed || preview.CouponsAvailable != 2 || preview.CouponExpiresAt != "2026-12-30T12:00:00Z" || preview.Error != "" {
		t.Fatalf("unexpected dry-run preview: %+v", preview)
	}

	// HTTP 200 with resp.Error keeps the concrete message on ResetQuota.
	failedPreview, err := b.ResetQuota("bank", "fiveHour", false)
	if err != nil {
		t.Fatalf("expected HTTP 200 response payload, got err: %v", err)
	}
	if failedPreview.Error != "weekly usage below safeguard threshold" {
		t.Fatalf("expected concrete error in result, got %+v", failedPreview)
	}

	// GatewayAction("resetQuota") surfaces HTTP 200 resp.Error and HTTP error message.
	if err := b.GatewayAction("resetQuota", GatewayActionPayload{Plan: "bank", Scope: "weekly"}); err == nil || err.Error() != "no matching coupon available" {
		t.Fatalf("expected concrete resp.Error from GatewayAction, got %v", err)
	}
	if err := b.GatewayAction("resetQuota", GatewayActionPayload{Plan: "bank", Scope: "weekly"}); err == nil || err.Error() != "reset already in progress" {
		t.Fatalf("expected concrete API error from GatewayAction, got %v", err)
	}

	if err := b.GatewayAction("clearResetGuard", GatewayActionPayload{ID: "guard/1"}); err != nil {
		t.Fatalf("clearResetGuard failed: %v", err)
	}
	if err := b.GatewayAction("clearResetGuard", GatewayActionPayload{ID: "active"}); err == nil || !strings.Contains(err.Error(), "reset in progress") {
		t.Fatalf("expected concrete guard error, got %v", err)
	}
}

func TestGatewaySnapshotUsageTrendPassthrough(t *testing.T) {
	b := &Bridge{ctx: context.Background(), client: client.New(client.Options{
		BaseURL: "http://crabbrod.test",
		Transport: bridgeTransport(func(w http.ResponseWriter, req *http.Request) {
			switch req.URL.EscapedPath() {
			case "/v1/gateway/status":
				fmt.Fprint(w, `{"enabled":true}`)
			case "/v1/gateway/plans":
				fmt.Fprint(w, `{"plans":[]}`)
			case "/v1/gateway/routes":
				fmt.Fprint(w, `{"routes":[]}`)
			case "/v1/gateway/usage":
				if req.URL.Query().Get("window") != "1h" || req.URL.Query().Get("include") != "trend" {
					t.Errorf("unexpected usage query: %s", req.URL.RawQuery)
				}
				fmt.Fprint(w, `{"window":"1h","totals":{"requests":4,"errors":1,"totalTokens":800,"retries":1},"buckets":[],"trend":{"startMs":1000,"stepMs":60000,"current":[{"requests":4,"errors":1,"totalTokens":800,"retries":1}]}}`)
			default:
				http.NotFound(w, req)
			}
		}),
	})}
	payload, err := b.GatewaySnapshot("1h")
	if err != nil {
		t.Fatal(err)
	}
	if payload.UsageFreshness != api.FreshnessFresh || payload.Usage.Trend == nil {
		t.Fatalf("expected fresh usage with trend, got %+v (%v)", payload.Usage, payload.UsageFreshness)
	}
	if payload.Usage.Trend.StartMs != 1000 || payload.Usage.Trend.StepMs != 60000 || len(payload.Usage.Trend.Current) != 1 || payload.Usage.Trend.Previous != nil {
		t.Fatalf("unexpected trend payload: %+v", payload.Usage.Trend)
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"previous"`) {
		t.Fatalf("expected previous omitted in snapshot JSON: %s", raw)
	}
}

func TestListSecretsGatewayPlanAssociations(t *testing.T) {
	var paths []string
	b := &Bridge{ctx: context.Background(), client: client.New(client.Options{
		BaseURL: "http://crabbrod.test",
		Transport: bridgeTransport(func(w http.ResponseWriter, req *http.Request) {
			paths = append(paths, req.Method+" "+req.URL.EscapedPath())
			switch req.URL.EscapedPath() {
			case "/v1/secrets":
				fmt.Fprint(w, `{"secrets":[`+
					`{"name":"shared-api-key","updatedAt":"2026-12-24T10:00:00Z","sizeBytes":32},`+
					`{"name":"siwc-session-a","updatedAt":"2026-12-24T10:01:00Z","sizeBytes":128},`+
					`{"name":"siwc-host-a","updatedAt":"2026-12-24T10:02:00Z","sizeBytes":64},`+
					`{"name":"unused-cred","updatedAt":"2026-12-24T10:03:00Z","sizeBytes":16},`+
					`{"name":"key","updatedAt":"2026-12-24T10:04:00Z","sizeBytes":12}`+
					`]}`)
			case "/v1/gateway/plans":
				fmt.Fprint(w, `{"plans":[`+
					`{"id":"brand-sub-b","provider":"acme","credential":"shared-api-key"},`+
					`{"id":"brand-sub-a","provider":"acme","credential":"shared-api-key"},`+
					`{"id":"no-provider-plan","provider":"","credential":"shared-api-key"},`+
					`{"id":"legacy-provider-plan","credential":"shared-api-key"},`+
					`{"id":"siwc-sub-1","provider":"codex","siwc":{"sessionRef":"siwc-session-a","hostIdRef":"siwc-host-a"}},`+
					`{"id":"siwc-sub-2","provider":"codex","siwc":{"sessionRef":"siwc-session-a","hostIdRef":"unlisted-host"}},`+
					`{"id":"near-match-plan","provider":"acme","credential":"key-2"},`+
					`{"id":"case-mismatch-plan","provider":"acme","credential":"KEY"},`+
					`{"id":"unlisted-only-plan","provider":"acme","credential":"not-in-secrets-list"}`+
					`]}`)
			default:
				http.NotFound(w, req)
			}
		}),
	})}

	views, err := b.ListSecrets()
	if err != nil {
		t.Fatalf("ListSecrets failed: %v", err)
	}
	if len(paths) != 2 || paths[0] != "GET /v1/secrets" || paths[1] != "GET /v1/gateway/plans" {
		t.Fatalf("unexpected daemon requests: %v", paths)
	}
	if len(views) != 5 {
		t.Fatalf("expected 5 secrets, got %d", len(views))
	}

	// 1. One-to-many + same-brand multi-subscription + provider omission on empty/nil provider.
	shared := views[0]
	if shared.Name != "shared-api-key" || shared.SizeBytes != 32 || shared.UpdatedAt.Format(time.RFC3339) != "2026-12-24T10:00:00Z" {
		t.Fatalf("summary fields altered: %+v", shared)
	}
	wantShared := []SecretGatewayPlanRef{
		{ID: "brand-sub-a", Provider: "acme", Role: SecretGatewayPlanRoleAPIKey},
		{ID: "brand-sub-b", Provider: "acme", Role: SecretGatewayPlanRoleAPIKey},
		{ID: "legacy-provider-plan", Provider: "", Role: SecretGatewayPlanRoleAPIKey},
		{ID: "no-provider-plan", Provider: "", Role: SecretGatewayPlanRoleAPIKey},
	}
	if fmt.Sprintf("%+v", shared.GatewayPlans) != fmt.Sprintf("%+v", wantShared) {
		t.Fatalf("shared-api-key refs = %+v, want %+v", shared.GatewayPlans, wantShared)
	}

	// 2. SIWC sessionRef shared across two same-brand subscriptions.
	wantSession := []SecretGatewayPlanRef{
		{ID: "siwc-sub-1", Provider: "codex", Role: SecretGatewayPlanRoleSession},
		{ID: "siwc-sub-2", Provider: "codex", Role: SecretGatewayPlanRoleSession},
	}
	if fmt.Sprintf("%+v", views[1].GatewayPlans) != fmt.Sprintf("%+v", wantSession) {
		t.Fatalf("siwc-session-a refs = %+v, want %+v", views[1].GatewayPlans, wantSession)
	}

	// 3. SIWC hostIdRef.
	wantHost := []SecretGatewayPlanRef{
		{ID: "siwc-sub-1", Provider: "codex", Role: SecretGatewayPlanRoleHostID},
	}
	if fmt.Sprintf("%+v", views[2].GatewayPlans) != fmt.Sprintf("%+v", wantHost) {
		t.Fatalf("siwc-host-a refs = %+v, want %+v", views[2].GatewayPlans, wantHost)
	}

	// 4. Unmatched secrets must return empty slice [] (not nil).
	if views[3].GatewayPlans == nil || len(views[3].GatewayPlans) != 0 {
		t.Fatalf("unused-cred must have non-nil empty gatewayPlans, got %#v", views[3].GatewayPlans)
	}
	// 5. Exact match only: "key" must not match "key-2" or "KEY".
	if views[4].GatewayPlans == nil || len(views[4].GatewayPlans) != 0 {
		t.Fatalf("key must not fuzzy-match near/case refs, got %#v", views[4].GatewayPlans)
	}

	// Verify exact JSON encoding: [] for unmatched, provider omitted when empty, no unlisted refs.
	raw, err := json.Marshal(views)
	if err != nil {
		t.Fatal(err)
	}
	var decoded []map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if len(decoded) != 5 {
		t.Fatalf("decoded len = %d, want 5", len(decoded))
	}
	if gp, ok := decoded[3]["gatewayPlans"].([]any); !ok || len(gp) != 0 {
		t.Fatalf("expected JSON [] for unused-cred gatewayPlans, got %#v", decoded[3]["gatewayPlans"])
	}
	sharedRefs := decoded[0]["gatewayPlans"].([]any)
	legacyRef := sharedRefs[2].(map[string]any)
	if _, hasProvider := legacyRef["provider"]; hasProvider {
		t.Fatalf("expected provider omitted when empty, got %#v", legacyRef)
	}
	if strings.Contains(string(raw), "unlisted-host") || strings.Contains(string(raw), "not-in-secrets-list") || strings.Contains(string(raw), "unlisted-only-plan") {
		t.Fatalf("unlisted secret references leaked into JSON: %s", raw)
	}
}

func TestListSecretsGatewayPlansDegradationAndTimeout(t *testing.T) {
	t.Run("gateway unavailable degrades to nil without error", func(t *testing.T) {
		b := &Bridge{ctx: context.Background(), client: client.New(client.Options{
			BaseURL: "http://crabbrod.test",
			Transport: bridgeTransport(func(w http.ResponseWriter, req *http.Request) {
				switch req.URL.EscapedPath() {
				case "/v1/secrets":
					fmt.Fprint(w, `{"secrets":[{"name":"alpha","updatedAt":"2026-12-24T10:00:00Z","sizeBytes":10}]}`)
				case "/v1/gateway/plans":
					http.Error(w, "gateway disabled: secret-internal-detail", http.StatusServiceUnavailable)
				default:
					http.NotFound(w, req)
				}
			}),
		})}

		views, err := b.ListSecrets()
		if err != nil {
			t.Fatalf("ListSecrets should degrade gracefully, got err: %v", err)
		}
		if len(views) != 1 || views[0].Name != "alpha" || views[0].GatewayPlans != nil {
			t.Fatalf("expected nil gatewayPlans on failure, got %#v", views)
		}
		raw, err := json.Marshal(views)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), `"gatewayPlans":[]`) {
			t.Fatalf("must not claim [] when gateway plans unavailable: %s", raw)
		}
		if strings.Contains(string(raw), "secret-internal-detail") || strings.Contains(string(raw), "gateway disabled") {
			t.Fatalf("must not leak gateway error into response: %s", raw)
		}
		var decoded []map[string]any
		if err := json.Unmarshal(raw, &decoded); err != nil {
			t.Fatal(err)
		}
		if val, exists := decoded[0]["gatewayPlans"]; exists && val != nil {
			t.Fatalf("expected omitted or null gatewayPlans on degradation, got %#v", val)
		}
	})

	t.Run("slow gateway plans times out bounded without blocking secrets", func(t *testing.T) {
		planCanceled := make(chan struct{})
		b := &Bridge{
			ctx:                context.Background(),
			secretPlansTimeout: 40 * time.Millisecond,
			client: client.New(client.Options{
				BaseURL: "http://crabbrod.test",
				Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
					switch req.URL.EscapedPath() {
					case "/v1/secrets":
						w := httptest.NewRecorder()
						fmt.Fprint(w, `{"secrets":[{"name":"alpha","updatedAt":"2026-12-24T10:00:00Z","sizeBytes":10}]}`)
						return w.Result(), nil
					case "/v1/gateway/plans":
						<-req.Context().Done()
						close(planCanceled)
						return nil, req.Context().Err()
					default:
						w := httptest.NewRecorder()
						http.NotFound(w, req)
						return w.Result(), nil
					}
				}),
			}),
		}

		start := time.Now()
		views, err := b.ListSecrets()
		elapsed := time.Since(start)
		if err != nil {
			t.Fatalf("ListSecrets should not fail on plans timeout: %v", err)
		}
		if elapsed > time.Second {
			t.Fatalf("ListSecrets blocked too long on hanging plans: %v", elapsed)
		}
		select {
		case <-planCanceled:
		case <-time.After(time.Second):
			t.Fatal("expected plans request context to be canceled by bounded timeout")
		}
		if len(views) != 1 || views[0].Name != "alpha" || views[0].GatewayPlans != nil {
			t.Fatalf("expected nil gatewayPlans on timeout, got %#v", views)
		}
	})

	t.Run("empty secrets skips gateway plans lookup", func(t *testing.T) {
		plansCalled := false
		b := &Bridge{ctx: context.Background(), client: client.New(client.Options{
			BaseURL: "http://crabbrod.test",
			Transport: bridgeTransport(func(w http.ResponseWriter, req *http.Request) {
				switch req.URL.EscapedPath() {
				case "/v1/secrets":
					fmt.Fprint(w, `{"secrets":[]}`)
				case "/v1/gateway/plans":
					plansCalled = true
					fmt.Fprint(w, `{"plans":[]}`)
				default:
					http.NotFound(w, req)
				}
			}),
		})}

		views, err := b.ListSecrets()
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if views == nil || len(views) != 0 {
			t.Fatalf("expected non-nil empty slice, got %#v", views)
		}
		if plansCalled {
			t.Fatal("expected ListGatewayPlans to be skipped when no secrets are listed")
		}
	})

	t.Run("secrets list error still fails with generic message", func(t *testing.T) {
		b := &Bridge{ctx: context.Background(), client: client.New(client.Options{
			BaseURL: "http://crabbrod.test",
			Transport: bridgeTransport(func(w http.ResponseWriter, req *http.Request) {
				http.Error(w, "raw-backend-error", http.StatusInternalServerError)
			}),
		})}
		_, err := b.ListSecrets()
		if err == nil || err.Error() != "could not list credentials" {
			t.Fatalf("unexpected error: %v", err)
		}
	})
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestListSecretsNoLeakage(t *testing.T) {
	b := &Bridge{ctx: context.Background(), client: client.New(client.Options{
		BaseURL: "http://crabbrod.test",
		Transport: bridgeTransport(func(w http.ResponseWriter, req *http.Request) {
			if strings.HasPrefix(req.URL.EscapedPath(), "/v1/secrets/") {
				t.Errorf("must never read individual secret values: %s", req.URL.EscapedPath())
			}
			switch req.URL.EscapedPath() {
			case "/v1/secrets":
				fmt.Fprint(w, `{"secrets":[{"name":"prod-key","updatedAt":"2026-12-24T10:00:00Z","sizeBytes":48}]}`)
			case "/v1/gateway/plans":
				fmt.Fprint(w, `{"plans":[{
					"id":"prod-plan",
					"provider":"synth-provider",
					"credential":"prod-key",
					"description":"https://internal.example.invalid/secret-config",
					"endpoints":["openai-chat"],
					"models":["synth-model"],
					"transformSummary":"header-rewrite",
					"lastError":"upstream 401 bearer-sentinel-error",
					"historicalLastError":"https://upstream.example.invalid/token",
					"keyState":{"ref":"prod-key","present":true,"healthy":false,"lastError":"key-error-sentinel"},
					"remoteQuota":{"lastError":"quota-error-sentinel","resetListError":"reset-error-sentinel"}
				}]}`)
			default:
				http.NotFound(w, req)
			}
		}),
	})}

	views, err := b.ListSecrets()
	if err != nil {
		t.Fatalf("ListSecrets failed: %v", err)
	}
	raw, err := json.Marshal(views)
	if err != nil {
		t.Fatal(err)
	}
	body := string(raw)
	for _, forbidden := range []string{
		"internal.example.invalid",
		"upstream.example.invalid",
		"bearer-sentinel-error",
		"key-error-sentinel",
		"quota-error-sentinel",
		"reset-error-sentinel",
		"header-rewrite",
		"openai-chat",
		"synth-model",
		"description",
		"endpoints",
		"lastError",
	} {
		if strings.Contains(body, forbidden) {
			t.Fatalf("response leaked forbidden field/value %q: %s", forbidden, body)
		}
	}

	var decoded []map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if len(decoded) != 1 {
		t.Fatalf("expected 1 secret, got %d", len(decoded))
	}
	allowedTop := map[string]bool{"name": true, "updatedAt": true, "sizeBytes": true, "gatewayPlans": true}
	for k := range decoded[0] {
		if !allowedTop[k] {
			t.Fatalf("unexpected top-level key %q in %s", k, body)
		}
	}
	refs := decoded[0]["gatewayPlans"].([]any)
	if len(refs) != 1 {
		t.Fatalf("expected 1 ref, got %d", len(refs))
	}
	allowedRef := map[string]bool{"id": true, "provider": true, "role": true}
	for k := range refs[0].(map[string]any) {
		if !allowedRef[k] {
			t.Fatalf("unexpected gatewayPlan ref key %q in %s", k, body)
		}
	}
}

func TestGatewaySnapshotSurfacesBalancesNotesLocalBudgetAndQuotaCredential(t *testing.T) {
	b := &Bridge{ctx: context.Background(), client: client.New(client.Options{
		BaseURL: "http://crabbrod.test",
		Transport: bridgeTransport(func(w http.ResponseWriter, req *http.Request) {
			switch req.URL.EscapedPath() {
			case "/v1/gateway/status":
				fmt.Fprint(w, `{"enabled":true}`)
			case "/v1/gateway/plans":
				fmt.Fprint(w, `{"plans":[`+
					`{"id":"deepseek","provider":"deepseek","credential":"deepseek_api_key","enabled":true,"healthy":true,"hasSecret":true,"remoteQuota":{"balance":"CNY 40.21","syncSource":"live-api","stale":false}},`+
					`{"id":"vercel","provider":"vercel","credential":"vercel_api_key","enabled":true,"healthy":true,"hasSecret":true,"remoteQuota":{"balance":"$0.00","windows":[{"name":"Token Pass","usagePct":21.9,"note":"$117.11 of $150.00 remaining"}],"syncSource":"live-api","stale":false}},`+
					`{"id":"openai","provider":"openai","credential":"openai_api_key","enabled":true,"healthy":true,"hasSecret":true,"windows":[{"name":"Monthly","duration":"30d","mode":"soft","usedUsd":100.46,"maxUsd":100,"remainingRatio":0,"timeLeftRatio":0.06,"source":"ledger"}]},`+
					`{"id":"zenmux","provider":"zenmux","credential":"zenmux_api_key","quotaCredential":"zenmux_mgmt_key","enabled":true,"healthy":true,"hasSecret":true,"remoteQuota":{"stale":true,"lastError":"zenmux key lacks management scope (HTTP 403)"}}`+
					`]}`)
			case "/v1/gateway/routes":
				fmt.Fprint(w, `{"routes":[]}`)
			case "/v1/gateway/usage":
				fmt.Fprint(w, `{"window":"24h","buckets":[],"totals":{}}`)
			case "/v1/gateway/quotas/reset-history", "/v1/gateway/quotas/reset-guards":
				fmt.Fprint(w, `{}`)
			case "/v1/secrets":
				fmt.Fprint(w, `{"secrets":[{"name":"zenmux_mgmt_key","sizeBytes":32}]}`)
			default:
				http.NotFound(w, req)
			}
		}),
	})}

	snap, err := b.GatewaySnapshot("24h")
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Plans) != 4 {
		t.Fatalf("plans = %d, want 4", len(snap.Plans))
	}
	if snap.Plans[0].QuotaBalance != "CNY 40.21" {
		t.Fatalf("deepseek QuotaBalance = %q, want CNY 40.21", snap.Plans[0].QuotaBalance)
	}
	if snap.Plans[1].QuotaBalance != "$0.00" || len(snap.Plans[1].QuotaWindows) != 1 || snap.Plans[1].QuotaWindows[0].Note != "$117.11 of $150.00 remaining" {
		t.Fatalf("vercel plan = %+v, want balance + Token Pass note", snap.Plans[1])
	}
	if len(snap.Plans[2].QuotaWindows) != 1 || snap.Plans[2].QuotaWindows[0].UsedUSD != 100.46 || snap.Plans[2].QuotaWindows[0].MaxUSD != 100 {
		t.Fatalf("openai plan = %+v, want local USD budget", snap.Plans[2])
	}
	if snap.Plans[3].QuotaCredential != "zenmux_mgmt_key" || snap.Plans[3].LastQuotaError != "zenmux key lacks management scope (HTTP 403)" {
		t.Fatalf("zenmux plan = %+v, want quotaCredential + sanitized lastQuotaError", snap.Plans[3])
	}

	secrets, err := b.ListSecrets()
	if err != nil {
		t.Fatal(err)
	}
	if len(secrets) != 1 || len(secrets[0].GatewayPlans) != 1 || secrets[0].GatewayPlans[0].Role != SecretGatewayPlanRoleQuotaAPIKey {
		t.Fatalf("secrets = %+v, want zenmux_mgmt_key linked with quotaApiKey role", secrets)
	}
}
