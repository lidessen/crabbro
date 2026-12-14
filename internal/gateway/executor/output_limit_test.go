package executor

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lidessen/crabbro/internal/gateway/codec"
	"github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/gateway/router"
	"github.com/lidessen/crabbro/internal/shared"
)

func TestClampOutputTokens(t *testing.T) {
	for _, tc := range []struct {
		name, proto, body, want string
		limit                   int
	}{
		{"chat aliases", config.ProtocolOpenAIChat, `{"max_tokens":1000000,"max_completion_tokens":1000000}`, `{"max_completion_tokens":512,"max_tokens":512}`, 512},
		{"responses", config.ProtocolOpenAIResponses, `{"max_output_tokens":1000000}`, `{"max_output_tokens":1}`, 1},
		{"fallback", config.ProtocolAnthropic, `{"max_tokens":1000000}`, `{"max_tokens":131072}`, 0},
		{"larger configured", config.ProtocolOpenAIChat, `{"max_tokens":1000000}`, `{"max_tokens":200000}`, 200000},
		{"gemini", config.ProtocolGemini, `{"generationConfig":{"maxOutputTokens":1000000,"temperature":0.5},"vendor":9007199254740993}`, `{"generationConfig":{"maxOutputTokens":1024,"temperature":0.5},"vendor":9007199254740993}`, 1024},
		{"in range", config.ProtocolOpenAIChat, `{ "max_tokens":128, "max_completion_tokens":256 }`, "", 256},
		{"invalid", config.ProtocolOpenAIChat, `{"max_tokens":0,"max_completion_tokens":-1}`, "", 256},
		{"omitted messages", config.ProtocolAnthropic, `{"messages":[]}`, "", 512},
		{"omitted responses", config.ProtocolOpenAIResponses, `{"input":"hello"}`, "", 512},
		{"omitted chat", config.ProtocolOpenAIChat, `{"messages":[]}`, "", 512},
		{"omitted gemini", config.ProtocolGemini, `{"generationConfig":{"temperature":1}}`, "", 512},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := clampOutputTokens([]byte(tc.body), tc.proto, tc.limit)
			if tc.want == "" {
				tc.want = tc.body
			}
			if err != nil || string(got) != tc.want {
				t.Fatalf("got %s, err %v, want %s", got, err, tc.want)
			}
		})
	}
}

func TestUpstreamOutputLimitPerAttempt(t *testing.T) {
	up := &testUpstream{server: &httptest.Server{URL: "https://example.test"}}
	exec, snap := newExecutorFixture(t, up)
	plan := snap.Plans["plan-0"]
	const body = `{"model":"m","messages":[{"role":"user","content":"hi"}],"max_tokens":1000000}`
	for _, tc := range []struct {
		proto, key string
		limit      int
	}{
		{config.ProtocolAnthropic, "max_tokens", 1024},
		{config.ProtocolOpenAIChat, "max_completion_tokens", 2048},
		{config.ProtocolOpenAIResponses, "max_output_tokens", 4096},
		{config.ProtocolGemini, "maxOutputTokens", 8192},
	} {
		t.Run(tc.proto, func(t *testing.T) {
			model := &config.ModelSpec{MaxOutputTokens: tc.limit}
			if tc.proto == config.ProtocolOpenAIChat {
				model.RequestTransform.RenameBodyFields = map[string]string{"max_tokens": "max_completion_tokens"}
				model.RequestTransform.SetBodyFields = map[string]any{"max_completion_tokens": 1000000}
			}
			cand := router.Candidate{Plan: plan, Endpoint: plan.Endpoints[config.ProtocolAnthropic], EndpointProto: tc.proto, Target: config.Target{Model: "m"}, ModelSpec: model, CredentialRef: plan.Credential}
			a := &candidateAttempt{
				r: httptest.NewRequest("POST", "/v1/messages", strings.NewReader(body)), cand: cand,
				ingress: codec.IngressInfo{Protocol: config.ProtocolAnthropic, Family: config.FamilyGenerative, Action: "messages"},
				rawBody: []byte(body), attempts: &[]shared.GatewayAttempt{},
			}
			if failure := exec.prepareUpstreamRequest(a); failure != nil {
				t.Fatalf("prepare: %+v", failure)
			}
			defer a.cancelReq()
			defer a.ttftTimer.Stop()
			wire, err := io.ReadAll(a.upReq.Body)
			if err != nil || !bytes.Equal(wire, a.upBody) || int64(len(wire)) != a.upReq.ContentLength || string(a.rawBody) != body {
				t.Fatalf("inconsistent request body or length: %v", err)
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(wire, &fields); err != nil {
				t.Fatal(err)
			}
			if tc.proto == config.ProtocolGemini {
				if err := json.Unmarshal(fields["generationConfig"], &fields); err != nil {
					t.Fatal(err)
				}
			}
			var got int
			if json.Unmarshal(fields[tc.key], &got) != nil || got != tc.limit {
				t.Fatalf("want %s=%d in %s", tc.key, tc.limit, wire)
			}
		})
	}
}
