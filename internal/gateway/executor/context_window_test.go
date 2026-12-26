package executor

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/lidessen/crabbro/internal/gateway/codec"
	"github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/gateway/router"
	"github.com/lidessen/crabbro/internal/secret"
)

func newContextWindowFixture(t *testing.T, proto string) (*Executor, *config.Snapshot) {
	t.Helper()
	sec := secret.New(t.TempDir())
	if err := sec.Set("key", "secret"); err != nil {
		t.Fatal(err)
	}
	plan := &config.Plan{
		ID:         "p",
		Credential: "key",
		Endpoints: map[string]*config.EndpointSpec{
			proto: {BaseURL: "http://127.0.0.1:1"},
		},
		Models: map[string]*config.ModelSpec{
			"m": {
				Tier:          config.TierStrong,
				ContextWindow: 1024,
				Capabilities: config.Capabilities{
					Tools:            true,
					Vision:           true,
					Thinking:         true,
					StructuredOutput: true,
				},
			},
		},
	}
	route := &config.Route{
		ID:     "route",
		Family: config.ProtocolFamily(proto),
		Match:  config.RouteMatch{Protocols: []string{proto}, Models: []string{"coding-main"}},
		Policy: config.RoutePolicy{Preset: config.PresetStrictFailover},
		Targets: []config.Target{{
			Plan: "p", Model: "m", EndpointProtocol: proto, Priority: 10,
		}},
	}
	snap := &config.Snapshot{
		Generation: 1,
		Plans:      map[string]*config.Plan{"p": plan},
		AllPlans:   map[string]*config.Plan{"p": plan},
		Routes:     []*config.Route{route},
		AllRoutes:  []*config.Route{route},
	}
	rtr := router.New(sec, router.NewSessionCacheStore(16), router.NewHealthStore(), nil)
	exec := New(rtr, sec, nil, nil)
	exec.Bridge = codec.NewBridge()
	return exec, snap
}

func longString(n int) string {
	return strings.Repeat("token ", n)
}

func serveGatewayRequest(t *testing.T, exec *Executor, snap *config.Snapshot, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	ingress, err := codec.ParseIngress(req, []byte(body))
	if err != nil {
		t.Fatalf("ParseIngress(%s): %v", path, err)
	}
	rec := httptest.NewRecorder()
	exec.ServeHTTP(rec, req, snap, ingress, []byte(body))
	return rec
}

func TestContextWindowRoutingRejectionMapsToProtocol400(t *testing.T) {
	long := longString(1200)
	cases := []struct {
		name     string
		protocol string
		path     string
		body     string
	}{
		{
			name: "anthropic messages", protocol: config.ProtocolAnthropic, path: "/v1/messages",
			body: `{"model":"coding-main","max_tokens":64,"messages":[{"role":"user","content":"` + long + `"}]}`,
		},
		{
			name: "anthropic count_tokens", protocol: config.ProtocolAnthropic, path: "/v1/messages/count_tokens",
			body: `{"model":"coding-main","messages":[{"role":"user","content":"` + long + `"}]}`,
		},
		{
			name: "openai chat", protocol: config.ProtocolOpenAIChat, path: "/v1/chat/completions",
			body: `{"model":"coding-main","messages":[{"role":"user","content":"` + long + `"}]}`,
		},
		{
			name: "openai responses", protocol: config.ProtocolOpenAIResponses, path: "/v1/responses",
			body: `{"model":"coding-main","input":"` + long + `"}`,
		},
		{
			name: "gemini generate", protocol: config.ProtocolGemini, path: "/v1beta/models/coding-main:generateContent",
			body: `{"contents":[{"role":"user","parts":[{"text":"` + long + `"}]}]}`,
		},
		{
			name: "gemini stream", protocol: config.ProtocolGemini, path: "/v1beta/models/coding-main:streamGenerateContent?alt=sse",
			body: `{"contents":[{"role":"user","parts":[{"text":"` + long + `"}]}]}`,
		},
		{
			name: "openai decisions", protocol: config.ProtocolOpenAIDecisions, path: "/v1/decisions",
			body: `{"model":"coding-main","input":"` + long + `","questions":[{"type":"predicate","name":"ok","instructions":"ok?"}]}`,
		},
		{
			name: "gemini decisions", protocol: config.ProtocolGeminiDecisions, path: "/v1beta/decisions",
			body: `{"model":"coding-main","input":"` + long + `","questions":{"ok":{"type":"noul","instructions":"ok?"}}}`,
		},
		{
			name: "typesafe jev", protocol: config.ProtocolTypeSafeJev, path: "/v1/systemone",
			body: `{"model":"coding-main","state":"` + long + `","questions":{"ok":{"type":"noul","instructions":"ok?"}}}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			exec, snap := newContextWindowFixture(t, tc.protocol)
			rec := serveGatewayRequest(t, exec, snap, tc.path, tc.body)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400; body=%s", rec.Code, rec.Body.String())
			}
			if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "application/json") {
				t.Fatalf("Content-Type = %q", ct)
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
				if payload["type"] != "error" || errObj["type"] != "invalid_request_error" {
					t.Fatalf("unexpected Anthropic error shape: %s", rec.Body.String())
				}
				msg, _ := errObj["message"].(string)
				if !strings.Contains(msg, "prompt is too long") || !strings.Contains(msg, "1024") || !strings.Contains(msg, "estimated") {
					t.Fatalf("Anthropic context message = %q", msg)
				}
			case config.ProtocolGemini, config.ProtocolGeminiDecisions:
				if errObj["status"] != "INVALID_ARGUMENT" || errObj["code"] != float64(http.StatusBadRequest) {
					t.Fatalf("unexpected Gemini error shape: %s", rec.Body.String())
				}
				msg, _ := errObj["message"].(string)
				if !strings.Contains(msg, "1024") || !strings.Contains(msg, "maximum context length") {
					t.Fatalf("Gemini context message = %q", msg)
				}
			default:
				if errObj["type"] != "invalid_request_error" || errObj["code"] != "context_length_exceeded" {
					t.Fatalf("unexpected OpenAI-style error shape: %s", rec.Body.String())
				}
				msg, _ := errObj["message"].(string)
				if !strings.Contains(msg, "1024") || !strings.Contains(msg, "maximum context length") {
					t.Fatalf("OpenAI-style context message = %q", msg)
				}
			}
		})
	}
}

func TestContextWindowClassificationDoesNotChangeUnavailableRouting(t *testing.T) {
	long := longString(1200)
	body := `{"model":"coding-main","max_tokens":64,"messages":[{"role":"user","content":"` + long + `"}]}`
	cases := []struct {
		name  string
		setup func(exec *Executor, snap *config.Snapshot)
	}{
		{
			name: "target disabled",
			setup: func(exec *Executor, snap *config.Snapshot) {
				disabled := false
				snap.Routes[0].Targets[0].Enabled = &disabled
			},
		},
		{
			name: "plan cooldown",
			setup: func(exec *Executor, snap *config.Snapshot) {
				exec.Router.Health.EnterPlanCooldown("p", "plan", "rate limited (429)", time.Minute, time.Now().UTC())
			},
		},
		{
			name: "quota exhausted",
			setup: func(exec *Executor, snap *config.Snapshot) {
				exec.Router.Health.BlockExhaustedQuota("p", "key", "quota exhausted")
			},
		},
		{
			name: "capability mismatch",
			setup: func(exec *Executor, snap *config.Snapshot) {
				snap.Plans["p"].Models["m"].Capabilities.Tools = false
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			exec, snap := newContextWindowFixture(t, config.ProtocolAnthropic)
			tc.setup(exec, snap)
			reqBody := body
			if tc.name == "capability mismatch" {
				reqBody = `{"model":"coding-main","max_tokens":64,"tools":[{"name":"t","input_schema":{"type":"object"}}],"messages":[{"role":"user","content":"` + long + `"}]}`
			}
			rec := serveGatewayRequest(t, exec, snap, "/v1/messages", reqBody)
			if rec.Code == http.StatusBadRequest || !strings.Contains(rec.Body.String(), "gateway_routing_error") {
				t.Fatalf("status = %d body=%s, want original 502 routing error", rec.Code, rec.Body.String())
			}
			if rec.Code != http.StatusBadGateway {
				t.Fatalf("status = %d, want 502", rec.Code)
			}
			if strings.Contains(rec.Body.String(), "prompt is too long") {
				t.Fatalf("unexpected contextWindow error: %s", rec.Body.String())
			}
		})
	}
}

func TestContextWindowMixedUnavailableAndExceededReturns400(t *testing.T) {
	exec, snap := newContextWindowFixture(t, config.ProtocolAnthropic)
	// Add an unavailable sibling target alongside the context-exceeding target.
	plan2 := &config.Plan{
		ID: "p2", Credential: "key",
		Endpoints: map[string]*config.EndpointSpec{config.ProtocolAnthropic: {BaseURL: "http://127.0.0.1:2"}},
		Models:    map[string]*config.ModelSpec{"m2": {Tier: config.TierStrong, ContextWindow: 200000, Capabilities: config.Capabilities{Tools: true}}},
	}
	snap.Plans["p2"] = plan2
	snap.AllPlans["p2"] = plan2
	snap.Routes[0].Targets = append(snap.Routes[0].Targets, config.Target{Plan: "p2", Model: "m2", EndpointProtocol: config.ProtocolAnthropic, Priority: 20})
	exec.Router.Health.EnterPlanCooldown("p2", "plan", "rate limited (429)", time.Minute, time.Now().UTC())
	body := `{"model":"coding-main","max_tokens":64,"messages":[{"role":"user","content":"` + longString(1200) + `"}]}`
	rec := serveGatewayRequest(t, exec, snap, "/v1/messages", body)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "prompt is too long") {
		t.Fatalf("expected contextWindow error, got %s", rec.Body.String())
	}
}
