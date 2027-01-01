package router

import (
	"math"
	"sort"
	"strings"
	"time"

	"github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/gateway/quota"
	"github.com/lidessen/crabbro/internal/shared"
)

// GPS-style navigation cost model.
//
// Every candidate (plan, model) lane is priced in equivalent travel time in
// seconds (TotalCostSec, lower is better): the free-flow ETA of one output
// turn plus convex queueing for in-flight congestion, a quota toll (or
// rebate) for burning hot (or expiring spare) windows, a decaying incident
// penalty, a small protocol-bridge overhead, a bounded static priority
// tie-breaker, the negative seconds saved by keeping a warm prompt cache in
// its lane, a tier guard that keeps the legacy demand-tier contract, and —
// for background traffic — a fast-lane reservation discount.
//
// The two navigation profiles map onto request urgency:
//
//	fastest  foreground (default): minimize TotalCostSec for fresh traffic.
//	economy  background (`:background`, `X-Crabbro-Urgency: background`):
//	          compress ETA pressure, raise quota-rebate sensitivity, and
//	          reserve fast lanes by discounting lanes that are slower than
//	          the pool's cheapest ETA.
//
// All penalties decay (EWMA half-life, window resets); nothing here is a
// permanent circuit breaker.
const (
	// navNeutralTTFTSec and navNeutralTokPerSec price an unobserved lane.
	navNeutralTTFTSec = neutralTTFTMs / 1000
	// navEstOutputTokens is the typical coding-turn output used to convert
	// observed tok/s into seconds.
	navEstOutputTokens = 500
	// navDefaultLane is the assumed concurrency of a plan without limits.concurrency.
	navDefaultLane = 8
	// navQueueScaleSec is the queue cost of a fully loaded lane. The convex
	// load^2 shape makes concurrent bursts fan out to sibling lanes.
	navQueueScaleSec = 12.0
	// First-principles quota regulation constants:
	//   - Trunk reservation R reserves a default 25% floor of shared plans for
	//     strictly higher-priority routes (overridable via plan limits.reservePct
	//     or per-target minRemainingPct).
	//   - Log shadow price maps bottleneck pace ratio rho = r_eff / tau onto
	//     equivalent seconds:
	//       rho < 1 (overspeed): toll   = min(cap+, -K+ * ln(rho))
	//       rho > 1 (surplus):   rebate = -min(cap-, K- * ln(rho))
	//     Foreground (fastest) brakes strongly against hot windows while keeping
	//     rebates modest so interactive traffic stays snappy; background (economy)
	//     amplifies both braking and surplus soaking.
	navDefaultSharedReserve  = 0.25
	navMinTimeLeftRatio      = 0.01
	navQuotaTollScaleFast    = 4.0
	navQuotaTollCapFast      = 12.0
	navQuotaRebateScaleFast  = 1.0
	navQuotaRebateCapFast    = 4.0
	navQuotaTollScaleEco     = 6.0
	navQuotaTollCapEco       = 18.0
	navQuotaRebateScaleEco   = 4.0
	navQuotaRebateCapEco     = 18.0
	navBillingMeteredTollSec = 0.8
	navBillingMeteredEcoSec  = 1.2
	navBillingRecurRebateSec = 0.3
	navBillingRecurEcoSec    = 0.7
	// navEconomyEtaWeight compresses speed pressure for latency-insensitive work.
	navEconomyEtaWeight = 0.4
	// navEconomyReservationShare values freeing the fast lane for foreground
	// traffic: a background request is discounted by this share of how much
	// slower its lane is than the pool's cheapest ETA.
	navEconomyReservationShare = 0.5
	// navIncidentScaleSec converts the model error EWMA into seconds; the
	// EWMA half-life gives automatic recovery. Deliberately large enough that
	// a clearly failing lane out-prices a warm-cache lane saving.
	navIncidentScaleSec = 30.0
	// navDemotedSec is the extra cost of a temporarily demoted lane
	// after a vendor rejection or forbidden credential.
	navDemotedSec = 12.0
	// navCrossProtocolSec prices GenIR bridging under preferNativeProtocol.
	navCrossProtocolSec = 1.5
	// Priority/weight bias is a bounded tie-breaker: it can settle near-ties
	// but never overrides a real measured difference (ETA gaps, congestion).
	navPrioritySecPerStep = 0.05
	navPriorityCapSec     = 0.5
	navWeightSecScale     = 0.4
	// navCacheLaneSec caps the warm-lane saving: leaving a lane with a warm
	// prefix re-pays the prefill and forfeits subsequent cache hits.
	navCacheLaneSec = 20.0
	// navToolLoopPinSec hard-pins a ToolLoop to its lane (legacy continuity).
	// It is independent of prompt caching: providers without cache support
	// still retain mid-loop continuity.
	navToolLoopPinSec = 60.0
	// Tier guard keeps the legacy demand-tier contract expressible in
	// seconds: an under-tier lane is priced as if it cost this much extra.
	navUnderTierGuardSec = 25.0
	navOverTierGuardSec  = 4.0
	// Congestion classification thresholds (load = inFlight/lane).
	navCongestedLoad  = 0.85
	navModerateLoad   = 0.40
	navCongestedError = 0.40
	navModerateError  = 0.15
	// navSevereIncidentError is the error EWMA at/above which a lane is in a
	// severe incident and forfeits warm-cache and tool-loop continuity savings
	// so healthy sibling lanes take over mid-loop.
	navSevereIncidentError = navCongestedError
	// Quota pace threshold shared with the legacy scorer.
	navHotUsagePct = 95.0
	// navExpiryMinRemaining is the usable remaining ratio a window needs to
	// earn an expiry rebate.
	navExpiryMinRemaining = 0.10
	// navRemainingEpsilon absorbs IEEE-754 rounding at exact percentage
	// boundaries (e.g. 90% used must count as exactly 10% remaining).
	navRemainingEpsilon = 1e-9
	navExpiryHorizon    = 24 * time.Hour
)

// navCost is the in-memory accumulator for one candidate; wire() renders the
// shared breakdown.
type navCost struct {
	profile          string
	congestion       string
	band             string
	baseETASec       float64
	queueSec         float64
	quotaTollSec     float64
	incidentSec      float64
	crossProtoSec    float64
	priorityBiasSec  float64
	cacheSavingSec   float64
	tierGuardSec     float64
	reservationSec   float64
	etaWeight        float64
	totalSec         float64
	paceRatio        float64
	reservePct       float64
	reservedOverflow bool
	reserveUnknown   bool
	softExhausted    bool
}

func (n navCost) wire() *shared.NavCostBreakdown {
	return &shared.NavCostBreakdown{
		Profile:          n.profile,
		Congestion:       n.congestion,
		Band:             n.band,
		BaseETASec:       round2(n.baseETASec),
		QueueSec:         round2(n.queueSec),
		QuotaTollSec:     round2(n.quotaTollSec),
		IncidentSec:      round2(n.incidentSec),
		CrossProtocolSec: round2(n.crossProtoSec),
		PriorityBiasSec:  round2(n.priorityBiasSec),
		CacheSavingSec:   round2(n.cacheSavingSec),
		TierGuardSec:     round2(n.tierGuardSec),
		ReservationSec:   round2(n.reservationSec),
		TotalCostSec:     round2(n.totalSec),
		PaceRatio:        round2(n.paceRatio),
		ReservePct:       round2(n.reservePct),
		ReservedOverflow: n.reservedOverflow,
		ReserveUnknown:   n.reserveUnknown,
		SoftExhausted:    n.softExhausted,
	}
}

func round2(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return math.Round(v*100) / 100
}

// NavProfile maps request urgency onto a navigation profile.
func NavProfile(urgency string) string {
	if urgency == UrgencyBackground {
		return shared.NavProfileEconomy
	}
	return shared.NavProfileFastest
}

// navBaseETASec prices one output turn on a lane: observed TTFT plus the
// observed output rate, both decaying toward neutral defaults as samples age.
func navBaseETASec(h ModelHealthSnapshot) float64 {
	ttftSec := h.TTFTEWMA / 1000
	if h.TTFTEWMA <= 0 {
		ttftSec = navNeutralTTFTSec
	}
	tokPerSec := h.OutputTokPerSecEWMA
	if tokPerSec <= 0 {
		tokPerSec = neutralTokPerSec
	}
	return ttftSec + navEstOutputTokens/tokPerSec
}

// NavLaneLoad returns the live in-flight load fraction of a plan's lane.
func navLaneLoad(inFlight, laneConcurrency int) float64 {
	lane := laneConcurrency
	if lane <= 0 {
		lane = navDefaultLane
	}
	return float64(inFlight) / float64(lane)
}

// navQueueSec applies the convex in-flight queue penalty. At load 0.5 the
// lane is still cheap; near and above capacity the cost explodes, so
// concurrent bursts naturally fan out to sibling lanes (anti-herding).
func navQueueSec(load float64) float64 {
	return navQueueScaleSec * load * load
}

// navCongestionClassifies a lane's live state. Cooling (unroutable) lanes
// are blocked; a demoted lane is at least congested; otherwise the class
// tracks queue load and the error EWMA.
func navCongestion(blocked, demoted bool, load, errorEWMA float64) string {
	switch {
	case blocked:
		return shared.NavCongestionBlocked
	case demoted || load >= navCongestedLoad || errorEWMA >= navCongestedError:
		return shared.NavCongestionCongested
	case load >= navModerateLoad || errorEWMA >= navModerateError:
		return shared.NavCongestionModerate
	default:
		return shared.NavCongestionClear
	}
}

// navIncidentSec prices recent failures. The error EWMA (half-life 5m) and
// the temporary demotion both decay automatically; there is no permanent
// circuit breaker.
func navIncidentSec(h ModelHealthSnapshot) float64 {
	sec := navIncidentScaleSec * h.ErrorEWMA
	if h.demoted {
		sec += navDemotedSec
	}
	return sec
}

// navPrioritySec converts the static target priority (lower value = preferred)
// and the documented target-weight bias into a bounded tie-breaker. The cap
// keeps static configuration from overriding measured congestion differences.
func navPrioritySec(tgt config.Target) float64 {
	sec := clampRange(navPrioritySecPerStep*float64(tgt.Priority), 0, navPriorityCapSec)
	return sec - clampRange(navWeightSecScale*targetWeightBias(tgt.Weight), -navPriorityCapSec, navPriorityCapSec)
}

// navTierGuardSec preserves the legacy demand-tier contract: serving a
// frontier demand with a fast-tier lane is priced like a large detour, an
// over-provisioned lane like a small one.
func navTierGuardSec(ms *config.ModelSpec, demandTier string) float64 {
	diff := config.TierRank(ms.EffectiveTier()) - config.TierRank(demandTier)
	switch {
	case diff < 0:
		return navUnderTierGuardSec
	case diff > 0:
		return navOverTierGuardSec
	default:
		return 0
	}
}

// navQuotaWindow captures one active quota window's normalized state:
// remaining capacity ratio r in [0, 1], remaining time fraction tau in [0.01, 1],
// and whether unused capacity expires at window reset (earning surplus rebates
// when r > tau) vs rolling/rollover capacity (braking & reservation only).
type navQuotaWindow struct {
	rem      float64
	tau      float64
	expiring bool
}

// navQuotaResult is the first-principles quota regulation outcome for one
// (plan, route target) evaluation.
type navQuotaResult struct {
	tollSec          float64
	paceRatio        float64
	reservePct       float64
	reservedOverflow bool
	reserveUnknown   bool
}

// higherPriorityPlans returns the set of plan IDs targeted by any enabled,
// non-fallback, non-metered target on an enabled route with strictly higher
// importance (smaller Route.Priority) than rt.
func higherPriorityPlans(snap *config.Snapshot, rt *config.Route) map[string]bool {
	if snap == nil || rt == nil || len(snap.Routes) <= 1 {
		return nil
	}
	var shared map[string]bool
	for _, other := range snap.Routes {
		if other == nil || !other.IsEnabled() || other.ID == rt.ID {
			continue
		}
		if other.Priority >= rt.Priority {
			continue
		}
		for _, tgt := range other.Targets {
			if !tgt.IsEnabled() || isEmergencyFallbackTarget(tgt) {
				continue
			}
			if p := snap.Plans[tgt.Plan]; p != nil && p.Billing != nil && p.Billing.IsMetered() {
				continue
			}
			if shared == nil {
				shared = make(map[string]bool)
			}
			shared[tgt.Plan] = true
		}
	}
	return shared
}

// effectiveReserveRatio returns the trunk-reservation floor R in [0, 0.95] for
// one candidate target. Priority order:
//  1. Explicit target.minRemainingPct (always applies).
//  2. If the plan is shared with a strictly higher-priority enabled route:
//     plan.limits.reservePct when set, otherwise the 25% default.
//  3. Otherwise 0.
func effectiveReserveRatio(plan *config.Plan, tgt config.Target, sharedWithHigher bool) float64 {
	if tgt.MinRemainingPct != nil {
		return clampRange(*tgt.MinRemainingPct/100.0, 0, 0.95)
	}
	if !sharedWithHigher {
		return 0
	}
	if plan != nil && plan.Limits.ReservePct != nil {
		return clampRange(*plan.Limits.ReservePct/100.0, 0, 0.95)
	}
	return navDefaultSharedReserve
}

// navQuotaShadowPrice converts a dimensionless pace ratio rho = r_eff / tau
// into equivalent seconds using the closed-form logarithmic shadow price.
func navQuotaShadowPrice(rho float64, economy bool) float64 {
	if rho <= 0 || math.IsNaN(rho) || math.IsInf(rho, 0) {
		if economy {
			return navQuotaTollCapEco
		}
		return navQuotaTollCapFast
	}
	if math.Abs(rho-1.0) <= 1e-9 {
		return 0
	}
	if rho < 1.0 {
		scale, capSec := navQuotaTollScaleFast, navQuotaTollCapFast
		if economy {
			scale, capSec = navQuotaTollScaleEco, navQuotaTollCapEco
		}
		return math.Min(capSec, -scale*math.Log(rho))
	}
	scale, capSec := navQuotaRebateScaleFast, navQuotaRebateCapFast
	if economy {
		scale, capSec = navQuotaRebateScaleEco, navQuotaRebateCapEco
	}
	return -math.Min(capSec, scale*math.Log(rho))
}

func windowDurationFromName(name string) time.Duration {
	if isFiveHourWindow(name) {
		return 5 * time.Hour
	}
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "hourly", "1 hour", "1h":
		return time.Hour
	case "daily", "day", "24h", "24 hours":
		return 24 * time.Hour
	case "weekly", "week", "7d":
		return 7 * 24 * time.Hour
	case "monthly", "month", "30d":
		return 30 * 24 * time.Hour
	default:
		return 0
	}
}

// collectRemoteQuotaWindows extracts normalized (r_w, tau_w, expiring) windows
// from a fresh provider quota snapshot. Unknown headroom is skipped.
func collectRemoteQuotaWindows(q *quota.RemoteQuota, now time.Time) []navQuotaWindow {
	if q == nil || q.Stale || fiveHourExhausted(q) {
		return nil
	}
	var out []navQuotaWindow
	for _, w := range q.Windows {
		rem, known := windowKnownRemaining(w)
		if !known {
			continue
		}
		tau := 0.5
		if w.Trend != nil && w.Trend.WindowHours > 0 {
			tau = clampRange(1.0-w.Trend.ElapsedPct/100.0, navMinTimeLeftRatio, 1.0)
		} else if w.ResetAt != nil {
			if dur := windowDurationFromName(w.Name); dur > 0 {
				if w.ResetAt.After(now) {
					tau = clampRange(float64(w.ResetAt.Sub(now))/float64(dur), navMinTimeLeftRatio, 1.0)
				} else {
					tau = navMinTimeLeftRatio
				}
			} else if w.ResetAt.After(now) {
				tau = clampRange(float64(w.ResetAt.Sub(now))/float64(navExpiryHorizon), navMinTimeLeftRatio, 1.0)
			}
		}
		out = append(out, navQuotaWindow{rem: rem, tau: tau, expiring: true})
	}
	if len(q.Windows) == 0 && q.UsagePct != nil {
		rem := clamp01((100 - *q.UsagePct) / 100)
		tau := 0.5
		if q.ResetAt != nil && q.ResetAt.After(now) {
			tau = clampRange(float64(q.ResetAt.Sub(now))/float64(navExpiryHorizon), navMinTimeLeftRatio, 1.0)
		} else if q.ExpiresAt != nil && q.ExpiresAt.After(now) {
			tau = clampRange(float64(q.ExpiresAt.Sub(now))/float64(billingExpiryMildHorizon), navMinTimeLeftRatio, 1.0)
		}
		out = append(out, navQuotaWindow{rem: rem, tau: tau, expiring: true})
	}
	return out
}

// navigationRemoteQuota selects the provider snapshot used for navigation
// cost/pace evaluation. A key-scoped snapshot with windows takes precedence;
// an absent or aggregate-only (windowless) key snapshot falls back to the
// plan-scoped snapshot when present.
func navigationRemoteQuota(keyQuota, planQuota *quota.RemoteQuota) *quota.RemoteQuota {
	if keyQuota == nil || len(keyQuota.Windows) == 0 {
		if planQuota != nil {
			return planQuota
		}
	}
	return keyQuota
}

// navQuotaEval evaluates a plan's quota windows, trunk-reservation floor R,
// expiring billing deadlines, and reset coupons into a single closed-form
// shadow price and overflow flag. Route-independent callers keep the metered
// toll floor enabled.
func (r *Router) navQuotaEval(plan *config.Plan, ref string, reserve float64, economy bool, now time.Time) navQuotaResult {
	return r.navQuotaEvalWithOpts(plan, ref, reserve, economy, true, now)
}

func (r *Router) navQuotaEvalWithOpts(plan *config.Plan, ref string, reserve float64, economy, applyMeteredFloor bool, now time.Time) navQuotaResult {
	return navQuotaEvalFromObservation(plan, r.observeQuota(plan, ref, now), reserve, economy, applyMeteredFloor, now)
}

func navQuotaEvalFromObservation(plan *config.Plan, obs quotaObservation, reserve float64, economy, applyMeteredFloor bool, now time.Time) navQuotaResult {
	res := navQuotaResult{reservePct: reserve * 100}
	if plan == nil {
		return res
	}

	var activeQuota *quota.RemoteQuota
	remoteStale := false
	q := navigationRemoteQuota(obs.KeyQuota, obs.PlanQuota)
	if q != nil {
		if q.Stale {
			remoteStale = true
		} else {
			activeQuota = q
		}
	}

	rollover := plan.Billing != nil && plan.Billing.IsRollover()
	metered := plan.Billing != nil && plan.Billing.IsMetered()

	windows := collectRemoteQuotaWindows(activeQuota, now)
	for _, w := range obs.Windows {
		if !w.knownHeadroom {
			continue
		}
		windows = append(windows, navQuotaWindow{
			rem:      clamp01(w.RemainingRatio),
			tau:      clampRange(w.TimeLeftRatio, navMinTimeLeftRatio, 1.0),
			expiring: w.ResetAt != "",
		})
	}

	hasBottleneck := false
	minRho := math.Inf(1)
	for _, w := range windows {
		expiring := w.expiring && !rollover && !metered
		var rEff float64
		if reserve > 0 && w.rem <= reserve+navRemainingEpsilon {
			res.reservedOverflow = true
			// Inside Band 1 (ReservedOverflow), rank overflow candidates by
			// their actual remaining headroom rather than collapsing to zero.
			rEff = math.Max(w.rem, 0.001)
		} else if reserve > 0 {
			rEff = (w.rem - reserve) / (1.0 - reserve)
		} else {
			rEff = w.rem
		}
		rho := rEff / w.tau
		// A healthy non-expiring (rolling/rollover) window is neutral: it must
		// neither fabricate an expiry rebate nor suppress a genuine expiring
		// sibling window's surplus. Once it begins braking (rho < 1) or enters
		// reservation overflow, it participates in the bottleneck normally.
		if !expiring && !res.reservedOverflow && rho >= 1.0 {
			continue
		}
		// Never grant a surplus rebate when a window is already below the 10%
		// near-exhaustion guard.
		if w.rem+navRemainingEpsilon < navExpiryMinRemaining && rho > 1.0 {
			rho = 1.0
		}
		if !hasBottleneck || rho < minRho {
			minRho = rho
			hasBottleneck = true
		}
	}

	exhausted := activeQuota != nil && (fiveHourExhausted(activeQuota) || remoteQuotaExhausted(activeQuota))

	// Cross-route reserve hygiene: when a candidate needs a reserve floor
	// (reserve > 0) and quota headroom is unobserved or stale (with no
	// confirmed exhaustion or reserve overflow), demote it to Band 1
	// (reserved) instead of granting Band 0 primary priority blind. Any known
	// braking toll (e.g., from a fresh local window) is preserved while
	// rebates are suppressed.
	if reserve > 0 && !exhausted && !res.reservedOverflow && (len(windows) == 0 || remoteStale) {
		res.reserveUnknown = true
	}

	// Expiring reset coupons boost surplus only when no real window is braking
	// or inside its reservation buffer, and headroom is known fresh.
	if activeQuota != nil && !exhausted && !res.reservedOverflow && !res.reserveUnknown && !metered && !rollover &&
		activeQuota.ResetsRemaining > 0 && activeQuota.SoonestResetExpiry != nil &&
		(!hasBottleneck || minRho >= 1.0) {
		if left := activeQuota.SoonestResetExpiry.Sub(now); left > 0 && left < navExpiryHorizon {
			if rem := remainingUsableRatio(activeQuota); rem > 0.25 {
				tau := clampRange(float64(left)/float64(navExpiryHorizon), navMinTimeLeftRatio, 1.0)
				if couponRho := rem / tau; !hasBottleneck || couponRho > minRho {
					minRho = couponRho
					hasBottleneck = true
				}
			}
		}
	}

	// Structured billing metadata:
	//   - metered: never earns a rebate, always pays a conservative toll floor.
	//   - expiring deadline (< 30d) with >= 10% usable headroom: contributes an
	//     expiring time-fraction pace ratio (braking windows still dominate).
	//   - recurring subscription with healthy/unreported quota: modest rebate floor.
	if plan.Billing != nil && !rollover {
		b := plan.Billing
		if !metered && !exhausted && !res.reservedOverflow && !res.reserveUnknown {
			if expiry, ok := b.ExpiringDeadline(); ok {
				if left := expiry.Sub(now); left > 0 && left < billingExpiryMildHorizon {
					rem := remainingUsableRatio(activeQuota)
					if rem+navRemainingEpsilon >= navExpiryMinRemaining {
						tau := clampRange(float64(left)/float64(billingExpiryMildHorizon), navMinTimeLeftRatio, 1.0)
						expRho := rem / tau
						if !hasBottleneck {
							minRho = expRho
							hasBottleneck = true
						} else if minRho >= 1.0 && expRho > minRho {
							minRho = expRho
						}
					}
				}
			}
		}
	}

	if hasBottleneck {
		res.paceRatio = minRho
		res.tollSec = navQuotaShadowPrice(minRho, economy)
	}

	if metered {
		if applyMeteredFloor {
			floor := navBillingMeteredTollSec
			if economy {
				floor = navBillingMeteredEcoSec
			}
			if res.tollSec < floor {
				res.tollSec = floor
			}
		}
		if res.reserveUnknown && res.tollSec < 0 {
			res.tollSec = 0
		}
		return res
	}

	if plan.Billing != nil && plan.Billing.IsRecurring() && !rollover && !exhausted && !res.reservedOverflow && !res.reserveUnknown &&
		(!hasBottleneck || minRho >= 1.0) {
		rebate := -navBillingRecurRebateSec
		if economy {
			rebate = -navBillingRecurEcoSec
		}
		if res.tollSec > rebate {
			res.tollSec = rebate
		}
	}

	// Cross-route reserve hygiene: never grant rebates on shared reserved pools
	// when quota headroom is unobserved or stale so they are not drained blind.
	if res.reserveUnknown && res.tollSec < 0 {
		res.tollSec = 0
	}

	return res
}

// computeNavCosts attaches a NavCost breakdown to every eligible candidate.
// It runs after the per-candidate scoring loop because the background
// reservation discount needs the cheapest lane ETA across the pool.
func (r *Router) computeNavCosts(snap *config.Snapshot, cands []Candidate, rt *config.Route, sig Signals, demandTier string, warm SessionCacheEntry, hasWarm bool, now time.Time) {
	if sig.Operation == "count_tokens" {
		return
	}
	profile := NavProfile(sig.Urgency)
	economy := profile == shared.NavProfileEconomy
	balanced := rt.Policy.EffectivePreset() == config.PresetBalanced
	sharedHigher := higherPriorityPlans(snap, rt)

	navs := make([]navCost, len(cands))
	minETA := math.Inf(1)
	for i := range cands {
		c := &cands[i]
		if !c.Eligible || c.Plan == nil || c.ModelSpec == nil {
			continue
		}
		n := navCost{profile: profile, softExhausted: c.SoftExhausted}
		n.baseETASec = navBaseETASec(c.ModelHealth)
		minETA = math.Min(minETA, n.baseETASec)
		load := navLaneLoad(r.Health.InFlight(c.Plan.ID), c.Plan.Limits.Concurrency)
		n.queueSec = navQueueSec(load)
		n.congestion = navCongestion(false, c.ModelHealth.demoted, load, c.ModelHealth.ErrorEWMA)
		n.incidentSec = navIncidentSec(c.ModelHealth)
		reserve := effectiveReserveRatio(c.Plan, c.Target, sharedHigher[c.Plan.ID])
		qRes := r.navQuotaEvalWithOpts(c.Plan, c.CredentialRef, reserve, economy, !balanced, now)
		n.quotaTollSec = qRes.tollSec
		n.paceRatio = qRes.paceRatio
		n.reservePct = qRes.reservePct
		n.reservedOverflow = qRes.reservedOverflow
		n.reserveUnknown = qRes.reserveUnknown
		if balanced {
			n.band = navBandName(navCandidateBandFor(*c, n.reservedOverflow || n.reserveUnknown))
		}
		if !c.NativeProtocol && rt.Policy.PreferNative() {
			n.crossProtoSec = navCrossProtocolSec
		}
		if !balanced {
			n.priorityBiasSec = navPrioritySec(c.Target)
		}
		n.tierGuardSec = navTierGuardSec(c.ModelSpec, demandTier)
		warmLane := hasWarm &&
			(warm.LastProtocol == "" || warm.LastProtocol == c.EndpointProto) &&
			(warm.LastCredentialRef == "" || warm.LastCredentialRef == c.CredentialRef)
		if warmLane {
			ttl := effectiveCacheTTL(rt, c.Plan, c.ModelSpec)
			// A lane in a severe incident or demoted forfeits its lane-keeping
			// savings (just like the legacy scorer's demotion health penalty),
			// so a failing session reroutes to a healthy sibling even from a
			// ToolLoop; ordinary congestion still keeps the warm lane.
			severe := c.ModelHealth.demoted || c.ModelHealth.ErrorEWMA >= navSevereIncidentError
			if !severe && msAllowsCache(c.ModelSpec) {
				gravity := computeCacheGravity(warm.LastPlan, warm.LastModel, c.Plan.ID, c.Target.Model, warm, sig, ttl, now)
				n.cacheSavingSec = -navCacheLaneSec * gravity
			}
			// ToolLoop continuity is independent of prompt-cache capability:
			// non-cached providers still keep mid-loop continuity unless the
			// lane is demoted or in a severe incident.
			if !severe && sig.TurnPhase == PhaseToolLoop && warm.LastPlan == c.Plan.ID && warm.LastModel == c.Target.Model &&
				now.Sub(warm.LastSuccessAt) < ttl {
				n.cacheSavingSec -= navToolLoopPinSec
			}
		}
		if economy {
			n.etaWeight = navEconomyEtaWeight
		} else {
			n.etaWeight = 1
		}
		navs[i] = n
	}
	if math.IsInf(minETA, 1) {
		return
	}
	for i := range cands {
		c := &cands[i]
		if !c.Eligible || c.Plan == nil {
			continue
		}
		n := navs[i]
		if economy {
			n.reservationSec = -navEconomyReservationShare * math.Max(0, n.baseETASec-minETA)
		}
		n.totalSec = n.etaWeight*n.baseETASec +
			n.queueSec + n.quotaTollSec + n.incidentSec +
			n.crossProtoSec + n.priorityBiasSec + n.cacheSavingSec +
			n.tierGuardSec + n.reservationSec
		c.Nav = n.wire()
	}
}

// msAllowsCache reports whether the model can hold a prompt cache at all.
func msAllowsCache(ms *config.ModelSpec) bool {
	return ms != nil && ms.AllowsPromptCache()
}

// NavLaneStatuses returns the route-independent navigation snapshot of every
// model lane on a plan for `gateway plans`: free-flow ETA plus live queue,
// quota toll, and incident cost under the fastest profile.
func (r *Router) NavLaneStatuses(plan *config.Plan, hasSecret bool, now time.Time) []shared.GatewayPlanNavLane {
	if r == nil || plan == nil || len(plan.Models) == 0 {
		return nil
	}
	quotaObs := r.observeQuota(plan, plan.CredentialRef(), now)
	qRes := navQuotaEvalFromObservation(plan, quotaObs, 0, false, true, now)
	quotaState := quotaExhaustionFromObservation(quotaObs, now)
	toll := qRes.tollSec
	inFlight := 0
	if r.Health != nil {
		inFlight = r.Health.InFlight(plan.ID)
	}
	load := navLaneLoad(inFlight, plan.Limits.Concurrency)
	queue := navQueueSec(load)

	models := make([]string, 0, len(plan.Models))
	for m := range plan.Models {
		models = append(models, m)
	}
	sort.Strings(models)
	out := make([]shared.GatewayPlanNavLane, 0, len(models))
	for _, m := range models {
		ms := plan.Models[m]
		if ms == nil {
			continue
		}
		var h ModelHealthSnapshot
		blocked := !hasSecret || !plan.IsEnabled() || quotaState.HardExhausted()
		if r.Health != nil {
			h = r.Health.ModelSnapshot(plan.ID, m, now)
			blocked = blocked ||
				r.Health.IsQuotaBlocked(plan.ID, plan.CredentialRef()) ||
				r.Health.IsKeyDisabled(plan.ID, plan.CredentialRef()) ||
				r.Health.IsModelCooling(plan.ID, m, now) ||
				r.Health.IsKeyCooling(plan.ID, plan.CredentialRef(), now) ||
				r.Health.IsKeyModelCooling(plan.ID, plan.CredentialRef(), m, now)
		}
		congestion := navCongestion(blocked, h.demoted, load, h.ErrorEWMA)
		if blocked, _, _ := r.Health.IsPlanCooling(plan.ID, now); blocked {
			congestion = shared.NavCongestionBlocked
		}
		incident := navIncidentSec(h)
		eta := navBaseETASec(h)
		lane := plan.Limits.Concurrency
		if lane <= 0 {
			lane = navDefaultLane
		}
		out = append(out, shared.GatewayPlanNavLane{
			Model:           m,
			Congestion:      congestion,
			InFlight:        inFlight,
			LaneConcurrency: lane,
			BaseETASec:      round2(eta),
			QueueSec:        round2(queue),
			QuotaTollSec:    round2(toll),
			PaceRatio:       round2(qRes.paceRatio),
			IncidentSec:     round2(incident),
			TotalCostSec:    round2(eta + queue + toll + incident),
		})
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
