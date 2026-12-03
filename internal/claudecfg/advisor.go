package claudecfg

import (
	"context"
	"strings"

	"github.com/lidessen/crabbro/internal/rule"
	"github.com/lidessen/crabbro/pkg/client"
)

// Infer an advisor only for an unambiguous Worker messages target.
func configuredAdvisor(ctx context.Context, c *client.Client) (string, error) {
	rules, err := c.ListRules(ctx)
	if err != nil {
		return "", err
	}
	targets := map[string]bool{}
	for _, r := range rules {
		if !r.Enabled {
			continue
		}
		doc, err := rule.ParseYAML(r.Script)
		if err != nil || doc.Request == nil || doc.On.Request == nil || doc.On.Request.Host != "api.anthropic.com" {
			continue
		}
		workerTargets(doc.Request.Pipeline, targets)
	}
	if len(targets) != 1 {
		return "", nil
	}
	routes, err := c.ListGatewayRoutes(ctx)
	if err != nil {
		return "", err
	}
	for _, rt := range routes {
		if rt.Enabled && (targets[rt.ID] || targets["route/"+rt.ID]) && len(rt.AdvisorModels) == 1 {
			return rt.AdvisorModels[0], nil
		}
	}
	return "", nil
}

func workerTargets(stages []rule.Stage, targets map[string]bool) {
	for _, st := range stages {
		if st.Select != nil {
			for _, branch := range st.Select.Cases {
				workerTargets(branch.Pipeline, targets)
			}
			if st.Select.Default != nil {
				workerTargets(st.Select.Default.Pipeline, targets)
			}
		}
		if st.Uses != "crabbro.gateway-offload" || st.With["protocol"] != "anthropic-messages" {
			continue
		}
		if groups, ok := st.With["modelOverrides"].([]any); ok {
			for _, g := range groups {
				group, _ := g.(map[string]any)
				addWorkerTarget(group["models"], group["target"], targets)
			}
		} else {
			addWorkerTarget(st.With["clientModels"], st.With["model"], targets)
		}
	}
}

func addWorkerTarget(models, target any, targets map[string]bool) {
	list, _ := models.([]any)
	name, _ := target.(string)
	for _, m := range list {
		if m == workerModel && strings.TrimSpace(name) != "" {
			targets[name] = true
		}
	}
}
