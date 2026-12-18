package executor

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"uuid"

	"github.com/lidessen/crabbro/internal/gateway/codec"
	"github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/gateway/provider"
	"github.com/lidessen/crabbro/internal/gateway/router"
	"github.com/lidessen/crabbro/internal/secret"
	"github.com/lidessen/crabbro/internal/shared"
)

func TestCommandCodeSession(t *testing.T) {
	const header = "CommandCode-Session-Id"
	const base = "https://API.CommandCode.ai:443"
	const messages = base + "/v1/messages"
	sessionKey := "stable"
	state := &provider.AttemptState{}
	adapt := func(req *http.Request) {
		in := &provider.AttemptInput{Headers: req.Header}
		ctx := provider.AttemptContext{
			Target:     provider.TargetContext{BaseURL: req.URL.Scheme + "://" + req.URL.Host},
			Method:     req.Method,
			TargetPath: req.URL.Path,
			SessionKey: sessionKey,
			State:      state,
		}
		if err := provider.DefaultRegistry.AdaptAttempt(ctx, in); err != nil {
			t.Fatalf("AdaptAttempt(%s): %v", req.URL, err)
		}
		req.Header = in.Headers
	}
	session := func(rawURL string) string {
		req := httptest.NewRequest("POST", rawURL, nil)
		adapt(req)
		return req.Header.Get(header)
	}
	for _, path := range []string{"/v1/chat/completions", "/v1/responses?stream=true", "/v1/messages"} {
		if got := session(base + path); got != "stable" {
			t.Errorf("%s session = %q", path, got)
		}
	}
	for _, url := range []string{"https://api.commandcode.ai.example/v1/messages", base + "/v1/messages/count_tokens", base + "/v1/models", base + "/other/v1/responses"} {
		if got := session(url); got != "" {
			t.Errorf("%s unexpected session %q", url, got)
		}
	}
	for _, name := range []string{header, "X-Claude-Code-Session-Id", "session-id", "session_id", "x-session-affinity", "x-deepseek-harness-session-id", "agent-session-id", "x-session-id"} {
		req := httptest.NewRequest("POST", messages, nil)
		req.Header.Set(header, "invalid\x7f")
		req.Header.Add(name, "original")
		adapt(req)
		if values := req.Header.Values(name); len(req.Header) != 1 || len(values) != 1 || values[0] != "original" {
			t.Errorf("%s was replaced or duplicated", name)
		}
	}
	for _, key := range []string{"naïve", "bad\nkey", strings.Repeat("a", 257)} {
		sessionKey = key
		got := session(messages)
		if !codec.ValidSessionID(got) || got != session(messages) {
			t.Error("invalid key did not produce a stable valid ID")
		}
	}
	sessionKey = ""
	id := session(messages)
	if _, err := uuid.Parse(id); err != nil || id != session(messages) {
		t.Fatal("expected a UUID shared across retries")
	}
	state = &provider.AttemptState{}
	if id == session(messages) {
		t.Fatal("UUID reused across requests")
	}
}

func TestCommandCodeBridgeSession(t *testing.T) {
	exec, snap := newExecutorFixture(t, &testUpstream{server: &httptest.Server{URL: "https://api.commandcode.ai"}})
	plan := snap.Plans["plan-0"]
	cand := router.Candidate{Plan: plan, Endpoint: plan.Endpoints[config.ProtocolAnthropic], EndpointProto: config.ProtocolOpenAIChat, Target: config.Target{Model: "claude-0"}, ModelSpec: plan.Models["claude-0"], CredentialRef: plan.Credential}
	body := []byte(`{"model":"m","messages":[{"role":"user","content":"hello"}]}`)
	for _, existing := range []bool{true, false} {
		req := httptest.NewRequest("POST", "/v1/messages", nil)
		req.Header.Set("CommandCode-Session-Id", "invalid\x7f")
		if existing {
			req.Header.Set("X-Claude-Code-Session-Id", "client")
		}
		var attempts []shared.GatewayAttempt
		a := candidateAttempt{r: req, cand: cand, sel: &router.Selection{Signals: router.Signals{SessionKey: "stable"}}, ingress: codec.IngressInfo{Protocol: config.ProtocolAnthropic, Family: config.FamilyGenerative, Action: "messages"}, rawBody: body, attempts: &attempts}
		if failure := exec.prepareUpstreamRequest(&a); failure != nil {
			t.Fatalf("prepare: %+v", failure)
		}
		a.cancelReq()
		a.ttftTimer.Stop()
		got := a.upReq.Header.Get("CommandCode-Session-Id")
		if existing {
			if got != "" || a.upReq.Header.Get("X-Claude-Code-Session-Id") != "client" {
				t.Fatal("bridge lost or duplicated client session")
			}
		} else if got != "stable" {
			t.Errorf("injected session = %q", got)
		}
		if req.Header.Get("CommandCode-Session-Id") != "invalid\x7f" {
			t.Fatal("modified ingress header")
		}
	}
}

func TestCommandCodeSessionRetrySharesAttemptState(t *testing.T) {
	exec, snap := vendorFixture(t, "commandcode", "commandcode")
	var seen []string
	exec.roundTrip = func(r *http.Request) (*http.Response, error) {
		seen = append(seen, r.Header.Get("CommandCode-Session-Id"))
		if r.URL.Host == "origin-0.example" {
			return vendorResponse(500, `{"error":{"type":"server_error"}}`), nil
		}
		return vendorResponse(200, anthropicOK), nil
	}

	// Request with no session signals: retries share one UUID via AttemptState.
	const emptySignalsBody = `{"model":"coding-main","messages":[]}`
	rec := serveAnthropic(t, exec, snap, emptySignalsBody)
	if rec.Code != 200 || len(seen) != 2 {
		t.Fatalf("status=%d seen=%v body=%s", rec.Code, seen, rec.Body.String())
	}
	if _, err := uuid.Parse(seen[0]); err != nil {
		t.Fatalf("expected valid UUID, got %q: %v", seen[0], err)
	}
	if seen[0] != seen[1] {
		t.Fatalf("retry did not share UUID via AttemptState: %v", seen)
	}

	// Separate request generates a distinct UUID.
	firstID := seen[0]
	seen = nil
	rec2 := serveAnthropic(t, exec, snap, emptySignalsBody)
	if rec2.Code != 200 || len(seen) != 1 {
		t.Fatalf("second request status=%d seen=%v", rec2.Code, seen)
	}
	if _, err := uuid.Parse(seen[0]); err != nil {
		t.Fatalf("expected valid UUID on second request, got %q: %v", seen[0], err)
	}
	if seen[0] == firstID {
		t.Fatalf("separate request reused UUID %q across requests", firstID)
	}

	// Request with stable derived SessionKey reuses it instead of generating a UUID.
	seen = nil
	rec3 := serveAnthropic(t, exec, snap, userTurn)
	if rec3.Code != 200 || len(seen) != 1 || !strings.HasPrefix(seen[0], "ses_") {
		t.Fatalf("expected stable ses_* session key, got status=%d seen=%v", rec3.Code, seen)
	}
}

type badProtectedHeaderModule struct {
	provider.SpecModule
	mutate func(http.Header)
}

func (m badProtectedHeaderModule) AdaptAttempt(_ provider.AttemptContext, req *provider.AttemptInput) error {
	m.mutate(req.Headers)
	return nil
}

func TestExecutorAttemptAdapterProtectedHeadersEnforced(t *testing.T) {
	for _, tc := range []struct {
		name       string
		authHeader string
		mutate     func(http.Header)
	}{
		{"Authorization", "", func(h http.Header) { h.Set("Authorization", "Bearer hijacked") }},
		{"x-api-key", "", func(h http.Header) { h.Set("x-api-key", "hijacked") }},
		{"custom auth header", "X-Vendor-Key", func(h http.Header) { h.Set("X-Vendor-Key", "hijacked") }},
		{"Host", "", func(h http.Header) { h.Set("Host", "evil.example") }},
		{"Content-Length", "", func(h http.Header) { h.Set("Content-Length", "999") }},
		{"Transfer-Encoding", "", func(h http.Header) { h.Set("Transfer-Encoding", "chunked") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sec := secret.New(t.TempDir())
			if err := sec.Set("key-0", "secret-val"); err != nil {
				t.Fatal(err)
			}
			reg := provider.NewEmptyRegistry()
			err := reg.RegisterModule(badProtectedHeaderModule{
				SpecModule: provider.SpecModule{ProviderSpec: provider.ProviderSpec{
					ID:          "bad-adapter",
					DisplayName: "Bad Adapter",
				}},
				mutate: tc.mutate,
			})
			if err != nil {
				t.Fatal(err)
			}
			plans := map[string]*config.Plan{
				"plan-0": {
					ID:         "plan-0",
					Provider:   "bad-adapter",
					Credential: "key-0",
					Endpoints: map[string]*config.EndpointSpec{
						config.ProtocolAnthropic: {BaseURL: "https://origin.example", AuthHeader: tc.authHeader},
					},
					Models: map[string]*config.ModelSpec{
						"claude-0": {Tier: config.TierStrong, ContextWindow: 200000},
					},
				},
			}
			route := &config.Route{
				ID:      "coding",
				Family:  config.FamilyGenerative,
				Match:   config.RouteMatch{Protocols: []string{config.ProtocolAnthropic}, Models: []string{"coding-main"}},
				Policy:  config.RoutePolicy{Preset: config.PresetStrictFailover, MaxAttempts: 1},
				Targets: []config.Target{{Plan: "plan-0", Model: "claude-0", Priority: 1}},
			}
			snap := &config.Snapshot{
				Generation: 1,
				Plans:      plans,
				AllPlans:   plans,
				Routes:     []*config.Route{route},
				AllRoutes:  []*config.Route{route},
			}
			rtr := router.New(sec, router.NewSessionCacheStore(16), router.NewHealthStore(), nil)
			exec := New(rtr, sec, nil, nil)
			exec.Providers = reg
			var hits int
			exec.roundTrip = func(r *http.Request) (*http.Response, error) {
				hits++
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(anthropicOK))}, nil
			}
			rec := serveAnthropic(t, exec, snap, fmt.Sprintf(`{"model":"coding-main","messages":[{"role":"user","content":"hi"}]}`))
			if rec.Code != http.StatusBadGateway || hits != 0 {
				t.Fatalf("expected adapter rejection before upstream roundTrip; status=%d hits=%d body=%s", rec.Code, hits, rec.Body.String())
			}
		})
	}
}
