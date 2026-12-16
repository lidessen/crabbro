package codec

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/gateway/ir"
)

func anthTarget() SignatureOrigin {
	return SignatureOrigin{
		PlanID:   "plan-a",
		Provider: "https://api.a.example/anthropic",
		Protocol: config.ProtocolAnthropic,
		Model:    "claude-a",
	}
}

func decodeJSONMap(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("json: %v\n%s", err, raw)
	}
	return out
}

// Signed thinking is replayed only to the exact upstream that minted it.
// Foreign signatures, unknown signatures, and redacted blobs from another
// provider are removed entirely, and a thinking-only turn disappears instead
// of becoming an empty assistant message.
func TestNormalizeAnthropicThinkingProvenance(t *testing.T) {
	target := anthTarget()
	foreign := SignatureOrigin{
		PlanID:   "plan-b",
		Provider: "https://api.b.example/anthropic",
		Protocol: config.ProtocolAnthropic,
		Model:    "claude-b",
	}
	prov := NewSignatureProvenance()
	prov.Record("sig-a", target)
	prov.Record("redacted-a", target)
	prov.Record("sig-b", foreign)
	prov.Record("redacted-b", foreign)

	body := []byte(`{
		"model":"claude-a",
		"max_tokens":1024,
		"thinking":{"type":"enabled","budget_tokens":2048},
		"messages":[
			{"role":"user","content":"continue"},
			{"role":"assistant","content":[
				{"type":"thinking","thinking":"mine","signature":"sig-a"},
				{"type":"thinking","thinking":"foreign","signature":"sig-b"},
				{"type":"redacted_thinking","data":"redacted-a"},
				{"type":"redacted_thinking","data":"redacted-b"},
				{"type":"thinking","thinking":"unknown","signature":"sig-unknown"},
				{"type":"text","text":"kept"}
			]},
			{"role":"assistant","content":[
				{"type":"thinking","thinking":"only foreign","signature":"sig-b"}
			]},
			{"role":"user","content":"next"}
		]
	}`)
	out, err := NormalizeUpstreamBody(body, config.ProtocolAnthropic, target, prov)
	if err != nil {
		t.Fatal(err)
	}
	text := string(out)
	for _, want := range []string{`"sig-a"`, `"redacted-a"`, `"kept"`, `"thinking":{"type":"enabled"`} {
		if !strings.Contains(text, want) {
			t.Fatalf("normalized body missing %q:\n%s", want, text)
		}
	}
	for _, banned := range []string{"sig-b", "redacted-b", "sig-unknown", "only foreign"} {
		if strings.Contains(text, banned) {
			t.Fatalf("normalized body leaked foreign thinking %q:\n%s", banned, text)
		}
	}
	doc := decodeJSONMap(t, out)
	messages := doc["messages"].([]any)
	if len(messages) != 3 {
		t.Fatalf("thinking-only assistant turn must be dropped, got %d messages:\n%s", len(messages), text)
	}
	for _, raw := range messages {
		msg := raw.(map[string]any)
		if msg["role"] == "assistant" {
			content := msg["content"].([]any)
			if len(content) == 0 {
				t.Fatalf("empty assistant content array survived:\n%s", text)
			}
		}
	}
}

// Unknown provenance (including history from before a gateway restart) is
// stripped even when no foreign origin was ever observed.
func TestNormalizeAnthropicUnknownSignatureStripsThinkingOnlyTurn(t *testing.T) {
	body := []byte(`{"messages":[
		{"role":"user","content":"hi"},
		{"role":"assistant","content":[{"type":"thinking","thinking":"private","signature":"sig-after-restart"}]}
	]}`)
	out, err := NormalizeUpstreamBody(body, config.ProtocolAnthropic, anthTarget(), NewSignatureProvenance())
	if err != nil {
		t.Fatal(err)
	}
	doc := decodeJSONMap(t, out)
	messages := doc["messages"].([]any)
	if len(messages) != 1 || strings.Contains(string(out), "sig-after-restart") || strings.Contains(string(out), "private") {
		t.Fatalf("unknown signed thinking must be stripped cleanly:\n%s", out)
	}
}

func TestNormalizeGeminiThoughtSignatures(t *testing.T) {
	target := SignatureOrigin{
		PlanID:   "gem-plan",
		Provider: "https://generativelanguage.example",
		Protocol: config.ProtocolGemini,
		Model:    "gemini-pro",
	}
	prov := NewSignatureProvenance()
	prov.Record("sig-gem", target)
	body := []byte(`{"contents":[
		{"role":"model","parts":[
			{"thought":true,"thoughtSignature":"sig-gem","text":"mine"},
			{"thought":true,"thoughtSignature":"sig-other","text":"foreign"}
		]},
		{"role":"model","parts":[
			{"functionCall":{"name":"lookup","args":{"id":"7"}},"thoughtSignature":"sig-other"}
		]},
		{"role":"user","parts":[{"text":"go"}]}
	]}`)
	out, err := NormalizeUpstreamBody(body, config.ProtocolGemini, target, prov)
	if err != nil {
		t.Fatal(err)
	}
	text := string(out)
	if !strings.Contains(text, "sig-gem") || !strings.Contains(text, `"name":"lookup"`) {
		t.Fatalf("matching thought signature / functionCall missing:\n%s", text)
	}
	for _, banned := range []string{"sig-other", "foreign"} {
		if strings.Contains(text, banned) {
			t.Fatalf("foreign Gemini thought leaked %q:\n%s", banned, text)
		}
	}
	doc := decodeJSONMap(t, out)
	contents := doc["contents"].([]any)
	if len(contents) != 3 {
		t.Fatalf("contents = %d, want the functionCall and user turns preserved:\n%s", len(contents), text)
	}
}

func TestSignatureStreamTapRecordsAnthropicSignatures(t *testing.T) {
	target := anthTarget()
	prov := NewSignatureProvenance()
	tap := NewSignatureStreamTap(config.ProtocolAnthropic, target, prov)
	stream := strings.Join([]string{
		`event: content_block_start`,
		`data: {"type":"content_block_start","index":0,"content_block":{"type":"redacted_thinking","data":"redacted-stream"}}`,
		``,
		`event: content_block_delta`,
		`data: {"type":"content_block_delta","index":1,"delta":{"type":"signature_delta","signature":"sig-str"}}`,
		``,
		`event: content_block_delta`,
		`data: {"type":"content_block_delta","index":1,"delta":{"type":"signature_delta","signature":"eam"}}`,
		``,
		`event: content_block_stop`,
		`data: {"type":"content_block_stop","index":1}`,
		``,
	}, "\n")
	// Split writes prove the tap handles arbitrary SSE chunk boundaries.
	for i := 0; i < len(stream); i += 7 {
		end := i + 7
		if end > len(stream) {
			end = len(stream)
		}
		_, _ = tap.Write([]byte(stream[i:end]))
	}
	tap.Close()
	if !prov.Matches("sig-stream", target) || !prov.Matches("redacted-stream", target) {
		t.Fatal("stream tap did not record Anthropic signature provenance")
	}
}

func TestSignatureStreamTapRecordsGeminiSignatures(t *testing.T) {
	target := SignatureOrigin{PlanID: "g", Provider: "https://g.example", Protocol: config.ProtocolGemini, Model: "gem"}
	prov := NewSignatureProvenance()
	tap := NewSignatureStreamTap(config.ProtocolGemini, target, prov)
	_, _ = tap.Write([]byte("data: {\"candidates\":[{\"content\":{\"parts\":[{\"thoughtSignature\":\"sig-gem-stream\"}]}}]}\n\n"))
	tap.Close()
	if !prov.Matches("sig-gem-stream", target) {
		t.Fatal("stream tap did not record Gemini thoughtSignature")
	}
}

// A thinking-only Anthropic turn must never become {"role":"assistant"} with
// neither content nor tool_calls when converted to OpenAI Chat.
func TestOpenAIChatEncodeDropsThinkingOnlyAssistantTurn(t *testing.T) {
	req := &ir.GenRequest{
		Model: "gpt-5",
		Messages: []ir.Message{
			{Role: "user", Parts: []ir.ContentPart{{Kind: ir.PartText, Text: "read"}}},
			{Role: "assistant", Parts: []ir.ContentPart{{Kind: ir.PartThinking, Text: "planning only"}}},
			{Role: "user", Parts: []ir.ContentPart{{Kind: ir.PartText, Text: "continue"}}},
		},
	}
	body, err := (oaChatCodec{}).EncodeRequest(req)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Messages []map[string]any `json:"messages"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Messages) != 2 {
		t.Fatalf("thinking-only assistant must be dropped, messages=%v", doc.Messages)
	}
	for _, msg := range doc.Messages {
		if msg["role"] != "assistant" {
			continue
		}
		_, hasContent := msg["content"]
		_, hasTools := msg["tool_calls"]
		if !hasContent && !hasTools {
			t.Fatalf("empty assistant message emitted: %v", msg)
		}
	}
}

// A thinking + tool_use turn remains a valid assistant tool-call message.
func TestOpenAIChatEncodeKeepsThinkingToolUseTurn(t *testing.T) {
	req := &ir.GenRequest{Model: "gpt-5", Messages: []ir.Message{{
		Role: "assistant",
		Parts: []ir.ContentPart{
			{Kind: ir.PartThinking, Text: "planning"},
			{Kind: ir.PartToolUse, ToolID: "call_1", ToolName: "read", InputJSON: json.RawMessage(`{"path":"a"}`)},
		},
	}}}
	body, err := (oaChatCodec{}).EncodeRequest(req)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Messages []map[string]any `json:"messages"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Messages) != 1 || doc.Messages[0]["tool_calls"] == nil {
		t.Fatalf("tool-call turn missing: %s", body)
	}
}

// Cross-protocol Gemini conversion must not emit empty model turns or
// functionCall/functionResponse blocks without the required name.
func TestGeminiEncodeRequestDropsMalformedTurns(t *testing.T) {
	req := &ir.GenRequest{
		Model: "gemini-pro",
		Messages: []ir.Message{
			{Role: "assistant", Parts: []ir.ContentPart{{Kind: ir.PartThinking, Text: "only thinking"}}},
			{Role: "assistant", Parts: []ir.ContentPart{
				{Kind: ir.PartToolUse, ToolID: "call_1", ToolName: ""},
				{Kind: ir.PartToolResult, ToolID: "call_missing"},
			}},
			{Role: "user", Parts: []ir.ContentPart{{Kind: ir.PartText, Text: "hello"}}},
		},
	}
	body, err := (geminiCodec{}).EncodeRequest(req)
	if err != nil {
		t.Fatal(err)
	}
	text := string(body)
	if strings.Contains(text, "functionCall") || strings.Contains(text, "functionResponse") {
		t.Fatalf("malformed Gemini tool turn emitted: %s", text)
	}
	var doc struct {
		Contents []map[string]any `json:"contents"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Contents) != 1 {
		t.Fatalf("contents = %d, want only the user turn: %s", len(doc.Contents), text)
	}
	if parts := doc.Contents[0]["parts"].([]any); len(parts) != 1 {
		t.Fatalf("user parts = %v", parts)
	}
}

// Cross-protocol Anthropic -> OpenAI Chat never forwards redacted encrypted
// thinking, and leaves no empty assistant skeleton behind.
func TestBridgeDropsRedactedThinkingAcrossProtocols(t *testing.T) {
	br := NewBridge()
	raw := []byte(`{
		"model":"coding-main",
		"max_tokens":512,
		"messages":[
			{"role":"user","content":"start"},
			{"role":"assistant","content":[
				{"type":"redacted_thinking","data":"encrypted-anthropic-blob"},
				{"type":"text","text":"done"}
			]}
		]
	}`)
	cand := testCand(config.ProtocolOpenAIChat, "gpt-5")
	body, _, err := br.BuildUpstreamBody(cand, IngressInfo{
		Protocol:       config.ProtocolAnthropic,
		Family:         config.FamilyGenerative,
		Action:         "messages",
		RequestedModel: "coding-main",
	}, raw)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(body), "encrypted-anthropic-blob") || strings.Contains(string(body), "redacted") {
		t.Fatalf("redacted thinking leaked across protocols: %s", body)
	}

	// A redacted-only assistant turn must disappear rather than becoming an
	// empty assistant message.
	raw = []byte(`{
		"model":"coding-main",
		"max_tokens":512,
		"messages":[
			{"role":"user","content":"start"},
			{"role":"assistant","content":[{"type":"redacted_thinking","data":"encrypted-only"}]},
			{"role":"user","content":"continue"}
		]
	}`)
	body, _, err = br.BuildUpstreamBody(cand, IngressInfo{
		Protocol:       config.ProtocolAnthropic,
		Family:         config.FamilyGenerative,
		Action:         "messages",
		RequestedModel: "coding-main",
	}, raw)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Messages []map[string]any `json:"messages"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Messages) != 2 {
		t.Fatalf("redacted-only assistant turn must be dropped: %s", body)
	}
	for _, msg := range doc.Messages {
		if msg["role"] == "assistant" {
			t.Fatalf("empty assistant survived: %s", body)
		}
	}
}

// Anthropic decode keeps redacted thinking in a dedicated IR kind so it can
// be stripped rather than mis-encoded as ordinary thinking.
func TestAnthropicDecodeRedactedThinking(t *testing.T) {
	req, err := (anthropicCodec{}).DecodeRequest([]byte(`{
		"model":"claude",
		"max_tokens":1024,
		"messages":[
			{"role":"assistant","content":[
				{"type":"thinking","thinking":"visible","signature":"sig"},
				{"type":"redacted_thinking","data":"opaque"},
				{"type":"text","text":"hello"}
			]}
		]
	}`), IngressInfo{Protocol: config.ProtocolAnthropic, RequestedModel: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	var redacted, thinking int
	for _, part := range req.Messages[0].Parts {
		switch part.Kind {
		case ir.PartRedactedThinking:
			redacted++
			if part.RedactedData != "opaque" {
				t.Fatalf("redacted data = %q", part.RedactedData)
			}
		case ir.PartThinking:
			thinking++
			if part.Signature != "sig" {
				t.Fatalf("signature = %q", part.Signature)
			}
		}
	}
	if redacted != 1 || thinking != 1 {
		t.Fatalf("redacted=%d thinking=%d parts=%+v", redacted, thinking, req.Messages[0].Parts)
	}
}

func TestNormalizeAnthropicUnsignedThinkingResponse(t *testing.T) {
	origin := anthTarget()
	prov := NewSignatureProvenance()
	prov.RecordResponse(config.ProtocolAnthropic, origin, []byte(`{"content":[
		{"type":"thinking","thinking":"explicit empty","signature":""},
		{"type":"thinking","thinking":"omitted signature"},
		{"type":"thinking","thinking":"signed text","signature":"sig"}
	]}`))
	body := []byte(`{"messages":[{"role":"assistant","content":[
		{"type":"thinking","thinking":"explicit empty","signature":""},
		{"type":"thinking","thinking":"omitted signature"},
		{"type":"thinking","thinking":"signed text"},
		{"type":"thinking","thinking":"unknown text","signature":"explicit empty"},
		{"type":"thinking","thinking":"explicit empty","signature":["malformed signature"]},
		{"type":"redacted_thinking","data":"omitted signature"},
		{"type":"text","text":"answer"}
	]}]}`)

	otherPlan, otherModel, otherProvider, otherProtocol := origin, origin, origin, origin
	otherPlan.PlanID = "plan-b"
	otherModel.Model = "claude-b"
	otherProvider.Provider = "https://api.b.example/anthropic"
	otherProtocol.Protocol = config.ProtocolGemini
	for _, tc := range []struct {
		name   string
		target SignatureOrigin
		keep   bool
	}{
		{"same upstream", origin, true},
		{"other plan", otherPlan, false},
		{"other model", otherModel, false},
		{"other provider", otherProvider, false},
		{"other protocol", otherProtocol, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := NormalizeUpstreamBody(body, config.ProtocolAnthropic, tc.target, prov)
			if err != nil {
				t.Fatal(err)
			}
			for _, thinking := range []string{"explicit empty", "omitted signature"} {
				if strings.Contains(string(out), thinking) != tc.keep {
					t.Fatalf("unexpected replay of %q: %s", thinking, out)
				}
			}
			for _, banned := range []string{"signed text", "unknown text", "redacted_thinking", "malformed signature"} {
				if strings.Contains(string(out), banned) {
					t.Fatalf("unexpected replay of %q: %s", banned, out)
				}
			}
		})
	}
}

func TestNormalizeAnthropicUnsignedThinkingStream(t *testing.T) {
	origin := anthTarget()
	prov := NewSignatureProvenance()
	tap := NewSignatureStreamTap(config.ProtocolAnthropic, origin, prov)
	events := []string{
		`{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"streamed "}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"unsigned text"}}`,
		`{"type":"content_block_stop","index":0}`,
		`{"type":"content_block_start","index":1,"content_block":{"type":"thinking","thinking":"flushed text"}}`,
		`{"type":"content_block_start","index":2,"content_block":{"type":"thinking","thinking":"signed at start","signature":"start-sig"}}`,
		`{"type":"content_block_start","index":3,"content_block":{"type":"thinking","thinking":"signed by delta"}}`,
		`{"type":"content_block_delta","index":3,"delta":{"type":"signature_delta","signature":"delta-sig"}}`,
		`{"type":"content_block_stop","index":3}`,
		`{"type":"message_stop"}`,
	}
	for _, event := range events {
		_, _ = tap.Write([]byte("data: " + event + "\n\n"))
	}
	if !prov.Matches("start-sig", origin) || !prov.Matches("delta-sig", origin) {
		t.Fatal("missing signed stream provenance")
	}

	body := []byte(`{"messages":[{"role":"assistant","content":[
		{"type":"thinking","thinking":"streamed unsigned text","signature":""},
		{"type":"thinking","thinking":"flushed text"},
		{"type":"thinking","thinking":"signed at start"},
		{"type":"thinking","thinking":"signed by delta"},
		{"type":"text","text":"answer"}
	]}]}`)
	foreign := origin
	foreign.Provider = "https://api.b.example/anthropic"
	for _, tc := range []struct {
		name   string
		target SignatureOrigin
		prov   *SignatureProvenance
		keep   bool
	}{
		{"same upstream", origin, prov, true},
		{"foreign upstream", foreign, prov, false},
		{"empty provenance", origin, NewSignatureProvenance(), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := NormalizeUpstreamBody(body, config.ProtocolAnthropic, tc.target, tc.prov)
			if err != nil {
				t.Fatal(err)
			}
			for _, thinking := range []string{"streamed unsigned text", "flushed text"} {
				if strings.Contains(string(out), thinking) != tc.keep {
					t.Fatalf("unexpected replay of %q: %s", thinking, out)
				}
			}
			if strings.Contains(string(out), "signed at start") || strings.Contains(string(out), "signed by delta") {
				t.Fatalf("signed text was recorded as unsigned: %s", out)
			}
		})
	}
}

func TestAnthropicVendorScopedHistory(t *testing.T) {
	a := anthTarget()
	a.Vendor = "a"
	b := a
	b.Vendor = "b"
	prov := NewSignatureProvenance()
	prov.Record("sig-a", a)
	prov.Record("sig-b", b)
	body := []byte(`{"messages":[{"role":"assistant","content":[{"type":"th\u0069nking","th\u0069nking":"alpha","signat\u0075re":"sig-a"},{"type":"th\u0069nking","th\u0069nking":"beta","signat\u0075re":"sig-b"},{"type":"text","text":"answer"}]}]}`)
	// Both providers can be reached through the same endpoint. Filtering
	// concurrent attempts must never rewrite the shared client history.
	for _, target := range []SignatureOrigin{a, b} {
		t.Run(target.Vendor, func(t *testing.T) {
			t.Parallel()
			out, err := NormalizeUpstreamBody(body, config.ProtocolAnthropic, target, prov)
			if err != nil {
				t.Fatal(err)
			}
			var doc struct {
				Messages []struct {
					Content []struct{ Signature, Text string }
				}
			}
			if err := json.Unmarshal(out, &doc); err != nil {
				t.Fatal(err)
			}
			if len(doc.Messages) != 1 || len(doc.Messages[0].Content) != 2 || doc.Messages[0].Content[0].Signature != "sig-"+target.Vendor || doc.Messages[0].Content[1].Text != "answer" {
				t.Fatalf("unexpected history: %s", out)
			}
		})
	}
}
