package provider

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"github.com/lidessen/crabbro/internal/gateway/protocol"
	"github.com/lidessen/crabbro/pkg/api"
)

const (
	zenmuxSubscriptionDetail = "https://zenmux.ai/api/v1/management/subscription/detail"
	zenmuxPaygBalance        = "https://zenmux.ai/api/v1/management/payg/balance"
)

var isoCurrencyCode = regexp.MustCompile(`^[A-Z]{3}$`)

type zenmuxModule struct{}

func (zenmuxModule) Spec() ProviderSpec {
	return ProviderSpec{
		ID:                "zenmux",
		DisplayName:       "ZenMux",
		PluginAuthMethods: []AuthMethodSpec{{Kind: APIKey}},
		Endpoints: map[string]EndpointDefault{
			protocol.ProtocolAnthropic:  {BaseURL: "https://zenmux.ai/api/anthropic", Headers: crabbroUserAgentHeaders()},
			protocol.ProtocolOpenAIChat: {BaseURL: "https://zenmux.ai/api/v1", Headers: crabbroUserAgentHeaders()},
		},
	}
}
func (zenmuxModule) Match(t TargetContext) bool {
	return !matchName(t, "zenmux-jev") && matchName(t, "zenmux")
}
func (zenmuxModule) ProbeQuota(c context.Context, h *http.Client, t TargetContext, k string) (api.RemoteQuotaJSON, error) {
	if h == nil {
		h = DefaultQuotaHTTPClient()
	}
	base, err := ValidateQuotaBaseURL(t.BaseURL)
	if err != nil {
		return api.RemoteQuotaJSON{}, err
	}
	return fetchZenmux(c, h, k, base)
}

func isHTTPStatus(err error, status int) bool {
	var ff *fetchFailure
	return errors.As(err, &ff) && ff.class == "http" && ff.status == status
}

func fetchZenmux(ctx context.Context, c *http.Client, key, base string) (RemoteQuota, error) {
	var q RemoteQuota

	subDoc, subErr := fetchJSON(ctx, c, overrideOrigin(zenmuxSubscriptionDetail, base), key, true)
	if subErr == nil {
		if subQ, err := parseZenmuxQuota(ctx, c, zenmuxSubscriptionDetail, key, subDoc); err == nil && len(subQ.Windows) > 0 {
			FinalizeQuotaWindows(&subQ)
			return subQ, nil
		}
	}

	paygDoc, paygErr := fetchJSON(ctx, c, overrideOrigin(zenmuxPaygBalance, base), key, true)
	if paygErr == nil {
		if bal, ok := parseZenmuxPaygBalance(paygDoc); ok {
			q.Balance = bal
			return q, nil
		}
	}

	if isHTTPStatus(subErr, http.StatusForbidden) || isHTTPStatus(paygErr, http.StatusForbidden) {
		return q, SanitizedMessageError{"zenmux key lacks management scope (HTTP 403)"}
	}

	primaryFailure := parseFetchError("primary")
	if subErr != nil {
		primaryFailure = stageFetchError("primary", subErr)
	}
	fallbackFailure := parseFetchError("fallback")
	if paygErr != nil {
		fallbackFailure = stageFetchError("fallback", paygErr)
	}
	return q, &SyncFetchError{Primary: primaryFailure, Fallback: fallbackFailure}
}

func parseZenmuxQuota(ctx context.Context, c *http.Client, endpoint, key string, m map[string]any) (RemoteQuota, error) {
	var q RemoteQuota
	if m["success"] != true {
		return q, &SyncFetchError{Primary: parseFetchError("primary")}
	}
	d := object(m["data"])
	if tier, ok := object(d["plan"])["tier"].(string); ok && !strings.Contains(tier, key) {
		q.PlanTier = safe(tier)
	}
	for _, entry := range []struct{ key, name string }{{"quota_5_hour", "5 hours"}, {"quota_7_day", "Weekly"}} {
		if x := object(d[entry.key]); x != nil {
			if pct := percent(x["used_flows"], x["max_flows"]); pct != nil {
				q.Windows = append(q.Windows, QuotaWindow{Name: entry.name, UsagePct: pct})
			}
		}
	}

	return q, nil
}

func parseZenmuxPaygBalance(m map[string]any) (string, bool) {
	if m["success"] != true {
		return "", false
	}
	d := object(m["data"])
	if d == nil {
		return "", false
	}
	total, ok := number(d["total_credits"])
	if !ok || total < 0 || total >= 1e12 {
		sum := 0.0
		found := false
		for _, k := range []string{"top_up_credits", "bonus_credits"} {
			if n, ok2 := number(d[k]); ok2 && n >= 0 && n < 1e12 {
				sum += n
				found = true
			}
		}
		if !found {
			return "", false
		}
		total = sum
	}
	currency := ""
	if raw, ok := d["currency"].(string); ok {
		currency = strings.ToUpper(strings.TrimSpace(raw))
	}
	var formatted string
	switch {
	case currency == "" || currency == "USD":
		formatted = fmt.Sprintf("$%.2f", total)
	case isoCurrencyCode.MatchString(currency):
		formatted = fmt.Sprintf("%s %.2f", currency, total)
	default:
		formatted = fmt.Sprintf("$%.2f", total)
	}
	out := safe(formatted)
	return out, out != ""
}
