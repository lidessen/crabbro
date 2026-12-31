package sim

import (
	"strings"
	"time"

	"github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/gateway/ledger"
	"github.com/lidessen/crabbro/internal/gateway/router"
)

const (
	sessionTurnGap   = 15 * time.Minute
	toolLoopGap      = 45 * time.Second
	defaultEstTokens = 2000
	defaultOutTokens = 350
)

// EventsFromUsage converts chronological usage.db rows into replayable Events.
// Retries (is_retry != 0) are dropped so each incoming client request is
// simulated once under the candidate policy instead of double-counting traffic.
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

		urgency := router.UrgencyForeground
		reqModel := e.Model
		if base, ok := strings.CutSuffix(reqModel, ":background"); ok && base != "" && !strings.Contains(base, "/") {
			urgency = router.UrgencyBackground
			reqModel = base
		} else if strings.Contains(strings.ToLower(e.RouteID), "background") || strings.Contains(strings.ToLower(e.ClientID), "background") {
			urgency = router.UrgencyBackground
		}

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
