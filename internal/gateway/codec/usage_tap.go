package codec

import (
	"bytes"
	"encoding/json"
	"strings"

	"github.com/lidessen/crabbro/internal/gateway/protocol"
	"github.com/lidessen/crabbro/internal/shared"
)

// ExtractUsageJSON reads token counters from a complete non-streaming JSON body.
func ExtractUsageJSON(proto string, body []byte) shared.TokenUsage {
	if len(body) == 0 {
		return shared.TokenUsage{}
	}
	switch proto {
	case protocol.ProtocolOpenAIChat:
		var doc struct {
			Usage *oaChatUsage `json:"usage"`
		}
		if json.Unmarshal(body, &doc) == nil && doc.Usage != nil {
			return doc.Usage.toTokenUsage()
		}
	case protocol.ProtocolOpenAIResponses, protocol.ProtocolOpenAIDecisions:
		var doc struct {
			Usage *oaResponsesUsage `json:"usage"`
		}
		if json.Unmarshal(body, &doc) == nil && doc.Usage != nil {
			return doc.Usage.toTokenUsage()
		}
	case protocol.ProtocolAnthropic:
		var doc struct {
			Usage *anthUsage `json:"usage"`
		}
		if json.Unmarshal(body, &doc) == nil && doc.Usage != nil {
			return doc.Usage.toTokenUsage()
		}
	case protocol.ProtocolGemini:
		var doc struct {
			UsageMetadata *gemUsage `json:"usageMetadata"`
		}
		if json.Unmarshal(body, &doc) == nil && doc.UsageMetadata != nil {
			return doc.UsageMetadata.toTokenUsage()
		}
	case protocol.ProtocolGeminiDecisions:
		var doc struct {
			Usage geminiDecisionUsage `json:"usage"`
		}
		if json.Unmarshal(body, &doc) == nil {
			return shared.TokenUsage{InputTokens: doc.Usage.Input, OutputTokens: doc.Usage.Output}
		}
	case protocol.ProtocolTypeSafeJev:
		var doc struct {
			Usage *struct {
				InputTokens        *int64 `json:"input_tokens"`
				OutputTokens       *int64 `json:"output_tokens"`
				LegacyInputTokens  int64  `json:"inputTokens"`
				LegacyOutputTokens int64  `json:"outputTokens"`
			} `json:"usage"`
		}
		if json.Unmarshal(body, &doc) == nil && doc.Usage != nil {
			usage := shared.TokenUsage{
				InputTokens:  doc.Usage.LegacyInputTokens,
				OutputTokens: doc.Usage.LegacyOutputTokens,
			}
			if doc.Usage.InputTokens != nil {
				usage.InputTokens = *doc.Usage.InputTokens
			}
			if doc.Usage.OutputTokens != nil {
				usage.OutputTokens = *doc.Usage.OutputTokens
			}
			return usage
		}
	}
	return shared.TokenUsage{}
}

// UsageTap is a non-blocking, passive line scanner that inspects streaming SSE
// bytes for token usage without buffering or delaying downstream writes.
type UsageTap struct {
	proto  string
	buf    []byte
	framer sseFramer
	usage  shared.TokenUsage
	// First protocol-level error frame observed while scanning the stream.
	errSeen bool
	errCode string
	errMsg  string
}

// NewUsageTap returns a UsageTap configured for the given upstream wire protocol.
func NewUsageTap(proto string) *UsageTap {
	return &UsageTap{proto: proto, framer: sseFramer{tapMode: true}}
}

// Write feeds raw SSE bytes into the tap. It always returns len(p), nil.
func (t *UsageTap) Write(p []byte) (int, error) {
	t.feed(p, false)
	return len(p), nil
}

// FeedThroughChatDone returns the prefix ending at a complete Chat Completions
// [DONE] event, if present. Other protocols and streams without the event are
// consumed in full. Any usage events before [DONE] are still collected.
func (t *UsageTap) FeedThroughChatDone(p []byte) (int, bool) {
	return t.feed(p, true)
}

func (t *UsageTap) feed(p []byte, stopAtDone bool) (int, bool) {
	// Bytes carried over from an earlier chunk. The buffer never contains a
	// newline between calls, so everything after the terminal event is a
	// suffix of p and the leftover only shifts the absolute offset.
	prevLen := len(t.buf)
	t.buf = append(t.buf, p...)
	for {
		idx := bytes.IndexByte(t.buf, '\n')
		if idx < 0 {
			break
		}
		line := string(t.buf[:idx])
		t.buf = t.buf[idx+1:]
		done, _ := t.framer.line(line, t.processEvent)
		if done && stopAtDone {
			// Total bytes consumed from the carried-over buffer plus p.
			consumed := prevLen + len(p) - len(t.buf)
			// Bytes of this chunk that belong to the prefix ending at [DONE].
			n := consumed - prevLen
			if n < 0 {
				n = 0
			}
			if n > len(p) {
				n = len(p)
			}
			t.buf = nil
			return n, true
		}
	}
	return len(p), false
}

// Usage returns the accumulated token counters tapped so far.
func (t *UsageTap) Usage() shared.TokenUsage {
	if len(t.framer.data) > 0 {
		_, _ = t.framer.flush(t.processEvent)
	}
	return t.usage
}

// SSEError reports the first protocol-level error event observed in the
// stream (for example an Anthropic `event: error` frame or an OpenAI chunk
// with `finish_reason: "error"`). It is independent of transport read errors.
func (t *UsageTap) SSEError() (code, msg string, ok bool) {
	if len(t.framer.data) > 0 {
		_, _ = t.framer.flush(t.processEvent)
	}
	return t.errCode, t.errMsg, t.errSeen
}

func (t *UsageTap) processEvent(ev, data string) (bool, error) {
	payload := []byte(data)
	if code, msg, isErr := DetectSSEError(t.proto, ev, payload); isErr {
		if !t.errSeen {
			t.errSeen = true
			t.errCode = code
			t.errMsg = msg
		}
	}
	if bytes.Equal(bytes.TrimSpace(payload), []byte("[DONE]")) {
		return t.proto == protocol.ProtocolOpenAIChat, nil
	}

	switch t.proto {
	case protocol.ProtocolOpenAIChat:
		var doc struct {
			Usage *oaChatUsage `json:"usage"`
		}
		if json.Unmarshal(payload, &doc) == nil && doc.Usage != nil {
			u := doc.Usage.toTokenUsage()
			mergeMaxUsage(&t.usage, u)
		}
	case protocol.ProtocolOpenAIResponses, protocol.ProtocolOpenAIDecisions:
		var doc struct {
			Type     string `json:"type"`
			Response *struct {
				Usage *oaResponsesUsage `json:"usage"`
			} `json:"response"`
			Usage *oaResponsesUsage `json:"usage"`
		}
		if json.Unmarshal(payload, &doc) == nil {
			if doc.Response != nil && doc.Response.Usage != nil {
				mergeMaxUsage(&t.usage, doc.Response.Usage.toTokenUsage())
			} else if doc.Usage != nil {
				mergeMaxUsage(&t.usage, doc.Usage.toTokenUsage())
			}
		}
	case protocol.ProtocolAnthropic:
		var doc struct {
			Type    string `json:"type"`
			Message *struct {
				Usage *anthUsage `json:"usage"`
			} `json:"message"`
			Usage *anthUsage `json:"usage"`
		}
		if json.Unmarshal(payload, &doc) == nil {
			if doc.Message != nil && doc.Message.Usage != nil {
				mergeMaxUsage(&t.usage, doc.Message.Usage.toTokenUsage())
			}
			if doc.Usage != nil {
				mergeMaxUsage(&t.usage, doc.Usage.toTokenUsage())
			}
		} else if ev == "message_delta" {
			var u anthUsage
			if json.Unmarshal(payload, &u) == nil {
				mergeMaxUsage(&t.usage, u.toTokenUsage())
			}
		}
	case protocol.ProtocolGemini:
		var doc struct {
			UsageMetadata *gemUsage `json:"usageMetadata"`
		}
		if json.Unmarshal(payload, &doc) == nil && doc.UsageMetadata != nil {
			mergeMaxUsage(&t.usage, doc.UsageMetadata.toTokenUsage())
		}
	}
	return false, nil
}

// DetectSSEError inspects the first substantive SSE frame for fake-200 upstream
// error payloads (rate limits, quota exhaustion, overload errors).
func DetectSSEError(proto, eventName string, data []byte) (code, msg string, isErr bool) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("[DONE]")) {
		return "", "", false
	}
	var env struct {
		Type     string `json:"type"`
		Code     string `json:"code"`
		Message  string `json:"message"`
		Response *struct {
			Status string `json:"status"`
			Error  *struct {
				Code    any    `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		} `json:"response"`
		Error *struct {
			Type    string `json:"type"`
			Code    any    `json:"code"`
			Status  string `json:"status"`
			Message string `json:"message"`
		} `json:"error"`
		Choices []struct {
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(trimmed, &env); err != nil {
		if eventName == "error" {
			return "stream_error", string(trimmed), true
		}
		return "", "", false
	}
	if env.Error != nil {
		c := env.Error.Type
		if c == "" && env.Error.Code != nil {
			c = toString(env.Error.Code)
		}
		if c == "" {
			c = env.Error.Status
		}
		return c, env.Error.Message, true
	}
	if env.Type == "error" || eventName == "error" {
		c := env.Code
		if c == "" {
			c = env.Type
		}
		return c, env.Message, true
	}
	if env.Type == "response.failed" || (env.Response != nil && env.Response.Status == "failed") {
		c, m := "response_failed", "upstream response failed"
		if env.Response != nil && env.Response.Error != nil {
			if env.Response.Error.Code != nil {
				c = toString(env.Response.Error.Code)
			}
			if env.Response.Error.Message != "" {
				m = env.Response.Error.Message
			}
		}
		return c, m, true
	}
	if proto == protocol.ProtocolOpenAIChat {
		for _, choice := range env.Choices {
			if choice.FinishReason == "error" {
				return "upstream_error", "choice finish_reason=error", true
			}
		}
	}
	return "", "", false
}

func mergeMaxUsage(dst *shared.TokenUsage, src shared.TokenUsage) {
	if src.InputTokens > dst.InputTokens {
		dst.InputTokens = src.InputTokens
	}
	if src.OutputTokens > dst.OutputTokens {
		dst.OutputTokens = src.OutputTokens
	}
	if src.CacheReadTokens > dst.CacheReadTokens {
		dst.CacheReadTokens = src.CacheReadTokens
	}
	if src.CacheWriteTokens > dst.CacheWriteTokens {
		dst.CacheWriteTokens = src.CacheWriteTokens
	}
	if src.ReasoningTokens > dst.ReasoningTokens {
		dst.ReasoningTokens = src.ReasoningTokens
	}
}

func toString(v any) string {
	b, _ := json.Marshal(v)
	return strings.Trim(string(b), `"`)
}

// The IR stores ordinary input, cache reads and cache writes separately.
func inclusivePromptTokens(u shared.TokenUsage) int64 {
	return u.InputTokens + u.CacheReadTokens + u.CacheWriteTokens
}

type oaChatUsage struct {
	PromptTokens         int64 `json:"prompt_tokens"`
	CompletionTokens     int64 `json:"completion_tokens"`
	PromptCacheHitTokens int64 `json:"prompt_cache_hit_tokens"`
	CachedTokens         int64 `json:"cached_tokens"`
	PromptTokensDetails  *struct {
		CachedTokens int64 `json:"cached_tokens"`
	} `json:"prompt_tokens_details"`
	CompletionTokensDetails *struct {
		ReasoningTokens int64 `json:"reasoning_tokens"`
	} `json:"completion_tokens_details"`
}

func (u oaChatUsage) toTokenUsage() shared.TokenUsage {
	out := shared.TokenUsage{
		OutputTokens: u.CompletionTokens,
	}
	if u.PromptTokensDetails != nil && u.PromptTokensDetails.CachedTokens > 0 {
		out.CacheReadTokens = u.PromptTokensDetails.CachedTokens
	} else if u.PromptCacheHitTokens > 0 {
		out.CacheReadTokens = u.PromptCacheHitTokens
	} else if u.CachedTokens > 0 {
		out.CacheReadTokens = u.CachedTokens
	}
	out.InputTokens = max(0, u.PromptTokens-out.CacheReadTokens)
	if u.CompletionTokensDetails != nil {
		out.ReasoningTokens = u.CompletionTokensDetails.ReasoningTokens
	}
	return out
}

type oaResponsesUsage struct {
	InputTokens        int64 `json:"input_tokens"`
	OutputTokens       int64 `json:"output_tokens"`
	InputTokensDetails *struct {
		CachedTokens     int64 `json:"cached_tokens"`
		CacheWriteTokens int64 `json:"cache_write_tokens"`
	} `json:"input_tokens_details"`
	OutputTokensDetails *struct {
		ReasoningTokens int64 `json:"reasoning_tokens"`
	} `json:"output_tokens_details"`
}

func (u oaResponsesUsage) toTokenUsage() shared.TokenUsage {
	out := shared.TokenUsage{OutputTokens: u.OutputTokens}
	if details := u.InputTokensDetails; details != nil {
		out.CacheReadTokens = max(0, details.CachedTokens)
		out.CacheWriteTokens = max(0, details.CacheWriteTokens)
	}
	out.InputTokens = max(0, u.InputTokens-out.CacheReadTokens)
	out.InputTokens = max(0, out.InputTokens-out.CacheWriteTokens)
	if u.OutputTokensDetails != nil {
		out.ReasoningTokens = u.OutputTokensDetails.ReasoningTokens
	}
	return out
}

type anthUsage struct {
	InputTokens              int64 `json:"input_tokens"`
	OutputTokens             int64 `json:"output_tokens"`
	CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
	CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
	OutputTokensDetails      *struct {
		ThinkingTokens int64 `json:"thinking_tokens"`
	} `json:"output_tokens_details"`
}

func (u anthUsage) toTokenUsage() shared.TokenUsage {
	out := shared.TokenUsage{
		InputTokens:      u.InputTokens,
		OutputTokens:     u.OutputTokens,
		CacheReadTokens:  u.CacheReadInputTokens,
		CacheWriteTokens: u.CacheCreationInputTokens,
	}
	if u.OutputTokensDetails != nil {
		out.ReasoningTokens = u.OutputTokensDetails.ThinkingTokens
	}
	return out
}

type gemUsage struct {
	PromptTokenCount        int64 `json:"promptTokenCount"`
	CandidatesTokenCount    int64 `json:"candidatesTokenCount"`
	CachedContentTokenCount int64 `json:"cachedContentTokenCount"`
	ThoughtsTokenCount      int64 `json:"thoughtsTokenCount"`
}

func (u gemUsage) toTokenUsage() shared.TokenUsage {
	cached := max(0, u.CachedContentTokenCount)
	return shared.TokenUsage{
		InputTokens:     max(0, u.PromptTokenCount-cached),
		OutputTokens:    u.CandidatesTokenCount,
		CacheReadTokens: cached,
		ReasoningTokens: u.ThoughtsTokenCount,
	}
}
