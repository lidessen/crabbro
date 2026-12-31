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
    minRemainingPct: 40
  - plan: "vercel"
    model: "deepseek/deepseek-v4.1-flash"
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

func TestBalancedRouteDeprecationWarningsAndFallbackField(t *testing.T) {
	balancedDeprecated := `
version: 1
id: "worker"
priority: 100
match:
  models: ["worker"]
policy:
  preset: "balanced"
targets:
  - plan: "zcode"
    model: "glm-5.3-flash"
    priority: 10
    weight: 30
  - plan: "minimax-cn"
    model: "MiniMax-M4"
    priority: 180
  - plan: "deepseek"
    model: "deepseek-flash"
    fallback: true
`
	rt, diags := ValidateRouteBytes("worker.yaml", "worker", []byte(balancedDeprecated))
	if rt == nil {
		t.Fatalf("deprecation warnings must not reject route, got diags=%+v", diags)
	}
	if len(diags) != 3 {
		t.Fatalf("got %d warnings, want 3: %+v", len(diags), diags)
	}
	for _, d := range diags {
		if !IsWarningDiagnostic(d) {
			t.Fatalf("expected non-fatal warning diagnostic, got %+v", d)
		}
	}
	if !strings.Contains(diags[2].Message, "priority >= 150") {
		t.Fatalf("expected priority >= 150 warning, got %+v", diags[2])
	}
	if rt.Targets[0].IsFallback() {
		t.Fatalf("priority 10 without fallback must not be treated as fallback")
	}
	if !rt.Targets[1].IsFallback() {
		t.Fatalf("deprecated priority 180 without fallback must alias fallback: true")
	}
	if !rt.Targets[2].IsFallback() || !rt.Targets[2].Fallback {
		t.Fatalf("explicit fallback: true must set Fallback and IsFallback()")
	}

	// Clean balanced route with fallback: true and zero priority/weight emits no diagnostics.
	balancedClean := `
version: 1
id: "worker"
priority: 100
match:
  models: ["worker"]
targets:
  - plan: "zcode"
    model: "glm-5.3-flash"
  - plan: "minimax-cn"
    model: "MiniMax-M4"
    fallback: true
`
	if rt, diags := ValidateRouteBytes("worker.yaml", "worker", []byte(balancedClean)); rt == nil || len(diags) != 0 {
		t.Fatalf("clean balanced route should have zero diagnostics, got rt=%v diags=%+v", rt, diags)
	}

	// strict-failover retains target.priority and target.weight with zero warnings.
	strictRoute := `
version: 1
id: "decision"
priority: 10
match:
  models: ["decision"]
policy:
  preset: "strict-failover"
targets:
  - plan: "google"
    model: "gemini-decision-2"
    priority: 10
    weight: 5
`
	if rt, diags := ValidateRouteBytes("decision.yaml", "decision", []byte(strictRoute)); rt == nil || len(diags) != 0 {
		t.Fatalf("strict-failover route should have zero diagnostics, got rt=%v diags=%+v", rt, diags)
	}

	// Store Draft/Commit/Reload/ListFiles must succeed with non-fatal warnings.
	dir := t.TempDir()
	st := Open(dir)
	planYAML := []byte(`version: 1
id: zcode
credential: zcode_key
endpoints:
  anthropic:
    baseUrl: https://api.example.com/anthropic
models:
  glm-5.3-flash:
    tier: strong
`)
	if err := st.Draft(KindPlan, "zcode", planYAML); err != nil {
		t.Fatal(err)
	}
	if err := st.Commit(KindPlan, "zcode"); err != nil {
		t.Fatal(err)
	}
	warnRouteYAML := []byte(`version: 1
id: worker
priority: 100
match:
  models: ["worker"]
targets:
  - plan: zcode
    model: glm-5.3-flash
    priority: 10
    weight: 25
`)
	if err := st.Draft(KindRoute, "worker", warnRouteYAML); err != nil {
		t.Fatal(err)
	}
	if err := st.Commit(KindRoute, "worker"); err != nil {
		t.Fatalf("Commit must not fail on deprecation warnings: %v", err)
	}
	diags, complete := st.Reload()
	if !complete || len(diags) != 2 {
		t.Fatalf("Reload with deprecation warnings: complete=%v diags=%+v", complete, diags)
	}
	_, statusComplete, err := st.Status()
	if err != nil || !statusComplete {
		t.Fatalf("Status with deprecation warnings: complete=%v err=%v", statusComplete, err)
	}
}
