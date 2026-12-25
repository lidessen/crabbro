package codec

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/gateway/ir"
)

func testCandWithExtra(proto, model string, extra map[string]any) config.ModelSpec {
	return config.ModelSpec{
		Tier:          config.TierStrong,
		ContextWindow: 128000,
		ExtraBody:     extra,
	}
}

func makeCandWithExtra(proto, model string, extra map[string]any) Target {
	cand := testCand(proto, model)
	spec := testCandWithExtra(proto, model, extra)
	cand.ModelSpec = &spec
	cand.Plan.Models[model] = &spec
	return cand
}

func extraToolDefaultsFor(proto string) map[string]any {
	switch proto {
	case config.ProtocolAnthropic:
		return map[string]any{
			"tools":       []any{map[string]any{"name": "default_tool", "input_schema": map[string]any{"type": "object"}}},
			"tool_choice": map[string]any{"type": "tool", "name": "default_tool"},
			"temperature": 0.25,
		}
	case config.ProtocolGemini:
		return map[string]any{
			"tools":      []any{map[string]any{"functionDeclarations": []any{map[string]any{"name": "default_tool"}}}},
			"toolConfig": map[string]any{"functionCallingConfig": map[string]any{"mode": "ANY", "allowedFunctionNames": []string{"default_tool"}}},
		}
	case config.ProtocolOpenAIResponses:
		return map[string]any{
			"tools":       []any{map[string]any{"type": "function", "name": "default_tool", "parameters": map[string]any{"type": "object"}}},
			"tool_choice": map[string]any{"type": "function", "name": "default_tool"},
			"temperature": 0.25,
		}
	default: // ProtocolOpenAIChat
		return map[string]any{
			"tools":       []any{map[string]any{"type": "function", "function": map[string]any{"name": "default_tool", "parameters": map[string]any{"type": "object"}}}},
			"tool_choice": map[string]any{"type": "function", "function": map[string]any{"name": "default_tool"}},
			"temperature": 0.25,
		}
	}
}

func ingressBodyWithTools(proto, mode string) []byte {
	switch proto {
	case config.ProtocolOpenAIChat:
		switch mode {
		case "empty":
			return []byte(`{"model":"m","messages":[{"role":"user","content":"hi"}],"tools":[]}`)
		case "nonempty":
			return []byte(`{"model":"m","messages":[{"role":"user","content":"hi"}],"tools":[{"type":"function","function":{"name":"user_tool","parameters":{"type":"object"}}}]}`)
		default:
			return []byte(`{"model":"m","messages":[{"role":"user","content":"hi"}]}`)
		}
	case config.ProtocolOpenAIResponses:
		switch mode {
		case "empty":
			return []byte(`{"model":"m","input":"hi","tools":[]}`)
		case "nonempty":
			return []byte(`{"model":"m","input":"hi","tools":[{"type":"function","name":"user_tool","parameters":{"type":"object"}}]}`)
		default:
			return []byte(`{"model":"m","input":"hi"}`)
		}
	case config.ProtocolAnthropic:
		switch mode {
		case "empty":
			return []byte(`{"model":"m","max_tokens":128,"messages":[{"role":"user","content":"hi"}],"tools":[]}`)
		case "nonempty":
			return []byte(`{"model":"m","max_tokens":128,"messages":[{"role":"user","content":"hi"}],"tools":[{"name":"user_tool","input_schema":{"type":"object"}}]}`)
		default:
			return []byte(`{"model":"m","max_tokens":128,"messages":[{"role":"user","content":"hi"}]}`)
		}
	case config.ProtocolGemini:
		switch mode {
		case "empty":
			return []byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"tools":[]}`)
		case "empty_group":
			return []byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"tools":[{"functionDeclarations":[]}]}`)
		case "nonempty":
			return []byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"tools":[{"functionDeclarations":[{"name":"user_tool","parameters":{"type":"object"}}]}]}`)
		default:
			return []byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`)
		}
	default:
		panic("unsupported protocol: " + proto)
	}
}

func TestBridgeExplicitEmptyToolsBlocksExtraBodyDefaults(t *testing.T) {
	br := NewBridge()
	pairs := [][2]string{
		{config.ProtocolOpenAIChat, config.ProtocolAnthropic},
		{config.ProtocolOpenAIChat, config.ProtocolGemini},
		{config.ProtocolOpenAIChat, config.ProtocolOpenAIResponses},
		{config.ProtocolOpenAIResponses, config.ProtocolAnthropic},
		{config.ProtocolOpenAIResponses, config.ProtocolGemini},
		{config.ProtocolOpenAIResponses, config.ProtocolOpenAIChat},
		{config.ProtocolAnthropic, config.ProtocolOpenAIChat},
		{config.ProtocolAnthropic, config.ProtocolOpenAIResponses},
		{config.ProtocolAnthropic, config.ProtocolGemini},
		{config.ProtocolGemini, config.ProtocolOpenAIChat},
		{config.ProtocolGemini, config.ProtocolAnthropic},
	}

	for _, pair := range pairs {
		src, dst := pair[0], pair[1]
		ingress := IngressInfo{Protocol: src, Family: config.FamilyGenerative, RequestedModel: "m"}
		extra := extraToolDefaultsFor(dst)

		t.Run(src+"_to_"+dst+"/empty", func(t *testing.T) {
			upBody, _, err := br.BuildUpstreamBody(makeCandWithExtra(dst, "target", extra), ingress, ingressBodyWithTools(src, "empty"))
			if err != nil {
				t.Fatalf("BuildUpstreamBody: %v", err)
			}
			var payload map[string]any
			if err := json.Unmarshal(upBody, &payload); err != nil {
				t.Fatalf("unmarshal upstream body %s: %v", upBody, err)
			}
			tools, ok := payload["tools"].([]any)
			if !ok || len(tools) != 0 {
				t.Fatalf("expected explicit empty tools:[], got %s", upBody)
			}
			if strings.Contains(string(upBody), "default_tool") {
				t.Fatalf("default_tool leaked from extraBody: %s", upBody)
			}
			if _, exists := payload["tool_choice"]; exists {
				t.Fatalf("extraBody tool_choice must not be injected for empty tools: %s", upBody)
			}
			if _, exists := payload["toolConfig"]; exists {
				t.Fatalf("extraBody toolConfig must not be injected for empty tools: %s", upBody)
			}
			if dst != config.ProtocolGemini && payload["temperature"] != 0.25 {
				t.Fatalf("unrelated extraBody default temperature should still be injected: %s", upBody)
			}
		})

		t.Run(src+"_to_"+dst+"/omitted", func(t *testing.T) {
			upBody, _, err := br.BuildUpstreamBody(makeCandWithExtra(dst, "target", extra), ingress, ingressBodyWithTools(src, "omitted"))
			if err != nil {
				t.Fatalf("BuildUpstreamBody: %v", err)
			}
			if !strings.Contains(string(upBody), "default_tool") {
				t.Fatalf("expected extraBody.tools default injection when tools omitted, got %s", upBody)
			}
			var payload map[string]any
			if err := json.Unmarshal(upBody, &payload); err != nil {
				t.Fatalf("unmarshal upstream body %s: %v", upBody, err)
			}
			if dst == config.ProtocolGemini {
				if _, exists := payload["toolConfig"]; !exists {
					t.Fatalf("expected extraBody.toolConfig injection when tools omitted, got %s", upBody)
				}
			} else {
				if _, exists := payload["tool_choice"]; !exists {
					t.Fatalf("expected extraBody.tool_choice injection when tools omitted, got %s", upBody)
				}
			}
		})

		t.Run(src+"_to_"+dst+"/nonempty", func(t *testing.T) {
			upBody, _, err := br.BuildUpstreamBody(makeCandWithExtra(dst, "target", extra), ingress, ingressBodyWithTools(src, "nonempty"))
			if err != nil {
				t.Fatalf("BuildUpstreamBody: %v", err)
			}
			if !strings.Contains(string(upBody), "user_tool") {
				t.Fatalf("expected user_tool to pass through, got %s", upBody)
			}
			var payload map[string]any
			if err := json.Unmarshal(upBody, &payload); err != nil {
				t.Fatalf("unmarshal upstream body %s: %v", upBody, err)
			}
			tools, ok := payload["tools"].([]any)
			if !ok || len(tools) != 1 {
				t.Fatalf("expected exactly one tool entry, got %s", upBody)
			}
		})
	}

	t.Run("gemini_empty_function_declarations_group", func(t *testing.T) {
		ingress := IngressInfo{Protocol: config.ProtocolGemini, Family: config.FamilyGenerative, RequestedModel: "m"}
		for _, dst := range []string{config.ProtocolOpenAIChat, config.ProtocolAnthropic} {
			upBody, _, err := br.BuildUpstreamBody(
				makeCandWithExtra(dst, "target", extraToolDefaultsFor(dst)),
				ingress,
				ingressBodyWithTools(config.ProtocolGemini, "empty_group"),
			)
			if err != nil {
				t.Fatalf("BuildUpstreamBody(%s): %v", dst, err)
			}
			var payload map[string]any
			if err := json.Unmarshal(upBody, &payload); err != nil {
				t.Fatal(err)
			}
			tools, ok := payload["tools"].([]any)
			if !ok || len(tools) != 0 {
				t.Fatalf("expected empty tools:[] for %s, got %s", dst, upBody)
			}
			if strings.Contains(string(upBody), "default_tool") {
				t.Fatalf("default_tool leaked for %s: %s", dst, upBody)
			}
			if _, exists := payload["tool_choice"]; exists {
				t.Fatalf("tool_choice leaked for %s: %s", dst, upBody)
			}
		}
	})
}

func TestBridgeEmptyToolsPreservesStructuredOutput(t *testing.T) {
	br := NewBridge()
	ingress := IngressInfo{Protocol: config.ProtocolOpenAIChat, Family: config.FamilyGenerative, RequestedModel: "m"}
	body := []byte(`{
		"model": "m",
		"messages": [{"role": "user", "content": "classify"}],
		"tools": [],
		"response_format": {
			"type": "json_schema",
			"json_schema": {
				"name": "verdict",
				"schema": {"type": "object", "properties": {"ok": {"type": "boolean"}}, "required": ["ok"]}
			}
		}
	}`)

	t.Run("anthropic", func(t *testing.T) {
		upBody, _, err := br.BuildUpstreamBody(makeCandWithExtra(config.ProtocolAnthropic, "claude", extraToolDefaultsFor(config.ProtocolAnthropic)), ingress, body)
		if err != nil {
			t.Fatalf("BuildUpstreamBody: %v", err)
		}
		if strings.Contains(string(upBody), "default_tool") {
			t.Fatalf("default_tool leaked into structured output request: %s", upBody)
		}
		var payload struct {
			Tools []struct {
				Name string `json:"name"`
			} `json:"tools"`
			ToolChoice struct {
				Type string `json:"type"`
				Name string `json:"name"`
			} `json:"tool_choice"`
		}
		if err := json.Unmarshal(upBody, &payload); err != nil {
			t.Fatal(err)
		}
		if len(payload.Tools) != 1 || payload.Tools[0].Name != "verdict" {
			t.Fatalf("expected structured output tool verdict, got %s", upBody)
		}
		if payload.ToolChoice.Type != "tool" || payload.ToolChoice.Name != "verdict" {
			t.Fatalf("expected forced tool_choice for verdict, got %s", upBody)
		}
	})

	t.Run("gemini", func(t *testing.T) {
		upBody, _, err := br.BuildUpstreamBody(makeCandWithExtra(config.ProtocolGemini, "gem", extraToolDefaultsFor(config.ProtocolGemini)), ingress, body)
		if err != nil {
			t.Fatalf("BuildUpstreamBody: %v", err)
		}
		if strings.Contains(string(upBody), "default_tool") {
			t.Fatalf("default_tool leaked into Gemini structured output request: %s", upBody)
		}
		var payload map[string]any
		if err := json.Unmarshal(upBody, &payload); err != nil {
			t.Fatal(err)
		}
		tools, ok := payload["tools"].([]any)
		if !ok || len(tools) != 0 {
			t.Fatalf("expected empty tools:[], got %s", upBody)
		}
		if _, exists := payload["toolConfig"]; exists {
			t.Fatalf("extraBody toolConfig leaked into Gemini structured output request: %s", upBody)
		}
		genCfg, ok := payload["generationConfig"].(map[string]any)
		if !ok || genCfg["responseSchema"] == nil {
			t.Fatalf("expected generationConfig.responseSchema, got %s", upBody)
		}
	})

	t.Run("openai_responses", func(t *testing.T) {
		upBody, _, err := br.BuildUpstreamBody(makeCandWithExtra(config.ProtocolOpenAIResponses, "gpt", extraToolDefaultsFor(config.ProtocolOpenAIResponses)), ingress, body)
		if err != nil {
			t.Fatalf("BuildUpstreamBody: %v", err)
		}
		if strings.Contains(string(upBody), "default_tool") {
			t.Fatalf("default_tool leaked into Responses structured output request: %s", upBody)
		}
		var payload map[string]any
		if err := json.Unmarshal(upBody, &payload); err != nil {
			t.Fatal(err)
		}
		tools, ok := payload["tools"].([]any)
		if !ok || len(tools) != 0 {
			t.Fatalf("expected empty tools:[], got %s", upBody)
		}
		if _, exists := payload["tool_choice"]; exists {
			t.Fatalf("extraBody tool_choice leaked into Responses structured output request: %s", upBody)
		}
		text, ok := payload["text"].(map[string]any)
		if !ok || text["format"] == nil {
			t.Fatalf("expected text.format, got %s", upBody)
		}
	})
}

func TestEncodeRequestDirectEmptyToolsSkipsExtraToolDefaults(t *testing.T) {
	codecs := []struct {
		name  string
		codec protocolCodec
		extra map[string]any
	}{
		{"openai-chat", oaChatCodec{}, extraToolDefaultsFor(config.ProtocolOpenAIChat)},
		{"openai-responses", oaResponsesCodec{}, extraToolDefaultsFor(config.ProtocolOpenAIResponses)},
		{"anthropic", anthropicCodec{}, extraToolDefaultsFor(config.ProtocolAnthropic)},
		{"gemini", geminiCodec{}, extraToolDefaultsFor(config.ProtocolGemini)},
	}

	for _, tc := range codecs {
		t.Run(tc.name, func(t *testing.T) {
			out, err := tc.codec.EncodeRequest(&ir.GenRequest{
				Model:     "m",
				ToolsSet:  true,
				ExtraBody: tc.extra,
			})
			if err != nil {
				t.Fatalf("EncodeRequest: %v", err)
			}
			var payload map[string]any
			if err := json.Unmarshal(out, &payload); err != nil {
				t.Fatal(err)
			}
			tools, ok := payload["tools"].([]any)
			if !ok || len(tools) != 0 {
				t.Fatalf("expected empty tools:[], got %s", out)
			}
			if strings.Contains(string(out), "default_tool") {
				t.Fatalf("default_tool leaked: %s", out)
			}
			if _, exists := payload["tool_choice"]; exists {
				t.Fatalf("tool_choice leaked: %s", out)
			}
			if _, exists := payload["toolConfig"]; exists {
				t.Fatalf("toolConfig leaked: %s", out)
			}
		})
	}
}
