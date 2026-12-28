package router

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/gateway/quota"
	"github.com/lidessen/crabbro/pkg/api"
)

func evalBillingNav(plan *config.Plan, q *quota.RemoteQuota, now time.Time) navQuotaResult {
	r := New(nil, nil, nil, nil)
	if q != nil {
		r.Quotas = quotaFixture{plan.ID: q}
	}
	return r.navQuotaEval(plan, "", 0, false, now)
}

func TestBillingQuotaAdjustmentAndNavPace(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

	plain := &config.Plan{ID: "plain"}
	if got := billingQuotaAdjustment(plain, nil, now); got != 0 {
		t.Fatalf("unspecified plan adjustment = %v, want 0", got)
	}
	if res := evalBillingNav(plain, nil, now); res.tollSec != 0 {
		t.Fatalf("unspecified nav eval = %+v, want tollSec=0", res)
	}

	rollover := &config.Plan{ID: "roll", Billing: &api.PlanBilling{
		Kind:      api.BillingKindCredit,
		Allowance: api.BillingAllowanceRollover,
		ExpiresAt: now.Add(time.Hour).Format(time.RFC3339),
	}}
	if got := billingQuotaAdjustment(rollover, nil, now); got != 0 {
		t.Fatalf("rollover adjustment = %v, want 0", got)
	}
	if res := evalBillingNav(rollover, nil, now); res.tollSec != 0 {
		t.Fatalf("rollover nav eval = %+v, want tollSec=0", res)
	}

	payg := &config.Plan{ID: "payg", Billing: &api.PlanBilling{
		Kind:      api.BillingKindPayAsYouGo,
		ExpiresAt: now.Add(time.Hour).Format(time.RFC3339),
	}}
	if got := billingQuotaAdjustment(payg, nil, now); got >= 0 {
		t.Fatalf("pay-as-you-go adjustment = %v, want negative bias", got)
	}
	if res := evalBillingNav(payg, nil, now); res.tollSec <= 0 {
		t.Fatalf("pay-as-you-go nav eval = %+v, want positive toll", res)
	}

	sub := &config.Plan{ID: "sub", Billing: &api.PlanBilling{Kind: api.BillingKindSubscription}}
	if got := billingQuotaAdjustment(sub, nil, now); got <= 0 {
		t.Fatalf("recurring subscription adjustment = %v, want positive bias", got)
	}
	if res := evalBillingNav(sub, nil, now); res.tollSec >= 0 {
		t.Fatalf("recurring subscription nav eval = %+v, want rebate (tollSec<0)", res)
	}
	// Hot subscription must not receive recurring preference.
	hotUsage := 97.0
	if got := billingQuotaAdjustment(sub, &quota.RemoteQuota{UsagePct: &hotUsage}, now); got != 0 {
		t.Fatalf("hot subscription adjustment = %v, want 0", got)
	}
	if res := evalBillingNav(sub, &quota.RemoteQuota{UsagePct: &hotUsage}, now); res.tollSec <= 0 {
		t.Fatalf("hot subscription nav eval = %+v, want positive toll", res)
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

func TestBillingExpiryMild30dBoundariesAndMonotonicity(t *testing.T) {
	expiry := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	pass := &config.Plan{ID: "pass", Billing: &api.PlanBilling{
		Kind:      api.BillingKindTokenPass,
		Allowance: api.BillingAllowanceExpiring,
		ExpiresAt: expiry.Format(time.RFC3339),
	}}

	// Strictly zero at >= 30d and when already expired.
	for _, left := range []time.Duration{45 * 24 * time.Hour, 30*24*time.Hour + time.Second, 30 * 24 * time.Hour, 0, -time.Hour} {
		now := expiry.Add(-left)
		if got := billingExpiryMildBoost(expiry, now); got != 0 {
			t.Fatalf("left=%v: billingExpiryMildBoost = %v, want 0", left, got)
		}
		if got := billingQuotaAdjustment(pass, nil, now); got != 0 {
			t.Fatalf("left=%v: billingQuotaAdjustment = %v, want 0", left, got)
		}
		if res := evalBillingNav(pass, nil, now); res.tollSec != 0 {
			t.Fatalf("left=%v: evalBillingNav = %+v, want tollSec=0", left, res)
		}
	}

	// Exact midpoint of the 30-day ramp.
	if got, want := billingExpiryMildBoost(expiry, expiry.Add(-15*24*time.Hour)), billingExpiryMildMax*0.5; math.Abs(got-want) > 1e-12 {
		t.Fatalf("15d mild boost = %.15f, want %.15f", got, want)
	}

	// Monotonic non-decreasing rebate as remaining time decreases, capped at
	// per-plane ceilings, and continuous across the 30d and 24h boundaries.
	sampleLefts := []time.Duration{
		30 * 24 * time.Hour,
		30*24*time.Hour - time.Second,
		20 * 24 * time.Hour,
		15 * 24 * time.Hour,
		24*time.Hour + time.Second,
		24 * time.Hour,
		24*time.Hour - time.Second,
		18 * time.Hour,
		12 * time.Hour,
		6 * time.Hour,
		4 * time.Hour,
		2 * time.Hour,
		time.Hour,
		time.Minute,
		time.Second,
		time.Millisecond,
	}
	prevMild := -1.0
	prevScore := -1.0
	prevRebate := -1.0
	for _, left := range sampleLefts {
		now := expiry.Add(-left)
		mild := billingExpiryMildBoost(expiry, now)
		score := billingQuotaAdjustment(pass, nil, now)
		rebate := -evalBillingNav(pass, nil, now).tollSec

		if mild < prevMild {
			t.Fatalf("mild boost not monotonic at left=%v: %v < %v", left, mild, prevMild)
		}
		if mild > billingExpiryMildMax {
			t.Fatalf("mild boost exceeds peak at left=%v: %v > %v", left, mild, billingExpiryMildMax)
		}
		if score < prevScore {
			t.Fatalf("billingQuotaAdjustment not monotonic at left=%v: %v < %v", left, score, prevScore)
		}
		if score > expiryBoostMax {
			t.Fatalf("billingQuotaAdjustment exceeds cap at left=%v: %v > %v", left, score, expiryBoostMax)
		}
		if rebate < prevRebate-1e-12 {
			t.Fatalf("nav rebate not monotonic at left=%v: %v < %v", left, rebate, prevRebate)
		}
		if rebate > navQuotaRebateCapFast+1e-12 {
			t.Fatalf("nav rebate exceeds cap at left=%v: %v > %v", left, rebate, navQuotaRebateCapFast)
		}
		prevMild, prevScore, prevRebate = mild, score, rebate
	}

	// Continuity around 30d and 24h transitions (1s steps).
	score30dMinus := billingQuotaAdjustment(pass, nil, expiry.Add(-(30*24*time.Hour - time.Second)))
	if score30dMinus <= 0 || score30dMinus > 1e-5 {
		t.Fatalf("30d-1s score = %.10f, want small positive continuous step", score30dMinus)
	}
	score24hPlus := billingQuotaAdjustment(pass, nil, expiry.Add(-(24*time.Hour + time.Second)))
	score24h := billingQuotaAdjustment(pass, nil, expiry.Add(-24*time.Hour))
	score24hMinus := billingQuotaAdjustment(pass, nil, expiry.Add(-(24*time.Hour - time.Second)))
	if math.Abs(score24h-score24hPlus) > 1e-6 || math.Abs(score24hMinus-score24h) > 5e-6 {
		t.Fatalf("24h discontinuity in score: plus=%.10f exact=%.10f minus=%.10f", score24hPlus, score24h, score24hMinus)
	}
	rebate24hPlus := -evalBillingNav(pass, nil, expiry.Add(-(24*time.Hour + time.Second))).tollSec
	rebate24h := -evalBillingNav(pass, nil, expiry.Add(-24*time.Hour)).tollSec
	rebate24hMinus := -evalBillingNav(pass, nil, expiry.Add(-(24*time.Hour - time.Second))).tollSec
	if math.Abs(rebate24h-rebate24hPlus) > 1e-4 || math.Abs(rebate24hMinus-rebate24h) > 1e-4 {
		t.Fatalf("24h discontinuity in nav rebate: plus=%.10f exact=%.10f minus=%.10f", rebate24hPlus, rebate24h, rebate24hMinus)
	}

	// Near-zero remaining time converges to baseline ceilings.
	nearZero := expiry.Add(-time.Millisecond)
	if got := billingQuotaAdjustment(pass, nil, nearZero); got != expiryBoostMax {
		t.Fatalf("t->0+ score = %.15f, want %.15f", got, expiryBoostMax)
	}
	if rebate := -evalBillingNav(pass, nil, nearZero).tollSec; math.Abs(rebate-navQuotaRebateCapFast) > 1e-9 {
		t.Fatalf("t->0+ nav rebate = %.15f, want %.15f", rebate, navQuotaRebateCapFast)
	}
	if got := billingExpiryMildBoost(expiry, nearZero); math.Abs(got-billingExpiryMildMax) > 1e-9 {
		t.Fatalf("t->0+ mild boost = %.15f, want %.15f", got, billingExpiryMildMax)
	}
}

func TestBillingCreditRecurringCombination(t *testing.T) {
	expiry := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	creditRecurring := &config.Plan{ID: "cred-rec", Billing: &api.PlanBilling{
		Kind:      api.BillingKindCredit,
		Allowance: api.BillingAllowanceRecurring,
		ExpiresAt: expiry.Format(time.RFC3339),
	}}

	// Outside 30d: recurring bias/rebate floor only.
	nowFar := expiry.Add(-31 * 24 * time.Hour)
	if got := billingQuotaAdjustment(creditRecurring, nil, nowFar); got != billingRecurringScoreBias {
		t.Fatalf("credit+recurring 31d score = %v, want %v", got, billingRecurringScoreBias)
	}
	if res := evalBillingNav(creditRecurring, nil, nowFar); math.Abs(res.tollSec+navBillingRecurRebateSec) > 1e-9 {
		t.Fatalf("credit+recurring 31d nav = %+v, want tollSec=-%v", res, navBillingRecurRebateSec)
	}

	// At 15d: log expiry rebate (-ln(2) ~= -0.69s) already exceeds recurring floor (-0.3s).
	now15d := expiry.Add(-15 * 24 * time.Hour)
	if got := billingQuotaAdjustment(creditRecurring, nil, now15d); got != billingRecurringScoreBias {
		t.Fatalf("credit+recurring 15d score = %v, want %v", got, billingRecurringScoreBias)
	}
	if res := evalBillingNav(creditRecurring, nil, now15d); res.tollSec >= -navBillingRecurRebateSec {
		t.Fatalf("credit+recurring 15d nav = %+v, want stronger rebate than -%v", res, navBillingRecurRebateSec)
	}

	// Inside 24h: expiry sprint overtakes recurring bias and floor strongly.
	now23h := expiry.Add(-23 * time.Hour)
	wantScore := min(expiryBoostMax, expiryBoostMax*expiryTimeFactor(expiry, now23h, expiryBoostHorizon)+billingExpiryMildBoost(expiry, now23h))
	if got := billingQuotaAdjustment(creditRecurring, nil, now23h); got != wantScore || got <= billingRecurringScoreBias {
		t.Fatalf("credit+recurring 23h score = %.15f, want %.15f (> %v)", got, wantScore, billingRecurringScoreBias)
	}
	now20h := expiry.Add(-20 * time.Hour)
	if res := evalBillingNav(creditRecurring, nil, now20h); res.tollSec >= -2.0 {
		t.Fatalf("credit+recurring 20h nav = %+v, want strong expiry rebate", res)
	}

	// Past expiry: falls back to recurring bias/floor unchanged.
	nowPast := expiry.Add(time.Hour)
	if got := billingQuotaAdjustment(creditRecurring, nil, nowPast); got != billingRecurringScoreBias {
		t.Fatalf("credit+recurring past score = %v, want %v", got, billingRecurringScoreBias)
	}
	if res := evalBillingNav(creditRecurring, nil, nowPast); math.Abs(res.tollSec+navBillingRecurRebateSec) > 1e-9 {
		t.Fatalf("credit+recurring past nav = %+v, want tollSec=-%v", res, navBillingRecurRebateSec)
	}
}

func TestBillingMild30dZeroImpactOnMeteredRolloverAndUnspecified(t *testing.T) {
	expiry := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	plain := &config.Plan{ID: "plain"}
	rollover := &config.Plan{ID: "roll", Billing: &api.PlanBilling{
		Kind:      api.BillingKindCredit,
		Allowance: api.BillingAllowanceRollover,
		ExpiresAt: expiry.Format(time.RFC3339),
	}}
	metered := &config.Plan{ID: "metered", Billing: &api.PlanBilling{
		Kind:      api.BillingKindCredit,
		Allowance: api.BillingAllowanceMetered,
		ExpiresAt: expiry.Format(time.RFC3339),
	}}
	payg := &config.Plan{ID: "payg", Billing: &api.PlanBilling{
		Kind:      api.BillingKindPayAsYouGo,
		ExpiresAt: expiry.Format(time.RFC3339),
	}}

	for _, left := range []time.Duration{29 * 24 * time.Hour, 15 * 24 * time.Hour, 24 * time.Hour, 2 * time.Hour, time.Second} {
		now := expiry.Add(-left)
		if got := billingQuotaAdjustment(plain, nil, now); got != 0 {
			t.Fatalf("left=%v plain score = %v, want 0", left, got)
		}
		if res := evalBillingNav(plain, nil, now); res.tollSec != 0 {
			t.Fatalf("left=%v plain nav = %+v, want tollSec=0", left, res)
		}
		if got := billingQuotaAdjustment(rollover, nil, now); got != 0 {
			t.Fatalf("left=%v rollover score = %v, want 0", left, got)
		}
		if res := evalBillingNav(rollover, nil, now); res.tollSec != 0 {
			t.Fatalf("left=%v rollover nav = %+v, want tollSec=0", left, res)
		}
		for _, m := range []*config.Plan{metered, payg} {
			if got := billingQuotaAdjustment(m, nil, now); got != billingMeteredScoreBias {
				t.Fatalf("left=%v %s score = %v, want %v", left, m.ID, got, billingMeteredScoreBias)
			}
			if res := evalBillingNav(m, nil, now); res.tollSec != navBillingMeteredTollSec {
				t.Fatalf("left=%v %s nav = %+v, want tollSec=%v", left, m.ID, res, navBillingMeteredTollSec)
			}
		}
	}
}

func TestNavBillingExpiryThresholdUnchangedAndNoScoreThreshold(t *testing.T) {
	expiry := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	pass := &config.Plan{ID: "pass", Billing: &api.PlanBilling{
		Kind:      api.BillingKindTokenPass,
		Allowance: api.BillingAllowanceExpiring,
		ExpiresAt: expiry.Format(time.RFC3339),
	}}

	atThreshold := 90.0    // remaining = 0.10 (at navExpiryMinRemaining)
	belowThreshold := 90.1 // remaining = 0.099 (below navExpiryMinRemaining)
	lowRemaining := 95.0   // remaining = 0.05 (below navExpiryMinRemaining)

	for _, left := range []time.Duration{12 * time.Hour, time.Second} {
		now := expiry.Add(-left)
		// With ExpiresAt on the remote quota window too, at 10% remaining and
		// <=12h left (tau <= 0.017), r/tau >= 6 -> earns expiry rebate.
		qAt := &quota.RemoteQuota{UsagePct: &atThreshold, ExpiresAt: &expiry}
		if res := evalBillingNav(pass, qAt, now); res.tollSec >= 0 {
			t.Fatalf("left=%v at 10%% nav = %+v, want expiry rebate", left, res)
		}
		// Below 10% remaining must never earn an expiry rebate.
		qBelow := &quota.RemoteQuota{UsagePct: &belowThreshold, ExpiresAt: &expiry}
		if res := evalBillingNav(pass, qBelow, now); res.tollSec < 0 {
			t.Fatalf("left=%v below 10%% nav = %+v, must not earn rebate", left, res)
		}
		qLow := &quota.RemoteQuota{UsagePct: &lowRemaining, ExpiresAt: &expiry}
		if res := evalBillingNav(pass, qLow, now); res.tollSec < 0 {
			t.Fatalf("left=%v at 5%% nav = %+v, must not earn rebate", left, res)
		}

		// quota_score.go has no 10% threshold and scales linearly by remainingUsableRatio.
		wantCombinedScore := min(expiryBoostMax, expiryBoostMax*expiryTimeFactor(expiry, now, expiryBoostHorizon)+billingExpiryMildBoost(expiry, now))
		if got, want := billingQuotaAdjustment(pass, &quota.RemoteQuota{UsagePct: &lowRemaining}, now), wantCombinedScore*0.05; math.Abs(got-want) > 1e-15 {
			t.Fatalf("left=%v at 5%% score = %.15f, want %.15f", left, got, want)
		}
	}
}
