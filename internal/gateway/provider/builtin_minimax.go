package provider

import (
	"context"
	"github.com/lidessen/crabbro/internal/gateway/protocol"
	"github.com/lidessen/crabbro/pkg/api"
	"net/http"
	"strings"
)

type minimaxModule struct{}

func (minimaxModule) Spec() ProviderSpec {
	return ProviderSpec{ID: "minimax-cn", DisplayName: "MiniMax China"}
}
func (minimaxModule) Match(t TargetContext) bool {
	s := strings.ToLower(t.ProviderID + " " + t.PlanID + " " + t.CredentialRef)
	if strings.Contains(s, "minimax") {
		return true
	}
	urls := []string{t.BaseURL}
	for _, u := range t.Endpoints {
		urls = append(urls, u)
	}
	for _, u := range urls {
		u = strings.ToLower(u)
		if strings.Contains(u, "api.minimaxi.com") || strings.Contains(u, "api.minimax.io") {
			return true
		}
	}
	return false
}
func (minimaxModule) AdaptRequest(t TargetContext, b []byte) ([]byte, error) {
	if t.Protocol != protocol.ProtocolAnthropic {
		return b, nil
	}
	return (minimaxAnthropicToolsAdapter{}).AdaptRequest(CompatContext{}, b)
}
func (minimaxModule) ProbeQuota(c context.Context, h *http.Client, t TargetContext, k string) (api.RemoteQuotaJSON, error) {
	if h == nil {
		h = DefaultQuotaHTTPClient()
	}
	base, err := ValidateQuotaBaseURL(t.BaseURL)
	if err != nil {
		return api.RemoteQuotaJSON{}, err
	}
	return fetchMiniMax(c, h, k, base)
}

// fetchMiniMax tries the remains_percent document first and the legacy
// coding_plan counts document second. Both stages retain their own sanitized
// diagnostic (stage, kind, HTTP status) so a stale minimax-cn snapshot says
// exactly which endpoint rejected the sync and whether it was transport,
// HTTP, or parse-level.
func fetchMiniMax(ctx context.Context, c *http.Client, key, base string) (RemoteQuota, error) {
	var q RemoteQuota
	primary, primaryErr := fetchJSON(ctx, c, overrideOrigin(minimaxRemainsPercent, base), key, true)
	if primaryErr == nil && parseMiniMaxQuota(&q, primary) > 0 {
		finalizeMiniMaxQuota(&q)
		return q, nil
	}
	legacy, legacyErr := fetchJSON(ctx, c, overrideOrigin(minimaxLegacyRemains, base), key, true)
	if legacyErr == nil && parseMiniMaxQuota(&q, legacy) > 0 {
		finalizeMiniMaxQuota(&q)
		return q, nil
	}
	primaryFailure := parseFetchError("primary")
	if primaryErr != nil {
		primaryFailure = stageFetchError("primary", primaryErr)
	}
	fallbackFailure := parseFetchError("fallback")
	if legacyErr != nil {
		fallbackFailure = stageFetchError("fallback", legacyErr)
	}
	return q, &SyncFetchError{Primary: primaryFailure, Fallback: fallbackFailure}
}

func finalizeMiniMaxQuota(q *RemoteQuota) {
	if q == nil || len(q.Windows) == 0 {
		return
	}
	q.UsagePct = q.Windows[0].UsagePct
	if q.ResetAt == nil {
		q.ResetAt = q.Windows[0].ResetAt
	}
}

func miniMaxPercent(v any) (float64, bool) {
	if s, ok := v.(string); ok {
		v = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(s), "%"))
	}
	return number(v)
}

// parseMiniMaxQuota reads one MiniMax token-plan document into quota windows
// and reports how many windows were parsed. Both endpoint shapes carry a
// model_remains[] row for the "general" plan; the remains_percent document
// reports current_interval_/current_weekly_ {used,total,remaining}_percent
// plus end_time/weekly_end_time reset stamps, while the legacy coding_plan
// document reports the same windows as total_count/usage_count pairs
// (usage_count being the still-remaining count). Each window prefers the
// percentage triple and falls back to the legacy counts.
func parseMiniMaxQuota(q *RemoteQuota, m map[string]any) int {
	rows, _ := m["model_remains"].([]any)
	parsed := 0
	for _, row := range rows {
		x := object(row)
		if x["model_name"] != "general" {
			continue
		}
		for _, entry := range []struct{ prefix, resetKey, name string }{
			{"current_interval", "end_time", "5 hours"},
			{"current_weekly", "weekly_end_time", "Weekly"},
		} {
			var pct *float64
			if v, ok := miniMaxPercent(x[entry.prefix+"_used_percent"]); ok && v >= 0 && v <= 100 {
				pct = &v
			}
			if pct == nil {
				total, okT := miniMaxPercent(x[entry.prefix+"_total_percent"])
				rem, okR := miniMaxPercent(x[entry.prefix+"_remaining_percent"])
				if okT && okR && total > 0 && rem >= 0 {
					if p := percent(total-rem, total); p != nil {
						pct = p
					}
				}
			}
			if pct == nil {
				if rem, ok := miniMaxPercent(x[entry.prefix+"_remaining_percent"]); ok && rem >= 0 && rem <= 100 {
					used := 100 - rem
					pct = &used
				}
			}
			if pct == nil {
				total, okT := number(x[entry.prefix+"_total_count"])
				remaining, okR := number(x[entry.prefix+"_usage_count"])
				if okT && okR && total > 0 && remaining >= 0 && remaining <= total {
					pct = percent(total-remaining, total)
				}
			}
			if pct == nil {
				continue
			}
			q.Windows = append(q.Windows, QuotaWindow{Name: entry.name, UsagePct: pct, ResetAt: flexStamp(x[entry.resetKey])})
			parsed++
		}
		break
	}
	return parsed
}
