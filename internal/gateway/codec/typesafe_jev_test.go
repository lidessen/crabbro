package codec

import (
	"encoding/json"
	"maps"
	"testing"

	"github.com/lidessen/crabbro/internal/gateway/ir"
	"github.com/lidessen/crabbro/internal/gateway/protocol"
	"github.com/lidessen/crabbro/internal/shared"
)

func TestEncodeDecisionResponseUsage(t *testing.T) {
	for _, tc := range []struct {
		name  string
		usage shared.TokenUsage
		want  map[string]int64
	}{
		{
			name: "all counters",
			usage: shared.TokenUsage{
				InputTokens: 10, OutputTokens: 5, CacheReadTokens: 3,
				CacheWriteTokens: 2, ReasoningTokens: 1,
			},
			want: map[string]int64{
				"input_tokens": 10, "output_tokens": 5, "cached_tokens": 3,
				"cache_creation_input_tokens": 2, "reasoning_tokens": 1, "total_tokens": 21,
			},
		},
		{
			name: "zero counters",
			want: map[string]int64{"input_tokens": 0, "output_tokens": 0},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body, err := EncodeDecisionResponse(&ir.DecisionResponse{Usage: tc.usage})
			if err != nil {
				t.Fatal(err)
			}
			var got struct {
				Usage map[string]int64 `json:"usage"`
			}
			if err := json.Unmarshal(body, &got); err != nil {
				t.Fatal(err)
			}
			if !maps.Equal(got.Usage, tc.want) {
				t.Fatalf("usage = %v, want exactly %v", got.Usage, tc.want)
			}
		})
	}
}

func TestExtractTypeSafeJevUsage(t *testing.T) {
	for _, tc := range []struct {
		body string
		want shared.TokenUsage
	}{
		{`{"usage":{"input_tokens":12,"output_tokens":3}}`, shared.TokenUsage{InputTokens: 12, OutputTokens: 3}},
		{`{"usage":{"inputTokens":12,"outputTokens":3}}`, shared.TokenUsage{InputTokens: 12, OutputTokens: 3}},
		{`{"usage":{"input_tokens":0,"inputTokens":12,"outputTokens":3}}`, shared.TokenUsage{OutputTokens: 3}},
	} {
		if got := ExtractUsageJSON(protocol.ProtocolTypeSafeJev, []byte(tc.body)); got != tc.want {
			t.Errorf("ExtractUsageJSON(%s) = %+v, want %+v", tc.body, got, tc.want)
		}
	}
}
