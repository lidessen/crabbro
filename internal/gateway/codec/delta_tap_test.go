package codec

import (
	"testing"

	"github.com/lidessen/crabbro/internal/gateway/protocol"
)

func TestStreamDeltaTap(t *testing.T) {
	tests := []struct {
		name, proto, metadata, delta string
	}{
		{"anthropic text", protocol.ProtocolAnthropic, "event: message_start\ndata: {\"type\":\"message_start\"}\n\nevent: content_block_start\ndata: {\"type\":\"content_block_start\",\"content_block\":{\"type\":\"text\"}}\n\n", "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":\"x\"}}\n\n"},
		{"anthropic tool", protocol.ProtocolAnthropic, "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"content_block\":{\"type\":\"tool_use\"}}\n\n", "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"{\"}}\n\n"},
		{"chat thinking", protocol.ProtocolOpenAIChat, "data: {\"choices\":[{\"delta\":{\"role\":\"assistant\"}}]}\n\n", "data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"x\"}}]}\n\n"},
		{"chat tool", protocol.ProtocolOpenAIChat, "data: {\"choices\":[{\"delta\":{\"role\":\"assistant\"}}]}\n\n", "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"function\":{\"name\":\"f\"}}]}}]}\n\n"},
		{"chat legacy function call", protocol.ProtocolOpenAIChat, "data: {\"choices\":[{\"delta\":{\"role\":\"assistant\"}}]}\n\n", "data: {\"choices\":[{\"delta\":{\"function_call\":{\"name\":\"f\",\"arguments\":\"{}\"}}}]}\n\n"},
		{"chat refusal", protocol.ProtocolOpenAIChat, "data: {\"choices\":[{\"delta\":{\"role\":\"assistant\"}}]}\n\n", "data: {\"choices\":[{\"delta\":{\"refusal\":\"no\"}}]}\n\n"},
		{"responses", protocol.ProtocolOpenAIResponses, "event: response.created\ndata: {\"type\":\"response.created\"}\n\n", "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"x\"}\n\n"},
		{"responses custom tool call input", protocol.ProtocolOpenAIResponses, "event: response.created\ndata: {\"type\":\"response.created\"}\n\nevent: response.output_item.added\ndata: {\"type\":\"response.output_item.added\",\"item\":{\"type\":\"reasoning\"}}\n\n", "event: response.custom_tool_call_input.delta\ndata: {\"type\":\"response.custom_tool_call_input.delta\",\"item_id\":\"ctc_1\",\"delta\":\"*** Begin Patch\"}\n\n"},
		{"responses mcp call arguments", protocol.ProtocolOpenAIResponses, "event: response.created\ndata: {\"type\":\"response.created\"}\n\n", "event: response.mcp_call_arguments.delta\ndata: {\"type\":\"response.mcp_call_arguments.delta\",\"item_id\":\"mcp_1\",\"delta\":\"{\"}\n\n"},
		{"responses reasoning text", protocol.ProtocolOpenAIResponses, "event: response.created\ndata: {\"type\":\"response.created\"}\n\n", "event: response.reasoning_text.delta\ndata: {\"type\":\"response.reasoning_text.delta\",\"item_id\":\"rs_1\",\"delta\":\"think\"}\n\n"},
		{"responses refusal", protocol.ProtocolOpenAIResponses, "event: response.created\ndata: {\"type\":\"response.created\"}\n\n", "event: response.refusal.delta\ndata: {\"type\":\"response.refusal.delta\",\"item_id\":\"msg_1\",\"delta\":\"no\"}\n\n"},
		{"gemini", protocol.ProtocolGemini, "data: {\"candidates\":[{\"content\":{\"role\":\"model\"}}]}\n\n", "data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"x\"}]}}]}\n\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tap := NewStreamDeltaTap(tt.proto)
			_, _ = tap.Write([]byte(tt.metadata))
			if tap.Found() {
				t.Fatal("metadata marked as a delta")
			}
			for _, b := range []byte(tt.delta) {
				_, _ = tap.Write([]byte{b})
			}
			if !tap.Found() {
				t.Fatal("delta was not detected")
			}
			tap.Finish()
		})
	}
}

func TestStreamDeltaTapReasoningObservation(t *testing.T) {
	write := func(tap *StreamDeltaTap, parts ...string) {
		t.Helper()
		for _, p := range parts {
			_, _ = tap.Write([]byte(p))
		}
	}
	const created = "event: response.created\ndata: {\"type\":\"response.created\"}\n\n"
	const text = "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"hi\"}\n\n"
	const reasoning = "event: response.reasoning_summary_text.delta\ndata: {\"type\":\"response.reasoning_summary_text.delta\",\"delta\":\"plan\"}\n\n"

	t.Run("hidden reasoning", func(t *testing.T) {
		tap := NewStreamDeltaTap(protocol.ProtocolOpenAIResponses)
		write(tap, created, text)
		tap.Finish()
		if !tap.Found() || tap.SawReasoningDelta() {
			t.Fatalf("found=%v reasoning=%v", tap.Found(), tap.SawReasoningDelta())
		}
	})
	t.Run("streamed reasoning", func(t *testing.T) {
		tap := NewStreamDeltaTap(protocol.ProtocolOpenAIResponses)
		write(tap, created, reasoning, text)
		tap.Finish()
		if !tap.Found() || !tap.SawReasoningDelta() {
			t.Fatalf("found=%v reasoning=%v", tap.Found(), tap.SawReasoningDelta())
		}
	})
	t.Run("reasoning after text keeps scanning", func(t *testing.T) {
		tap := NewStreamDeltaTap(protocol.ProtocolOpenAIResponses)
		write(tap, created, text, reasoning)
		tap.Finish()
		if !tap.Found() || !tap.SawReasoningDelta() {
			t.Fatalf("found=%v reasoning=%v", tap.Found(), tap.SawReasoningDelta())
		}
	})
	t.Run("trailing frame without blank line observed on finish", func(t *testing.T) {
		tap := NewStreamDeltaTap(protocol.ProtocolOpenAIResponses)
		write(tap, created, "event: response.reasoning_text.delta\ndata: {\"type\":\"response.reasoning_text.delta\",\"delta\":\"x\"}")
		if tap.SawReasoningDelta() {
			t.Fatal("unterminated line must wait for finish")
		}
		tap.Finish()
		if !tap.Found() || !tap.SawReasoningDelta() {
			t.Fatalf("found=%v reasoning=%v", tap.Found(), tap.SawReasoningDelta())
		}
	})
	t.Run("custom tool delta is not reasoning", func(t *testing.T) {
		tap := NewStreamDeltaTap(protocol.ProtocolOpenAIResponses)
		write(tap, created, "event: response.custom_tool_call_input.delta\ndata: {\"type\":\"response.custom_tool_call_input.delta\",\"delta\":\"{}\"}\n\n")
		tap.Finish()
		if !tap.Found() || tap.SawReasoningDelta() {
			t.Fatalf("found=%v reasoning=%v", tap.Found(), tap.SawReasoningDelta())
		}
	})
}
