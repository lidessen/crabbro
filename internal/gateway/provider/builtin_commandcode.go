package provider

import (
	"fmt"

	"context"
	"github.com/lidessen/crabbro/pkg/api"
	"net/http"
)

type commandcodeModule struct{}

func (commandcodeModule) Spec() ProviderSpec {
	return ProviderSpec{ID: "commandcode", DisplayName: "CommandCode"}
}
func (commandcodeModule) Match(t TargetContext) bool { return matchName(t, "commandcode") }
func (commandcodeModule) ProbeQuota(c context.Context, h *http.Client, t TargetContext, k string) (api.RemoteQuotaJSON, error) {
	return probeEndpoint(c, h, t, k, "https://api.commandcode.ai/alpha/billing/credits", true, false, parseCommandcodeQuota)
}

func parseCommandcodeQuota(ctx context.Context, client *http.Client, endpoint, key string, m map[string]any) (RemoteQuota, error) {
	var q RemoteQuota
	c := object(m["data"])
	if c == nil {
		c = m
	}
	limits := object(c["windowLimits"])
	for _, entry := range []struct{ k, n string }{{"fiveHour", "5 hours"}, {"weekly", "Weekly"}} {
		if x := object(limits[entry.k]); x != nil {
			q.Windows = append(q.Windows, QuotaWindow{Name: entry.n, UsagePct: percent(x["used"], x["cap"]), ResetAt: timestamp(x["resetAt"])})
		}
	}
	credits := object(c["credits"])
	if credits == nil {
		credits = c
	}
	total, found := number(credits["totalBalance"])
	found = found && total >= 0 && total < 1e12
	if !found {
		total = 0
		for _, k := range []string{"monthlyCredits", "extraUsageBalance", "purchasedCredits", "freeCredits"} {
			if n, ok := number(credits[k]); ok && n >= 0 && n < 1e12 {
				total += n
				found = true
			}
		}
	}
	if found {
		q.Balance = safe(fmt.Sprintf("%.2f credits", total))
	}
	return q, nil
}
