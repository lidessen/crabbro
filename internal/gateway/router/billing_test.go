package router

import (
	"context"
	"testing"
	"time"

	"github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/gateway/quota"
	"github.com/lidessen/crabbro/pkg/api"
)

func TestBillingQuotaAdjustmentAndNavPace(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

	plain := &config.Plan{ID: "plain"}
	if got := billingQuotaAdjustment(plain, nil, now); got != 0 {
		t.Fatalf("unspecified plan adjustment = %v, want 0", got)
	}
	if p, s := applyBillingNavPace(plain, nil, 0, 0, now); p != 0 || s != 0 {
		t.Fatalf("unspecified nav pace = (%v, %v), want (0, 0)", p, s)
	}

	rollover := &config.Plan{ID: "roll", Billing: &api.PlanBilling{
		Kind:      api.BillingKindCredit,
		Allowance: api.BillingAllowanceRollover,
		ExpiresAt: now.Add(time.Hour).Format(time.RFC3339),
	}}
	if got := billingQuotaAdjustment(rollover, nil, now); got != 0 {
		t.Fatalf("rollover adjustment = %v, want 0", got)
	}
	if p, s := applyBillingNavPace(rollover, nil, 0, 0, now); p != 0 || s != 0 {
		t.Fatalf("rollover nav pace = (%v, %v), want (0, 0)", p, s)
	}

	payg := &config.Plan{ID: "payg", Billing: &api.PlanBilling{
		Kind:      api.BillingKindPayAsYouGo,
		ExpiresAt: now.Add(time.Hour).Format(time.RFC3339),
	}}
	if got := billingQuotaAdjustment(payg, nil, now); got >= 0 {
		t.Fatalf("pay-as-you-go adjustment = %v, want negative bias", got)
	}
	if p, s := applyBillingNavPace(payg, nil, 0, 0, now); p <= 0 || s != 0 {
		t.Fatalf("pay-as-you-go nav pace = (%v, %v), want (pressure>0, spare=0)", p, s)
	}

	sub := &config.Plan{ID: "sub", Billing: &api.PlanBilling{Kind: api.BillingKindSubscription}}
	if got := billingQuotaAdjustment(sub, nil, now); got <= 0 {
		t.Fatalf("recurring subscription adjustment = %v, want positive bias", got)
	}
	if p, s := applyBillingNavPace(sub, nil, 0, 0, now); p != 0 || s <= 0 {
		t.Fatalf("recurring subscription nav pace = (%v, %v), want (0, spare>0)", p, s)
	}
	// Hot subscription must not receive recurring preference.
	hotUsage := 97.0
	if got := billingQuotaAdjustment(sub, &quota.RemoteQuota{UsagePct: &hotUsage}, now); got != 0 {
		t.Fatalf("hot subscription adjustment = %v, want 0", got)
	}
	if p, s := applyBillingNavPace(sub, &quota.RemoteQuota{UsagePct: &hotUsage}, 0.7, 0, now); p != 0.7 || s != 0 {
		t.Fatalf("hot subscription nav pace = (%v, %v), want (0.7, 0)", p, s)
	}

	pass := &config.Plan{ID: "pass", Billing: &api.PlanBilling{
		Kind:      api.BillingKindTokenPass,
		Allowance: api.BillingAllowanceExpiring,
		ExpiresAt: now.Add(2 * time.Hour).Format(time.RFC3339),
	}}
	near := billingQuotaAdjustment(pass, nil, now)
	if near <= billingQuotaAdjustment(sub, nil, now) {
		t.Fatalf("soon-expiring pass (%v) should outrank recurring subscription (%v)", near, billingQuotaAdjustment(sub, nil, now))
	}
	usedPct := 95.0
	if exhausted := billingQuotaAdjustment(pass, &quota.RemoteQuota{UsagePct: &usedPct}, now); exhausted >= near {
		t.Fatalf("higher usage (%v) should scale down expiring boost (%v)", exhausted, near)
	}
	full := 100.0
	if got := billingQuotaAdjustment(pass, &quota.RemoteQuota{UsagePct: &full}, now); got != 0 {
		t.Fatalf("exhausted expiring pass adjustment = %v, want 0", got)
	}
	// Past expiry does not fabricate urgency or block routing.
	expired := &config.Plan{ID: "exp", Billing: &api.PlanBilling{
		Kind:      api.BillingKindTokenPass,
		ExpiresAt: now.Add(-time.Hour).Format(time.RFC3339),
	}}
	if got := billingQuotaAdjustment(expired, nil, now); got != 0 {
		t.Fatalf("past expiry adjustment = %v, want 0", got)
	}
}

func TestRouterPrefersExpiringPassAndRecurringOverPayAsYouGo(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	mkPlan := func(id string, billing *api.PlanBilling) *config.Plan {
		return &config.Plan{
			ID:         id,
			Credential: "ref_" + id,
			Billing:    billing,
			Endpoints:  map[string]*config.EndpointSpec{config.ProtocolAnthropic: {BaseURL: "https://example.com"}},
			Models:     map[string]*config.ModelSpec{"m": {Tier: config.TierStrong}},
		}
	}
	passPlan := mkPlan("pass", &api.PlanBilling{
		Kind:      api.BillingKindTokenPass,
		Allowance: api.BillingAllowanceExpiring,
		ExpiresAt: now.Add(2 * time.Hour).Format(time.RFC3339),
	})
	subPlan := mkPlan("sub", &api.PlanBilling{
		Kind:      api.BillingKindSubscription,
		Cycle:     api.BillingCycleMonthly,
		Allowance: api.BillingAllowanceRecurring,
	})
	paygPlan := mkPlan("payg", &api.PlanBilling{
		Kind:      api.BillingKindPayAsYouGo,
		Cycle:     api.BillingCycleUsage,
		Allowance: api.BillingAllowanceMetered,
	})

	snap := &config.Snapshot{
		Plans: map[string]*config.Plan{"pass": passPlan, "sub": subPlan, "payg": paygPlan},
		Routes: []*config.Route{{
			ID:     "coding",
			Family: config.FamilyGenerative,
			Policy: config.RoutePolicy{Preset: config.PresetBalanced},
			Targets: []config.Target{
				{Plan: "payg", Model: "m", Priority: 1},
				{Plan: "sub", Model: "m", Priority: 2},
				{Plan: "pass", Model: "m", Priority: 3},
			},
		}},
	}
	r := New(nil, nil, nil, nil)
	r.Now = func() time.Time { return now }

	sel, err := r.Select(context.Background(), snap, Signals{
		Protocol:       config.ProtocolAnthropic,
		Family:         config.FamilyGenerative,
		RequestedModel: "coding",
		TurnPhase:      PhaseColdStart,
		RequestedTier:  config.TierStrong,
	})
	if err != nil {
		t.Fatalf("Select: %v", err)
	}
	if len(sel.Candidates) != 3 {
		t.Fatalf("expected 3 candidates, got %d", len(sel.Candidates))
	}
	if sel.Candidates[0].Plan.ID != "pass" || sel.Candidates[1].Plan.ID != "sub" || sel.Candidates[2].Plan.ID != "payg" {
		t.Fatalf("unexpected balanced ranking: %s, %s, %s",
			sel.Candidates[0].Plan.ID, sel.Candidates[1].Plan.ID, sel.Candidates[2].Plan.ID)
	}

	// Verify economy/background profile orders identically with larger rebate spread.
	selEco, err := r.Select(context.Background(), snap, Signals{
		Urgency:        UrgencyBackground,
		Protocol:       config.ProtocolAnthropic,
		Family:         config.FamilyGenerative,
		RequestedModel: "coding",
		TurnPhase:      PhaseColdStart,
		RequestedTier:  config.TierStrong,
	})
	if err != nil {
		t.Fatalf("Select economy: %v", err)
	}
	if selEco.Candidates[0].Plan.ID != "pass" || selEco.Candidates[1].Plan.ID != "sub" || selEco.Candidates[2].Plan.ID != "payg" {
		t.Fatalf("unexpected economy ranking: %s, %s, %s",
			selEco.Candidates[0].Plan.ID, selEco.Candidates[1].Plan.ID, selEco.Candidates[2].Plan.ID)
	}
}
