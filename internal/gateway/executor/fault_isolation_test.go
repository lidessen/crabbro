package executor

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/gateway/ledger"
	"github.com/lidessen/crabbro/internal/gateway/router"
)

func TestModelScopedFaultIsolationOnMultiModelPlan(t *testing.T) {
	cases := []struct {
		name        string
		status      int
		body        string
		wantScope   string
		siblingPass bool
	}{
		{
			name:        "404 cools only failing model",
			status:      http.StatusNotFound,
			body:        `{"error":{"message":"model not found"}}`,
			wantScope:   "model",
			siblingPass: true,
		},
		{
			name:        "502 cools only failing model",
			status:      http.StatusBadGateway,
			body:        `{"error":{"message":"bad gateway"}}`,
			wantScope:   "model",
			siblingPass: true,
		},
		{
			name:        "503 cools only failing model",
			status:      http.StatusServiceUnavailable,
			body:        `{"error":{"message":"service unavailable"}}`,
			wantScope:   "model",
			siblingPass: true,
		},
		{
			name:        "429 rate limit cools only failing model",
			status:      http.StatusTooManyRequests,
			body:        `{"error":{"message":"rate limit exceeded"}}`,
			wantScope:   "key_model",
			siblingPass: true,
		},
		{
			name:        "401 escalates to key cooldown and blocks sibling",
			status:      http.StatusUnauthorized,
			body:        `{"error":{"message":"invalid api key"}}`,
			wantScope:   "key",
			siblingPass: false,
		},
		{
			name:        "403 escalates to key cooldown and blocks sibling",
			status:      http.StatusForbidden,
			body:        `{"error":{"message":"forbidden"}}`,
			wantScope:   "key",
			siblingPass: false,
		},
		{
			name:        "402 escalates to key quota block and blocks sibling",
			status:      http.StatusPaymentRequired,
			body:        `{"error":{"message":"payment required"}}`,
			wantScope:   "quota",
			siblingPass: false,
		},
		{
			name:        "429 insufficient_quota escalates to key quota block and blocks sibling",
			status:      http.StatusTooManyRequests,
			body:        `{"error":{"message":"insufficient_quota"}}`,
			wantScope:   "quota",
			siblingPass: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fc := ClassifyHTTPFailure(tc.status, []byte(tc.body), nil, "plan-0", nil)
			if fc.CooldownScope != tc.wantScope {
				t.Fatalf("CooldownScope = %q, want %q (%+v)", fc.CooldownScope, tc.wantScope, fc)
			}

			e, snap := vendorFixture(t, "fixture", "fixture")
			plan := snap.Plans["plan-0"]
			plan.Models["sibling"] = plan.Models["claude-0"]
			route := snap.Routes[0]
			route.Targets = []config.Target{
				{Plan: "plan-0", Model: "claude-0", EndpointProtocol: config.ProtocolAnthropic, Priority: 1},
				{Plan: "plan-0", Model: "sibling", EndpointProtocol: config.ProtocolAnthropic, Priority: 2},
			}
			// Add a separate direct-friendly sibling route so we can probe sibling independently.
			siblingRoute := &config.Route{
				ID:      "sibling-only",
				Family:  config.FamilyGenerative,
				Match:   config.RouteMatch{Models: []string{"sibling-only"}},
				Policy:  config.RoutePolicy{Preset: config.PresetStrictFailover, MaxAttempts: 1},
				Targets: []config.Target{{Plan: "plan-0", Model: "sibling", EndpointProtocol: config.ProtocolAnthropic, Priority: 1}},
			}
			snap.Routes = append(snap.Routes, siblingRoute)

			var hits []string
			e.roundTrip = func(r *http.Request) (*http.Response, error) {
				var reqBody struct{ Model string }
				if err := json.NewDecoder(r.Body).Decode(&reqBody); err != nil {
					return nil, err
				}
				hits = append(hits, reqBody.Model)
				if reqBody.Model == "claude-0" {
					return vendorResponse(tc.status, tc.body), nil
				}
				return vendorResponse(http.StatusOK, anthropicOK), nil
			}

			rec := serveAnthropicAs(t, e, snap, "coding-main", userTurn)
			if tc.siblingPass {
				if rec.Code != http.StatusOK || !slices.Equal(hits, []string{"claude-0", "sibling"}) {
					t.Fatalf("expected failover to healthy sibling on same plan; status=%d hits=%v body=%s", rec.Code, hits, rec.Body.String())
				}
				if cooling, _, _ := e.Router.Health.IsPlanCooling("plan-0", time.Now().UTC()); cooling {
					t.Fatal("model-scoped failure must not cool whole plan")
				}
				if hs := e.Router.Health.Snapshot("plan-0", time.Now().UTC()); !hs.Healthy {
					t.Fatalf("plan snapshot should stay healthy: %+v", hs)
				}
				// Subsequent request directly targeting sibling still succeeds.
				hits = nil
				rec2 := serveAnthropicAs(t, e, snap, "sibling-only", userTurn)
				if rec2.Code != http.StatusOK || !slices.Equal(hits, []string{"sibling"}) {
					t.Fatalf("sibling route failed: status=%d hits=%v body=%s", rec2.Code, hits, rec2.Body.String())
				}
			} else {
				if rec.Code == http.StatusOK || !slices.Equal(hits, []string{"claude-0"}) {
					t.Fatalf("expected key/quota failure to block sibling; status=%d hits=%v body=%s", rec.Code, hits, rec.Body.String())
				}
				hits = nil
				rec2 := serveAnthropicAs(t, e, snap, "sibling-only", userTurn)
				if rec2.Code == http.StatusOK || len(hits) != 0 {
					t.Fatalf("sibling route should be blocked after %s: status=%d hits=%v", tc.wantScope, rec2.Code, hits)
				}
			}
		})
	}
}

func TestQuotaCoolingRoutingRejectionMapsToProtocol429(t *testing.T) {
	cases := []struct {
		name     string
		protocol string
		path     string
		body     string
	}{
		{
			name: "anthropic messages", protocol: config.ProtocolAnthropic, path: "/v1/messages",
			body: `{"model":"coding-main","max_tokens":64,"messages":[{"role":"user","content":"hi"}]}`,
		},
		{
			name: "anthropic count_tokens", protocol: config.ProtocolAnthropic, path: "/v1/messages/count_tokens",
			body: `{"model":"coding-main","messages":[{"role":"user","content":"hi"}]}`,
		},
		{
			name: "openai chat", protocol: config.ProtocolOpenAIChat, path: "/v1/chat/completions",
			body: `{"model":"coding-main","messages":[{"role":"user","content":"hi"}]}`,
		},
		{
			name: "openai responses", protocol: config.ProtocolOpenAIResponses, path: "/v1/responses",
			body: `{"model":"coding-main","input":"hi"}`,
		},
		{
			name: "gemini generate", protocol: config.ProtocolGemini, path: "/v1beta/models/coding-main:generateContent",
			body: `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`,
		},
		{
			name: "gemini stream", protocol: config.ProtocolGemini, path: "/v1beta/models/coding-main:streamGenerateContent?alt=sse",
			body: `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`,
		},
		{
			name: "openai decisions", protocol: config.ProtocolOpenAIDecisions, path: "/v1/decisions",
			body: `{"model":"coding-main","input":"hi","questions":[{"type":"predicate","name":"ok","instructions":"ok?"}]}`,
		},
		{
			name: "gemini decisions", protocol: config.ProtocolGeminiDecisions, path: "/v1beta/decisions",
			body: `{"model":"coding-main","input":"hi","questions":{"ok":{"type":"noul","instructions":"ok?"}}}`,
		},
		{
			name: "typesafe jev", protocol: config.ProtocolTypeSafeJev, path: "/v1/systemone",
			body: `{"model":"coding-main","state":"hi","questions":{"ok":{"type":"noul","instructions":"ok?"}}}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			exec, snap := newContextWindowFixture(t, tc.protocol)
			exec.Ledger = openTestLedger(t)
			now := time.Now().UTC()
			exec.Router.Now = func() time.Time { return now }
			exec.Router.Health.EnterKeyModelCooldown("p", "key", "m", "rate limited (429)", 45*time.Second, now)

			rec := serveGatewayRequest(t, exec, snap, tc.path, tc.body)
			if rec.Code != http.StatusTooManyRequests {
				t.Fatalf("status = %d, want 429; body=%s", rec.Code, rec.Body.String())
			}
			if got := rec.Header().Get("Retry-After"); got != "45" {
				t.Fatalf("Retry-After = %q, want 45", got)
			}
			var payload map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
				t.Fatalf("invalid JSON %s: %v", rec.Body.String(), err)
			}
			errObj, _ := payload["error"].(map[string]any)
			if errObj == nil {
				t.Fatalf("missing error object: %s", rec.Body.String())
			}
			switch tc.protocol {
			case config.ProtocolAnthropic:
				if payload["type"] != "error" || errObj["type"] != "rate_limit_error" {
					t.Fatalf("unexpected Anthropic 429 shape: %s", rec.Body.String())
				}
			case config.ProtocolGemini, config.ProtocolGeminiDecisions:
				if errObj["status"] != "RESOURCE_EXHAUSTED" || errObj["code"] != float64(http.StatusTooManyRequests) {
					t.Fatalf("unexpected Gemini 429 shape: %s", rec.Body.String())
				}
			default:
				if errObj["type"] != "rate_limit_error" || errObj["code"] != "rate_limit_exceeded" {
					t.Fatalf("unexpected OpenAI-style 429 shape: %s", rec.Body.String())
				}
			}

			rows := readUsageLedgerRows(t, exec.Ledger)
			if len(rows) != 1 || rows[0].planID != ledger.RouterPlanID || rows[0].status != http.StatusTooManyRequests || rows[0].errorKind != ErrKindRateLimit {
				t.Fatalf("unexpected ledger rows: %+v", rows)
			}
		})
	}
}

func TestRouterStageRejectionsRecordedInUsageLedger(t *testing.T) {
	started := time.Now().UTC().Add(-time.Second)

	t.Run("400 contextWindow rejection recorded without inflating plan quota", func(t *testing.T) {
		exec, snap := newContextWindowFixture(t, config.ProtocolAnthropic)
		exec.Ledger = openTestLedger(t)
		body := `{"model":"coding-main","max_tokens":64,"messages":[{"role":"user","content":"` + longString(1200) + `"}]}`
		rec := serveGatewayRequest(t, exec, snap, "/v1/messages", body)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400", rec.Code)
		}
		rows := readUsageLedgerRows(t, exec.Ledger)
		if len(rows) != 1 || rows[0].planID != ledger.RouterPlanID || rows[0].model != "coding-main" || rows[0].status != http.StatusBadRequest || rows[0].errorKind != ErrKindContextOverflow {
			t.Fatalf("unexpected ledger rows: %+v", rows)
		}
		reqs, _, err := exec.Ledger.WindowTotals("p", started)
		if err != nil || reqs != 0 {
			t.Fatalf("WindowTotals(realPlan) = %d err=%v, want 0", reqs, err)
		}
		agg, err := exec.Ledger.Aggregate("test", started, time.Now().UTC().Add(time.Second), "")
		if err != nil || agg.Totals.Requests != 1 || agg.Totals.Errors != 1 {
			t.Fatalf("Aggregate totals = %+v err=%v", agg.Totals, err)
		}
	})

	t.Run("429 quota exhausted recorded", func(t *testing.T) {
		exec, snap := newContextWindowFixture(t, config.ProtocolAnthropic)
		exec.Ledger = openTestLedger(t)
		exec.Router.Health.BlockExhaustedQuota("p", "key", "quota exhausted")
		body := `{"model":"coding-main","max_tokens":64,"messages":[{"role":"user","content":"hi"}]}`
		rec := serveGatewayRequest(t, exec, snap, "/v1/messages", body)
		if rec.Code != http.StatusTooManyRequests {
			t.Fatalf("status = %d, want 429", rec.Code)
		}
		if rec.Header().Get("Retry-After") != "" {
			t.Fatalf("unexpected Retry-After without reset time: %q", rec.Header().Get("Retry-After"))
		}
		rows := readUsageLedgerRows(t, exec.Ledger)
		if len(rows) != 1 || rows[0].planID != ledger.RouterPlanID || rows[0].status != http.StatusTooManyRequests || rows[0].errorKind != ErrKindQuotaExhausted {
			t.Fatalf("unexpected ledger rows: %+v", rows)
		}
	})

	t.Run("502 disabled route rejection recorded", func(t *testing.T) {
		exec, snap := newContextWindowFixture(t, config.ProtocolAnthropic)
		exec.Ledger = openTestLedger(t)
		disabled := false
		snap.Routes[0].Targets[0].Enabled = &disabled
		body := `{"model":"coding-main","max_tokens":64,"messages":[{"role":"user","content":"hi"}]}`
		rec := serveGatewayRequest(t, exec, snap, "/v1/messages", body)
		if rec.Code != http.StatusBadGateway {
			t.Fatalf("status = %d, want 502", rec.Code)
		}
		rows := readUsageLedgerRows(t, exec.Ledger)
		if len(rows) != 1 || rows[0].planID != ledger.RouterPlanID || rows[0].status != http.StatusBadGateway || rows[0].errorKind != "gateway_routing_error" {
			t.Fatalf("unexpected ledger rows: %+v", rows)
		}
	})
}

func TestSessionTelemetryCalibrationEndToEnd(t *testing.T) {
	exec, snap := newContextWindowFixture(t, config.ProtocolAnthropic)
	snap.Plans["p"].Models["m"].ContextWindow = 2000

	// Turn 1: raw byte estimate (~2200 tokens for ~7700 bytes), but real upstream
	// input + cache tokens = 1500. Wait: first turn must pass contextWindow, so
	// set contextWindow=2000 and make Turn 1 ~1900 est -> real=1400, then Turn 2 ~2100 est!
	turn1Body := `{"model":"coding-main","max_tokens":64,"messages":[{"role":"user","content":"` + strings.Repeat("a", 6500) + `"}]}`
	turn2Body := `{"model":"coding-main","max_tokens":64,"messages":[{"role":"user","content":"` + strings.Repeat("a", 7200) + `"}]}`

	hits := 0
	exec.roundTrip = func(r *http.Request) (*http.Response, error) {
		hits++
		return vendorResponse(http.StatusOK, `{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":1000,"cache_read_input_tokens":300,"cache_creation_input_tokens":100,"output_tokens":10}}`), nil
	}

	// Verify Turn 2 fails WITHOUT Turn 1 session telemetry.
	recNoCal := serveGatewayRequest(t, exec, snap, "/v1/messages", turn2Body)
	if recNoCal.Code != http.StatusBadRequest || hits != 0 {
		t.Fatalf("turn2 without telemetry: status=%d hits=%d body=%s", recNoCal.Code, hits, recNoCal.Body.String())
	}

	// Turn 1 succeeds and records real input+cache (1400) + est (~1875).
	rec1 := serveGatewayRequest(t, exec, snap, "/v1/messages", turn1Body)
	if rec1.Code != http.StatusOK || hits != 1 {
		t.Fatalf("turn1: status=%d hits=%d body=%s", rec1.Code, hits, rec1.Body.String())
	}

	// Turn 2 has same session key, raw est ~2075 (>2000), calibrated = 1400 + ~200 = ~1600 (<2000) -> PASSES!
	rec2 := serveGatewayRequest(t, exec, snap, "/v1/messages", turn2Body)
	if rec2.Code != http.StatusOK || hits != 2 {
		t.Fatalf("turn2 with telemetry: status=%d hits=%d body=%s", rec2.Code, hits, rec2.Body.String())
	}

	// Sanity check stored SessionCacheEntry values.
	sig := router.ExtractSignals("", config.ProtocolAnthropic, config.FamilyGenerative, "coding-main", "", []byte(turn1Body))
	entry, ok := exec.Router.Sessions.Get(sig.CacheSessionKey())
	if !ok || entry.LastInputTokens != 1400 || entry.LastEstimatedTokens <= entry.LastInputTokens {
		t.Fatalf("unexpected SessionCacheEntry: ok=%v entry=%+v", ok, entry)
	}
}
