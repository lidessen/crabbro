package executor

import (
	"net/http/httptest"
	"strings"
	"testing"
	"uuid"

	"github.com/lidessen/crabbro/internal/gateway/codec"
	"github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/gateway/router"
	"github.com/lidessen/crabbro/internal/shared"
)

func TestCommandCodeSession(t *testing.T) {
	const header = "CommandCode-Session-Id"
	const base = "https://API.CommandCode.ai:443"
	const messages = base + "/v1/messages"
	a := candidateAttempt{sel: &router.Selection{Signals: router.Signals{SessionKey: "stable"}}, retry: &vendorRetry{}}
	session := func(url string) string {
		req := httptest.NewRequest("POST", url, nil)
		a.ensureCommandCodeSession(req)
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
		a.ensureCommandCodeSession(req)
		if values := req.Header.Values(name); len(req.Header) != 1 || len(values) != 1 || values[0] != "original" {
			t.Errorf("%s was replaced or duplicated", name)
		}
	}
	for _, key := range []string{"naïve", "bad\nkey", strings.Repeat("a", 257)} {
		a.sel.Signals.SessionKey = key
		got := session(messages)
		if !codec.ValidSessionID(got) || got != session(messages) {
			t.Error("invalid key did not produce a stable valid ID")
		}
	}
	a.sel.Signals.SessionKey = ""
	id := session(messages)
	if _, err := uuid.Parse(id); err != nil || id != session(messages) {
		t.Fatal("expected a UUID shared across retries")
	}
	a.retry = &vendorRetry{}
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
