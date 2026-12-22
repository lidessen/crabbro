package provider

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/lidessen/crabbro/internal/gateway/protocol"
	"github.com/lidessen/crabbro/pkg/api"
)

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
	q, err := probeEndpoint(c, h, t, k, "https://zenmux.ai/api/v1/management/subscription/detail", true, true, parseZenmuxQuota)
	var se *SyncFetchError
	if errors.As(err, &se) && se.Primary != nil && se.Primary.Kind == "http" && se.Primary.Status == http.StatusForbidden {
		return q, SanitizedMessageError{"zenmux key lacks management scope (HTTP 403)"}
	}
	return q, err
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
