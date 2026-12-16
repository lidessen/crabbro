package codec

import (
	"encoding/json"
	"testing"

	"github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/gateway/ir"
)

func TestAnthropicEffortTranslation(t *testing.T) {
	br := NewBridge()
	ingress := IngressInfo{Protocol: config.ProtocolAnthropic, Family: config.FamilyGenerative}
	for _, tc := range []struct{ name, fields, want string }{
		{"low", `"output_config":{"effort":"low"}`, "low"},
		{"medium", `"output_config":{"effort":"medium"}`, "medium"},
		{"high", `"output_config":{"effort":"high"}`, "high"},
		{"xhigh", `"output_config":{"effort":" XHIGH "}`, "high"},
		{"max", `"output_config":{"effort":"max"}`, "high"},
		{"blank", `"output_config":{"effort":" "}`, ""},
		{"adaptive", `"thinking":{"type":"adaptive"}`, "medium"},
		{"adaptive explicit", `"thinking":{"type":"adaptive"},"output_config":{"effort":" Low "}`, "low"},
		{"small", `"thinking":{"type":"enabled","budget_tokens":4096}`, "low"},
		{"medium budget", `"thinking":{"type":"enabled","budget_tokens":4097}`, "medium"},
		{"medium limit", `"thinking":{"type":"enabled","budget_tokens":16384}`, "medium"},
		{"large", `"thinking":{"type":"enabled","budget_tokens":16385}`, "high"},
		{"explicit wins", `"thinking":{"type":"enabled","budget_tokens":32768},"output_config":{"effort":"low"}`, "low"},
		{"no budget", `"thinking":{"type":"enabled"}`, ""},
		{"disabled", `"thinking":{"type":"disabled"},"output_config":{"effort":"max"}`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := []byte(`{"model":"claude","messages":[{"role":"user","content":"hello"}],` + tc.fields + `}`)
			for _, target := range []string{config.ProtocolOpenAIChat, config.ProtocolOpenAIResponses} {
				wire, _, err := br.BuildUpstreamBody(testCand(target, "model"), ingress, body)
				if err != nil {
					t.Fatal(err)
				}
				checkOpenAIEffort(t, wire, target, tc.want)
			}
		})
	}
}

func checkOpenAIEffort(t *testing.T, wire []byte, target, want string) {
	t.Helper()
	var payload map[string]any
	if err := json.Unmarshal(wire, &payload); err != nil {
		t.Fatal(err)
	}
	got, present := payload["reasoning_effort"]
	if target == config.ProtocolOpenAIResponses {
		obj, ok := payload["reasoning"]
		present = ok
		reasoning, _ := obj.(map[string]any)
		got = reasoning["effort"]
	}
	if present != (want != "") || (present && got != want) {
		t.Errorf("%s: got effort %v (present %v), want %q", target, got, present, want)
	}
}

func TestOpenAIBudgetFallback(t *testing.T) {
	req := &ir.GenRequest{Model: "model", Thinking: &ir.ThinkingConfig{Enabled: true, BudgetTokens: 4097}}
	chat, err := (oaChatCodec{}).EncodeRequest(req)
	if err != nil {
		t.Fatal(err)
	}
	checkOpenAIEffort(t, chat, config.ProtocolOpenAIChat, "medium")
	responses, err := (oaResponsesCodec{}).EncodeRequest(req)
	if err != nil {
		t.Fatal(err)
	}
	checkOpenAIEffort(t, responses, config.ProtocolOpenAIResponses, "medium")
}

func TestAnthropicEffortEncoding(t *testing.T) {
	br := NewBridge()
	for _, tc := range []struct{ proto, body, want string }{
		{config.ProtocolOpenAIChat, `{"model":"model","messages":[{"role":"user","content":"hello"}],"reasoning_effort":"medium"}`, "medium"},
		{config.ProtocolOpenAIResponses, `{"model":"model","input":"hello","reasoning":{"effort":"high"}}`, "high"},
	} {
		ingress := IngressInfo{Protocol: tc.proto, Family: config.FamilyGenerative}
		wire, _, err := br.BuildUpstreamBody(testCand(config.ProtocolAnthropic, "claude"), ingress, []byte(tc.body))
		if err != nil {
			t.Fatal(err)
		}
		req, err := (anthropicCodec{}).DecodeRequest(wire, IngressInfo{})
		if err != nil {
			t.Fatal(err)
		}
		if req.Thinking == nil || !req.Thinking.Enabled || req.Thinking.BudgetTokens != 1024 || req.Thinking.Effort != tc.want {
			t.Errorf("%s: got %+v", tc.proto, req.Thinking)
		}
	}
	c := anthropicCodec{}
	req, err := c.DecodeRequest([]byte(`{"thinking":{"type":"enabled","budget_tokens":8192},"output_config":{"effort":" MAX "}}`), IngressInfo{})
	if err != nil {
		t.Fatal(err)
	}
	wire, err := c.EncodeRequest(req)
	if err != nil {
		t.Fatal(err)
	}
	var payload struct {
		OutputConfig struct {
			Effort string `json:"effort"`
		} `json:"output_config"`
		Thinking struct {
			Budget int `json:"budget_tokens"`
		} `json:"thinking"`
	}
	if err := json.Unmarshal(wire, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.OutputConfig.Effort != "max" || payload.Thinking.Budget != 8192 {
		t.Fatal(payload)
	}
}
