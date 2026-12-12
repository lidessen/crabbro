package rule

import (
	"strings"
	"testing"

	"github.com/lidessen/crabbro/internal/gateway/config"
)

func TestPlanOffloadRuleCompatibility(t *testing.T) {
	disabled := false
	plan := &config.Plan{
		ID:     strings.Repeat("a", 48),
		Models: map[string]*config.ModelSpec{"local": {}},
		Offload: []config.PlanOffloadSpec{
			{
				ID: strings.Repeat("b", 32), Protocol: "responses", Model: "local",
				ClientModels: []string{"client"}, ModelMap: map[string]string{"client": "${{ request.model }}"},
				PreserveClientModel: &disabled,
			},
			{
				Protocol: "anthropic-messages", WebSearchUpstreamModel: "claude-search",
				ModelOverrides: []config.PlanOffloadModelOverride{{Models: []string{"client[4k]"}, Target: "local"}},
				Match:          &config.PlanOffloadMatch{Method: "post", Host: "*.example.com", Path: "/v1/messages", PathPrefix: "/v1/"},
			},
			{
				Enabled: &disabled, FailureMode: "fail-open", Protocol: "anthropic-count-tokens",
				Model: "${{ !(request.model == \"client\") || vars.targets[0] }}", FallbackToUpstream: &disabled,
				FallbackUpstreamModel: "claude-original",
				FallbackToUpstreamOn:  []string{"gateway_unavailable", "routing_unavailable", "upstream_unavailable"},
			},
		},
	}
	rules, err := config.BuildOffloadRules(plan)
	if err != nil {
		t.Fatal(err)
	}
	if len(rules) != len(plan.Offload) {
		t.Fatalf("generated %d rules, want %d", len(rules), len(plan.Offload))
	}
	for _, r := range rules {
		t.Run(string(r.ID), func(t *testing.T) {
			if _, err := ParseYAML(r.Script); err != nil {
				t.Fatal(err)
			}
			if diagnostics := Validate(r.Script, true, nil); len(diagnostics) != 0 {
				t.Fatalf("unexpected diagnostics: %+v", diagnostics)
			}
		})
	}
}
