package config

import (
	"context"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strings"
)

const (
	// MaxTokenLimits bounds how many inline quota limits one token may carry.
	MaxTokenLimits = 16
	// MaxGatewayTokens bounds the total number of named gateway tokens.
	MaxGatewayTokens = 256
)

var tokenIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)

// ValidTokenID reports whether id conforms to Crabbro's token identifier rules.
func ValidTokenID(id string) bool {
	return tokenIDPattern.MatchString(id)
}

// AccessScope restricts which direct plans and routes a gateway caller may access.
// A nil AccessScope means unrestricted access (loopback or master gateway token).
// A non-nil AccessScope follows least-privilege semantics:
//   - AllowAll grants unrestricted access to all plans and routes.
//   - Otherwise direct <plan>/<model> access requires planID in AllowPlans, and
//     route access requires routeID in AllowRoutes.
//   - When both AllowRoutes and AllowPlans are non-empty, route targets are also
//     restricted to plans in AllowPlans. When only AllowRoutes is set, all targets
//     of those allowed routes are permitted.
type AccessScope struct {
	AllowAll    bool
	AllowPlans  map[string]bool
	AllowRoutes map[string]bool
}

// NewAccessScope compiles normalized allowlists into an AccessScope.
func NewAccessScope(allowAll bool, allowPlans, allowRoutes []string) *AccessScope {
	s := &AccessScope{AllowAll: allowAll}
	if !allowAll {
		if len(allowPlans) > 0 {
			s.AllowPlans = make(map[string]bool, len(allowPlans))
			for _, p := range allowPlans {
				if id := strings.TrimSpace(p); id != "" {
					s.AllowPlans[id] = true
				}
			}
		}
		if len(allowRoutes) > 0 {
			s.AllowRoutes = make(map[string]bool, len(allowRoutes))
			for _, rt := range allowRoutes {
				if id := strings.TrimSpace(rt); id != "" {
					s.AllowRoutes[id] = true
				}
			}
		}
	}
	return s
}

// IsUnrestricted reports whether s grants full gateway access.
func (s *AccessScope) IsUnrestricted() bool {
	return s == nil || s.AllowAll
}

// AllowsDirectPlan reports whether direct <plan>/<model> access is allowed for planID.
func (s *AccessScope) AllowsDirectPlan(planID string) bool {
	if s.IsUnrestricted() {
		return true
	}
	return len(s.AllowPlans) > 0 && s.AllowPlans[planID]
}

// AllowsRoute reports whether routeID may be selected or listed by the caller.
func (s *AccessScope) AllowsRoute(routeID string) bool {
	if s.IsUnrestricted() {
		return true
	}
	return len(s.AllowRoutes) > 0 && s.AllowRoutes[routeID]
}

// AllowsRouteTargetPlan reports whether a target plan inside an already-allowed
// route is permitted. When AllowPlans is empty, an allowed route may use any of
// its declared target plans; when AllowPlans is non-empty, targets are further
// constrained to those allowed plans.
func (s *AccessScope) AllowsRouteTargetPlan(planID string) bool {
	if s.IsUnrestricted() {
		return true
	}
	if len(s.AllowPlans) == 0 {
		return len(s.AllowRoutes) > 0
	}
	return s.AllowPlans[planID]
}

// NormalizeScopeIDs trims, validates, deduplicates, and sorts plan/route IDs.
func NormalizeScopeIDs(ids []string) ([]string, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	seen := make(map[string]bool, len(ids))
	out := make([]string, 0, len(ids))
	for _, raw := range ids {
		id := strings.TrimSpace(raw)
		if id == "" {
			continue
		}
		if !idPattern.MatchString(id) {
			return nil, fmt.Errorf("invalid identifier %q", id)
		}
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out, nil
}

type accessScopeCtxKey struct{}

// WithAccessScope attaches an AccessScope to ctx.
func WithAccessScope(ctx context.Context, scope *AccessScope) context.Context {
	if ctx == nil || scope == nil {
		return ctx
	}
	return context.WithValue(ctx, accessScopeCtxKey{}, scope)
}

// AccessScopeFromContext returns the AccessScope attached to ctx, or nil if unrestricted.
func AccessScopeFromContext(ctx context.Context) *AccessScope {
	if ctx == nil {
		return nil
	}
	s, _ := ctx.Value(accessScopeCtxKey{}).(*AccessScope)
	return s
}

// TokenLimitSpec defines an inline per-token quota/budget compiled into a
// managed policy matched on token_id.
type TokenLimitSpec struct {
	Metric     string  `json:"metric"`
	Amount     float64 `json:"amount"`
	Window     string  `json:"window"`
	WindowMode string  `json:"windowMode,omitempty"`
	Action     string  `json:"action,omitempty"`
}

// ValidateTokenLimits validates a slice of inline token limits.
func ValidateTokenLimits(limits []TokenLimitSpec) error {
	if len(limits) > MaxTokenLimits {
		return fmt.Errorf("at most %d limits are allowed per token", MaxTokenLimits)
	}
	for i, lim := range limits {
		switch lim.Metric {
		case PolicyMetricRequests, PolicyMetricTokens, PolicyMetricCostUSD:
		default:
			return fmt.Errorf("limits[%d]: unknown metric %q (expected requests, tokens, or cost_usd)", i, lim.Metric)
		}
		if lim.Amount <= 0 || math.IsNaN(lim.Amount) || math.IsInf(lim.Amount, 0) {
			return fmt.Errorf("limits[%d]: amount must be positive", i)
		}
		if lim.Metric == PolicyMetricRequests && lim.Amount != math.Trunc(lim.Amount) {
			return fmt.Errorf("limits[%d]: requests amount must be an integer", i)
		}
		if d, err := ParseDuration(lim.Window); err != nil || d <= 0 {
			return fmt.Errorf("limits[%d]: invalid window %q", i, lim.Window)
		}
		if lim.WindowMode != "" && lim.WindowMode != PolicyWindowSliding && lim.WindowMode != PolicyWindowFixed {
			return fmt.Errorf("limits[%d]: unknown windowMode %q (expected sliding or fixed)", i, lim.WindowMode)
		}
		if lim.Action != "" && lim.Action != PolicyActionReject && lim.Action != PolicyActionThrottle && lim.Action != PolicyActionWarn {
			return fmt.Errorf("limits[%d]: unknown action %q (expected reject, throttle, or warn)", i, lim.Action)
		}
	}
	return nil
}

// TokenPolicyID returns the canonical managed policy ID for one token limit.
// Uses ':' which is disallowed in YAML policy IDs, guaranteeing collision freedom.
func TokenPolicyID(tokenID string, index int) string {
	return fmt.Sprintf("token:%s:%d", tokenID, index)
}

// CompileTokenPolicies compiles inline limits from enabled tokens into a PolicySet.
func CompileTokenPolicies(tokenLimits map[string][]TokenLimitSpec) *PolicySet {
	if len(tokenLimits) == 0 {
		return emptyPolicySet()
	}
	ids := make([]string, 0, len(tokenLimits))
	for id, lims := range tokenLimits {
		if len(lims) > 0 {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	set := &PolicySet{byID: map[string]*Policy{}}
	enabled := true
	for _, tokenID := range ids {
		for idx, lim := range tokenLimits[tokenID] {
			action := lim.Action
			if action == "" {
				action = PolicyActionReject
			}
			windowMode := lim.WindowMode
			if windowMode == "" {
				windowMode = PolicyWindowSliding
			}
			pol := &Policy{
				ID:          TokenPolicyID(tokenID, idx),
				Enabled:     &enabled,
				Description: fmt.Sprintf("managed limit for token %q", tokenID),
				Match: []PolicyMatch{{
					Field: "token_id",
					Op:    PolicyOpExact,
					Value: tokenID,
				}},
				GroupBy: []string{"token_id"},
				Limit: PolicyLimit{
					Metric:     lim.Metric,
					Amount:     lim.Amount,
					Window:     lim.Window,
					WindowMode: windowMode,
					Action:     action,
				},
			}
			set.Policies = append(set.Policies, pol)
			set.byID[pol.ID] = pol
			set.enabled = append(set.enabled, pol)
		}
	}
	return set
}

// MergePolicies combines multiple PolicySets into one immutable PolicySet.
// Later sets do not overwrite earlier policies with the same ID.
func MergePolicies(sets ...*PolicySet) *PolicySet {
	merged := &PolicySet{byID: map[string]*Policy{}}
	for _, s := range sets {
		if s == nil {
			continue
		}
		for _, p := range s.Policies {
			if p == nil || merged.byID[p.ID] != nil {
				continue
			}
			merged.Policies = append(merged.Policies, p)
			merged.byID[p.ID] = p
			if p.IsEnabled() {
				merged.enabled = append(merged.enabled, p)
			}
		}
	}
	return merged
}
