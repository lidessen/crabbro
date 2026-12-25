package router

import (
	"math"
	"sort"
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
	// Quota toll scales per profile: foreground charges hot windows at a
	// moderate toll that steers fresh traffic away without out-pricing a
	// real speed advantage; background is far more sensitive to rebates for
	// spare/expiring capacity.
	navQuotaTollSec          = 2.0
	navQuotaRebateSec        = 1.0
	navEconomyQuotaTollSec   = 2.0
	navEconomyQuotaRebateSec = 7.0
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
	// Quota pace thresholds shared with the legacy scorer.
	navHotUsagePct = 95.0
	// navExpiryMinRemaining is the usable remaining ratio a window needs to
	// earn an expiry rebate for resetting inside navExpiryHorizon.
	navExpiryMinRemaining = 0.10
	// navRemainingEpsilon absorbs IEEE-754 rounding at exact percentage
	// boundaries (e.g. 90% used must count as exactly 10% remaining).
	navRemainingEpsilon = 1e-9
	navExpiryHorizon    = 24 * time.Hour
	navExpiryBoostMax   = 1.0
	// Conservative floors derived only from explicit plan billing metadata.
	// Unspecified plans contribute 0 so existing routes are unaffected.
	navBillingMeteredPressureFloor = 0.20
	navBillingRecurringSpareFloor  = 0.10
)

// navCost is the in-memory accumulator for one candidate; wire() renders the
// shared breakdown.
type navCost struct {
	profile         string
	congestion      string
	baseETASec      float64
	queueSec        float64
	quotaTollSec    float64
	incidentSec     float64
	crossProtoSec   float64
	priorityBiasSec float64
	cacheSavingSec  float64
	tierGuardSec    float64
	reservationSec  float64
	etaWeight       float64
	totalSec        float64
}

func (n navCost) wire() *shared.NavCostBreakdown {
	return &shared.NavCostBreakdown{
		Profile:          n.profile,
		Congestion:       n.congestion,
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

// navQuotaPace reduces one plan's quota signals into pressure (hot windows
// about to exhaust) and spare (underutilized or expiring capacity), both in
// [0,1]. Provider-reported trends win; per-window ResetAt drives expiry
// rebates for windows resetting soon with usable headroom; the ledger's
// declared windows back plans without quota sync.
func (r *Router) navQuotaPace(plan *config.Plan, ref string, now time.Time) (pressure, spare float64) {
	var activeQuota *quota.RemoteQuota
	if r.Quotas != nil {
		q, _ := r.Quotas.Get(plan.ID + "/" + ref)
		if q == nil || len(q.Windows) == 0 {
			if pq, _ := r.Quotas.Get(plan.ID); pq != nil {
				q = pq
			}
		}
		if q != nil && !q.Stale {
			activeQuota = q
			pressure, spare = remoteQuotaPace(q, now)
		}
	}
	for _, w := range r.computeWindowUsage(plan, now) {
		if w.RemainingRatio <= 0.5 && w.Surplus < 0 {
			if p := clamp01(-w.Surplus); p > pressure {
				pressure = p
			}
		}
		// Only windows with known headroom earn an expiry rebate: a failed or
		// unavailable ledger query falls back to RemainingRatio 1.0 for display
		// but must not grant quota that is not proven available.
		if w.knownHeadroom && w.ResetAt != "" && w.RemainingRatio+navRemainingEpsilon >= navExpiryMinRemaining {
			if resetAt, err := time.Parse(time.RFC3339, w.ResetAt); err == nil {
				if factor := expiryTimeFactor(resetAt, now, navExpiryHorizon); factor > 0 {
					spare = max(spare, factor*w.RemainingRatio)
				}
			}
		}
	}
	return applyBillingNavPace(plan, activeQuota, pressure, spare, now)
}

// applyBillingNavPace folds optional structured plan billing metadata into
// (pressure, spare). Omitted or rollover metadata leaves both unchanged.
func applyBillingNavPace(plan *config.Plan, q *quota.RemoteQuota, pressure, spare float64, now time.Time) (float64, float64) {
	if plan == nil || plan.Billing == nil {
		return pressure, spare
	}
	b := plan.Billing
	if b.IsMetered() {
		return max(pressure, navBillingMeteredPressureFloor), spare
	}
	if b.IsRollover() {
		return pressure, spare
	}
	if q != nil && !q.Stale && (fiveHourExhausted(q) || remoteQuotaExhausted(q)) {
		return pressure, spare
	}
	if b.IsRecurring() && pressure == 0 {
		spare = max(spare, navBillingRecurringSpareFloor)
	}
	if expiry, ok := b.ExpiringDeadline(); ok {
		ratio := remainingUsableRatio(q)
		if ratio+navRemainingEpsilon >= navExpiryMinRemaining {
			sprint := expiryTimeFactor(expiry, now, navExpiryHorizon)
			mild := billingExpiryMildBoost(expiry, now)
			if combined := min(navExpiryBoostMax, sprint+mild); combined > 0 {
				spare = max(spare, combined*ratio)
			}
		}
	}
	return pressure, spare
}

// remoteQuotaPace reads provider-reported windows: hot (status or >= 95%
// usage/projection) builds pressure; underutilized windows, reset coupons,
// and individual windows resetting inside navExpiryHorizon with usable
// remaining capacity build spare.
func remoteQuotaPace(q *quota.RemoteQuota, now time.Time) (pressure, spare float64) {
	if q == nil || q.Stale || fiveHourExhausted(q) {
		return 0, 0
	}
	if q.UsagePct != nil {
		u := clampRange(*q.UsagePct, 0, 100)
		if u >= navHotUsagePct {
			pressure = max(pressure, clamp01((u-90)/10))
		}
		spare = max(spare, clamp01((40-u)/40))
	}
	if q.ResetsRemaining > 0 && q.SoonestResetExpiry != nil {
		if factor := expiryTimeFactor(*q.SoonestResetExpiry, now, navExpiryHorizon); factor > 0 {
			if ratio := remainingUsableRatio(q); ratio > 0.25 {
				spare = max(spare, factor*ratio)
			}
		}
	}
	for _, w := range q.Windows {
		if w.Trend != nil {
			t := w.Trend
			if t.Status == "hot" {
				strength := 1.0
				if t.ProjectedEndPct != nil {
					strength = clamp01((*t.ProjectedEndPct - 90) / 10)
				}
				pressure = max(pressure, strength)
			}
			if t.Status == "underutilized" || (t.ProjectedEndPct != nil && *t.ProjectedEndPct < 60) {
				strength := 1.0
				if t.ProjectedEndPct != nil {
					strength = clamp01((60 - *t.ProjectedEndPct) / 60)
				}
				spare = max(spare, strength)
			}
		}
		if w.UsagePct != nil {
			u := clampRange(*w.UsagePct, 0, 100)
			if u >= navHotUsagePct {
				pressure = max(pressure, clamp01((u-90)/10))
			}
		}
		// A window's own ResetAt grants an expiring rebate only when the
		// provider actually reported headroom: unknown capacity must not earn
		// a full rebate from the legacy 1.0 default.
		if remaining, known := windowKnownRemaining(w); known && w.ResetAt != nil && remaining+navRemainingEpsilon >= navExpiryMinRemaining {
			if factor := expiryTimeFactor(*w.ResetAt, now, navExpiryHorizon); factor > 0 {
				spare = max(spare, factor*remaining)
			}
		}
	}
	return pressure, spare
}

// computeNavCosts attaches a NavCost breakdown to every eligible candidate.
// It runs after the per-candidate scoring loop because the background
// reservation discount needs the cheapest lane ETA across the pool.
func (r *Router) computeNavCosts(cands []Candidate, rt *config.Route, sig Signals, demandTier string, warm SessionCacheEntry, hasWarm bool, now time.Time) {
	if sig.Operation == "count_tokens" {
		return
	}
	profile := NavProfile(sig.Urgency)
	economy := profile == shared.NavProfileEconomy

	navs := make([]navCost, len(cands))
	minETA := math.Inf(1)
	for i := range cands {
		c := &cands[i]
		if !c.Eligible || c.Plan == nil || c.ModelSpec == nil {
			continue
		}
		n := navCost{profile: profile}
		n.baseETASec = navBaseETASec(c.ModelHealth)
		minETA = math.Min(minETA, n.baseETASec)
		load := navLaneLoad(r.Health.InFlight(c.Plan.ID), c.Plan.Limits.Concurrency)
		n.queueSec = navQueueSec(load)
		n.congestion = navCongestion(false, c.ModelHealth.demoted, load, c.ModelHealth.ErrorEWMA)
		n.incidentSec = navIncidentSec(c.ModelHealth)
		pressure, spare := r.navQuotaPace(c.Plan, c.CredentialRef, now)
		tollScale, rebateScale := navQuotaTollSec, navQuotaRebateSec
		if economy {
			tollScale, rebateScale = navEconomyQuotaTollSec, navEconomyQuotaRebateSec
		}
		n.quotaTollSec = tollScale*pressure - rebateScale*spare
		if !c.NativeProtocol && rt.Policy.PreferNative() {
			n.crossProtoSec = navCrossProtocolSec
		}
		n.priorityBiasSec = navPrioritySec(c.Target)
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
	pressure, spare := r.navQuotaPace(plan, plan.CredentialRef(), now)
	toll := navQuotaTollSec*pressure - navQuotaRebateSec*spare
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
		blocked := !hasSecret || !plan.IsEnabled()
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
			IncidentSec:     round2(incident),
			TotalCostSec:    round2(eta + queue + toll + incident),
		})
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
