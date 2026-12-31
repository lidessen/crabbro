package sim

import (
	"net/http"
	"strings"
	"time"

	"github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/gateway/ledger"
	"github.com/lidessen/crabbro/internal/gateway/router"
)

const (
	sessionTurnGap           = 15 * time.Minute
	toolLoopGap              = 45 * time.Second
	defaultEstTokens         = 2000
	defaultOutTokens         = 350
	historicalUnmatchedRoute = "historical-unmatched"
)

// EventsFromUsage converts chronological usage.db rows into replayable Events.
// Retries (is_retry != 0) are dropped so each incoming client request is
// simulated once under the candidate policy instead of double-counting traffic.
// Unmatched historical 403 rows are flagged with HistoricalUnmatched so the
// simulator separates them into their own bucket instead of mixing them into
// policy-caused sim-502s.
func EventsFromUsage(entries []ledger.UsageEntry, snap *config.Snapshot) []Event {
	type sessionSeen struct {
		lastAt time.Time
		count  int
	}
	sessions := make(map[string]sessionSeen)
	events := make([]Event, 0, len(entries))

	for _, e := range entries {
		if e.IsRetry {
			continue
		}
		proto := e.Protocol
		if proto == "" {
			proto = config.ProtocolAnthropic
		}
		fam := config.ProtocolFamily(proto)
		if fam == "" {
			fam = config.FamilyGenerative
		}

		if isHistoricalUnmatched(e) {
			events = append(events, Event{
				ID:                  len(events) + 1,
				Timestamp:           e.Timestamp.UTC(),
				RouteIDHint:         e.RouteID,
				Protocol:            proto,
				Family:              fam,
				RequestedModel:      e.Model,
				Urgency:             router.UrgencyForeground,
				SessionKey:          e.SessionKey,
				HistoricalUnmatched: true,
				ObservedPlan:        e.PlanID,
				ObservedModel:       e.Model,
				ObservedStatus:      e.Status,
				ObservedErrorKind:   e.ErrorKind,
				ObservedTTFTMs:      e.TTFTMs,
				ObservedGenMs:       e.GenMs,
			})
			continue
		}

		urgency := router.UrgencyForeground
		reqModel := e.Model
		if base, ok := strings.CutSuffix(reqModel, ":background"); ok && base != "" && !strings.Contains(base, "/") {
			urgency = router.UrgencyBackground
			reqModel = base
		} else if strings.Contains(strings.ToLower(e.RouteID), "background") || strings.Contains(strings.ToLower(e.ClientID), "background") {
			urgency = router.UrgencyBackground
		}

		profile := ""
		profile, proto, fam, reqModel = reconstructRequest(e.RouteID, reqModel, proto, fam, snap)

		phase := router.PhaseColdStart
		msgCount := 1
		if fam == config.FamilyDecision {
			phase = router.PhaseDecisionCall
		} else if e.SessionKey != "" {
			if prev, ok := sessions[e.SessionKey]; ok && e.Timestamp.Sub(prev.lastAt) <= sessionTurnGap {
				msgCount = prev.count + 1
				if e.Timestamp.Sub(prev.lastAt) <= toolLoopGap && e.CacheReadTokens > 0 {
					phase = router.PhaseToolLoop
				} else {
					phase = router.PhaseNewUserTurn
				}
			}
			sessions[e.SessionKey] = sessionSeen{lastAt: e.Timestamp, count: msgCount}
		}

		estIn := e.InputTokens + e.CacheReadTokens + e.CacheWriteTokens
		if estIn <= 0 {
			estIn = defaultEstTokens
		}
		outToks := e.OutputTokens
		if outToks < 0 {
			outToks = 0
		}
		if outToks == 0 && e.Status >= 200 && e.Status < 300 {
			outToks = defaultOutTokens
		}

		// Preserve model capability hints when the recorded model exists in snap.
		needTools := phase == router.PhaseToolLoop
		needThinking := e.ReasoningTokens > 0
		needStructured := fam == config.FamilyDecision
		if snap != nil && e.PlanID != "" && e.PlanID != ledger.RouterPlanID {
			if p := snap.AllPlans[e.PlanID]; p != nil {
				if ms := p.Models[e.Model]; ms != nil && ms.Capabilities.StructuredOutput && fam == config.FamilyDecision {
					needStructured = true
				}
			}
		}

		events = append(events, Event{
			ID:                   len(events) + 1,
			Timestamp:            e.Timestamp.UTC(),
			RouteIDHint:          e.RouteID,
			Profile:              profile,
			Protocol:             proto,
			Family:               fam,
			RequestedModel:       reqModel,
			Urgency:              urgency,
			SessionKey:           e.SessionKey,
			TurnPhase:            phase,
			MessageCount:         msgCount,
			EstimatedInputTokens: int(estIn),
			InputTokens:          e.InputTokens,
			OutputTokens:         outToks,
			CacheReadTokens:      e.CacheReadTokens,
			CacheWriteTokens:     e.CacheWriteTokens,
			ReasoningTokens:      e.ReasoningTokens,
			ReasoningStreamed:    e.ReasoningStreamed,
			NeedTools:            needTools,
			NeedThinking:         needThinking,
			NeedStructuredOutput: needStructured,
			ObservedPlan:         e.PlanID,
			ObservedModel:        e.Model,
			ObservedStatus:       e.Status,
			ObservedErrorKind:    e.ErrorKind,
			ObservedTTFTMs:       e.TTFTMs,
			ObservedGenMs:        e.GenMs,
		})
	}
	return events
}

func isHistoricalUnmatched(e ledger.UsageEntry) bool {
	if e.Status != http.StatusForbidden || e.RouteID != "" {
		return false
	}
	return e.PlanID == ledger.RouterPlanID || e.PlanID == ""
}

// reconstructRequest maps a recorded usage.db RouteID back to an inbound
// (profile, protocol, family, requestedModel) tuple so replay routes through
// the same direct or named route path rather than feeding resolved upstream
// model names into router.Select.
func reconstructRequest(routeID, reqModel, proto, fam string, snap *config.Snapshot) (outProfile, outProto, outFam, outModel string) {
	outProto, outFam, outModel = proto, fam, reqModel
	routeID = strings.TrimSpace(routeID)
	if routeID == "" {
		return outProfile, outProto, outFam, outModel
	}

	if planID, isDirect := strings.CutPrefix(routeID, "direct:"); isDirect && planID != "" {
		if outModel != "" && !strings.HasPrefix(outModel, planID+"/") {
			outModel = planID + "/" + outModel
		}
		if snap != nil {
			if p := snap.AllPlans[planID]; p != nil && p.Direct != nil && len(p.Direct.Profiles) > 0 && !p.AllowsDirectProfile(outProfile) {
				outProfile = p.Direct.Profiles[0]
			}
		}
		return outProfile, outProto, outFam, outModel
	}

	rt := findRoute(snap, routeID)
	if rt == nil {
		return outProfile, outProto, outFam, outModel
	}
	outModel = canonicalRouteAlias(rt)
	if len(rt.Match.Protocols) > 0 && !containsString(rt.Match.Protocols, outProto) {
		outProto = rt.Match.Protocols[0]
	}
	if len(rt.Match.Profiles) > 0 && !containsString(rt.Match.Profiles, outProfile) {
		outProfile = rt.Match.Profiles[0]
	}
	if rf := rt.EffectiveFamily(); rf == config.FamilyDecision {
		outFam = config.FamilyDecision
	} else if pf := config.ProtocolFamily(outProto); pf != "" {
		outFam = pf
	}
	return outProfile, outProto, outFam, outModel
}

func findRoute(snap *config.Snapshot, routeID string) *config.Route {
	if snap == nil || routeID == "" {
		return nil
	}
	for _, rt := range snap.Routes {
		if rt != nil && rt.ID == routeID {
			return rt
		}
	}
	for _, rt := range snap.AllRoutes {
		if rt != nil && rt.ID == routeID {
			return rt
		}
	}
	return nil
}

// canonicalRouteAlias selects the inbound model string that resolves to rt
// through router.ResolveRoute.
func canonicalRouteAlias(rt *config.Route) string {
	if rt == nil {
		return ""
	}
	var firstLiteral, foldLiteral, firstWild string
	idMatchesWild := false
	for _, pat := range rt.Match.Models {
		if pat == "" || pat == "*" {
			continue
		}
		if pat == rt.ID {
			return rt.ID
		}
		if !strings.ContainsAny(pat, "*?") {
			if firstLiteral == "" {
				firstLiteral = pat
			}
			if foldLiteral == "" && strings.EqualFold(pat, rt.ID) {
				foldLiteral = pat
			}
			continue
		}
		if simWildcardMatch(pat, rt.ID) {
			idMatchesWild = true
		}
		if firstWild == "" {
			firstWild = pat
		}
	}
	if foldLiteral != "" {
		return foldLiteral
	}
	if firstLiteral != "" {
		return firstLiteral
	}
	if idMatchesWild {
		return rt.ID
	}
	if firstWild != "" {
		return strings.NewReplacer("*", "default", "?", "a").Replace(firstWild)
	}
	return rt.ID
}

func simWildcardMatch(pattern, s string) bool {
	pi, si := 0, 0
	starIdx, matchIdx := -1, 0
	for si < len(s) {
		switch {
		case pi < len(pattern) && (pattern[pi] == '?' || pattern[pi] == s[si]):
			pi++
			si++
		case pi < len(pattern) && pattern[pi] == '*':
			starIdx = pi
			matchIdx = si
			pi++
		case starIdx != -1:
			pi = starIdx + 1
			matchIdx++
			si = matchIdx
		default:
			return false
		}
	}
	for pi < len(pattern) && pattern[pi] == '*' {
		pi++
	}
	return pi == len(pattern)
}

func containsString(list []string, v string) bool {
	for _, s := range list {
		if s == v {
			return true
		}
	}
	return false
}
