package codec

import (
	"testing"

	"github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/shared"
)

func TestOpenAIChatCachedTokenFormats(t *testing.T) {
	tests := []struct {
		name   string
		fields string
		want   int64
	}{
		{"details", `"prompt_tokens_details":{"cached_tokens":11}`, 11},
		{"cache hit", `"prompt_cache_hit_tokens":22`, 22},
		{"top level", `"cached_tokens":33`, 33},
		{"details take precedence", `"prompt_tokens_details":{"cached_tokens":11},"prompt_cache_hit_tokens":22,"cached_tokens":33`, 11},
		{"cache hit takes precedence", `"prompt_cache_hit_tokens":22,"cached_tokens":33`, 22},
		{"zero details fall back", `"prompt_tokens_details":{"cached_tokens":0},"prompt_cache_hit_tokens":22,"cached_tokens":33`, 22},
		{"nonpositive fields fall back", `"prompt_tokens_details":{"cached_tokens":-1},"prompt_cache_hit_tokens":-2,"cached_tokens":33`, 33},
		{"nonpositive values ignored", `"prompt_tokens_details":{"cached_tokens":0},"prompt_cache_hit_tokens":0,"cached_tokens":-1`, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body := `{"usage":{"prompt_tokens":50,"completion_tokens":7,` + tt.fields + `}}`
			tap := NewUsageTap(config.ProtocolOpenAIChat)
			if _, err := tap.Write([]byte("data: " + body + "\n\n")); err != nil {
				t.Fatal(err)
			}
			for mode, usage := range map[string]shared.TokenUsage{
				"streaming":     tap.Usage(),
				"non-streaming": ExtractUsageJSON(config.ProtocolOpenAIChat, []byte(body)),
			} {
				if usage.CacheReadTokens != tt.want || usage.InputTokens != 50-tt.want {
					t.Errorf("%s usage = %+v, want %d cached out of 50", mode, usage, tt.want)
				}
			}
		})
	}
}

// FeedThroughChatDone must report the number of bytes of the current chunk
// that belong to the prefix ending at the terminal [DONE] event, even when
// the event is split across chunks or followed by trailing bytes.
func TestUsageTapFeedThroughChatDoneSplitAcrossChunks(t *testing.T) {
	tap := NewUsageTap(config.ProtocolOpenAIChat)

	first := `data: {"choices":[],"usage":{"prompt_tokens":10,"completion_tokens":5}}` + "\n\n" + "data: [DO"
	if n, done := tap.FeedThroughChatDone([]byte(first)); n != len(first) || done {
		t.Fatalf("first chunk: n=%d, want %d, done=%v", n, len(first), done)
	}

	second := "NE]\n"
	if n, done := tap.FeedThroughChatDone([]byte(second)); n != len(second) || done {
		t.Fatalf("second chunk: n=%d, want %d, done=%v", n, len(second), done)
	}

	// The blank line that terminates the event is the last byte of the chunk.
	third := "\n"
	if n, done := tap.FeedThroughChatDone([]byte(third)); n != len(third) || !done {
		t.Fatalf("third chunk: n=%d, want %d, done=%v", n, len(third), done)
	}

	if u := tap.Usage(); u.InputTokens != 10 || u.OutputTokens != 5 {
		t.Fatalf("usage = %+v", u)
	}
}

// Bytes after the terminal event in the same chunk must not be reported as
// part of the prefix, and the reported offset must never leave the chunk.
func TestUsageTapFeedThroughChatDoneTrailingBytes(t *testing.T) {
	tap := NewUsageTap(config.ProtocolOpenAIChat)

	chunk := "data: [DONE]\n\ntrailing-bytes"
	want := len("data: [DONE]\n\n")
	n, done := tap.FeedThroughChatDone([]byte(chunk))
	if !done {
		t.Fatalf("expected done, got n=%d", n)
	}
	if n != want {
		t.Fatalf("n = %d, want %d", n, want)
	}
	if n < 0 || n > len(chunk) {
		t.Fatalf("n = %d out of range for chunk of %d bytes", n, len(chunk))
	}
}

// A chunk that carries the whole event plus trailing data must report the
// exact prefix length, and the tap must stay usable afterwards.
func TestUsageTapFeedThroughChatDoneWholeEventWithTrailing(t *testing.T) {
	tap := NewUsageTap(config.ProtocolOpenAIChat)

	chunk := `data: {"choices":[],"usage":{"prompt_tokens":3,"completion_tokens":4}}` + "\n\n" + "data: [DONE]\n\n" + "noise"
	want := len(`data: {"choices":[],"usage":{"prompt_tokens":3,"completion_tokens":4}}` + "\n\n" + "data: [DONE]\n\n")
	n, done := tap.FeedThroughChatDone([]byte(chunk))
	if !done {
		t.Fatalf("expected done, got n=%d", n)
	}
	if n != want {
		t.Fatalf("n = %d, want %d", n, want)
	}
	if u := tap.Usage(); u.InputTokens != 3 || u.OutputTokens != 4 {
		t.Fatalf("usage = %+v", u)
	}
}

// The [DONE] marker of a non Chat Completions protocol must not stop the tap.
func TestUsageTapFeedThroughChatDoneIgnoresOtherProtocols(t *testing.T) {
	tap := NewUsageTap(config.ProtocolAnthropic)

	chunk := "data: [DONE]\n\n"
	if n, done := tap.FeedThroughChatDone([]byte(chunk)); n != len(chunk) || done {
		t.Fatalf("anthropic chunk: n=%d, want %d, done=%v", n, len(chunk), done)
	}
}

func TestPromptCacheAccounting(t *testing.T) {
	tests := []struct {
		name, proto, body    string
		input, cached, total int64
	}{
		{"Chat", config.ProtocolOpenAIChat,
			`{"usage":{"prompt_tokens":11400,"prompt_tokens_details":{"cached_tokens":7616},"completion_tokens":7}}`,
			3784, 7616, 11400 + 7},
		{"Gemini", config.ProtocolGemini,
			`{"usageMetadata":{"promptTokenCount":1000,"cachedContentTokenCount":600,"candidatesTokenCount":7}}`,
			400, 600, 1000 + 7},
		{"Chat excess cache", config.ProtocolOpenAIChat,
			`{"usage":{"prompt_tokens":3,"cached_tokens":5}}`,
			0, 5, 5},
		{"Gemini negative cache", config.ProtocolGemini,
			`{"usageMetadata":{"promptTokenCount":10,"cachedContentTokenCount":-5}}`,
			10, 0, 10},
		{"Gemini excess cache", config.ProtocolGemini,
			`{"usageMetadata":{"promptTokenCount":3,"cachedContentTokenCount":5}}`,
			0, 5, 5},
		{"Anthropic exclusive input", config.ProtocolAnthropic,
			`{"usage":{"input_tokens":3,"cache_read_input_tokens":5,"output_tokens":7}}`,
			3, 5, 15},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tap := NewUsageTap(tt.proto)
			if _, err := tap.Write([]byte("data: " + tt.body + "\n\n")); err != nil {
				t.Fatal(err)
			}
			for mode, got := range map[string]shared.TokenUsage{
				"streaming":     tap.Usage(),
				"non-streaming": ExtractUsageJSON(tt.proto, []byte(tt.body)),
			} {
				if got.InputTokens != tt.input || got.CacheReadTokens != tt.cached || got.Total() != tt.total {
					t.Errorf("%s got %+v (total %d), want input %d, cached %d, total %d", mode, got, got.Total(), tt.input, tt.cached, tt.total)
				}
			}
		})
	}
}

func TestEncodeInclusivePromptCounts(t *testing.T) {
	u := shared.TokenUsage{InputTokens: 350, CacheReadTokens: 600, CacheWriteTokens: 50, OutputTokens: 7}
	if got := encodeOAResponsesUsage(u); got["input_tokens"] != int64(1000) || got["total_tokens"] != int64(1007) {
		t.Errorf("Responses usage = %v", got)
	}
	if got := encodeOAChatUsage(u); got["prompt_tokens"] != int64(1000) || got["total_tokens"] != int64(1007) {
		t.Errorf("Chat usage = %v", got)
	}
	if got := encodeGemUsage(u); got["promptTokenCount"] != int64(1000) || got["totalTokenCount"] != int64(1007) {
		t.Errorf("Gemini usage = %v", got)
	}
}

func TestResponsesPromptCacheAccounting(t *testing.T) {
	for _, proto := range []string{config.ProtocolOpenAIResponses, config.ProtocolOpenAIDecisions} {
		for _, tt := range []struct {
			name, details string
			want          shared.TokenUsage
		}{
			{"read", `{"cached_tokens":6}`, shared.TokenUsage{InputTokens: 4, CacheReadTokens: 6, OutputTokens: 2}},
			{"write", `{"cache_write_tokens":4}`, shared.TokenUsage{InputTokens: 6, CacheWriteTokens: 4, OutputTokens: 2}},
			{"both", `{"cached_tokens":6,"cache_write_tokens":3}`, shared.TokenUsage{InputTokens: 1, CacheReadTokens: 6, CacheWriteTokens: 3, OutputTokens: 2}},
			{"negative", `{"cached_tokens":-6,"cache_write_tokens":-3}`, shared.TokenUsage{InputTokens: 10, OutputTokens: 2}},
			{"excess", `{"cached_tokens":8,"cache_write_tokens":5}`, shared.TokenUsage{CacheReadTokens: 8, CacheWriteTokens: 5, OutputTokens: 2}},
		} {
			t.Run(proto+"/"+tt.name, func(t *testing.T) {
				body := `{"usage":{"input_tokens":10,"output_tokens":2,"input_tokens_details":` + tt.details + `}}`
				if got := ExtractUsageJSON(proto, []byte(body)); got != tt.want {
					t.Errorf("JSON usage = %+v, want %+v", got, tt.want)
				}
				tap := NewUsageTap(proto)
				if _, err := tap.Write([]byte(`data: {"type":"response.completed","response":` + body + "}\n\n")); err != nil {
					t.Fatal(err)
				}
				if got := tap.Usage(); got != tt.want {
					t.Errorf("stream usage = %+v, want %+v", got, tt.want)
				}
			})
		}
	}
}
