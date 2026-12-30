package ledger

import (
	"fmt"

	"github.com/lidessen/crabbro/internal/gateway/protocol"
)

// Generation-speed observation bounds shared by live router health and
// ledger/stats aggregation. Short buffered bursts and physically implausible
// rates would otherwise dominate EWMA and historical averages.
const (
	// SpeedMinGenMs rejects bursts too short to measure streamed throughput.
	SpeedMinGenMs int64 = 250
	// SpeedMinTokens requires enough generated tokens for a meaningful sample.
	SpeedMinTokens int64 = 32
	// SpeedMaxTokPerSec rejects physically implausible burst rates while
	// preserving normal high-speed models (several hundred tok/s).
	SpeedMaxTokPerSec int64 = 1000
)

// GenSpeedTokens returns the token numerator for generation throughput.
//
// The generation window (gen_ms) starts at the first substantive downstream
// delta, so thinking counts toward gen_ms only when a thinking/reasoning delta
// was actually streamed. When reasoning is hidden in the stream, thinking time
// belongs to ttft_ms and only visible output tokens belong in the numerator:
//   - OpenAI Chat/Responses and Anthropic report reasoning as a subset of
//     output_tokens, so visible tokens are output_tokens - reasoning_tokens.
//   - Gemini reports thoughtsTokenCount independently of candidatesTokenCount,
//     so visible tokens are output_tokens and full tokens add reasoning_tokens.
//
// When reasoning deltas were streamed, the full generated token count is used.
func GenSpeedTokens(proto string, outputTokens, reasoningTokens int64, reasoningStreamed bool) int64 {
	if outputTokens < 0 {
		outputTokens = 0
	}
	if reasoningTokens < 0 {
		reasoningTokens = 0
	}
	independent := proto == protocol.ProtocolGemini
	if reasoningStreamed {
		if independent {
			return outputTokens + reasoningTokens
		}
		return outputTokens
	}
	if independent {
		return outputTokens
	}
	if reasoningTokens >= outputTokens {
		return 0
	}
	return outputTokens - reasoningTokens
}

// SpeedEligible reports whether a generation sample may contribute to
// throughput estimates.
func SpeedEligible(tokens, genMs int64) bool {
	if tokens < SpeedMinTokens || genMs < SpeedMinGenMs {
		return false
	}
	return tokens*1000 <= genMs*SpeedMaxTokPerSec
}

// speedTokensSQL mirrors GenSpeedTokens for SQL aggregation.
func speedTokensSQL() string {
	return `(CASE
    WHEN protocol = '` + protocol.ProtocolGemini + `' THEN CASE WHEN reasoning_streamed != 0 THEN output_tokens + reasoning_tokens ELSE output_tokens END
    WHEN reasoning_streamed != 0 THEN output_tokens
    ELSE MAX(output_tokens - reasoning_tokens, 0)
  END)`
}

// speedEligibleSQL mirrors SpeedEligible for SQL aggregation.
func speedEligibleSQL() string {
	tokens := speedTokensSQL()
	return fmt.Sprintf(`gen_ms >= %d AND %s >= %d AND %s * 1000 <= gen_ms * %d`,
		SpeedMinGenMs, tokens, SpeedMinTokens, tokens, SpeedMaxTokPerSec)
}
