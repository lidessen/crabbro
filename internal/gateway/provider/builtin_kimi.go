package provider

import (
	"context"
	"net/http"

	"github.com/lidessen/crabbro/internal/gateway/protocol"
	"github.com/lidessen/crabbro/pkg/api"
)

type kimiModule struct{}

func (kimiModule) Spec() ProviderSpec {
	return ProviderSpec{
		ID:                "kimi-code-cn",
		DisplayName:       "Kimi Code China",
		DefaultBaseURL:    "https://api.kimi.com/coding",
		DefaultEndpoints:  []string{protocol.ProtocolAnthropic},
		DefaultModels:     []string{"kimi-k2.5"},
		PluginAuthMethods: []AuthMethodSpec{{Kind: APIKey}},
		Endpoints: map[string]EndpointDefault{
			protocol.ProtocolAnthropic:  {BaseURL: "https://api.kimi.com/coding"},
			protocol.ProtocolOpenAIChat: {BaseURL: "https://api.kimi.com/coding/v1"},
		},
		Models: map[string]ModelDefault{
			"kimi-k2.5": {
				Endpoints: []string{protocol.ProtocolAnthropic},
			},
			"k3.1-pro": {
				Tier:            "strong",
				CodingScore:     float64Ptr(0.89),
				ContextWindow:   1000000,
				MaxOutputTokens: 16384,
				Capabilities:    fullCapabilities(),
			},
			"kimi-for-coding": {
				Tier:          "strong",
				CodingScore:   float64Ptr(0.85),
				ContextWindow: 262144,
				Capabilities:  fullCapabilities(),
			},
		},
	}
}
func (kimiModule) Match(t TargetContext) bool { return matchName(t, "kimi-code-cn") }
func (kimiModule) ProbeQuota(c context.Context, h *http.Client, t TargetContext, k string) (api.RemoteQuotaJSON, error) {
	return probeEndpoint(c, h, t, k, "https://api.kimi.com/coding/v1/usages", true, true, parseKimiCodeCnQuota)
}

func parseKimiCodeCnQuota(ctx context.Context, c *http.Client, endpoint, key string, m map[string]any) (RemoteQuota, error) {
	var q RemoteQuota
	if x := object(m["usage"]); x != nil {
		q.Windows = append(q.Windows, QuotaWindow{Name: "Weekly", UsagePct: percent(x["used"], x["limit"]), ResetAt: timestamp(x["resetTime"])})
	}
	list, _ := m["limits"].([]any)
	for _, item := range list {
		x := object(item)
		window := object(x["window"])
		duration, _ := number(window["duration"])
		if duration == 300 && window["timeUnit"] == "TIME_UNIT_MINUTE" {
			d := object(x["detail"])
			used := d["used"]
			if used == nil {
				used = float64(0)
				if limit, ok := number(d["limit"]); ok {
					if remaining, ok := number(d["remaining"]); ok && remaining >= 0 && remaining <= limit {
						used = limit - remaining
					}
				}
			}
			q.Windows = append([]QuotaWindow{{Name: "5 hours", UsagePct: percent(used, d["limit"]), ResetAt: timestamp(d["resetTime"])}}, q.Windows...)
		}
	}
	return q, nil
}
