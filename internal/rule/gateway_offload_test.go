package rule

import (
	"strings"
	"testing"

	"github.com/lidessen/crabbro/internal/shared"
)

func TestOffloadModelOverridesValidation(t *testing.T) {
	const base = `version: 1
id: offload
on:
  request:
    method: POST
request:
  pipeline:
    - uses: crabbro.gateway-offload
      with:
        protocol: anthropic-messages
        modelOverrides:
          - models: [fast, coding]
            target: fast-route
          - models: [strong]
            target: strong-route
`
	if got := Validate(base, true, nil); len(got) > 0 {
		t.Fatalf("valid mapping: %+v", got)
	}
	for _, doc := range []string{
		base + "        model: default\n",
		base + "        clientModels: [fast]\n",
		strings.Replace(base, "models: [strong]", "models: ['fast[1m]']", 1),
		strings.Replace(base, "models: [strong]", "models: []", 1),
	} {
		if got := Validate(doc, true, nil); len(got) == 0 {
			t.Fatal("accepted an invalid model mapping")
		}
	}
}

func TestGatewayOffloadRuleValidation(t *testing.T) {
	base := `version: 1
id: offload
on:
  request:
    method: POST
request:
  pipeline:
    - uses: crabbro.gateway-offload
      with:
        protocol: responses
        model: plan/model
`
	anthropic := strings.Replace(base, "protocol: responses", "protocol: anthropic-messages", 1)
	for _, tc := range []struct {
		name, script string
		valid        bool
	}{
		{"valid", base, true},
		{"fallback true", base + "        fallbackToUpstream: true\n", true},
		{"fallback false", base + "        fallbackToUpstream: false\n", true},
		{"invalid fallback", base + "        fallbackToUpstream: yes\n", false},
		{"native search model", anthropic + "        webSearchUpstreamModel: claude-haiku-5-5\n", true},
		{"native search on other protocol", base + "        webSearchUpstreamModel: claude-sonnet-5-5\n", false},
		{"native search gateway model", anthropic + "        webSearchUpstreamModel: plan/model\n", false},
		{"native search empty model", anthropic + "        webSearchUpstreamModel: ''\n", false},
		{"count tokens and options", strings.Replace(base, "protocol: responses", "protocol: anthropic-count-tokens", 1) + "        modelMap:\n          'claude-*': route/small\n        preserveClientModel: true\n", true},
		{"empty map key", base + "        modelMap:\n          '': route/small\n", false},
		{"untrimmed map value", base + "        modelMap:\n          'claude-*': ' route/small'\n", false},
		{"non-string map value", base + "        modelMap:\n          'claude-*': 12\n", false},
		{"invalid preserve", base + "        preserveClientModel: yes\n", false},
		{"missing model", strings.Replace(base, "        model: plan/model\n", "", 1), false},
		{"invalid protocol", strings.Replace(base, "protocol: responses", "protocol: unknown", 1), false},
		{"empty model", strings.Replace(base, "model: plan/model", "model: ''", 1), false},
		{"unknown property", base + "        modelOverride: typo\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := NewRuleStore().Create("offload", 1, tc.script)
			if (err == nil) != tc.valid {
				t.Fatalf("validation error = %v", err)
			}
		})
	}
}

func TestGatewayOffloadOptionsReachAction(t *testing.T) {
	script := `version: 1
id: offload
on:
  request:
    method: POST
request:
  pipeline:
    - uses: crabbro.gateway-offload
      with:
        protocol: anthropic-count-tokens
        model: route/default
        modelMap:
          'claude-*': route/small
        preserveClientModel: true
        fallbackToUpstream: true
`
	result := NewRuleEngine().Evaluate(script, &shared.Request{Method: "POST"}, "", shared.DefaultRuleTimeout)
	if result.Error != "" || len(result.Actions) != 1 {
		t.Fatalf("result: %+v", result)
	}
	params := result.Actions[0].Params
	mapping, ok := params["modelMap"].(map[string]string)
	if !ok || mapping["claude-*"] != "route/small" || params["preserveClientModel"] != true || params["fallbackToUpstream"] != true || params["protocol"] != "anthropic-count-tokens" {
		t.Fatalf("params: %+v", params)
	}
}
