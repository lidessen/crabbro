package router

import (
	"math"
	"path/filepath"
	"testing"
	"time"

	"github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/gateway/ledger"
	"github.com/lidessen/crabbro/internal/gateway/quota"
	"github.com/lidessen/crabbro/pkg/api"
)

func TestWarmHealthFromLedger(t *testing.T) {
	_, _, db, _ := setupRouterFixture(t)
	now := time.Now().UTC().Truncate(time.Millisecond)
	empty := func(db *ledger.Store) {
		t.Helper()
		if h := NewWarmHealthStore(db, now); len(h.plans) != 0 {
			t.Fatal("expected empty health")
		}
	}
	empty(nil)
	empty(db)
	for _, e := range []ledger.UsageEntry{
		{Timestamp: now.Add(-31 * time.Minute), PlanID: "old", Model: "m", Status: 200, TTFTMs: 100},
		{Timestamp: now.Add(-5 * time.Minute), PlanID: "p", Model: "m", Status: 403, ErrorKind: "auth_error"},
		{Timestamp: now.Add(-10 * time.Minute), PlanID: "p", Model: "m", Status: 200, TTFTMs: 5000, GenMs: 1000, OutputTokens: 120, DurationMs: 6000},
		{Timestamp: now, PlanID: "p", Model: "m", Status: 499, ErrorKind: "client_canceled"},
		{Timestamp: now, PlanID: "p", Model: "m", Status: 502, ErrorKind: "downstream_stream"},
	} {
		if err := db.Record(e); err != nil {
			t.Fatal(err)
		}
	}
	h := NewWarmHealthStore(db, now)
	got := h.ModelSnapshot("p", "m", now)
	conf := math.Exp2(-10.0 / 30.0)
	wantSpeed := 40 + (120-40)*conf
	wantTTFT := 1000 + (5000-1000)*conf
	if len(h.plans) != 1 || math.Abs(got.OutputTokPerSecEWMA-wantSpeed) > 1e-6 || math.Abs(got.TTFTEWMA-wantTTFT) > 1e-6 || got.ErrorEWMA != 0.1 || !got.demoted || h.Snapshot("p", now).LatencyEWMAMs != 6000 {
		t.Fatalf("replay %+v (want speed=%.4f ttft=%.4f)", got, wantSpeed, wantTTFT)
	}
	if h.ModelSnapshot("p", "m", now.Add(5*time.Minute)).demoted {
		t.Fatal("restarted auth penalty extended")
	}
	db.Close()
	empty(db)
}

func TestForegroundPaceAndAffinity(t *testing.T) {
	r, snap, _, _ := setupRouterFixture(t)
	now := time.Now()
	r.Now = func() time.Time { return now }
	first, second := snap.Routes[0].Targets[0], snap.Routes[0].Targets[1]
	pace := func(status string, pct float64) *quota.RemoteQuota {
		return &quota.RemoteQuota{Windows: []quota.QuotaWindow{{Name: "Weekly", Trend: &api.WindowTrend{Status: status, ProjectedEndPct: &pct}}}}
	}
	hot, spare := pace("hot", 100), pace("underutilized", 30)
	mixed := pace("hot", 95)
	mixed.Windows = append(mixed.Windows, spare.Windows...)
	if quotaPaceBias(mixed) >= 0 || quotaPaceBias(mixed) <= quotaPaceBias(hot) {
		t.Fatal("hot window must outweigh spare capacity and scale with projected use")
	}
	r.Quotas = quotaFixture{first.Plan: hot, second.Plan: spare}
	check := func(name, session, want string) {
		t.Helper()
		sig := ExtractSignals("", config.ProtocolAnthropic, config.FamilyGenerative, name, session, nil)
		sig.TurnPhase = PhaseNewUserTurn
		sel, err := r.Select(t.Context(), snap, sig)
		if err != nil {
			t.Fatal(err)
		}
		if sel.Candidates[0].Plan.ID != want {
			t.Fatalf("%s %s: %+v", name, session, sel.Decision.Candidates)
		}
	}
	check("coding-main", "", second.Plan)
	hot.Stale, spare.Stale = true, true
	// On balanced routes target.priority is inert, so stale tie breaks by plan ID (glm-coding < kimi-coding).
	check("coding-main", "", second.Plan)
	hot.Stale, spare.Stale = false, false
	r.Health.RecordAttempt(first.Plan, first.Model, AttemptMetrics{TTFTMs: 3280, GenMs: 1000, OutputTokens: 105}, now)
	r.Health.RecordAttempt(second.Plan, second.Model, AttemptMetrics{TTFTMs: 1180, GenMs: 1000, OutputTokens: 119}, now)
	check("coding-main", "", second.Plan)
	r.Sessions.Update(SessionCacheEntry{SessionKey: "warm", LastPlan: first.Plan, LastModel: first.Model, LastSuccessAt: now, WarmPrefixTokens: 10000})
	check("coding-main", "warm", first.Plan)
	// Economy (:background) traffic soaks the underutilized lane and keeps
	// the measured-fast lane clear for interactive foreground work, even
	// though the hot-quota lane holds the better target priority.
	check("coding-main:background", "", second.Plan)
	snap.Routes[0].Policy.Preset = config.PresetStrictFailover
	check("coding-main", "", first.Plan)
}

func BenchmarkWarmHealthStore(b *testing.B) {
	db, err := ledger.Open(filepath.Join(b.TempDir(), "usage.db"), time.Hour)
	if err != nil {
		b.Fatal(err)
	}
	defer db.Close()
	now := time.Now()
	for i := range 1024 {
		if err := db.Record(ledger.UsageEntry{Timestamp: now.Add(-time.Duration(i) * time.Second), PlanID: "p", Model: "m", Status: 200, TTFTMs: 1200, GenMs: 1000, OutputTokens: 100}); err != nil {
			b.Fatal(err)
		}
	}
	for b.Loop() {
		if h := NewWarmHealthStore(db, now); len(h.plans) != 1 {
			b.Fatal("hydration skipped")
		}
	}
}
