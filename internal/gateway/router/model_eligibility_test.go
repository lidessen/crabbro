package router

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/gateway/provider"
	"github.com/lidessen/crabbro/internal/secret"
)

type fakeEligibilityModule struct {
	provider.SpecModule
	fn func(ctx context.Context, target provider.TargetContext) (map[string]bool, bool, error)
}

func (m fakeEligibilityModule) EligibleModels(ctx context.Context, target provider.TargetContext) (map[string]bool, bool, error) {
	return m.fn(ctx, target)
}

func newEligibilityFixture(t *testing.T, fn func(context.Context, provider.TargetContext) (map[string]bool, bool, error)) (*Router, *config.Snapshot) {
	t.Helper()
	sec := secret.New(t.TempDir())
	for _, k := range []string{"cred-free", "cred-ultra"} {
		if err := sec.Set(k, "secret-"+k); err != nil {
			t.Fatal(err)
		}
	}
	reg := provider.NewEmptyRegistry()
	if err := reg.RegisterPluginModule("plug-elig", fakeEligibilityModule{
		SpecModule: provider.SpecModule{ProviderSpec: provider.ProviderSpec{
			ID:                "elig-p",
			DisplayName:       "Eligibility Provider",
			PluginAuthMethods: []provider.AuthMethodSpec{{Kind: "oauth"}},
		}},
		fn: fn,
	}); err != nil {
		t.Fatal(err)
	}

	planA := &config.Plan{
		ID:         "plan-free",
		Provider:   "elig-p",
		Credential: "cred-free",
		Endpoints:  map[string]*config.EndpointSpec{config.ProtocolGemini: {BaseURL: "https://free.invalid"}},
		Models: map[string]*config.ModelSpec{
			"gemini-auto": {Tier: config.TierStrong, ContextWindow: 128000},
			"gemini-neon": {Tier: config.TierFrontier, ContextWindow: 128000},
		},
	}
	planB := &config.Plan{
		ID:         "plan-ultra",
		Provider:   "elig-p",
		Credential: "cred-ultra",
		Endpoints:  map[string]*config.EndpointSpec{config.ProtocolGemini: {BaseURL: "https://ultra.invalid"}},
		Models: map[string]*config.ModelSpec{
			"gemini-auto": {Tier: config.TierStrong, ContextWindow: 128000},
			"gemini-neon": {Tier: config.TierFrontier, ContextWindow: 128000},
		},
	}
	routeNeon := &config.Route{
		ID:     "neon-route",
		Family: config.FamilyGenerative,
		Match:  config.RouteMatch{Protocols: []string{config.ProtocolGemini}, Models: []string{"gemini-neon"}},
		Policy: config.RoutePolicy{Preset: config.PresetStrictFailover, MaxAttempts: 2},
		Targets: []config.Target{
			{Plan: "plan-free", Model: "gemini-neon", Priority: 1},
			{Plan: "plan-ultra", Model: "gemini-neon", Priority: 2},
		},
	}
	routeAuto := &config.Route{
		ID:     "auto-route",
		Family: config.FamilyGenerative,
		Match:  config.RouteMatch{Protocols: []string{config.ProtocolGemini}, Models: []string{"gemini-auto"}},
		Policy: config.RoutePolicy{Preset: config.PresetStrictFailover, MaxAttempts: 2},
		Targets: []config.Target{
			{Plan: "plan-free", Model: "gemini-auto", Priority: 1},
			{Plan: "plan-ultra", Model: "gemini-auto", Priority: 2},
		},
	}
	plans := map[string]*config.Plan{"plan-free": planA, "plan-ultra": planB}
	snap := &config.Snapshot{
		Generation: 1,
		Plans:      plans,
		AllPlans:   plans,
		Routes:     []*config.Route{routeNeon, routeAuto},
		AllRoutes:  []*config.Route{routeNeon, routeAuto},
	}
	rtr := New(sec, NewSessionCacheStore(16), NewHealthStore(), nil)
	rtr.Providers = reg
	return rtr, snap
}

func TestModelEligibilityFiltersPlansPerAccount(t *testing.T) {
	rtr, snap := newEligibilityFixture(t, func(ctx context.Context, target provider.TargetContext) (map[string]bool, bool, error) {
		if _, ok := ctx.Deadline(); !ok {
			t.Errorf("expected EligibleModels ctx to have a deadline")
		}
		switch target.PlanID {
		case "plan-free":
			if target.CredentialRef != "cred-free" {
				t.Errorf("plan-free CredentialRef = %q, want cred-free", target.CredentialRef)
			}
			return map[string]bool{"gemini-auto": true}, true, nil
		case "plan-ultra":
			if target.CredentialRef != "cred-ultra" {
				t.Errorf("plan-ultra CredentialRef = %q, want cred-ultra", target.CredentialRef)
			}
			return map[string]bool{"gemini-auto": true, "gemini-neon": true}, true, nil
		default:
			return nil, false, nil
		}
	})

	// Requesting gemini-neon must reject plan-free with "model not eligible for account" and pick plan-ultra.
	selNeon, err := rtr.Select(context.Background(), snap, Signals{
		Protocol:       config.ProtocolGemini,
		Family:         config.FamilyGenerative,
		RequestedModel: "gemini-neon",
	})
	if err != nil {
		t.Fatalf("Select(gemini-neon) failed: %v", err)
	}
	if len(selNeon.Candidates) != 1 || selNeon.Candidates[0].Plan.ID != "plan-ultra" {
		t.Fatalf("gemini-neon candidates = %+v, want only plan-ultra", selNeon.Candidates)
	}
	foundReject := false
	for _, c := range selNeon.AllEvaluated {
		if c.Plan != nil && c.Plan.ID == "plan-free" {
			foundReject = true
			if c.Eligible || c.RejectReason != "model not eligible for account" || c.rejectKind != rejectKindOther {
				t.Fatalf("plan-free candidate = (eligible=%v, reason=%q, kind=%v)", c.Eligible, c.RejectReason, c.rejectKind)
			}
		}
	}
	if !foundReject {
		t.Fatal("expected plan-free in AllEvaluated")
	}

	// Requesting gemini-auto can select plan-free (higher priority).
	selAuto, err := rtr.Select(context.Background(), snap, Signals{
		Protocol:       config.ProtocolGemini,
		Family:         config.FamilyGenerative,
		RequestedModel: "gemini-auto",
	})
	if err != nil {
		t.Fatalf("Select(gemini-auto) failed: %v", err)
	}
	if len(selAuto.Candidates) != 2 || selAuto.Candidates[0].Plan.ID != "plan-free" {
		t.Fatalf("gemini-auto candidates[0] = %+v, want plan-free first", selAuto.Candidates)
	}
}

func TestModelEligibilityFailOpenOnUnknownOrError(t *testing.T) {
	cases := []struct {
		name  string
		allow map[string]bool
		known bool
		err   error
	}{
		{"unknown", map[string]bool{"gemini-auto": true}, false, nil},
		{"transient error", map[string]bool{"gemini-auto": true}, true, errors.New("probe timeout")},
		{"nil allowed map", nil, true, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rtr, snap := newEligibilityFixture(t, func(context.Context, provider.TargetContext) (map[string]bool, bool, error) {
				return tc.allow, tc.known, tc.err
			})
			sel, err := rtr.Select(context.Background(), snap, Signals{
				Protocol:       config.ProtocolGemini,
				Family:         config.FamilyGenerative,
				RequestedModel: "gemini-neon",
			})
			if err != nil {
				t.Fatalf("Select failed: %v", err)
			}
			if len(sel.Candidates) != 2 || sel.Candidates[0].Plan.ID != "plan-free" {
				t.Fatalf("expected fail-open with plan-free first, got %d candidates", len(sel.Candidates))
			}
		})
	}
}

func TestModelEligibilityOnlyIneligibleIsNotRateLimit(t *testing.T) {
	rtr, snap := newEligibilityFixture(t, func(context.Context, provider.TargetContext) (map[string]bool, bool, error) {
		return map[string]bool{"gemini-auto": true}, true, nil
	})
	_, err := rtr.Select(context.Background(), snap, Signals{
		Protocol:       config.ProtocolGemini,
		Family:         config.FamilyGenerative,
		RequestedModel: "gemini-neon",
	})
	if err == nil {
		t.Fatal("expected error when no account is eligible")
	}
	var rlErr *RateLimitError
	if errors.As(err, &rlErr) {
		t.Fatalf("expected non-RateLimitError, got %v", rlErr)
	}
}

func TestModelEligibilitySkipsRejectedAndMemoizes(t *testing.T) {
	var freeCalls, ultraCalls atomic.Int32
	rtr, snap := newEligibilityFixture(t, func(_ context.Context, target provider.TargetContext) (map[string]bool, bool, error) {
		switch target.PlanID {
		case "plan-free":
			freeCalls.Add(1)
			return map[string]bool{"gemini-auto": true, "gemini-neon": true}, true, nil
		case "plan-ultra":
			ultraCalls.Add(1)
			return map[string]bool{"gemini-auto": true, "gemini-neon": true}, true, nil
		default:
			return nil, false, nil
		}
	})

	// Cool plan-free so it is rejected locally before EligibleModels is called.
	rtr.Health.EnterKeyCooldownWithReason("plan-free", "cred-free", "auth error", 10*time.Minute, time.Now().UTC())

	// Add a second target on plan-ultra to verify memoization across multiple models in one Select.
	snap.Routes[0].Targets = append(snap.Routes[0].Targets, config.Target{Plan: "plan-ultra", Model: "gemini-auto", Priority: 3})

	sel, err := rtr.Select(context.Background(), snap, Signals{
		Protocol:       config.ProtocolGemini,
		Family:         config.FamilyGenerative,
		RequestedModel: "gemini-neon",
	})
	if err != nil {
		t.Fatalf("Select failed: %v", err)
	}
	if len(sel.Candidates) != 2 || sel.Candidates[0].Plan.ID != "plan-ultra" {
		t.Fatalf("expected 2 plan-ultra candidates, got %d", len(sel.Candidates))
	}
	if freeCalls.Load() != 0 {
		t.Fatalf("expected EligibleModels skipped for cooling plan-free, got %d calls", freeCalls.Load())
	}
	if ultraCalls.Load() != 1 {
		t.Fatalf("expected EligibleModels memoized to 1 call for plan-ultra, got %d calls", ultraCalls.Load())
	}
}

func TestModelEligibilityTimeoutFailsOpen(t *testing.T) {
	rtr, snap := newEligibilityFixture(t, func(ctx context.Context, _ provider.TargetContext) (map[string]bool, bool, error) {
		<-ctx.Done()
		return map[string]bool{"gemini-auto": true}, true, ctx.Err()
	})
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	sel, err := rtr.Select(ctx, snap, Signals{
		Protocol:       config.ProtocolGemini,
		Family:         config.FamilyGenerative,
		RequestedModel: "gemini-neon",
	})
	if err != nil {
		t.Fatalf("Select failed on timeout: %v", err)
	}
	if len(sel.Candidates) != 2 {
		t.Fatalf("expected fail-open with 2 candidates, got %d", len(sel.Candidates))
	}
}
