package provider

import (
	"context"
	"math"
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
		PluginAuthMethods: []AuthMethodSpec{{Kind: APIKey}},
		Endpoints: map[string]EndpointDefault{
			protocol.ProtocolAnthropic:  {BaseURL: "https://api.kimi.com/coding"},
			protocol.ProtocolOpenAIChat: {BaseURL: "https://api.kimi.com/coding/v1"},
		},
	}
}
func (kimiModule) Match(t TargetContext) bool { return matchName(t, "kimi-code-cn") }
func (kimiModule) ProbeQuota(c context.Context, h *http.Client, t TargetContext, k string) (api.RemoteQuotaJSON, error) {
	return probeEndpoint(c, h, t, k, "https://api.kimi.com/coding/v1/usages", true, true, parseKimiCodeCnQuota)
}

func kimiWindowUsagePct(d map[string]any) *float64 {
	if d == nil {
		return nil
	}
	if d["used"] != nil {
		return percent(d["used"], d["limit"])
	}
	limit, ok := number(d["limit"])
	if !ok || limit <= 0 {
		return nil
	}
	used := float64(0)
	if remaining, ok := number(d["remaining"]); ok && remaining >= 0 && remaining <= limit {
		used = limit - remaining
	}
	return percent(used, limit)
}

func parseKimiCodeCnQuota(ctx context.Context, c *http.Client, endpoint, key string, m map[string]any) (RemoteQuota, error) {
	var q RemoteQuota
	if x := object(m["usage"]); x != nil {
		q.Windows = append(q.Windows, QuotaWindow{
			Name:     "Weekly",
			UsagePct: kimiWindowUsagePct(x),
			ResetAt:  timestamp(x["resetTime"]),
		})
	}
	hasFiveHour := false
	list, _ := m["limits"].([]any)
	for _, item := range list {
		x := object(item)
		window := object(x["window"])
		duration, _ := number(window["duration"])
		if duration == 300 && window["timeUnit"] == "TIME_UNIT_MINUTE" {
			d := object(x["detail"])
			q.Windows = append([]QuotaWindow{{
				Name:     "5 hours",
				UsagePct: kimiWindowUsagePct(d),
				ResetAt:  timestamp(d["resetTime"]),
			}}, q.Windows...)
			hasFiveHour = true
		}
	}
	if usages := object(m["usages"]); usages != nil {
		if !hasFiveHour {
			if five := object(usages["limit_5h"]); five != nil {
				if ratio, ok := number(five["used_ratio"]); ok && ratio >= 0 {
					pct := math.Min(100, ratio*100)
					q.Windows = append([]QuotaWindow{{
						Name:     "5 hours",
						UsagePct: &pct,
						ResetAt:  timestamp(five["reset_time"]),
					}}, q.Windows...)
				}
			}
		}
		if monthly := object(usages["limit_month_total"]); monthly != nil {
			if ratio, ok := number(monthly["used_ratio"]); ok && ratio >= 0 {
				pct := math.Min(100, ratio*100)
				q.Windows = append(q.Windows, QuotaWindow{
					Name:     "Monthly",
					UsagePct: &pct,
					ResetAt:  timestamp(monthly["reset_time"]),
				})
			}
		}
	}
	return q, nil
}
