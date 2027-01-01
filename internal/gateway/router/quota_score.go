package router

import (
	"strings"
	"time"

	"github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/gateway/ledger"
	"github.com/lidessen/crabbro/internal/gateway/quota"
	"github.com/lidessen/crabbro/internal/shared"
)

func (r *Router) computeQuotaScore(plan *config.Plan, now time.Time) (urgency float64, blockedHard bool, blockedSoft bool) {
	urgency, blockedHard, blockedSoft, _, _ = r.computeQuotaScoreWithReset(plan, now)
	return urgency, blockedHard, blockedSoft
}

func (r *Router) computeQuotaScoreWithReset(plan *config.Plan, now time.Time) (urgency float64, blockedHard bool, blockedSoft bool, hardResetAt time.Time, softResetAt time.Time) {
	return summarizeQuotaWindows(r.computeWindowUsage(plan, now), now)
}

// summarizeQuotaWindows computes urgency and local window exhaustion from one
// window snapshot. Hard exhaustion rejects routing and marks navigation
// blocked; soft exhaustion is only a Band 2 ranking signal on balanced routes.
func summarizeQuotaWindows(windows []windowUsage, now time.Time) (urgency float64, blockedHard bool, blockedSoft bool, hardResetAt time.Time, softResetAt time.Time) {
	blockedHard, blockedSoft, hardResetAt, softResetAt = localWindowExhaustion(windows, now)
	if len(windows) == 0 {
		return 0.0, blockedHard, blockedSoft, hardResetAt, softResetAt
	}

	minSurplus := 0.0
	hasDeficit := false
	maxWeightedSurplus := -1e9
	for _, w := range windows {
		if w.Surplus < -0.15 {
			if !hasDeficit || w.Surplus < minSurplus {
				minSurplus = w.Surplus
				hasDeficit = true
			}
		}
		weighted := w.Surplus * (1.0 - 0.5*w.TimeLeftRatio)
		if weighted > maxWeightedSurplus {
			maxWeightedSurplus = weighted
		}
	}
	if hasDeficit {
		return minSurplus, blockedHard, blockedSoft, hardResetAt, softResetAt
	}
	if maxWeightedSurplus > -1e8 {
		return maxWeightedSurplus, blockedHard, blockedSoft, hardResetAt, softResetAt
	}
	return 0.0, blockedHard, blockedSoft, hardResetAt, softResetAt
}

// localWindowExhaustion classifies local ledger/header windows with no
// remaining capacity into hard and soft exhaustion, keeping the latest reset
// time for each class.
func localWindowExhaustion(windows []windowUsage, now time.Time) (blockedHard, blockedSoft bool, hardResetAt, softResetAt time.Time) {
	for _, w := range windows {
		if w.RemainingRatio > 0 {
			continue
		}
		var resetAt time.Time
		if w.ResetAt != "" {
			if t, err := time.Parse(time.RFC3339, w.ResetAt); err == nil && t.After(now) {
				resetAt = t
			}
		}
		if w.Mode == "hard" {
			blockedHard = true
			if resetAt.After(hardResetAt) {
				hardResetAt = resetAt
			}
		} else {
			blockedSoft = true
			if resetAt.After(softResetAt) {
				softResetAt = resetAt
			}
		}
	}
	return blockedHard, blockedSoft, hardResetAt, softResetAt
}

// effectiveRemoteQuota selects the provider snapshot that governs a plan
// credential: a key-scoped snapshot wins over the plan-scoped fallback.
func effectiveRemoteQuota(keyQuota, planQuota *quota.RemoteQuota) *quota.RemoteQuota {
	if keyQuota != nil {
		return keyQuota
	}
	return planQuota
}

// quotaObservation is one consistent read of the provider and local quota
// snapshots for a plan credential. Callers that report both cost and blocking
// state consume the same observation so a single response cannot mix
// observations.
type quotaObservation struct {
	KeyQuota  *quota.RemoteQuota
	PlanQuota *quota.RemoteQuota
	Windows   []windowUsage
}

// observeQuota reads the provider snapshots and local window usage once.
func (r *Router) observeQuota(plan *config.Plan, ref string, now time.Time) quotaObservation {
	var obs quotaObservation
	if plan == nil {
		return obs
	}
	if r != nil && r.Quotas != nil {
		obs.KeyQuota, _ = r.Quotas.Get(plan.ID + "/" + ref)
		obs.PlanQuota, _ = r.Quotas.Get(plan.ID)
	}
	if r != nil {
		obs.Windows = r.computeWindowUsage(plan, now)
	}
	return obs
}

// quotaExhaustion is the single source of truth for quota-driven blocking of
// one plan credential. Routing (scorer.go) and navigation snapshots
// (NavLaneStatuses) both consume this state so they cannot disagree about
// whether a lane is exhausted. KeyQuota and PlanQuota are carried along for
// scorer ranking adjustments without re-querying the quota store.
type quotaExhaustion struct {
	Urgency            float64
	RemoteExhausted    bool
	RemoteResetAt      time.Time
	LocalHardExhausted bool
	LocalHardResetAt   time.Time
	LocalSoftExhausted bool
	LocalSoftResetAt   time.Time
	KeyQuota           *quota.RemoteQuota
	PlanQuota          *quota.RemoteQuota
}

// HardExhausted reports whether routing hard-rejects the lane for quota
// exhaustion. NavLaneStatuses reports congestion=blocked for the same state.
func (q quotaExhaustion) HardExhausted() bool {
	return q.RemoteExhausted || q.LocalHardExhausted
}

// quotaExhaustionFor evaluates provider and local quota exhaustion once using
// the shared classifier.
func (r *Router) quotaExhaustionFor(plan *config.Plan, ref string, now time.Time) quotaExhaustion {
	return quotaExhaustionFromObservation(r.observeQuota(plan, ref, now), now)
}

// quotaExhaustionFromObservation classifies quota exhaustion from one pre-read
// quota observation.
func quotaExhaustionFromObservation(obs quotaObservation, now time.Time) quotaExhaustion {
	out := quotaExhaustion{KeyQuota: obs.KeyQuota, PlanQuota: obs.PlanQuota}
	if q := effectiveRemoteQuota(obs.KeyQuota, obs.PlanQuota); remoteQuotaExhausted(q) {
		out.RemoteExhausted = true
		out.RemoteResetAt = remoteQuotaResetAt(q, now)
	}
	out.Urgency, out.LocalHardExhausted, out.LocalSoftExhausted, out.LocalHardResetAt, out.LocalSoftResetAt =
		summarizeQuotaWindows(obs.Windows, now)
	return out
}

// remoteQuotaExhausted only uses current provider observations, never a
// projection or a stale snapshot, to reject a credential.
func remoteQuotaExhausted(q *quota.RemoteQuota) bool {
	if q == nil || q.Stale {
		return false
	}
	if q.UsagePct != nil && *q.UsagePct >= 100 {
		return true
	}
	for _, w := range q.Windows {
		if (w.UsagePct != nil && *w.UsagePct >= 100) || (w.Trend != nil && w.Trend.Status == "exhausted") {
			return true
		}
	}
	return false
}

const (
	expiryBoostMax            = 0.2
	expiryBoostHorizon        = 24 * time.Hour
	expiryBoostWeekHorizon    = 48 * time.Hour
	billingExpiryMildMax      = 0.05
	billingExpiryMildHorizon  = 30 * 24 * time.Hour
	quotaExhaustedUsagePct    = 99.0
	billingRecurringScoreBias = 0.05
	billingMeteredScoreBias   = -0.05
)

func quotaIsHotOrExhausted(q *quota.RemoteQuota) bool {
	if q == nil || q.Stale {
		return false
	}
	if remoteQuotaExhausted(q) || fiveHourExhausted(q) {
		return true
	}
	if q.UsagePct != nil && *q.UsagePct >= navHotUsagePct {
		return true
	}
	for _, w := range q.Windows {
		if (w.Trend != nil && w.Trend.Status == "hot") || (w.UsagePct != nil && *w.UsagePct >= navHotUsagePct) {
			return true
		}
	}
	return false
}

// billingQuotaAdjustment returns a conservative score adjustment derived from
// optional plan billing metadata. It returns 0 when metadata is absent so
// legacy plans keep identical scores.
func billingQuotaAdjustment(plan *config.Plan, q *quota.RemoteQuota, now time.Time) float64 {
	if plan == nil || plan.Billing == nil {
		return 0
	}
	b := plan.Billing
	if b.IsMetered() {
		return billingMeteredScoreBias
	}
	if b.IsRollover() {
		return 0
	}
	fresh := q
	if fresh != nil && fresh.Stale {
		fresh = nil
	}
	if fresh != nil && (remoteQuotaExhausted(fresh) || fiveHourExhausted(fresh)) {
		return 0
	}
	adj := 0.0
	if b.IsRecurring() && !quotaIsHotOrExhausted(fresh) {
		adj = billingRecurringScoreBias
	}
	if expiry, ok := b.ExpiringDeadline(); ok {
		sprint := expiryBoostMax * expiryTimeFactor(expiry, now, expiryBoostHorizon)
		mild := billingExpiryMildBoost(expiry, now)
		if combined := min(expiryBoostMax, sprint+mild); combined > 0 {
			boost := combined * remainingUsableRatio(fresh)
			if boost > adj {
				adj = boost
			}
		}
	}
	return adj
}

// expiringQuotaBoost scores burnable quota that is about to disappear. It is
// additive on top of QuotaUrgency and scales both by time-to-expiry (closer
// expiry means more urgency) and by remaining usable quota (quota already
// spent cannot be rescued). An exhausted five-hour window always scores zero:
// no amount of priority can burn quota that is not there, and boosting it
// would only starve healthy plans.
func expiringQuotaBoost(q *quota.RemoteQuota, now time.Time) float64 {
	if q == nil || q.Stale || fiveHourExhausted(q) {
		return 0
	}
	boost := 0.0
	if q.ResetsRemaining > 0 && q.SoonestResetExpiry != nil {
		if factor := expiryTimeFactor(*q.SoonestResetExpiry, now, expiryBoostHorizon); factor > 0 {
			if b := expiryBoostMax * factor * remainingUsableRatio(q); b > boost {
				boost = b
			}
		}
	}
	for _, w := range q.Windows {
		if w.ResetAt == nil || w.Trend == nil {
			continue
		}
		horizon := expiryBoostHorizon
		if w.Name == "Weekly" {
			horizon = expiryBoostWeekHorizon
		}
		if expiryTimeFactor(*w.ResetAt, now, horizon) <= 0 {
			continue
		}
		underutilized := w.Trend.Status == "underutilized" || (w.Trend.ProjectedEndPct != nil && *w.Trend.ProjectedEndPct < 60)
		if !underutilized || (w.UsagePct != nil && *w.UsagePct >= quotaExhaustedUsagePct) {
			continue
		}
		factor := expiryTimeFactor(*w.ResetAt, now, horizon)
		if b := expiryBoostMax * factor * windowRemainingRatio(w); b > boost {
			boost = b
		}
	}
	return boost
}

// expiryTimeFactor maps a future expiry onto [0,1]; 0 means outside the
// horizon or already expired.
func expiryTimeFactor(expiry, now time.Time, horizon time.Duration) float64 {
	if horizon <= 0 || !expiry.After(now) {
		return 0
	}
	left := expiry.Sub(now)
	if left > horizon {
		return 0
	}
	return clamp01(1 - float64(left)/float64(horizon))
}

// billingExpiryMildBoost returns the shared mild 30-day rebate for billing
// deadlines: strictly 0 at >= 30 days (and when already expired), ramping
// linearly to billingExpiryMildMax as remaining time approaches 0.
func billingExpiryMildBoost(expiry, now time.Time) float64 {
	return billingExpiryMildMax * expiryTimeFactor(expiry, now, billingExpiryMildHorizon)
}

func isFiveHourWindow(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "5 hours", "5 hour", "5h", "5-hour", "five hour", "five hours", "fivehour":
		return true
	}
	return false
}

// fiveHourUsagePct returns the provider-reported five-hour usage. When the
// provider reports no named windows, the aggregate usage is the only signal.
func fiveHourUsagePct(q *quota.RemoteQuota) (float64, bool) {
	if q == nil {
		return 0, false
	}
	for _, w := range q.Windows {
		if !isFiveHourWindow(w.Name) {
			continue
		}
		if w.UsagePct != nil {
			return clampRange(*w.UsagePct, 0, 100), true
		}
		if w.Trend != nil && w.Trend.RemainingPct != nil {
			return clampRange(100-*w.Trend.RemainingPct, 0, 100), true
		}
	}
	if len(q.Windows) == 0 && q.UsagePct != nil {
		return clampRange(*q.UsagePct, 0, 100), true
	}
	return 0, false
}

// fiveHourExhausted reports whether the plan's five-hour window has no usable
// quota left (the provider's quota_exhausted state).
func fiveHourExhausted(q *quota.RemoteQuota) bool {
	if q == nil {
		return false
	}
	for _, w := range q.Windows {
		if !isFiveHourWindow(w.Name) {
			continue
		}
		if w.Trend != nil && w.Trend.Status == "exhausted" {
			return true
		}
		if w.UsagePct != nil && *w.UsagePct >= quotaExhaustedUsagePct {
			return true
		}
	}
	return len(q.Windows) == 0 && q.UsagePct != nil && *q.UsagePct >= quotaExhaustedUsagePct
}

// remainingUsableRatio returns the fraction of the five-hour window still
// available. Unknown usage is treated as fully available so time-to-expiry
// alone can still break ties.
func remainingUsableRatio(q *quota.RemoteQuota) float64 {
	used, ok := fiveHourUsagePct(q)
	if !ok {
		return 1
	}
	return clamp01((100 - used) / 100)
}

func windowRemainingRatio(w quota.QuotaWindow) float64 {
	switch {
	case w.UsagePct != nil:
		return clamp01((100 - *w.UsagePct) / 100)
	case w.Trend != nil && w.Trend.RemainingPct != nil:
		return clamp01(*w.Trend.RemainingPct / 100)
	case w.Trend != nil && w.Trend.ProjectedEndPct != nil:
		return clamp01((100 - *w.Trend.ProjectedEndPct) / 100)
	default:
		return 1
	}
}

// windowKnownRemaining returns a provider window's remaining-capacity ratio
// only when the provider reported explicit usage or remaining/projection data.
// The default in windowRemainingRatio (1.0) is a legacy tie-breaker, not a
// known headroom estimate.
func windowKnownRemaining(w quota.QuotaWindow) (float64, bool) {
	switch {
	case w.UsagePct != nil:
		return clamp01((100 - *w.UsagePct) / 100), true
	case w.Trend != nil && w.Trend.RemainingPct != nil:
		return clamp01(*w.Trend.RemainingPct / 100), true
	case w.Trend != nil && w.Trend.ProjectedEndPct != nil:
		return clamp01((100 - *w.Trend.ProjectedEndPct) / 100), true
	default:
		return 0, false
	}
}

// windowUsage carries a GatewayWindowUsage plus internal headroom provenance.
// The display RemainingRatio falls back to 1.0 for windows whose usage cannot
// be read, but expiry rebates must only use knownHeadroom.
type windowUsage struct {
	shared.GatewayWindowUsage
	knownHeadroom bool
}

// ComputeWindowUsage calculates current remainingRatio, timeLeftRatio, and surplus
// across all declared quota windows (and Tier-1 header observations) for plan.
func (r *Router) ComputeWindowUsage(plan *config.Plan, now time.Time) []shared.GatewayWindowUsage {
	entries := r.computeWindowUsage(plan, now)
	if entries == nil {
		return nil
	}
	out := make([]shared.GatewayWindowUsage, len(entries))
	for i := range entries {
		out[i] = entries[i].GatewayWindowUsage
	}
	return out
}

func (r *Router) computeWindowUsage(plan *config.Plan, now time.Time) []windowUsage {
	if plan == nil {
		return nil
	}
	var hdr ledger.HeaderSnapshot
	hasHdr := false
	if r.Ledger != nil && r.Ledger.Calibrator != nil {
		hdr, hasHdr = r.Ledger.Calibrator.HeaderQuota(plan.ID, now)
	}

	out := make([]windowUsage, 0, len(plan.Limits.Windows)+1)
	for _, w := range plan.Limits.Windows {
		dur := w.DurationVal()
		if dur <= 0 {
			continue
		}
		since, resetAt, timeLeftRatio := windowBounds(w, dur, now)
		var usedReqs, usedToks int64
		var usedUSD float64
		known := false
		if r.WindowUsage != nil {
			var err error
			if w.MaxTokens > 0 || w.MaxRequests > 0 {
				usedReqs, usedToks, err = r.WindowUsage.WindowTotals(plan.ID, since)
				if err == nil {
					known = true
				}
			}
			if w.MaxUSD > 0 {
				if byModel, usdErr := r.WindowUsage.WindowTokenUsageByModel(plan.ID, since); usdErr == nil {
					usedUSD = planWindowCostUSD(plan, w, byModel)
					known = true
				}
			}
		} else if r.Ledger != nil {
			var err error
			if w.MaxTokens > 0 || w.MaxRequests > 0 {
				usedReqs, usedToks, err = r.Ledger.WindowTotals(plan.ID, since)
				if err == nil {
					known = true
				}
			}
			if w.MaxUSD > 0 {
				if byModel, usdErr := r.Ledger.WindowTokenUsageByModel(plan.ID, since); usdErr == nil {
					usedUSD = planWindowCostUSD(plan, w, byModel)
					known = true
				}
			}
		}
		source := "ledger"
		remRatio := 1.0
		if w.MaxTokens > 0 {
			rem := clamp01(float64(w.MaxTokens-usedToks) / float64(w.MaxTokens))
			if rem < remRatio {
				remRatio = rem
			}
		}
		if w.MaxRequests > 0 {
			rem := clamp01(float64(w.MaxRequests-usedReqs) / float64(w.MaxRequests))
			if rem < remRatio {
				remRatio = rem
			}
		}
		if w.MaxUSD > 0 {
			rem := clamp01((w.MaxUSD - usedUSD) / w.MaxUSD)
			if rem < remRatio {
				remRatio = rem
			}
		}
		// Apply Tier-3 reactive AIMD cap if plan recently hit 429s.
		if r.Ledger != nil && r.Ledger.Calibrator != nil {
			capFactor := r.Ledger.Calibrator.EffectiveCapFactor(plan.ID, now)
			if capFactor < 1.0 {
				remRatio *= capFactor
			}
		}
		// Prefer Tier-1 exact headers for short/live rate-limit windows when stricter.
		if hasHdr && dur <= time.Hour {
			if hdr.HasTokens && hdr.TokensLimit > 0 {
				hRem := clamp01(float64(hdr.TokensRemaining) / float64(hdr.TokensLimit))
				if hRem < remRatio {
					remRatio = hRem
					source = "header"
				}
				known = true
				if !hdr.TokensResetAt.IsZero() && hdr.TokensResetAt.After(now) {
					resetAt = hdr.TokensResetAt
					timeLeftRatio = clampRange(float64(resetAt.Sub(now))/float64(dur), 0.01, 1.0)
				}
			}
		}

		resStr := ""
		if !resetAt.IsZero() {
			resStr = resetAt.UTC().Format(time.RFC3339)
		}
		out = append(out, windowUsage{
			GatewayWindowUsage: shared.GatewayWindowUsage{
				Name:           w.Name,
				Duration:       w.Duration,
				Mode:           w.EffectiveMode(),
				UsedTokens:     usedToks,
				MaxTokens:      w.MaxTokens,
				UsedRequests:   usedReqs,
				MaxRequests:    w.MaxRequests,
				UsedUSD:        round2(usedUSD),
				MaxUSD:         w.MaxUSD,
				RemainingRatio: remRatio,
				TimeLeftRatio:  timeLeftRatio,
				Surplus:        remRatio - timeLeftRatio,
				ResetAt:        resStr,
				Source:         source,
			},
			knownHeadroom: known,
		})
	}

	if len(out) == 0 && hasHdr {
		remRatio := 1.0
		var resetAt time.Time
		if hdr.HasTokens && hdr.TokensLimit > 0 {
			remRatio = clamp01(float64(hdr.TokensRemaining) / float64(hdr.TokensLimit))
			resetAt = hdr.TokensResetAt
		} else if hdr.HasRequests && hdr.RequestsLimit > 0 {
			remRatio = clamp01(float64(hdr.RequestsRemaining) / float64(hdr.RequestsLimit))
			resetAt = hdr.RequestsResetAt
		}
		timeLeftRatio := 0.5
		if !resetAt.IsZero() && resetAt.After(now) {
			timeLeftRatio = clampRange(float64(resetAt.Sub(now))/float64(time.Minute), 0.01, 1.0)
		}
		resStr := ""
		if !resetAt.IsZero() {
			resStr = resetAt.UTC().Format(time.RFC3339)
		}
		out = append(out, windowUsage{
			GatewayWindowUsage: shared.GatewayWindowUsage{
				Name:           "upstream-ratelimit",
				Duration:       "1m",
				Mode:           "soft",
				RemainingRatio: remRatio,
				TimeLeftRatio:  timeLeftRatio,
				Surplus:        remRatio - timeLeftRatio,
				ResetAt:        resStr,
				Source:         "header",
			},
			knownHeadroom: true,
		})
	}
	return out
}

// planWindowCostUSD prices per-model ledger token totals using each model's
// declared pricing table, falling back to the window's default pricing.
func planWindowCostUSD(plan *config.Plan, w config.WindowSpec, byModel map[string]shared.TokenUsage) float64 {
	var total float64
	for model, usage := range byModel {
		var pricing *config.TokenPricing
		if plan != nil {
			if ms := plan.Models[model]; ms != nil && ms.Pricing != nil {
				pricing = ms.Pricing
			}
		}
		if pricing == nil {
			pricing = w.Pricing
		}
		if pricing != nil {
			total += pricing.Cost(usage)
		}
	}
	return total
}

func windowBounds(w config.WindowSpec, dur time.Duration, now time.Time) (since, resetAt time.Time, timeLeftRatio float64) {
	sched := strings.ToLower(strings.TrimSpace(w.ResetSchedule))
	switch sched {
	case "hourly":
		since = now.UTC().Truncate(time.Hour)
		resetAt = since.Add(time.Hour)
		return since, resetAt, clampRange(float64(resetAt.Sub(now))/float64(time.Hour), 0.01, 1.0)
	case "daily":
		y, m, d := now.UTC().Date()
		since = time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
		resetAt = since.Add(24 * time.Hour)
		return since, resetAt, clampRange(float64(resetAt.Sub(now))/float64(24*time.Hour), 0.01, 1.0)
	case "weekly":
		y, m, d := now.UTC().Date()
		today := time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
		offset := (int(now.UTC().Weekday()) + 6) % 7 // Monday start
		since = today.AddDate(0, 0, -offset)
		resetAt = since.Add(7 * 24 * time.Hour)
		return since, resetAt, clampRange(float64(resetAt.Sub(now))/float64(7*24*time.Hour), 0.01, 1.0)
	case "monthly":
		y, m, _ := now.UTC().Date()
		since = time.Date(y, m, 1, 0, 0, 0, 0, time.UTC)
		resetAt = since.AddDate(0, 1, 0)
		return since, resetAt, clampRange(float64(resetAt.Sub(now))/float64(resetAt.Sub(since)), 0.01, 1.0)
	case "fixed":
		step := dur
		unix := now.UTC().UnixNano()
		rem := unix % int64(step)
		since = now.UTC().Add(-time.Duration(rem))
		resetAt = since.Add(step)
		return since, resetAt, clampRange(float64(resetAt.Sub(now))/float64(step), 0.01, 1.0)
	default: // "rolling" or empty
		return now.UTC().Add(-dur), time.Time{}, 0.5
	}
}

// quotaPaceBias lets the tightest hot window override spare capacity
// elsewhere. Bound the effect regardless of how many windows overlap.
func quotaPaceBias(q *quota.RemoteQuota) float64 {
	if q == nil || q.Stale {
		return 0
	}
	var spare, heat float64
	for _, w := range q.Windows {
		t := w.Trend
		if t == nil {
			continue
		}
		switch t.Status {
		case "hot":
			strength := 1.0
			if t.ProjectedEndPct != nil {
				// A window is already hot at 95% projected use.
				strength = clamp01((*t.ProjectedEndPct - 90) / 10)
			}
			heat = max(heat, strength)
		case "underutilized":
			strength := 1.0
			if t.ProjectedEndPct != nil {
				strength = clamp01((60 - *t.ProjectedEndPct) / 60)
			}
			spare = max(spare, strength)
		}
	}
	if heat > 0 {
		return -0.12 * heat
	}
	return 0.12 * spare
}
