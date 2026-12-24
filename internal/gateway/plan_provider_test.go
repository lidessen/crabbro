package gateway

import (
	"strings"
	"testing"

	"github.com/lidessen/crabbro/internal/gateway/config"
)

func TestResolvePlanStatusProvider(t *testing.T) {
	tests := []struct {
		name string
		plan *config.Plan
		want string
	}{
		{
			name: "nil plan",
			plan: nil,
			want: "",
		},
		{
			name: "explicit provider metadata reused",
			plan: &config.Plan{
				ID:       "my-ds-1",
				Provider: "  DeepSeek ",
				Endpoints: map[string]*config.EndpointSpec{
					config.ProtocolOpenAIChat: {BaseURL: "https://api.deepseek.com/v1"},
				},
			},
			want: "deepseek",
		},
		{
			name: "explicit builtin alias preserved",
			plan: &config.Plan{
				ID:       "z-prod",
				Provider: "zcode",
			},
			want: "zcode",
		},
		{
			name: "official endpoint host agreement without explicit provider",
			plan: &config.Plan{
				ID: "ds-legacy",
				Endpoints: map[string]*config.EndpointSpec{
					config.ProtocolAnthropic:  {BaseURL: "https://api.deepseek.com/anthropic"},
					config.ProtocolOpenAIChat: {BaseURL: "https://api.deepseek.com/v1"},
				},
			},
			want: "deepseek",
		},
		{
			name: "regional bedrock host without explicit provider",
			plan: &config.Plan{
				ID: "prod-claude",
				Endpoints: map[string]*config.EndpointSpec{
					config.ProtocolAnthropic: {BaseURL: "https://bedrock-runtime.us-east-1.amazonaws.com"},
				},
			},
			want: "bedrock",
		},
		{
			name: "regional vertex host without explicit provider",
			plan: &config.Plan{
				ID: "eu-gemini",
				Endpoints: map[string]*config.EndpointSpec{
					config.ProtocolGemini: {BaseURL: "https://europe-west4-aiplatform.googleapis.com/v1"},
				},
			},
			want: "vertex",
		},
		{
			name: "regional xiaomi host without explicit provider",
			plan: &config.Plan{
				ID: "mimo-sg",
				Endpoints: map[string]*config.EndpointSpec{
					config.ProtocolOpenAIChat: {BaseURL: "https://token-plan-sg.xiaomimimo.com/v1"},
				},
			},
			want: "xiaomi",
		},
		{
			name: "multi-provider endpoint conflict returns empty",
			plan: &config.Plan{
				ID: "anthropic-pro",
				Endpoints: map[string]*config.EndpointSpec{
					config.ProtocolAnthropic:  {BaseURL: "https://api.anthropic.com"},
					config.ProtocolOpenAIChat: {BaseURL: "https://api.openai.com/v1"},
				},
			},
			want: "",
		},
		{
			name: "custom proxy url returns empty",
			plan: &config.Plan{
				ID: "anthropic-pro",
				Endpoints: map[string]*config.EndpointSpec{
					config.ProtocolAnthropic: {BaseURL: "https://proxy.example.com/v1"},
				},
			},
			want: "",
		},
		{
			name: "spoofed host returns empty",
			plan: &config.Plan{
				ID: "openai-direct",
				Endpoints: map[string]*config.EndpointSpec{
					config.ProtocolOpenAIChat: {BaseURL: "https://api.openai.com.evil.com/v1"},
				},
			},
			want: "",
		},
		{
			name: "non-https or credentialed url returns empty",
			plan: &config.Plan{
				ID: "openai-direct",
				Endpoints: map[string]*config.EndpointSpec{
					config.ProtocolOpenAIChat: {BaseURL: "https://user:secret@api.openai.com/v1"},
				},
			},
			want: "",
		},
		{
			name: "http url returns empty",
			plan: &config.Plan{
				ID: "deepseek",
				Endpoints: map[string]*config.EndpointSpec{
					config.ProtocolOpenAIChat: {BaseURL: "http://api.deepseek.com/v1"},
				},
			},
			want: "",
		},
		{
			name: "ip literal returns empty",
			plan: &config.Plan{
				ID: "deepseek",
				Endpoints: map[string]*config.EndpointSpec{
					config.ProtocolOpenAIChat: {BaseURL: "https://127.0.0.1:8443/v1"},
				},
			},
			want: "",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := resolvePlanStatusProvider(tc.plan)
			if got != tc.want {
				t.Fatalf("resolvePlanStatusProvider() = %q, want %q", got, tc.want)
			}
			if strings.Contains(got, "://") || strings.Contains(got, "@") {
				t.Fatalf("provider leaked URL or credentials: %q", got)
			}
		})
	}
}
