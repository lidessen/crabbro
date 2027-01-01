package executor

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lidessen/crabbro/internal/gateway/codec"
	"github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/gateway/provider"
	"github.com/lidessen/crabbro/internal/gateway/quota"
)

const (
	routeQuotaMessage = "all enabled targets have exhausted quota"
	routeQuotaMarker  = "crabbro_route_quota_exhausted="
)

func aliasQuotaFixture(t *testing.T, targetCount int) (*Executor, *config.Snapshot, time.Time) {
	t.Helper()
	upstreams := make([]*testUpstream, targetCount)
	for i := range upstreams {
		upstreams[i] = newTestUpstream(t, func(w http.ResponseWriter, r *http.Request) {
			t.Errorf("quota-blocked alias route dispatched upstream")
			w.WriteHeader(http.StatusInternalServerError)
		})
	}
	exec, snap := newExecutorFixture(t, upstreams...)
	route := snap.Routes[0]
	route.ID = "smart"
	route.Match.Models = []string{"smart"}
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	exec.Router.Now = func() time.Time { return now }
	return exec, snap, now
}

func exhaustRouteQuota(t *testing.T, exec *Executor, snap *config.Snapshot, resetAt time.Time) {
	t.Helper()
	pct := 100.0
	quotas := quotaSnapshots{}
	for planID, plan := range snap.Plans {
		quotas[planID+"/"+plan.CredentialRef()] = &quota.RemoteQuota{
			Windows: []quota.QuotaWindow{{Name: "5h", UsagePct: &pct, ResetAt: &resetAt}},
		}
	}
	exec.Router.Quotas = quotas
}

func serveAliasAnthropic(t *testing.T, exec *Executor, snap *config.Snapshot, model, body string, headers map[string]string, override string) *httptest.ResponseRecorder {
	t.Helper()
	if body == "" {
		raw, err := json.Marshal(map[string]any{
			"model":      model,
			"max_tokens": 16,
			"messages":   []any{map[string]any{"role": "user", "content": "hi"}},
		})
		if err != nil {
			t.Fatal(err)
		}
		body = string(raw)
	}
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	exec.ServeHTTP(rec, req, snap, codec.IngressInfo{
		Protocol:       config.ProtocolAnthropic,
		Family:         config.FamilyGenerative,
		Action:         "messages",
		RequestedModel: model,
		RouteOverride:  override,
		CleanPath:      "/v1/messages",
	}, []byte(body))
	return rec
}

func rateLimitMessage(t *testing.T, rec *httptest.ResponseRecorder) (map[string]any, map[string]any) {
	t.Helper()
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("invalid JSON response %q: %v", rec.Body.String(), err)
	}
	errObj, _ := payload["error"].(map[string]any)
	if errObj == nil {
		t.Fatalf("missing error envelope: %s", rec.Body.String())
	}
	return payload, errObj
}

func assertNoMarker(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	if strings.Contains(rec.Body.String(), routeQuotaMarker) {
		t.Fatalf("unexpected route quota marker in response: %s", rec.Body.String())
	}
}

func TestRouteQuotaExhaustedMarkerConfirmedExplicitAlias(t *testing.T) {
	t.Run("all enabled targets quota exhausted appends marker and preserves contract", func(t *testing.T) {
		exec, snap, now := aliasQuotaFixture(t, 2)
		exhaustRouteQuota(t, exec, snap, now.Add(45*time.Second))

		rec := serveAliasAnthropic(t, exec, snap, "smart", "", nil, "")
		if rec.Code != http.StatusTooManyRequests {
			t.Fatalf("status = %d, want 429: %s", rec.Code, rec.Body.String())
		}
		if got := rec.Header().Get("Retry-After"); got != "45" {
			t.Fatalf("Retry-After = %q, want 45", got)
		}
		if got := rec.Header().Get("Content-Type"); got != "application/json" {
			t.Fatalf("Content-Type = %q, want application/json", got)
		}
		payload, errObj := rateLimitMessage(t, rec)
		if payload["type"] != "error" {
			t.Fatalf("anthropic envelope type = %v, want error: %s", payload["type"], rec.Body.String())
		}
		if errObj["type"] != "rate_limit_error" {
			t.Fatalf("error.type = %v, want rate_limit_error: %s", errObj["type"], rec.Body.String())
		}
		want := routeQuotaMessage + " [crabbro_route_quota_exhausted=smart]"
		if errObj["message"] != want {
			t.Fatalf("message = %q, want %q", errObj["message"], want)
		}
	})

	t.Run("normalized requested model suffix matches alias", func(t *testing.T) {
		for _, model := range []string{"smart[1m]", "smart:high"} {
			t.Run(model, func(t *testing.T) {
				exec, snap, now := aliasQuotaFixture(t, 2)
				exhaustRouteQuota(t, exec, snap, now.Add(45*time.Second))
				rec := serveAliasAnthropic(t, exec, snap, model, "", nil, "")
				if rec.Code != http.StatusTooManyRequests {
					t.Fatalf("status = %d, want 429: %s", rec.Code, rec.Body.String())
				}
				_, errObj := rateLimitMessage(t, rec)
				want := routeQuotaMessage + " [crabbro_route_quota_exhausted=smart]"
				if errObj["message"] != want {
					t.Fatalf("message = %q, want %q", errObj["message"], want)
				}
			})
		}
	})

	t.Run("safe punctuation alias is accepted", func(t *testing.T) {
		exec, snap, now := aliasQuotaFixture(t, 2)
		alias := "smart_v1.2:beta/x-y"
		snap.Routes[0].ID = alias
		snap.Routes[0].Match.Models = []string{alias}
		exhaustRouteQuota(t, exec, snap, now.Add(45*time.Second))
		rec := serveAliasAnthropic(t, exec, snap, alias, "", nil, "")
		if rec.Code != http.StatusTooManyRequests {
			t.Fatalf("status = %d, want 429: %s", rec.Code, rec.Body.String())
		}
		_, errObj := rateLimitMessage(t, rec)
		want := routeQuotaMessage + " [crabbro_route_quota_exhausted=" + alias + "]"
		if errObj["message"] != want {
			t.Fatalf("message = %q, want %q", errObj["message"], want)
		}
	})

	t.Run("disabled target does not block marker", func(t *testing.T) {
		exec, snap, now := aliasQuotaFixture(t, 2)
		disabled := false
		snap.Routes[0].Targets[0].Enabled = &disabled
		exhaustRouteQuota(t, exec, snap, now.Add(45*time.Second))
		rec := serveAliasAnthropic(t, exec, snap, "smart", "", nil, "")
		if rec.Code != http.StatusTooManyRequests {
			t.Fatalf("status = %d, want 429: %s", rec.Code, rec.Body.String())
		}
		_, errObj := rateLimitMessage(t, rec)
		want := routeQuotaMessage + " [crabbro_route_quota_exhausted=smart]"
		if errObj["message"] != want {
			t.Fatalf("message = %q, want %q", errObj["message"], want)
		}
	})

	t.Run("wildcard fallback route does not create alias ambiguity", func(t *testing.T) {
		exec, snap, now := aliasQuotaFixture(t, 2)
		fallback := &config.Route{
			ID: "fallback", Priority: 20, Family: config.FamilyGenerative,
			Match:   config.RouteMatch{Protocols: []string{config.ProtocolAnthropic}, Models: []string{"*"}},
			Policy:  config.RoutePolicy{Preset: config.PresetStrictFailover},
			Targets: []config.Target{{Plan: "plan-0", Model: "claude-0"}},
		}
		snap.Routes = append(snap.Routes, fallback)
		snap.AllRoutes = append(snap.AllRoutes, fallback)
		exhaustRouteQuota(t, exec, snap, now.Add(45*time.Second))
		rec := serveAliasAnthropic(t, exec, snap, "smart", "", nil, "")
		if rec.Code != http.StatusTooManyRequests {
			t.Fatalf("status = %d, want 429: %s", rec.Code, rec.Body.String())
		}
		_, errObj := rateLimitMessage(t, rec)
		want := routeQuotaMessage + " [crabbro_route_quota_exhausted=smart]"
		if errObj["message"] != want {
			t.Fatalf("message = %q, want %q", errObj["message"], want)
		}
	})

	t.Run("marker is appended across protocol envelopes", func(t *testing.T) {
		cases := []struct {
			name   string
			proto  string
			path   string
			body   string
			verify func(t *testing.T, payload, errObj map[string]any)
		}{
			{
				name: "anthropic", proto: config.ProtocolAnthropic, path: "/v1/messages",
				body: `{"model":"smart","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`,
				verify: func(t *testing.T, payload, errObj map[string]any) {
					if payload["type"] != "error" || errObj["type"] != "rate_limit_error" {
						t.Fatalf("unexpected anthropic envelope: %v %v", payload, errObj)
					}
				},
			},
			{
				name: "openai chat", proto: config.ProtocolOpenAIChat, path: "/v1/chat/completions",
				body: `{"model":"smart","messages":[{"role":"user","content":"hi"}]}`,
				verify: func(t *testing.T, _, errObj map[string]any) {
					if errObj["type"] != "rate_limit_error" || errObj["code"] != "rate_limit_exceeded" {
						t.Fatalf("unexpected openai envelope: %v", errObj)
					}
				},
			},
			{
				name: "openai responses", proto: config.ProtocolOpenAIResponses, path: "/v1/responses",
				body: `{"model":"smart","input":"hi"}`,
				verify: func(t *testing.T, _, errObj map[string]any) {
					if errObj["type"] != "rate_limit_error" || errObj["code"] != "rate_limit_exceeded" {
						t.Fatalf("unexpected responses envelope: %v", errObj)
					}
				},
			},
			{
				name: "gemini generate", proto: config.ProtocolGemini, path: "/v1beta/models/smart:generateContent",
				body: `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`,
				verify: func(t *testing.T, _, errObj map[string]any) {
					if errObj["status"] != "RESOURCE_EXHAUSTED" || errObj["code"] != float64(http.StatusTooManyRequests) {
						t.Fatalf("unexpected gemini envelope: %v", errObj)
					}
				},
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				exec, snap := newContextWindowFixture(t, tc.proto)
				route := snap.Routes[0]
				route.ID = "smart"
				route.Match.Models = []string{"smart"}
				now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
				exec.Router.Now = func() time.Time { return now }
				pct := 100.0
				resetAt := now.Add(45 * time.Second)
				exec.Router.Quotas = quotaSnapshots{
					"p/key": {Windows: []quota.QuotaWindow{{Name: "5h", UsagePct: &pct, ResetAt: &resetAt}}},
				}
				rec := serveGatewayRequest(t, exec, snap, tc.path, tc.body)
				if rec.Code != http.StatusTooManyRequests {
					t.Fatalf("status = %d, want 429: %s", rec.Code, rec.Body.String())
				}
				if got := rec.Header().Get("Retry-After"); got != "45" {
					t.Fatalf("Retry-After = %q, want 45", got)
				}
				payload, errObj := rateLimitMessage(t, rec)
				tc.verify(t, payload, errObj)
				want := routeQuotaMessage + " [crabbro_route_quota_exhausted=smart]"
				if errObj["message"] != want {
					t.Fatalf("message = %q, want %q", errObj["message"], want)
				}
			})
		}
	})
}

func TestRouteQuotaExhaustedMarkerSuppressed(t *testing.T) {
	t.Run("family restriction narrows target set", func(t *testing.T) {
		for name, headers := range map[string]map[string]string{
			"only families":    {"X-Crabbro-Only-Families": "anthropic"},
			"exclude families": {"X-Crabbro-Exclude-Families": "glm"},
		} {
			t.Run(name, func(t *testing.T) {
				exec, snap, now := aliasQuotaFixture(t, 2)
				snap.Plans["plan-0"].Models["claude-0"].ModelFamily = "anthropic"
				snap.Plans["plan-1"].Models["claude-1"].ModelFamily = "glm"
				exhaustRouteQuota(t, exec, snap, now.Add(45*time.Second))
				rec := serveAliasAnthropic(t, exec, snap, "smart", "", headers, "")
				if rec.Code != http.StatusTooManyRequests {
					t.Fatalf("status = %d, want 429: %s", rec.Code, rec.Body.String())
				}
				_, errObj := rateLimitMessage(t, rec)
				if errObj["message"] != routeQuotaMessage {
					t.Fatalf("message = %q, want %q", errObj["message"], routeQuotaMessage)
				}
				assertNoMarker(t, rec)
			})
		}
	})

	t.Run("capability exclusion narrows target set", func(t *testing.T) {
		exec, snap, now := aliasQuotaFixture(t, 2)
		snap.Plans["plan-1"].Models["claude-1"].Capabilities.Tools = false
		exhaustRouteQuota(t, exec, snap, now.Add(45*time.Second))
		body := `{"model":"smart","max_tokens":16,"messages":[{"role":"user","content":"hi"}],"tools":[{"name":"t","input_schema":{"type":"object"}}]}`
		rec := serveAliasAnthropic(t, exec, snap, "smart", body, nil, "")
		if rec.Code != http.StatusTooManyRequests {
			t.Fatalf("status = %d, want 429: %s", rec.Code, rec.Body.String())
		}
		_, errObj := rateLimitMessage(t, rec)
		if errObj["message"] != routeQuotaMessage {
			t.Fatalf("message = %q, want %q", errObj["message"], routeQuotaMessage)
		}
		assertNoMarker(t, rec)
	})

	t.Run("context window exclusion narrows target set", func(t *testing.T) {
		exec, snap, now := aliasQuotaFixture(t, 2)
		snap.Plans["plan-1"].Models["claude-1"].ContextWindow = 1
		exhaustRouteQuota(t, exec, snap, now.Add(45*time.Second))
		rec := serveAliasAnthropic(t, exec, snap, "smart", "", nil, "")
		if rec.Code != http.StatusTooManyRequests {
			t.Fatalf("status = %d, want 429: %s", rec.Code, rec.Body.String())
		}
		_, errObj := rateLimitMessage(t, rec)
		if errObj["message"] != routeQuotaMessage {
			t.Fatalf("message = %q, want %q", errObj["message"], routeQuotaMessage)
		}
		assertNoMarker(t, rec)
	})

	t.Run("protocol exclusion narrows target set", func(t *testing.T) {
		exec, snap, now := aliasQuotaFixture(t, 2)
		no := false
		snap.Routes[0].Policy.AllowCrossProtocol = &no
		snap.Plans["plan-1"].Endpoints[config.ProtocolOpenAIChat] = &config.EndpointSpec{BaseURL: "http://127.0.0.1:1"}
		snap.Routes[0].Targets[1].EndpointProtocol = config.ProtocolOpenAIChat
		exhaustRouteQuota(t, exec, snap, now.Add(45*time.Second))
		rec := serveAliasAnthropic(t, exec, snap, "smart", "", nil, "")
		if rec.Code != http.StatusBadGateway {
			t.Fatalf("status = %d, want existing 502 routing rejection: %s", rec.Code, rec.Body.String())
		}
		assertNoMarker(t, rec)
	})

	t.Run("direct addressing", func(t *testing.T) {
		exec, snap, now := aliasQuotaFixture(t, 2)
		exhaustRouteQuota(t, exec, snap, now.Add(45*time.Second))
		rec := serveAliasAnthropic(t, exec, snap, "plan-0/claude-0", "", nil, "")
		if rec.Code != http.StatusTooManyRequests {
			t.Fatalf("status = %d, want 429: %s", rec.Code, rec.Body.String())
		}
		_, errObj := rateLimitMessage(t, rec)
		if errObj["message"] != routeQuotaMessage {
			t.Fatalf("message = %q, want %q", errObj["message"], routeQuotaMessage)
		}
		assertNoMarker(t, rec)
	})

	t.Run("route override", func(t *testing.T) {
		exec, snap, now := aliasQuotaFixture(t, 2)
		exhaustRouteQuota(t, exec, snap, now.Add(45*time.Second))
		rec := serveAliasAnthropic(t, exec, snap, "smart", "", nil, "smart")
		if rec.Code != http.StatusTooManyRequests {
			t.Fatalf("status = %d, want 429: %s", rec.Code, rec.Body.String())
		}
		_, errObj := rateLimitMessage(t, rec)
		if errObj["message"] != routeQuotaMessage {
			t.Fatalf("message = %q, want %q", errObj["message"], routeQuotaMessage)
		}
		assertNoMarker(t, rec)
	})

	t.Run("ambiguous same-name multi-route match", func(t *testing.T) {
		exec, snap, now := aliasQuotaFixture(t, 2)
		shadow := &config.Route{
			ID: "smart-shadow", Priority: 20, Family: config.FamilyGenerative,
			Match:   config.RouteMatch{Protocols: []string{config.ProtocolAnthropic}, Models: []string{"smart"}},
			Policy:  config.RoutePolicy{Preset: config.PresetStrictFailover},
			Targets: []config.Target{{Plan: "plan-0", Model: "claude-0"}},
		}
		snap.Routes = append(snap.Routes, shadow)
		snap.AllRoutes = append(snap.AllRoutes, shadow)
		exhaustRouteQuota(t, exec, snap, now.Add(45*time.Second))
		rec := serveAliasAnthropic(t, exec, snap, "smart", "", nil, "")
		if rec.Code != http.StatusTooManyRequests {
			t.Fatalf("status = %d, want 429: %s", rec.Code, rec.Body.String())
		}
		_, errObj := rateLimitMessage(t, rec)
		if errObj["message"] != routeQuotaMessage {
			t.Fatalf("message = %q, want %q", errObj["message"], routeQuotaMessage)
		}
		assertNoMarker(t, rec)
	})

	t.Run("ambiguous cross-harness route match", func(t *testing.T) {
		exec, snap, now := aliasQuotaFixture(t, 2)
		shadow := &config.Route{
			ID: "smart-chat-shadow", Priority: 20, Family: config.FamilyGenerative,
			Match:   config.RouteMatch{Protocols: []string{config.ProtocolOpenAIChat}, Models: []string{"smart"}},
			Policy:  config.RoutePolicy{Preset: config.PresetStrictFailover},
			Targets: []config.Target{{Plan: "plan-0", Model: "claude-0"}},
		}
		snap.Routes = append(snap.Routes, shadow)
		snap.AllRoutes = append(snap.AllRoutes, shadow)
		exhaustRouteQuota(t, exec, snap, now.Add(45*time.Second))
		rec := serveAliasAnthropic(t, exec, snap, "smart", "", nil, "")
		if rec.Code != http.StatusTooManyRequests {
			t.Fatalf("status = %d, want 429: %s", rec.Code, rec.Body.String())
		}
		_, errObj := rateLimitMessage(t, rec)
		if errObj["message"] != routeQuotaMessage {
			t.Fatalf("message = %q, want %q", errObj["message"], routeQuotaMessage)
		}
		assertNoMarker(t, rec)
	})

	t.Run("count_tokens request", func(t *testing.T) {
		exec, snap, now := aliasQuotaFixture(t, 2)
		exhaustRouteQuota(t, exec, snap, now.Add(45*time.Second))
		rec := serveGatewayRequest(t, exec, snap, "/v1/messages/count_tokens", `{"model":"smart","messages":[{"role":"user","content":"hi"}]}`)
		if rec.Code != http.StatusTooManyRequests {
			t.Fatalf("status = %d, want 429: %s", rec.Code, rec.Body.String())
		}
		_, errObj := rateLimitMessage(t, rec)
		if errObj["message"] != routeQuotaMessage {
			t.Fatalf("message = %q, want %q", errObj["message"], routeQuotaMessage)
		}
		assertNoMarker(t, rec)
	})

	t.Run("unsafe alias characters", func(t *testing.T) {
		for _, alias := range []string{"smart alias", "smart]x", "sm[art]", "smart\nalias", "smart|alias"} {
			t.Run(strings.ReplaceAll(alias, "\n", "\\n"), func(t *testing.T) {
				exec, snap, now := aliasQuotaFixture(t, 1)
				snap.Routes[0].ID = alias
				snap.Routes[0].Match.Models = []string{alias}
				exhaustRouteQuota(t, exec, snap, now.Add(45*time.Second))
				rec := serveAliasAnthropic(t, exec, snap, alias, "", nil, "")
				if rec.Code != http.StatusTooManyRequests {
					t.Fatalf("status = %d, want 429: %s", rec.Code, rec.Body.String())
				}
				_, errObj := rateLimitMessage(t, rec)
				if errObj["message"] != routeQuotaMessage {
					t.Fatalf("message = %q, want %q", errObj["message"], routeQuotaMessage)
				}
				assertNoMarker(t, rec)
			})
		}
	})

	t.Run("alias differs from normalized requested model", func(t *testing.T) {
		exec, snap, now := aliasQuotaFixture(t, 2)
		snap.Routes[0].Match.Models = []string{"smart", "smart-alias"}
		exhaustRouteQuota(t, exec, snap, now.Add(45*time.Second))
		rec := serveAliasAnthropic(t, exec, snap, "smart-alias", "", nil, "")
		if rec.Code != http.StatusTooManyRequests {
			t.Fatalf("status = %d, want 429: %s", rec.Code, rec.Body.String())
		}
		_, errObj := rateLimitMessage(t, rec)
		if errObj["message"] != routeQuotaMessage {
			t.Fatalf("message = %q, want %q", errObj["message"], routeQuotaMessage)
		}
		assertNoMarker(t, rec)
	})

	t.Run("partial non-quota failure", func(t *testing.T) {
		exec, snap, now := aliasQuotaFixture(t, 2)
		exec.Router.Health.BlockExhaustedQuota("plan-0", "plan-0", "quota exhausted")
		exec.Router.Health.EnterKeyModelCooldown("plan-1", "plan-1", "claude-1", "rate limited (429)", 30*time.Second, now)
		rec := serveAliasAnthropic(t, exec, snap, "smart", "", nil, "")
		if rec.Code != http.StatusTooManyRequests {
			t.Fatalf("status = %d, want 429: %s", rec.Code, rec.Body.String())
		}
		_, errObj := rateLimitMessage(t, rec)
		want := "all enabled targets are temporarily rate-limited or cooling"
		if errObj["message"] != want {
			t.Fatalf("message = %q, want %q", errObj["message"], want)
		}
		assertNoMarker(t, rec)
	})

	t.Run("ordinary rate limited 429", func(t *testing.T) {
		exec, snap, now := aliasQuotaFixture(t, 2)
		for _, tgt := range snap.Routes[0].Targets {
			exec.Router.Health.EnterKeyModelCooldown(tgt.Plan, tgt.Plan, tgt.Model, "rate limited (429)", 30*time.Second, now)
		}
		rec := serveAliasAnthropic(t, exec, snap, "smart", "", nil, "")
		if rec.Code != http.StatusTooManyRequests {
			t.Fatalf("status = %d, want 429: %s", rec.Code, rec.Body.String())
		}
		_, errObj := rateLimitMessage(t, rec)
		want := "all enabled targets are temporarily rate-limited or cooling"
		if errObj["message"] != want {
			t.Fatalf("message = %q, want %q", errObj["message"], want)
		}
		assertNoMarker(t, rec)
	})

	t.Run("ordinary upstream 429 passthrough", func(t *testing.T) {
		up := newTestUpstream(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"type":"rate_limit_error","message":"slow down"}}`))
		})
		exec, snap := newExecutorFixture(t, up)
		snap.Routes[0].ID = "smart"
		snap.Routes[0].Match.Models = []string{"smart"}
		snap.Routes[0].Policy.MaxAttempts = 1
		rec := serveAliasAnthropic(t, exec, snap, "smart", "", nil, "")
		if rec.Code != http.StatusTooManyRequests {
			t.Fatalf("status = %d, want 429: %s", rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), "slow down") {
			t.Fatalf("upstream 429 body was not preserved: %s", rec.Body.String())
		}
		assertNoMarker(t, rec)
	})
}

type blockingQuotaEligibilityModule struct {
	provider.SpecModule
	block func(provider.TargetContext)
}

func (m blockingQuotaEligibilityModule) EligibleModels(ctx context.Context, target provider.TargetContext) (map[string]bool, bool, error) {
	m.block(target)
	return map[string]bool{target.Model: true}, true, nil
}

// The router selected candidates while quota was open; the provider eligibility
// hook then closes quota just before dispatch, forcing the executor's
// preDispatchCooldownSelectionError subset path.
func TestRouteQuotaExhaustedMarkerSuppressedOnPreDispatchCooldown(t *testing.T) {
	exec, snap, _ := aliasQuotaFixture(t, 2)
	reg := provider.NewEmptyRegistry()
	err := reg.RegisterPluginModule("quota-race", blockingQuotaEligibilityModule{
		SpecModule: provider.SpecModule{ProviderSpec: provider.ProviderSpec{
			ID:                "quota-race-p",
			DisplayName:       "Quota Race Provider",
			PluginAuthMethods: []provider.AuthMethodSpec{{Kind: provider.APIKey}},
		}},
		block: func(target provider.TargetContext) {
			plan := snap.Plans[target.PlanID]
			exec.Router.Health.BlockExhaustedQuota(plan.ID, plan.CredentialRef(), "quota exhausted")
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, plan := range snap.Plans {
		plan.Provider = "quota-race-p"
	}
	exec.Router.Providers = reg

	rec := serveAliasAnthropic(t, exec, snap, "smart", "", nil, "")
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want 429: %s", rec.Code, rec.Body.String())
	}
	_, errObj := rateLimitMessage(t, rec)
	if errObj["message"] != routeQuotaMessage {
		t.Fatalf("message = %q, want %q", errObj["message"], routeQuotaMessage)
	}
	assertNoMarker(t, rec)
}

type countingQuotaEligibilityModule struct {
	provider.SpecModule
	calls atomic.Int32
}

func (m *countingQuotaEligibilityModule) EligibleModels(ctx context.Context, target provider.TargetContext) (map[string]bool, bool, error) {
	m.calls.Add(1)
	return map[string]bool{target.Model: true}, true, nil
}

// The route-wide quota confirmation pass is verification-only: it must not
// probe provider model eligibility (each probe can wait for the 2s timeout).
func TestRouteQuotaExhaustedVerificationSkipsProviderEligibility(t *testing.T) {
	exec, snap, now := aliasQuotaFixture(t, 2)
	reg := provider.NewEmptyRegistry()
	mod := &countingQuotaEligibilityModule{
		SpecModule: provider.SpecModule{ProviderSpec: provider.ProviderSpec{
			ID:                "quota-verify-p",
			DisplayName:       "Quota Verify Provider",
			PluginAuthMethods: []provider.AuthMethodSpec{{Kind: provider.APIKey}},
		}},
	}
	if err := reg.RegisterPluginModule("quota-verify", mod); err != nil {
		t.Fatal(err)
	}
	for _, plan := range snap.Plans {
		plan.Provider = "quota-verify-p"
	}
	exec.Router.Providers = reg
	exhaustRouteQuota(t, exec, snap, now.Add(45*time.Second))

	rec := serveAliasAnthropic(t, exec, snap, "smart", "", nil, "")
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want 429: %s", rec.Code, rec.Body.String())
	}
	_, errObj := rateLimitMessage(t, rec)
	want := routeQuotaMessage + " [crabbro_route_quota_exhausted=smart]"
	if errObj["message"] != want {
		t.Fatalf("message = %q, want %q", errObj["message"], want)
	}
	if calls := mod.calls.Load(); calls != 0 {
		t.Fatalf("verification pass probed EligibleModels %d times, want 0", calls)
	}
}
