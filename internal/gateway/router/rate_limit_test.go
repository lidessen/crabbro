package router

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/gateway/ledger"
	"github.com/lidessen/crabbro/internal/gateway/quota"
)

type staticQuotaStore map[string]*quota.RemoteQuota

func (s staticQuotaStore) Get(key string) (*quota.RemoteQuota, bool) {
	v, ok := s[key]
	return v, ok
}

func TestRateLimitSelectionError(t *testing.T) {
	baseNow := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	pct100 := 100.0

	t.Run("all quota blocked returns quota_exhausted 429 without retry timing", func(t *testing.T) {
		r, snap, _, _ := setupRouterFixture(t)
		r.Now = func() time.Time { return baseNow }
		r.Health.BlockExhaustedQuota("kimi-coding", "k1", "quota exhausted")
		r.Health.BlockExhaustedQuota("glm-coding", "k2", "quota exhausted")

		_, err := r.Select(context.Background(), snap, contextWindowSignals("coding-main", 1000))
		var re *RateLimitError
		if !errors.As(err, &re) || !errors.Is(err, ErrRateLimited) {
			t.Fatalf("expected RateLimitError, got %v", err)
		}
		if re.Kind != "quota_exhausted" || re.RetryAfter != 0 {
			t.Fatalf("unexpected RateLimitError: %+v", re)
		}
	})

	t.Run("remote quota exhausted uses latest window per candidate and earliest across route", func(t *testing.T) {
		r, snap, _, _ := setupRouterFixture(t)
		r.Now = func() time.Time { return baseNow }
		r1Early := baseNow.Add(30 * time.Second)
		r1Late := baseNow.Add(90 * time.Second)
		r2 := baseNow.Add(45 * time.Second)
		r.Quotas = staticQuotaStore{
			"kimi-coding/k1": {
				UsagePct: &pct100,
				Windows: []quota.QuotaWindow{
					{Name: "5h", UsagePct: &pct100, ResetAt: &r1Early},
					{Name: "weekly", UsagePct: &pct100, ResetAt: &r1Late},
				},
			},
			"glm-coding/k2": {
				Windows: []quota.QuotaWindow{
					{Name: "5h", UsagePct: &pct100, ResetAt: &r2},
				},
			},
		}

		_, err := r.Select(context.Background(), snap, contextWindowSignals("coding-main", 1000))
		var re *RateLimitError
		if !errors.As(err, &re) {
			t.Fatalf("expected RateLimitError, got %v", err)
		}
		if re.Kind != "quota_exhausted" || re.RetryAfter != 45*time.Second {
			t.Fatalf("got %+v, want kind=quota_exhausted retryAfter=45s", re)
		}
	})

	t.Run("key_model rate limit cooldowns return earliest retry timing", func(t *testing.T) {
		r, snap, _, _ := setupRouterFixture(t)
		r.Now = func() time.Time { return baseNow }
		r.Health.EnterKeyModelCooldown("kimi-coding", "k1", "kimi-k2.5", "rate limited (429)", 40*time.Second, baseNow)
		r.Health.EnterKeyModelCooldown("glm-coding", "k2", "glm-4.7", "rate limited (429)", 20*time.Second, baseNow)

		_, err := r.Select(context.Background(), snap, contextWindowSignals("coding-main", 1000))
		var re *RateLimitError
		if !errors.As(err, &re) {
			t.Fatalf("expected RateLimitError, got %v", err)
		}
		if re.Kind != "rate_limit" || re.RetryAfter != 20*time.Second {
			t.Fatalf("got %+v, want kind=rate_limit retryAfter=20s", re)
		}
	})

	t.Run("disabled sibling ignored when enabled sibling is cooling", func(t *testing.T) {
		r, snap, _, _ := setupRouterFixture(t)
		r.Now = func() time.Time { return baseNow }
		disabled := false
		snap.Routes[0].Targets[0].Enabled = &disabled
		r.Health.EnterKeyModelCooldown("glm-coding", "k2", "glm-4.7", "rate limited (429)", 30*time.Second, baseNow)

		_, err := r.Select(context.Background(), snap, contextWindowSignals("coding-main", 1000))
		var re *RateLimitError
		if !errors.As(err, &re) {
			t.Fatalf("expected RateLimitError, got %v", err)
		}
		if re.Kind != "rate_limit" || re.RetryAfter != 30*time.Second {
			t.Fatalf("got %+v, want kind=rate_limit retryAfter=30s", re)
		}
	})

	t.Run("mix of quota exhaustion and rate limit returns rate_limit with known RetryAfter", func(t *testing.T) {
		r, snap, _, _ := setupRouterFixture(t)
		r.Now = func() time.Time { return baseNow }
		r.Health.BlockExhaustedQuota("kimi-coding", "k1", "quota exhausted")
		r.Health.EnterKeyModelCooldown("glm-coding", "k2", "glm-4.7", "rate limited (429)", 25*time.Second, baseNow)

		_, err := r.Select(context.Background(), snap, contextWindowSignals("coding-main", 1000))
		var re *RateLimitError
		if !errors.As(err, &re) {
			t.Fatalf("expected RateLimitError, got %v", err)
		}
		if re.Kind != "rate_limit" || re.RetryAfter != 25*time.Second {
			t.Fatalf("got %+v, want kind=rate_limit retryAfter=25s", re)
		}
	})

	t.Run("local hard quota window exhaustion returns reset timing", func(t *testing.T) {
		r, snap, ldg, _ := setupRouterFixture(t)
		r.Now = func() time.Time { return baseNow }
		for _, p := range snap.Plans {
			p.Limits.Windows = []config.WindowSpec{{
				Name: "hourly", Duration: "1h", Mode: "hard", ResetSchedule: "hourly", MaxRequests: 1,
			}}
		}
		for _, id := range []string{"kimi-coding", "glm-coding"} {
			if err := ldg.Record(ledger.UsageEntry{Timestamp: baseNow, PlanID: id, Model: "m", Status: 200}); err != nil {
				t.Fatal(err)
			}
		}

		_, err := r.Select(context.Background(), snap, contextWindowSignals("coding-main", 1000))
		var re *RateLimitError
		if !errors.As(err, &re) {
			t.Fatalf("expected RateLimitError, got %v", err)
		}
		if re.Kind != "quota_exhausted" || re.RetryAfter != time.Hour {
			t.Fatalf("got %+v, want kind=quota_exhausted retryAfter=1h", re)
		}
	})

	for _, tc := range []struct {
		name  string
		setup func(r *Router, snap *config.Snapshot)
	}{
		{
			name: "model cooling due to upstream 502 is outage not 429",
			setup: func(r *Router, snap *config.Snapshot) {
				r.Health.BlockExhaustedQuota("kimi-coding", "k1", "quota exhausted")
				r.Health.EnterModelCooldown("glm-coding", "glm-4.7", "upstream server error (502)", 15*time.Second, baseNow)
			},
		},
		{
			name: "plan cooling due to upstream 500 is outage not 429",
			setup: func(r *Router, snap *config.Snapshot) {
				r.Health.EnterPlanCooldown("kimi-coding", "plan", "upstream server error (500)", 15*time.Second, baseNow)
				r.Health.EnterPlanCooldown("glm-coding", "plan", "upstream server error (500)", 15*time.Second, baseNow)
			},
		},
		{
			name: "auth failure 401 is not 429",
			setup: func(r *Router, snap *config.Snapshot) {
				r.Health.BlockExhaustedQuota("kimi-coding", "k1", "quota exhausted")
				r.Health.EnterKeyCooldownWithReason("glm-coding", "k2", "upstream auth error (401)", 10*time.Minute, baseNow)
			},
		},
		{
			name: "capability mismatch is not 429",
			setup: func(r *Router, snap *config.Snapshot) {
				r.Health.BlockExhaustedQuota("kimi-coding", "k1", "quota exhausted")
				snap.Plans["glm-coding"].Models["glm-4.7"].Capabilities.Tools = false
			},
		},
		{
			name: "all targets disabled is not 429",
			setup: func(r *Router, snap *config.Snapshot) {
				disabled := false
				for i := range snap.Routes[0].Targets {
					snap.Routes[0].Targets[i].Enabled = &disabled
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, snap, _, _ := setupRouterFixture(t)
			r.Now = func() time.Time { return baseNow }
			tc.setup(r, snap)
			sig := contextWindowSignals("coding-main", 1000)
			if tc.name == "capability mismatch is not 429" {
				sig.NeedTools = true
			}
			_, err := r.Select(context.Background(), snap, sig)
			if err == nil || errors.Is(err, ErrRateLimited) {
				t.Fatalf("expected non-rate-limit routing error, got %v", err)
			}
		})
	}

	t.Run("model 502 cooldown preserves sibling and does not set plan unhealthy", func(t *testing.T) {
		r, snap, _, _ := setupRouterFixture(t)
		r.Now = func() time.Time { return baseNow }
		r.Health.EnterModelCooldown("kimi-coding", "kimi-k2.5", "upstream server error (502)", 15*time.Second, baseNow)
		if cooling, _, _ := r.Health.IsPlanCooling("kimi-coding", baseNow); cooling {
			t.Fatal("model-scoped 502 must not cool the whole plan")
		}
		if hs := r.Health.Snapshot("kimi-coding", baseNow); !hs.Healthy {
			t.Fatalf("plan snapshot should stay healthy on model cooldown: %+v", hs)
		}
		if cooling, _, reason := r.Health.ModelCoolingReason("kimi-coding", "kimi-k2.5", baseNow); !cooling || reason != "upstream server error (502)" {
			t.Fatalf("cooling=%v reason=%q", cooling, reason)
		}
		// Earlier shorter cooldown must not overwrite reason of active longer cooldown.
		r.Health.EnterModelCooldown("kimi-coding", "kimi-k2.5", "rate limited (429)", 5*time.Second, baseNow)
		if _, _, reason := r.Health.ModelCoolingReason("kimi-coding", "kimi-k2.5", baseNow); reason != "upstream server error (502)" {
			t.Fatalf("shorter cooldown overwrote active reason: %q", reason)
		}
		// Sibling model on same plan stays eligible.
		snap.Plans["kimi-coding"].Models["kimi-k2.6"] = &config.ModelSpec{Tier: config.TierStrong, ContextWindow: 200000}
		snap.Routes[0].Targets = []config.Target{{Plan: "kimi-coding", Model: "kimi-k2.6", EndpointProtocol: config.ProtocolAnthropic, Priority: 1}}
		sel, err := r.Select(context.Background(), snap, contextWindowSignals("coding-main", 1000))
		if err != nil || len(sel.Candidates) != 1 || sel.Candidates[0].Target.Model != "kimi-k2.6" {
			t.Fatalf("expected healthy sibling eligible, got sel=%+v err=%v", sel, err)
		}
	})
}

func TestCalibratedInputTokens(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

	tests := []struct {
		name    string
		rawEst  int
		warm    SessionCacheEntry
		hasWarm bool
		want    int
	}{
		{
			name:    "no warm entry uses raw heuristic",
			rawEst:  205000,
			hasWarm: false,
			want:    205000,
		},
		{
			name:    "missing telemetry fields uses raw heuristic",
			rawEst:  205000,
			hasWarm: true,
			warm:    SessionCacheEntry{LastSuccessAt: now.Add(-time.Minute)},
			want:    205000,
		},
		{
			name:    "stale telemetry uses raw heuristic",
			rawEst:  205000,
			hasWarm: true,
			warm:    SessionCacheEntry{LastInputTokens: 160000, LastEstimatedTokens: 195000, LastSuccessAt: now.Add(-31 * time.Minute)},
			want:    205000,
		},
		{
			name:    "recent telemetry removes 18pct byte overestimation on small growth",
			rawEst:  205000,
			hasWarm: true,
			warm:    SessionCacheEntry{LastInputTokens: 160000, LastEstimatedTokens: 195000, LastSuccessAt: now.Add(-time.Minute)},
			want:    170000, // 160000 + (205000 - 195000)
		},
		{
			name:    "significant shrink falls back to raw heuristic",
			rawEst:  80000,
			hasWarm: true,
			warm:    SessionCacheEntry{LastInputTokens: 160000, LastEstimatedTokens: 200000, LastSuccessAt: now.Add(-time.Minute)},
			want:    80000,
		},
		{
			name:    "significant growth falls back to raw heuristic",
			rawEst:  210000,
			hasWarm: true,
			warm:    SessionCacheEntry{LastInputTokens: 80000, LastEstimatedTokens: 100000, LastSuccessAt: now.Add(-time.Minute)},
			want:    210000,
		},
		{
			name:    "modest shrink scales by observed ratio",
			rawEst:  180000,
			hasWarm: true,
			warm:    SessionCacheEntry{LastInputTokens: 160000, LastEstimatedTokens: 200000, LastSuccessAt: now.Add(-time.Minute)},
			want:    144000,
		},
		{
			name:    "dense tokens raise estimate above raw heuristic",
			rawEst:  110000,
			hasWarm: true,
			warm:    SessionCacheEntry{LastInputTokens: 130000, LastEstimatedTokens: 100000, LastSuccessAt: now.Add(-time.Minute)},
			want:    140000,
		},
		{
			name:    "implausible low ratio falls back to raw heuristic",
			rawEst:  205000,
			hasWarm: true,
			warm:    SessionCacheEntry{LastInputTokens: 20000, LastEstimatedTokens: 195000, LastSuccessAt: now.Add(-time.Minute)},
			want:    205000,
		},
		{
			name:    "implausible high ratio falls back to raw heuristic",
			rawEst:  205000,
			hasWarm: true,
			warm:    SessionCacheEntry{LastInputTokens: 400000, LastEstimatedTokens: 195000, LastSuccessAt: now.Add(-time.Minute)},
			want:    205000,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := calibratedInputTokens(tc.rawEst, tc.warm, tc.hasWarm, now)
			if got != tc.want {
				t.Fatalf("calibratedInputTokens() = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestRouterSelectUsesCalibratedSessionTelemetry(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	r, snap, _, _ := setupRouterFixture(t)
	r.Now = func() time.Time { return now }
	snap.Plans["kimi-coding"].Models["kimi-k2.5"].ContextWindow = 200000
	snap.Plans["glm-coding"].Models["glm-4.7"].ContextWindow = 200000

	sig := contextWindowSignals("coding-main", 205000)
	sig.SessionKey = "ses-cal"

	// Without telemetry, raw 205k estimate is rejected against 200k contextWindow.
	if _, err := r.Select(context.Background(), snap, sig); !errors.Is(err, ErrContextWindowExceeded) {
		t.Fatalf("expected contextWindow rejection without telemetry, got %v", err)
	}

	// With recent session telemetry showing real=160k for est=195k, 205k est
	// calibrates to 170k and passes.
	r.Sessions.Update(SessionCacheEntry{
		SessionKey:          "ses-cal",
		LastPlan:            "kimi-coding",
		LastModel:           "kimi-k2.5",
		LastProtocol:        config.ProtocolAnthropic,
		LastInputTokens:     160000,
		LastEstimatedTokens: 195000,
		LastSuccessAt:       now.Add(-time.Minute),
	})
	sel, err := r.Select(context.Background(), snap, sig)
	if err != nil || len(sel.Candidates) == 0 {
		t.Fatalf("expected calibrated request to pass, got sel=%+v err=%v", sel, err)
	}

	// Once real growth pushes calibrated estimate past 200k (160k + 45k = 205k), reject again.
	sigTooBig := contextWindowSignals("coding-main", 240000)
	sigTooBig.SessionKey = "ses-cal"
	var ce *ContextWindowError
	if _, err := r.Select(context.Background(), snap, sigTooBig); !errors.As(err, &ce) {
		t.Fatalf("expected contextWindow rejection once real estimate exceeds limit, got %v", err)
	}
	if ce.EstimatedInputTokens != 205000 {
		t.Fatalf("EstimatedInputTokens = %d, want 205000", ce.EstimatedInputTokens)
	}
}

func TestNewWarmHealthStoreSkipsRouterSentinel(t *testing.T) {
	_, _, ldg, _ := setupRouterFixture(t)
	now := time.Now().UTC()
	if err := ldg.Record(ledger.UsageEntry{
		Timestamp: now,
		PlanID:    ledger.RouterPlanID,
		Model:     "coding-main",
		Status:    429,
		ErrorKind: "rate_limit",
	}); err != nil {
		t.Fatal(err)
	}
	h := NewWarmHealthStore(ldg, now.Add(time.Second))
	if snap := h.Snapshot(ledger.RouterPlanID, now); snap.ErrorEWMA != 0 || snap.LastError != "" {
		t.Fatalf("expected _router sentinel skipped during warm replay, got %+v", snap)
	}
}
