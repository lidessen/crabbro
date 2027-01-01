package router

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/gateway/ledger"
	"github.com/lidessen/crabbro/internal/gateway/quota"
	"github.com/lidessen/crabbro/pkg/api"
)

// navPool builds a balanced route with two Anthropic lanes on plans whose
// concurrency is set explicitly, so tests can drive inFlight deterministically.
func navPool(t *testing.T, concA, concB int) (*Router, *config.Snapshot, time.Time) {
	t.Helper()
	r, snap, _, _ := setupRouterFixture(t)
	snap.Plans["kimi-coding"].Limits.Concurrency = concA
	snap.Plans["glm-coding"].Limits.Concurrency = concB
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	r.Now = func() time.Time { return now }
	return r, snap, now
}

func navSelect(t *testing.T, r *Router, snap *config.Snapshot, model, session string) *Selection {
	t.Helper()
	sig := ExtractSignals("", config.ProtocolAnthropic, config.FamilyGenerative, model, session,
		[]byte(`{"model":"coding-main","messages":[{"role":"user","content":"hello"}]}`))
	// A named session without a warm cache entry is still a fresh ColdStart.
	sig.TurnPhase = PhaseColdStart
	sel, err := r.Select(context.Background(), snap, sig)
	if err != nil {
		t.Fatal(err)
	}
	return sel
}

func navCandidate(sel *Selection, plan, model string) Candidate {
	for _, c := range sel.Candidates {
		if c.Plan != nil && c.Plan.ID == plan && c.Target.Model == model {
			return c
		}
	}
	return Candidate{}
}

// A fresh session picks the fast-TTFT underutilized lane over the slower
// hot-quota lane, even when the hot lane holds the better target priority.
func TestNavFastTTFTBeatsHotQuotaLane(t *testing.T) {
	r, snap, now := navPool(t, 8, 8)
	// zcode-like: 1.2s TTFT, 119 tok/s, 7% used. opencode-go-like: 3.3s, 111 tok/s, hot.
	r.Health.RecordAttempt("kimi-coding", "kimi-k2.5", AttemptMetrics{TTFTMs: 1200, GenMs: 1000, OutputTokens: 119}, now)
	r.Health.RecordAttempt("glm-coding", "glm-4.7", AttemptMetrics{TTFTMs: 3300, GenMs: 1000, OutputTokens: 111}, now)
	spare := 7.0
	hotPct := 97.0
	r.Quotas = quotaFixture{
		"kimi-coding": {Windows: []quota.QuotaWindow{{Name: "Weekly", UsagePct: &spare, Trend: &api.WindowTrend{Status: "underutilized"}}}},
		"glm-coding":  {Windows: []quota.QuotaWindow{{Name: "Weekly", UsagePct: &hotPct, Trend: &api.WindowTrend{Status: "hot"}}}},
	}
	// glm-coding has the better static priority; the measured gap must win.
	snap.Routes[0].Targets = []config.Target{
		{Plan: "glm-coding", Model: "glm-4.7", Priority: 0},
		{Plan: "kimi-coding", Model: "kimi-k2.5", Priority: 50},
	}
	sel := navSelect(t, r, snap, "coding-main", "")
	fast := navCandidate(sel, "kimi-coding", "kimi-k2.5")
	slow := navCandidate(sel, "glm-coding", "glm-4.7")
	if fast.Nav == nil || slow.Nav == nil {
		t.Fatal("missing navigation breakdown")
	}
	if sel.Candidates[0].Plan.ID != "kimi-coding" {
		t.Fatalf("fresh traffic should pick the fast underutilized lane, got %s (%+v vs %+v)", sel.Candidates[0].Plan.ID, fast.Nav, slow.Nav)
	}
	if fast.Nav.Congestion != api.NavCongestionClear || slow.Nav.Congestion != api.NavCongestionClear {
		t.Fatalf("both idle lanes should be clear: %s / %s", fast.Nav.Congestion, slow.Nav.Congestion)
	}
	if fast.Nav.BaseETASec >= slow.Nav.BaseETASec {
		t.Fatalf("fast lane ETA %.2fs should beat slow lane %.2fs", fast.Nav.BaseETASec, slow.Nav.BaseETASec)
	}
	if fast.Nav.QuotaTollSec >= 0 || slow.Nav.QuotaTollSec <= 0 {
		t.Fatalf("quota tolls = %+.2f / %+.2f, want rebate on spare and toll on hot", fast.Nav.QuotaTollSec, slow.Nav.QuotaTollSec)
	}
	if fast.Nav.TotalCostSec >= slow.Nav.TotalCostSec {
		t.Fatalf("total cost %.2fs should be lower than %.2fs", fast.Nav.TotalCostSec, slow.Nav.TotalCostSec)
	}
	if got := sumNav(fast.Nav); abs(got-fast.Nav.TotalCostSec) > 0.05 {
		t.Fatalf("TotalCostSec %.2f != sum of components %.2f", fast.Nav.TotalCostSec, got)
	}
}

func abs(v float64) float64 {
	if v < 0 {
		return -v
	}
	return v
}

func sumNav(n *api.NavCostBreakdown) float64 {
	return n.BaseETASec + n.QueueSec + n.QuotaTollSec + n.IncidentSec +
		n.CrossProtocolSec + n.PriorityBiasSec + n.CacheSavingSec +
		n.TierGuardSec + n.ReservationSec
}

// Anti-herding: as in-flight count rises on the fastest lane, concurrent
// sessions fan out to the sibling instead of piling onto one target.
func TestNavAntiHerdingFansOutConcurrentBurst(t *testing.T) {
	r, snap, now := navPool(t, 2, 4)
	// kimi is slightly faster; glm is slower but has more headroom.
	r.Health.RecordAttempt("kimi-coding", "kimi-k2.5", AttemptMetrics{TTFTMs: 1000, GenMs: 1000, OutputTokens: 120}, now)
	r.Health.RecordAttempt("glm-coding", "glm-4.7", AttemptMetrics{TTFTMs: 1300, GenMs: 1000, OutputTokens: 100}, now)
	snap.Routes[0].Targets = []config.Target{
		{Plan: "kimi-coding", Model: "kimi-k2.5", Priority: 0},
		{Plan: "glm-coding", Model: "glm-4.7", Priority: 10},
	}

	fresh := navSelect(t, r, snap, "coding-main", "")
	if fresh.Candidates[0].Plan.ID != "kimi-coding" {
		t.Fatalf("idle pool should pick the faster lane, got %s", fresh.Candidates[0].Plan.ID)
	}

	// One in-flight request on kimi (conc 2 -> load 0.5) should be enough to
	// route the next concurrent session to glm.
	r.Health.AcquireInFlight("kimi-coding")
	t.Cleanup(func() { r.Health.ReleaseInFlight("kimi-coding") })
	busy := navSelect(t, r, snap, "coding-main", "")
	if busy.Candidates[0].Plan.ID != "glm-coding" {
		t.Fatalf("burst should fan out to the sibling lane, got %s (%+v, %+v)",
			busy.Candidates[0].Plan.ID, navCandidate(busy, "kimi-coding", "kimi-k2.5").Nav, navCandidate(busy, "glm-coding", "glm-4.7").Nav)
	}
	sibling := navCandidate(busy, "glm-coding", "glm-4.7")
	if sibling.Nav == nil || sibling.Nav.QueueSec != 0 {
		t.Fatalf("idle sibling must have no queue cost: %+v", sibling.Nav)
	}
	busyLane := navCandidate(busy, "kimi-coding", "kimi-k2.5")
	if busyLane.Nav == nil || busyLane.Nav.QueueSec <= 0 || busyLane.Nav.Congestion == api.NavCongestionClear {
		t.Fatalf("loaded lane must report queue cost and congestion: %+v", busyLane.Nav)
	}

	// The queue penalty is convex: doubling load more than doubles the cost.
	if navQueueSec(1.0) <= 2*navQueueSec(0.5) {
		t.Fatalf("queue cost must be super-linear: %.2f at load 1 vs %.2f at 0.5", navQueueSec(1.0), navQueueSec(0.5))
	}
}

// Lane-keeping: a warm-cache session stays on its lane while it is lightly
// congested, then reroutes when severe congestion or an incident hits.
func TestNavWarmLaneKeepingVersusReroute(t *testing.T) {
	r, snap, now := navPool(t, 4, 4)
	r.Health.RecordAttempt("kimi-coding", "kimi-k2.5", AttemptMetrics{TTFTMs: 900, GenMs: 1000, OutputTokens: 130}, now)
	r.Health.RecordAttempt("glm-coding", "glm-4.7", AttemptMetrics{TTFTMs: 1100, GenMs: 1000, OutputTokens: 120}, now)
	body := []byte(`{"model":"coding-main","messages":[{"role":"user","content":"first"},{"role":"assistant","content":"ok"},{"role":"user","content":"next"}]}`)
	sig := ExtractSignals("", config.ProtocolAnthropic, config.FamilyGenerative, "coding-main", "warm", body)
	sig.TurnPhase = PhaseNewUserTurn
	r.Sessions.Update(SessionCacheEntry{
		SessionKey: "warm", LastPlan: "kimi-coding", LastModel: "kimi-k2.5",
		LastProtocol: config.ProtocolAnthropic, WarmPrefixTokens: 40000, LastSuccessAt: now.Add(-30 * time.Second),
	})
	pick := func() *Selection {
		t.Helper()
		sel, err := r.Select(context.Background(), snap, sig)
		if err != nil {
			t.Fatal(err)
		}
		return sel
	}

	// Light congestion: one in-flight on the warm lane (conc 4 -> load 0.25).
	r.Health.AcquireInFlight("kimi-coding")
	kept := pick()
	if kept.Candidates[0].Plan.ID != "kimi-coding" {
		t.Fatalf("warm session should stay in its lane under light load: %+v", kept.Decision.Candidates)
	}
	warm := navCandidate(kept, "kimi-coding", "kimi-k2.5")
	if warm.Nav == nil || warm.Nav.CacheSavingSec >= 0 || warm.Nav.QueueSec <= 0 {
		t.Fatalf("warm lane must carry a cache saving and the light queue cost: %+v", warm.Nav)
	}
	// Severe congestion: fill the lane (conc 4, 4 in-flight -> load 1.0 -> 12s queue).
	for r.Health.InFlight("kimi-coding") < 4 {
		r.Health.AcquireInFlight("kimi-coding")
	}
	moved := pick()
	if moved.Candidates[0].Plan.ID != "glm-coding" {
		t.Fatalf("severe congestion must reroute the warm session: %+v", moved.Decision.Candidates)
	}
	// Drain back and strike the warm lane with an incident: errors and the
	// temporary demotion outweigh the cache saving.
	for r.Health.InFlight("kimi-coding") > 0 {
		r.Health.ReleaseInFlight("kimi-coding")
	}
	for range 3 {
		r.Health.RecordAttempt("kimi-coding", "kimi-k2.5", AttemptMetrics{Failed: true}, now)
	}
	r.Health.RecordAttempt("kimi-coding", "kimi-k2.5", AttemptMetrics{Failed: true, VendorRejected: true}, now)
	incident := pick()
	if incident.Candidates[0].Plan.ID != "glm-coding" {
		t.Fatalf("incident must reroute the warm session: %+v", incident.Decision.Candidates)
	}
	hit := navCandidate(incident, "kimi-coding", "kimi-k2.5")
	if hit.Nav == nil || hit.Nav.IncidentSec <= 0 || hit.Nav.Congestion != api.NavCongestionCongested {
		t.Fatalf("incident lane must carry incident cost and state: %+v", hit.Nav)
	}
}

// Economy (:background) lowers ETA pressure, reacts harder to spare/expiring
// quota, and reserves fast lanes by discounting slower lanes.
func TestNavEconomyProfileSoaksSlowSpareLanes(t *testing.T) {
	r, snap, now := navPool(t, 8, 8)
	// Fast interactive lane, clean and moderately warm; slow lane with spare expiring quota.
	r.Health.RecordAttempt("kimi-coding", "kimi-k2.5", AttemptMetrics{TTFTMs: 800, GenMs: 1000, OutputTokens: 140}, now)
	r.Health.RecordAttempt("glm-coding", "glm-4.7", AttemptMetrics{TTFTMs: 3500, GenMs: 1000, OutputTokens: 90}, now)
	warmPct := 60.0
	sparePct := 10.0
	resetIn := now.Add(4 * time.Hour)
	r.Quotas = quotaFixture{
		"kimi-coding": {Windows: []quota.QuotaWindow{{Name: "Weekly", UsagePct: &warmPct}}},
		"glm-coding": {Windows: []quota.QuotaWindow{{
			Name: "Weekly", UsagePct: &sparePct, ResetAt: &resetIn,
			Trend: &api.WindowTrend{Status: "underutilized"},
		}}},
	}

	fg := navSelect(t, r, snap, "coding-main", "")
	if fg.Candidates[0].Plan.ID != "kimi-coding" {
		t.Fatalf("foreground should take the fast lane, got %s (%+v vs %+v)",
			fg.Candidates[0].Plan.ID,
			navCandidate(fg, "kimi-coding", "kimi-k2.5").Nav,
			navCandidate(fg, "glm-coding", "glm-4.7").Nav)
	}
	if fg.Decision.Candidates[0].Nav.Profile != api.NavProfileFastest {
		t.Fatalf("foreground profile = %s", fg.Decision.Candidates[0].Nav.Profile)
	}

	bg := navSelect(t, r, snap, "coding-main:background", "")
	if bg.Decision.Urgency != UrgencyBackground {
		t.Fatalf("urgency = %s, want background", bg.Decision.Urgency)
	}
	if bg.Candidates[0].Plan.ID != "glm-coding" {
		t.Fatalf("economy should soak the slow spare lane, got %s (%+v vs %+v)",
			bg.Candidates[0].Plan.ID,
			navCandidate(bg, "kimi-coding", "kimi-k2.5").Nav,
			navCandidate(bg, "glm-coding", "glm-4.7").Nav)
	}
	slow := navCandidate(bg, "glm-coding", "glm-4.7")
	if slow.Nav == nil || slow.Nav.Profile != api.NavProfileEconomy {
		t.Fatalf("background profile = %+v", slow.Nav)
	}
	if slow.Nav.ReservationSec >= 0 {
		t.Fatalf("slow lane must get a fast-lane reservation discount: %+v", slow.Nav)
	}
	// The rebate is larger under economy than the same quota would yield foreground.
	fgSlow := navCandidate(fg, "glm-coding", "glm-4.7")
	if slow.Nav.QuotaTollSec >= fgSlow.Nav.QuotaTollSec {
		t.Fatalf("economy rebate %.2f should exceed foreground %.2f", slow.Nav.QuotaTollSec, fgSlow.Nav.QuotaTollSec)
	}
	// ETA pressure compresses: compare the raw ETA gap's contribution.
	if slow.Nav.BaseETASec <= navCandidate(bg, "kimi-coding", "kimi-k2.5").Nav.BaseETASec {
		t.Fatalf("expected slow lane to have the larger raw ETA: %+v", slow.Nav)
	}

	// Once the fast lane becomes critically hot (97% used, only 3% remaining),
	// even foreground brakes via the log shadow price and steers to healthy glm.
	critPct := 97.0
	r.Quotas = quotaFixture{
		"kimi-coding": {Windows: []quota.QuotaWindow{{Name: "Weekly", UsagePct: &critPct, Trend: &api.WindowTrend{Status: "hot"}}}},
		"glm-coding": {Windows: []quota.QuotaWindow{{
			Name: "Weekly", UsagePct: &sparePct, ResetAt: &resetIn,
			Trend: &api.WindowTrend{Status: "underutilized"},
		}}},
	}
	fgHot := navSelect(t, r, snap, "coding-main", "")
	if fgHot.Candidates[0].Plan.ID != "glm-coding" {
		t.Fatalf("critically hot (97%%) fast lane should yield even on foreground: %+v", fgHot.Decision.Candidates)
	}
}

// strict-failover keeps explicit target priority ordering unless the priority
// lane is cooling or demoted; count_tokens keeps the legacy ranking too.
func TestNavStrictFailoverPreservesPriority(t *testing.T) {
	r, snap, now := navPool(t, 8, 8)
	// Make the worse-priority lane dramatically faster, cheaper, and empty:
	// strict-failover must still try the first target.
	r.Health.RecordAttempt("glm-coding", "glm-4.7", AttemptMetrics{TTFTMs: 100, GenMs: 1000, OutputTokens: 400}, now)
	r.Health.RecordAttempt("kimi-coding", "kimi-k2.5", AttemptMetrics{TTFTMs: 6000, GenMs: 1000, OutputTokens: 20}, now)
	snap.Routes[0].Targets = []config.Target{
		{Plan: "kimi-coding", Model: "kimi-k2.5", Priority: 10},
		{Plan: "glm-coding", Model: "glm-4.7", Priority: 20},
	}
	snap.Routes[0].Policy.Preset = config.PresetStrictFailover

	sel := navSelect(t, r, snap, "coding-main", "")
	if sel.Candidates[0].Plan.ID != "kimi-coding" {
		t.Fatalf("strict-failover must keep priority order, got %s", sel.Candidates[0].Plan.ID)
	}
	for _, c := range sel.Candidates {
		if c.Nav == nil {
			t.Fatalf("nav breakdown must still be reported under strict-failover: %+v", c)
		}
	}
	// Cooling removes the priority lane from the eligible set.
	r.Health.EnterPlanCooldown("kimi-coding", "plan", "rate limited (429)", time.Minute, now)
	cooled := navSelect(t, r, snap, "coding-main", "")
	if cooled.Candidates[0].Plan.ID != "glm-coding" {
		t.Fatalf("cooling priority lane must fail over, got %s", cooled.Candidates[0].Plan.ID)
	}
	blocked := cooled.AllEvaluated[len(cooled.AllEvaluated)-1]
	if blocked.Plan == nil || blocked.Plan.ID != "kimi-coding" || blocked.Nav != nil {
		t.Fatalf("cooling lane should be rejected, not ranked: %+v", blocked)
	}
	// One vendor rejection demotes the priority lane temporarily, so
	// strict-failover fails over past it while it recovers; the demotion is
	// priced and visible rather than hidden.
	r.Health.ResetCooldown("kimi-coding")
	r.Health.RecordAttempt("kimi-coding", "kimi-k2.5", AttemptMetrics{Failed: true, VendorRejected: true}, now)
	demoted := navSelect(t, r, snap, "coding-main", "")
	if demoted.Candidates[0].Plan.ID != "glm-coding" {
		t.Fatalf("demoted priority lane must fail over until it recovers: %+v", demoted.Decision.Candidates)
	}
	var demotedLane Candidate
	for _, c := range demoted.Candidates {
		if c.Plan.ID == "kimi-coding" {
			demotedLane = c
		}
	}
	if demotedLane.Nav == nil || demotedLane.Nav.IncidentSec <= 0 || demotedLane.Nav.Congestion != api.NavCongestionCongested {
		t.Fatalf("demotion must be priced and visible: %+v", demotedLane.Nav)
	}
}

// NavCost breakdown and congestion classes appear in route explain and plan
// snapshots, and count_tokens keeps the legacy ranking without a nav block.
func TestNavExplainAndPlanSnapshotSurfaces(t *testing.T) {
	r, snap, now := navPool(t, 4, 4)
	r.Health.RecordAttempt("kimi-coding", "kimi-k2.5", AttemptMetrics{TTFTMs: 1000, GenMs: 1000, OutputTokens: 100}, now)
	r.Quotas = quotaFixture{
		"glm-coding": {UsagePct: func() *float64 { v := 100.0; return &v }()},
	}
	sel := navSelect(t, r, snap, "coding-main", "")
	if len(sel.Candidates) != 1 {
		t.Fatalf("exhausted lane should be rejected: %+v", sel.Decision.Candidates)
	}
	raw, err := json.Marshal(sel.Decision)
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{
		`"navCost":`, `"profile":"fastest"`, `"congestion":"clear"`,
		`"baseEtaSec":`, `"queueSec":`, `"quotaTollSec":`, `"incidentSec":`,
		`"cacheSavingSec":`, `"totalCostSec":`,
	} {
		if !strings.Contains(string(raw), field) {
			t.Errorf("route decision JSON missing %s: %s", field, raw)
		}
	}
	// A rejected (blocked) candidate carries no nav breakdown: it was never ranked.
	for _, c := range sel.Decision.Candidates {
		if !c.Eligible && c.Plan == "glm-coding" && c.Nav != nil {
			t.Errorf("rejected candidate should not carry navCost: %+v", c.Nav)
		}
	}

	// Plan snapshot lanes: one clear lane, one blocked (key disabled) lane.
	r.Health.SetKeyDisabled("glm-coding", "k2", true)
	snap.Plans["glm-coding"].Models["glm-4.7"].Capabilities.Tools = true
	lanes := r.NavLaneStatuses(snap.Plans["kimi-coding"], true, now)
	if len(lanes) != 1 || lanes[0].Model != "kimi-k2.5" || lanes[0].Congestion != api.NavCongestionClear ||
		lanes[0].TotalCostSec != round2(lanes[0].BaseETASec+lanes[0].QueueSec+lanes[0].QuotaTollSec+lanes[0].IncidentSec) {
		t.Fatalf("plan lanes = %+v", lanes)
	}
	blockedLanes := r.NavLaneStatuses(snap.Plans["glm-coding"], true, now)
	if len(blockedLanes) != 1 || blockedLanes[0].Congestion != api.NavCongestionBlocked {
		t.Fatalf("disabled key lane should be blocked: %+v", blockedLanes)
	}
	// Queue pressure raises the lane snapshot into moderate/congested and adds cost.
	r.Health.ReleaseInFlight("kimi-coding")
	for range 3 {
		r.Health.AcquireInFlight("kimi-coding")
	}
	busy := r.NavLaneStatuses(snap.Plans["kimi-coding"], true, now)
	if len(busy) != 1 || busy[0].InFlight != 3 || busy[0].QueueSec <= 0 || busy[0].Congestion == api.NavCongestionClear {
		t.Fatalf("busy lane snapshot = %+v", busy)
	}
	for range 3 {
		r.Health.ReleaseInFlight("kimi-coding")
	}

	// count_tokens is exempt from the nav ranking (legacy ranking, no nav block).
	r.Quotas = nil
	r.Health.SetKeyDisabled("glm-coding", "k2", false)
	snap.Routes[0].Match.Operations = []string{"count_tokens"}
	snap.Plans["glm-coding"].Models["glm-4.7"].Capabilities.CountTokens = boolPtr(true)
	snap.Plans["kimi-coding"].Models["kimi-k2.5"].Capabilities.CountTokens = boolPtr(true)
	ctSig := Signals{
		Operation: "count_tokens", Profile: "", Protocol: config.ProtocolAnthropic, Family: config.FamilyGenerative,
		RequestedModel: "coding-main", TurnPhase: PhaseColdStart, EstimatedInputTokens: 100,
	}
	ct, err := r.Select(context.Background(), snap, ctSig)
	if err != nil {
		t.Fatal(err)
	}
	if len(ct.Candidates) != 2 || ct.Candidates[0].Nav != nil || ct.Candidates[1].Nav != nil {
		t.Fatalf("count_tokens should skip nav cost: %+v", ct.Candidates)
	}
}

// NavLaneStatuses and Select share one quota-exhaustion classifier: remote
// quota exhaustion and local hard windows report congestion=blocked, while
// partial, soft, stale, and absent snapshots stay routable and non-blocked.
func TestNavLaneStatusesQuotaExhaustionAlignment(t *testing.T) {
	pct := func(v float64) *float64 { return &v }

	navLane := func(t *testing.T, r *Router, plan *config.Plan, now time.Time) api.GatewayPlanNavLane {
		t.Helper()
		lanes := r.NavLaneStatuses(plan, true, now)
		for _, lane := range lanes {
			if lane.Model == "kimi-k2.5" {
				return lane
			}
		}
		t.Fatalf("kimi-k2.5 lane missing: %+v", lanes)
		return api.GatewayPlanNavLane{}
	}
	rejectedQuota := func(t *testing.T, sel *Selection) Candidate {
		t.Helper()
		for _, c := range sel.AllEvaluated {
			if c.Plan != nil && c.Plan.ID == "kimi-coding" {
				if c.Eligible || c.rejectKind != rejectKindQuotaExhausted {
					t.Fatalf("scorer must hard-reject kimi-coding, got %+v", c)
				}
				return c
			}
		}
		t.Fatal("kimi-coding candidate missing")
		return Candidate{}
	}

	t.Run("remote plan quota exhausted", func(t *testing.T) {
		r, snap, now := navPool(t, 8, 8)
		r.Quotas = quotaFixture{"kimi-coding": {Windows: []quota.QuotaWindow{{Name: "Weekly", UsagePct: pct(100)}}}}
		if lane := navLane(t, r, snap.Plans["kimi-coding"], now); lane.Congestion != api.NavCongestionBlocked {
			t.Fatalf("lane = %+v, want blocked", lane)
		}
		rejectedQuota(t, navSelect(t, r, snap, "coding-main", ""))
	})

	t.Run("remote key quota exhausted by trend status", func(t *testing.T) {
		r, snap, now := navPool(t, 8, 8)
		r.Quotas = quotaFixture{"kimi-coding/k1": {Windows: []quota.QuotaWindow{{Name: "Monthly", Trend: &api.WindowTrend{Status: "exhausted"}}}}}
		if lane := navLane(t, r, snap.Plans["kimi-coding"], now); lane.Congestion != api.NavCongestionBlocked {
			t.Fatalf("lane = %+v, want blocked", lane)
		}
		rejectedQuota(t, navSelect(t, r, snap, "coding-main", ""))
	})

	t.Run("local hard window exhausted", func(t *testing.T) {
		r, snap, now := navPool(t, 8, 8)
		plan := snap.Plans["kimi-coding"]
		plan.Limits.Windows = []config.WindowSpec{{
			Name: "hourly", Duration: "1h", Mode: "hard", ResetSchedule: "hourly", MaxRequests: 1,
		}}
		if err := r.Ledger.Record(ledger.UsageEntry{Timestamp: now, PlanID: plan.ID, Model: "kimi-k2.5", Status: 200}); err != nil {
			t.Fatal(err)
		}
		if lane := navLane(t, r, plan, now); lane.Congestion != api.NavCongestionBlocked {
			t.Fatalf("lane = %+v, want blocked", lane)
		}
		rejectedQuota(t, navSelect(t, r, snap, "coding-main", ""))
	})

	t.Run("local soft window exhausted stays routable and not blocked", func(t *testing.T) {
		r, snap, now := navPool(t, 8, 8)
		plan := snap.Plans["kimi-coding"]
		plan.Limits.Windows = []config.WindowSpec{{
			Name: "hourly", Duration: "1h", Mode: "soft", ResetSchedule: "hourly", MaxRequests: 1,
		}}
		if err := r.Ledger.Record(ledger.UsageEntry{Timestamp: now, PlanID: plan.ID, Model: "kimi-k2.5", Status: 200}); err != nil {
			t.Fatal(err)
		}
		if lane := navLane(t, r, plan, now); lane.Congestion != api.NavCongestionClear {
			t.Fatalf("soft-exhausted lane = %+v, want clear", lane)
		}
		sel := navSelect(t, r, snap, "coding-main", "")
		c := navCandidate(sel, "kimi-coding", "kimi-k2.5")
		if !c.Eligible || !c.SoftExhausted || c.Nav == nil ||
			c.Nav.Band != api.NavBandSoftExhausted || !c.Nav.SoftExhausted ||
			c.Nav.Congestion == api.NavCongestionBlocked {
			t.Fatalf("scorer should keep soft-exhausted lane eligible in Band 2 and not blocked: %+v nav=%+v", c, c.Nav)
		}
		if len(sel.Candidates) == 0 || sel.Candidates[0].Plan.ID != "glm-coding" {
			t.Fatalf("healthy sibling should rank ahead of soft-exhausted Band 2 lane: %+v", sel.Decision.Candidates)
		}
	})

	t.Run("partial local hard window stays clear", func(t *testing.T) {
		r, snap, now := navPool(t, 8, 8)
		plan := snap.Plans["kimi-coding"]
		plan.Limits.Windows = []config.WindowSpec{{
			Name: "hourly", Duration: "1h", Mode: "hard", ResetSchedule: "hourly", MaxRequests: 2,
		}}
		if err := r.Ledger.Record(ledger.UsageEntry{Timestamp: now, PlanID: plan.ID, Model: "kimi-k2.5", Status: 200}); err != nil {
			t.Fatal(err)
		}
		if lane := navLane(t, r, plan, now); lane.Congestion != api.NavCongestionClear {
			t.Fatalf("partially used lane = %+v, want clear", lane)
		}
		sel := navSelect(t, r, snap, "coding-main", "")
		if c := navCandidate(sel, "kimi-coding", "kimi-k2.5"); !c.Eligible || c.SoftExhausted {
			t.Fatalf("partial window must stay normally eligible: %+v", c)
		}
	})

	for _, tc := range []struct {
		name   string
		quotas quotaFixture
	}{
		{"nil quota snapshot", quotaFixture{}},
		{"stale exhausted snapshot", quotaFixture{"kimi-coding": {Stale: true, UsagePct: pct(100)}}},
		{"partial remote window", quotaFixture{"kimi-coding": {Windows: []quota.QuotaWindow{{Name: "Weekly", UsagePct: pct(99)}}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, snap, now := navPool(t, 8, 8)
			r.Quotas = tc.quotas
			if lane := navLane(t, r, snap.Plans["kimi-coding"], now); lane.Congestion != api.NavCongestionClear {
				t.Fatalf("lane = %+v, want clear", lane)
			}
			sel := navSelect(t, r, snap, "coding-main", "")
			if c := navCandidate(sel, "kimi-coding", "kimi-k2.5"); !c.Eligible {
				t.Fatalf("partial/stale/nil quota must remain routable: %+v", c)
			}
		})
	}
}

// An aggregate-only key snapshot (no windows) must not hide plan-scoped
// windows from navigation cost/pace or reserve-band evaluation, while
// hard-exhaustion classification still consumes one consistent quota read.
func TestNavAggregateKeyQuotaFallsBackToPlanWindows(t *testing.T) {
	// Simultaneous snapshots: key-scoped reports only aggregate usage (95%
	// used, no windows), while plan-scoped carries explicit Weekly windows
	// with headroom.
	keyPct := f64Ptr(95)
	sparePct := f64Ptr(10)

	t.Run("plan windows drive navigation pace and ranking", func(t *testing.T) {
		r, snap, now := navPool(t, 8, 8)
		resetSoon := now.Add(2 * time.Hour)
		planMidPct := f64Ptr(30)
		r.Quotas = quotaFixture{
			"kimi-coding/k1": {UsagePct: keyPct},
			"kimi-coding":    {Windows: []quota.QuotaWindow{{Name: "Weekly", UsagePct: sparePct, ResetAt: &resetSoon}}},
			"glm-coding":     {Windows: []quota.QuotaWindow{{Name: "Weekly", UsagePct: planMidPct}}},
		}
		if res := r.navQuotaEval(snap.Plans["kimi-coding"], "k1", 0, false, now); res.tollSec >= 0 || res.paceRatio <= 1 {
			t.Fatalf("plan window fallback should earn an expiry rebate, got %+v", res)
		}
		sel := navSelect(t, r, snap, "coding-main", "")
		if len(sel.Candidates) == 0 || sel.Candidates[0].Plan.ID != "kimi-coding" {
			t.Fatalf("plan-window spare lane should rank first: %+v", sel.Decision.Candidates)
		}
		kimi := navCandidate(sel, "kimi-coding", "kimi-k2.5")
		glm := navCandidate(sel, "glm-coding", "glm-4.7")
		if kimi.Nav == nil || glm.Nav == nil {
			t.Fatal("missing navigation breakdown")
		}
		if kimi.Nav.Band != api.NavBandPrimary || kimi.Nav.QuotaTollSec >= 0 || kimi.Nav.QuotaTollSec >= glm.Nav.QuotaTollSec {
			t.Fatalf("plan window rebate should drive kimi ahead of glm: kimi=%+v glm=%+v", kimi.Nav, glm.Nav)
		}
	})

	t.Run("plan windows clear reserve-band guard", func(t *testing.T) {
		r, snap, now := navPool(t, 8, 8)
		resetSoon := now.Add(2 * time.Hour)
		reserve := 25.0
		snap.Routes[0].Targets = []config.Target{
			{Plan: "kimi-coding", Model: "kimi-k2.5", Priority: 10, MinRemainingPct: &reserve},
		}
		r.Quotas = quotaFixture{
			"kimi-coding/k1": {UsagePct: keyPct},
			"kimi-coding":    {Windows: []quota.QuotaWindow{{Name: "Weekly", UsagePct: sparePct, ResetAt: &resetSoon}}},
		}
		res := r.navQuotaEvalWithOpts(snap.Plans["kimi-coding"], "k1", 0.25, false, true, now)
		if res.reservedOverflow || res.reserveUnknown || res.tollSec >= 0 {
			t.Fatalf("plan window headroom should preserve Band 0, got %+v", res)
		}
		sel := navSelect(t, r, snap, "coding-main", "")
		c := navCandidate(sel, "kimi-coding", "kimi-k2.5")
		if !c.Eligible || c.Nav == nil || c.Nav.Band != api.NavBandPrimary ||
			c.Nav.ReserveUnknown || c.Nav.ReservedOverflow || c.Nav.QuotaTollSec >= 0 {
			t.Fatalf("plan window headroom should keep reserved lane in Band 0: %+v", c.Nav)
		}
	})
}

func boolPtr(v bool) *bool { return &v }

// Congestion classification covers all four levels.
func TestNavCongestionLevels(t *testing.T) {
	cases := []struct {
		name             string
		blocked, demoted bool
		load, err        float64
		want             string
	}{
		{"idle", false, false, 0, 0, api.NavCongestionClear},
		{"moderate load", false, false, 0.5, 0, api.NavCongestionModerate},
		{"moderate errors", false, false, 0, 0.2, api.NavCongestionModerate},
		{"congested load", false, false, 0.9, 0, api.NavCongestionCongested},
		{"congested errors", false, false, 0, 0.5, api.NavCongestionCongested},
		{"demoted", false, true, 0, 0, api.NavCongestionCongested},
		{"blocked", true, false, 0, 0, api.NavCongestionBlocked},
	}
	for _, tc := range cases {
		if got := navCongestion(tc.blocked, tc.demoted, tc.load, tc.err); got != tc.want {
			t.Errorf("%s: got %s want %s", tc.name, got, tc.want)
		}
	}
}

// Cold lanes price at the documented neutral defaults; unknown quota is neutral.
func TestNavNeutralDefaults(t *testing.T) {
	eta := navBaseETASec(ModelHealthSnapshot{})
	want := navNeutralTTFTSec + float64(navEstOutputTokens)/float64(neutralTokPerSec)
	if abs(eta-want) > 1e-9 {
		t.Fatalf("neutral ETA = %v, want %v", eta, want)
	}
	if ws := collectRemoteQuotaWindows(nil, time.Now()); len(ws) != 0 {
		t.Fatalf("nil quota must be neutral: %+v", ws)
	}
	if q := navQueueSec(0); q != 0 {
		t.Fatalf("idle queue = %v", q)
	}
	// Priority bias is bounded well below real congestion differences.
	loud := navPrioritySec(config.Target{Priority: 1000, Weight: 0.001})
	if loud > navPriorityCapSec*2+1e-9 || loud < -(navPriorityCapSec*2)-1e-9 {
		t.Fatalf("priority bias %v exceeded its bound", loud)
	}
}

func toolLoopBody() []byte {
	return []byte(`{"model":"coding-main","messages":[{"role":"user","content":"edit"},{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"ok"}]}]}`)
}

// Tool-loop continuity does not depend on prompt-cache support: a provider
// with prompt caching disabled still keeps mid-loop continuity, while a fresh
// new turn with caching disabled gets no cache saving at all.
func TestNavToolLoopContinuityIndependentOfPromptCache(t *testing.T) {
	r, snap, now := navPool(t, 4, 4)
	cacheOff := false
	snap.Plans["kimi-coding"].Models["kimi-k2.5"].Capabilities.PromptCache = &cacheOff
	// The warm lane is much slower so only continuity can keep it first.
	r.Health.RecordAttempt("kimi-coding", "kimi-k2.5", AttemptMetrics{TTFTMs: 3000, GenMs: 1000, OutputTokens: 60}, now)
	r.Health.RecordAttempt("glm-coding", "glm-4.7", AttemptMetrics{TTFTMs: 500, GenMs: 1000, OutputTokens: 150}, now)
	snap.Routes[0].Targets = []config.Target{
		{Plan: "glm-coding", Model: "glm-4.7", Priority: 0},
		{Plan: "kimi-coding", Model: "kimi-k2.5", Priority: 20},
	}
	r.Sessions.Update(SessionCacheEntry{
		SessionKey: "tool-nocache", LastPlan: "kimi-coding", LastModel: "kimi-k2.5",
		LastProtocol: config.ProtocolAnthropic, LastSuccessAt: now.Add(-30 * time.Second),
		WarmPrefixTokens: 12000,
	})
	toolSig := ExtractSignals("", config.ProtocolAnthropic, config.FamilyGenerative, "coding-main", "tool-nocache", toolLoopBody())
	if toolSig.TurnPhase != PhaseToolLoop {
		t.Fatalf("phase = %s, want ToolLoop", toolSig.TurnPhase)
	}
	sel, err := r.Select(context.Background(), snap, toolSig)
	if err != nil {
		t.Fatal(err)
	}
	if sel.Candidates[0].Plan.ID != "kimi-coding" {
		t.Fatalf("non-cached provider must retain ToolLoop continuity: %+v", sel.Decision.Candidates)
	}
	warm := navCandidate(sel, "kimi-coding", "kimi-k2.5")
	if warm.Nav == nil || abs(warm.Nav.CacheSavingSec+navToolLoopPinSec) > 0.05 {
		t.Fatalf("tool-loop pin should be the full %.0fs without cache gravity: %+v", navToolLoopPinSec, warm.Nav)
	}

	// Same lane on a fresh NewUserTurn with caching disabled: no cache saving
	// exists, so the much faster sibling wins.
	turnBody := []byte(`{"model":"coding-main","messages":[{"role":"user","content":"first"},{"role":"assistant","content":"ok"},{"role":"user","content":"next"}]}`)
	turnSig := ExtractSignals("", config.ProtocolAnthropic, config.FamilyGenerative, "coding-main", "tool-nocache", turnBody)
	if turnSig.TurnPhase != PhaseNewUserTurn {
		t.Fatalf("phase = %s, want NewUserTurn", turnSig.TurnPhase)
	}
	turnSel, err := r.Select(context.Background(), snap, turnSig)
	if err != nil {
		t.Fatal(err)
	}
	if turnSel.Candidates[0].Plan.ID != "glm-coding" {
		t.Fatalf("no-cache new turn should pick the faster lane: %+v", turnSel.Decision.Candidates)
	}
	if n := navCandidate(turnSel, "kimi-coding", "kimi-k2.5").Nav; n == nil || n.CacheSavingSec != 0 {
		t.Fatalf("prompt-cache-disabled lane must not get cache saving: %+v", n)
	}
}

// A demoted or severely failing tool-loop lane forfeits continuity/cache
// savings and fails over to the healthy sibling under balanced routing.
func TestNavToolLoopForfeitsContinuityOnDemotionAndSevereIncident(t *testing.T) {
	setup := func(t *testing.T) (*Router, *config.Snapshot, Signals, time.Time) {
		t.Helper()
		r, snap, now := navPool(t, 4, 4)
		// Warm lane is faster so a healthy tool loop stays there.
		r.Health.RecordAttempt("kimi-coding", "kimi-k2.5", AttemptMetrics{TTFTMs: 900, GenMs: 1000, OutputTokens: 130}, now)
		r.Health.RecordAttempt("glm-coding", "glm-4.7", AttemptMetrics{TTFTMs: 1400, GenMs: 1000, OutputTokens: 110}, now)
		r.Sessions.Update(SessionCacheEntry{
			SessionKey: "tool-fail", LastPlan: "kimi-coding", LastModel: "kimi-k2.5",
			LastProtocol: config.ProtocolAnthropic, WarmPrefixTokens: 40000, LastSuccessAt: now.Add(-30 * time.Second),
		})
		sig := ExtractSignals("", config.ProtocolAnthropic, config.FamilyGenerative, "coding-main", "tool-fail", toolLoopBody())
		if sig.TurnPhase != PhaseToolLoop {
			t.Fatalf("phase = %s, want ToolLoop", sig.TurnPhase)
		}
		return r, snap, sig, now
	}
	pick := func(t *testing.T, r *Router, snap *config.Snapshot, sig Signals) *Selection {
		t.Helper()
		sel, err := r.Select(context.Background(), snap, sig)
		if err != nil {
			t.Fatal(err)
		}
		return sel
	}

	// Healthy baseline: the warm lane keeps the tool loop.
	r, snap, sig, _ := setup(t)
	if sel := pick(t, r, snap, sig); sel.Candidates[0].Plan.ID != "kimi-coding" {
		t.Fatalf("healthy tool loop should stay on its warm lane: %+v", sel.Decision.Candidates)
	}

	// One vendor rejection demotes the warm lane.
	r, snap, sig, now := setup(t)
	r.Health.RecordAttempt("kimi-coding", "kimi-k2.5", AttemptMetrics{Failed: true, VendorRejected: true}, now)
	demoted := pick(t, r, snap, sig)
	if demoted.Candidates[0].Plan.ID != "glm-coding" {
		t.Fatalf("demoted tool-loop lane must fail over to the healthy sibling: %+v", demoted.Decision.Candidates)
	}
	if n := navCandidate(demoted, "kimi-coding", "kimi-k2.5").Nav; n == nil || n.CacheSavingSec != 0 || n.IncidentSec <= 0 {
		t.Fatalf("demoted lane must forfeit continuity/cache savings and pay incident cost: %+v", n)
	}

	// Severe incident without demotion (error EWMA >= 0.40) also reroutes.
	r, snap, sig, now = setup(t)
	for range 3 {
		r.Health.RecordAttempt("kimi-coding", "kimi-k2.5", AttemptMetrics{Failed: true}, now)
	}
	severe := pick(t, r, snap, sig)
	if severe.Candidates[0].Plan.ID != "glm-coding" {
		t.Fatalf("severely failing tool-loop lane must fail over: %+v", severe.Decision.Candidates)
	}
	if n := navCandidate(severe, "kimi-coding", "kimi-k2.5").Nav; n == nil || n.CacheSavingSec != 0 || n.IncidentSec <= 0 {
		t.Fatalf("severe incident must forfeit continuity/cache savings: %+v", n)
	}
}

// Individual quota windows resetting soon with spare headroom earn an expiring
// rebate, so window ResetAt alone flips the ranking between equal lanes.
func TestNavWindowResetAtGrantsExpiringRebate(t *testing.T) {
	r, snap, now := navPool(t, 8, 8)
	sparePct := 40.0
	soon := now.Add(2 * time.Hour)
	far := now.Add(30 * time.Hour)
	snap.Routes[0].Targets = []config.Target{
		{Plan: "kimi-coding", Model: "kimi-k2.5", Priority: 0},
		{Plan: "glm-coding", Model: "glm-4.7", Priority: 0},
	}
	// Equal usage; only the ResetAt differs. No underutilized trend is set, so
	// the rebate must come from the per-window ResetAt check.
	r.Quotas = quotaFixture{
		"kimi-coding": {Windows: []quota.QuotaWindow{{Name: "Weekly", UsagePct: &sparePct, ResetAt: &far}}},
		"glm-coding":  {Windows: []quota.QuotaWindow{{Name: "Weekly", UsagePct: &sparePct, ResetAt: &soon}}},
	}
	sel := navSelect(t, r, snap, "coding-main", "")
	if sel.Candidates[0].Plan.ID != "glm-coding" {
		t.Fatalf("soon-resetting window should win via expiring rebate: %+v", sel.Decision.Candidates)
	}
	glmNav := navCandidate(sel, "glm-coding", "glm-4.7").Nav
	kimNav := navCandidate(sel, "kimi-coding", "kimi-k2.5").Nav
	if glmNav == nil || kimNav == nil || glmNav.QuotaTollSec >= kimNav.QuotaTollSec {
		t.Fatalf("soon ResetAt should yield a larger rebate: glm=%+v kimi=%+v", glmNav, kimNav)
	}
	// Swap the reset times: the ranking flips.
	r.Quotas = quotaFixture{
		"kimi-coding": {Windows: []quota.QuotaWindow{{Name: "Weekly", UsagePct: &sparePct, ResetAt: &soon}}},
		"glm-coding":  {Windows: []quota.QuotaWindow{{Name: "Weekly", UsagePct: &sparePct, ResetAt: &far}}},
	}
	flipped := navSelect(t, r, snap, "coding-main", "")
	if flipped.Candidates[0].Plan.ID != "kimi-coding" {
		t.Fatalf("window ResetAt should flip the ranking: %+v", flipped.Decision.Candidates)
	}
	// Empty remaining capacity must not earn an expiry rebate.
	full := 100.0
	r.Quotas = quotaFixture{"glm-coding": {Windows: []quota.QuotaWindow{{Name: "Weekly", UsagePct: &full, ResetAt: &soon}}}}
	if res := r.navQuotaEval(snap.Plans["glm-coding"], "k2", 0, false, now); res.tollSec < 0 {
		t.Fatalf("exhausted window must not earn expiry rebate: %+v", res)
	}
}

// A window with ResetAt set but no reported usage/remaining/projection data
// has unknown headroom: it must not earn an expiry rebate from the legacy 1.0
// fallback.
func TestNavUnknownQuotaHeadroomGetsNoExpiryRebate(t *testing.T) {
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	soon := now.Add(time.Hour)
	plan := &config.Plan{ID: "p"}
	r := New(nil, nil, nil, nil)
	r.Quotas = quotaFixture{"p": {Windows: []quota.QuotaWindow{{Name: "Weekly", ResetAt: &soon}}}}
	if res := r.navQuotaEval(plan, "", 0, false, now); res.tollSec != 0 || res.paceRatio != 0 {
		t.Fatalf("unknown-headroom window earned toll/rebate: %+v", res)
	}
	// Contrast: the same ResetAt with explicit usage does earn a rebate.
	used := 20.0
	r.Quotas = quotaFixture{"p": {Windows: []quota.QuotaWindow{{Name: "Weekly", UsagePct: &used, ResetAt: &soon}}}}
	if res := r.navQuotaEval(plan, "", 0, false, now); res.tollSec >= 0 || res.paceRatio <= 1 {
		t.Fatalf("known-headroom window should earn rebate: %+v", res)
	}
	// RemainingPct also counts as known headroom.
	remaining := 60.0
	r.Quotas = quotaFixture{"p": {Windows: []quota.QuotaWindow{{Name: "Weekly", ResetAt: &soon, Trend: &api.WindowTrend{RemainingPct: &remaining}}}}}
	if res := r.navQuotaEval(plan, "", 0, false, now); res.tollSec >= 0 || res.paceRatio <= 1 {
		t.Fatalf("RemainingPct window should earn rebate: %+v", res)
	}
}

// Exactly 90% usage (= 10% remaining) satisfies the documented >= 10% expiry
// threshold despite binary floating-point rounding.
func TestNavExpiryThresholdAtExactTenPercentRemaining(t *testing.T) {
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	soon := now.Add(time.Hour)
	used := 90.0
	if got := windowRemainingRatio(quota.QuotaWindow{UsagePct: &used}); got+navRemainingEpsilon < navExpiryMinRemaining {
		t.Fatalf("90%% usage must count as 10%% remaining, got %v", got)
	}
	if known, ok := windowKnownRemaining(quota.QuotaWindow{UsagePct: &used}); !ok || known+navRemainingEpsilon < navExpiryMinRemaining {
		t.Fatalf("90%% usage known remaining = %v (ok=%v)", known, ok)
	}
	plan := &config.Plan{ID: "p"}
	r := New(nil, nil, nil, nil)
	r.Quotas = quotaFixture{"p": {Windows: []quota.QuotaWindow{{Name: "Weekly", UsagePct: &used, ResetAt: &soon}}}}
	if res := r.navQuotaEval(plan, "", 0, false, now); res.tollSec >= 0 {
		t.Fatalf("exactly 10%% remaining must earn expiry rebate: %+v", res)
	}
	// Just below the threshold (91% used = 9% remaining) gets no rebate.
	almost := 91.0
	r.Quotas = quotaFixture{"p": {Windows: []quota.QuotaWindow{{Name: "Weekly", UsagePct: &almost, ResetAt: &soon}}}}
	if res := r.navQuotaEval(plan, "", 0, false, now); res.tollSec < 0 {
		t.Fatalf("9%% remaining must not earn expiry rebate: %+v", res)
	}
}

// Declared ledger windows also earn an expiring rebate when their schedule
// resets inside the horizon with remaining headroom.
func TestNavLedgerWindowResetAtExpiryRebate(t *testing.T) {
	r, snap, _, _ := setupRouterFixture(t)
	// 10:30 UTC inside a 1h hourly window: 30 minutes to reset (tau = 0.5, r = 1.0 -> rho = 2.0).
	now := time.Date(2026, 12, 1, 10, 30, 0, 0, time.UTC)
	r.Now = func() time.Time { return now }
	rt := snap.Routes[0]
	rt.Targets = []config.Target{
		{Plan: "kimi-coding", Model: "kimi-k2.5", Priority: 0},
		{Plan: "expiring-frontier", Model: "opus-max", Priority: 0},
	}
	// Both plans have full headroom; only the hourly window resets soon.
	if w := r.ComputeWindowUsage(snap.Plans["expiring-frontier"], now); len(w) != 1 || w[0].ResetAt == "" || w[0].RemainingRatio < 0.99 {
		t.Fatalf("fixture window = %+v", w)
	}
	if res := r.navQuotaEval(snap.Plans["expiring-frontier"], "k_expiring", 0, false, now); res.tollSec >= -0.5 || res.paceRatio <= 1.5 {
		t.Fatalf("hourly window resetting in 30m should yield a rebate: %+v", res)
	}
	// The rolling 5h window's ledger path has no ResetAt scheduled, so with no
	// provider data and full headroom the plan gets no expiry rebate.
	if res := r.navQuotaEval(snap.Plans["kimi-coding"], "k1", 0, false, now); res.tollSec != 0 {
		t.Fatalf("rolling window without ResetAt must not earn expiry rebate: %+v", res)
	}
	// Price both lanes on equal footing (same tier, same cold ETA, same queue)
	// so the ledger window ResetAt rebate alone decides the ranking.
	snap.Plans["kimi-coding"].Models["kimi-k2.5"].Tier = config.TierFrontier
	sig := Signals{
		Profile: "", Protocol: config.ProtocolAnthropic, Family: config.FamilyGenerative,
		RequestedModel: "coding-main", TurnPhase: PhaseColdStart,
		EstimatedInputTokens: 100, RequestedTier: config.TierFrontier,
	}
	sel, err := r.Select(context.Background(), snap, sig)
	if err != nil {
		t.Fatal(err)
	}
	if sel.Candidates[0].Plan.ID != "expiring-frontier" {
		t.Fatalf("expiring ledger window should win: %+v", sel.Decision.Candidates)
	}
	if n := navCandidate(sel, "expiring-frontier", "opus-max").Nav; n == nil || n.QuotaTollSec >= 0 {
		t.Fatalf("ledger window expiry should yield a rebate toll: %+v", n)
	}
	if n := navCandidate(sel, "kimi-coding", "kimi-k2.5").Nav; n == nil || n.QuotaTollSec != 0 {
		t.Fatalf("rolling window without ResetAt should have zero toll: %+v", n)
	}
}

// A ledger WindowTotals failure leaves the window's headroom unknown: it must
// not earn an expiry rebate from the fallback 1.0 display ratio.
func TestNavLedgerWindowTotalsErrorGrantsNoExpiryRebate(t *testing.T) {
	r, snap, ldg, _ := setupRouterFixture(t)
	now := time.Date(2026, 12, 1, 10, 30, 0, 0, time.UTC)
	r.Now = func() time.Time { return now }
	plan := snap.Plans["expiring-frontier"]
	// Sanity: with a healthy ledger the hourly window earns a rebate.
	if res := r.navQuotaEval(plan, "k_expiring", 0, false, now); res.tollSec >= -0.5 {
		t.Fatalf("healthy ledger should earn rebate: %+v", res)
	}
	// Close the ledger so WindowTotals fails for every declared window.
	if err := ldg.Close(); err != nil {
		t.Fatal(err)
	}
	if res := r.navQuotaEval(plan, "k_expiring", 0, false, now); res.tollSec != 0 {
		t.Fatalf("failed ledger query must not grant an expiry rebate: %+v", res)
	}
}

// A declared ledger window at exactly 90% used (10% remaining) meets the
// documented >= 10% threshold and earns an expiring rebate when remaining
// time is small enough (r > tau), whereas 91% used (9% remaining) never earns
// a rebate even minutes before reset.
func TestNavLedgerWindowExactTenPercentBoundary(t *testing.T) {
	r, snap, ldg, _ := setupRouterFixture(t)
	// 10:57 UTC inside a 1h hourly window: 3 minutes left (tau = 0.05).
	// At 90% used (r = 0.10), rho = 0.10 / 0.05 = 2.0 -> earns rebate.
	// At 91% used (r = 0.09), below 10% guard -> must NOT earn rebate.
	now := time.Date(2026, 12, 1, 10, 57, 0, 0, time.UTC)
	r.Now = func() time.Time { return now }
	plan := snap.Plans["expiring-frontier"] // hourly 1h window, MaxTokens 100000
	if err := ldg.Record(ledger.UsageEntry{Timestamp: now, PlanID: plan.ID, Model: "opus-max", Status: 200, TotalTokens: 90000}); err != nil {
		t.Fatal(err)
	}
	entries := r.computeWindowUsage(plan, now)
	if len(entries) != 1 || !entries[0].knownHeadroom || abs(entries[0].RemainingRatio-0.1) > 1e-9 {
		t.Fatalf("expected 10%% remaining known window, got %+v", entries)
	}
	if res := r.navQuotaEval(plan, "k_expiring", 0, false, now); res.tollSec >= 0 {
		t.Fatalf("exactly 10%% remaining ledger window with 3m left must earn a rebate: %+v", res)
	}
	// Just below the threshold (91% used) earns no rebate.
	if err := ldg.Record(ledger.UsageEntry{Timestamp: now, PlanID: plan.ID, Model: "opus-max", Status: 200, TotalTokens: 1000}); err != nil {
		t.Fatal(err)
	}
	if res := r.navQuotaEval(plan, "k_expiring", 0, false, now); res.tollSec < 0 {
		t.Fatalf("91%% used ledger window must not earn a rebate: %+v", res)
	}
}

// A faster emergency fallback target (priority >= 150) must never overtake an
// eligible regular target (priority < 150) under balanced routing, across both
// foreground and background urgencies, while regular targets still rank by
// TotalCostSec among themselves.
func TestNavEmergencyFallbackNeverOvertakesHealthyRegular(t *testing.T) {
	r, snap, now := navPool(t, 8, 8)
	snap.Plans["expiring-frontier"].Limits.Concurrency = 8
	snap.Plans["expiring-frontier"].Limits.Windows = nil
	snap.Plans["expiring-frontier"].Models["opus-max"].Tier = config.TierStrong

	// Slow regular, medium regular, and much faster emergency fallback.
	r.Health.RecordAttempt("kimi-coding", "kimi-k2.5", AttemptMetrics{TTFTMs: 4000, GenMs: 1000, OutputTokens: 60}, now)
	r.Health.RecordAttempt("expiring-frontier", "opus-max", AttemptMetrics{TTFTMs: 1200, GenMs: 1000, OutputTokens: 120}, now)
	r.Health.RecordAttempt("glm-coding", "glm-4.7", AttemptMetrics{TTFTMs: 200, GenMs: 1000, OutputTokens: 250}, now)

	snap.Routes[0].Targets = []config.Target{
		{Plan: "kimi-coding", Model: "kimi-k2.5", Priority: 10},
		{Plan: "glm-coding", Model: "glm-4.7", Priority: 200, Weight: 0.01},
	}

	sel := navSelect(t, r, snap, "coding-main", "")
	regular := navCandidate(sel, "kimi-coding", "kimi-k2.5")
	emergency := navCandidate(sel, "glm-coding", "glm-4.7")
	if regular.Nav == nil || emergency.Nav == nil {
		t.Fatal("missing navigation breakdown")
	}
	if emergency.Nav.TotalCostSec >= regular.Nav.TotalCostSec {
		t.Fatalf("test fixture expects emergency cost %.2fs < regular cost %.2fs", emergency.Nav.TotalCostSec, regular.Nav.TotalCostSec)
	}
	if sel.Candidates[0].Plan.ID != "kimi-coding" || sel.Candidates[1].Plan.ID != "glm-coding" {
		t.Fatalf("faster emergency candidate overtook healthy regular target: %+v", sel.Decision.Candidates)
	}

	// Exact priority threshold boundary: 149 is regular, 150 is emergency.
	snap.Routes[0].Targets = []config.Target{
		{Plan: "kimi-coding", Model: "kimi-k2.5", Priority: 149},
		{Plan: "glm-coding", Model: "glm-4.7", Priority: 150},
	}
	boundary := navSelect(t, r, snap, "coding-main", "")
	if boundary.Candidates[0].Plan.ID != "kimi-coding" || boundary.Candidates[1].Plan.ID != "glm-coding" {
		t.Fatalf("priority 150 emergency overtook priority 149 regular target: %+v", boundary.Decision.Candidates)
	}

	// Background (:background / economy) urgency also keeps emergency behind regular,
	// even when spare quota rebate gives the emergency lane a lower TotalCostSec.
	hotPct := 97.0
	sparePct := 10.0
	r.Quotas = quotaFixture{
		"kimi-coding": {Windows: []quota.QuotaWindow{{Name: "Weekly", UsagePct: &hotPct, Trend: &api.WindowTrend{Status: "hot"}}}},
		"glm-coding":  {Windows: []quota.QuotaWindow{{Name: "Weekly", UsagePct: &sparePct, Trend: &api.WindowTrend{Status: "underutilized"}}}},
	}
	bg := navSelect(t, r, snap, "coding-main:background", "")
	r.Quotas = nil
	if bg.Decision.Urgency != UrgencyBackground {
		t.Fatalf("urgency = %s, want background", bg.Decision.Urgency)
	}
	bgRegular := navCandidate(bg, "kimi-coding", "kimi-k2.5")
	bgEmergency := navCandidate(bg, "glm-coding", "glm-4.7")
	if bgRegular.Nav == nil || bgEmergency.Nav == nil || bgEmergency.Nav.TotalCostSec >= bgRegular.Nav.TotalCostSec {
		t.Fatalf("background fixture expects emergency cost < regular cost: regular=%+v emergency=%+v", bgRegular.Nav, bgEmergency.Nav)
	}
	if bg.Candidates[0].Plan.ID != "kimi-coding" || bg.Candidates[1].Plan.ID != "glm-coding" {
		t.Fatalf("background urgency let emergency overtake regular target: %+v", bg.Decision.Candidates)
	}

	// Multiple regular targets still rank freely by TotalCostSec ahead of emergency.
	snap.Routes[0].Targets = []config.Target{
		{Plan: "kimi-coding", Model: "kimi-k2.5", Priority: 10},
		{Plan: "expiring-frontier", Model: "opus-max", Priority: 40},
		{Plan: "glm-coding", Model: "glm-4.7", Priority: 200, Weight: 0.01},
	}
	multi := navSelect(t, r, snap, "coding-main", "")
	if len(multi.Candidates) != 3 ||
		multi.Candidates[0].Plan.ID != "expiring-frontier" ||
		multi.Candidates[1].Plan.ID != "kimi-coding" ||
		multi.Candidates[2].Plan.ID != "glm-coding" {
		t.Fatalf("want [expiring-frontier, kimi-coding, glm-coding], got %+v", multi.Decision.Candidates)
	}
}

// Once every regular target is ineligible (cooling, exhausted, etc.), balanced
// routing selects among the remaining emergency fallback targets using normal
// TotalCostSec ranking, and returns to regular targets as soon as one recovers.
func TestNavEmergencyFallbackWinsWhenAllRegularIneligible(t *testing.T) {
	r, snap, now := navPool(t, 8, 8)
	snap.Plans["expiring-frontier"].Limits.Concurrency = 8
	snap.Plans["expiring-frontier"].Limits.Windows = nil
	snap.Plans["expiring-frontier"].Models["opus-max"].Tier = config.TierStrong

	r.Health.RecordAttempt("kimi-coding", "kimi-k2.5", AttemptMetrics{TTFTMs: 4000, GenMs: 1000, OutputTokens: 50}, now)
	r.Health.RecordAttempt("glm-coding", "glm-4.7", AttemptMetrics{TTFTMs: 2500, GenMs: 1000, OutputTokens: 80}, now)
	r.Health.RecordAttempt("expiring-frontier", "opus-max", AttemptMetrics{TTFTMs: 300, GenMs: 1000, OutputTokens: 200}, now)

	snap.Routes[0].Targets = []config.Target{
		{Plan: "kimi-coding", Model: "kimi-k2.5", Priority: 10},
		{Plan: "glm-coding", Model: "glm-4.7", Priority: 150},
		{Plan: "expiring-frontier", Model: "opus-max", Priority: 200},
	}

	// Regular target leads while eligible; emergency targets behind it still rank by cost.
	healthy := navSelect(t, r, snap, "coding-main", "")
	if len(healthy.Candidates) != 3 ||
		healthy.Candidates[0].Plan.ID != "kimi-coding" ||
		healthy.Candidates[1].Plan.ID != "expiring-frontier" ||
		healthy.Candidates[2].Plan.ID != "glm-coding" {
		t.Fatalf("healthy order = %+v, want [kimi-coding, expiring-frontier, glm-coding]", healthy.Decision.Candidates)
	}

	// Regular target enters cooldown: emergency targets win in normal TotalCostSec order.
	r.Health.EnterPlanCooldown("kimi-coding", "plan", "rate limited (429)", time.Minute, now)
	cooled := navSelect(t, r, snap, "coding-main", "")
	if len(cooled.Candidates) != 2 ||
		cooled.Candidates[0].Plan.ID != "expiring-frontier" ||
		cooled.Candidates[1].Plan.ID != "glm-coding" {
		t.Fatalf("cooled regular should fall back to ranked emergency pool, got %+v", cooled.Decision.Candidates)
	}

	// Regular target recovers from cooldown but has exhausted remote quota: emergency still wins.
	r.Health.ResetCooldown("kimi-coding")
	used := 100.0
	r.Quotas = quotaFixture{"kimi-coding": {UsagePct: &used}}
	exhausted := navSelect(t, r, snap, "coding-main", "")
	if len(exhausted.Candidates) != 2 ||
		exhausted.Candidates[0].Plan.ID != "expiring-frontier" ||
		exhausted.Candidates[1].Plan.ID != "glm-coding" {
		t.Fatalf("exhausted regular should fall back to ranked emergency pool, got %+v", exhausted.Decision.Candidates)
	}

	// Once quota is available again, the regular target immediately reclaims first place.
	r.Quotas = nil
	recovered := navSelect(t, r, snap, "coding-main", "")
	if recovered.Candidates[0].Plan.ID != "kimi-coding" {
		t.Fatalf("recovered regular target should reclaim first place, got %+v", recovered.Decision.Candidates)
	}
}

// Non-balanced presets keep their legacy unified Total score ranking untouched,
// even when targets span the priority 150 boundary.
func TestNavEmergencyGuardDoesNotAffectNonBalancedPresets(t *testing.T) {
	t.Run("quality-first", func(t *testing.T) {
		r, snap, now := navPool(t, 8, 8)
		snap.Routes[0].Policy.Preset = config.PresetQualityFirst
		snap.Routes[0].Targets = []config.Target{
			{Plan: "kimi-coding", Model: "kimi-k2.5", Priority: 10},
			{Plan: "glm-coding", Model: "glm-4.7", Priority: 200},
		}
		// Under quality-first, the legacy speed penalty outweighs the small priority bias.
		r.Health.RecordAttempt("kimi-coding", "kimi-k2.5", AttemptMetrics{TTFTMs: 6000, GenMs: 4000, OutputTokens: 40}, now)
		r.Health.RecordAttempt("glm-coding", "glm-4.7", AttemptMetrics{TTFTMs: 200, GenMs: 1000, OutputTokens: 200}, now)

		sel := navSelect(t, r, snap, "coding-main", "")
		if sel.Candidates[0].Plan.ID != "glm-coding" {
			t.Fatalf("quality-first should preserve legacy Total ranking, got %+v", sel.Decision.Candidates)
		}
	})

	t.Run("burn-expiring", func(t *testing.T) {
		r, snap, _ := navPool(t, 8, 8)
		now := time.Date(2026, 12, 1, 10, 54, 0, 0, time.UTC)
		r.Now = func() time.Time { return now }
		snap.Plans["expiring-frontier"].Models["opus-max"].Tier = config.TierStrong
		snap.Routes[0].Policy.Preset = config.PresetBurnExpiring
		snap.Routes[0].Targets = []config.Target{
			{Plan: "kimi-coding", Model: "kimi-k2.5", Priority: 10},
			{Plan: "expiring-frontier", Model: "opus-max", Priority: 200},
		}

		sel := navSelect(t, r, snap, "coding-main", "")
		if sel.Candidates[0].Plan.ID != "expiring-frontier" {
			t.Fatalf("burn-expiring should preserve legacy expiring-surplus ranking, got %+v", sel.Decision.Candidates)
		}
	})

	t.Run("strict-failover", func(t *testing.T) {
		r, snap, now := navPool(t, 8, 8)
		snap.Routes[0].Policy.Preset = config.PresetStrictFailover
		snap.Routes[0].Targets = []config.Target{
			{Plan: "kimi-coding", Model: "kimi-k2.5", Priority: 10},
			{Plan: "glm-coding", Model: "glm-4.7", Priority: 200},
		}

		cold := navSelect(t, r, snap, "coding-main", "")
		if cold.Candidates[0].Plan.ID != "kimi-coding" {
			t.Fatalf("cold strict-failover should keep priority order, got %+v", cold.Decision.Candidates)
		}

		r.Sessions.Update(SessionCacheEntry{
			SessionKey: "strict-emergency-loop", LastPlan: "glm-coding", LastModel: "glm-4.7",
			LastProtocol: config.ProtocolAnthropic, WarmPrefixTokens: 20000, LastSuccessAt: now.Add(-30 * time.Second),
		})
		sig := ExtractSignals("", config.ProtocolAnthropic, config.FamilyGenerative, "coding-main", "strict-emergency-loop", toolLoopBody())
		sel, err := r.Select(context.Background(), snap, sig)
		if err != nil {
			t.Fatal(err)
		}
		if sel.Candidates[0].Plan.ID != "glm-coding" {
			t.Fatalf("strict-failover should preserve ToolLoop continuity regardless of priority 200, got %+v", sel.Decision.Candidates)
		}
	})
}

// Verify strict 5-band partition on balanced routes:
// primary (0) < reserved (1) < soft_exhausted (2) < fallback (3) < metered (4),
// plus Band 4 sub-ordering (!fallback < fallback, !softExhausted < softExhausted),
// Band field exposure, and navBillingMeteredTollSec ablation on balanced routes.
func TestNavStrictFiveBandPartitionAndMeteredAblation(t *testing.T) {
	r, snap, _, _ := setupRouterFixture(t)
	r.Secrets = nil
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	r.Now = func() time.Time { return now }

	mkEP := func() map[string]*config.EndpointSpec {
		return map[string]*config.EndpointSpec{
			config.ProtocolAnthropic: {BaseURL: "https://api.example.com/anthropic"},
		}
	}
	mkModel := func() *config.ModelSpec {
		return &config.ModelSpec{
			Endpoints:     []string{config.ProtocolAnthropic},
			Tier:          config.TierStrong,
			ContextWindow: 200000,
			Capabilities:  config.Capabilities{Tools: true},
		}
	}
	subBilling := &api.PlanBilling{Kind: api.BillingKindSubscription, Cycle: api.BillingCycleMonthly, Allowance: api.BillingAllowanceRecurring}
	meteredBilling := &api.PlanBilling{Kind: api.BillingKindPayAsYouGo, Cycle: api.BillingCycleUsage, Allowance: api.BillingAllowanceMetered}

	// Build 5 plans covering Bands 0..4, with higher bands dramatically faster.
	snap.Plans = map[string]*config.Plan{
		"p-primary":  {ID: "p-primary", Credential: "k0", Billing: subBilling, Limits: config.LimitsSpec{Concurrency: 8}, Endpoints: mkEP(), Models: map[string]*config.ModelSpec{"m": mkModel()}},
		"p-reserved": {ID: "p-reserved", Credential: "k1", Billing: subBilling, Limits: config.LimitsSpec{Concurrency: 8}, Endpoints: mkEP(), Models: map[string]*config.ModelSpec{"m": mkModel()}},
		"p-soft": {
			ID: "p-soft", Credential: "k2", Billing: subBilling,
			Limits: config.LimitsSpec{
				Concurrency: 8,
				Windows:     []config.WindowSpec{{Name: "Hourly", Duration: "1h", MaxRequests: 1, Mode: "soft"}},
			},
			Endpoints: mkEP(), Models: map[string]*config.ModelSpec{"m": mkModel()},
		},
		"p-fallback": {ID: "p-fallback", Credential: "k3", Billing: subBilling, Limits: config.LimitsSpec{Concurrency: 8}, Endpoints: mkEP(), Models: map[string]*config.ModelSpec{"m": mkModel()}},
		"p-metered":  {ID: "p-metered", Credential: "k4", Billing: meteredBilling, Limits: config.LimitsSpec{Concurrency: 8}, Endpoints: mkEP(), Models: map[string]*config.ModelSpec{"m": mkModel()}},
		"p-metered-fb": {
			ID: "p-metered-fb", Credential: "k5", Billing: meteredBilling,
			Limits: config.LimitsSpec{
				Concurrency: 8,
				Windows:     []config.WindowSpec{{Name: "Hourly", Duration: "1h", MaxRequests: 1, Mode: "soft"}},
			},
			Endpoints: mkEP(), Models: map[string]*config.ModelSpec{"m": mkModel()},
		},
		"p-metered-soft": {
			ID: "p-metered-soft", Credential: "k6", Billing: meteredBilling,
			Limits: config.LimitsSpec{
				Concurrency: 8,
				Windows:     []config.WindowSpec{{Name: "Hourly", Duration: "1h", MaxRequests: 1, Mode: "soft"}},
			},
			Endpoints: mkEP(), Models: map[string]*config.ModelSpec{"m": mkModel()},
		},
	}
	snap.AllPlans = snap.Plans
	snap.Routes = []*config.Route{{
		ID: "five-band", Priority: 100, Family: config.FamilyGenerative,
		Match:  config.RouteMatch{Models: []string{"five-band"}},
		Policy: config.RoutePolicy{Preset: config.PresetBalanced},
		Targets: []config.Target{
			{Plan: "p-metered-fb", Model: "m", Fallback: true},
			{Plan: "p-metered-soft", Model: "m"},
			{Plan: "p-metered", Model: "m"},
			{Plan: "p-fallback", Model: "m", Fallback: true},
			{Plan: "p-soft", Model: "m"},
			{Plan: "p-reserved", Model: "m", MinRemainingPct: f64Ptr(30)},
			{Plan: "p-primary", Model: "m"},
		},
	}}
	snap.AllRoutes = snap.Routes

	// Make higher bands progressively faster so only strict bands can enforce order.
	r.Health.RecordAttempt("p-primary", "m", AttemptMetrics{TTFTMs: 5000, GenMs: 1000, OutputTokens: 40}, now)
	r.Health.RecordAttempt("p-reserved", "m", AttemptMetrics{TTFTMs: 3500, GenMs: 1000, OutputTokens: 60}, now)
	r.Health.RecordAttempt("p-soft", "m", AttemptMetrics{TTFTMs: 2500, GenMs: 1000, OutputTokens: 80}, now)
	r.Health.RecordAttempt("p-fallback", "m", AttemptMetrics{TTFTMs: 1500, GenMs: 1000, OutputTokens: 120}, now)
	r.Health.RecordAttempt("p-metered", "m", AttemptMetrics{TTFTMs: 400, GenMs: 1000, OutputTokens: 250}, now)
	r.Health.RecordAttempt("p-metered-soft", "m", AttemptMetrics{TTFTMs: 300, GenMs: 1000, OutputTokens: 300}, now)
	r.Health.RecordAttempt("p-metered-fb", "m", AttemptMetrics{TTFTMs: 200, GenMs: 1000, OutputTokens: 400}, now)

	// Drive p-reserved below 30% remaining (80% used) and p-soft / p-metered-soft / p-metered-fb soft-exhausted.
	used80 := 80.0
	used20 := 20.0
	resetW := now.Add(24 * time.Hour)
	r.Quotas = quotaFixture{
		"p-primary":  {Windows: []quota.QuotaWindow{{Name: "Weekly", UsagePct: &used20, ResetAt: &resetW}}},
		"p-reserved": {Windows: []quota.QuotaWindow{{Name: "Weekly", UsagePct: &used80, ResetAt: &resetW}}},
	}
	for _, pid := range []string{"p-soft", "p-metered-soft", "p-metered-fb"} {
		if err := r.Ledger.Record(ledger.UsageEntry{Timestamp: now, PlanID: pid, Model: "m", Status: 200, TotalTokens: 100}); err != nil {
			t.Fatal(err)
		}
	}

	sel := navSelect(t, r, snap, "five-band", "")
	wantOrder := []struct {
		plan string
		band string
	}{
		{"p-primary", api.NavBandPrimary},
		{"p-reserved", api.NavBandReserved},
		{"p-soft", api.NavBandSoftExhausted},
		{"p-fallback", api.NavBandFallback},
		{"p-metered", api.NavBandMetered},
		{"p-metered-soft", api.NavBandMetered},
		{"p-metered-fb", api.NavBandMetered},
	}
	if len(sel.Candidates) != len(wantOrder) {
		t.Fatalf("got %d candidates, want %d: %+v", len(sel.Candidates), len(wantOrder), sel.Decision.Candidates)
	}
	for i, w := range wantOrder {
		c := sel.Candidates[i]
		if c.Plan.ID != w.plan {
			t.Fatalf("rank %d: got plan %s, want %s (%+v)", i, c.Plan.ID, w.plan, sel.Decision.Candidates)
		}
		if c.Nav == nil || c.Nav.Band != w.band {
			t.Fatalf("rank %d (%s): got band %+v, want %s", i, c.Plan.ID, c.Nav, w.band)
		}
	}
	if !sel.Candidates[2].SoftExhausted || !sel.Candidates[2].Nav.SoftExhausted {
		t.Fatalf("p-soft must mark SoftExhausted=true: %+v", sel.Candidates[2].Nav)
	}
	// Metered toll floor (navBillingMeteredTollSec) must be ablated on balanced routes.
	if m := navCandidate(sel, "p-metered", "m"); m.Nav.QuotaTollSec != 0 {
		t.Fatalf("metered toll floor must be ablated on balanced routes, got %.2f", m.Nav.QuotaTollSec)
	}
}

// Cross-route reserve hygiene:
//   - higherPriorityPlans ignores fallback and metered targets.
//   - When reserve > 0 and quota headroom is unobserved or stale, tollSec is clamped >= 0.
func TestNavReserveHygieneIgnoresFallbackMeteredAndSuppressesBlindRebates(t *testing.T) {
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	meteredBilling := &api.PlanBilling{Kind: api.BillingKindPayAsYouGo, Cycle: api.BillingCycleUsage, Allowance: api.BillingAllowanceMetered}
	subBilling := &api.PlanBilling{Kind: api.BillingKindSubscription, Cycle: api.BillingCycleMonthly, Allowance: api.BillingAllowanceRecurring}
	expBilling := &api.PlanBilling{
		Kind: api.BillingKindTokenPass, Cycle: api.BillingCycleOneTime, Allowance: api.BillingAllowanceExpiring,
		ExpiresAt: now.Add(24 * time.Hour).Format(time.RFC3339),
	}

	snap := &config.Snapshot{
		Plans: map[string]*config.Plan{
			"p-sub":     {ID: "p-sub", Billing: subBilling},
			"p-metered": {ID: "p-metered", Billing: meteredBilling},
			"p-fb":      {ID: "p-fb", Billing: subBilling},
			"p-exp":     {ID: "p-exp", Billing: expBilling},
		},
		Routes: []*config.Route{
			{
				ID: "high", Priority: 10,
				Targets: []config.Target{
					{Plan: "p-sub", Model: "m"},
					{Plan: "p-metered", Model: "m"},
					{Plan: "p-fb", Model: "m", Fallback: true},
				},
			},
			{
				ID: "low", Priority: 100,
				Targets: []config.Target{
					{Plan: "p-sub", Model: "m"},
					{Plan: "p-metered", Model: "m"},
					{Plan: "p-fb", Model: "m"},
				},
			},
		},
	}

	shared := higherPriorityPlans(snap, snap.Routes[1])
	if !shared["p-sub"] {
		t.Fatalf("expected p-sub to be reserved by higher-priority route: %+v", shared)
	}
	if shared["p-metered"] {
		t.Fatalf("metered target on higher-priority route must not claim reserve: %+v", shared)
	}
	if shared["p-fb"] {
		t.Fatalf("fallback target on higher-priority route must not claim reserve: %+v", shared)
	}

	// Unobserved quota on a reserved pool suppresses recurring and expiring rebates
	// and flags reserveUnknown without claiming confirmed reservedOverflow.
	r := New(nil, nil, nil, nil)
	if res := r.navQuotaEvalWithOpts(snap.Plans["p-sub"], "", 0.25, false, false, now); res.tollSec != 0 || !res.reserveUnknown || res.reservedOverflow {
		t.Fatalf("unobserved reserved recurring pool must set reserveUnknown and suppress rebate, got %+v", res)
	}
	if res := r.navQuotaEvalWithOpts(snap.Plans["p-exp"], "", 0.25, false, false, now); res.tollSec != 0 || !res.reserveUnknown || res.reservedOverflow {
		t.Fatalf("unobserved reserved expiring pool must set reserveUnknown and suppress rebate, got %+v", res)
	}

	// Stale remote quota on a reserved pool also sets reserveUnknown and suppresses rebates.
	used := 10.0
	soon := now.Add(2 * time.Hour)
	r.Quotas = quotaFixture{"p-sub": {Stale: true, Windows: []quota.QuotaWindow{{Name: "Weekly", UsagePct: &used, ResetAt: &soon}}}}
	if res := r.navQuotaEvalWithOpts(snap.Plans["p-sub"], "", 0.25, false, false, now); res.tollSec != 0 || !res.reserveUnknown || res.reservedOverflow {
		t.Fatalf("stale reserved pool must set reserveUnknown and suppress rebate, got %+v", res)
	}

	// Fresh observed quota clears reserveUnknown and restores the rebate normally.
	r.Quotas = quotaFixture{"p-sub": {Stale: false, Windows: []quota.QuotaWindow{{Name: "Weekly", UsagePct: &used, ResetAt: &soon}}}}
	if res := r.navQuotaEvalWithOpts(snap.Plans["p-sub"], "", 0.25, false, false, now); res.tollSec >= 0 || res.reserveUnknown || res.reservedOverflow {
		t.Fatalf("observed fresh reserved pool should earn rebate in Band 0, got %+v", res)
	}

	// Known exhausted quota on a reserved pool is distinct from unknown/stale.
	used100 := 100.0
	r.Quotas = quotaFixture{"p-sub": {Stale: false, Windows: []quota.QuotaWindow{{Name: "Weekly", UsagePct: &used100, ResetAt: &soon}}}}
	if res := r.navQuotaEvalWithOpts(snap.Plans["p-sub"], "", 0.25, false, false, now); res.reserveUnknown {
		t.Fatalf("known exhausted reserved pool must not be flagged reserveUnknown, got %+v", res)
	}
}

func TestNavUnknownReserveDemotesToBand1AndRecovers(t *testing.T) {
	mkEP := func() map[string]*config.EndpointSpec {
		return map[string]*config.EndpointSpec{
			config.ProtocolAnthropic: {BaseURL: "https://example.invalid/anthropic"},
		}
	}
	mkModel := func() *config.ModelSpec {
		return &config.ModelSpec{
			Endpoints:     []string{config.ProtocolAnthropic},
			Tier:          config.TierStrong,
			ContextWindow: 200000,
			Capabilities:  config.Capabilities{Tools: true},
		}
	}
	subBilling := &api.PlanBilling{Kind: api.BillingKindSubscription, Cycle: api.BillingCycleMonthly, Allowance: api.BillingAllowanceRecurring}
	meteredBilling := &api.PlanBilling{Kind: api.BillingKindPayAsYouGo, Cycle: api.BillingCycleUsage, Allowance: api.BillingAllowanceMetered}

	newFixture := func(t *testing.T) (*Router, *config.Snapshot, time.Time) {
		t.Helper()
		r, snap, now := navPool(t, 8, 8)
		r.Secrets = nil
		snap.Plans = map[string]*config.Plan{
			"p-shared":   {ID: "p-shared", Credential: "k1", Billing: subBilling, Limits: config.LimitsSpec{Concurrency: 8}, Endpoints: mkEP(), Models: map[string]*config.ModelSpec{"m": mkModel()}},
			"p-unshared": {ID: "p-unshared", Credential: "k2", Billing: subBilling, Limits: config.LimitsSpec{Concurrency: 8}, Endpoints: mkEP(), Models: map[string]*config.ModelSpec{"m": mkModel()}},
			"p-soft": {
				ID: "p-soft", Credential: "k3", Billing: subBilling,
				Limits: config.LimitsSpec{
					Concurrency: 8,
					Windows:     []config.WindowSpec{{Name: "Hourly", Duration: "1h", MaxRequests: 1, Mode: "soft"}},
				},
				Endpoints: mkEP(), Models: map[string]*config.ModelSpec{"m": mkModel()},
			},
			"p-fb":      {ID: "p-fb", Credential: "k4", Billing: subBilling, Limits: config.LimitsSpec{Concurrency: 8}, Endpoints: mkEP(), Models: map[string]*config.ModelSpec{"m": mkModel()}},
			"p-metered": {ID: "p-metered", Credential: "k5", Billing: meteredBilling, Limits: config.LimitsSpec{Concurrency: 8}, Endpoints: mkEP(), Models: map[string]*config.ModelSpec{"m": mkModel()}},
		}
		snap.AllPlans = snap.Plans
		snap.Routes = []*config.Route{
			{
				ID: "high", Priority: 10, Family: config.FamilyGenerative,
				Match:   config.RouteMatch{Models: []string{"high"}},
				Policy:  config.RoutePolicy{Preset: config.PresetBalanced},
				Targets: []config.Target{{Plan: "p-shared", Model: "m"}},
			},
			{
				ID: "low", Priority: 100, Family: config.FamilyGenerative,
				Match:  config.RouteMatch{Models: []string{"low"}},
				Policy: config.RoutePolicy{Preset: config.PresetBalanced},
				Targets: []config.Target{
					{Plan: "p-shared", Model: "m"},
					{Plan: "p-unshared", Model: "m"},
					{Plan: "p-soft", Model: "m"},
					{Plan: "p-fb", Model: "m", Fallback: true},
					{Plan: "p-metered", Model: "m"},
				},
			},
		}
		snap.AllRoutes = snap.Routes
		// Make p-shared strictly faster than p-unshared so only Band 1 can keep it behind.
		r.Health.RecordAttempt("p-shared", "m", AttemptMetrics{TTFTMs: 300, GenMs: 1000, OutputTokens: 200}, now)
		r.Health.RecordAttempt("p-unshared", "m", AttemptMetrics{TTFTMs: 4000, GenMs: 1000, OutputTokens: 40}, now)
		if err := r.Ledger.Record(ledger.UsageEntry{Timestamp: now, PlanID: "p-soft", Model: "m", Status: 200, TotalTokens: 100}); err != nil {
			t.Fatal(err)
		}
		return r, snap, now
	}

	t.Run("unobserved shared plan demotes to Band 1 on low route only", func(t *testing.T) {
		r, snap, _ := newFixture(t)
		r.Quotas = quotaFixture{}

		// High route has no reserve requirement: stays Band 0.
		highSel := navSelect(t, r, snap, "high", "")
		hc := navCandidate(highSel, "p-shared", "m")
		if hc.Nav == nil || hc.Nav.Band != api.NavBandPrimary || hc.Nav.ReserveUnknown || hc.Nav.ReservedOverflow {
			t.Fatalf("high route p-shared must stay primary without reserve guard: %+v", hc.Nav)
		}

		// Low route shares p-shared with high: Band 0 p-unshared beats Band 1 p-shared,
		// and p-shared still precedes Band 2 p-soft, Band 3 p-fb, and Band 4 p-metered.
		lowSel := navSelect(t, r, snap, "low", "")
		want := []struct {
			plan string
			band string
		}{
			{"p-unshared", api.NavBandPrimary},
			{"p-shared", api.NavBandReserved},
			{"p-soft", api.NavBandSoftExhausted},
			{"p-fb", api.NavBandFallback},
			{"p-metered", api.NavBandMetered},
		}
		if len(lowSel.Candidates) != len(want) {
			t.Fatalf("got %d candidates, want %d: %+v", len(lowSel.Candidates), len(want), lowSel.Decision.Candidates)
		}
		for i, w := range want {
			c := lowSel.Candidates[i]
			if c.Plan.ID != w.plan || c.Nav == nil || c.Nav.Band != w.band {
				t.Fatalf("rank %d: got (%s, %+v), want (%s, %s)", i, c.Plan.ID, c.Nav, w.plan, w.band)
			}
		}
		sc := navCandidate(lowSel, "p-shared", "m")
		if !sc.Nav.ReserveUnknown || sc.Nav.ReservedOverflow || sc.Nav.QuotaTollSec != 0 {
			t.Fatalf("unobserved p-shared must have ReserveUnknown=true, ReservedOverflow=false, toll=0: %+v", sc.Nav)
		}
	})

	t.Run("stale remote quota demotes to Band 1 even with local window headroom", func(t *testing.T) {
		r, snap, now := newFixture(t)
		snap.Plans["p-shared"].Limits.Windows = []config.WindowSpec{{Name: "Hourly", Duration: "1h", MaxRequests: 100, Mode: "soft"}}
		used10 := 10.0
		soon := now.Add(2 * time.Hour)
		r.Quotas = quotaFixture{
			"p-shared": {Stale: true, Windows: []quota.QuotaWindow{{Name: "Weekly", UsagePct: &used10, ResetAt: &soon}}},
		}
		lowSel := navSelect(t, r, snap, "low", "")
		if lowSel.Candidates[0].Plan.ID != "p-unshared" {
			t.Fatalf("stale p-shared must not beat unshared primary: got %s", lowSel.Candidates[0].Plan.ID)
		}
		sc := navCandidate(lowSel, "p-shared", "m")
		if sc.Nav == nil || sc.Nav.Band != api.NavBandReserved || !sc.Nav.ReserveUnknown || sc.Nav.ReservedOverflow || sc.Nav.QuotaTollSec < 0 {
			t.Fatalf("stale p-shared must be Band 1 ReserveUnknown with non-negative toll: %+v", sc.Nav)
		}
	})

	t.Run("known sufficient and recovery restore Band 0 with rebate", func(t *testing.T) {
		r, snap, now := newFixture(t)
		used20 := 20.0
		soon := now.Add(2 * time.Hour)

		// Start stale -> Band 1.
		r.Quotas = quotaFixture{
			"p-shared": {Stale: true, Windows: []quota.QuotaWindow{{Name: "Weekly", UsagePct: &used20, ResetAt: &soon}}},
		}
		staleSel := navSelect(t, r, snap, "low", "")
		if sc := navCandidate(staleSel, "p-shared", "m"); sc.Nav == nil || sc.Nav.Band != api.NavBandReserved || !sc.Nav.ReserveUnknown {
			t.Fatalf("expected stale p-shared in Band 1: %+v", sc.Nav)
		}

		// Recover to fresh sufficient (80% remaining > 25% reserve) -> Band 0, wins on ETA.
		r.Quotas = quotaFixture{
			"p-shared": {Stale: false, Windows: []quota.QuotaWindow{{Name: "Weekly", UsagePct: &used20, ResetAt: &soon}}},
		}
		freshSel := navSelect(t, r, snap, "low", "")
		if freshSel.Candidates[0].Plan.ID != "p-shared" {
			t.Fatalf("recovered fresh p-shared should lead Band 0 on ETA, got %s", freshSel.Candidates[0].Plan.ID)
		}
		sc := navCandidate(freshSel, "p-shared", "m")
		if sc.Nav == nil || sc.Nav.Band != api.NavBandPrimary || sc.Nav.ReserveUnknown || sc.Nav.ReservedOverflow || sc.Nav.QuotaTollSec >= 0 {
			t.Fatalf("fresh sufficient p-shared must return to Band 0 with rebate: %+v", sc.Nav)
		}
	})

	t.Run("known overflow sets ReservedOverflow not ReserveUnknown", func(t *testing.T) {
		r, snap, now := newFixture(t)
		used80 := 80.0
		// Mid-week reset so tau (~0.43) > r_eff (0.20) => braking toll > 0.
		midWeek := now.Add(72 * time.Hour)
		r.Quotas = quotaFixture{
			"p-shared": {Stale: false, Windows: []quota.QuotaWindow{{Name: "Weekly", UsagePct: &used80, ResetAt: &midWeek}}},
		}
		lowSel := navSelect(t, r, snap, "low", "")
		sc := navCandidate(lowSel, "p-shared", "m")
		if sc.Nav == nil || sc.Nav.Band != api.NavBandReserved || !sc.Nav.ReservedOverflow || sc.Nav.ReserveUnknown || sc.Nav.QuotaTollSec <= 0 {
			t.Fatalf("known overflow p-shared must set ReservedOverflow=true, ReserveUnknown=false, toll>0: %+v", sc.Nav)
		}
	})

	t.Run("known exhausted is hard-rejected in Stage 3", func(t *testing.T) {
		r, snap, now := newFixture(t)
		used100 := 100.0
		soon := now.Add(2 * time.Hour)
		r.Quotas = quotaFixture{
			"p-shared": {Stale: false, Windows: []quota.QuotaWindow{{Name: "Weekly", UsagePct: &used100, ResetAt: &soon}}},
		}
		lowSel := navSelect(t, r, snap, "low", "")
		if sc := navCandidate(lowSel, "p-shared", "m"); sc.Plan != nil {
			t.Fatalf("known exhausted p-shared must be hard-rejected, not eligible: %+v", sc.Nav)
		}
	})

	t.Run("sole unknown reserved candidate does not deadlock", func(t *testing.T) {
		r, snap, _ := newFixture(t)
		snap.Routes[1].Targets = []config.Target{{Plan: "p-shared", Model: "m"}}
		r.Quotas = quotaFixture{}
		lowSel := navSelect(t, r, snap, "low", "")
		if len(lowSel.Candidates) != 1 || lowSel.Candidates[0].Plan.ID != "p-shared" {
			t.Fatalf("sole unknown reserved candidate must remain routable: %+v", lowSel.Decision.Candidates)
		}
		sc := lowSel.Candidates[0]
		if sc.Nav == nil || sc.Nav.Band != api.NavBandReserved || !sc.Nav.ReserveUnknown || sc.Nav.ReservedOverflow {
			t.Fatalf("sole unknown reserved candidate must report Band 1 ReserveUnknown: %+v", sc.Nav)
		}
	})

	t.Run("explicit minRemainingPct with unknown quota demotes to Band 1", func(t *testing.T) {
		r, snap, _ := newFixture(t)
		snap.Routes = []*config.Route{{
			ID: "explicit", Priority: 100, Family: config.FamilyGenerative,
			Match:  config.RouteMatch{Models: []string{"explicit"}},
			Policy: config.RoutePolicy{Preset: config.PresetBalanced},
			Targets: []config.Target{
				{Plan: "p-shared", Model: "m", MinRemainingPct: f64Ptr(25)},
				{Plan: "p-unshared", Model: "m"},
			},
		}}
		snap.AllRoutes = snap.Routes
		r.Quotas = quotaFixture{}
		sel := navSelect(t, r, snap, "explicit", "")
		if sel.Candidates[0].Plan.ID != "p-unshared" {
			t.Fatalf("unshared primary must beat unknown explicit-reserve target, got %s", sel.Candidates[0].Plan.ID)
		}
		sc := navCandidate(sel, "p-shared", "m")
		if sc.Nav == nil || sc.Nav.Band != api.NavBandReserved || !sc.Nav.ReserveUnknown {
			t.Fatalf("explicit reserve with unknown quota must be Band 1 ReserveUnknown: %+v", sc.Nav)
		}
	})
}
