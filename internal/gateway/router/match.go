package router

import (
	"math"
	"time"

	"github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/shared"
)

func chooseEndpoint(rt *config.Route, plan *config.Plan, tgt config.Target, ms *config.ModelSpec, ingressProto string) (string, *config.EndpointSpec, string) {
	fam := rt.EffectiveFamily()
	allowed := func(p string) bool { return ms == nil || len(ms.Endpoints) == 0 || containsStr(ms.Endpoints, p) }
	if tgt.EndpointProtocol != "" {
		if !allowed(tgt.EndpointProtocol) {
			return "", nil, "endpoint protocol not allowed for model"
		}
		ep := plan.Endpoints[tgt.EndpointProtocol]
		if ep == nil {
			return "", nil, "target endpointProtocol not found"
		}
		if fam == config.FamilyGenerative && config.ProtocolFamily(tgt.EndpointProtocol) == config.FamilyDecision {
			return "", nil, "generative route cannot target decision-family endpoint"
		}
		if fam == config.FamilyDecision && config.ProtocolFamily(tgt.EndpointProtocol) != config.FamilyDecision && !rt.Policy.AllowEmulation {
			return "", nil, "decision emulation disabled"
		}
		if tgt.EndpointProtocol != ingressProto && !rt.Policy.CrossProtocolAllowed() {
			return "", nil, "cross-protocol bridging disabled"
		}
		return tgt.EndpointProtocol, ep, ""
	}

	// Prefer native matching protocol if present on the plan.
	if ep := plan.Endpoints[ingressProto]; ep != nil && allowed(ingressProto) && config.ProtocolFamily(ingressProto) == fam {
		return ingressProto, ep, ""
	}
	if fam == config.FamilyDecision {
		if !rt.Policy.CrossProtocolAllowed() {
			return "", nil, "cross-protocol bridging disabled"
		}
		for _, p := range []string{config.ProtocolTypeSafeJev, config.ProtocolOpenAIDecisions, config.ProtocolGeminiDecisions} {
			if ep := plan.Endpoints[p]; ep != nil && allowed(p) {
				return p, ep, ""
			}
		}
		if !rt.Policy.AllowEmulation {
			return "", nil, "no compatible endpoint configured for model"
		}
		for _, p := range []string{config.ProtocolGemini, config.ProtocolOpenAIChat, config.ProtocolOpenAIResponses, config.ProtocolAnthropic} {
			if ep := plan.Endpoints[p]; ep != nil && allowed(p) {
				return p, ep, ""
			}
		}
		return "", nil, "no compatible endpoint"
	}

	if !rt.Policy.CrossProtocolAllowed() {
		return "", nil, "cross-protocol bridging disabled"
	}
	// Deterministic fallback priority across generative protocols.
	for _, p := range []string{config.ProtocolAnthropic, config.ProtocolOpenAIChat, config.ProtocolOpenAIResponses, config.ProtocolGemini} {
		if ep := plan.Endpoints[p]; ep != nil && allowed(p) {
			return p, ep, ""
		}
	}
	return "", nil, "no compatible endpoint configured for model"
}

func checkWebSearch(sig Signals, endpointProto string, ms *config.ModelSpec) string {
	if !sig.NeedWebSearch {
		return ""
	}
	if endpointProto != config.ProtocolAnthropic {
		return "Anthropic Web Search requires an Anthropic endpoint"
	}
	if !ms.Capabilities.WebSearch {
		return "model does not enable Anthropic Web Search"
	}
	return ""
}

func checkCapabilities(sig Signals, ms *config.ModelSpec) string {
	if ms == nil {
		return ""
	}
	caps := ms.Capabilities
	// Vision requires opt-in even when legacy capabilities are unspecified.
	// Web Search is checked separately and does not change those defaults.
	caps.WebSearch = false
	caps.CountTokens = nil
	caps.PromptCache = nil
	if caps == (config.Capabilities{}) {
		if sig.NeedVision {
			return "model does not declare vision capability"
		}
		return ""
	}
	if sig.NeedTools && !caps.Tools {
		return "model lacks tools capability"
	}
	if sig.NeedVision && !caps.Vision {
		return "model lacks vision capability"
	}
	if sig.NeedThinking && !caps.Thinking {
		return "model lacks thinking capability"
	}
	if sig.NeedStructuredOutput && !caps.StructuredOutput {
		return "model lacks structuredOutput capability"
	}
	return ""
}

func effectiveCacheTTL(rt *config.Route, plan *config.Plan, ms *config.ModelSpec) time.Duration {
	if rt != nil && rt.Policy.CacheTTLOverride != "" {
		if d, err := config.ParseDuration(rt.Policy.CacheTTLOverride); err == nil && d > 0 {
			return d
		}
	}
	return ms.EffectiveCacheTTL(plan)
}

func computeCacheGravity(warmPlan, warmModel, candPlan, candModel string, warm SessionCacheEntry, sig Signals, ttl time.Duration, now time.Time) float64 {
	if warmPlan == "" || warmPlan != candPlan || warmModel != candModel {
		return 0.0
	}
	age := now.Sub(warm.LastSuccessAt)
	if age < 0 {
		age = 0
	}
	if age >= ttl {
		return 0.0
	}
	if sig.TurnPhase != PhaseNewUserTurn || warm.WarmPrefixTokens <= 0 {
		return 0.0
	}
	overlap := 1.0
	if warm.WarmPrefixTokens > 0 && sig.EstimatedInputTokens > 0 {
		overlap = clamp01(float64(warm.WarmPrefixTokens) / float64(sig.EstimatedInputTokens))
	}
	freshness := math.Max(0.15, 1.0-float64(age)/float64(ttl))
	return overlap * freshness
}

func computeQualityMatch(ms *config.ModelSpec, demandTier string) float64 {
	score := ms.EffectiveCodingScore()
	diff := config.TierRank(ms.EffectiveTier()) - config.TierRank(demandTier)
	switch {
	case diff == 0:
		return 1.0 + 0.2*score
	case diff > 0:
		return 0.7 + 0.2*score
	default:
		return -1.5
	}
}

type objectiveWeights struct {
	quality  float64
	cache    float64
	quota    float64
	protocol float64
}

// Target weight is a bounded additive bias. Its maximum spread is 2.4,
// below the minimum matched-versus-under-tier quality gap of 2.5 in the
// burn-expiring preset. Scale it down with quality overrides below 1; a zero
// quality weight disables the bias (including strict-failover).
const (
	weightBiasScale = 1.2
	weightBiasMin   = 0.01
	weightBiasMax   = 100.0
)

// targetWeightBias applies the documented target-weight formula. Weights
// outside the schema range are clamped; NaN and the zero value are neutral.
func targetWeightBias(w float64) float64 {
	if math.IsNaN(w) || w <= 0 {
		return 0
	}
	return weightBiasScale * math.Log(clampRange(w, weightBiasMin, weightBiasMax)) / math.Log(weightBiasMax)
}

func effectiveWeights(p config.RoutePolicy) objectiveWeights {
	var w objectiveWeights
	switch p.EffectivePreset() {
	case config.PresetQualityFirst:
		w = objectiveWeights{quality: 2.5, cache: 1.8, quota: 0.6, protocol: 0.2}
	case config.PresetBurnExpiring:
		w = objectiveWeights{quality: 1.0, cache: 1.5, quota: 2.5, protocol: 0.2}
	case config.PresetStrictFailover:
		w = objectiveWeights{quality: 0.0, cache: 1.0, quota: 0.0, protocol: 0.1}
	default: // balanced
		w = objectiveWeights{quality: 1.5, cache: 2.0, quota: 1.2, protocol: 0.3}
	}
	if p.Weights.Quality != nil {
		w.quality = *p.Weights.Quality
	}
	if p.Weights.Cache != nil {
		w.cache = *p.Weights.Cache
	}
	if p.Weights.Quota != nil {
		w.quota = *p.Weights.Quota
	}
	if p.Weights.Protocol != nil {
		w.protocol = *p.Weights.Protocol
	}
	return w
}

// RouteDecision extends the shared trace with per-target routing observations.
type RouteDecision struct {
	shared.RouteDecision
	Urgency string          `json:"urgency"`
	Speed   []SpeedDecision `json:"speed,omitempty"`
}

type SpeedDecision struct {
	Plan       string  `json:"plan"`
	Model      string  `json:"model"`
	TokPerSec  float64 `json:"tokPerSec"`
	TTFTMs     float64 `json:"ttftMs"`
	Adjustment float64 `json:"adjustment"`
}

// Wire returns the fields supported by the shared capture and preview API.
func (d *RouteDecision) Wire() *shared.RouteDecision {
	if d == nil {
		return nil
	}
	return &d.RouteDecision
}

func buildRouteDecision(rt *config.Route, resolution string, sig Signals, demandTier string, semanticUsed bool, warmAgeSec int64, maxGravity float64, cands []Candidate) *RouteDecision {
	speed := make([]SpeedDecision, 0, len(cands))
	items := make([]shared.CandidateDecision, 0, len(cands))
	for _, c := range cands {
		planID := c.Target.Plan
		if c.Plan != nil {
			planID = c.Plan.ID
		}
		if c.Eligible {
			speed = append(speed, SpeedDecision{
				Plan:       planID,
				Model:      c.Target.Model,
				TokPerSec:  c.ModelHealth.OutputTokPerSecEWMA,
				TTFTMs:     c.ModelHealth.TTFTEWMA,
				Adjustment: c.SpeedAdjustment,
			})
		}
		items = append(items, shared.CandidateDecision{
			Plan:           planID,
			Model:          c.Target.Model,
			Protocol:       c.EndpointProto,
			NativeProtocol: c.NativeProtocol,
			Eligible:       c.Eligible,
			RejectReason:   c.RejectReason,
			Scores:         c.Scores,
			Nav:            c.Nav,
		})
	}
	return &RouteDecision{
		Urgency: sig.Urgency,
		Speed:   speed,
		RouteDecision: shared.RouteDecision{
			RouteID:          rt.ID,
			Resolution:       resolution,
			TurnPhase:        sig.TurnPhase,
			SessionKey:       sig.SessionKey,
			DemandTier:       demandTier,
			SemanticTierUsed: semanticUsed,
			CacheWarmAgeSec:  warmAgeSec,
			CacheGravityMax:  maxGravity,
			Candidates:       items,
		},
	}
}

func matchListOrEmpty(patterns []string, val string) bool {
	if len(patterns) == 0 {
		return val == "" || len(patterns) == 0
	}
	return containsStr(patterns, val)
}

func matchModelAny(patterns []string, model string) bool {
	for _, pat := range patterns {
		if pat == "*" || pat == model || wildcardMatch(pat, model) || wildcardMatch(pat, NormalizeModelName(model)) {
			return true
		}
	}
	return false
}

// wildcardMatch matches '*' across all characters (including '/') and '?' as a single character.
func wildcardMatch(pattern, s string) bool {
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

func containsStr(list []string, v string) bool {
	for _, s := range list {
		if s == v {
			return true
		}
	}
	return false
}

func clamp01(v float64) float64 {
	return clampRange(v, 0.0, 1.0)
}

func clampRange(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
