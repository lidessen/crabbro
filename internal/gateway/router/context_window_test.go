package router

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/gateway/provider"
	"github.com/lidessen/crabbro/internal/secret"
)

func contextWindowSignals(model string, tokens int) Signals {
	return Signals{
		Protocol:             config.ProtocolAnthropic,
		Family:               config.FamilyGenerative,
		RequestedModel:       model,
		TurnPhase:            PhaseColdStart,
		MessageCount:         1,
		EstimatedInputTokens: tokens,
	}
}

func TestContextWindowPureRejectionClassification(t *testing.T) {
	t.Run("all healthy targets exceed contextWindow", func(t *testing.T) {
		r, snap, _, _ := setupRouterFixture(t)
		for _, plan := range snap.Plans {
			for _, ms := range plan.Models {
				ms.ContextWindow = 1024
			}
		}
		sel, err := r.Select(context.Background(), snap, contextWindowSignals("coding-main", 5000))
		var ce *ContextWindowError
		if !errors.As(err, &ce) || !errors.Is(err, ErrContextWindowExceeded) {
			t.Fatalf("expected contextWindow error, got %v", err)
		}
		if sel == nil || len(sel.Candidates) != 0 || len(sel.AllEvaluated) != 2 {
			t.Fatalf("unexpected selection: %+v", sel)
		}
		if ce.RouteID != "coding-main" || ce.EstimatedInputTokens != 5000 || ce.MaxContextWindow != 1024 {
			t.Fatalf("unexpected context error details: %+v", ce)
		}
		for _, c := range sel.AllEvaluated {
			if c.Eligible || c.RejectReason != "exceeds model contextWindow" {
				t.Fatalf("unexpected candidate: %+v", c)
			}
		}
	})

	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, r *Router, snap *config.Snapshot)
	}{
		{
			name: "cooldown sibling plus contextWindow target",
			setup: func(t *testing.T, r *Router, snap *config.Snapshot) {
				r.Now = func() time.Time { return time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC) }
				r.Health.EnterPlanCooldown("kimi-coding", "plan", "rate limited (429)", time.Minute, r.Now())
			},
		},
		{
			name: "quota exhausted sibling plus contextWindow target",
			setup: func(t *testing.T, r *Router, snap *config.Snapshot) {
				r.Health.BlockExhaustedQuota("kimi-coding", "k1", "quota exhausted")
			},
		},
		{
			name: "disabled sibling plus contextWindow target",
			setup: func(t *testing.T, r *Router, snap *config.Snapshot) {
				disabled := false
				snap.Routes[0].Targets[0].Enabled = &disabled
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, snap, _, _ := setupRouterFixture(t)
			// Only the healthy sibling exceeds its model contextWindow; the
			// unavailable sibling is ignored when classifying the failure.
			snap.Plans["glm-coding"].Models["glm-4.7"].ContextWindow = 1024
			tc.setup(t, r, snap)
			sel, err := r.Select(context.Background(), snap, contextWindowSignals("coding-main", 5000))
			var ce *ContextWindowError
			if !errors.As(err, &ce) || !errors.Is(err, ErrContextWindowExceeded) {
				t.Fatalf("expected pure contextWindow error, got %v", err)
			}
			if ce.RouteID != "coding-main" || ce.EstimatedInputTokens != 5000 || ce.MaxContextWindow != 1024 {
				t.Fatalf("unexpected context error details: %+v", ce)
			}
			if sel == nil || len(sel.Candidates) != 0 {
				t.Fatalf("unexpected selection: %+v", sel)
			}
		})
	}

	t.Run("all unavailable targets keep existing failure", func(t *testing.T) {
		r, snap, _, _ := setupRouterFixture(t)
		for _, plan := range snap.Plans {
			for _, ms := range plan.Models {
				ms.ContextWindow = 1024
			}
		}
		r.Health.BlockExhaustedQuota("kimi-coding", "k1", "quota exhausted")
		r.Health.BlockExhaustedQuota("glm-coding", "k2", "quota exhausted")
		sel, err := r.Select(context.Background(), snap, contextWindowSignals("coding-main", 5000))
		if err == nil || errors.Is(err, ErrContextWindowExceeded) {
			t.Fatalf("all-unavailable route must not be classified as contextWindow: %v", err)
		}
		if sel == nil || len(sel.AllEvaluated) != 2 {
			t.Fatalf("unexpected selection: %+v", sel)
		}
		for _, c := range sel.AllEvaluated {
			if c.Eligible || c.RejectReason != "quota exhausted" {
				t.Fatalf("expected quota rejection, got %+v", c)
			}
		}
	})

	t.Run("healthy capability mismatch is not contextWindow", func(t *testing.T) {
		r, snap, _, _ := setupRouterFixture(t)
		snap.Routes[0].Targets = snap.Routes[0].Targets[:1]
		snap.Plans["kimi-coding"].Models["kimi-k2.5"].ContextWindow = 1024
		snap.Plans["kimi-coding"].Models["kimi-k2.5"].Capabilities.Tools = false
		sig := contextWindowSignals("coding-main", 5000)
		sig.NeedTools = true
		sel, err := r.Select(context.Background(), snap, sig)
		if err == nil || errors.Is(err, ErrContextWindowExceeded) {
			t.Fatalf("capability mismatch must not be classified as contextWindow: %v", err)
		}
		if sel == nil || len(sel.AllEvaluated) == 0 {
			t.Fatalf("unexpected selection: %+v", sel)
		}
	})

	t.Run("missing model is not contextWindow", func(t *testing.T) {
		r, snap, _, _ := setupRouterFixture(t)
		snap.Routes[0].Targets = []config.Target{{Plan: "kimi-coding", Model: "missing-model", Priority: 10}}
		snap.Routes[0].Targets[0].EndpointProtocol = config.ProtocolAnthropic
		sel, err := r.Select(context.Background(), snap, contextWindowSignals("coding-main", 5000))
		if err == nil || errors.Is(err, ErrContextWindowExceeded) {
			t.Fatalf("missing model must not be classified as contextWindow: %v", err)
		}
		if sel == nil || sel.AllEvaluated[0].RejectReason != "model not declared on plan" {
			t.Fatalf("unexpected selection: %+v", sel)
		}
	})

	t.Run("direct route pure contextWindow", func(t *testing.T) {
		r, snap, _, _ := setupRouterFixture(t)
		snap.Plans["kimi-coding"].Models["kimi-k2.5"].ContextWindow = 1024
		sel, err := r.Select(context.Background(), snap, contextWindowSignals("kimi-coding/kimi-k2.5", 5000))
		var ce *ContextWindowError
		if !errors.As(err, &ce) || !errors.Is(err, ErrContextWindowExceeded) {
			t.Fatalf("expected direct contextWindow error, got %v", err)
		}
		if sel == nil || ce.MaxContextWindow != 1024 || ce.EstimatedInputTokens != 5000 {
			t.Fatalf("unexpected direct context error: ce=%+v sel=%+v", ce, sel)
		}
	})
}

func TestContextWindowUnknownFallbackDoesNotReject(t *testing.T) {
	sec := secret.New(t.TempDir())
	if err := sec.Set("k1", "secret"); err != nil {
		t.Fatal(err)
	}
	planYAML := `version: 1
id: open-plan
credential: k1
endpoints:
  anthropic:
    baseUrl: https://example.com/anthropic
models:
  - future-unconfigured
  - deepseek/deepseek-v4.1-flash
  - explicit-200k
`
	catalogYAML := `version: 1
defaults:
  deepseek-v4.1-flash:
    contextWindow: 128000
  explicit-200k:
    contextWindow: 200000
`
	cat, diags := config.ParseModelCatalogBytes(config.ModelsCatalogFile, []byte(catalogYAML))
	if len(diags) != 0 {
		t.Fatalf("unexpected catalog diagnostics: %+v", diags)
	}
	plan, diags := config.ValidatePlanBytesWithCatalog("open-plan.yaml", "open-plan", []byte(planYAML), nil, cat)
	if len(diags) != 0 {
		t.Fatalf("unexpected plan diagnostics: %+v", diags)
	}
	if got := plan.Models["future-unconfigured"]; got.ContextWindow != provider.DefaultModelContextWindow || got.HasKnownContextWindow() {
		t.Fatalf("expected unknown fallback contextWindow on future-unconfigured: %+v", got)
	}
	if got := plan.Models["deepseek/deepseek-v4.1-flash"]; got.ContextWindow != 128000 || !got.HasKnownContextWindow() {
		t.Fatalf("expected known canonical contextWindow on deepseek/deepseek-v4.1-flash: %+v", got)
	}
	if got := plan.Models["explicit-200k"]; got.ContextWindow != 200000 || !got.HasKnownContextWindow() {
		t.Fatalf("expected known explicit 200k contextWindow: %+v", got)
	}

	r := New(sec, NewSessionCacheStore(16), NewHealthStore(), nil)
	snap := &config.Snapshot{
		Generation: 1,
		Plans:      map[string]*config.Plan{"open-plan": plan},
		AllPlans:   map[string]*config.Plan{"open-plan": plan},
	}

	t.Run("unconfigured fallback model passes through over 200k", func(t *testing.T) {
		sel, err := r.Select(context.Background(), snap, contextWindowSignals("open-plan/future-unconfigured", 350000))
		if err != nil {
			t.Fatalf("expected unconfigured model to pass through, got error: %v", err)
		}
		if sel == nil || len(sel.Candidates) != 1 || sel.Candidates[0].Target.Model != "future-unconfigured" {
			t.Fatalf("unexpected selection: %+v", sel)
		}
	})

	t.Run("explicit 200k still rejects over 200k", func(t *testing.T) {
		_, err := r.Select(context.Background(), snap, contextWindowSignals("open-plan/explicit-200k", 250000))
		var ce *ContextWindowError
		if !errors.As(err, &ce) || ce.MaxContextWindow != 200000 || ce.EstimatedInputTokens != 250000 {
			t.Fatalf("expected ContextWindowError for explicit 200k model, got %v", err)
		}
	})

	t.Run("known canonical model rejects while unknown sibling stays eligible", func(t *testing.T) {
		rt := &config.Route{
			ID:     "mixed",
			Family: config.FamilyGenerative,
			Match:  config.RouteMatch{Protocols: []string{config.ProtocolAnthropic}, Models: []string{"mixed"}},
			Policy: config.RoutePolicy{Preset: config.PresetStrictFailover},
			Targets: []config.Target{
				{Plan: "open-plan", Model: "deepseek/deepseek-v4.1-flash", EndpointProtocol: config.ProtocolAnthropic, Priority: 10},
				{Plan: "open-plan", Model: "future-unconfigured", EndpointProtocol: config.ProtocolAnthropic, Priority: 20},
			},
		}
		snap2 := &config.Snapshot{
			Generation: 1,
			Plans:      snap.Plans,
			AllPlans:   snap.AllPlans,
			Routes:     []*config.Route{rt},
			AllRoutes:  []*config.Route{rt},
		}
		sel, err := r.Select(context.Background(), snap2, contextWindowSignals("mixed", 250000))
		if err != nil {
			t.Fatalf("expected unknown sibling to remain eligible, got %v", err)
		}
		if sel == nil || len(sel.Candidates) != 1 || sel.Candidates[0].Target.Model != "future-unconfigured" {
			t.Fatalf("unexpected candidates: %+v", sel)
		}
		var rejected *Candidate
		for i := range sel.AllEvaluated {
			if sel.AllEvaluated[i].Target.Model == "deepseek/deepseek-v4.1-flash" {
				rejected = &sel.AllEvaluated[i]
				break
			}
		}
		if len(sel.AllEvaluated) != 2 || rejected == nil || rejected.Eligible || rejected.RejectReason != "exceeds model contextWindow" {
			t.Fatalf("expected canonical model rejected for contextWindow, got %+v", sel.AllEvaluated)
		}
	})
}
