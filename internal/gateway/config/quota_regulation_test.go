package config

import (
	"strings"
	"testing"
)

func TestPlanQuotaRegulationConfigValidation(t *testing.T) {
	validWithModelPricing := `
version: 1
id: "openai"
credential: "openai_api_key"
limits:
  reservePct: 20
  windows:
    - name: "Monthly"
      duration: "30d"
      resetSchedule: "monthly"
      maxUsd: 100
      mode: "soft"
endpoints:
  openai-responses:
    baseUrl: "https://api.openai.com/v1"
models:
  - "gpt-6.2-sol"
  - "gpt-6-luna"
modelOverrides:
  gpt-6.2-sol:
    pricing:
      inputPerMillion: 2.5
      outputPerMillion: 10.0
      cacheReadPerMillion: 0.625
  gpt-6-luna:
    pricing:
      inputPerMillion: 0.5
      outputPerMillion: 2.0
`
	plan, diags := ValidatePlanBytes("openai.yaml", "openai", []byte(validWithModelPricing))
	if len(diags) != 0 || plan == nil {
		t.Fatalf("expected valid plan with model pricing, got diags=%+v", diags)
	}
	if plan.Limits.ReservePct == nil || *plan.Limits.ReservePct != 20 {
		t.Fatalf("reservePct = %v, want 20", plan.Limits.ReservePct)
	}
	if len(plan.Limits.Windows) != 1 || plan.Limits.Windows[0].MaxUSD != 100 {
		t.Fatalf("windows = %+v", plan.Limits.Windows)
	}
	if p := plan.Models["gpt-6.2-sol"].Pricing; p == nil || p.InputPerMillion != 2.5 || p.OutputPerMillion != 10.0 || p.CacheReadPerMillion != 0.625 {
		t.Fatalf("gpt-6.2-sol pricing = %+v", p)
	}

	validWithWindowPricing := `
version: 1
id: "credit-plan"
credential: "cred"
limits:
  reservePct: 0
  windows:
    - name: "Monthly"
      duration: "30d"
      resetSchedule: "monthly"
      maxUsd: 50
      pricing:
        inputPerMillion: 1.0
        outputPerMillion: 4.0
endpoints:
  anthropic:
    baseUrl: "https://example.com"
models:
  m1:
    tier: "strong"
`
	plan2, diags2 := ValidatePlanBytes("credit-plan.yaml", "credit-plan", []byte(validWithWindowPricing))
	if len(diags2) != 0 || plan2 == nil {
		t.Fatalf("expected valid plan with window pricing, got diags=%+v", diags2)
	}
	if plan2.Limits.ReservePct == nil || *plan2.Limits.ReservePct != 0 {
		t.Fatalf("reservePct = %v, want 0", plan2.Limits.ReservePct)
	}

	invalidCases := []struct {
		name     string
		yaml     string
		wantText string
	}{
		{
			name: "maxUsd without pricing",
			yaml: `
version: 1
id: "bad-usd"
credential: "cred"
limits:
  windows:
    - duration: "30d"
      maxUsd: 100
endpoints:
  anthropic:
    baseUrl: "https://example.com"
models:
  m1: {}
`,
			wantText: "pricing",
		},
		{
			name: "reservePct above 95",
			yaml: `
version: 1
id: "bad-reserve"
credential: "cred"
limits:
  reservePct: 96
endpoints:
  anthropic:
    baseUrl: "https://example.com"
models:
  m1: {}
`,
			wantText: "",
		},
		{
			name: "negative pricing",
			yaml: `
version: 1
id: "bad-pricing"
credential: "cred"
limits:
  windows:
    - duration: "30d"
      maxUsd: 100
      pricing:
        inputPerMillion: -1
endpoints:
  anthropic:
    baseUrl: "https://example.com"
models:
  m1: {}
`,
			wantText: "",
		},
	}
	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			p, diags := ValidatePlanBytes(tc.name+".yaml", "", []byte(tc.yaml))
			if p != nil || len(diags) == 0 {
				t.Fatalf("expected validation failure for %s", tc.name)
			}
			if tc.wantText != "" {
				found := false
				for _, d := range diags {
					if strings.Contains(strings.ToLower(d.Message), tc.wantText) {
						found = true
						break
					}
				}
				if !found {
					t.Fatalf("diags %+v missing %q", diags, tc.wantText)
				}
			}
		})
	}
}

func TestRouteTargetMinRemainingPctValidation(t *testing.T) {
	validRoute := `
version: 1
id: "worker"
priority: 100
match:
  models: ["worker"]
targets:
  - plan: "zcode"
    model: "glm-5.3-flash"
    priority: 10
    minRemainingPct: 40
  - plan: "vercel"
    model: "deepseek/deepseek-v4.1-flash"
    priority: 8
    minRemainingPct: 0
`
	rt, diags := ValidateRouteBytes("worker.yaml", "worker", []byte(validRoute))
	if len(diags) != 0 || rt == nil {
		t.Fatalf("expected valid route, got diags=%+v", diags)
	}
	if rt.Targets[0].MinRemainingPct == nil || *rt.Targets[0].MinRemainingPct != 40 {
		t.Fatalf("target[0].MinRemainingPct = %v, want 40", rt.Targets[0].MinRemainingPct)
	}
	if rt.Targets[1].MinRemainingPct == nil || *rt.Targets[1].MinRemainingPct != 0 {
		t.Fatalf("target[1].MinRemainingPct = %v, want 0", rt.Targets[1].MinRemainingPct)
	}

	invalidRoute := `
version: 1
id: "worker"
match:
  models: ["worker"]
targets:
  - plan: "zcode"
    model: "glm-5.3-flash"
    minRemainingPct: 99
`
	if rt, diags := ValidateRouteBytes("worker.yaml", "worker", []byte(invalidRoute)); rt != nil || len(diags) == 0 {
		t.Fatalf("expected validation error for minRemainingPct=99")
	}
}
