package sim

import (
	"math"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/gateway/quota"
	"github.com/lidessen/crabbro/internal/shared"
	"github.com/lidessen/crabbro/pkg/api"
)

type simWindow struct {
	planID        string
	name          string
	source        string // "scenario" | "config"
	duration      time.Duration
	resetSchedule string
	maxTokens     int64
	maxRequests   int64
	maxUSD        float64
	usedTokens    int64
	usedRequests  int64
	usedUSD       float64
	windowStart   time.Time
	resetAt       time.Time
	expiring      bool
}

func (w *simWindow) usagePct() float64 {
	pct := 0.0
	if w.maxTokens > 0 {
		pct = max(pct, float64(w.usedTokens)*100.0/float64(w.maxTokens))
	}
	if w.maxRequests > 0 {
		pct = max(pct, float64(w.usedRequests)*100.0/float64(w.maxRequests))
	}
	if w.maxUSD > 0 {
		pct = max(pct, w.usedUSD*100.0/w.maxUSD)
	}
	if pct > 100 {
		return 100
	}
	if pct < 0 {
		return 0
	}
	return pct
}

func (w *simWindow) outcome(completed bool) ExpiringWindowOutcome {
	usedRatio := w.usagePct() / 100.0
	used, limit, unit := float64(w.usedTokens), float64(w.maxTokens), "tokens"
	if w.maxUSD > 0 && (w.maxTokens <= 0 || w.usedUSD/w.maxUSD >= usedRatio-1e-9) {
		used, limit, unit = round2(w.usedUSD), round2(w.maxUSD), "usd"
	} else if w.maxRequests > 0 && w.maxTokens <= 0 {
		used, limit, unit = float64(w.usedRequests), float64(w.maxRequests), "requests"
	}
	wastePct := (1.0 - usedRatio) * 100.0
	if wastePct < 0 {
		wastePct = 0
	}
	return ExpiringWindowOutcome{
		Plan:      w.planID,
		Window:    w.name,
		Source:    w.source,
		ResetAt:   w.resetAt.UTC(),
		Completed: completed,
		UsedRatio: round2(usedRatio),
		WastePct:  round2(wastePct),
		Used:      used,
		Limit:     limit,
		Unit:      unit,
	}
}

// simQuotaTracker implements router.Router.Quotas for virtual remote quota
// windows and tracks expiring-window waste across both scenario windows and
// config-declared scheduled windows.
type simQuotaTracker struct {
	mu           sync.Mutex
	now          time.Time
	remote       map[string][]*simWindow // planID -> scenario remote windows
	configTrack  map[string][]*simWindow // planID -> expiring config windows (for waste accounting only; router reads ledger)
	credByPlan   map[string]string
	seeds        map[string]*quota.RemoteQuota
	outcomes     []ExpiringWindowOutcome
	plans        map[string]*config.Plan
}

func newSimQuotaTracker(snap *config.Snapshot, start time.Time, sc *Scenario) *simQuotaTracker {
	t := &simQuotaTracker{
		now:         start.UTC(),
		remote:      make(map[string][]*simWindow),
		configTrack: make(map[string][]*simWindow),
		credByPlan:  make(map[string]string),
		seeds:       make(map[string]*quota.RemoteQuota),
		plans:       make(map[string]*config.Plan),
	}
	if snap != nil {
		for id, p := range snap.Plans {
			if p == nil {
				continue
			}
			t.plans[id] = p
			if ref := p.CredentialRef(); ref != "" {
				t.credByPlan[id] = ref
			}
			for _, ws := range p.Limits.Windows {
				dur := ws.DurationVal()
				if dur <= 0 || (ws.MaxTokens <= 0 && ws.MaxRequests <= 0 && ws.MaxUSD <= 0) {
					continue
				}
				sched := strings.ToLower(strings.TrimSpace(ws.ResetSchedule))
				if sched == "" || sched == "rolling" {
					continue
				}
				winStart, resetAt := simWindowBounds(sched, dur, start.UTC())
				name := ws.Name
				if name == "" {
					name = ws.Duration
				}
				t.configTrack[id] = append(t.configTrack[id], &simWindow{
					planID:        id,
					name:          name,
					source:        "config",
					duration:      dur,
					resetSchedule: sched,
					maxTokens:     ws.MaxTokens,
					maxRequests:   ws.MaxRequests,
					maxUSD:        ws.MaxUSD,
					windowStart:   winStart,
					resetAt:       resetAt,
					expiring:      p.Billing == nil || (!p.Billing.IsRollover() && !p.Billing.IsMetered()),
				})
			}
		}
	}
	if sc != nil {
		for planID, wsList := range sc.InitialWindows {
			for _, iw := range wsList {
				dur := iw.Duration
				if dur <= 0 {
					dur = 5 * time.Hour
				}
				resetAt := iw.ResetAt.UTC()
				if resetAt.IsZero() {
					_, resetAt = simWindowBounds(iw.ResetSchedule, dur, start.UTC())
					if resetAt.IsZero() {
						resetAt = start.UTC().Add(dur)
					}
				}
				t.remote[planID] = append(t.remote[planID], &simWindow{
					planID:        planID,
					name:          iw.Name,
					source:        "scenario",
					duration:      dur,
					resetSchedule: iw.ResetSchedule,
					maxTokens:     iw.MaxTokens,
					maxUSD:        iw.MaxUSD,
					usedTokens:    iw.UsedTokens,
					usedUSD:       iw.UsedUSD,
					windowStart:   resetAt.Add(-dur),
					resetAt:       resetAt,
					expiring:      iw.Expiring,
				})
			}
		}
		for planID, rq := range sc.InitialRemoteQuotas {
			if rq != nil {
				cp := *rq
				t.seeds[planID] = &cp
			}
		}
	}
	return t
}

func simWindowBounds(sched string, dur time.Duration, now time.Time) (start, resetAt time.Time) {
	now = now.UTC()
	switch strings.ToLower(strings.TrimSpace(sched)) {
	case "hourly":
		start = now.Truncate(time.Hour)
		return start, start.Add(time.Hour)
	case "daily":
		y, m, d := now.Date()
		start = time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
		return start, start.Add(24 * time.Hour)
	case "weekly":
		y, m, d := now.Date()
		today := time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
		offset := (int(now.Weekday()) + 6) % 7
		start = today.AddDate(0, 0, -offset)
		return start, start.Add(7 * 24 * time.Hour)
	case "monthly":
		y, m, _ := now.Date()
		start = time.Date(y, m, 1, 0, 0, 0, 0, time.UTC)
		return start, start.AddDate(0, 1, 0)
	case "fixed":
		if dur <= 0 {
			return now, now.Add(time.Hour)
		}
		unix := now.UnixNano()
		rem := unix % int64(dur)
		start = now.Add(-time.Duration(rem))
		return start, start.Add(dur)
	default:
		return now, now.Add(dur)
	}
}

func (t *simQuotaTracker) nextBounds(w *simWindow) (start, resetAt time.Time) {
	start = w.resetAt
	switch strings.ToLower(strings.TrimSpace(w.resetSchedule)) {
	case "monthly":
		return start, start.AddDate(0, 1, 0)
	case "weekly":
		return start, start.Add(7 * 24 * time.Hour)
	case "daily":
		return start, start.Add(24 * time.Hour)
	case "hourly":
		return start, start.Add(time.Hour)
	default:
		if w.duration > 0 {
			return start, start.Add(w.duration)
		}
		return start, start.Add(5 * time.Hour)
	}
}

// Advance rolls over any windows whose resetAt <= now, recording realized waste
// for expiring windows.
func (t *simQuotaTracker) Advance(now time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	now = now.UTC()
	if now.After(t.now) {
		t.now = now
	}
	advanceGroup := func(group map[string][]*simWindow) {
		for _, list := range group {
			for _, w := range list {
				for !w.resetAt.IsZero() && !now.Before(w.resetAt) {
					if w.expiring {
						t.outcomes = append(t.outcomes, w.outcome(true))
					}
					w.usedTokens = 0
					w.usedRequests = 0
					w.usedUSD = 0
					w.windowStart, w.resetAt = t.nextBounds(w)
				}
			}
		}
	}
	advanceGroup(t.remote)
	advanceGroup(t.configTrack)
}

// Deduct records consumption from one routed request across both remote and
// config-tracking windows.
func (t *simQuotaTracker) Deduct(planID string, tokens int64, usd float64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	deductGroup := func(group map[string][]*simWindow) {
		for _, w := range group[planID] {
			w.usedTokens += tokens
			w.usedRequests++
			w.usedUSD += usd
		}
	}
	deductGroup(t.remote)
	deductGroup(t.configTrack)
}

// Get satisfies router.Router.Quotas. It returns nil for plans without scenario
// remote quota windows so config-declared windows are evaluated solely from
// the in-memory ledger.Store (zero double counting).
func (t *simQuotaTracker) Get(key string) (*quota.RemoteQuota, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	planID := key
	if p, _, ok := strings.Cut(key, "/"); ok {
		planID = p
	}
	ws := t.remote[planID]
	seed := t.seeds[planID]
	if len(ws) == 0 && seed == nil {
		return nil, false
	}
	now := t.now
	syncedAt := now
	rq := &quota.RemoteQuota{
		SyncSource: "sim",
		SyncedAt:   &syncedAt,
	}
	if seed != nil {
		*rq = *seed
		rq.SyncSource = "sim"
		rq.SyncedAt = &syncedAt
		rq.Windows = nil
	}
	maxPct := 0.0
	var earliestReset *time.Time
	for _, w := range ws {
		pct := w.usagePct()
		if pct > maxPct {
			maxPct = pct
		}
		remPct := 100.0 - pct
		winDur := w.resetAt.Sub(w.windowStart)
		if winDur <= 0 {
			winDur = w.duration
		}
		elapsedPct := 50.0
		if winDur > 0 {
			elapsedPct = clamp(float64(now.Sub(w.windowStart))*100.0/float64(winDur), 1, 99.9)
		}
		projected := pct
		if elapsedPct > 0 {
			projected = pct * 100.0 / elapsedPct
		}
		status := "on_track"
		switch {
		case pct >= 100:
			status = "exhausted"
		case projected >= 95:
			status = "hot"
		case projected < 60:
			status = "underutilized"
		}
		resetCopy := w.resetAt
		if earliestReset == nil || resetCopy.Before(*earliestReset) {
			rc := resetCopy
			earliestReset = &rc
		}
		pctCopy := round2(pct)
		remCopy := round2(remPct)
		projCopy := round2(min(999.0, projected))
		rq.Windows = append(rq.Windows, quota.QuotaWindow{
			Name:     w.name,
			UsagePct: &pctCopy,
			ResetAt:  &resetCopy,
			Trend: &api.WindowTrend{
				Status:          status,
				WindowHours:     winDur.Hours(),
				ElapsedPct:      round2(elapsedPct),
				RemainingPct:    &remCopy,
				ProjectedEndPct: &projCopy,
			},
		})
	}
	if len(ws) > 0 {
		mp := round2(maxPct)
		rq.UsagePct = &mp
		rq.ResetAt = earliestReset
	}
	return rq, true
}

// Finalize returns all realized expiring-window outcomes plus the overall waste
// percentage. Open windows at simulation end are included only when no reset
// boundary occurred inside the simulation and the window is scenario-tracked
// or expiring within 24h of simEnd.
func (t *simQuotaTracker) Finalize(simEnd time.Time) (wastePct float64, outcomes []ExpiringWindowOutcome) {
	t.Advance(simEnd)
	t.mu.Lock()
	defer t.mu.Unlock()
	outcomes = append([]ExpiringWindowOutcome(nil), t.outcomes...)
	if len(outcomes) == 0 {
		for _, group := range []map[string][]*simWindow{t.remote, t.configTrack} {
			for _, list := range group {
				for _, w := range list {
					if !w.expiring {
						continue
					}
					if w.source == "scenario" || (!w.resetAt.IsZero() && w.resetAt.Sub(simEnd) <= 24*time.Hour) {
						outcomes = append(outcomes, w.outcome(false))
					}
				}
			}
		}
	}
	sort.Slice(outcomes, func(i, j int) bool {
		if outcomes[i].Plan != outcomes[j].Plan {
			return outcomes[i].Plan < outcomes[j].Plan
		}
		if outcomes[i].Window != outcomes[j].Window {
			return outcomes[i].Window < outcomes[j].Window
		}
		return outcomes[i].ResetAt.Before(outcomes[j].ResetAt)
	})
	if len(outcomes) == 0 {
		return 0, nil
	}
	// Weight waste equally across expiring window cycles unless all are zero.
	var sum float64
	for _, o := range outcomes {
		sum += o.WastePct
	}
	return round2(sum / float64(len(outcomes))), outcomes
}

func round2(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return math.Round(v*100) / 100
}

func clamp(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// ComputeWindowUsageRemaining returns the tightest remaining ratio across a
// plan's remote windows (used for floor-breach auditing).
func (t *simQuotaTracker) minRemainingRemote(planID string) (float64, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	ws := t.remote[planID]
	if len(ws) == 0 {
		return 1, false
	}
	minRem := 1.0
	for _, w := range ws {
		rem := clamp(1.0-w.usagePct()/100.0, 0, 1)
		if rem < minRem {
			minRem = rem
		}
	}
	return minRem, true
}

// Unused helper guard for shared.TokenUsage imports when pricing in engine.
var _ = shared.TokenUsage{}
