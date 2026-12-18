package provider

import (
	"math"
	"time"

	"context"
	"net/http"
	"net/url"
	"strings"

	"github.com/lidessen/crabbro/internal/gateway/protocol"
	"github.com/lidessen/crabbro/pkg/api"
)

type xiaomiModule struct{}

func (xiaomiModule) Spec() ProviderSpec {
	return ProviderSpec{
		ID:                "xiaomi",
		DisplayName:       "Xiaomi",
		DefaultBaseURL:    "https://token-plan-cn.xiaomimimo.com/v1",
		DefaultEndpoints:  []string{protocol.ProtocolOpenAIChat, protocol.ProtocolOpenAIResponses},
		PluginAuthMethods: []AuthMethodSpec{{Kind: APIKey}},
		Endpoints: map[string]EndpointDefault{
			protocol.ProtocolAnthropic:       {BaseURL: "https://token-plan-cn.xiaomimimo.com/anthropic"},
			protocol.ProtocolOpenAIChat:      {BaseURL: "https://token-plan-cn.xiaomimimo.com/v1"},
			protocol.ProtocolOpenAIResponses: {BaseURL: "https://token-plan-cn.xiaomimimo.com/v1"},
		},
		Models: map[string]ModelDefault{
			"mimo-v2.6-flash": {
				Tier:          "strong",
				CodingScore:   float64Ptr(0.82),
				ContextWindow: 256000,
				Capabilities:  fullCapabilities(),
			},
			"mimo-v2.6-pro": {
				Tier:          "strong",
				CodingScore:   float64Ptr(0.86),
				ContextWindow: 256000,
				Capabilities:  fullCapabilities(),
			},
		},
	}
}
func (xiaomiModule) Match(t TargetContext) bool { return matchName(t, "xiaomi") }
func (xiaomiModule) ProbeQuota(c context.Context, h *http.Client, t TargetContext, k string) (api.RemoteQuotaJSON, error) {
	if t.BaseURL == "" {
		for _, p := range []string{"openai-chat", "openai-responses"} {
			u, e := url.Parse(t.Endpoints[p])
			if e == nil && u.Scheme == "https" && u.User == nil && strings.HasPrefix(strings.ToLower(u.Hostname()), "token-plan-") && strings.HasSuffix(strings.ToLower(u.Hostname()), ".xiaomimimo.com") {
				t.BaseURL = u.Scheme + "://" + u.Host
				break
			}
		}
	}
	return probeEndpoint(c, h, t, k, "https://token-plan-cn.xiaomimimo.com/v1/platform/token_plan", true, true, parseXiaomiQuota)
}

func parseXiaomiQuota(ctx context.Context, c *http.Client, endpoint, key string, m map[string]any) (RemoteQuota, error) {
	var q RemoteQuota
	// Verified live shape: {"object":"token_plan","plan_code":"standard",
	// "period":{"start_at":...,"end_at":...},
	// "quota":{"total_credits":N,"used_credits":M,"remaining_credits":R},...}
	credits := object(m["quota"])
	total, okTotal := number(credits["total_credits"])
	used, okUsed := number(credits["used_credits"])
	if credits == nil || !okTotal || !okUsed || total <= 0 || used < 0 {
		return q, &SyncFetchError{Primary: parseFetchError("primary")}
	}
	if code, ok := m["plan_code"].(string); ok && code != "" && (key == "" || !strings.Contains(code, key)) {
		q.PlanTier = safe(code)
	}
	pct := math.Min(100, math.Max(0, used/total*100))
	var resetAt *time.Time
	if period := object(m["period"]); period != nil {
		if s, ok := period["end_at"].(string); ok {
			resetAt = shanghaiStamp(s)
		}
	}
	q.Windows = append(q.Windows, QuotaWindow{Name: "Monthly", UsagePct: &pct, ResetAt: resetAt})

	return q, nil
}
