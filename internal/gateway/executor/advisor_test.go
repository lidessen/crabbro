package executor

import (
	"encoding/json"
	"testing"

	"github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/gateway/router"
)

func TestAdvisorCandidateOutputLimit(t *testing.T) {
	for _, tc := range []struct {
		name, protocol         string
		model, requested, want int
		wantError              bool
	}{
		{name: "Anthropic model limit", protocol: config.ProtocolAnthropic, model: 128000, want: 128000},
		{name: "different fallback model limit", protocol: config.ProtocolAnthropic, model: 32000, requested: 64000, want: 32000},
		{name: "explicit budget without model metadata", protocol: config.ProtocolAnthropic, requested: 8192, want: 8192},
		{name: "Anthropic requires a budget", protocol: config.ProtocolAnthropic, wantError: true},
		{name: "optional upstream default", protocol: config.ProtocolOpenAIChat},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cand := router.Candidate{EndpointProto: tc.protocol, ModelSpec: &config.ModelSpec{MaxOutputTokens: tc.model}}
			raw, err := advisorCandidateBody(cand, []byte(`{"model":"review"}`), tc.requested)
			if tc.wantError {
				if err == nil {
					t.Fatal("sent a native Anthropic request without a known output budget")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var body struct {
				MaxTokens *int `json:"max_tokens"`
			}
			if err := json.Unmarshal(raw, &body); err != nil {
				t.Fatal(err)
			}
			if tc.want == 0 {
				if body.MaxTokens != nil {
					t.Fatal("overrode the optional upstream output limit")
				}
			} else if body.MaxTokens == nil || *body.MaxTokens != tc.want {
				t.Fatalf("body = %s, want max_tokens = %d", raw, tc.want)
			}
		})
	}
}
