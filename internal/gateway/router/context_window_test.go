package router

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/lidessen/crabbro/internal/gateway/config"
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
