package provider

import (
	"context"
	"github.com/lidessen/crabbro/pkg/api"
	"net/http"
)

type opencodeModule struct{}

func (opencodeModule) Spec() ProviderSpec {
	return ProviderSpec{
		ID:                "opencode-go",
		DisplayName:       "OpenCode Go",
		DefaultModels:     []string{"glm-5.4", "deepseek-v4.1-flash"},
		PluginAuthMethods: []AuthMethodSpec{{Kind: APIKey}},
		Models: map[string]ModelDefault{
			"glm-5.4":           {},
			"deepseek-v4.1-flash": {},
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
