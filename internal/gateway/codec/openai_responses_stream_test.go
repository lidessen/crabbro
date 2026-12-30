package codec

import (
	"testing"

	"github.com/lidessen/crabbro/internal/gateway/ir"
)

func feedResponses(t *testing.T, d streamDecoder, events ...string) []ir.StreamEvent {
	t.Helper()
	var out []ir.StreamEvent
	for _, data := range events {
		evs, _, err := d.Feed("", data)
		if err != nil {
			t.Fatalf("Feed(%s): %v", data, err)
		}
		out = append(out, evs...)
	}
	return out
}

func TestResponsesStreamDecoderCustomToolCall(t *testing.T) {
	d := oaResponsesCodec{}.NewStreamDecoder()
	evs := feedResponses(t, d,
		`{"type":"response.created","response":{"id":"resp_1","model":"gpt"}}`,
		`{"type":"response.output_item.added","output_index":1,"item":{"id":"ctc_1","type":"custom_tool_call","call_id":"call_1","name":"apply_patch"}}`,
		`{"type":"response.custom_tool_call_input.delta","item_id":"ctc_1","output_index":1,"delta":"*** Begin"}`,
		`{"type":"response.custom_tool_call_input.delta","item_id":"ctc_1","output_index":1,"delta":" Patch"}`,
		`{"type":"response.output_item.done","output_index":1,"item":{"id":"ctc_1","type":"custom_tool_call","call_id":"call_1","name":"apply_patch","input":"*** Begin Patch"}}`,
	)
	var started, ended bool
	var args string
	for _, ev := range evs {
		switch ev.Kind {
		case ir.EventToolCallStart:
			started = true
			if ev.Index != 0 || ev.ToolID != "call_1" || ev.ToolName != "apply_patch" {
				t.Fatalf("tool start = %+v", ev)
			}
		case ir.EventToolCallDelta:
			if ev.Index != 0 {
				t.Fatalf("tool delta index = %d", ev.Index)
			}
			args += ev.Text
		case ir.EventToolCallEnd:
			ended = true
		}
	}
	if !started || !ended || args != "*** Begin Patch" {
		t.Fatalf("started=%v ended=%v args=%q events=%+v", started, ended, args, evs)
	}
}

func TestResponsesStreamDecoderCustomToolCallDoneFallback(t *testing.T) {
	d := oaResponsesCodec{}.NewStreamDecoder()
	evs := feedResponses(t, d,
		`{"type":"response.output_item.done","output_index":0,"item":{"id":"ctc_2","type":"custom_tool_call","call_id":"call_2","name":"apply_patch","input":"full input"}}`,
	)
	if len(evs) != 3 || evs[0].Kind != ir.EventToolCallStart || evs[1].Kind != ir.EventToolCallDelta || evs[1].Text != "full input" || evs[2].Kind != ir.EventToolCallEnd {
		t.Fatalf("events = %+v", evs)
	}
}

func TestResponsesStreamDecoderAdditionalDeltaTypes(t *testing.T) {
	d := oaResponsesCodec{}.NewStreamDecoder()
	evs := feedResponses(t, d,
		`{"type":"response.output_item.added","output_index":0,"item":{"id":"mcp_1","type":"mcp_call","name":"search"}}`,
		`{"type":"response.mcp_call_arguments.delta","item_id":"mcp_1","delta":"{\"q\":"}`,
		`{"type":"response.code_interpreter_call_code.delta","item_id":"ci_1","delta":"print(1)"}`,
		`{"type":"response.reasoning_text.delta","item_id":"rs_1","delta":"why"}`,
		`{"type":"response.refusal.delta","item_id":"msg_1","delta":"refused"}`,
		`{"type":"response.audio_transcript.delta","item_id":"msg_1","delta":"spoken"}`,
	)
	var kinds []string
	var texts []string
	for _, ev := range evs {
		kinds = append(kinds, ev.Kind)
		if ev.Kind == ir.EventTextDelta || ev.Kind == ir.EventThinkingDelta || ev.Kind == ir.EventToolCallDelta {
			texts = append(texts, ev.Text)
		}
	}
	wantTexts := []string{`{"q":`, "print(1)", "why", "refused", "spoken"}
	if len(texts) != len(wantTexts) {
		t.Fatalf("texts = %v, kinds = %v", texts, kinds)
	}
	for i, want := range wantTexts {
		if texts[i] != want {
			t.Fatalf("text[%d] = %q, want %q", i, texts[i], want)
		}
	}
	if evs[len(evs)-3].Kind != ir.EventThinkingDelta || evs[len(evs)-2].Kind != ir.EventTextDelta || evs[len(evs)-1].Kind != ir.EventTextDelta {
		t.Fatalf("tail kinds = %v", kinds)
	}
}
