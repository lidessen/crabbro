package router

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/gateway/ir"
	"github.com/lidessen/crabbro/internal/gateway/ledger"
	"github.com/lidessen/crabbro/internal/gateway/media"
	"github.com/lidessen/crabbro/internal/gateway/protocol"
	"github.com/lidessen/crabbro/internal/gateway/provider"
	"github.com/lidessen/crabbro/internal/gateway/quota"
	"github.com/lidessen/crabbro/internal/secret"
	"github.com/lidessen/crabbro/internal/shared"
)

type hopDepthCtxKey struct{}

// WithHopDepth stores the internal routing recursion depth on ctx.
func WithHopDepth(ctx context.Context, depth int) context.Context {
	return context.WithValue(ctx, hopDepthCtxKey{}, depth)
}

// HopDepth returns the current routing recursion depth (0 for external client requests).
func HopDepth(ctx context.Context) int {
	if ctx == nil {
		return 0
	}
	if d, ok := ctx.Value(hopDepthCtxKey{}).(int); ok {
		return d
	}
	return 0
}

// DecisionCaller invokes an internal decision route without importing internal/gateway.
type DecisionCaller func(ctx context.Context, routeID string, req *ir.DecisionRequest) (*ir.DecisionResponse, error)

// Candidate represents one ranked target produced by Router.Select.
type Candidate struct {
	CredentialRef   string
	Target          config.Target
	Plan            *config.Plan
	Endpoint        *config.EndpointSpec
	EndpointProto   string
	ModelSpec       *config.ModelSpec
	NativeProtocol  bool
	DecisionMode    string // native | emulated (when family == decision)
	Calibrated      bool
	ModelHealth     ModelHealthSnapshot
	SpeedAdjustment float64
	Scores          shared.CandidateScores
	Nav             *shared.NavCostBreakdown
	Eligible        bool
	SoftExhausted   bool
	RejectReason    string

	rejectKind           rejectKind
	retryAt              time.Time
	estimatedInputTokens int
	contextWindowLimit   int
}

type rejectKind uint8

const (
	rejectKindNone rejectKind = iota
	rejectKindDisabled
	rejectKindQuotaExhausted
	rejectKindRateLimitCooldown
	rejectKindUnavailable
	rejectKindUpstreamUnavailable
	rejectKindFamilyExcluded
	rejectKindContextWindow
	rejectKindAccessDenied
	rejectKindOther
)

const sessionTelemetryMaxAge = 30 * time.Minute

// CodecTarget provides the minimal translation descriptor for a routed candidate.
func (c Candidate) CodecTarget() (string, string, map[string]any) {
	var extra map[string]any
	if c.ModelSpec != nil {
		extra = c.ModelSpec.ExtraBody
	}
	return c.EndpointProto, c.Target.Model, extra
}

// CodecProvider identifies a configured vendor across plans and credentials.
func (c Candidate) CodecProvider() string {
	if c.Plan == nil {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(c.Plan.Provider))
}

// CodecOrigin provides signature provenance without exposing credentials.
func (c Candidate) CodecOrigin() (string, string, string, string) {
	var planID, baseURL string
	if c.Plan != nil {
		planID = c.Plan.ID
	}
	if c.Endpoint != nil {
		baseURL = c.Endpoint.BaseURL
	}
	return planID, baseURL, c.EndpointProto, c.Target.Model
}

// CanonicalModelFamily returns the canonical served model family for this candidate.
func (c Candidate) CanonicalModelFamily() string {
	return c.ModelSpec.CanonicalModelFamily()
}

// Selection is the explainable routing plan returned by Router.Select.
type Selection struct {
	Route            *config.Route
	Signals          Signals
	DemandTier       string
	SemanticTierUsed bool
	CacheWarmAgeSec  int64
	CacheGravityMax  float64
	Candidates       []Candidate // eligible candidates sorted descending by Score
	AllEvaluated     []Candidate // includes rejected candidates for trace/preview
	Decision         *RouteDecision
}

// Router implements the 4-stage Cache × Quota × Quality route selector.
type Router struct {
	Providers *provider.Registry
	Secrets   *secret.Store
	Sessions  *SessionCacheStore
	Health    *HealthStore
	Ledger    *ledger.Store
	// ServedFamilies aggregates successful generative telemetry by X-Crabbro-Session.
	ServedFamilies *ServedFamilyStore
	// WindowUsage optionally overrides Ledger window-usage queries (e.g. for
	// fast O(log N) in-memory offline simulation without SQLite scans).
	WindowUsage interface {
		WindowTotals(planID string, since time.Time) (requests int64, tokens int64, err error)
		WindowTokenUsageByModel(planID string, since time.Time) (map[string]shared.TokenUsage, error)
	}
	Quotas interface {
		Get(string) (*quota.RemoteQuota, bool)
	}
	DecisionCaller DecisionCaller
	Now            func() time.Time
}

// New creates a Router wired to shared state stores.
func New(secrets *secret.Store, sessions *SessionCacheStore, health *HealthStore, ldg *ledger.Store) *Router {
	return &Router{
		Secrets:        secrets,
		Sessions:       sessions,
		Health:         health,
		Ledger:         ldg,
		ServedFamilies: NewServedFamilyStore(),
		Now:            time.Now,
	}
}

func (r *Router) now() time.Time {
	if r != nil && r.Now != nil {
		return r.Now().UTC()
	}
	return time.Now().UTC()
}

const (
	ResolutionOverride = "override"
	ResolutionExplicit = "explicit"
	ResolutionDirect   = "direct"
	ResolutionFallback = "fallback"
)

func isEmergencyFallbackTarget(tgt config.Target) bool {
	return tgt.IsFallback()
}

func isMeteredCandidate(c Candidate) bool {
	return c.Plan != nil && c.Plan.Billing != nil && c.Plan.Billing.IsMetered()
}

// ErrAccessDenied indicates the authenticated gateway token is not permitted to
// access the requested plan or route.
var ErrAccessDenied = errors.New("gateway token does not allow access to requested resource")

// AccessDeniedError describes a token-scope authorization failure during routing.
type AccessDeniedError struct {
	Kind   string // "plan" | "route"
	Target string
}

func (e *AccessDeniedError) Error() string {
	if e == nil {
		return ErrAccessDenied.Error()
	}
	if e.Kind != "" && e.Target != "" {
		return fmt.Sprintf("gateway token does not allow access to %s %q", e.Kind, e.Target)
	}
	return ErrAccessDenied.Error()
}

// Unwrap supports errors.Is(err, ErrAccessDenied).
func (e *AccessDeniedError) Unwrap() error { return ErrAccessDenied }

// ErrWebSearchUnsupported indicates the route has no configured candidate
// that can execute the Anthropic server tool.
var ErrWebSearchUnsupported = errors.New("no target with Anthropic Web Search enabled")

// ErrCountTokensUnsupported indicates that the route has no Anthropic endpoint.
var ErrCountTokensUnsupported = errors.New("no target with an Anthropic count_tokens endpoint")

// ErrContextWindowExceeded indicates that every otherwise-usable candidate
// on the route was rejected solely because the request exceeds that model's
// configured contextWindow.
var ErrContextWindowExceeded = errors.New("request exceeds model context window")

// ContextWindowError describes a pure contextWindow routing rejection with
// enough detail for protocol-specific client errors.
type ContextWindowError struct {
	RouteID              string
	EstimatedInputTokens int
	MaxContextWindow     int
}

func (e *ContextWindowError) Error() string {
	if e == nil {
		return ErrContextWindowExceeded.Error()
	}
	if e.EstimatedInputTokens > 0 && e.MaxContextWindow > 0 {
		return fmt.Sprintf("no eligible targets for route %q: estimated %d input tokens exceeds model contextWindow %d", e.RouteID, e.EstimatedInputTokens, e.MaxContextWindow)
	}
	return fmt.Sprintf("no eligible targets for route %q: %s", e.RouteID, ErrContextWindowExceeded)
}

// Unwrap supports errors.Is(err, ErrContextWindowExceeded).
func (e *ContextWindowError) Unwrap() error { return ErrContextWindowExceeded }

// ErrRateLimited indicates that every enabled candidate on the route was
// excluded solely due to quota exhaustion or rate-limit cooldown.
var ErrRateLimited = errors.New("all enabled targets are quota-exhausted or cooling")

// RateLimitError describes a pure quota/cooldown routing rejection with the
// earliest known retry/reset duration across excluded enabled candidates.
type RateLimitError struct {
	RouteID    string
	Kind       string // "quota_exhausted" | "rate_limit"
	RetryAfter time.Duration
	Reason     string
	// RouteQuotaExhaustedAlias is set only when the router has unambiguously
	// confirmed that every enabled target on an explicit alias route is
	// blocked solely by quota exhaustion and the route ID matches the
	// normalized requested model. Executors use it to append a machine marker
	// to the 429 message.
	RouteQuotaExhaustedAlias string
}

const routeQuotaExhaustedMarkerPrefix = "crabbro_route_quota_exhausted="

// QuotaExhaustedMarker returns the fixed machine marker for a confirmed
// route-wide quota exhaustion, or "" when not confirmed.
func (e *RateLimitError) QuotaExhaustedMarker() string {
	if e == nil || e.Kind != "quota_exhausted" || !isSafeRouteQuotaAlias(e.RouteQuotaExhaustedAlias) {
		return ""
	}
	return "[" + routeQuotaExhaustedMarkerPrefix + e.RouteQuotaExhaustedAlias + "]"
}

func (e *RateLimitError) Error() string {
	if e == nil {
		return ErrRateLimited.Error()
	}
	if e.Reason != "" {
		return fmt.Sprintf("no eligible targets for route %q: %s", e.RouteID, e.Reason)
	}
	return fmt.Sprintf("no eligible targets for route %q: %s", e.RouteID, ErrRateLimited)
}

// Unwrap supports errors.Is(err, ErrRateLimited).
func (e *RateLimitError) Unwrap() error { return ErrRateLimited }

func isQuotaOrRateLimitReason(reason string) bool {
	switch reason {
	case "rate limited (429)",
		"quota exhausted",
		"quota exhausted (429)",
		"payment or quota required (402)",
		"upstream SSE error (rate_limit)",
		"upstream SSE error (quota_exhausted)",
		"429 rate limited",
		"insufficient balance":
		return true
	default:
		return false
	}
}

func isTransientUpstreamReason(reason string) bool {
	switch reason {
	case "transport error", "upstream timeout", "mid-stream drop", "upstream SSE error":
		return true
	}
	return strings.HasPrefix(reason, "upstream server error (5") || strings.HasPrefix(reason, "upstream timeout")
}

// IsQuotaOrRateLimitReason exposes classifier fixed summaries for executor
// pre-dispatch cooldown synthesis.
func IsQuotaOrRateLimitReason(reason string) bool { return isQuotaOrRateLimitReason(reason) }

// IsTransientUpstreamReason reports whether reason is a transient upstream
// 5xx/transport cooldown summary.
func IsTransientUpstreamReason(reason string) bool { return isTransientUpstreamReason(reason) }

func coolingRejectKind(reason string) rejectKind {
	if isQuotaOrRateLimitReason(reason) {
		return rejectKindRateLimitCooldown
	}
	if isTransientUpstreamReason(reason) {
		return rejectKindUpstreamUnavailable
	}
	return rejectKindUnavailable
}

func remoteQuotaResetAt(q *quota.RemoteQuota, now time.Time) time.Time {
	if q == nil || q.Stale {
		return time.Time{}
	}
	var latest time.Time
	consider := func(t *time.Time) {
		if t != nil && t.After(now) && t.After(latest) {
			latest = *t
		}
	}
	for _, w := range q.Windows {
		if (w.UsagePct != nil && *w.UsagePct >= 100) || (w.Trend != nil && w.Trend.Status == "exhausted") {
			consider(w.ResetAt)
		}
	}
	if q.UsagePct != nil && *q.UsagePct >= 100 {
		consider(q.ResetAt)
	}
	return latest
}

// rateLimitSelectionError returns a *RateLimitError when at least one enabled
// candidate exists on the route and EVERY enabled candidate was excluded
// solely due to quota exhaustion or rate-limit cooldown (not genuine upstream
// outage, auth error, capability mismatch, or missing model).
func rateLimitSelectionError(routeID string, evaluated []Candidate, now time.Time) *RateLimitError {
	enabled := 0
	allQuota := true
	var earliest time.Time
	for i := range evaluated {
		c := &evaluated[i]
		if c.rejectKind == rejectKindDisabled || c.rejectKind == rejectKindFamilyExcluded {
			continue
		}
		enabled++
		switch c.rejectKind {
		case rejectKindQuotaExhausted:
		case rejectKindRateLimitCooldown:
			allQuota = false
		default:
			return nil
		}
		if !c.retryAt.IsZero() && c.retryAt.After(now) && (earliest.IsZero() || c.retryAt.Before(earliest)) {
			earliest = c.retryAt
		}
	}
	if enabled == 0 {
		return nil
	}
	kind := "rate_limit"
	reason := "all enabled targets are temporarily rate-limited or cooling"
	if allQuota {
		kind = "quota_exhausted"
		reason = "all enabled targets have exhausted quota"
	}
	var retryAfter time.Duration
	if !earliest.IsZero() {
		retryAfter = earliest.Sub(now)
	}
	return &RateLimitError{
		RouteID:    routeID,
		Kind:       kind,
		RetryAfter: retryAfter,
		Reason:     reason,
	}
}

// isSafeRouteQuotaAlias validates the fixed marker alias charset. The alias
// is a route ID: ASCII alphanumerics plus safe punctuation, starting with an
// alphanumeric, with no whitespace, brackets, or control characters.
func isSafeRouteQuotaAlias(alias string) bool {
	if alias == "" || len(alias) > 128 {
		return false
	}
	for i := 0; i < len(alias); i++ {
		c := alias[i]
		alnum := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
		if i == 0 {
			if !alnum {
				return false
			}
			continue
		}
		if alnum {
			continue
		}
		switch c {
		case '.', '_', ':', '/', '-':
			continue
		}
		return false
	}
	return true
}

// explicitAliasRouteMatchCount counts enabled routes that explicitly claim the
// requested model through a non-wildcard match pattern. The count is not
// narrowed by the current request's protocol, operation, or profile: an alias
// shared with another harness is still ambiguous. A count above one means the
// alias name is ambiguous across multiple routes.
func explicitAliasRouteMatchCount(snap *config.Snapshot, sig Signals) int {
	if snap == nil {
		return 0
	}
	count := 0
	for _, rt := range snap.Routes {
		if rt == nil || !rt.IsEnabled() {
			continue
		}
		for _, pat := range rt.Match.Models {
			if pat != "*" && matchModelAny([]string{pat}, sig.RequestedModel) {
				count++
				break
			}
		}
	}
	return count
}

// confirmedRouteQuotaExhaustedAlias returns rt.ID only when this selection
// error unambiguously reports that every enabled target on an explicit alias
// route is blocked solely by quota exhaustion. It rejects direct and override
// resolutions, family/capability/protocol/local narrowing, ambiguous same-name
// routes, unsafe or mismatched aliases, count_tokens, disabled/other-reason
// targets, and any target that would still be ineligible with quota ignored.
func (r *Router) confirmedRouteQuotaExhaustedAlias(
	ctx context.Context, snap *config.Snapshot, rt *config.Route, sig Signals,
	resolution string, evaluated []Candidate, demandTier string,
	warm SessionCacheEntry, hasWarm bool, now time.Time,
	eligMemo map[eligibilityKey]eligibilityResult,
) string {
	if r == nil || snap == nil || rt == nil || resolution != ResolutionExplicit {
		return ""
	}
	if sig.FamilyConstrained() || sig.Operation == "count_tokens" {
		return ""
	}
	if !isSafeRouteQuotaAlias(rt.ID) || NormalizeModelName(sig.RequestedModel) != rt.ID {
		return ""
	}
	if explicitAliasRouteMatchCount(snap, sig) != 1 {
		return ""
	}
	if len(evaluated) != len(rt.Targets) {
		return ""
	}
	enabled := 0
	for i := range rt.Targets {
		if !rt.Targets[i].IsEnabled() {
			continue
		}
		enabled++
		if evaluated[i].rejectKind != rejectKindQuotaExhausted {
			return ""
		}
	}
	if enabled == 0 {
		return ""
	}
	// Static re-evaluation with quota ignored skips provider eligibility
	// network probes and ranking scoring, while keeping local capability,
	// protocol, tier, context, access, and credential checks so they cannot
	// hide behind an earlier quota rejection.
	staticEval := r.evalTargets(ctx, snap, rt, sig, demandTier, warm, hasWarm, now, false, true, eligMemo)
	if len(staticEval) != len(rt.Targets) {
		return ""
	}
	for i := range rt.Targets {
		if rt.Targets[i].IsEnabled() && !staticEval[i].Eligible {
			return ""
		}
	}
	return rt.ID
}

// familyConstraintSelectionError reports a pure family-constraint rejection
// when a constraint is present and every non-disabled route target was excluded
// solely for its model family.
func familyConstraintSelectionError(routeID string, evaluated []Candidate, sig Signals) *FamilyConstraintUnsatisfiableError {
	if !sig.FamilyConstrained() {
		return nil
	}
	enabled := 0
	for i := range evaluated {
		c := &evaluated[i]
		if c.rejectKind == rejectKindDisabled {
			continue
		}
		enabled++
		if c.rejectKind != rejectKindFamilyExcluded {
			return nil
		}
	}
	if enabled == 0 {
		return nil
	}
	return &FamilyConstraintUnsatisfiableError{RouteID: routeID}
}

// upstreamUnavailableSelectionError reports transient upstream 5xx/transport
// cooldown rejection over the family-eligible subset. All non-disabled,
// family-eligible candidates must be cooling/limited and at least one must be
// a transient upstream outage.
func upstreamUnavailableSelectionError(routeID string, evaluated []Candidate, now time.Time) *UpstreamUnavailableError {
	enabled := 0
	hasTransient := false
	for i := range evaluated {
		c := &evaluated[i]
		if c.rejectKind == rejectKindDisabled || c.rejectKind == rejectKindFamilyExcluded {
			continue
		}
		enabled++
		switch c.rejectKind {
		case rejectKindQuotaExhausted, rejectKindRateLimitCooldown:
		case rejectKindUpstreamUnavailable:
			hasTransient = true
		default:
			return nil
		}
	}
	if enabled == 0 || !hasTransient {
		return nil
	}
	return &UpstreamUnavailableError{
		RouteID: routeID,
		Reason:  "eligible targets are temporarily unavailable due to upstream outages",
	}
}

// calibratedInputTokens adjusts the byte-heuristic estimate using recent
// upstream real input+cache token telemetry for the same sessionKey.
// It falls back to rawEst when telemetry is missing/stale, when the session
// shrank or grew significantly, or when the observed ratio is implausible.
func calibratedInputTokens(rawEst int, warm SessionCacheEntry, hasWarm bool, now time.Time) int {
	if !hasWarm || rawEst <= 0 || warm.LastInputTokens <= 0 || warm.LastEstimatedTokens <= 0 {
		return rawEst
	}
	if warm.LastSuccessAt.IsZero() || now.Sub(warm.LastSuccessAt) > sessionTelemetryMaxAge {
		return rawEst
	}
	lastEst := float64(warm.LastEstimatedTokens)
	lastReal := float64(warm.LastInputTokens)
	curEst := float64(rawEst)

	growth := curEst / lastEst
	if growth < 0.7 || growth > 1.3 {
		return rawEst
	}
	ratio := lastReal / lastEst
	if ratio < 0.5 || ratio > 1.5 {
		return rawEst
	}
	if curEst >= lastEst {
		// Treat new bytes conservatively at the raw heuristic rate while
		// keeping the measured real count for the known prefix.
		return max(1, int(math.Ceil(lastReal+(curEst-lastEst))))
	}
	return max(1, int(math.Ceil(curEst*ratio)))
}

// ResolveRoute resolves overrides, explicit matches, direct addresses, and fallback routes.
func (r *Router) ResolveRoute(snap *config.Snapshot, sig Signals) (*config.Route, string, error) {
	sig = sig.withUrgency()
	if sig.RouteOverride != "" {
		if snap != nil {
			for _, rt := range snap.Routes {
				if rt.IsEnabled() && rt.ID == sig.RouteOverride {
					if sig.Access != nil && !sig.Access.AllowsRoute(rt.ID) {
						return nil, "", &AccessDeniedError{Kind: "route", Target: rt.ID}
					}
					return rt, ResolutionOverride, nil
				}
			}
		}
		return nil, "", fmt.Errorf("route override %q not found or disabled", sig.RouteOverride)
	}
	if snap != nil {
		routes := append([]*config.Route(nil), snap.Routes...)
		sort.SliceStable(routes, func(i, j int) bool {
			if routes[i].Priority != routes[j].Priority {
				return routes[i].Priority < routes[j].Priority
			}
			return routes[i].ID < routes[j].ID
		})
		matches := func(rt *config.Route) bool {
			return rt.IsEnabled() && matchListOrEmpty(rt.Match.Profiles, sig.Profile) &&
				matchListOrEmpty(rt.Match.Protocols, sig.Protocol) && matchListOrEmpty(rt.Match.Operations, sig.Operation)
		}
		deniedExplicitRoute := ""
		for _, operationSpecific := range []bool{true, false} {
			for _, rt := range routes {
				if (len(rt.Match.Operations) > 0) != operationSpecific || !matches(rt) {
					continue
				}
				for _, pat := range rt.Match.Models {
					if pat != "*" && matchModelAny([]string{pat}, sig.RequestedModel) {
						if sig.Access != nil && !sig.Access.AllowsRoute(rt.ID) {
							if deniedExplicitRoute == "" {
								deniedExplicitRoute = rt.ID
							}
							break
						}
						return rt, ResolutionExplicit, nil
					}
				}
			}
		}
		if deniedExplicitRoute != "" {
			return nil, "", &AccessDeniedError{Kind: "route", Target: deniedExplicitRoute}
		}
		if id, raw, ok := strings.Cut(sig.RequestedModel, "/"); ok {
			if p := snap.AllPlans[id]; p != nil {
				if sig.Access != nil && !sig.Access.AllowsDirectPlan(p.ID) {
					return nil, "", &AccessDeniedError{Kind: "plan", Target: p.ID}
				}
				if !p.IsEnabled() {
					return nil, "", fmt.Errorf("direct plan %q is disabled", id)
				}
				if !p.DirectEnabled() {
					return nil, "", fmt.Errorf("direct addressing is disabled on plan %q", id)
				}
				if !p.AllowsDirectProfile(sig.Profile) {
					return nil, "", fmt.Errorf("direct access to plan %q is not allowed on profile %q", id, sig.Profile)
				}
				key := raw
				ms := p.Models[key]
				if ms == nil {
					key = NormalizeModelName(raw)
					ms = p.Models[key]
				}
				if ms == nil {
					norm := NormalizeModelName(raw)
					for k, v := range p.Models {
						if v != nil && strings.EqualFold(k, norm) {
							if ms != nil {
								return nil, "", fmt.Errorf("ambiguous case-insensitive model %q on plan %q", raw, id)
							}
							key, ms = k, v
						}
					}
				}
				if raw == "" || ms == nil {
					return nil, "", fmt.Errorf("model %q is not declared on plan %q", raw, id)
				}
				rt, err := directRouteFor(snap, p, key, sig.Family)
				if err != nil {
					return nil, "", err
				}
				return rt, ResolutionDirect, nil
			}
		}
		deniedFallbackRoute := ""
		for _, operationSpecific := range []bool{true, false} {
			for _, rt := range routes {
				if (len(rt.Match.Operations) > 0) == operationSpecific && matches(rt) && (len(rt.Match.Models) == 0 || containsStr(rt.Match.Models, "*")) {
					if sig.Access != nil && !sig.Access.AllowsRoute(rt.ID) {
						if deniedFallbackRoute == "" {
							deniedFallbackRoute = rt.ID
						}
						continue
					}
					return rt, ResolutionFallback, nil
				}
			}
		}
		if deniedFallbackRoute != "" {
			return nil, "", &AccessDeniedError{Kind: "route", Target: deniedFallbackRoute}
		}
	}
	return nil, "", fmt.Errorf("no enabled gateway route matches profile=%q protocol=%q model=%q", sig.Profile, sig.Protocol, sig.RequestedModel)
}

// directRouteFor builds the synthetic route for a <plan>/<model> address.
// Without an explicit plan.direct.fallbackRoute it stays single-target with
// maxAttempts 1. With the opt-in flag set, the named enabled same-family
// route's targets are appended after the direct target and the direct
// attempt's budget expands to cover them.
func directRouteFor(snap *config.Snapshot, plan *config.Plan, model, family string) (*config.Route, error) {
	directTarget := config.Target{Plan: plan.ID, Model: model, Priority: 0}
	routeID := "direct:" + plan.ID
	fallbackID := plan.DirectFallbackRoute()
	if fallbackID == "" {
		yes := true
		return &config.Route{
			ID:     routeID,
			Family: family,
			Policy: config.RoutePolicy{
				Preset:               config.PresetStrictFailover,
				PreferNativeProtocol: &yes,
				AllowCrossProtocol:   &yes,
				MaxAttempts:          1,
			},
			Targets: []config.Target{directTarget},
		}, nil
	}
	if snap == nil {
		return nil, fmt.Errorf("direct fallback route %q is not configured", fallbackID)
	}
	var fallback *config.Route
	for _, rt := range snap.Routes {
		if rt != nil && rt.ID == fallbackID && rt.IsEnabled() {
			fallback = rt
			break
		}
	}
	if fallback == nil {
		return nil, fmt.Errorf("direct fallback route %q is not found or disabled", fallbackID)
	}
	if fallback.EffectiveFamily() != family {
		return nil, fmt.Errorf("direct fallback route %q belongs to family %q, request family is %q", fallbackID, fallback.EffectiveFamily(), family)
	}
	seen := map[string]struct{}{targetKey(directTarget): {}}
	targets := []config.Target{directTarget}
	for i, tgt := range fallback.Targets {
		key := targetKey(tgt)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		tgt.Priority = 100 + i
		targets = append(targets, tgt)
	}
	if len(targets) == 1 {
		// The named route only repeats the direct target: remain strict
		// rather than pretending a failover target exists.
		yes := true
		return &config.Route{
			ID:     routeID,
			Family: family,
			Policy: config.RoutePolicy{
				Preset:               config.PresetStrictFailover,
				PreferNativeProtocol: &yes,
				AllowCrossProtocol:   &yes,
				MaxAttempts:          1,
			},
			Targets: targets,
		}, nil
	}
	no := false
	yes := true
	return &config.Route{
		ID:     routeID,
		Family: family,
		Policy: config.RoutePolicy{
			Preset:               config.PresetStrictFailover,
			PreferNativeProtocol: &no,
			AllowCrossProtocol:   &yes,
			AllowEmulation:       fallback.Policy.AllowEmulation,
			MaxAttempts:          1 + fallback.Policy.EffectiveMaxAttempts(),
		},
		Targets: targets,
	}, nil
}

func targetKey(t config.Target) string {
	return t.Plan + "\x00" + t.Model + "\x00" + t.EndpointProtocol
}

// Select runs the 4-stage routing pipeline and returns an ordered failover candidate list.
func (r *Router) Select(ctx context.Context, snap *config.Snapshot, sig Signals) (*Selection, error) {
	now := r.now()
	sig = sig.withUrgency()
	if err := sig.ValidateFamilyConstraints(); err != nil {
		return nil, err
	}
	rt, resolution, err := r.ResolveRoute(snap, sig)
	if err != nil {
		return nil, err
	}
	if rt.Policy.RequestedTier != "" {
		sig.RequestedTier = rt.Policy.RequestedTier
		if sig.TurnPhase != PhaseToolLoop && sig.TurnPhase != PhaseDecisionCall && sig.mayBeAuxiliary {
			sig.classifyUserTurn()
		}
	}

	// Stage 1 refinement: distinguish ColdStart vs NewUserTurn with SessionCacheStore.
	warm, hasWarm := SessionCacheEntry{}, false
	if r.Sessions != nil {
		warm, hasWarm = r.Sessions.Get(sig.CacheSessionKey())
	}
	if sig.TurnPhase == PhaseColdStart && hasWarm && sig.MessageCount > 1 {
		sig.TurnPhase = PhaseNewUserTurn
	}
	if sig.TurnPhase == PhaseNewUserTurn && !hasWarm {
		sig.TurnPhase = PhaseColdStart
	}

	// Compute max warm cache gravity across targets so Stage 2 knows whether cache is hot.
	var warmAgeSec int64
	maxGravity := 0.0
	if hasWarm {
		warmAgeSec = int64(now.Sub(warm.LastSuccessAt).Seconds())
		if warmAgeSec < 0 {
			warmAgeSec = 0
		}
		maxGravity = r.estimateWarmGravity(rt, snap, warm, sig, now)
	}

	// Stage 2: Optional cold-boundary SemanticTiering.
	demandTier := sig.RequestedTier
	semanticUsed := false
	if r.shouldRunSemanticTiering(ctx, rt, sig, maxGravity) {
		if tier, ok := r.runSemanticTiering(ctx, rt, sig); ok {
			demandTier = tier
			semanticUsed = true
		}
	}

	// Stage 3: Hard-constraint filtering.
	// On balanced routes (non-count_tokens), soft quota window exhaustion is NOT
	// rejected in Stage 3; it is marked SoftExhausted and admitted into Band 2 so
	// enabled metered/fallback targets can never bypass soft-exhausted flat-rate
	// pools via len(eligible) > 0. Pass 2 soft fallback runs only for non-balanced
	// presets (and count_tokens).
	isBalanced := rt.Policy.EffectivePreset() == config.PresetBalanced
	navRank := sig.Operation != "count_tokens" && isBalanced
	eligMemo := make(map[eligibilityKey]eligibilityResult)
	evaluated := r.evalTargets(ctx, snap, rt, sig, demandTier, warm, hasWarm, now, navRank, false, eligMemo)
	eligible := make([]Candidate, 0, len(evaluated))
	for _, c := range evaluated {
		if c.Eligible {
			eligible = append(eligible, c)
		}
	}
	if len(eligible) == 0 && !navRank {
		// Last-resort graceful fallback: allow targets blocked only by "soft" windows.
		evaluated = r.evaluateCandidatesWithSoftFallback(ctx, snap, rt, sig, demandTier, warm, hasWarm, now, eligMemo)
		for _, c := range evaluated {
			if c.Eligible {
				eligible = append(eligible, c)
			}
		}
	}
	if len(eligible) == 0 {
		selectionErr := fmt.Errorf("no eligible targets for route %q", rt.ID)
		if accessErr := accessDeniedSelectionError(rt.ID, evaluated); accessErr != nil {
			selectionErr = accessErr
		} else if familyErr := familyConstraintSelectionError(rt.ID, evaluated, sig); familyErr != nil {
			selectionErr = familyErr
		} else if sig.Operation == "count_tokens" && !slices.ContainsFunc(evaluated, func(c Candidate) bool {
			return c.EndpointProto == config.ProtocolAnthropic && c.ModelSpec.AllowsCountTokens()
		}) {
			selectionErr = fmt.Errorf("%w on route %q", ErrCountTokensUnsupported, rt.ID)
		} else if sig.NeedWebSearch && !slices.ContainsFunc(evaluated, func(c Candidate) bool {
			return c.EndpointProto == config.ProtocolAnthropic && c.ModelSpec.Capabilities.WebSearch
		}) {
			selectionErr = fmt.Errorf("%w on route %q", ErrWebSearchUnsupported, rt.ID)
		} else if contextErr := contextWindowSelectionError(rt.ID, evaluated); contextErr != nil {
			selectionErr = contextErr
		} else if rateErr := rateLimitSelectionError(rt.ID, evaluated, now); rateErr != nil {
			if rateErr.Kind == "quota_exhausted" {
				rateErr.RouteQuotaExhaustedAlias = r.confirmedRouteQuotaExhaustedAlias(
					ctx, snap, rt, sig, resolution, evaluated, demandTier, warm, hasWarm, now, eligMemo,
				)
			}
			selectionErr = rateErr
		} else if upstreamErr := upstreamUnavailableSelectionError(rt.ID, evaluated, now); upstreamErr != nil {
			selectionErr = upstreamErr
		} else if resolution == ResolutionDirect && len(evaluated) > 0 {
			selectionErr = fmt.Errorf("no eligible targets for route %q: %s", rt.ID, evaluated[0].RejectReason)
		}
		return &Selection{
			Route:            rt,
			Signals:          sig,
			DemandTier:       demandTier,
			SemanticTierUsed: semanticUsed,
			CacheWarmAgeSec:  warmAgeSec,
			CacheGravityMax:  maxGravity,
			AllEvaluated:     evaluated,
			Decision:         buildRouteDecision(rt, resolution, sig, demandTier, semanticUsed, warmAgeSec, maxGravity, evaluated),
		}, selectionErr
	}

	// Stage 4: Sort into the ordered failover candidate list. Balanced routes
	// apply a strict 5-band partition (primary < reserved < soft_exhausted <
	// fallback < metered) and rank within each band ascending by TotalCostSec
	// (lower is better); Band 4 (metered) additionally sub-orders !fallback <
	// fallback and !softExhausted < softExhausted. target.priority and
	// target.weight are inert on balanced routes (aside from the deprecated
	// priority >= 150 alias when fallback is false). Every other preset keeps
	// the legacy unified Total score, and count_tokens keeps legacy ranking.
	// The synthetic direct-fallback route is the only priority-first exception.
	directFallback := resolution == ResolutionDirect &&
		len(rt.Targets) > 1 &&
		rt.Policy.EffectivePreset() == config.PresetStrictFailover &&
		!rt.Policy.PreferNative()
	sort.SliceStable(eligible, func(i, j int) bool {
		if directFallback && eligible[i].Target.Priority != eligible[j].Target.Priority {
			return eligible[i].Target.Priority < eligible[j].Target.Priority
		}
		if navRank {
			iBand := navCandidateBand(eligible[i])
			jBand := navCandidateBand(eligible[j])
			if iBand != jBand {
				return iBand < jBand
			}
			if iBand == 4 {
				iFB := isEmergencyFallbackTarget(eligible[i].Target)
				jFB := isEmergencyFallbackTarget(eligible[j].Target)
				if iFB != jFB {
					return !iFB
				}
				if eligible[i].SoftExhausted != eligible[j].SoftExhausted {
					return !eligible[i].SoftExhausted
				}
			}
			if eligible[i].Nav != nil && eligible[j].Nav != nil &&
				math.Abs(eligible[i].Nav.TotalCostSec-eligible[j].Nav.TotalCostSec) > 1e-9 {
				return eligible[i].Nav.TotalCostSec < eligible[j].Nav.TotalCostSec
			}
		}
		if math.Abs(eligible[i].Scores.Total-eligible[j].Scores.Total) > 1e-9 {
			return eligible[i].Scores.Total > eligible[j].Scores.Total
		}
		if !navRank && eligible[i].Target.Priority != eligible[j].Target.Priority {
			return eligible[i].Target.Priority < eligible[j].Target.Priority
		}
		if eligible[i].Plan.ID != eligible[j].Plan.ID {
			return eligible[i].Plan.ID < eligible[j].Plan.ID
		}
		return eligible[i].Target.Model < eligible[j].Target.Model
	})

	// Also sort AllEvaluated with eligible ranked candidates first followed by rejected ones.
	orderedAll := make([]Candidate, 0, len(evaluated))
	orderedAll = append(orderedAll, eligible...)
	for _, c := range evaluated {
		if !c.Eligible {
			orderedAll = append(orderedAll, c)
		}
	}

	return &Selection{
		Route:            rt,
		Signals:          sig,
		DemandTier:       demandTier,
		SemanticTierUsed: semanticUsed,
		CacheWarmAgeSec:  warmAgeSec,
		CacheGravityMax:  maxGravity,
		Candidates:       eligible,
		AllEvaluated:     orderedAll,
		Decision:         buildRouteDecision(rt, resolution, sig, demandTier, semanticUsed, warmAgeSec, maxGravity, orderedAll),
	}, nil
}

// Preview runs routing selection without touching upstream endpoints.
func (r *Router) Preview(ctx context.Context, snap *config.Snapshot, req shared.GatewayPreviewRequest) shared.GatewayPreviewResponse {
	proto := req.Protocol
	if proto == "" {
		proto = config.ProtocolAnthropic
	}
	fam := config.ProtocolFamily(proto)
	if fam == "" {
		return shared.GatewayPreviewResponse{Matched: false, Error: fmt.Sprintf("unknown protocol %q", proto)}
	}
	if req.WebSearch && proto != config.ProtocolAnthropic {
		return shared.GatewayPreviewResponse{Error: "webSearch preview requires the anthropic protocol"}
	}
	if req.Operation != "" && protocol.IngressProtocolForOperation(req.Operation) != proto {
		return shared.GatewayPreviewResponse{Error: "operation is incompatible with the ingress protocol"}
	}
	phase := req.TurnPhase
	if phase == "" {
		if fam == config.FamilyDecision {
			phase = PhaseDecisionCall
		} else if req.SessionKey != "" && r.Sessions != nil {
			if _, ok := r.Sessions.Get(req.SessionKey); ok {
				phase = PhaseNewUserTurn
			} else {
				phase = PhaseColdStart
			}
		} else {
			phase = PhaseColdStart
		}
	}
	est := req.EstimatedInputTokens
	if est <= 0 {
		est = 1000
	}
	sig := Signals{
		Operation:            req.Operation,
		Profile:              req.Profile,
		Protocol:             proto,
		Family:               fam,
		RequestedModel:       req.Model,
		SessionKey:           req.SessionKey,
		TurnPhase:            phase,
		MessageCount:         2,
		RequestedTier:        inferTierFromModel(req.Model),
		EstimatedInputTokens: est,
		NeedTools:            req.Tools,
		NeedWebSearch:        req.WebSearch,
		NeedVision:           req.Vision,
		NeedThinking:         req.Thinking,
	}
	if phase == PhaseColdStart {
		sig.MessageCount = 1
	}

	sel, err := r.Select(ctx, snap, sig)
	if err != nil {
		resp := shared.GatewayPreviewResponse{Matched: sel != nil && sel.Route != nil, Error: err.Error()}
		if sel != nil {
			if sel.Route != nil {
				resp.RouteID = sel.Route.ID
				resp.Family = sel.Route.EffectiveFamily()
			}
			resp.Decision = sel.Decision.Wire()
		}
		return resp
	}
	chosen := sel.Candidates[0].Plan.ID + "/" + sel.Candidates[0].Target.Model + " (" + sel.Candidates[0].EndpointProto + ")"
	return shared.GatewayPreviewResponse{
		Matched:  true,
		RouteID:  sel.Route.ID,
		Family:   sel.Route.EffectiveFamily(),
		Chosen:   chosen,
		Decision: sel.Decision.Wire(),
	}
}

func (r *Router) shouldRunSemanticTiering(ctx context.Context, rt *config.Route, sig Signals, maxGravity float64) bool {
	st := rt.Policy.SemanticTiering
	if !st.Enabled || r.DecisionCaller == nil || HopDepth(ctx) > 0 {
		return false
	}
	if rt.EffectiveFamily() != config.FamilyGenerative {
		return false
	}
	if sig.TurnPhase == PhaseToolLoop || sig.TurnPhase == PhaseAuxSubcall || sig.TurnPhase == PhaseDecisionCall {
		return false
	}
	if sig.TurnPhase == PhaseNewUserTurn && maxGravity >= st.EffectiveMaxCacheGravity() {
		return false
	}
	return strings.TrimSpace(sig.SummaryText) != ""
}

func (r *Router) runSemanticTiering(ctx context.Context, rt *config.Route, sig Signals) (string, bool) {
	st := rt.Policy.SemanticTiering
	tctx, cancel := context.WithTimeout(WithHopDepth(ctx, HopDepth(ctx)+1), st.TimeoutDuration())
	defer cancel()

	dreq := &ir.DecisionRequest{
		Model: st.EffectiveDecisionRoute(),
		State: map[string]any{
			"requestedModel": sig.RequestedModel,
			"summary":        sig.SummaryText,
		},
		Questions: map[string]ir.DecisionQuestion{
			"tier": {
				Type:         ir.DecisionKindChoice,
				Instructions: "Classify the minimum coding model tier needed for this user prompt.",
				Criteria: map[string]string{
					config.TierFast:     "trivial edit, short summary, simple Q&A",
					config.TierStrong:   "ordinary coding, debugging, single-feature implementation",
					config.TierFrontier: "complex architecture, multi-file refactor, deep root-cause reasoning",
				},
			},
		},
	}
	resp, err := r.DecisionCaller(tctx, st.EffectiveDecisionRoute(), dreq)
	if err != nil || resp == nil {
		return "", false
	}
	ans, ok := resp.Answers["tier"]
	if !ok || ans.Choice == "" {
		return "", false
	}
	conf := 0.5
	if ans.Confidence != nil {
		conf = *ans.Confidence
	}
	if conf < st.EffectiveMinConfidence() {
		return "", false
	}
	// Never silently downgrade an explicit frontier+tools+thinking request unless highly confident.
	if sig.RequestedTier == config.TierFrontier && sig.NeedTools && sig.NeedThinking && ans.Choice != config.TierFrontier && conf < 0.85 {
		return "", false
	}
	return ans.Choice, true
}

func (r *Router) estimateWarmGravity(rt *config.Route, snap *config.Snapshot, warm SessionCacheEntry, sig Signals, now time.Time) float64 {
	plan := snap.Plans[warm.LastPlan]
	if plan == nil {
		return 0
	}
	ms := plan.Models[warm.LastModel]
	if !ms.AllowsPromptCache() || effectiveWeights(rt.Policy).cache == 0 {
		return 0
	}
	if ref := warm.LastCredentialRef; ref != "" {
		if r.Health.IsQuotaBlocked(plan.ID, ref) || plan.CredentialRef() != ref ||
			(r.Secrets != nil && !r.Secrets.Has(ref)) ||
			(r.Health != nil && (r.Health.IsKeyDisabled(plan.ID, ref) || r.Health.IsKeyCooling(plan.ID, ref, now) || r.Health.IsKeyModelCooling(plan.ID, ref, warm.LastModel, now))) {
			return 0
		}
		if r.Quotas != nil {
			q, _ := r.Quotas.Get(plan.ID + "/" + ref)
			if remoteQuotaExhausted(q) {
				return 0
			}
		}
	}
	for _, target := range rt.Targets {
		if !target.IsEnabled() || target.Plan != warm.LastPlan || target.Model != warm.LastModel {
			continue
		}
		if !sig.FamilyAllowed(ms) {
			continue
		}
		proto, _, reason := chooseEndpoint(rt, plan, target, ms, sig.Protocol)
		if reason == "" && (sig.Operation != "count_tokens" || (proto == config.ProtocolAnthropic && ms.AllowsCountTokens())) && checkWebSearch(sig, proto, ms) == "" && (warm.LastProtocol == "" || warm.LastProtocol == proto) {
			return computeCacheGravity(warm.LastPlan, warm.LastModel, plan.ID, warm.LastModel, warm, sig, effectiveCacheTTL(rt, plan, ms), now)
		}
	}
	return 0
}

type eligibilityKey struct {
	providerID    string
	planID        string
	credentialRef string
}

type eligibilityResult struct {
	allowed map[string]bool
	known   bool
	err     error
}

const modelEligibilityTimeout = 2 * time.Second

func (r *Router) evaluateCandidates(ctx context.Context, snap *config.Snapshot, rt *config.Route, sig Signals, demandTier string, warm SessionCacheEntry, hasWarm bool, now time.Time, eligMemo map[eligibilityKey]eligibilityResult) []Candidate {
	return r.evalTargets(ctx, snap, rt, sig, demandTier, warm, hasWarm, now, false, false, eligMemo)
}

func (r *Router) evaluateCandidatesWithSoftFallback(ctx context.Context, snap *config.Snapshot, rt *config.Route, sig Signals, demandTier string, warm SessionCacheEntry, hasWarm bool, now time.Time, eligMemo map[eligibilityKey]eligibilityResult) []Candidate {
	return r.evalTargets(ctx, snap, rt, sig, demandTier, warm, hasWarm, now, true, false, eligMemo)
}

// contextWindowSelectionError reports a pure contextWindow rejection when at
// least one otherwise-usable candidate reached the contextWindow check and was
// rejected solely for exceeding it. Candidates rejected earlier for
// unavailability or another non-context reason do not mask that diagnosis.
func contextWindowSelectionError(routeID string, evaluated []Candidate) *ContextWindowError {
	var best *Candidate
	for i := range evaluated {
		c := &evaluated[i]
		if c.rejectKind != rejectKindContextWindow {
			continue
		}
		if best == nil || c.contextWindowLimit > best.contextWindowLimit {
			best = c
		}
	}
	if best == nil {
		return nil
	}
	return &ContextWindowError{
		RouteID:              routeID,
		EstimatedInputTokens: best.estimatedInputTokens,
		MaxContextWindow:     best.contextWindowLimit,
	}
}

// accessDeniedSelectionError reports a pure token-scope rejection when at least
// one enabled target exists on the route and every enabled target was excluded
// by the caller's token AccessScope.
func accessDeniedSelectionError(routeID string, evaluated []Candidate) *AccessDeniedError {
	enabled := 0
	for i := range evaluated {
		if evaluated[i].rejectKind == rejectKindDisabled {
			continue
		}
		enabled++
		if evaluated[i].rejectKind != rejectKindAccessDenied {
			return nil
		}
	}
	if enabled == 0 {
		return nil
	}
	return &AccessDeniedError{Kind: "route", Target: routeID}
}

// evalTargets evaluates route targets. verifyOnly is the route-wide quota
// confirmation pass: it ignores quota rejections and skips provider eligibility
// probes and ranking/navigation scoring, retaining only local capability,
// protocol, tier, context, access, and credential validation.
func (r *Router) evalTargets(ctx context.Context, snap *config.Snapshot, rt *config.Route, sig Signals, demandTier string, warm SessionCacheEntry, hasWarm bool, now time.Time, allowSoftExhausted, verifyOnly bool, eligMemo map[eligibilityKey]eligibilityResult) []Candidate {
	weights := effectiveWeights(rt.Policy)
	out := make([]Candidate, 0, len(rt.Targets))
	isDirectRoute := strings.HasPrefix(rt.ID, "direct:")

	for _, tgt := range rt.Targets {
		cand := Candidate{Target: tgt}
		if !tgt.IsEnabled() {
			cand.RejectReason = "target disabled"
			cand.rejectKind = rejectKindDisabled
			out = append(out, cand)
			continue
		}
		plan := snap.Plans[tgt.Plan]
		if plan == nil {
			cand.RejectReason = "plan missing or disabled"
			cand.rejectKind = rejectKindDisabled
			out = append(out, cand)
			continue
		}
		cand.Plan = plan
		if sig.Access != nil {
			allowed := sig.Access.AllowsRouteTargetPlan(plan.ID)
			if isDirectRoute {
				allowed = sig.Access.AllowsDirectPlan(plan.ID)
			}
			if !allowed {
				cand.RejectReason = "plan not allowed by token"
				cand.rejectKind = rejectKindAccessDenied
				out = append(out, cand)
				continue
			}
		}

		ms := plan.Models[tgt.Model]
		if ms == nil {
			if sig.FamilyConstrained() {
				cand.RejectReason = "target model family unknown"
				cand.rejectKind = rejectKindFamilyExcluded
			} else {
				cand.RejectReason = "model not declared on plan"
				cand.rejectKind = rejectKindOther
			}
			out = append(out, cand)
			continue
		}
		cand.ModelSpec = ms
		if !sig.FamilyAllowed(ms) {
			cand.RejectReason = "target model family excluded by request constraint"
			cand.rejectKind = rejectKindFamilyExcluded
			out = append(out, cand)
			continue
		}

		epProto, ep, rej := chooseEndpoint(rt, plan, tgt, ms, sig.Protocol)
		if rej != "" {
			cand.RejectReason = rej
			cand.rejectKind = rejectKindOther
			out = append(out, cand)
			continue
		}
		cand.EndpointProto = epProto
		cand.Endpoint = ep
		cand.NativeProtocol = epProto == sig.Protocol
		if sig.NeedAdvisorOutputLimit && epProto == config.ProtocolAnthropic && ms.MaxOutputTokens <= 0 {
			cand.RejectReason = "Anthropic advisor model needs maxOutputTokens"
			cand.rejectKind = rejectKindOther
			out = append(out, cand)
			continue
		}
		if sig.Operation == "count_tokens" && (epProto != config.ProtocolAnthropic || !ms.AllowsCountTokens()) {
			cand.RejectReason = "model endpoint does not support Anthropic count_tokens"
			cand.rejectKind = rejectKindOther
			out = append(out, cand)
			continue
		}
		if rej := checkWebSearch(sig, epProto, ms); rej != "" {
			cand.RejectReason = rej
			cand.rejectKind = rejectKindOther
			out = append(out, cand)
			continue
		}

		ref := plan.CredentialRef()
		cand.CredentialRef = ref
		if !verifyOnly && r.Health.IsQuotaBlocked(plan.ID, ref) {
			cand.RejectReason = "quota exhausted"
			cand.rejectKind = rejectKindQuotaExhausted
			out = append(out, cand)
			continue
		}
		if ref == "" || (r.Secrets != nil && !r.Secrets.Has(ref)) ||
			(r.Health != nil && r.Health.IsKeyDisabled(plan.ID, ref)) {
			cand.RejectReason = "no available credentials"
			cand.rejectKind = rejectKindUnavailable
			out = append(out, cand)
			continue
		}
		if r.Health != nil {
			if cool, until, reason := r.Health.KeyCoolingReason(plan.ID, ref, now); cool {
				cand.RejectReason = "no available credentials"
				cand.rejectKind = coolingRejectKind(reason)
				if cand.rejectKind == rejectKindRateLimitCooldown || cand.rejectKind == rejectKindUpstreamUnavailable {
					cand.retryAt = until
				}
				out = append(out, cand)
				continue
			}
			if cool, until, reason := r.Health.KeyModelCoolingReason(plan.ID, ref, tgt.Model, now); cool {
				cand.RejectReason = "no available credentials"
				cand.rejectKind = coolingRejectKind(reason)
				if cand.rejectKind == rejectKindRateLimitCooldown || cand.rejectKind == rejectKindUpstreamUnavailable {
					cand.retryAt = until
				}
				out = append(out, cand)
				continue
			}
		}
		var quotaState quotaExhaustion
		if !verifyOnly {
			quotaState = r.quotaExhaustionFor(plan, ref, now)
		}
		keyQuota, planQuota := quotaState.KeyQuota, quotaState.PlanQuota
		if !verifyOnly && quotaState.RemoteExhausted {
			cand.RejectReason = "quota exhausted"
			cand.rejectKind = rejectKindQuotaExhausted
			cand.retryAt = quotaState.RemoteResetAt
			out = append(out, cand)
			continue
		}
		if rt.EffectiveFamily() == config.FamilyDecision {
			if config.ProtocolFamily(epProto) == config.FamilyDecision {
				cand.DecisionMode = "native"
				cand.Calibrated = true
			} else {
				cand.DecisionMode = "emulated"
				cand.Calibrated = false
			}
		}

		if r.Health != nil {
			if cool, until, scope, reason := r.Health.PlanCoolingReason(plan.ID, now); cool {
				cand.RejectReason = fmt.Sprintf("plan cooling (%s until %s)", scope, until.Format(time.RFC3339))
				cand.rejectKind = coolingRejectKind(reason)
				if cand.rejectKind == rejectKindRateLimitCooldown || cand.rejectKind == rejectKindUpstreamUnavailable {
					cand.retryAt = until
				}
				out = append(out, cand)
				continue
			}
			if cool, until, reason := r.Health.ModelCoolingReason(plan.ID, tgt.Model, now); cool {
				cand.RejectReason = "plan+model cooling"
				cand.rejectKind = coolingRejectKind(reason)
				if cand.rejectKind == rejectKindRateLimitCooldown || cand.rejectKind == rejectKindUpstreamUnavailable {
					cand.retryAt = until
				}
				out = append(out, cand)
				continue
			}
			if plan.Limits.Concurrency > 0 && r.Health.InFlight(plan.ID) >= plan.Limits.Concurrency {
				cand.RejectReason = "concurrency limit reached"
				cand.rejectKind = rejectKindUnavailable
				out = append(out, cand)
				continue
			}
		}

		if len(tgt.WhenTier) > 0 && !containsStr(tgt.WhenTier, demandTier) {
			cand.RejectReason = "whenTier mismatch"
			cand.rejectKind = rejectKindOther
			out = append(out, cand)
			continue
		}
		inputTokens := calibratedInputTokens(sig.inputTokensForModel(tgt.Model), warm, hasWarm, now)
		if tgt.MinContextTokens > 0 && inputTokens < tgt.MinContextTokens {
			cand.RejectReason = "below target minContextTokens"
			cand.rejectKind = rejectKindOther
			out = append(out, cand)
			continue
		}
		if tgt.MaxContextTokens > 0 && inputTokens > tgt.MaxContextTokens {
			cand.RejectReason = "exceeds target maxContextTokens"
			cand.rejectKind = rejectKindOther
			out = append(out, cand)
			continue
		}
		if rej := checkCapabilities(sig, ms); rej != "" {
			cand.RejectReason = rej
			cand.rejectKind = rejectKindOther
			out = append(out, cand)
			continue
		}

		quotaScore := quotaState.Urgency
		if keyQuota != nil && !keyQuota.Stale && keyQuota.UsagePct != nil {
			quotaScore = clamp01(1-*keyQuota.UsagePct/100) - 0.5
		}
		if !verifyOnly && quotaState.LocalHardExhausted {
			cand.RejectReason = "hard quota window exhausted"
			cand.rejectKind = rejectKindQuotaExhausted
			cand.retryAt = quotaState.LocalHardResetAt
			out = append(out, cand)
			continue
		}
		if !verifyOnly && quotaState.LocalSoftExhausted {
			if !allowSoftExhausted {
				cand.RejectReason = "soft quota window exhausted"
				cand.rejectKind = rejectKindQuotaExhausted
				cand.retryAt = quotaState.LocalSoftResetAt
				out = append(out, cand)
				continue
			}
			cand.SoftExhausted = true
		}
		if ms.HasKnownContextWindow() && inputTokens > ms.ContextWindow {
			cand.RejectReason = "exceeds model contextWindow"
			cand.rejectKind = rejectKindContextWindow
			cand.estimatedInputTokens = inputTokens
			cand.contextWindowLimit = ms.ContextWindow
			out = append(out, cand)
			continue
		}
		if verifyOnly {
			cand.Eligible = true
			out = append(out, cand)
			continue
		}

		if r.Providers != nil {
			key := eligibilityKey{
				providerID:    plan.Provider,
				planID:        plan.ID,
				credentialRef: ref,
			}
			res, cached := eligMemo[key]
			if !cached {
				target := provider.TargetContext{
					ProviderID:    plan.Provider,
					PlanID:        plan.ID,
					CredentialRef: ref,
					Model:         tgt.Model,
				}
				if len(plan.Endpoints) > 0 {
					target.Endpoints = make(map[string]string, len(plan.Endpoints))
					for proto, ep := range plan.Endpoints {
						if ep != nil {
							target.Endpoints[proto] = ep.BaseURL
						}
					}
				}
				if mod, ok := r.Providers.Resolve(target); ok {
					if mep, ok := mod.(provider.ModelEligibilityProvider); ok {
						parentCtx := ctx
						if parentCtx == nil {
							parentCtx = context.Background()
						}
						tctx, cancel := context.WithTimeout(parentCtx, modelEligibilityTimeout)
						allowed, known, err := mep.EligibleModels(tctx, target)
						cancel()
						res = eligibilityResult{allowed: allowed, known: known, err: err}
					}
				}
				if eligMemo != nil {
					eligMemo[key] = res
				}
			}
			if res.err == nil && res.known && res.allowed != nil && !res.allowed[tgt.Model] {
				cand.RejectReason = "model not eligible for account"
				cand.rejectKind = rejectKindOther
				out = append(out, cand)
				continue
			}
		}

		if planQuota != nil && !planQuota.Stale && (r.Health == nil || r.Health.Snapshot(plan.ID, now).Healthy) {
			quotaScore += expiringQuotaBoost(planQuota, now)
		}
		if r.Health == nil || r.Health.Snapshot(plan.ID, now).Healthy {
			activeQuota := planQuota
			if keyQuota != nil && !keyQuota.Stale {
				activeQuota = keyQuota
			}
			quotaScore += billingQuotaAdjustment(plan, activeQuota, now)
		}

		var cacheRaw, continuity float64
		if hasWarm && (warm.LastProtocol == "" || warm.LastProtocol == epProto) && (warm.LastCredentialRef == "" || warm.LastCredentialRef == ref) {
			ttl := effectiveCacheTTL(rt, plan, ms)
			if ms.AllowsPromptCache() {
				cacheRaw = computeCacheGravity(warm.LastPlan, warm.LastModel, plan.ID, tgt.Model, warm, sig, ttl, now)
			}
			if sig.TurnPhase == PhaseToolLoop && warm.LastPlan == plan.ID && warm.LastModel == tgt.Model && now.Sub(warm.LastSuccessAt) < ttl {
				continuity = 10
			}

		}
		qualRaw := computeQualityMatch(ms, demandTier)
		protoRaw := 0.0
		if cand.NativeProtocol && rt.Policy.PreferNative() {
			protoRaw = 1.0
		}
		priBias := -0.001 * float64(tgt.Priority)
		weightBias := targetWeightBias(tgt.Weight) * math.Min(1, math.Max(0, weights.quality))
		if rt.Policy.EffectivePreset() == config.PresetBalanced && sig.Operation != "count_tokens" {
			priBias = 0
			weightBias = 0
		}
		healthPen := 0.0
		cand.ModelHealth = r.Health.ModelSnapshot(plan.ID, tgt.Model, now)
		if rt.Policy.EffectivePreset() != config.PresetStrictFailover {
			healthPen = 2 * cand.ModelHealth.ErrorEWMA
			if sig.Urgency == UrgencyBackground {
				// Give surplus quota a little more influence without overriding a zero weight.
				quotaScore *= 1.15
			} else if sig.Operation != "count_tokens" {
				pace := planQuota
				if keyQuota != nil && len(keyQuota.Windows) > 0 {
					pace = keyQuota
				}
				quotaScore += quotaPaceBias(pace)
			}
		}

		// Keep a repeatedly rejected target available as a last resort.
		if cand.ModelHealth.demoted {
			healthPen += max(0, weights.cache)*(cacheRaw+continuity) + 2
		}
		scores := shared.CandidateScores{
			Quality:    weights.quality * qualRaw,
			Cache:      weights.cache * cacheRaw,
			Continuity: weights.cache * continuity,
			Quota:      weights.quota * quotaScore,
			Protocol:   weights.protocol * protoRaw,
			Priority:   priBias,
			Weight:     weightBias,
			Health:     healthPen,
		}
		scores.Total = scores.Quality + scores.Cache + scores.Continuity + scores.Quota + scores.Protocol + scores.Priority + scores.Weight - scores.Health

		cand.Scores = scores
		cand.Eligible = true
		out = append(out, cand)
	}
	if !verifyOnly && rt.Policy.EffectivePreset() != config.PresetStrictFailover && sig.Operation != "count_tokens" {
		applySpeedScores(out, sig.Urgency)
	}
	if !verifyOnly {
		// Navigation cost breakdowns ride along on every eligible candidate for
		// explainability; balanced routes additionally rank by TotalCostSec.
		r.computeNavCosts(snap, out, rt, sig, demandTier, warm, hasWarm, now)
	}
	return out
}

// navCandidateBand partitions balanced-route candidates into five strict bands:
//   - Band 0 (primary):        !metered && !fallback && !softExhausted && !reserveGuarded
//   - Band 1 (reserved):       !metered && !fallback && !softExhausted && reserveGuarded
//   - Band 2 (soft_exhausted): !metered && !fallback && softExhausted
//   - Band 3 (fallback):       !metered && fallback
//   - Band 4 (metered):        metered (sub-ordered !fallback < fallback, !softExhausted < softExhausted)
//
// where reserveGuarded is ReservedOverflow || ReserveUnknown.
func navCandidateBand(c Candidate) int {
	reserveGuarded := c.Nav != nil && (c.Nav.ReservedOverflow || c.Nav.ReserveUnknown)
	return navCandidateBandFor(c, reserveGuarded)
}

func navCandidateBandFor(c Candidate, reservedOverflow bool) int {
	if isMeteredCandidate(c) {
		return 4
	}
	if isEmergencyFallbackTarget(c.Target) {
		return 3
	}
	if c.SoftExhausted {
		return 2
	}
	if reservedOverflow {
		return 1
	}
	return 0
}

func navBandName(band int) string {
	switch band {
	case 0:
		return shared.NavBandPrimary
	case 1:
		return shared.NavBandReserved
	case 2:
		return shared.NavBandSoftExhausted
	case 3:
		return shared.NavBandFallback
	case 4:
		return shared.NavBandMetered
	default:
		return ""
	}
}

// Compare only eligible peers. Unknown measurements are neutral. Fade both
// the reference and the candidate so old samples cannot steer a live pool.
func applySpeedScores(candidates []Candidate, urgency string) {
	var fastest, lowestTTFT float64
	for _, c := range candidates {
		if !c.Eligible {
			continue
		}
		h := c.ModelHealth
		fastest = max(fastest, h.OutputTokPerSecEWMA*h.speedConfidence)
		if h.ttftConfidence > 0 {
			ms := h.TTFTEWMA / h.ttftConfidence
			if lowestTTFT == 0 || ms < lowestTTFT {
				lowestTTFT = ms
			}
		}
	}
	for i := range candidates {
		c := &candidates[i]
		if !c.Eligible {
			continue
		}
		h := c.ModelHealth
		// Ignore small differences and sub-second startup jitter.
		var rateGap, delayGap float64
		if fastest > 0 && h.OutputTokPerSecEWMA > 0 {
			rateGap = clamp01(1-h.OutputTokPerSecEWMA/(0.8*fastest)) * h.speedConfidence
		}
		if h.TTFTEWMA > 0 && lowestTTFT > 0 {
			tolerance := 1.25
			if urgency == UrgencyBackground {
				tolerance = 1.5
			}
			delayGap = clamp01(1-max(1000, tolerance*lowestTTFT)/h.TTFTEWMA) * h.ttftConfidence
		}
		c.SpeedAdjustment = -(1.5*rateGap + delayGap)
		if urgency == UrgencyBackground {
			c.SpeedAdjustment = 0.25 * max(rateGap, delayGap)
		}
		c.Scores.Health -= c.SpeedAdjustment
		c.Scores.Total += c.SpeedAdjustment
	}
}

func (sig Signals) inputTokensForModel(model string) int {
	return media.EstimateTokens(sig.images.Images, sig.textInputTokens, model, sig.EstimatedInputTokens)
}
