package gatewayview

import (
	"slices"
	"testing"

	"github.com/lidessen/crabbro/pkg/api"
)

func TestDescribeOffloadRulesFrameModelMapAndClaudeHost(t *testing.T) {
	frameRule := api.Rule{
		ID:      "ws-offload",
		Name:    "WS Offload",
		Enabled: true,
		Script: `version: 1
id: ws-offload
on:
  request:
    host: api.openai.com
    path: /v1/realtime
frame:
  pipeline:
    - uses: crabbro.gateway-offload
      with:
        protocol: responses
        model: coding-default
        modelMap:
          'gpt-4o-*': coding-fast
`,
	}
	customHostAnthropic := api.Rule{
		ID:      "custom-anthropic",
		Name:    "Custom Host",
		Enabled: true,
		Script: `version: 1
id: custom-anthropic
on:
  request:
    method: POST
    host: proxy.internal.example
    path: /v1/messages
request:
  pipeline:
    - uses: crabbro.gateway-offload
      with:
        protocol: anthropic-messages
        model: custom/model
`,
	}

	got := DescribeOffloadRules([]api.Rule{frameRule, customHostAnthropic})
	if len(got) != 2 {
		t.Fatalf("got %d rules, want 2: %+v", len(got), got)
	}
	if got[0].ID != "ws-offload" || !slices.Equal(got[0].Targets, []string{"coding-default", "coding-fast"}) {
		t.Fatalf("frame rule parsed unexpectedly: %+v", got[0])
	}
	if got[1].ID != "custom-anthropic" || got[1].UsesClaude {
		t.Fatalf("custom non-Anthropic host should not require Claude Code setup: %+v", got[1])
	}
}
