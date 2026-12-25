package codec

import (
	"bytes"
	"io"
	"strings"
	"testing"

	"github.com/lidessen/crabbro/internal/gateway/config"
)

func TestUsageTapDetectsSSEErrorAfterFirstEvent(t *testing.T) {
	tap := NewUsageTap(config.ProtocolAnthropic)
	if _, err := tap.Write([]byte("event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"partial\"}}\n\n")); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := tap.SSEError(); ok {
		t.Fatal("normal content event must not be treated as an error")
	}
	if _, err := tap.Write([]byte("event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\",\"message\":\"busy\"}}\n\n")); err != nil {
		t.Fatal(err)
	}
	code, msg, ok := tap.SSEError()
	if !ok || code != "overloaded_error" || msg != "busy" {
		t.Fatalf("SSEError = (%q, %q, %v), want overloaded_error/busy/true", code, msg, ok)
	}
}

func TestUsageTapDetectsAllChoiceErrorsInOpenAIChatStream(t *testing.T) {
	tap := NewUsageTap(config.ProtocolOpenAIChat)
	if _, err := tap.Write([]byte("data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"partial\"}}]}\n\n")); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := tap.SSEError(); ok {
		t.Fatal("normal content delta must not be treated as an error")
	}
	if _, err := tap.Write([]byte("data: {\"choices\":[{\"index\":0,\"finish_reason\":\"stop\"},{\"index\":1,\"finish_reason\":\"error\"}]}\n\n")); err != nil {
		t.Fatal(err)
	}
	code, msg, ok := tap.SSEError()
	if !ok || code != "upstream_error" || msg != "choice finish_reason=error" {
		t.Fatalf("SSEError = (%q, %q, %v), want upstream_error/choice finish_reason=error/true", code, msg, ok)
	}

	okTap := NewUsageTap(config.ProtocolOpenAIChat)
	if _, err := okTap.Write([]byte("data: {\"choices\":[{\"index\":0,\"finish_reason\":\"stop\"},{\"index\":1,\"finish_reason\":\"length\"}]}\n\ndata: [DONE]\n\n")); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := okTap.SSEError(); ok {
		t.Fatal("non-error finish reasons must not be treated as an error")
	}
}

func TestBridgeTranslateStreamRejectsUpstreamSSEErrorEvent(t *testing.T) {
	br := NewBridge()
	cand := testCand(config.ProtocolOpenAIChat, "gpt-5")
	ingress := IngressInfo{Protocol: config.ProtocolAnthropic, Family: config.FamilyGenerative}
	rawBody := `{"model":"coding-main","max_tokens":64,"messages":[{"role":"user","content":"hi"}],"stream":true}`
	_, state, err := br.BuildUpstreamBody(cand, ingress, []byte(rawBody))
	if err != nil {
		t.Fatalf("BuildUpstreamBody: %v", err)
	}
	upstreamSSE := strings.Join([]string{
		`data: {"id":"chatcmpl-1","model":"gpt-5","choices":[{"index":0,"delta":{"content":"partial"}}]}`,
		``,
		`data: {"error":{"type":"rate_limit_error","message":"slow down"}}`,
		``,
	}, "\n")
	var out bytes.Buffer
	if _, err := br.TranslateStream(cand, ingress, state, nil, io.NopCloser(strings.NewReader(upstreamSSE)), &out, noopFlusher{}); err == nil || !strings.Contains(err.Error(), "slow down") {
		t.Fatalf("TranslateStream err = %v, want upstream rate_limit_error", err)
	}
}

func TestBridgeTranslateStreamPreservesErrorFrameUsage(t *testing.T) {
	t.Run("openai responses response.failed merges usage", func(t *testing.T) {
		br := NewBridge()
		cand := testCand(config.ProtocolOpenAIResponses, "gpt-5")
		ingress := IngressInfo{Protocol: config.ProtocolAnthropic, Family: config.FamilyGenerative}
		rawBody := `{"model":"coding-main","max_tokens":64,"messages":[{"role":"user","content":"hi"}],"stream":true}`
		_, state, err := br.BuildUpstreamBody(cand, ingress, []byte(rawBody))
		if err != nil {
			t.Fatalf("BuildUpstreamBody: %v", err)
		}
		upstreamSSE := strings.Join([]string{
			`event: response.created`,
			`data: {"type":"response.created","response":{"id":"resp_1","model":"gpt-5","usage":{"input_tokens":5,"output_tokens":0}}}`,
			``,
			`event: response.failed`,
			`data: {"type":"response.failed","response":{"status":"failed","error":{"code":"server_error","message":"boom"},"usage":{"input_tokens":30,"output_tokens":12,"input_tokens_details":{"cached_tokens":6},"output_tokens_details":{"reasoning_tokens":4}}}}`,
			``,
		}, "\n")
		var out bytes.Buffer
		usage, err := br.TranslateStream(cand, ingress, state, nil, io.NopCloser(strings.NewReader(upstreamSSE)), &out, noopFlusher{})
		if err == nil || !strings.Contains(err.Error(), "boom") {
			t.Fatalf("TranslateStream err = %v, want boom", err)
		}
		if usage.InputTokens != 24 || usage.OutputTokens != 12 || usage.CacheReadTokens != 6 || usage.ReasoningTokens != 4 || usage.Total() != 46 {
			t.Fatalf("usage = %+v (total %d), want in=24 out=12 cacheRead=6 reasoning=4 total=46", usage, usage.Total())
		}
	})

	t.Run("openai chat error chunk usage", func(t *testing.T) {
		br := NewBridge()
		cand := testCand(config.ProtocolOpenAIChat, "gpt-5")
		ingress := IngressInfo{Protocol: config.ProtocolAnthropic, Family: config.FamilyGenerative}
		rawBody := `{"model":"coding-main","max_tokens":64,"messages":[{"role":"user","content":"hi"}],"stream":true}`
		_, state, err := br.BuildUpstreamBody(cand, ingress, []byte(rawBody))
		if err != nil {
			t.Fatalf("BuildUpstreamBody: %v", err)
		}
		upstreamSSE := strings.Join([]string{
			`data: {"id":"chatcmpl-1","model":"gpt-5","choices":[{"index":0,"delta":{"content":"partial"}}]}`,
			``,
			`data: {"error":{"type":"rate_limit_error","message":"slow down"},"usage":{"prompt_tokens":20,"completion_tokens":7}}`,
			``,
		}, "\n")
		var out bytes.Buffer
		usage, err := br.TranslateStream(cand, ingress, state, nil, io.NopCloser(strings.NewReader(upstreamSSE)), &out, noopFlusher{})
		if err == nil || !strings.Contains(err.Error(), "slow down") {
			t.Fatalf("TranslateStream err = %v, want slow down", err)
		}
		if usage.InputTokens != 20 || usage.OutputTokens != 7 || usage.Total() != 27 {
			t.Fatalf("usage = %+v (total %d), want in=20 out=7 total=27", usage, usage.Total())
		}
	})
}
