package router

import (
	"context"
	"math"
	"path/filepath"
	"testing"
	"time"

	"github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/gateway/ledger"
	"github.com/lidessen/crabbro/internal/gateway/quota"
	"github.com/lidessen/crabbro/pkg/api"
)

// portfolioFixture reproduces the user's real 7-plan coding/decision portfolio
// (vercel, openai, zcode, minimax-cn, opencode-go, kimi-code-cn, commandcode,
// plus google for decisions and deepseek/zenmux as pay-per-token emergency
// fallbacks) across all production routes and priorities.
type portfolioFixture struct {
	router *Router
	snap   *config.Snapshot
	ledger *ledger.Store
	quotas quotaFixture
	now    time.Time
}

func f64Ptr(v float64) *float64 { return &v }

func newPortfolioFixture(t *testing.T) *portfolioFixture {
	t.Helper()
	// Mid-month reference clock: 2026-12-16 12:00 UTC (~15 days into December,
	// 31 days before Vercel's 2027-01-16 expiry unless adjusted per scenario).
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)

	ldg, err := ledger.Open(filepath.Join(t.TempDir(), "usage.db"), 30*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ldg.Close() })

	mkEP := func(protos ...string) map[string]*config.EndpointSpec {
		m := make(map[string]*config.EndpointSpec, len(protos))
		for _, p := range protos {
			m[p] = &config.EndpointSpec{BaseURL: "https://api.example.com/" + p}
		}
		return m
	}
	mkModel := func(tier string, score float64, pricing *config.TokenPricing, eps ...string) *config.ModelSpec {
		return &config.ModelSpec{
			Endpoints:       eps,
			Tier:            tier,
			CodingScore:     f64Ptr(score),
			ContextWindow:   200000,
			MaxOutputTokens: 16384,
			Pricing:         pricing,
			Capabilities: config.Capabilities{
				Tools:            true,
				Thinking:         true,
				StructuredOutput: true,
			},
		}
	}

	plans := map[string]*config.Plan{
		"vercel": {
			ID:         "vercel",
			Credential: "vercel_api_key",
			Billing: &api.PlanBilling{
				Kind:      api.BillingKindTokenPass,
				Cycle:     api.BillingCycleOneTime,
				Allowance: api.BillingAllowanceExpiring,
				ExpiresAt: now.Add(15 * 24 * time.Hour).Format(time.RFC3339),
			},
			Limits:    config.LimitsSpec{Concurrency: 8},
			Endpoints: mkEP(config.ProtocolAnthropic, config.ProtocolOpenAIChat),
			Models: map[string]*config.ModelSpec{
				"deepseek/deepseek-v4.1-flash": mkModel(config.TierStrong, 0.88, nil),
			},
		},
		"openai": {
			ID:         "openai",
			Credential: "openai_api_key",
			Billing: &api.PlanBilling{
				Kind:      api.BillingKindCredit,
				Cycle:     api.BillingCycleMonthly,
				Allowance: api.BillingAllowanceRecurring,
			},
			Limits: config.LimitsSpec{
				Concurrency: 8,
				ReservePct:  f64Ptr(20),
				Windows: []config.WindowSpec{{
					Name:          "Monthly",
					Duration:      "30d",
					ResetSchedule: "monthly",
					MaxUSD:        100,
					Mode:          "soft",
				}},
			},
			Endpoints: mkEP(config.ProtocolOpenAIResponses, config.ProtocolOpenAIDecisions),
			Models: map[string]*config.ModelSpec{
				"gpt-6.2-sol": mkModel(config.TierStrong, 0.94, &config.TokenPricing{
					InputPerMillion:     2.5,
					OutputPerMillion:    10.0,
					CacheReadPerMillion: 0.625,
				}, config.ProtocolOpenAIResponses),
				"gpt-6-luna": mkModel(config.TierFast, 0.80, &config.TokenPricing{
					InputPerMillion:  0.5,
					OutputPerMillion: 2.0,
				}, config.ProtocolOpenAIDecisions),
			},
		},
		"zcode": {
			ID:         "zcode",
			Credential: "zcode_api_key",
			Billing: &api.PlanBilling{
				Kind:      api.BillingKindSubscription,
				Cycle:     api.BillingCycleMonthly,
				Allowance: api.BillingAllowanceRecurring,
			},
			Limits:    config.LimitsSpec{Concurrency: 8},
			Endpoints: mkEP(config.ProtocolAnthropic),
			Models: map[string]*config.ModelSpec{
				"glm-5.4":       mkModel(config.TierFrontier, 0.92, nil),
				"glm-5.3-flash": mkModel(config.TierStrong, 0.86, nil),
			},
		},
		"minimax-cn": {
			ID:         "minimax-cn",
			Credential: "minimax_cn_api_key",
			Billing: &api.PlanBilling{
				Kind:      api.BillingKindSubscription,
				Cycle:     api.BillingCycleMonthly,
				Allowance: api.BillingAllowanceRecurring,
			},
			Limits:    config.LimitsSpec{Concurrency: 8},
			Endpoints: mkEP(config.ProtocolAnthropic),
			Models: map[string]*config.ModelSpec{
				"MiniMax-M4": mkModel(config.TierStrong, 0.89, nil),
			},
		},
		"opencode-go": {
			ID:         "opencode-go",
			Credential: "opencode_go_api_key",
			Billing: &api.PlanBilling{
				Kind:      api.BillingKindSubscription,
				Cycle:     api.BillingCycleMonthly,
				Allowance: api.BillingAllowanceRecurring,
			},
			Limits:    config.LimitsSpec{Concurrency: 8},
			Endpoints: mkEP(config.ProtocolAnthropic, config.ProtocolOpenAIChat),
			Models: map[string]*config.ModelSpec{
				"glm-5.4":             mkModel(config.TierFrontier, 0.92, nil),
				"kimi-k3.1-pro":       mkModel(config.TierFrontier, 0.91, nil),
				"minimax-m4":          mkModel(config.TierStrong, 0.89, nil),
				"deepseek-v4.1-flash": mkModel(config.TierStrong, 0.88, nil),
				"glm-5.3-flash":       mkModel(config.TierStrong, 0.86, nil),
			},
		},
		"kimi-code-cn": {
			ID:         "kimi-code-cn",
			Credential: "kimi_code_cn_api_key",
			Billing: &api.PlanBilling{
				Kind:      api.BillingKindSubscription,
				Cycle:     api.BillingCycleMonthly,
				Allowance: api.BillingAllowanceRecurring,
			},
			Limits:    config.LimitsSpec{Concurrency: 8},
			Endpoints: mkEP(config.ProtocolAnthropic),
			Models: map[string]*config.ModelSpec{
				"k3.1-pro": mkModel(config.TierFrontier, 0.91, nil),
			},
		},
		"commandcode": {
			ID:         "commandcode",
			Credential: "commandcode_api_key",
			Billing: &api.PlanBilling{
				Kind:      api.BillingKindSubscription,
				Cycle:     api.BillingCycleMonthly,
				Allowance: api.BillingAllowanceRecurring,
			},
			Limits:    config.LimitsSpec{Concurrency: 8},
			Endpoints: mkEP(config.ProtocolAnthropic, config.ProtocolOpenAIChat),
			Models: map[string]*config.ModelSpec{
				"claude-sonnet-5-5":            mkModel(config.TierFrontier, 0.95, nil, config.ProtocolAnthropic),
				"deepseek/deepseek-v4.1-flash": mkModel(config.TierStrong, 0.88, nil, config.ProtocolOpenAIChat),
				"z-ai/glm-5.3-flash":           mkModel(config.TierStrong, 0.86, nil, config.ProtocolOpenAIChat),
				"moonshotai/Kimi-K3.1-Pro":     mkModel(config.TierFrontier, 0.91, nil, config.ProtocolOpenAIChat),
			},
		},
		"google": {
			ID:         "google",
			Credential: "google_api_key",
			Limits:     config.LimitsSpec{Concurrency: 8},
			Endpoints:  mkEP(config.ProtocolGeminiDecisions),
			Models: map[string]*config.ModelSpec{
				"gemini-decision-2": mkModel(config.TierFast, 0.85, nil, config.ProtocolGeminiDecisions),
			},
		},
		"zenmux": {
			ID:         "zenmux",
			Credential: "zenmux_api_key",
			Billing: &api.PlanBilling{
				Kind:      api.BillingKindPayAsYouGo,
				Cycle:     api.BillingCycleUsage,
				Allowance: api.BillingAllowanceMetered,
			},
			Limits:    config.LimitsSpec{Concurrency: 8},
			Endpoints: mkEP(config.ProtocolAnthropic),
			Models: map[string]*config.ModelSpec{
				"deepseek/deepseek-v4.1-flash": mkModel(config.TierStrong, 0.88, nil),
			},
		},
		"deepseek": {
			ID:         "deepseek",
			Credential: "deepseek_api_key",
			Billing: &api.PlanBilling{
				Kind:      api.BillingKindPayAsYouGo,
				Cycle:     api.BillingCycleUsage,
				Allowance: api.BillingAllowanceMetered,
			},
			Limits:    config.LimitsSpec{Concurrency: 8},
			Endpoints: mkEP(config.ProtocolAnthropic),
			Models: map[string]*config.ModelSpec{
				"deepseek-flash": mkModel(config.TierStrong, 0.88, nil),
			},
		},
	}

	routes := []*config.Route{
		{
			ID:       "decision",
			Priority: 10,
			Family:   config.FamilyDecision,
			Match: config.RouteMatch{
				Protocols: []string{config.ProtocolGeminiDecisions, config.ProtocolOpenAIDecisions},
				Models:    []string{"*"},
			},
			Policy: config.RoutePolicy{
				Preset:             config.PresetStrictFailover,
				AllowCrossProtocol: boolPtr(true),
				AllowEmulation:     true,
			},
			Targets: []config.Target{
				{Plan: "google", Model: "gemini-decision-2", EndpointProtocol: config.ProtocolGeminiDecisions, Priority: 3},
				{Plan: "openai", Model: "gpt-6-luna", EndpointProtocol: config.ProtocolOpenAIDecisions, Priority: 10},
			},
		},
		{
			ID:       "review-glm",
			Priority: 20,
			Family:   config.FamilyGenerative,
			Match:    config.RouteMatch{Models: []string{"review-glm"}},
			Policy:   config.RoutePolicy{Preset: config.PresetBalanced},
			Targets: []config.Target{
				{Plan: "zcode", Model: "glm-5.4"},
				{Plan: "opencode-go", Model: "glm-5.4"},
				{Plan: "zcode", Model: "glm-5.3-flash"},
				{Plan: "commandcode", Model: "z-ai/glm-5.3-flash"},
			},
		},
		{
			ID:       "review-deepseek",
			Priority: 20,
			Family:   config.FamilyGenerative,
			Match:    config.RouteMatch{Models: []string{"review-deepseek"}},
			Policy:   config.RoutePolicy{Preset: config.PresetBalanced},
			Targets: []config.Target{
				{Plan: "vercel", Model: "deepseek/deepseek-v4.1-flash"},
				{Plan: "opencode-go", Model: "deepseek-v4.1-flash"},
				{Plan: "commandcode", Model: "deepseek/deepseek-v4.1-flash"},
				{Plan: "deepseek", Model: "deepseek-flash"},
			},
		},
		{
			ID:       "review-moonshot",
			Priority: 20,
			Family:   config.FamilyGenerative,
			Match:    config.RouteMatch{Models: []string{"review-moonshot"}},
			Policy:   config.RoutePolicy{Preset: config.PresetBalanced},
			Targets: []config.Target{
				{Plan: "kimi-code-cn", Model: "k3.1-pro"},
				{Plan: "opencode-go", Model: "kimi-k3.1-pro"},
				{Plan: "commandcode", Model: "moonshotai/Kimi-K3.1-Pro"},
				// Explicit cross-family fallback target must NOT auto-reserve minimax-cn.
				{Plan: "minimax-cn", Model: "MiniMax-M4", Fallback: true},
			},
		},
		{
			ID:       "advisor",
			Priority: 20,
			Family:   config.FamilyGenerative,
			Match:    config.RouteMatch{Models: []string{"advisor"}},
			Policy:   config.RoutePolicy{Preset: config.PresetBalanced},
			Targets: []config.Target{
				{Plan: "commandcode", Model: "claude-sonnet-5-5"},
				{Plan: "openai", Model: "gpt-6.2-sol", EndpointProtocol: config.ProtocolOpenAIResponses},
				{Plan: "zcode", Model: "glm-5.4"},
				{Plan: "kimi-code-cn", Model: "k3.1-pro"},
				{Plan: "opencode-go", Model: "glm-5.4"},
				{Plan: "minimax-cn", Model: "MiniMax-M4"},
				{Plan: "deepseek", Model: "deepseek-flash"},
			},
		},
		{
			ID:       "ui-design",
			Priority: 25,
			Family:   config.FamilyGenerative,
			Match:    config.RouteMatch{Models: []string{"ui-design"}},
			Policy:   config.RoutePolicy{Preset: config.PresetBalanced},
			Targets: []config.Target{
				{Plan: "minimax-cn", Model: "MiniMax-M4"},
				{Plan: "opencode-go", Model: "minimax-m4"},
				{Plan: "commandcode", Model: "claude-sonnet-5-5"},
			},
		},
		{
			ID:       "bulk",
			Priority: 50,
			Family:   config.FamilyGenerative,
			Match:    config.RouteMatch{Models: []string{"bulk"}},
			Policy:   config.RoutePolicy{Preset: config.PresetBalanced},
			Targets: []config.Target{
				{Plan: "vercel", Model: "deepseek/deepseek-v4.1-flash"},
				{Plan: "opencode-go", Model: "glm-5.3-flash"},
				{Plan: "zcode", Model: "glm-5.3-flash"},
				{Plan: "minimax-cn", Model: "MiniMax-M4"},
				{Plan: "commandcode", Model: "z-ai/glm-5.3-flash"},
				{Plan: "deepseek", Model: "deepseek-flash"},
			},
		},
		{
			ID:       "worker",
			Priority: 100,
			Family:   config.FamilyGenerative,
			Match:    config.RouteMatch{Models: []string{"worker", "*"}},
			Policy:   config.RoutePolicy{Preset: config.PresetBalanced},
			Targets: []config.Target{
				{Plan: "vercel", Model: "deepseek/deepseek-v4.1-flash"},
				{Plan: "opencode-go", Model: "deepseek-v4.1-flash"},
				{Plan: "openai", Model: "gpt-6.2-sol", EndpointProtocol: config.ProtocolOpenAIResponses},
				{Plan: "minimax-cn", Model: "MiniMax-M4"},
				{Plan: "zcode", Model: "glm-5.3-flash"},
				{Plan: "commandcode", Model: "deepseek/deepseek-v4.1-flash"},
				{Plan: "zenmux", Model: "deepseek/deepseek-v4.1-flash"},
				{Plan: "deepseek", Model: "deepseek-flash"},
			},
		},
	}

	snap := &config.Snapshot{
		Plans:     plans,
		AllPlans:  plans,
		Routes:    routes,
		AllRoutes: routes,
	}

	r := New(nil, NewSessionCacheStore(128), NewHealthStore(), ldg)
	r.Now = func() time.Time { return now }

	// Seed realistic observed latency/throughput profiles matching live telemetry.
	r.Health.RecordAttempt("vercel", "deepseek/deepseek-v4.1-flash", AttemptMetrics{TTFTMs: 1200, GenMs: 1000, OutputTokens: 216}, now)
	r.Health.RecordAttempt("zcode", "glm-5.3-flash", AttemptMetrics{TTFTMs: 1600, GenMs: 1000, OutputTokens: 150}, now)
	r.Health.RecordAttempt("zcode", "glm-5.4", AttemptMetrics{TTFTMs: 2200, GenMs: 1000, OutputTokens: 110}, now)
	r.Health.RecordAttempt("minimax-cn", "MiniMax-M4", AttemptMetrics{TTFTMs: 2100, GenMs: 1000, OutputTokens: 115}, now)
	r.Health.RecordAttempt("opencode-go", "deepseek-v4.1-flash", AttemptMetrics{TTFTMs: 2400, GenMs: 1000, OutputTokens: 110}, now)
	r.Health.RecordAttempt("opencode-go", "minimax-m4", AttemptMetrics{TTFTMs: 2500, GenMs: 1000, OutputTokens: 105}, now)
	r.Health.RecordAttempt("opencode-go", "glm-5.4", AttemptMetrics{TTFTMs: 2600, GenMs: 1000, OutputTokens: 100}, now)
	r.Health.RecordAttempt("opencode-go", "glm-5.3-flash", AttemptMetrics{TTFTMs: 2000, GenMs: 1000, OutputTokens: 120}, now)
	r.Health.RecordAttempt("opencode-go", "kimi-k3.1-pro", AttemptMetrics{TTFTMs: 2900, GenMs: 1000, OutputTokens: 90}, now)
	r.Health.RecordAttempt("kimi-code-cn", "k3.1-pro", AttemptMetrics{TTFTMs: 2800, GenMs: 1000, OutputTokens: 82}, now)
	r.Health.RecordAttempt("commandcode", "claude-sonnet-5-5", AttemptMetrics{TTFTMs: 2000, GenMs: 1000, OutputTokens: 100}, now)
	r.Health.RecordAttempt("commandcode", "deepseek/deepseek-v4.1-flash", AttemptMetrics{TTFTMs: 3600, GenMs: 1000, OutputTokens: 85}, now)
	r.Health.RecordAttempt("commandcode", "z-ai/glm-5.3-flash", AttemptMetrics{TTFTMs: 3400, GenMs: 1000, OutputTokens: 90}, now)
	r.Health.RecordAttempt("openai", "gpt-6.2-sol", AttemptMetrics{TTFTMs: 5800, GenMs: 1000, OutputTokens: 95}, now)
	r.Health.RecordAttempt("zenmux", "deepseek/deepseek-v4.1-flash", AttemptMetrics{TTFTMs: 900, GenMs: 1000, OutputTokens: 240}, now)
	r.Health.RecordAttempt("deepseek", "deepseek-flash", AttemptMetrics{TTFTMs: 800, GenMs: 1000, OutputTokens: 250}, now)

	// Default healthy mid-window quotas across all remote-synced subscriptions.
	quotas := quotaFixture{
		"vercel": {
			Balance: "$127.29",
			Windows: []quota.QuotaWindow{{Name: "Token Pass", UsagePct: f64Ptr(20), Note: "$127.29 remaining"}},
		},
		"zcode":        healthySubQuota(now, 20, 25),
		"minimax-cn":   healthySubQuota(now, 20, 25),
		"opencode-go":  healthySubQuota(now, 25, 30),
		"kimi-code-cn": healthySubQuota(now, 15, 20),
		"commandcode":  healthySubQuota(now, 20, 30),
	}
	r.Quotas = quotas

	return &portfolioFixture{
		router: r,
		snap:   snap,
		ledger: ldg,
		quotas: quotas,
		now:    now,
	}
}

func healthySubQuota(now time.Time, fiveHrPct, weeklyPct float64) *quota.RemoteQuota {
	reset5h := now.Add(2*time.Hour + 30*time.Minute) // tau = 0.50
	resetW := now.Add(84 * time.Hour)                // tau = 0.50
	return &quota.RemoteQuota{
		Windows: []quota.QuotaWindow{
			{Name: "5 hours", UsagePct: f64Ptr(fiveHrPct), ResetAt: &reset5h},
			{Name: "Weekly", UsagePct: f64Ptr(weeklyPct), ResetAt: &resetW},
		},
	}
}

func (f *portfolioFixture) selectRoute(t *testing.T, model, session string) *Selection {
	t.Helper()
	sig := ExtractSignals("", config.ProtocolAnthropic, config.FamilyGenerative, model, session,
		[]byte(`{"model":"`+model+`","messages":[{"role":"user","content":"implement feature"}]}`))
	sig.TurnPhase = PhaseColdStart
	sel, err := f.router.Select(context.Background(), f.snap, sig)
	if err != nil {
		t.Fatalf("Select(%s) failed: %v", model, err)
	}
	return sel
}

func (f *portfolioFixture) selectDecision(t *testing.T) *Selection {
	t.Helper()
	sig := Signals{
		Protocol:       config.ProtocolGeminiDecisions,
		Family:         config.FamilyDecision,
		RequestedModel: "decision",
		TurnPhase:      PhaseDecisionCall,
	}
	sel, err := f.router.Select(context.Background(), f.snap, sig)
	if err != nil {
		t.Fatalf("Select(decision) failed: %v", err)
	}
	return sel
}

func findPlan(sel *Selection, planID string) (Candidate, bool) {
	for _, c := range sel.Candidates {
		if c.Plan != nil && c.Plan.ID == planID {
			return c, true
		}
	}
	return Candidate{}, false
}

// Scenario 1: Normal steady-state portfolio routing and automatic ReservePct derivation.
func TestPortfolioScenario01_SteadyStateAndAutoReserveDerivation(t *testing.T) {
	f := newPortfolioFixture(t)

	// Worker naturally selects fast expiring Vercel Token Pass.
	workerSel := f.selectRoute(t, "worker", "")
	if workerSel.Candidates[0].Plan.ID != "vercel" {
		t.Fatalf("worker steady-state = %s, want vercel (%+v)", workerSel.Candidates[0].Plan.ID, workerSel.Decision.Candidates)
	}
	// Verify automatic reserve derivation on worker (priority 100):
	//   - zcode shared with review-glm (10) -> auto 25%
	//   - openai has explicit limits.reservePct: 20 -> 20%
	//   - deepseek is only emergency (priority 200) on review-deepseek -> 0%
	if c, ok := findPlan(workerSel, "zcode"); !ok || c.Nav.ReservePct != 25 || c.Nav.ReservedOverflow {
		t.Fatalf("worker zcode nav = %+v, want reservePct=25 overflow=false", c.Nav)
	}
	if c, ok := findPlan(workerSel, "openai"); !ok || c.Nav.ReservePct != 20 || c.Nav.ReservedOverflow {
		t.Fatalf("worker openai nav = %+v, want reservePct=20 overflow=false", c.Nav)
	}
	if c, ok := findPlan(workerSel, "deepseek"); !ok || c.Nav.ReservePct != 0 {
		t.Fatalf("worker deepseek nav = %+v, want reservePct=0 (emergency targets must not auto-reserve)", c.Nav)
	}

	// Highest-priority route review-glm (priority 10) gets 0% reserve on zcode.
	revSel := f.selectRoute(t, "review-glm", "")
	if c, ok := findPlan(revSel, "zcode"); !ok || c.Nav.ReservePct != 0 {
		t.Fatalf("review-glm zcode nav = %+v, want reservePct=0", c.Nav)
	}

	// Emergency target (priority 180 on review-moonshot) must NOT trigger auto-reserve
	// on minimax-cn when advisor does not target it.
	for i := range f.snap.Routes {
		if f.snap.Routes[i].ID == "advisor" {
			// Remove minimax-cn from advisor temporarily to isolate review-moonshot's emergency target.
			filtered := f.snap.Routes[i].Targets[:0]
			for _, tgt := range f.snap.Routes[i].Targets {
				if tgt.Plan != "minimax-cn" {
					filtered = append(filtered, tgt)
				}
			}
			f.snap.Routes[i].Targets = filtered
		}
	}
	uiSel := f.selectRoute(t, "ui-design", "")
	if c, ok := findPlan(uiSel, "minimax-cn"); !ok || c.Nav.ReservePct != 0 {
		t.Fatalf("ui-design minimax-cn nav = %+v, want reservePct=0 when higher route only lists it as emergency", c.Nav)
	}
}

// Scenario 2: Progressive 5h burn spike on zcode (20% -> 55% -> 70% -> 76%).
// Worker smoothly brakes via log shadow price and cuts over to Band 1 at 75%,
// preserving >=25% headroom for review-glm.
func TestPortfolioScenario02_FiveHourBurnRampProtectsReview(t *testing.T) {
	f := newPortfolioFixture(t)
	// Make vercel cooling so zcode competes directly with opencode-go / minimax-cn.
	f.router.Health.EnterPlanCooldown("vercel", "plan", "rate limited", time.Hour, f.now)

	var tolls []float64
	for _, pct := range []float64{20, 55, 70, 76} {
		f.quotas["zcode"] = healthySubQuota(f.now, pct, 25)
		sel := f.selectRoute(t, "worker", "")
		zc, ok := findPlan(sel, "zcode")
		if !ok || zc.Nav == nil {
			t.Fatalf("zcode missing at %.0f%%", pct)
		}
		tolls = append(tolls, zc.Nav.QuotaTollSec)
		switch pct {
		case 20:
			if sel.Candidates[0].Plan.ID != "zcode" {
				t.Fatalf("at 20%% fast zcode should lead worker, got %s", sel.Candidates[0].Plan.ID)
			}
			if zc.Nav.ReservedOverflow {
				t.Fatalf("at 20%% zcode must not be in ReservedOverflow")
			}
		case 70:
			// Before even hitting the 75% cutoff, the log barrier shifts worker away from zcode!
			if sel.Candidates[0].Plan.ID == "zcode" {
				t.Fatalf("at 70%% worker should already brake away from zcode to cooler pool: %+v", sel.Decision.Candidates)
			}
			if zc.Nav.ReservedOverflow {
				t.Fatalf("at 70%% (r=0.30 > R=0.25) zcode should still be Band 0 with strong toll")
			}
		case 76:
			if !zc.Nav.ReservedOverflow {
				t.Fatalf("at 76%% (r=0.24 <= R=0.25) zcode must enter ReservedOverflow Band 1: %+v", zc.Nav)
			}
			// Meanwhile review-glm (priority 10, R=0) still sees zcode in Band 0!
			rev := f.selectRoute(t, "review-glm", "")
			revZ, _ := findPlan(rev, "zcode")
			if revZ.Nav.ReservedOverflow || revZ.Nav.ReservePct != 0 {
				t.Fatalf("review-glm must NOT be blocked by reservation at 76%%: %+v", revZ.Nav)
			}
		}
	}
	// Monotonically increasing braking toll as zcode climbs 20% -> 55% -> 70%.
	if !(tolls[0] < tolls[1] && tolls[1] < tolls[2]) {
		t.Fatalf("expected strictly rising QuotaTollSec across 20%%/55%%/70%%, got %v", tolls)
	}
}

// Scenario 3: Weekly burn on minimax-cn triggers reservation on worker/bulk
// so ui-design never loses its primary MiniMax-M4 pool.
func TestPortfolioScenario03_WeeklyBurnProtectsUIDesign(t *testing.T) {
	f := newPortfolioFixture(t)
	f.router.Health.EnterPlanCooldown("vercel", "plan", "cooldown", time.Hour, f.now)
	f.quotas["minimax-cn"] = healthySubQuota(f.now, 15, 78) // 5h fresh, Weekly at 78% (r=0.22 <= 0.25)

	workerSel := f.selectRoute(t, "worker", "")
	mm, ok := findPlan(workerSel, "minimax-cn")
	if !ok || !mm.Nav.ReservedOverflow {
		t.Fatalf("minimax-cn at 78%% Weekly must enter ReservedOverflow on worker: %+v", mm.Nav)
	}
	if workerSel.Candidates[0].Plan.ID == "minimax-cn" {
		t.Fatalf("worker must not pick reserved minimax-cn while Band 0 pools are healthy")
	}

	bulkSel := f.selectRoute(t, "bulk", "")
	mmBulk, _ := findPlan(bulkSel, "minimax-cn")
	if !mmBulk.Nav.ReservedOverflow || bulkSel.Candidates[0].Plan.ID == "minimax-cn" {
		t.Fatalf("bulk must also respect minimax-cn weekly reservation: %+v", mmBulk.Nav)
	}

	// ui-design (priority 25): even if minimax-cn is reserved below advisor (20),
	// if opencode-go and commandcode are also tight, ui-design still gracefully uses minimax-cn via Band 1.
	f.quotas["opencode-go"] = healthySubQuota(f.now, 85, 85)
	f.quotas["commandcode"] = healthySubQuota(f.now, 85, 85)
	uiSel := f.selectRoute(t, "ui-design", "")
	if uiSel.Candidates[0].Plan.ID != "minimax-cn" {
		t.Fatalf("ui-design should recover minimax-cn with highest remaining headroom in Band 1, got %s", uiSel.Candidates[0].Plan.ID)
	}
}

// Scenario 4: Three-band soft cutoff cascade (Band 0 -> Band 1 -> Band 2).
// Verifies Band 1 never steals from Band 0, Band 1 rescues before Band 2 pay-per-token,
// and Band 2 rescues only when ALL subscriptions are exhausted.
func TestPortfolioScenario04_ThreeBandCascadeSoftCutoff(t *testing.T) {
	f := newPortfolioFixture(t)

	// Phase A: zcode (80% used) & minimax-cn (90% used) are in Band 1,
	// while opencode-go is healthy in Band 0, and zenmux/deepseek are fast in Band 2.
	f.router.Health.EnterPlanCooldown("vercel", "plan", "down", time.Hour, f.now)
	f.router.Health.EnterPlanCooldown("openai", "plan", "down", time.Hour, f.now)
	f.router.Health.EnterPlanCooldown("commandcode", "plan", "down", time.Hour, f.now)
	f.quotas["zcode"] = healthySubQuota(f.now, 80, 40)      // 20% remaining -> Band 1
	f.quotas["minimax-cn"] = healthySubQuota(f.now, 90, 40) // 10% remaining -> Band 1
	f.quotas["opencode-go"] = healthySubQuota(f.now, 30, 30)

	selA := f.selectRoute(t, "worker", "")
	if selA.Candidates[0].Plan.ID != "opencode-go" {
		t.Fatalf("Phase A: Band 0 opencode-go must beat Band 1 and Band 2, got %s", selA.Candidates[0].Plan.ID)
	}
	// Verify full band ordering: Band 0 (opencode-go) -> Band 1 (zcode 20% > minimax-cn 10%) -> Band 2 (deepseek/zenmux).
	orderA := make([]string, len(selA.Candidates))
	for i, c := range selA.Candidates {
		orderA[i] = c.Plan.ID
	}
	if orderA[0] != "opencode-go" || orderA[1] != "zcode" || orderA[2] != "minimax-cn" {
		t.Fatalf("Phase A unexpected band ordering: %v", orderA)
	}

	// Phase B: opencode-go also goes down -> Band 0 is empty -> Band 1 rescues BEFORE Band 2!
	// Between Band 1 zcode (20% left) and minimax-cn (10% left), zcode has higher headroom and wins.
	f.router.Health.EnterPlanCooldown("opencode-go", "plan", "down", time.Hour, f.now)
	selB := f.selectRoute(t, "worker", "")
	if selB.Candidates[0].Plan.ID != "zcode" {
		t.Fatalf("Phase B: Band 1 zcode (20%% left) must rescue before Band 2 pay-per-token, got %s (%+v)",
			selB.Candidates[0].Plan.ID, selB.Decision.Candidates)
	}
	if !selB.Candidates[0].Nav.ReservedOverflow {
		t.Fatalf("Phase B winner must report ReservedOverflow=true")
	}

	// Phase C: All subscriptions exhausted (100% used) -> Band 2 emergency fallback rescues!
	f.quotas["zcode"] = healthySubQuota(f.now, 100, 100)
	f.quotas["minimax-cn"] = healthySubQuota(f.now, 100, 100)
	selC := f.selectRoute(t, "worker", "")
	if selC.Candidates[0].Plan.ID != "deepseek" && selC.Candidates[0].Plan.ID != "zenmux" {
		t.Fatalf("Phase C: Band 2 emergency must rescue when all subscriptions exhausted, got %s", selC.Candidates[0].Plan.ID)
	}
}

// Scenario 5: Local USD budget window (openai $100/mo, reservePct: 20) backed by SQLite ledger.
func TestPortfolioScenario05_OpenAILocalUSDBudgetAndReserve(t *testing.T) {
	f := newPortfolioFixture(t)

	// Record $60 spend on gpt-6.2-sol ($2.5/M in, $10/M out -> 4M in = $10, 5M out = $50 -> $60).
	if err := f.ledger.Record(ledger.UsageEntry{
		Timestamp:    f.now.Add(-2 * time.Hour),
		PlanID:       "openai",
		Model:        "gpt-6.2-sol",
		Protocol:     config.ProtocolOpenAIResponses,
		Status:       200,
		InputTokens:  4_000_000,
		OutputTokens: 5_000_000,
	}); err != nil {
		t.Fatal(err)
	}

	wins := f.router.ComputeWindowUsage(f.snap.Plans["openai"], f.now)
	if len(wins) != 1 || math.Abs(wins[0].UsedUSD-60.0) > 0.01 || wins[0].MaxUSD != 100 {
		t.Fatalf("openai window usage = %+v, want UsedUSD=60 MaxUSD=100", wins)
	}

	// At $60 spent ($40 left > $20 reserve): openai is still Band 0 on worker, but braking (rho < 1).
	sel60 := f.selectRoute(t, "worker", "")
	oa60, ok := findPlan(sel60, "openai")
	if !ok || oa60.Nav.ReservedOverflow || oa60.Nav.QuotaTollSec <= 0 {
		t.Fatalf("at $60 spent: openai worker nav = %+v, want Band 0 + positive toll", oa60.Nav)
	}

	// Record another $22 spend ($20 on gpt-6.2-sol + $2 on gpt-6-luna decisions -> total $82, $18 left <= $20 reserve).
	if err := f.ledger.Record(ledger.UsageEntry{
		Timestamp:    f.now.Add(-1 * time.Hour),
		PlanID:       "openai",
		Model:        "gpt-6.2-sol",
		Protocol:     config.ProtocolOpenAIResponses,
		Status:       200,
		OutputTokens: 2_000_000, // $20
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.ledger.Record(ledger.UsageEntry{
		Timestamp:    f.now.Add(-30 * time.Minute),
		PlanID:       "openai",
		Model:        "gpt-6-luna",
		Protocol:     config.ProtocolOpenAIDecisions,
		Status:       200,
		OutputTokens: 1_000_000, // $2
	}); err != nil {
		t.Fatal(err)
	}

	sel82 := f.selectRoute(t, "worker", "")
	oa82, ok := findPlan(sel82, "openai")
	if !ok || !oa82.Nav.ReservedOverflow || oa82.Nav.ReservePct != 20 {
		t.Fatalf("at $82 spent ($18 left <= $20 reserve): openai worker nav = %+v, want ReservedOverflow=true", oa82.Nav)
	}

	// Meanwhile decision route (google cooling) STILL succeeds on openai/gpt-6-luna using the reserved $18!
	f.router.Health.EnterPlanCooldown("google", "plan", "429", time.Hour, f.now)
	decSel := f.selectDecision(t)
	if decSel.Candidates[0].Plan.ID != "openai" || decSel.Candidates[0].Target.Model != "gpt-6-luna" {
		t.Fatalf("decision failover must use reserved openai/gpt-6-luna, got %+v", decSel.Candidates)
	}

	// Record another $19 -> total $101 (> $100 soft monthly budget): on balanced routes,
	// openai is NOT rejected in Stage 3; it moves to Band 2 (soft_exhausted), behind
	// healthy Band 0/1 pools and ahead of Band 4 metered plans (deepseek/zenmux).
	if err := f.ledger.Record(ledger.UsageEntry{
		Timestamp:    f.now.Add(-5 * time.Minute),
		PlanID:       "openai",
		Model:        "gpt-6.2-sol",
		Protocol:     config.ProtocolOpenAIResponses,
		Status:       200,
		OutputTokens: 1_900_000, // $19
	}); err != nil {
		t.Fatal(err)
	}
	sel101 := f.selectRoute(t, "worker", "")
	oa101, ok := findPlan(sel101, "openai")
	if !ok || !oa101.SoftExhausted || oa101.Nav.Band != api.NavBandSoftExhausted {
		t.Fatalf("at $101 spent (> $100 soft budget), openai must enter Band 2 (soft_exhausted): %+v", oa101.Nav)
	}
	if sel101.Candidates[0].Plan.ID == "openai" {
		t.Fatalf("soft-exhausted openai must not beat healthy Band 0 pools")
	}
	for _, c := range sel101.Candidates {
		if c.Plan.ID == "deepseek" || c.Plan.ID == "zenmux" {
			if c.Nav.Band != api.NavBandMetered {
				t.Fatalf("metered plan %s must be in Band 4: %+v", c.Plan.ID, c.Nav)
			}
		}
	}
	// Verify openai (Band 2) ranks strictly ahead of metered plans (Band 4).
	oaIdx, dsIdx := -1, -1
	for i, c := range sel101.Candidates {
		if c.Plan.ID == "openai" {
			oaIdx = i
		} else if c.Plan.ID == "deepseek" {
			dsIdx = i
		}
	}
	if oaIdx < 0 || dsIdx < 0 || oaIdx >= dsIdx {
		t.Fatalf("soft-exhausted flat-rate openai (idx=%d) must rank ahead of metered deepseek (idx=%d)", oaIdx, dsIdx)
	}
}

// Scenario 6: Pace symmetry — identical 60% weekly usage behaves completely
// differently on Day 1 (braking toll) vs Day 6 (expiring surplus rebate).
func TestPortfolioScenario06_PaceSymmetryDay1VsDay6(t *testing.T) {
	f := newPortfolioFixture(t)
	// Isolate single-route comparison (R=0) by checking review-glm or explicit reservePct: 0.
	f.snap.Plans["opencode-go"].Limits.ReservePct = f64Ptr(0)
	f.snap.Plans["zcode"].Limits.ReservePct = f64Ptr(0)
	// Fresh equal raw speeds so pace alone decides.
	f.router.Health = NewHealthStore()
	f.router.Health.EnterPlanCooldown("vercel", "plan", "off", time.Hour, f.now)
	f.router.Health.EnterPlanCooldown("minimax-cn", "plan", "off", time.Hour, f.now)
	f.router.Health.EnterPlanCooldown("openai", "plan", "off", time.Hour, f.now)
	f.router.Health.EnterPlanCooldown("commandcode", "plan", "off", time.Hour, f.now)
	f.router.Health.RecordAttempt("zcode", "glm-5.3-flash", AttemptMetrics{TTFTMs: 2000, GenMs: 1000, OutputTokens: 100}, f.now)
	f.router.Health.RecordAttempt("opencode-go", "deepseek-v4.1-flash", AttemptMetrics{TTFTMs: 2000, GenMs: 1000, OutputTokens: 100}, f.now)

	// zcode is exactly on-pace (50% used at 50% elapsed -> rho = 1.0 -> toll = 0).
	reset50 := f.now.Add(84 * time.Hour)
	f.quotas["zcode"] = &quota.RemoteQuota{
		Windows: []quota.QuotaWindow{{Name: "Weekly", UsagePct: f64Ptr(50), ResetAt: &reset50}},
	}

	// Day 1 on opencode-go: 60% used with 6 days left (tau = 6/7 = 0.857, r = 0.40 -> rho = 0.467 < 1 -> positive toll!).
	resetDay1 := f.now.Add(6 * 24 * time.Hour)
	f.quotas["opencode-go"] = &quota.RemoteQuota{
		Windows: []quota.QuotaWindow{{Name: "Weekly", UsagePct: f64Ptr(60), ResetAt: &resetDay1}},
	}
	selDay1 := f.selectRoute(t, "worker", "")
	ocDay1, _ := findPlan(selDay1, "opencode-go")
	if ocDay1.Nav.QuotaTollSec <= 2.0 || ocDay1.Nav.PaceRatio >= 1.0 {
		t.Fatalf("Day 1 at 60%% must pay positive braking toll: %+v", ocDay1.Nav)
	}
	if selDay1.Candidates[0].Plan.ID != "zcode" {
		t.Fatalf("Day 1 overspeed opencode-go should lose to on-pace zcode, got %s", selDay1.Candidates[0].Plan.ID)
	}

	// Day 6 on opencode-go: STILL 60% used, but only 1 day left (tau = 1/7 = 0.143, r = 0.40 -> rho = 2.80 > 1 -> rebate!).
	resetDay6 := f.now.Add(24 * time.Hour)
	f.quotas["opencode-go"] = &quota.RemoteQuota{
		Windows: []quota.QuotaWindow{{Name: "Weekly", UsagePct: f64Ptr(60), ResetAt: &resetDay6}},
	}
	selDay6 := f.selectRoute(t, "worker", "")
	ocDay6, _ := findPlan(selDay6, "opencode-go")
	if ocDay6.Nav.QuotaTollSec >= -0.5 || ocDay6.Nav.PaceRatio <= 2.0 {
		t.Fatalf("Day 6 at 60%% must earn negative surplus rebate: %+v", ocDay6.Nav)
	}
	if selDay6.Candidates[0].Plan.ID != "opencode-go" {
		t.Fatalf("Day 6 expiring surplus opencode-go should beat on-pace zcode, got %s", selDay6.Candidates[0].Plan.ID)
	}
}

// Scenario 7: Expiring Token Pass sprint (vercel) and expiring reset coupon (zcode).
func TestPortfolioScenario07_ExpiringTokenPassAndResetCoupon(t *testing.T) {
	f := newPortfolioFixture(t)

	// Shared vercel pool without observed percentage suppresses expiring rebates
	// and demotes to Band 1 (cross-route reserve hygiene) so worker cannot drain
	// review-deepseek blind.
	f.quotas["vercel"] = &quota.RemoteQuota{
		Balance: "$127.29",
		Windows: []quota.QuotaWindow{{Name: "Token Pass", Note: "$127.29 remaining"}},
	}
	f.snap.Plans["vercel"].Billing.ExpiresAt = f.now.Add(2 * 24 * time.Hour).Format(time.RFC3339)
	blind := f.selectRoute(t, "worker", "")
	if vBlind, _ := findPlan(blind, "vercel"); vBlind.Nav.QuotaTollSec != 0 || vBlind.Nav.Band != api.NavBandReserved || !vBlind.Nav.ReserveUnknown || vBlind.Nav.ReservedOverflow {
		t.Fatalf("unobserved shared vercel must suppress expiring rebate and demote to Band 1, got %+v", vBlind.Nav)
	}

	// Once quota headroom is observed, vercel with 2 days left earns a stronger
	// expiring rebate than with 25 days left.
	used20 := 20.0
	f.quotas["vercel"] = &quota.RemoteQuota{
		Balance: "$127.29",
		Windows: []quota.QuotaWindow{{Name: "Token Pass", UsagePct: &used20, Note: "$127.29 remaining"}},
	}
	f.snap.Plans["vercel"].Billing.ExpiresAt = f.now.Add(25 * 24 * time.Hour).Format(time.RFC3339)
	far := f.selectRoute(t, "worker", "")
	vFar, _ := findPlan(far, "vercel")

	f.snap.Plans["vercel"].Billing.ExpiresAt = f.now.Add(2 * 24 * time.Hour).Format(time.RFC3339)
	near := f.selectRoute(t, "worker", "")
	vNear, _ := findPlan(near, "vercel")
	if vNear.Nav.QuotaTollSec >= vFar.Nav.QuotaTollSec {
		t.Fatalf("vercel 2d rebate (%.2f) should be stronger than 25d rebate (%.2f)", vNear.Nav.QuotaTollSec, vFar.Nav.QuotaTollSec)
	}

	// Once Vercel reports 100% exhausted, worker cleanly fails over to healthy subscription.
	f.quotas["vercel"] = &quota.RemoteQuota{UsagePct: f64Ptr(100)}
	afterExhaust := f.selectRoute(t, "worker", "")
	if afterExhaust.Candidates[0].Plan.ID == "vercel" {
		t.Fatalf("exhausted vercel must not be chosen")
	}

	// Reset coupon expiring in 4h on zcode boosts zcode's surplus rebate.
	f.quotas["zcode"] = healthySubQuota(f.now, 45, 45)
	baseZ := f.router.navQuotaEval(f.snap.Plans["zcode"], "zcode_api_key", 0, false, f.now)

	couponExp := f.now.Add(4 * time.Hour)
	qCoupon := healthySubQuota(f.now, 45, 45)
	qCoupon.ResetsRemaining = 1
	qCoupon.SoonestResetExpiry = &couponExp
	f.quotas["zcode"] = qCoupon
	couponZ := f.router.navQuotaEval(f.snap.Plans["zcode"], "zcode_api_key", 0, false, f.now)
	if couponZ.tollSec >= baseZ.tollSec {
		t.Fatalf("expiring reset coupon should strengthen rebate: coupon=%.2f base=%.2f", couponZ.tollSec, baseZ.tollSec)
	}
}

// Scenario 8: Warm-cache lane keeping holds during normal braking, then cleanly
// yields when hitting the trunk-reservation floor (Band 1).
func TestPortfolioScenario08_WarmCacheRespectsReservationWall(t *testing.T) {
	f := newPortfolioFixture(t)
	body := []byte(`{"model":"worker","messages":[{"role":"user","content":"step1"},{"role":"assistant","content":"ok"},{"role":"user","content":"step2"}]}`)
	sig := ExtractSignals("", config.ProtocolAnthropic, config.FamilyGenerative, "worker", "sess-warm", body)
	sig.TurnPhase = PhaseNewUserTurn
	f.router.Sessions.Update(SessionCacheEntry{
		SessionKey:       "sess-warm",
		LastPlan:         "zcode",
		LastModel:        "glm-5.3-flash",
		LastProtocol:     config.ProtocolAnthropic,
		WarmPrefixTokens: 40000,
		LastSuccessAt:    f.now.Add(-20 * time.Second),
	})

	// At 68% 5h usage (r=0.32 > R=0.25): zcode is still Band 0; warm cache (-20s) keeps session on zcode.
	f.quotas["zcode"] = healthySubQuota(f.now, 68, 25)
	selWarm, err := f.router.Select(context.Background(), f.snap, sig)
	if err != nil {
		t.Fatal(err)
	}
	if selWarm.Candidates[0].Plan.ID != "zcode" {
		t.Fatalf("at 68%% (above 25%% reserve) warm session should stay on zcode, got %s", selWarm.Candidates[0].Plan.ID)
	}

	// At 76% 5h usage (r=0.24 <= R=0.25): zcode moves to Band 1, breaking warm-cache stickiness
	// so healthy Band 0 vercel takes over and protects review-glm's 25% reserve!
	f.quotas["zcode"] = healthySubQuota(f.now, 76, 25)
	selBreak, err := f.router.Select(context.Background(), f.snap, sig)
	if err != nil {
		t.Fatal(err)
	}
	if selBreak.Candidates[0].Plan.ID != "vercel" {
		t.Fatalf("at 76%% (inside 25%% reserve) warm session must break out to Band 0 vercel, got %s", selBreak.Candidates[0].Plan.ID)
	}
}

// Scenario 9: :background (economy) profile soaks slower high-surplus lane
// while interactive foreground stays fast, AND background still respects Band 1 reservation.
func TestPortfolioScenario09_BackgroundEconomySoaksSurplusAndRespectsReserve(t *testing.T) {
	f := newPortfolioFixture(t)
	// Fast vercel has modest expiring horizon (25d -> tiny rebate); slow commandcode has 10% used weekly resetting in 6h.
	f.snap.Plans["vercel"].Billing.ExpiresAt = f.now.Add(25 * 24 * time.Hour).Format(time.RFC3339)
	soon := f.now.Add(6 * time.Hour)
	f.quotas["commandcode"] = &quota.RemoteQuota{
		Windows: []quota.QuotaWindow{{Name: "Weekly", UsagePct: f64Ptr(10), ResetAt: &soon}},
	}
	f.quotas["opencode-go"] = healthySubQuota(f.now, 50, 50)
	f.quotas["zcode"] = healthySubQuota(f.now, 50, 50)
	f.quotas["minimax-cn"] = healthySubQuota(f.now, 50, 50)

	fg := f.selectRoute(t, "worker", "")
	if fg.Candidates[0].Plan.ID != "vercel" {
		t.Fatalf("foreground worker should stay on fast vercel, got %s", fg.Candidates[0].Plan.ID)
	}

	bg := f.selectRoute(t, "worker:background", "")
	if bg.Candidates[0].Plan.ID != "commandcode" {
		t.Fatalf("background worker should soak slow high-surplus commandcode, got %s (%+v)",
			bg.Candidates[0].Plan.ID, bg.Decision.Candidates)
	}

	// If commandcode drops to 78% used (inside 25% reserve), even background must NOT steal it!
	f.quotas["commandcode"] = healthySubQuota(f.now, 78, 78)
	bgRes := f.selectRoute(t, "worker:background", "")
	if bgRes.Candidates[0].Plan.ID == "commandcode" {
		t.Fatalf("background must respect Band 1 reservation on commandcode")
	}
}

// Scenario 10: Explicit overrides — limits.reservePct: 0 opts out; target.minRemainingPct: 40 overrides default 25%.
func TestPortfolioScenario10_ExplicitReserveOverrides(t *testing.T) {
	f := newPortfolioFixture(t)

	// Opt vercel out of reservation (reservePct: 0) and give it 85% usage (15% left).
	f.snap.Plans["vercel"].Limits.ReservePct = f64Ptr(0)
	resetSoon := f.now.Add(24 * time.Hour)
	f.quotas["vercel"] = &quota.RemoteQuota{
		Windows: []quota.QuotaWindow{{Name: "Monthly", UsagePct: f64Ptr(85), ResetAt: &resetSoon}},
	}

	// Set per-target minRemainingPct: 40 on worker's zcode target.
	for i := range f.snap.Routes {
		if f.snap.Routes[i].ID == "worker" {
			for j := range f.snap.Routes[i].Targets {
				if f.snap.Routes[i].Targets[j].Plan == "zcode" {
					f.snap.Routes[i].Targets[j].MinRemainingPct = f64Ptr(40)
				}
			}
		}
	}
	f.quotas["zcode"] = healthySubQuota(f.now, 61, 20) // 39% left <= 40% target override!

	sel := f.selectRoute(t, "worker", "")
	vc, _ := findPlan(sel, "vercel")
	if vc.Nav.ReservePct != 0 || vc.Nav.ReservedOverflow {
		t.Fatalf("vercel with reservePct=0 must opt out of reservation at 85%% used: %+v", vc.Nav)
	}
	zc, _ := findPlan(sel, "zcode")
	if zc.Nav.ReservePct != 40 || !zc.Nav.ReservedOverflow {
		t.Fatalf("zcode with target minRemainingPct=40 must enter ReservedOverflow at 61%% used: %+v", zc.Nav)
	}
}

// Scenario 11: Multi-window bottleneck dominance on opencode-go (5h + Weekly + Monthly).
// Hot short window always overrides abundant long window; reserved long window overrides fresh short window.
func TestPortfolioScenario11_MultiWindowBottleneckDominance(t *testing.T) {
	f := newPortfolioFixture(t)
	reset5h := f.now.Add(4 * time.Hour)        // tau = 0.80
	resetW := f.now.Add(3 * 24 * time.Hour)    // tau = 0.43
	resetM := f.now.Add(5 * 24 * time.Hour)    // tau = 0.167

	// Case A: 5h is hot (68% used, r=0.32, r_eff=0.093, tau=0.80 -> rho=0.117),
	// while Monthly is 5% used with 5d left (abundant surplus). Braking 5h MUST dominate!
	f.quotas["opencode-go"] = &quota.RemoteQuota{
		Windows: []quota.QuotaWindow{
			{Name: "5 hours", UsagePct: f64Ptr(68), ResetAt: &reset5h},
			{Name: "Weekly", UsagePct: f64Ptr(20), ResetAt: &resetW},
			{Name: "Monthly", UsagePct: f64Ptr(5), ResetAt: &resetM},
		},
	}
	selA := f.selectRoute(t, "worker", "")
	ocA, _ := findPlan(selA, "opencode-go")
	if ocA.Nav.QuotaTollSec <= 6.0 || ocA.Nav.PaceRatio >= 0.5 {
		t.Fatalf("hot 5h window must dominate abundant Monthly window: %+v", ocA.Nav)
	}

	// Case B: 5h is completely fresh (5% used), while Weekly is at 78% (r=0.22 <= 0.25).
	// Weekly MUST trigger ReservedOverflow!
	f.quotas["opencode-go"] = &quota.RemoteQuota{
		Windows: []quota.QuotaWindow{
			{Name: "5 hours", UsagePct: f64Ptr(5), ResetAt: &reset5h},
			{Name: "Weekly", UsagePct: f64Ptr(78), ResetAt: &resetW},
			{Name: "Monthly", UsagePct: f64Ptr(25), ResetAt: &resetM},
		},
	}
	selB := f.selectRoute(t, "worker", "")
	ocB, _ := findPlan(selB, "opencode-go")
	if !ocB.Nav.ReservedOverflow {
		t.Fatalf("reserved Weekly window must trigger ReservedOverflow despite fresh 5h: %+v", ocB.Nav)
	}
}

// Scenario 12: Concurrent burst anti-herding combined with trunk reservation.
// Heavy in-flight load on vercel fans out to the coolest Band 0 sibling, skipping Band 1 plans.
func TestPortfolioScenario12_ConcurrentBurstSkipsReservedPlans(t *testing.T) {
	f := newPortfolioFixture(t)
	f.snap.Plans["vercel"].Limits.Concurrency = 4
	f.quotas["zcode"] = healthySubQuota(f.now, 80, 30) // Fast zcode is in Band 1!
	f.quotas["minimax-cn"] = healthySubQuota(f.now, 20, 20)
	f.quotas["opencode-go"] = healthySubQuota(f.now, 20, 20)

	// Load vercel to 3/4 in-flight (load=0.75 -> queueSec = 12 * 0.5625 = 6.75s).
	for range 3 {
		f.router.Health.AcquireInFlight("vercel")
	}
	t.Cleanup(func() {
		for range 3 {
			f.router.Health.ReleaseInFlight("vercel")
		}
	})

	sel := f.selectRoute(t, "worker", "")
	winner := sel.Candidates[0].Plan.ID
	if winner == "vercel" || winner == "zcode" {
		t.Fatalf("burst on loaded vercel should fan out to healthy Band 0 sibling (minimax-cn/opencode-go), not %s (%+v)",
			winner, sel.Decision.Candidates)
	}
	if sel.Candidates[0].Nav.ReservedOverflow {
		t.Fatalf("winner must be Band 0, got ReservedOverflow: %+v", sel.Candidates[0].Nav)
	}
}

// Scenario 13: M2 converged minimal invariants:
//   (a) plan.Billing.IsMetered() zero-leak gating in Band 4 even when enabled & fast.
//   (b) target.Fallback cross-family isolation (review-moonshot -> minimax-cn) beats metered Band 4.
//   (c) target.Priority/Weight are inert on balanced routes (aside from deprecated >= 150 alias).
//   (d) Route.Priority ordering (decision < advisor/review-* < bulk/worker) prevents review-*
//       from stealing reserves from advisor.
func TestPortfolioScenario13_ConvergedMinimalInvariants(t *testing.T) {
	f := newPortfolioFixture(t)

	// (a) Metered deepseek/zenmux are enabled and fastest, yet never leak ahead of flat-rate pools.
	workerSel := f.selectRoute(t, "worker", "")
	for _, c := range workerSel.Candidates {
		if c.Plan.ID == "deepseek" || c.Plan.ID == "zenmux" {
			if c.Nav.Band != api.NavBandMetered {
				t.Fatalf("metered plan %s got band %q, want metered", c.Plan.ID, c.Nav.Band)
			}
			if c.Nav.QuotaTollSec != 0 {
				t.Fatalf("metered toll floor must be ablated on balanced route for %s, got %.2f", c.Plan.ID, c.Nav.QuotaTollSec)
			}
		}
	}
	if workerSel.Candidates[0].Nav.Band != api.NavBandPrimary {
		t.Fatalf("worker winner must be Band 0 primary, got %+v", workerSel.Candidates[0].Nav)
	}

	// (b) review-moonshot cross-family fallback (minimax-cn, fallback: true) sits in Band 3,
	// beats any metered plan in Band 4, and never claims reserves on minimax-cn.
	for i := range f.snap.Routes {
		if f.snap.Routes[i].ID == "review-moonshot" {
			f.snap.Routes[i].Targets = append(f.snap.Routes[i].Targets, config.Target{Plan: "deepseek", Model: "deepseek-flash"})
		}
	}
	f.snap.Plans["deepseek"].Models["deepseek-flash"].Tier = config.TierFrontier
	rmSel := f.selectRoute(t, "review-moonshot", "")
	mm, ok := findPlan(rmSel, "minimax-cn")
	if !ok || mm.Nav.Band != api.NavBandFallback {
		t.Fatalf("review-moonshot minimax-cn must sit in Band 3 fallback: %+v", mm.Nav)
	}
	ds, ok := findPlan(rmSel, "deepseek")
	if !ok || ds.Nav.Band != api.NavBandMetered {
		t.Fatalf("review-moonshot deepseek must sit in Band 4 metered: %+v", ds.Nav)
	}
	// Exhaust primary moonshot providers -> Band 3 minimax-cn rescues before fast metered deepseek.
	f.router.Health.EnterPlanCooldown("kimi-code-cn", "plan", "429", time.Hour, f.now)
	f.router.Health.EnterPlanCooldown("opencode-go", "plan", "429", time.Hour, f.now)
	f.router.Health.EnterPlanCooldown("commandcode", "plan", "429", time.Hour, f.now)
	rmFallback := f.selectRoute(t, "review-moonshot", "")
	if rmFallback.Candidates[0].Plan.ID != "minimax-cn" {
		t.Fatalf("Band 3 fallback minimax-cn must beat Band 4 metered deepseek, got %s (%+v)",
			rmFallback.Candidates[0].Plan.ID, rmFallback.Decision.Candidates)
	}

	// (c) target.Priority (< 150) and target.Weight are inert on balanced routes.
	f.router.Health.ResetCooldown("opencode-go")
	f.router.Health.ResetCooldown("commandcode")
	baseline := f.selectRoute(t, "review-glm", "")
	for i := range f.snap.Routes {
		if f.snap.Routes[i].ID == "review-glm" {
			f.snap.Routes[i].Targets[0].Priority = 140
			f.snap.Routes[i].Targets[0].Weight = 0.01
			f.snap.Routes[i].Targets[1].Priority = 1
			f.snap.Routes[i].Targets[1].Weight = 100
		}
	}
	perturbed := f.selectRoute(t, "review-glm", "")
	if perturbed.Candidates[0].Plan.ID != baseline.Candidates[0].Plan.ID ||
		perturbed.Candidates[0].Target.Model != baseline.Candidates[0].Target.Model {
		t.Fatalf("priority/weight perturbation changed balanced winner: baseline=%s/%s perturbed=%s/%s",
			baseline.Candidates[0].Plan.ID, baseline.Candidates[0].Target.Model,
			perturbed.Candidates[0].Plan.ID, perturbed.Candidates[0].Target.Model)
	}
	for _, c := range perturbed.Candidates {
		if c.Nav.PriorityBiasSec != 0 || c.Scores.Priority != 0 || c.Scores.Weight != 0 {
			t.Fatalf("expected zero priority/weight bias on balanced route, got nav=%+v scores=%+v", c.Nav, c.Scores)
		}
	}

	// (d) Route.Priority (decision < advisor == review-* < bulk < worker):
	// review-glm does NOT steal reserves from advisor on shared zcode.
	advSel := f.selectRoute(t, "advisor", "")
	advZ, ok := findPlan(advSel, "zcode")
	if !ok || advZ.Nav.ReservePct != 0 {
		t.Fatalf("advisor must not have zcode reserved by equal-priority review-glm: %+v", advZ.Nav)
	}
	// Meanwhile bulk (50) and worker (100) still reserve zcode for advisor/review-glm (20).
	bulkSel := f.selectRoute(t, "bulk", "")
	bulkZ, ok := findPlan(bulkSel, "zcode")
	if !ok || bulkZ.Nav.ReservePct != 25 {
		t.Fatalf("bulk must reserve 25%% of zcode for advisor/review-glm: %+v", bulkZ.Nav)
	}
	// Also verify deprecated priority >= 150 alias keeps unmigrated review-moonshot target in Band 3.
	for i := range f.snap.Routes {
		if f.snap.Routes[i].ID == "review-moonshot" {
			for j := range f.snap.Routes[i].Targets {
				if f.snap.Routes[i].Targets[j].Plan == "minimax-cn" {
					f.snap.Routes[i].Targets[j].Fallback = false
					f.snap.Routes[i].Targets[j].Priority = 180
				}
			}
		}
	}
	aliasSel := f.selectRoute(t, "review-moonshot", "")
	mmAlias, _ := findPlan(aliasSel, "minimax-cn")
	if mmAlias.Nav.Band != api.NavBandFallback {
		t.Fatalf("deprecated priority 180 without fallback: true must alias to Band 3 fallback: %+v", mmAlias.Nav)
	}
}
