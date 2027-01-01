// Package gateway hosts Crabbro's multi-protocol LLM & Decision gateway.
package gateway

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lidessen/crabbro/internal/capture"
	"github.com/lidessen/crabbro/internal/gateway/advisor"
	"github.com/lidessen/crabbro/internal/gateway/codec"
	"github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/gateway/executor"
	"github.com/lidessen/crabbro/internal/gateway/ir"
	"github.com/lidessen/crabbro/internal/gateway/ledger"
	"github.com/lidessen/crabbro/internal/gateway/policy"
	"github.com/lidessen/crabbro/internal/gateway/provider"
	"github.com/lidessen/crabbro/internal/gateway/quota"
	"github.com/lidessen/crabbro/internal/gateway/reqattr"
	"github.com/lidessen/crabbro/internal/gateway/router"
	"github.com/lidessen/crabbro/internal/secret"
	"github.com/lidessen/crabbro/internal/shared"
	"github.com/lidessen/crabbro/internal/transform"
	wire "github.com/lidessen/crabbro/pkg/api"
)

// Options configures the LLM & Decision Gateway daemon subsystem.
type Options struct {
	OnConfigChange           func(*config.Snapshot)
	DeferInitialConfigChange bool
	Providers                *provider.Registry
	ListenAddr               string
	Token                    string
	TrustedProxies           []string // IPs/CIDRs allowed to supply X-Forwarded-For / X-Real-IP
	NoAuthCIDRs              []string // Client IPs/CIDRs allowed tokenless access (e.g. local container bridge)
	CaptureMode              string   // preview | metadata-only | off
	MaxRequestBody           int64
	UsageRetention           time.Duration
	RootDir                  string // ~/.crabbro/gateway
}

// Gateway owns the HTTP reverse-gateway listener, immutable config snapshots,
// quota ledger, router, and failover executor.
type Gateway struct {
	ListenAddr     string
	Token          string
	trustedProxies *reqattr.TrustedProxies
	noAuthCIDRs    *reqattr.TrustedProxies
	Providers      *provider.Registry
	Config         *config.Store
	Ledger         *ledger.Store
	Secrets        *secret.Store
	Sessions       *router.SessionCacheStore
	Health         *router.HealthStore
	Router         *router.Router
	Quotas         *quota.Syncer
	Executor       *executor.Executor
	Policy         *policy.Engine
	Sink           capture.ExchangeSink

	tokenState        atomic.Pointer[tokenSnapshot]
	effectivePolicies atomic.Pointer[config.PolicySet]
	touchMu           sync.Mutex
	lastTouch         map[string]tokenTouchState

	maxBody        int64
	server         *http.Server
	listener       net.Listener
	startOnce      sync.Once
	mu             sync.Mutex
	closed         bool
	quotaCancel    context.CancelFunc
	offloadSyncErr string
}

// New initializes a Gateway rooted at opt.RootDir using shared secrets and sink.
func New(opt Options, secrets *secret.Store, sink capture.ExchangeSink) (*Gateway, error) {
	if opt.RootDir == "" {
		return nil, fmt.Errorf("gateway root directory is required")
	}
	if opt.ListenAddr == "" {
		opt.ListenAddr = shared.DefaultGatewayAddr
	}
	if opt.CaptureMode == "" {
		opt.CaptureMode = executor.CapturePreview
	}
	if opt.MaxRequestBody <= 0 {
		opt.MaxRequestBody = shared.DefaultMaxGatewayRequestBody
	}
	if opt.UsageRetention <= 0 {
		opt.UsageRetention = shared.DefaultGatewayUsageRetention
	}
	trustedProxies, err := reqattr.ParseTrustedProxies(opt.TrustedProxies)
	if err != nil {
		return nil, fmt.Errorf("invalid gateway trusted_proxies: %w", err)
	}
	noAuthCIDRs, err := reqattr.ParseTrustedProxies(opt.NoAuthCIDRs)
	if err != nil {
		return nil, fmt.Errorf("invalid gateway no_auth_cidrs: %w", err)
	}

	reg := opt.Providers
	if reg == nil {
		reg = provider.DefaultRegistry
	}
	cfg := config.OpenWithRegistry(opt.RootDir, reg)
	ldg, err := ledger.Open(filepath.Join(opt.RootDir, "usage.db"), opt.UsageRetention)
	if err != nil {
		return nil, err
	}

	sess := router.NewSessionCacheStore(4096)
	health := router.NewWarmHealthStore(ldg, time.Now())
	rtr := router.New(secrets, sess, health, ldg)
	rtr.Providers = reg
	qs := quota.New(secrets, opt.RootDir)
	qs.SetProviders(reg)
	qs.ResetHistory = ldg
	rtr.Quotas = qs
	exec := executor.New(rtr, secrets, ldg, sink)
	exec.Providers = reg
	exec.Bridge = codec.NewBridge()
	exec.CaptureMode = opt.CaptureMode
	exec.MaxRequestBody = opt.MaxRequestBody
	policyEngine := policy.NewEngineWithStore(ledgerPolicyStore{ldg})
	exec.Policy = policyEngine

	gw := &Gateway{
		ListenAddr:     opt.ListenAddr,
		Token:          opt.Token,
		trustedProxies: trustedProxies,
		noAuthCIDRs:    noAuthCIDRs,
		Providers:      reg,
		Config:         cfg,
		Ledger:         ldg,
		Secrets:        secrets,
		Sessions:       sess,
		Health:         health,
		Router:         rtr,
		Quotas:         qs,
		Executor:       exec,
		Policy:         policyEngine,
		Sink:           sink,
		maxBody:        opt.MaxRequestBody,
	}

	rtr.DecisionCaller = gw.InvokeDecision
	qs.OnAutoReset = func(planID, scope string, _ quota.ResetOutcome) {
		gw.quotaResetSucceeded(planID, scope)
	}
	// Expiry reminders are emitted at most once per coupon/window and reuse
	// the existing event surface; only sanitized fields cross the boundary.
	qs.OnExpiryReminder = func(r quota.QuotaReminder) {
		if gw == nil || gw.Sink == nil {
			return
		}
		gw.Sink.Emit(shared.EventGatewayQuotaExpiring, "", map[string]any{
			"plan":      r.PlanID,
			"kind":      r.Kind,
			"scope":     r.Scope,
			"expiresAt": r.ExpiresAt.UTC().Format(time.RFC3339),
		})
	}
	// Upstream exhaustion/rate-limit cooling raises the opt-in auto-reset
	// evaluation on a detached context so request handling never blocks.
	exec.AutoResetSignal = func(planID string) {
		gw.Quotas.AutoResetAsync(func() map[string]*config.Plan { return gw.Config.Snapshot().AllPlans }, planID, true)
	}
	cfg.OnChange = func(snap *config.Snapshot) {
		if gw != nil {
			gw.syncEffectivePolicies(snap.Policies)
		}
		if opt.OnConfigChange != nil {
			opt.OnConfigChange(snap)
		}
		if sink != nil {
			policyCount := 0
			if ep := gw.EffectivePolicies(); ep != nil {
				policyCount = len(ep.All())
			}
			sink.Emit(shared.EventGatewayConfigChanged, "", map[string]any{
				"generation": snap.Generation,
				"plans":      len(snap.Plans),
				"routes":     len(snap.Routes),
				"policies":   policyCount,
			})
		}
	}
	exec.PolicySource = func(_ *config.Snapshot) *config.PolicySet {
		return gw.EffectivePolicies()
	}
	if err := gw.refreshTokens(); err != nil {
		_ = ldg.Close()
		return nil, err
	}
	if !opt.DeferInitialConfigChange && opt.OnConfigChange != nil {
		opt.OnConfigChange(cfg.Snapshot())
	}
	health.OnChange = func(planID, state, reason string) {
		if sink != nil {
			sink.Emit(shared.EventGatewayPlanHealthChanged, "", map[string]any{
				"plan":   planID,
				"state":  state,
				"reason": reason,
			})
		}
	}
	return gw, nil
}

// Start starts the gateway HTTP listener. Non-loopback binds require either a
// configured master gateway token or at least one active named gateway token.
func (g *Gateway) Start() error {
	if !isLoopbackListen(g.ListenAddr) && strings.TrimSpace(g.Token) == "" && !g.hasActiveNamedTokens() {
		return fmt.Errorf("non-loopback gateway listener %q requires a gateway token via CRABBRO_GATEWAY_TOKEN or --gateway-token-file, or at least one enabled gateway token", g.ListenAddr)
	}
	var err error
	g.startOnce.Do(func() {
		var ln net.Listener
		ln, err = net.Listen("tcp", g.ListenAddr)
		if err != nil {
			return
		}
		g.mu.Lock()
		g.listener = ln
		g.server = &http.Server{
			Handler:           g,
			ReadHeaderTimeout: 30 * time.Second,
			IdleTimeout:       120 * time.Second,
		}
		ctx, cancel := context.WithCancel(context.Background())
		g.quotaCancel = cancel
		g.mu.Unlock()
		go g.Quotas.Run(ctx, func() map[string]*config.Plan { return g.Config.Snapshot().AllPlans })
		go func() {
			if serveErr := g.server.Serve(ln); serveErr != nil && serveErr != http.ErrServerClosed {
				// listener closed or stopped
			}
		}()
	})
	return err
}

// Stop gracefully shuts down the gateway HTTP server, transport pool, and usage.db.
func (g *Gateway) Stop() error {
	if g == nil {
		return nil
	}
	g.mu.Lock()
	if g.closed {
		g.mu.Unlock()
		return nil
	}
	g.closed = true
	srv := g.server
	cancel := g.quotaCancel
	g.mu.Unlock()
	if cancel != nil {
		cancel()
	}

	var err error
	if srv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		err = srv.Shutdown(ctx)
		cancel()
	}
	if g.Executor != nil && g.Executor.Transports != nil {
		g.Executor.Transports.Close()
	}
	if g.Ledger != nil {
		_ = g.Ledger.Close()
	}
	return err
}

// Addr returns the bound TCP address (or configured ListenAddr before Start).
func (g *Gateway) Addr() string {
	if g == nil {
		return ""
	}
	g.mu.Lock()
	ln := g.listener
	g.mu.Unlock()
	if ln != nil {
		return ln.Addr().String()
	}
	return g.ListenAddr
}

// ServeHTTP handles incoming gateway requests across all 6 protocols and /p/{profile}/...
// Every request passes through reqattr.Middleware so downstream layers can read
// standardized attributes via reqattr.FromContext(r.Context()).
func (g *Gateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	reqattr.Middleware(g.trustedProxies, http.HandlerFunc(g.serveAuthenticated)).ServeHTTP(w, r)
}

func (g *Gateway) serveAuthenticated(w http.ResponseWriter, r *http.Request) {
	presented := extractPresentedTokens(r)
	for _, tok := range presented {
		if rec, ok := g.lookupNamedToken(tok); ok {
			if !rec.Enabled {
				writeJSONError(w, http.StatusUnauthorized, "unauthorized", "gateway token is disabled")
				return
			}
			now := time.Now().UTC()
			if rec.IsExpired(now) {
				writeJSONError(w, http.StatusUnauthorized, "unauthorized", "gateway token has expired")
				return
			}
			ctx := config.WithAccessScope(r.Context(), rec.AccessScope())
			clientIP := ""
			if attrs := reqattr.FromContext(ctx); attrs != nil {
				if ipVal, ok := attrs.Lookup("client_ip"); ok {
					clientIP, _ = ipVal.(string)
				}
				ctx = reqattr.WithContext(ctx, attrs.WithTokenID(rec.ID))
			}
			r = r.WithContext(ctx)
			g.touchTokenUsageAsync(rec.ID, clientIP, now)
			g.serveIngress(w, r)
			return
		}
	}

	for _, tok := range presented {
		if g.matchesMasterToken(tok) {
			g.serveIngress(w, r)
			return
		}
	}

	if isLoopbackRequest(r) || g.isNoAuthRequest(r) {
		// Reject explicitly-minted cb_gw_ tokens that are unknown/revoked even on
		// loopback or no-auth CIDRs, while allowing tokenless and dummy-key calls.
		for _, tok := range presented {
			if strings.HasPrefix(tok, ledger.GatewayTokenPrefix) {
				writeJSONError(w, http.StatusUnauthorized, "unauthorized", "invalid gateway token")
				return
			}
		}
		g.serveIngress(w, r)
		return
	}

	if !isLoopbackListen(g.ListenAddr) || g.Token != "" || g.hasAnyNamedTokens() {
		writeJSONError(w, http.StatusUnauthorized, "unauthorized", "invalid gateway token")
		return
	}

	g.serveIngress(w, r)
}

func isLoopbackRequest(r *http.Request) bool {
	if r == nil {
		return false
	}
	attrs := reqattr.FromContext(r.Context())
	if attrs == nil {
		return false
	}
	v, ok := attrs.Lookup("is_loopback")
	loopback, _ := v.(bool)
	return ok && loopback
}

func (g *Gateway) isNoAuthRequest(r *http.Request) bool {
	if g == nil || g.noAuthCIDRs == nil || r == nil {
		return false
	}
	attrs := reqattr.FromContext(r.Context())
	if attrs == nil {
		return false
	}
	v, ok := attrs.Lookup("client_ip")
	if !ok {
		return false
	}
	ipStr, _ := v.(string)
	addr, err := netip.ParseAddr(strings.TrimSpace(ipStr))
	if err != nil {
		return false
	}
	return g.noAuthCIDRs.Contains(addr)
}

func (g *Gateway) serveIngress(w http.ResponseWriter, r *http.Request) {
	var body []byte
	if r.Body != nil && r.Method == http.MethodPost {
		lr := io.LimitReader(r.Body, g.maxBody+1)
		var err error
		body, err = io.ReadAll(lr)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "bad_request", "failed reading request body")
			return
		}
		if int64(len(body)) > g.maxBody {
			writeJSONError(w, http.StatusRequestEntityTooLarge, "invalid_request_error", fmt.Sprintf("request body exceeds %d bytes", g.maxBody))
			return
		}
		var status int
		body, status = decodeGzipRequestBody(r, body, g.maxBody)
		if status == http.StatusRequestEntityTooLarge {
			writeJSONError(w, status, "invalid_request_error", fmt.Sprintf("decompressed request body exceeds %d bytes", g.maxBody))
			return
		}
		if status != 0 {
			writeJSONError(w, status, "invalid_request_error", "invalid gzip request body")
			return
		}
	}

	ingress, err := codec.ParseIngress(r, body)
	if err != nil {
		writeJSONError(w, http.StatusNotFound, "invalid_request_error", err.Error())
		return
	}

	snap := g.Config.Snapshot()
	if ingress.Action == "models" {
		g.serveModels(w, r, snap, ingress.Profile)
		return
	}
	handler := advisor.Handler{Executor: g.Executor, Token: g.Token, MaxBody: g.maxBody}
	if policy := handler.LocalPolicy(snap, ingress); policy != nil && handler.Serve(w, r, snap, ingress, body, policy) {
		return
	}
	g.Executor.ServeHTTP(w, r, snap, ingress, body)
}

// decodeGzipRequestBody transparently decompresses a gzip-encoded request body.
// It returns a non-zero HTTP status on failure and 0 when the body is ready to
// use (including pass-through for absent or unsupported Content-Encoding).
func decodeGzipRequestBody(r *http.Request, body []byte, maxBody int64) ([]byte, int) {
	if r == nil || r.Header == nil {
		return body, 0
	}
	if !strings.EqualFold(strings.TrimSpace(r.Header.Get("Content-Encoding")), "gzip") {
		return body, 0
	}
	zr, err := gzip.NewReader(bytes.NewReader(body))
	if err != nil {
		return nil, http.StatusBadRequest
	}
	defer zr.Close()
	out, err := io.ReadAll(io.LimitReader(zr, maxBody+1))
	if err != nil {
		return nil, http.StatusBadRequest
	}
	if int64(len(out)) > maxBody {
		return nil, http.StatusRequestEntityTooLarge
	}
	r.Header.Del("Content-Encoding")
	r.Header.Del("Content-Length")
	r.ContentLength = int64(len(out))
	r.Body = io.NopCloser(bytes.NewReader(out))
	return out, 0
}

func (g *Gateway) serveModels(w http.ResponseWriter, r *http.Request, snap *config.Snapshot, profile string) {
	familyFilter := config.FamilyGenerative
	if r != nil && r.URL != nil {
		switch raw := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("family"))); raw {
		case "", config.FamilyGenerative:
			familyFilter = config.FamilyGenerative
		case config.FamilyDecision:
			familyFilter = config.FamilyDecision
		case "all":
			familyFilter = "all"
		default:
			writeJSONError(w, http.StatusBadRequest, "invalid_request_error", "family must be generative, decision, or all")
			return
		}
	}
	matchesFamily := func(family string) bool {
		return familyFilter == "all" || family == familyFilter
	}

	items := map[string]map[string]any{}
	add := func(id, owner, kind, family string) {
		if id == "" || strings.ContainsAny(id, "*?") || !matchesFamily(family) {
			return
		}
		if _, ok := items[id]; ok {
			return
		}
		items[id] = map[string]any{
			"id":           id,
			"object":       "model",
			"created":      int64(0),
			"owned_by":     owner,
			"crabbro_kind": kind,
			"family":       family,
		}
	}
	if snap != nil {
		var access *config.AccessScope
		if r != nil {
			access = config.AccessScopeFromContext(r.Context())
		}
		for _, rt := range snap.Routes {
			if !rt.IsEnabled() {
				continue
			}
			if access != nil {
				if !access.AllowsRoute(rt.ID) {
					continue
				}
				if !access.IsUnrestricted() && len(access.AllowPlans) > 0 {
					hasAllowedTarget := false
					for _, tgt := range rt.Targets {
						if tgt.IsEnabled() && access.AllowsRouteTargetPlan(tgt.Plan) {
							hasAllowedTarget = true
							break
						}
					}
					if !hasAllowedTarget {
						continue
					}
				}
			}
			if len(rt.Match.Profiles) > 0 {
				found := false
				for _, p := range rt.Match.Profiles {
					if p == profile {
						found = true
						break
					}
				}
				if !found {
					continue
				}
			}
			add(rt.ID, "crabbro", "route", rt.EffectiveFamily())
			for _, m := range rt.Match.Models {
				add(m, "crabbro", "route", rt.EffectiveFamily())
			}
		}
		for _, plan := range snap.AllPlans {
			if !plan.DirectEnabled() || !plan.AllowsDirectProfile(profile) {
				continue
			}
			if access != nil && !access.AllowsDirectPlan(plan.ID) {
				continue
			}
			if g.Secrets != nil && !planHasSecret(plan, g.Secrets) {
				continue
			}
			for model, ms := range plan.Models {
				if ms == nil {
					continue
				}
				family := ""
				for proto, ep := range plan.Endpoints {
					if ep == nil {
						continue
					}
					allowed := len(ms.Endpoints) == 0
					for _, p := range ms.Endpoints {
						if p == proto {
							allowed = true
							break
						}
					}
					if !allowed {
						continue
					}
					if config.ProtocolFamily(proto) == config.FamilyGenerative {
						family = config.FamilyGenerative
						break
					}
					if config.ProtocolFamily(proto) == config.FamilyDecision {
						family = config.FamilyDecision
					}
				}
				if family != "" {
					add(plan.ID+"/"+model, plan.ID, "direct", family)
				}
			}
		}
	}
	ids := make([]string, 0, len(items))
	for id := range items {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	data := make([]map[string]any, 0, len(ids))
	for _, id := range ids {
		data = append(data, items[id])
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"object": "list", "data": data})
}

// InvokeDecision routes an internal DecisionRequest through the named decision route.
func (g *Gateway) InvokeDecision(ctx context.Context, routeID string, req *ir.DecisionRequest) (*ir.DecisionResponse, error) {
	if g == nil || g.Config == nil || g.Executor == nil {
		return nil, fmt.Errorf("gateway is not initialized")
	}
	if routeID == "" {
		routeID = "decision"
	}
	return g.Executor.ExecuteDecision(ctx, g.Config.Snapshot(), routeID, req)
}

func planHasSecret(p *config.Plan, secrets *secret.Store) bool {
	return secrets != nil && secrets.Has(p.CredentialRef())
}

// DecisionStatus reports whether an enabled decision route exists and its primary target.
func (g *Gateway) DecisionStatus(routeID string) (configured bool, provider, model, routeName string) {
	if g == nil || g.Config == nil {
		return false, "", "", ""
	}
	if routeID == "" {
		routeID = "decision"
	}
	snap := g.Config.Snapshot()
	for _, rt := range snap.Routes {
		if rt.ID == routeID && rt.IsEnabled() && rt.EffectiveFamily() == config.FamilyDecision {
			for _, tgt := range rt.Targets {
				if !tgt.IsEnabled() {
					continue
				}
				pl := snap.Plans[tgt.Plan]
				if pl == nil {
					continue
				}
				if g.Secrets != nil && !planHasSecret(pl, g.Secrets) {
					continue
				}
				ep := tgt.EndpointProtocol
				if ep == "" {
					for k := range pl.Endpoints {
						ep = k
						break
					}
				}
				return true, ep, tgt.Model, rt.ID
			}
		}
	}
	return false, "", "", ""
}

// SetOffloadSyncError records or clears the latest managed offload rule sync error
// so Gateway.Status().Diagnostics surfaces rule-sync collisions and failures.
func (g *Gateway) SetOffloadSyncError(err error) {
	if g == nil {
		return
	}
	msg := ""
	if err != nil {
		msg = err.Error()
	}
	g.mu.Lock()
	g.offloadSyncErr = msg
	g.mu.Unlock()
}

// Status returns the control-API view of the gateway subsystem.
func (g *Gateway) Status() shared.GatewayStatusResponse {
	if g == nil {
		return shared.GatewayStatusResponse{Enabled: false}
	}
	snap := g.Config.Snapshot()
	now := time.Now().UTC()
	healthy, cooling := 0, 0
	for _, p := range snap.Plans {
		if c, _, _ := g.Health.IsPlanCooling(p.ID, now); c || g.Health.IsQuotaBlocked(p.ID, p.CredentialRef()) {
			cooling++
			continue
		}
		healthy++
	}
	diags := append([]shared.Diagnostic(nil), snap.Diagnostics...)
	g.mu.Lock()
	syncErr := g.offloadSyncErr
	g.mu.Unlock()
	if syncErr != "" {
		diags = append(diags, shared.Diagnostic{Path: "$.offload", Message: "offload rule sync failed: " + syncErr})
	}
	return shared.GatewayStatusResponse{
		Enabled:            true,
		ListenAddr:         g.Addr(),
		SnapshotGeneration: snap.Generation,
		PlanCount:          len(snap.AllPlans),
		RouteCount:         len(snap.AllRoutes),
		HealthyPlans:       healthy,
		CoolingPlans:       cooling,
		Diagnostics:        diags,
	}
}

// Plans returns redacted plan configurations, live cooldowns, and rolling window usage.
func (g *Gateway) Plans() shared.GatewayPlanListResponse {
	snap := g.Config.Snapshot()
	now := time.Now().UTC()
	ids := make([]string, 0, len(snap.AllPlans))
	for id := range snap.AllPlans {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	out := make([]shared.GatewayPlanStatus, 0, len(ids))
	for _, id := range ids {
		p := snap.AllPlans[id]
		eps := make([]string, 0, len(p.Endpoints))
		for k := range p.Endpoints {
			eps = append(eps, k)
		}
		sort.Strings(eps)
		mods := make([]string, 0, len(p.Models))
		for k := range p.Models {
			mods = append(mods, k)
		}
		sort.Strings(mods)
		ref := p.CredentialRef()
		hasSec := planHasSecret(p, g.Secrets)
		hs := g.Health.SnapshotWithCredential(id, ref, hasSec, now)
		var keyState *wire.GatewayKeyHealth
		if key := hs.KeyState; key != nil {
			keyState = &wire.GatewayKeyHealth{Ref: ref, Present: hasSec, Disabled: key.Disabled, Healthy: hasSec && key.Healthy, CooldownUntil: key.CooldownUntil, LastError: key.LastError}
			for _, model := range key.CoolingModels {
				keyState.CoolingModels = append(keyState.CoolingModels, wire.GatewayModelCooldown{Model: model.Model, Until: model.Until, Reason: model.Reason})
			}
		}
		supportsReset, resetScopes := g.Quotas.ResetCapabilities(p)
		provider := resolvePlanStatusProvider(p)
		modelFamilies, familyByModel := planModelFamilyMetadata(p)
		out = append(out, shared.GatewayPlanStatus{
			ID:       p.ID,
			Provider: &provider,
			SIWC: func() *shared.GatewaySIWCRefs {
				if p.SIWC == nil {
					return nil
				}
				return &shared.GatewaySIWCRefs{SessionRef: p.SIWC.SessionRef, HostIDRef: p.SIWC.HostIDRef}
			}(),
			Enabled:              p.IsEnabled(),
			SupportsReset:        supportsReset,
			SupportedResetScopes: resetScopes,
			QuotaReminder:        wire.PlanQuotaReminderSpec(p.QuotaReminder),
			AutoReset: func() *shared.PlanAutoResetSpec {
				if !p.AutoReset.Enabled && len(p.AutoReset.Scopes) == 0 && p.AutoReset.ExpiringWithin == "" && p.AutoReset.MinInterval == "" && p.AutoReset.Safeguard == (config.SafeguardSpec{}) {
					return nil
				}
				return &shared.PlanAutoResetSpec{
					Enabled:        p.AutoReset.Enabled,
					Safeguard:      wire.PlanResetSafeguardSpec(p.AutoReset.Safeguard),
					Scopes:         p.AutoReset.EffectiveAutoResetScopes(),
					ExpiringWithin: p.AutoReset.ExpiringWithin,
					MinInterval:    p.AutoReset.MinInterval,
				}
			}(),
			DirectEnabled: p.DirectEnabled(),
			DirectProfiles: func() []string {
				if p.Direct == nil {
					return nil
				}
				return p.Direct.Profiles
			}(),
			Description:        p.Description,
			Billing:            p.Billing.Clone(),
			TransformSummary:   planTransformSummary(p),
			OffloadCount:       len(p.Offload),
			Credential:         p.Credential,
			QuotaCredential:    p.QuotaCredential,
			HasSecret:          hasSec,
			KeyState:           keyState,
			Endpoints:          eps,
			Models:             mods,
			ModelFamilies:      modelFamilies,
			ModelFamilyByModel: familyByModel,
			Healthy:            hs.Healthy,
			CooldownUntil:      hs.CooldownUntil,
			CooldownScope:      hs.CooldownScope,
			LastError: func() string {
				if !hs.Healthy {
					return hs.LastError
				}
				return ""
			}(),
			HistoricalLastError: func() string {
				if hs.Healthy {
					return hs.LastError
				}
				return ""
			}(),
			InFlight:      hs.InFlight,
			ErrorEWMA:     hs.ErrorEWMA,
			LatencyEWMAMs: hs.LatencyEWMAMs,
			Windows:       g.Router.ComputeWindowUsage(p, now),
			Nav:           g.Router.NavLaneStatuses(p, hasSec, now),
			RemoteQuota:   func() *quota.RemoteQuota { q, _ := g.Quotas.Get(id); return q }(),
		})
	}
	return shared.GatewayPlanListResponse{Plans: out}
}

// planTransformSummary exposes operation counts only, never configuration values.
func planTransformSummary(p *config.Plan) string {
	counts := make(map[string]int)
	request := func(s transform.Spec) {
		counts["body rewrite"] += len(s.BodyRewrites)
		counts["drop body field"] += len(s.DropBodyFields)
		counts["rename body field"] += len(s.RenameBodyFields)
		counts["set body field"] += len(s.SetBodyFields)
		counts["strip header"] += len(s.StripHeaders)
		counts["set header"] += len(s.SetHeaders)
		counts["query edit"] += len(s.Query)
		if s.Path != nil {
			counts["path edit"]++
		}
		if s.PathPrefix != nil {
			counts["path edit"]++
		}
	}
	response := func(s transform.ResponseSpec) {
		counts["response strip header"] += len(s.StripHeaders)
		counts["response set header"] += len(s.SetHeaders)
		counts["response drop body field"] += len(s.DropBodyFields)
		counts["response rename body field"] += len(s.RenameBodyFields)
		counts["response set body field"] += len(s.SetBodyFields)
		if s.UnwrapPath != "" {
			counts["response unwrap"]++
		}
		if s.ExtractField != "" {
			counts["response extract"]++
		}
	}
	request(p.RequestTransform)
	response(p.ResponseTransform)
	for _, ep := range p.Endpoints {
		if ep != nil {
			request(ep.RequestTransform)
			response(ep.ResponseTransform)
		}
	}
	for _, ms := range p.Models {
		if ms != nil {
			request(ms.RequestTransform)
			response(ms.ResponseTransform)
		}
	}
	var keys []string
	for key, n := range counts {
		if n > 0 {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	var parts []string
	for _, key := range keys {
		n := counts[key]
		suffix := ""
		if n != 1 {
			suffix = "s"
		}
		parts = append(parts, fmt.Sprintf("%d %s%s", n, key, suffix))
	}
	return strings.Join(parts, " · ")
}

// ResetCooldown clears active cooldown state for planID.
func (g *Gateway) ResetCooldown(planID string) error {
	snap := g.Config.Snapshot()
	if snap.AllPlans[planID] == nil {
		return fmt.Errorf("plan %q not found", planID)
	}
	g.Health.ResetCooldown(planID)
	return nil
}

// ResetKeyCooldown clears cooldown state for a configured credential and optional model.
func (g *Gateway) ResetKeyCooldown(planID, ref, model string) error {
	p := g.Config.Snapshot().AllPlans[planID]
	if p == nil || (ref == "" || p.CredentialRef() != ref) {
		return fmt.Errorf("plan %q or credential %q not found", planID, ref)
	}
	g.Health.ResetKeyCooldown(planID, ref, model)
	return nil
}

// UpdatePlanMetadata atomically updates a plan's optional description and
// billing metadata and returns its refreshed redacted status.
func (g *Gateway) UpdatePlanMetadata(planID string, req wire.GatewayPlanMetadataRequest) (shared.GatewayPlanStatus, error) {
	if err := g.Config.UpdatePlanMetadata(planID, req); err != nil {
		return shared.GatewayPlanStatus{}, err
	}
	for _, st := range g.Plans().Plans {
		if st.ID == planID {
			return st, nil
		}
	}
	return shared.GatewayPlanStatus{}, fmt.Errorf("plan %q not found", planID)
}

// SetKeyDisabled changes the availability of a configured credential.
func (g *Gateway) SetKeyDisabled(planID, ref string, disabled bool) error {
	p := g.Config.Snapshot().AllPlans[planID]
	if p == nil || (ref == "" || p.CredentialRef() != ref) {
		return fmt.Errorf("plan %q or credential %q not found", planID, ref)
	}
	g.Health.SetKeyDisabled(planID, ref, disabled)
	return nil
}

// ResetQuota redeems at most one provider reset coupon for a plan, refreshes
// its remote quota snapshot, and clears plan cooling so traffic resumes
// immediately. Provider coupon identifiers never appear in the response.
func (g *Gateway) ResetQuota(ctx context.Context, req shared.GatewayQuotaResetRequest) shared.GatewayQuotaResetResponse {
	out, err := g.Quotas.Reset(ctx, g.Config.Snapshot().AllPlans, req.Plan, req.Scope, req.DryRun)
	if err != nil && out.Error == "" {
		out.Error = err.Error()
	}
	if out.Plan == "" {
		out.Plan = req.Plan
	}
	if out.Redeemed {
		g.quotaResetSucceeded(out.Plan, out.Scope)
	}
	statuses := g.Plans().Plans
	for i := range statuses {
		if statuses[i].ID == req.Plan {
			out.Status = &statuses[i]
			break
		}
	}
	return out
}

func (g *Gateway) quotaResetSucceeded(planID, scope string) {
	g.Health.ResetCooldown(planID)
	if g.Sink != nil {
		g.Sink.Emit(shared.EventGatewayQuotaReset, "", map[string]any{"plan": planID, "scope": scope})
	}
}

// Routes returns loaded gateway routes.
func (g *Gateway) Routes() shared.GatewayRouteListResponse {
	snap := g.Config.Snapshot()
	out := make([]shared.GatewayRouteStatus, 0, len(snap.AllRoutes))
	for _, rt := range snap.AllRoutes {
		tgts := make([]shared.GatewayRouteTargetStatus, 0, len(rt.Targets))
		familySet := make(map[string]struct{})
		for _, t := range rt.Targets {
			family := ""
			p := snap.Plans[t.Plan]
			if p == nil {
				p = snap.AllPlans[t.Plan]
			}
			if p != nil {
				family = p.Models[t.Model].CanonicalModelFamily()
			}
			if !config.ValidModelFamily(family) {
				family = ""
			} else {
				familySet[family] = struct{}{}
			}
			tgts = append(tgts, shared.GatewayRouteTargetStatus{
				Plan:             t.Plan,
				Model:            t.Model,
				ModelFamily:      family,
				EndpointProtocol: t.EndpointProtocol,
				Priority:         t.Priority,
				Enabled:          t.IsEnabled(),
				WhenTier:         t.WhenTier,
			})
		}
		modelFamilies := make([]string, 0, len(familySet))
		for family := range familySet {
			modelFamilies = append(modelFamilies, family)
		}
		sort.Strings(modelFamilies)
		var advisorModels []string
		if a := rt.Policy.Advisor; a != nil && a.Enabled {
			for model := range a.Models {
				advisorModels = append(advisorModels, model)
			}
			sort.Strings(advisorModels)
		}
		out = append(out, shared.GatewayRouteStatus{
			AdvisorModels: advisorModels,
			ID:            rt.ID,
			Enabled:       rt.IsEnabled(),
			Description:   rt.Description,
			Priority:      rt.Priority,
			Family:        rt.EffectiveFamily(),
			Profiles:      rt.Match.Profiles,
			Protocols:     rt.Match.Protocols,
			Operations:    rt.Match.Operations,
			RequestedTier: rt.Policy.RequestedTier,
			Models:        rt.Match.Models,
			ModelFamilies: modelFamilies,
			Preset:        rt.Policy.EffectivePreset(),
			Targets:       tgts,
		})
	}
	return shared.GatewayRouteListResponse{Routes: out}
}

func planModelFamilyMetadata(p *config.Plan) ([]string, map[string]string) {
	if p == nil || len(p.Models) == 0 {
		return []string{}, nil
	}
	byModel := make(map[string]string)
	set := make(map[string]struct{})
	for modelID, ms := range p.Models {
		family := ms.CanonicalModelFamily()
		if !config.ValidModelFamily(family) {
			continue
		}
		byModel[modelID] = family
		set[family] = struct{}{}
	}
	if len(byModel) == 0 {
		byModel = nil
	}
	out := make([]string, 0, len(set))
	for family := range set {
		out = append(out, family)
	}
	sort.Strings(out)
	return out, byModel
}

// SessionFamilies returns served-family telemetry for one explicit session key.
// Unknown or unrecorded keys fail closed with ok=false.
func (g *Gateway) SessionFamilies(sessionKey string) (shared.GatewaySessionFamiliesResponse, bool) {
	if g == nil || g.Router == nil || g.Router.ServedFamilies == nil {
		return shared.GatewaySessionFamiliesResponse{}, false
	}
	summary, ok := g.Router.ServedFamilies.Get(sessionKey)
	if !ok {
		return shared.GatewaySessionFamiliesResponse{}, false
	}
	return shared.GatewaySessionFamiliesResponse{
		ServedFamilies: summary.ServedFamilies,
		ServedModels:   summary.ServedModels,
		RequestCount:   summary.RequestCount,
	}, true
}

// Usage returns aggregated token and request statistics from usage.db.
func (g *Gateway) Usage(window, planFilter string) (shared.GatewayUsageResponse, error) {
	return g.UsageFiltered(window, planFilter, "")
}

// UsageFiltered returns aggregated token and request statistics optionally
// filtered by plan and/or client_id.
func (g *Gateway) UsageFiltered(window, planFilter, clientFilter string) (shared.GatewayUsageResponse, error) {
	if window == "" {
		window = "24h"
	}
	dur, err := config.ParseDuration(window)
	if err != nil || dur <= 0 {
		return shared.GatewayUsageResponse{}, fmt.Errorf("invalid window %q", window)
	}
	until := time.Now().UTC()
	since := until.Add(-dur)
	resp, err := g.Ledger.AggregateFiltered(window, since, until, planFilter, clientFilter)
	if err == nil {
		g.enrichUsageResponse(&resp)
	}
	return resp, err
}

// UsageWithTrend returns usage totals together with equal-width trend buckets
// for supported overview windows (1h, 24h, 7d).
func (g *Gateway) UsageWithTrend(window, planFilter string) (shared.GatewayUsageResponse, error) {
	return g.UsageWithTrendFiltered(window, planFilter, "")
}

// UsageWithTrendFiltered returns usage totals with trend buckets optionally
// filtered by plan and/or client_id.
func (g *Gateway) UsageWithTrendFiltered(window, planFilter, clientFilter string) (shared.GatewayUsageResponse, error) {
	if window == "" {
		window = "24h"
	}
	if _, ok := ledger.LookupTrendWindow(window); !ok {
		return shared.GatewayUsageResponse{}, fmt.Errorf("trend is not supported for window %q", window)
	}
	// Advance by one millisecond so rows recorded at the current millisecond fall
	// inside the half-open [since, until) window.
	until := time.Now().UTC().Truncate(time.Millisecond).Add(time.Millisecond)
	resp, err := g.Ledger.AggregateWithTrendFiltered(window, until, planFilter, clientFilter)
	if err == nil || len(resp.Buckets) > 0 {
		g.enrichUsageResponse(&resp)
	}
	return resp, err
}

func (g *Gateway) enrichUsageResponse(resp *shared.GatewayUsageResponse) {
	if g == nil || g.Config == nil || resp == nil {
		return
	}
	snap := g.Config.Snapshot()
	if snap == nil {
		return
	}
	applyBucketPricing := func(b *shared.GatewayUsageBucket) {
		plan := snap.AllPlans[b.Plan]
		var modelSpec *config.ModelSpec
		if plan != nil {
			modelSpec = plan.Models[b.Model]
		}
		pricing := config.ConfiguredModelPricing(modelSpec, plan)
		if pricing == nil {
			return
		}
		usd := pricing.Cost(shared.TokenUsage{
			InputTokens:      b.InputTokens,
			OutputTokens:     b.OutputTokens,
			CacheReadTokens:  b.CacheReadTokens,
			CacheWriteTokens: b.CacheWriteTokens,
			ReasoningTokens:  b.ReasoningTokens,
		})
		b.EstCostUSD = &usd
		b.CostBasis = formatConfiguredPricingBasis(plan, b.Model, pricing)
	}
	for i := range resp.Buckets {
		applyBucketPricing(&resp.Buckets[i])
	}
	clients := snap.EffectiveClients()
	for i := range resp.ClientBuckets {
		b := &resp.ClientBuckets[i]
		b.ClientName = clients.DisplayName(b.Client)
		applyBucketPricing(b)
	}
}

func formatConfiguredPricingBasis(plan *config.Plan, model string, p *config.TokenPricing) string {
	label := strings.TrimSpace(model)
	if label == "" {
		label = "model"
	}
	provider := "Configured"
	if plan != nil && strings.TrimSpace(plan.Provider) != "" {
		provider = strings.TrimSpace(plan.Provider)
	}
	rates := fmt.Sprintf("%g / %g / %g per 1M", p.InputPerMillion, p.CacheReadPerMillion, p.OutputPerMillion)
	if p.CacheWritePerMillion > 0 {
		return fmt.Sprintf("%s · %s · %s · %g cache write", provider, label, rates, p.CacheWritePerMillion)
	}
	return fmt.Sprintf("%s · %s · %s", provider, label, rates)
}

// PolicyUsage returns the read-only abstract (policy_id, bucket_key) usage view.
func (g *Gateway) PolicyUsage() shared.GatewayPolicyUsageResponse {
	out := shared.GatewayPolicyUsageResponse{Buckets: []shared.GatewayPolicyUsageBucket{}}
	if g == nil || g.Policy == nil || g.Config == nil {
		return out
	}
	set := g.EffectivePolicies()
	for _, snap := range g.Policy.Usage(set, time.Now().UTC()) {
		out.Buckets = append(out.Buckets, shared.GatewayPolicyUsageBucket{
			PolicyID:       snap.PolicyID,
			BucketKey:      snap.BucketKey,
			Metric:         snap.Metric,
			Action:         snap.Action,
			Window:         snap.WindowSpec,
			WindowMode:     snap.WindowMode,
			Used:           snap.Used,
			Limit:          snap.Limit,
			EffectiveLimit: snap.EffectiveLimit,
			Remaining:      snap.Remaining,
			ActiveBuckets:  snap.ActiveBuckets,
			Status:         snap.Status,
		})
	}
	return out
}

// Preview runs router candidate selection without sending upstream bytes.
func (g *Gateway) Preview(ctx context.Context, req shared.GatewayPreviewRequest) shared.GatewayPreviewResponse {
	return g.Router.Preview(ctx, g.Config.Snapshot(), req)
}

type ledgerPolicyStore struct {
	store *ledger.Store
}

func (l ledgerPolicyStore) RecordPolicyUsage(rec policy.UsageRecord) error {
	return l.store.RecordPolicyUsage(ledger.PolicyUsageRow{
		At:          rec.At,
		PolicyID:    rec.PolicyID,
		BucketKey:   rec.BucketKey,
		Fingerprint: rec.Fingerprint,
		Requests:    rec.Requests,
		Tokens:      rec.Tokens,
		CostUSD:     rec.CostUSD,
	})
}

func (l ledgerPolicyStore) LoadPolicyUsage(policyID, fingerprint string, since time.Time) ([]policy.UsageRecord, error) {
	rows, err := l.store.LoadPolicyUsage(policyID, fingerprint, since)
	if err != nil {
		return nil, err
	}
	out := make([]policy.UsageRecord, len(rows))
	for i, r := range rows {
		out[i] = policy.UsageRecord{
			At:          r.At,
			PolicyID:    r.PolicyID,
			BucketKey:   r.BucketKey,
			Fingerprint: r.Fingerprint,
			Requests:    r.Requests,
			Tokens:      r.Tokens,
			CostUSD:     r.CostUSD,
		}
	}
	return out, nil
}

func (l ledgerPolicyStore) ReconcilePolicyUsage(keep map[string]string) error {
	return l.store.ReconcilePolicyUsage(keep)
}

func (l ledgerPolicyStore) PrunePolicyUsage(before time.Time) error {
	return l.store.PrunePolicyUsage(before)
}

// Reload reloads plans and routes from disk.
func (g *Gateway) Reload() ([]shared.Diagnostic, bool) {
	if g == nil || g.Config == nil {
		return nil, true
	}
	g.mu.Lock()
	closed := g.closed
	g.mu.Unlock()
	if closed {
		return nil, true
	}
	return g.Config.Reload()
}

func isLoopbackListen(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		host = addr
	}
	host = strings.TrimSpace(host)
	if host == "" {
		return false
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func writeJSONError(w http.ResponseWriter, status int, code, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"error": map[string]any{"code": code, "message": msg},
	})
}
