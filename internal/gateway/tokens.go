package gateway

import (
	"crypto/subtle"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/gateway/ledger"
	"github.com/lidessen/crabbro/internal/shared"
)

const tokenTouchMinInterval = 30 * time.Second

type tokenSnapshot struct {
	byHash    map[string]ledger.TokenRecord
	all       []ledger.TokenRecord
	hasAny    bool
	hasActive bool
}

type tokenTouchState struct {
	at time.Time
	ip string
}

// EffectivePolicies returns the merged policy set combining declarative
// policies.yaml rules with compiled inline limits from active gateway tokens.
func (g *Gateway) EffectivePolicies() *config.PolicySet {
	if g == nil {
		return nil
	}
	if set := g.effectivePolicies.Load(); set != nil {
		return set
	}
	if g.Config != nil {
		return g.Config.Snapshot().Policies
	}
	return nil
}

func (g *Gateway) syncEffectivePolicies(cfgPolicies *config.PolicySet) {
	if g == nil {
		return
	}
	if cfgPolicies == nil && g.Config != nil {
		cfgPolicies = g.Config.Snapshot().Policies
	}
	ts := g.tokenState.Load()
	tokenLimits := map[string][]config.TokenLimitSpec{}
	if ts != nil {
		now := time.Now().UTC()
		for _, rec := range ts.all {
			if rec.IsActive(now) && len(rec.Limits) > 0 {
				tokenLimits[rec.ID] = rec.Limits
			}
		}
	}
	merged := config.MergePolicies(cfgPolicies, config.CompileTokenPolicies(tokenLimits))
	g.effectivePolicies.Store(merged)
	if g.Policy != nil {
		g.Policy.Sync(merged)
	}
}

func (g *Gateway) refreshTokens() error {
	if g == nil || g.Ledger == nil {
		return nil
	}
	records, err := g.Ledger.ListTokens()
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	next := &tokenSnapshot{
		byHash: make(map[string]ledger.TokenRecord, len(records)),
		all:    records,
		hasAny: len(records) > 0,
	}
	for _, rec := range records {
		next.byHash[rec.TokenHash] = rec
		if rec.IsActive(now) {
			next.hasActive = true
		}
	}
	g.tokenState.Store(next)
	g.syncEffectivePolicies(nil)
	return nil
}

func (g *Gateway) hasAnyNamedTokens() bool {
	if g == nil {
		return false
	}
	ts := g.tokenState.Load()
	return ts != nil && ts.hasAny
}

func (g *Gateway) hasActiveNamedTokens() bool {
	if g == nil {
		return false
	}
	ts := g.tokenState.Load()
	if ts == nil || !ts.hasAny {
		return false
	}
	now := time.Now().UTC()
	for _, rec := range ts.all {
		if rec.IsActive(now) {
			return true
		}
	}
	return false
}

func extractPresentedTokens(r *http.Request) []string {
	if r == nil {
		return nil
	}
	var out []string
	if auth := strings.TrimSpace(r.Header.Get("Authorization")); strings.HasPrefix(strings.ToLower(auth), "bearer ") {
		if tok := strings.TrimSpace(auth[len("bearer "):]); tok != "" {
			out = append(out, tok)
		}
	}
	for _, h := range []string{
		strings.TrimSpace(r.Header.Get("x-api-key")),
		strings.TrimSpace(r.Header.Get("x-goog-api-key")),
		strings.TrimSpace(r.URL.Query().Get("key")),
	} {
		if h != "" {
			out = append(out, h)
		}
	}
	return out
}

func (g *Gateway) lookupNamedToken(presented string) (ledger.TokenRecord, bool) {
	if g == nil || presented == "" {
		return ledger.TokenRecord{}, false
	}
	ts := g.tokenState.Load()
	if ts == nil || len(ts.byHash) == 0 {
		return ledger.TokenRecord{}, false
	}
	sum := ledger.HashGatewaySecret(presented)
	rec, ok := ts.byHash[sum]
	if !ok {
		return ledger.TokenRecord{}, false
	}
	if subtle.ConstantTimeCompare([]byte(rec.TokenHash), []byte(sum)) != 1 {
		return ledger.TokenRecord{}, false
	}
	return rec, true
}

func (g *Gateway) matchesMasterToken(presented string) bool {
	if g == nil || g.Token == "" || presented == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(presented), []byte(g.Token)) == 1
}

func (g *Gateway) touchTokenUsageAsync(tokenID, clientIP string, now time.Time) {
	if g == nil || g.Ledger == nil || tokenID == "" {
		return
	}
	g.touchMu.Lock()
	if g.lastTouch == nil {
		g.lastTouch = map[string]tokenTouchState{}
	}
	prev, ok := g.lastTouch[tokenID]
	if ok && prev.ip == clientIP && now.Sub(prev.at) < tokenTouchMinInterval {
		g.touchMu.Unlock()
		return
	}
	g.lastTouch[tokenID] = tokenTouchState{at: now, ip: clientIP}
	g.touchMu.Unlock()

	go func() {
		_ = g.Ledger.TouchTokenUsage(tokenID, clientIP, now)
	}()
}

func parseTokenExpiry(expiresAt, expiresIn string, now time.Time) (*time.Time, error) {
	expiresAt = strings.TrimSpace(expiresAt)
	expiresIn = strings.TrimSpace(expiresIn)
	if expiresAt != "" && expiresIn != "" {
		return nil, fmt.Errorf("specify either expiresAt or expiresIn, not both")
	}
	if expiresAt != "" {
		t, err := time.Parse(time.RFC3339, expiresAt)
		if err != nil {
			return nil, fmt.Errorf("invalid expiresAt %q (expected RFC3339 timestamp)", expiresAt)
		}
		if !t.After(now) {
			return nil, fmt.Errorf("expiresAt must be in the future")
		}
		utc := t.UTC()
		return &utc, nil
	}
	if expiresIn != "" {
		d, err := config.ParseDuration(expiresIn)
		if err != nil || d <= 0 {
			return nil, fmt.Errorf("invalid expiresIn %q (expected positive duration like 24h or 7d)", expiresIn)
		}
		utc := now.UTC().Add(d)
		return &utc, nil
	}
	return nil, nil
}

func toConfigTokenLimits(in []shared.GatewayTokenLimit) []config.TokenLimitSpec {
	if len(in) == 0 {
		return nil
	}
	out := make([]config.TokenLimitSpec, len(in))
	for i, lim := range in {
		out[i] = config.TokenLimitSpec{
			Metric:     strings.TrimSpace(lim.Metric),
			Amount:     lim.Amount,
			Window:     strings.TrimSpace(lim.Window),
			WindowMode: strings.TrimSpace(lim.WindowMode),
			Action:     strings.TrimSpace(lim.Action),
		}
	}
	return out
}

func fromConfigTokenLimits(in []config.TokenLimitSpec) []shared.GatewayTokenLimit {
	if len(in) == 0 {
		return nil
	}
	out := make([]shared.GatewayTokenLimit, len(in))
	for i, lim := range in {
		out[i] = shared.GatewayTokenLimit{
			Metric:     lim.Metric,
			Amount:     lim.Amount,
			Window:     lim.Window,
			WindowMode: lim.WindowMode,
			Action:     lim.Action,
		}
	}
	return out
}

func (g *Gateway) validateTokenScopeReferences(allowPlans, allowRoutes []string) error {
	if g == nil || g.Config == nil {
		return nil
	}
	snap := g.Config.Snapshot()
	if snap == nil {
		return nil
	}
	for _, planID := range allowPlans {
		if snap.AllPlans[planID] == nil {
			return fmt.Errorf("unknown plan %q", planID)
		}
	}
	if len(allowRoutes) > 0 {
		knownRoutes := make(map[string]bool, len(snap.Routes))
		for _, rt := range snap.Routes {
			if rt != nil {
				knownRoutes[rt.ID] = true
			}
		}
		for _, routeID := range allowRoutes {
			if !knownRoutes[routeID] {
				return fmt.Errorf("unknown route %q", routeID)
			}
		}
	}
	return nil
}

func (g *Gateway) tokenSummary(rec ledger.TokenRecord, now time.Time, usageByPolicy map[string]shared.GatewayTokenLimitUsage) shared.GatewayTokenSummary {
	s := shared.GatewayTokenSummary{
		ID:          rec.ID,
		Description: rec.Description,
		Prefix:      rec.TokenPrefix,
		Enabled:     rec.Enabled,
		Expired:     rec.IsExpired(now),
		AllowAll:    rec.AllowAll,
		AllowPlans:  append([]string(nil), rec.AllowPlans...),
		AllowRoutes: append([]string(nil), rec.AllowRoutes...),
		Limits:      fromConfigTokenLimits(rec.Limits),
		ExpiresAt:   rec.ExpiresAt,
		CreatedAt:   rec.CreatedAt,
		UpdatedAt:   rec.UpdatedAt,
		LastUsedAt:  rec.LastUsedAt,
		LastUsedIP:  rec.LastUsedIP,
	}
	if len(rec.Limits) > 0 && len(usageByPolicy) > 0 {
		for idx := range rec.Limits {
			if u, ok := usageByPolicy[config.TokenPolicyID(rec.ID, idx)]; ok {
				s.Usage = append(s.Usage, u)
			}
		}
	}
	return s
}

func (g *Gateway) tokenUsageMap(now time.Time) map[string]shared.GatewayTokenLimitUsage {
	out := map[string]shared.GatewayTokenLimitUsage{}
	if g == nil || g.Policy == nil {
		return out
	}
	set := g.EffectivePolicies()
	if set == nil {
		return out
	}
	for _, snap := range g.Policy.Usage(set, now) {
		if !strings.HasPrefix(snap.PolicyID, "token:") {
			continue
		}
		out[snap.PolicyID] = shared.GatewayTokenLimitUsage{
			Metric:     snap.Metric,
			Window:     snap.WindowSpec,
			WindowMode: snap.WindowMode,
			Action:     snap.Action,
			Used:       snap.Used,
			Limit:      snap.Limit,
			Remaining:  snap.Remaining,
			Status:     snap.Status,
		}
	}
	return out
}

// ListTokens returns all named gateway tokens with sanitized metadata and live limit usage.
func (g *Gateway) ListTokens() (shared.GatewayTokenListResponse, error) {
	if g == nil || g.Ledger == nil {
		return shared.GatewayTokenListResponse{Tokens: []shared.GatewayTokenSummary{}}, nil
	}
	records, err := g.Ledger.ListTokens()
	if err != nil {
		return shared.GatewayTokenListResponse{}, err
	}
	now := time.Now().UTC()
	usageMap := g.tokenUsageMap(now)
	out := make([]shared.GatewayTokenSummary, 0, len(records))
	for _, rec := range records {
		out = append(out, g.tokenSummary(rec, now, usageMap))
	}
	return shared.GatewayTokenListResponse{Tokens: out}, nil
}

// GetToken returns one sanitized token summary by ID.
func (g *Gateway) GetToken(id string) (shared.GatewayTokenSummary, error) {
	if g == nil || g.Ledger == nil {
		return shared.GatewayTokenSummary{}, fmt.Errorf("gateway token store is unavailable")
	}
	rec, err := g.Ledger.GetToken(id)
	if err != nil {
		return shared.GatewayTokenSummary{}, err
	}
	now := time.Now().UTC()
	return g.tokenSummary(rec, now, g.tokenUsageMap(now)), nil
}

// CreateToken mints a new named gateway token, persists only its SHA-256 hash
// and metadata in usage.db, and returns the plaintext secret once.
func (g *Gateway) CreateToken(req shared.GatewayTokenCreateRequest) (shared.GatewayTokenSecretResponse, error) {
	if g == nil || g.Ledger == nil {
		return shared.GatewayTokenSecretResponse{}, fmt.Errorf("gateway token store is unavailable")
	}
	now := time.Now().UTC()
	exp, err := parseTokenExpiry(req.ExpiresAt, req.ExpiresIn, now)
	if err != nil {
		return shared.GatewayTokenSecretResponse{}, err
	}
	plans, err := config.NormalizeScopeIDs(req.AllowPlans)
	if err != nil {
		return shared.GatewayTokenSecretResponse{}, fmt.Errorf("allowPlans: %w", err)
	}
	routes, err := config.NormalizeScopeIDs(req.AllowRoutes)
	if err != nil {
		return shared.GatewayTokenSecretResponse{}, fmt.Errorf("allowRoutes: %w", err)
	}
	if !req.AllowAll {
		if err := g.validateTokenScopeReferences(plans, routes); err != nil {
			return shared.GatewayTokenSecretResponse{}, err
		}
	}
	plaintext, prefix, hash, err := ledger.GenerateGatewaySecret()
	if err != nil {
		return shared.GatewayTokenSecretResponse{}, err
	}
	rec, err := g.Ledger.CreateToken(ledger.TokenRecord{
		ID:          req.ID,
		Description: req.Description,
		TokenPrefix: prefix,
		TokenHash:   hash,
		Enabled:     true,
		AllowAll:    req.AllowAll,
		AllowPlans:  plans,
		AllowRoutes: routes,
		Limits:      toConfigTokenLimits(req.Limits),
		ExpiresAt:   exp,
		CreatedAt:   now,
	})
	if err != nil {
		return shared.GatewayTokenSecretResponse{}, err
	}
	if err := g.refreshTokens(); err != nil {
		return shared.GatewayTokenSecretResponse{}, err
	}
	return shared.GatewayTokenSecretResponse{
		Token:  g.tokenSummary(rec, now, g.tokenUsageMap(now)),
		Secret: plaintext,
	}, nil
}

// UpdateToken updates description, access scope, inline limits, or expiry of token id.
func (g *Gateway) UpdateToken(id string, req shared.GatewayTokenUpdateRequest) (shared.GatewayTokenSummary, error) {
	if g == nil || g.Ledger == nil {
		return shared.GatewayTokenSummary{}, fmt.Errorf("gateway token store is unavailable")
	}
	now := time.Now().UTC()
	var newExpiry *time.Time
	hasExpiryUpdate := req.ClearExpiry || req.ExpiresAt != nil || req.ExpiresIn != nil
	if hasExpiryUpdate && !req.ClearExpiry {
		var expAt, expIn string
		if req.ExpiresAt != nil {
			expAt = *req.ExpiresAt
		}
		if req.ExpiresIn != nil {
			expIn = *req.ExpiresIn
		}
		var err error
		newExpiry, err = parseTokenExpiry(expAt, expIn, now)
		if err != nil {
			return shared.GatewayTokenSummary{}, err
		}
	}

	rec, err := g.Ledger.UpdateToken(id, func(r *ledger.TokenRecord) error {
		if req.Description != nil {
			r.Description = *req.Description
		}
		if req.AllowAll != nil {
			r.AllowAll = *req.AllowAll
		}
		scopeTouched := false
		if req.AllowPlans != nil {
			plans, err := config.NormalizeScopeIDs(*req.AllowPlans)
			if err != nil {
				return fmt.Errorf("allowPlans: %w", err)
			}
			r.AllowPlans = plans
			scopeTouched = true
		}
		if req.AllowRoutes != nil {
			routes, err := config.NormalizeScopeIDs(*req.AllowRoutes)
			if err != nil {
				return fmt.Errorf("allowRoutes: %w", err)
			}
			r.AllowRoutes = routes
			scopeTouched = true
		}
		if scopeTouched && !r.AllowAll {
			if err := g.validateTokenScopeReferences(r.AllowPlans, r.AllowRoutes); err != nil {
				return err
			}
		}
		if req.Limits != nil {
			r.Limits = toConfigTokenLimits(*req.Limits)
		}
		if hasExpiryUpdate {
			if req.ClearExpiry {
				r.ExpiresAt = nil
			} else {
				r.ExpiresAt = newExpiry
			}
		}
		return nil
	})
	if err != nil {
		return shared.GatewayTokenSummary{}, err
	}
	if err := g.refreshTokens(); err != nil {
		return shared.GatewayTokenSummary{}, err
	}
	return g.tokenSummary(rec, now, g.tokenUsageMap(now)), nil
}

// ToggleToken enables or disables an existing gateway token.
func (g *Gateway) ToggleToken(id string, enabled bool) (shared.GatewayTokenSummary, error) {
	if g == nil || g.Ledger == nil {
		return shared.GatewayTokenSummary{}, fmt.Errorf("gateway token store is unavailable")
	}
	rec, err := g.Ledger.UpdateToken(id, func(r *ledger.TokenRecord) error {
		r.Enabled = enabled
		return nil
	})
	if err != nil {
		return shared.GatewayTokenSummary{}, err
	}
	if err := g.refreshTokens(); err != nil {
		return shared.GatewayTokenSummary{}, err
	}
	now := time.Now().UTC()
	return g.tokenSummary(rec, now, g.tokenUsageMap(now)), nil
}

// RotateToken replaces the secret of token id with a newly minted credential
// and returns the new plaintext secret once.
func (g *Gateway) RotateToken(id string) (shared.GatewayTokenSecretResponse, error) {
	if g == nil || g.Ledger == nil {
		return shared.GatewayTokenSecretResponse{}, fmt.Errorf("gateway token store is unavailable")
	}
	plaintext, prefix, hash, err := ledger.GenerateGatewaySecret()
	if err != nil {
		return shared.GatewayTokenSecretResponse{}, err
	}
	rec, err := g.Ledger.UpdateToken(id, func(r *ledger.TokenRecord) error {
		r.TokenPrefix = prefix
		r.TokenHash = hash
		return nil
	})
	if err != nil {
		return shared.GatewayTokenSecretResponse{}, err
	}
	if err := g.refreshTokens(); err != nil {
		return shared.GatewayTokenSecretResponse{}, err
	}
	now := time.Now().UTC()
	return shared.GatewayTokenSecretResponse{
		Token:  g.tokenSummary(rec, now, g.tokenUsageMap(now)),
		Secret: plaintext,
	}, nil
}

// DeleteToken permanently revokes a named gateway token.
func (g *Gateway) DeleteToken(id string) error {
	if g == nil || g.Ledger == nil {
		return fmt.Errorf("gateway token store is unavailable")
	}
	if err := g.Ledger.DeleteToken(id); err != nil {
		return err
	}
	g.touchMu.Lock()
	delete(g.lastTouch, id)
	g.touchMu.Unlock()
	return g.refreshTokens()
}
