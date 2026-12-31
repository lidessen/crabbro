package sim

import (
	"fmt"
	"math/rand"
	"sort"
	"strings"
	"time"

	"github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/gateway/router"
)

// ScenarioInfo describes a built-in synthetic stress scenario.
type ScenarioInfo struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

// BuiltinScenarios returns the ordered catalog of built-in stress scenarios.
func BuiltinScenarios() []ScenarioInfo {
	return []ScenarioInfo{
		{
			Name:        "5h-spike",
			Description: "Concentrated 3-hour foreground and background burst that saturates the primary plan 5h window and concurrency lane.",
		},
		{
			Name:        "primary-429-outage",
			Description: "8-hour mixed workload with a sustained HTTP 429 outage and flapping recovery on the primary plan.",
		},
		{
			Name:        "eom-usd-squeeze",
			Description: "End-of-month 3-day squeeze with primary and metered plans starting near monthly USD budget exhaustion.",
		},
		{
			Name:        "expiring-sprint",
			Description: "24-hour trace with an underutilized expiring quota window resetting in 10 hours to measure waste reduction.",
		},
		{
			Name:        "peak-slowdown",
			Description: "6-hour mixed foreground and background workload with a 3x peak-hour slowdown on the primary lane.",
		},
	}
}

// BuildScenario constructs a deterministic Scenario adapted to snap.
// Callers comparing baseline vs candidate should pass the baseline snapshot to
// BuildScenario so both runs replay the exact same trace and faults.
func BuildScenario(name string, snap *config.Snapshot, seed int64, anchor time.Time) (*Scenario, error) {
	if seed == 0 {
		seed = 42
	}
	if anchor.IsZero() {
		anchor = time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)
	}
	anchor = anchor.UTC()
	rng := rand.New(rand.NewSource(seed))

	plans, primaryPlan, secondaryPlan, meteredPlan := pickScenarioPlans(snap)
	if len(plans) == 0 {
		return nil, fmt.Errorf("cannot build scenario %q: no enabled generative plans found", name)
	}
	reqModel, proto := pickRequestTemplate(snap, primaryPlan)

	switch strings.ToLower(strings.TrimSpace(name)) {
	case "5h-spike":
		dur := 6 * time.Hour
		sc := &Scenario{
			Name:           "5h-spike",
			Description:    "Concentrated 3-hour spike saturating the primary plan 5h window and concurrency lane",
			Duration:       dur,
			StartTime:      anchor,
			InitialWindows: map[string][]InitialWindowState{},
		}
		// Give the primary plan a tight 5h window so the spike visibly exhausts
		// and overflows, then resets at +5h.
		sc.InitialWindows[primaryPlan] = []InitialWindowState{
			{
				Name:          "5 hours",
				Duration:      5 * time.Hour,
				ResetSchedule: "fixed",
				MaxTokens:     350_000,
				UsedTokens:    120_000,
				ResetAt:       anchor.Add(5 * time.Hour),
				Expiring:      true,
			},
		}
		if secondaryPlan != "" && secondaryPlan != primaryPlan {
			sc.InitialWindows[secondaryPlan] = []InitialWindowState{
				{
					Name:          "5 hours",
					Duration:      5 * time.Hour,
					ResetSchedule: "fixed",
					MaxTokens:     1_200_000,
					UsedTokens:    100_000,
					ResetAt:       anchor.Add(5 * time.Hour),
					Expiring:      true,
				},
			}
		}
		sc.Events = generateWorkload(rng, anchor, dur, reqModel, proto, 240, func(t time.Time) (bgProb float64, burst bool) {
			elapsed := t.Sub(anchor)
			if elapsed >= 30*time.Minute && elapsed < 3*time.Hour {
				return 0.45, true
			}
			return 0.25, false
		})
		sc.Notes = append(sc.Notes, fmt.Sprintf("scenario 5h-spike bound primary=%s secondary=%s", primaryPlan, fallbackLabel(secondaryPlan)))
		return sc, nil

	case "primary-429-outage":
		dur := 8 * time.Hour
		sc := &Scenario{
			Name:        "primary-429-outage",
			Description: "8-hour mixed workload with a sustained HTTP 429 outage and flapping on the primary plan",
			Duration:    dur,
			StartTime:   anchor,
			Faults: []FaultRule{
				{
					Plan:   primaryPlan,
					Start:  anchor.Add(1 * time.Hour),
					End:    anchor.Add(3 * time.Hour),
					Status: 429,
					Body:   `{"error":{"type":"rate_limit_error","message":"too many requests"}}`,
				},
				{
					Plan:   primaryPlan,
					Start:  anchor.Add(4 * time.Hour),
					End:    anchor.Add(5 * time.Hour),
					Status: 429,
					Body:   `{"error":{"type":"rate_limit_error","message":"too many requests"}}`,
					EveryN: 2,
				},
			},
			Notes: []string{fmt.Sprintf("scenario primary-429-outage injects 429s on plan %s during [1h,3h) and every 2nd attempt in [4h,5h)", primaryPlan)},
		}
		sc.Events = generateWorkload(rng, anchor, dur, reqModel, proto, 200, func(time.Time) (float64, bool) {
			return 0.30, false
		})
		return sc, nil

	case "eom-usd-squeeze":
		// Anchor 2 days before month end so monthly windows are near reset.
		y, m, _ := anchor.Date()
		monthEnd := time.Date(y, m+1, 1, 0, 0, 0, 0, time.UTC)
		start := monthEnd.Add(-48 * time.Hour)
		dur := 48 * time.Hour
		sc := &Scenario{
			Name:           "eom-usd-squeeze",
			Description:    "End-of-month squeeze with primary and metered plans starting near monthly USD cap",
			Duration:       dur,
			StartTime:      start,
			InitialWindows: map[string][]InitialWindowState{},
		}
		// Primary subscription near monthly limit.
		sc.InitialWindows[primaryPlan] = []InitialWindowState{
			{
				Name:          "Monthly",
				Duration:      30 * 24 * time.Hour,
				ResetSchedule: "monthly",
				MaxUSD:        20.0,
				UsedUSD:       18.4,
				ResetAt:       monthEnd,
				Expiring:      true,
			},
		}
		if meteredPlan != "" && meteredPlan != primaryPlan {
			sc.InitialWindows[meteredPlan] = []InitialWindowState{
				{
					Name:          "Monthly",
					Duration:      30 * 24 * time.Hour,
					ResetSchedule: "monthly",
					MaxUSD:        15.0,
					UsedUSD:       13.8,
					ResetAt:       monthEnd,
					Expiring:      false,
				},
			}
		}
		sc.Events = generateWorkload(rng, start, dur, reqModel, proto, 220, func(time.Time) (float64, bool) {
			return 0.40, false
		})
		sc.Notes = append(sc.Notes, fmt.Sprintf("scenario eom-usd-squeeze starts %s at 92%% of monthly USD cap (metered=%s)", primaryPlan, fallbackLabel(meteredPlan)))
		return sc, nil

	case "expiring-sprint":
		dur := 24 * time.Hour
		sc := &Scenario{
			Name:           "expiring-sprint",
			Description:    "24-hour trace with an underutilized expiring quota resetting in 10 hours",
			Duration:       dur,
			StartTime:      anchor,
			InitialWindows: map[string][]InitialWindowState{},
		}
		expiringPlan := primaryPlan
		if secondaryPlan != "" && secondaryPlan != primaryPlan {
			expiringPlan = secondaryPlan
		}
		sc.InitialWindows[expiringPlan] = []InitialWindowState{
			{
				Name:          "Weekly",
				Duration:      7 * 24 * time.Hour,
				ResetSchedule: "weekly",
				MaxTokens:     600_000,
				UsedTokens:    90_000, // 15% used, 85% expiring soon!
				ResetAt:       anchor.Add(10 * time.Hour),
				Expiring:      true,
			},
		}
		if expiringPlan != primaryPlan {
			sc.InitialWindows[primaryPlan] = []InitialWindowState{
				{
					Name:          "Weekly",
					Duration:      7 * 24 * time.Hour,
					ResetSchedule: "weekly",
					MaxTokens:     1_000_000,
					UsedTokens:    650_000,
					ResetAt:       anchor.Add(4 * 24 * time.Hour),
					Expiring:      true,
				},
			}
		}
		sc.Events = generateWorkload(rng, anchor, dur, reqModel, proto, 220, func(time.Time) (float64, bool) {
			return 0.45, false
		})
		sc.Notes = append(sc.Notes, fmt.Sprintf("scenario expiring-sprint marks %s with 85%% remaining expiring in 10h", expiringPlan))
		return sc, nil

	case "peak-slowdown":
		dur := 6 * time.Hour
		sc := &Scenario{
			Name:        "peak-slowdown",
			Description: "6-hour mixed workload with a 3x peak-hour slowdown on the primary plan",
			Duration:    dur,
			StartTime:   anchor,
			Faults: []FaultRule{
				{
					Plan:           primaryPlan,
					Start:          anchor.Add(1 * time.Hour),
					End:            anchor.Add(4 * time.Hour),
					SlowdownFactor: 3.0,
				},
			},
			Notes: []string{fmt.Sprintf("scenario peak-slowdown applies 3.0x latency / 0.33x tok/s slowdown on %s during [1h,4h)", primaryPlan)},
		}
		sc.Events = generateWorkload(rng, anchor, dur, reqModel, proto, 200, func(t time.Time) (float64, bool) {
			elapsed := t.Sub(anchor)
			if elapsed >= 1*time.Hour && elapsed < 4*time.Hour {
				return 0.35, true
			}
			return 0.25, false
		})
		return sc, nil

	default:
		var names []string
		for _, info := range BuiltinScenarios() {
			names = append(names, info.Name)
		}
		return nil, fmt.Errorf("unknown scenario %q (available: %s)", name, strings.Join(names, ", "))
	}
}

func fallbackLabel(s string) string {
	if s == "" {
		return "none"
	}
	return s
}

func pickScenarioPlans(snap *config.Snapshot) (all []string, primary, secondary, metered string) {
	if snap == nil {
		return nil, "", "", ""
	}
	seen := make(map[string]bool)
	// Prefer plans referenced by highest-priority enabled generative routes first.
	for _, rt := range snap.Routes {
		if rt == nil || !rt.IsEnabled() || rt.EffectiveFamily() != config.FamilyGenerative {
			continue
		}
		for _, tgt := range rt.Targets {
			if !tgt.IsEnabled() || seen[tgt.Plan] {
				continue
			}
			p := snap.Plans[tgt.Plan]
			if p == nil {
				continue
			}
			seen[tgt.Plan] = true
			all = append(all, tgt.Plan)
			if p.Billing != nil && p.Billing.IsMetered() {
				if metered == "" {
					metered = tgt.Plan
				}
			}
		}
	}
	// Include any remaining enabled plans sorted deterministically.
	var rest []string
	for id, p := range snap.Plans {
		if p != nil && !seen[id] {
			rest = append(rest, id)
		}
	}
	sort.Strings(rest)
	for _, id := range rest {
		all = append(all, id)
		p := snap.Plans[id]
		if p != nil && p.Billing != nil && p.Billing.IsMetered() && metered == "" {
			metered = id
		}
	}
	if len(all) > 0 {
		primary = all[0]
	}
	for _, id := range all {
		if id != primary && id != metered {
			secondary = id
			break
		}
	}
	if secondary == "" && len(all) > 1 {
		secondary = all[1]
	}
	return all, primary, secondary, metered
}

func pickRequestTemplate(snap *config.Snapshot, primaryPlan string) (model, proto string) {
	proto = config.ProtocolAnthropic
	if snap != nil {
		for _, rt := range snap.Routes {
			if rt == nil || !rt.IsEnabled() || rt.EffectiveFamily() != config.FamilyGenerative {
				continue
			}
			if len(rt.Match.Protocols) > 0 {
				proto = rt.Match.Protocols[0]
			}
			for _, m := range rt.Match.Models {
				if m != "*" && !strings.ContainsAny(m, "*?") {
					return m, proto
				}
			}
			if len(rt.Targets) > 0 {
				return rt.Targets[0].Model, proto
			}
		}
		if p := snap.Plans[primaryPlan]; p != nil {
			var models []string
			for m := range p.Models {
				models = append(models, m)
			}
			sort.Strings(models)
			if len(models) > 0 {
				return models[0], proto
			}
		}
	}
	return "claude-sonnet-4-6", proto
}

func generateWorkload(
	rng *rand.Rand,
	start time.Time,
	dur time.Duration,
	reqModel, proto string,
	count int,
	profile func(time.Time) (bgProb float64, burst bool),
) []Event {
	events := make([]Event, 0, count)
	step := dur / time.Duration(max(1, count))
	sessionCount := 6
	sessions := make([]string, sessionCount)
	sessionTurns := make([]int, sessionCount)
	for i := range sessions {
		sessions[i] = fmt.Sprintf("sim-ses-%d", i+1)
	}

	cur := start
	for i := 0; i < count; i++ {
		if i > 0 {
			_, burst := profile(cur)
			var gap time.Duration
			if burst && i%5 != 0 {
				// Cluster bursts of 5 requests 1-4s apart so AcquireInFlight /
				// ReleaseInFlight overlap realistically and drive queueing.
				gap = time.Duration(1000+rng.Intn(3000)) * time.Millisecond
			} else if burst {
				gap = time.Duration(float64(step) * (0.6 + 0.8*rng.Float64()))
			} else {
				gap = time.Duration(float64(step) * (0.5 + 1.1*rng.Float64()))
			}
			if gap < 50*time.Millisecond {
				gap = 50 * time.Millisecond
			}
			cur = cur.Add(gap)
			if cur.After(start.Add(dur)) {
				cur = start.Add(dur)
			}
		}

		bgProb, _ := profile(cur)
		urgency := router.UrgencyForeground
		if rng.Float64() < bgProb {
			urgency = router.UrgencyBackground
		}

		sIdx := rng.Intn(sessionCount)
		sessionKey := sessions[sIdx]
		sessionTurns[sIdx]++
		turn := sessionTurns[sIdx]
		phase := router.PhaseColdStart
		if turn > 1 {
			if rng.Float64() < 0.35 {
				phase = router.PhaseToolLoop
			} else {
				phase = router.PhaseNewUserTurn
			}
		}

		estIn := 2500 + rng.Intn(6000)
		outTok := int64(250 + rng.Intn(750))
		cacheRead := int64(0)
		if turn > 1 {
			cacheRead = int64(float64(estIn) * 0.65)
		}
		inputTok := int64(estIn) - cacheRead
		if inputTok < 100 {
			inputTok = 100
		}

		events = append(events, Event{
			ID:                   i + 1,
			Timestamp:            cur.UTC(),
			Protocol:             proto,
			Family:               config.ProtocolFamily(proto),
			RequestedModel:       reqModel,
			Urgency:              urgency,
			SessionKey:           sessionKey,
			TurnPhase:            phase,
			MessageCount:         turn,
			EstimatedInputTokens: estIn,
			InputTokens:          inputTok,
			OutputTokens:         outTok,
			CacheReadTokens:      cacheRead,
			CacheWriteTokens:     inputTok / 4,
			ReasoningTokens:      0,
			ReasoningStreamed:    true,
			NeedTools:            phase == router.PhaseToolLoop,
		})
	}
	return events
}
