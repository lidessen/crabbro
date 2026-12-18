package provider

import (
	"context"
	"net/http"

	"github.com/lidessen/crabbro/internal/gateway/protocol"
	"github.com/lidessen/crabbro/pkg/api"
)

type opencodeModule struct{}

func opencodeHeaders() map[string]string {
	return map[string]string{
		"User-Agent":         "opencode/latest/2.2.5/cli",
		"x-opencode-client":  "cli",
		"x-opencode-project": "0123456789abcdef0123456789abcdef01234567",
		"x-opencode-session": "ses_crabbro_workcells_main",
		"x-session-id":       "ses_crabbro_workcells_main",
		"x-session-affinity": "ses_crabbro_workcells_main",
	}
}

func (opencodeModule) Spec() ProviderSpec {
	return ProviderSpec{
		ID:                "opencode-go",
		DisplayName:       "OpenCode Go",
		DefaultModels:     []string{"glm-5.4", "deepseek-v4.1-flash"},
		PluginAuthMethods: []AuthMethodSpec{{Kind: APIKey}},
		Endpoints: map[string]EndpointDefault{
			protocol.ProtocolAnthropic:       {BaseURL: "https://opencode.ai/inference/go/anthropic", Headers: opencodeHeaders()},
			protocol.ProtocolOpenAIChat:      {BaseURL: "https://opencode.ai/inference/go/openai/v1", Headers: opencodeHeaders()},
			protocol.ProtocolOpenAIResponses: {BaseURL: "https://opencode.ai/inference/go/openai/v1", Headers: opencodeHeaders()},
			protocol.ProtocolGemini:          {BaseURL: "https://opencode.ai/inference/go/google/v1beta", Headers: opencodeHeaders()},
		},
		Models: map[string]ModelDefault{
			"glm-5.4": {
				Tier:            "frontier",
				CodingScore:     float64Ptr(0.9),
				ContextWindow:   200000,
				MaxOutputTokens: 32768,
				Capabilities:    fullCapabilities(),
			},
			"kimi-k3.1-pro": {
				Tier:            "frontier",
				CodingScore:     float64Ptr(0.9),
				ContextWindow:   1000000,
				MaxOutputTokens: 32768,
				Capabilities:    fullCapabilities(),
			},
			"minimax-m4": {
				Tier:            "strong",
				CodingScore:     float64Ptr(0.91),
				ContextWindow:   1000000,
				MaxOutputTokens: 32768,
				Capabilities:    fullCapabilities(),
			},
			"qwen4-max": {
				Tier:            "frontier",
				CodingScore:     float64Ptr(0.9),
				ContextWindow:   1000000,
				MaxOutputTokens: 32768,
				Capabilities:    fullCapabilities(),
			},
			"deepseek-v4.1-flash": {
				Tier:          "strong",
				CodingScore:   float64Ptr(0.9),
				ContextWindow: 1000000,
				Capabilities:  fullCapabilities(),
			},
			"glm-5.3-flash": {
				Tier:          "strong",
				CodingScore:   float64Ptr(0.87),
				ContextWindow: 1000000,
				Capabilities:  fullCapabilities(),
			},
			"mimo-v2.6-flash": {
				Tier:          "strong",
				CodingScore:   float64Ptr(0.82),
				ContextWindow: 256000,
				Capabilities:  fullCapabilities(),
			},
		},
	}
}
func (opencodeModule) Match(t TargetContext) bool { return matchName(t, "opencode-go") }
func (opencodeModule) ProbeQuota(c context.Context, h *http.Client, t TargetContext, k string) (api.RemoteQuotaJSON, error) {
	return probeEndpoint(c, h, t, k, "https://opencode.ai/zen/go/v1/usage", true, true, parseOpencodeGoQuota)
}

func parseOpencodeGoQuota(ctx context.Context, c *http.Client, endpoint, key string, m map[string]any) (RemoteQuota, error) {
	var q RemoteQuota
	u := object(m["usage"])
	for _, entry := range []struct{ key, name string }{{"rolling", "5 hours"}, {"weekly", "Weekly"}, {"monthly", "Monthly"}} {
		if x := object(u[entry.key]); x != nil {
			if n, ok := number(x["percent"]); ok && n >= 0 && n <= 100 {
				q.Windows = append(q.Windows, QuotaWindow{Name: entry.name, UsagePct: &n, ResetAt: timestamp(x["resetsAt"])})
			}
		}
	}
	return q, nil
}
