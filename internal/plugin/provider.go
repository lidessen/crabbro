package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/lidessen/crabbro/internal/gateway/provider"
	"github.com/lidessen/crabbro/internal/secret"
	"github.com/lidessen/crabbro/pkg/api"
)

const (
	// MaxAdaptAttemptTimeout bounds imperative JS adaptAttempt RPC calls on the request path.
	MaxAdaptAttemptTimeout = 200 * time.Millisecond
	// MaxQuotaProbeTimeout bounds Go-brokered plugin quota probes.
	MaxQuotaProbeTimeout = 8 * time.Second
)

// ProviderDeclarations returns independent copies of an installed plugin's declarations.
func (m *Manager) ProviderDeclarations(pluginID string) []provider.ProviderSpec {
	m.mu.Lock()
	defer m.mu.Unlock()
	specs := m.state.Providers[pluginID]
	out := make([]provider.ProviderSpec, len(specs))
	for i, p := range specs {
		out[i] = p.Clone()
	}
	return out
}

// ProviderRuntimeInfo returns declared runtime hook metadata for an enabled plugin provider.
func (m *Manager) ProviderRuntimeInfo(providerID string) (ProviderRuntime, bool) {
	if m == nil {
		return ProviderRuntime{}, false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, pkg := range m.state.Packages {
		if !pkg.Enabled {
			continue
		}
		for _, spec := range m.state.Providers[pkg.ID] {
			if spec.ID == providerID {
				return m.state.ProviderRuntime[pkg.ID][providerID], true
			}
		}
	}
	return ProviderRuntime{}, false
}

// BindProviderRegistry attaches r and an optional config-reload callback to m
// and immediately synchronizes all currently enabled plugins.
func (m *Manager) BindProviderRegistry(r *provider.Registry, onSync func()) error {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	m.reg = r
	m.onProviderSync = onSync
	m.mu.Unlock()
	if r == nil {
		return nil
	}
	return m.SyncProviders(r)
}

// SyncProviders synchronizes all installed plugins' enabled provider modules into r.
func (m *Manager) SyncProviders(r *provider.Registry) error {
	if m == nil || r == nil {
		return nil
	}
	m.mu.Lock()
	pkgs := append([]PackageRecord(nil), m.state.Packages...)
	var errs []error
	for _, pkg := range pkgs {
		if pkg.Enabled {
			if err := r.ReplacePluginModules(pkg.ID, m.buildModulesLocked(pkg.ID)); err != nil {
				errs = append(errs, fmt.Errorf("plugin %q: %w", pkg.ID, err))
			}
		} else {
			r.UnregisterPlugin(pkg.ID)
		}
	}
	m.mu.Unlock()
	return errors.Join(errs...)
}

func (m *Manager) notifyProviderSync() {
	if m == nil {
		return
	}
	m.mu.Lock()
	cb := m.onProviderSync
	m.mu.Unlock()
	if cb != nil {
		cb()
	}
}

// RegisterPluginProviders adds an enabled installed plugin's providers to r as full Modules.
func (m *Manager) RegisterPluginProviders(r *provider.Registry, pluginID string) error {
	m.mu.Lock()
	pkg := m.packageByID(pluginID)
	if pkg == nil || !pkg.Enabled {
		m.mu.Unlock()
		return fmt.Errorf("plugin is not enabled")
	}
	mods := m.buildModulesLocked(pluginID)
	m.mu.Unlock()
	return r.ReplacePluginModules(pluginID, mods)
}

func (m *Manager) buildModulesLocked(pluginID string) []provider.Module {
	specs := m.state.Providers[pluginID]
	runtimes := m.state.ProviderRuntime[pluginID]
	mods := make([]provider.Module, 0, len(specs))
	for _, p := range specs {
		mods = append(mods, newPluginProviderModule(m, pluginID, p, runtimes[p.ID]))
	}
	return mods
}

// CallProviderAuth invokes a declared plugin auth method with an assigned ref only.
func (m *Manager) CallProviderAuth(ctx context.Context, method string, req provider.AuthRequest) (provider.AuthResult, error) {
	if method != "provider.auth.prepare" && method != "provider.auth.refresh" {
		return provider.AuthResult{}, fmt.Errorf("unknown provider auth method")
	}
	if secret.ValidRef(req.CredentialRef) != nil {
		return provider.AuthResult{}, fmt.Errorf("invalid credential ref")
	}
	m.mu.Lock()
	pkg := m.packageByID(req.PluginID)
	inst := m.instanceByName(req.PluginID, req.Instance)
	var rec PackageRecord
	allowed := false
	if pkg != nil && pkg.Enabled && inst != nil && inst.Enabled {
		rec = *pkg
		assigned := false
		for _, ref := range inst.Credentials {
			if ref == req.CredentialRef {
				assigned = true
				break
			}
		}
		if assigned {
			for _, p := range m.state.Providers[req.PluginID] {
				if p.ID == req.ProviderID {
					for _, a := range p.PluginAuthMethods {
						if a.Kind == req.Kind {
							allowed = true
						}
					}
				}
			}
		}
	}
	m.mu.Unlock()
	if !allowed {
		return provider.AuthResult{}, fmt.Errorf("provider auth is not authorized")
	}
	if err := m.ensureHost(ctx); err != nil {
		return provider.AuthResult{}, err
	}
	var reply map[string]any
	for attempt := 0; ; attempt++ {
		if err := m.activate(rec, nil); err != nil {
			return provider.AuthResult{}, err
		}
		var err error
		reply, err = m.roundTrip(ctx, map[string]any{"type": method, "package": req.PluginID, "instance": req.Instance, "providerId": req.ProviderID, "kind": req.Kind, "credentialRef": req.CredentialRef}, 5*time.Second)
		if err != nil {
			return provider.AuthResult{}, err
		}
		errMsg, _ := reply["error"].(string)
		if attempt == 0 && (errMsg == "plugin is not active" || errMsg == "plugin exited") {
			m.forget(rec.ID)
			continue
		}
		if errMsg != "" {
			return provider.AuthResult{}, fmt.Errorf("provider auth failed")
		}
		break
	}
	result, ok := reply["result"].(map[string]any)
	if !ok {
		return provider.AuthResult{}, fmt.Errorf("invalid provider auth result")
	}
	ref, ok := result["credentialRef"].(string)
	if !ok || ref != req.CredentialRef {
		return provider.AuthResult{}, fmt.Errorf("invalid provider auth result")
	}
	retry, _ := result["retry"].(bool)
	return provider.AuthResult{CredentialRef: ref, Retry: retry}, nil
}

func (m *Manager) resolveAuthInstance(pluginID, credRef string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var matches []string
	for _, in := range m.state.Instances {
		if in.Plugin != pluginID || !in.Enabled {
			continue
		}
		for _, ref := range in.Credentials {
			if ref == credRef {
				if in.Name == "local" {
					return "local"
				}
				matches = append(matches, in.Name)
				break
			}
		}
	}
	if len(matches) == 0 {
		return ""
	}
	sort.Strings(matches)
	return matches[0]
}

func (m *Manager) pluginConfigForCall(pluginID string) (PackageRecord, map[string]any, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return PackageRecord{}, nil, fmt.Errorf("plugin manager is closed")
	}
	pkg := m.packageByID(pluginID)
	if pkg == nil || !pkg.Enabled {
		return PackageRecord{}, nil, fmt.Errorf("plugin %q is not enabled", pluginID)
	}
	var cfg map[string]any
	if inst := m.instanceByName(pluginID, "local"); inst != nil && inst.Enabled {
		cfg = inst.Config
	} else {
		var names []string
		for _, in := range m.state.Instances {
			if in.Plugin == pluginID && in.Enabled {
				names = append(names, in.Name)
			}
		}
		sort.Strings(names)
		if len(names) > 0 {
			if inst := m.instanceByName(pluginID, names[0]); inst != nil {
				cfg = inst.Config
			}
		}
	}
	return *pkg, cfg, nil
}

type pluginProviderModule struct {
	manager  *Manager
	pluginID string
	spec     provider.ProviderSpec
	runtime  ProviderRuntime
}

type pluginAttemptAdapter struct{ mod *pluginProviderModule }

func (a pluginAttemptAdapter) AdaptAttempt(ctx provider.AttemptContext, req *provider.AttemptInput) error {
	return a.mod.adaptAttempt(ctx, req)
}

type pluginQuotaProber struct{ mod *pluginProviderModule }

func (q pluginQuotaProber) ProbeQuota(ctx context.Context, c *http.Client, target provider.TargetContext, key string) (api.RemoteQuotaJSON, error) {
	return q.mod.probeQuota(ctx, c, target, key)
}

type pluginResetRedeemer struct{ mod *pluginProviderModule }

func (r pluginResetRedeemer) SupportedResetScopes(target provider.TargetContext) []string {
	return r.mod.supportedResetScopes(target)
}

func (r pluginResetRedeemer) ListResetCoupons(ctx context.Context, c *http.Client, target provider.TargetContext, key string) ([]provider.ResetCoupon, error) {
	return r.mod.listResetCoupons(ctx, c, target, key)
}

func (r pluginResetRedeemer) UseResetCoupon(context.Context, *http.Client, provider.TargetContext, string, provider.ResetCoupon) error {
	return provider.SanitizedMessageError{Message: "plugin reset redemption requires core syncer request id"}
}

func (r pluginResetRedeemer) UseResetCouponWithRequestID(ctx context.Context, c *http.Client, target provider.TargetContext, key string, cp provider.ResetCoupon, requestID string) error {
	return r.mod.useResetCouponWithRequestID(ctx, c, target, key, cp, requestID)
}

var (
	_ provider.ResetRedeemer          = pluginResetRedeemer{}
	_ provider.ResetRequestIDRedeemer = pluginResetRedeemer{}
	_ provider.ResetScopeProvider     = pluginResetRedeemer{}
)

func newPluginProviderModule(m *Manager, pluginID string, spec provider.ProviderSpec, rt ProviderRuntime) provider.Module {
	base := &pluginProviderModule{
		manager:  m,
		pluginID: pluginID,
		spec:     spec.Clone(),
		runtime:  rt,
	}
	base.runtime.SupportedResetScopes = append([]string(nil), rt.SupportedResetScopes...)
	hasQuota := rt.HasQuotaProbe || rt.QuotaProbe != nil
	hasReset := len(base.runtime.SupportedResetScopes) > 0
	switch {
	case rt.HasAttemptHook && hasQuota && hasReset:
		return struct {
			*pluginProviderModule
			pluginAttemptAdapter
			pluginQuotaProber
			pluginResetRedeemer
		}{base, pluginAttemptAdapter{base}, pluginQuotaProber{base}, pluginResetRedeemer{base}}
	case rt.HasAttemptHook && hasQuota:
		return struct {
			*pluginProviderModule
			pluginAttemptAdapter
			pluginQuotaProber
		}{base, pluginAttemptAdapter{base}, pluginQuotaProber{base}}
	case rt.HasAttemptHook && hasReset:
		return struct {
			*pluginProviderModule
			pluginAttemptAdapter
			pluginResetRedeemer
		}{base, pluginAttemptAdapter{base}, pluginResetRedeemer{base}}
	case hasQuota && hasReset:
		return struct {
			*pluginProviderModule
			pluginQuotaProber
			pluginResetRedeemer
		}{base, pluginQuotaProber{base}, pluginResetRedeemer{base}}
	case rt.HasAttemptHook:
		return struct {
			*pluginProviderModule
			pluginAttemptAdapter
		}{base, pluginAttemptAdapter{base}}
	case hasQuota:
		return struct {
			*pluginProviderModule
			pluginQuotaProber
		}{base, pluginQuotaProber{base}}
	case hasReset:
		return struct {
			*pluginProviderModule
			pluginResetRedeemer
		}{base, pluginResetRedeemer{base}}
	default:
		return base
	}
}

func (m *pluginProviderModule) Spec() provider.ProviderSpec {
	return m.spec.Clone()
}

func (m *pluginProviderModule) PluginAuthenticatorFor(target provider.TargetContext) (*provider.PluginAuthenticator, bool) {
	if m == nil || m.manager == nil || len(m.spec.PluginAuthMethods) == 0 {
		return nil, false
	}
	var chosenKind provider.AuthKind
	for _, a := range m.spec.PluginAuthMethods {
		if a.Kind != provider.APIKey && a.Kind != provider.OAuthSIWC {
			chosenKind = a.Kind
			break
		}
	}
	if chosenKind == "" && m.runtime.HasAuthHook {
		chosenKind = m.spec.PluginAuthMethods[0].Kind
	}
	if chosenKind == "" {
		return nil, false
	}
	inst := m.manager.resolveAuthInstance(m.pluginID, target.CredentialRef)
	return &provider.PluginAuthenticator{
		RPC: m.manager,
		Request: provider.AuthRequest{
			PluginID:      m.pluginID,
			Instance:      inst,
			ProviderID:    m.spec.ID,
			Kind:          chosenKind,
			CredentialRef: target.CredentialRef,
		},
	}, true
}

func (m *pluginProviderModule) adaptAttempt(ctx provider.AttemptContext, req *provider.AttemptInput) error {
	if req == nil || !m.runtime.HasAttemptHook {
		return nil
	}
	rec, cfg, err := m.manager.pluginConfigForCall(m.pluginID)
	if err != nil {
		return err
	}
	if err := m.manager.ensureHost(context.Background()); err != nil {
		return err
	}

	var extraProtected []string
	if ep, ok := m.spec.Endpoints[ctx.Target.Protocol]; ok && ep.AuthHeader != "" {
		extraProtected = append(extraProtected, ep.AuthHeader)
	}
	stateKey := "plugin:" + m.pluginID + ":" + m.spec.ID + ":state"
	var stateMap map[string]any
	if ctx.State != nil {
		if raw, ok := ctx.State.Get(stateKey); ok {
			if existing, ok := raw.(map[string]any); ok {
				stateMap = cloneJSONMap(existing)
			}
		}
	}
	if stateMap == nil {
		stateMap = map[string]any{}
	}

	msg := map[string]any{
		"type":            "provider.adaptAttempt",
		"package":         rec.ID,
		"providerId":      m.spec.ID,
		"target":          sanitizeTargetContext(ctx.Target),
		"ingressProtocol": ctx.IngressProtocol,
		"action":          ctx.Action,
		"method":          ctx.Method,
		"targetPath":      ctx.TargetPath,
		"sessionKey":      ctx.SessionKey,
		"ingressHeaders":  flattenSafeHeaders(ctx.IngressHeaders, extraProtected...),
		"headers":         flattenSafeHeaders(req.Headers, extraProtected...),
		"body":            string(req.Body),
		"state":           stateMap,
	}

	deadline := time.Now().Add(MaxAdaptAttemptTimeout)
	callCtx, cancel := context.WithTimeout(context.Background(), MaxAdaptAttemptTimeout)
	defer cancel()

	var reply map[string]any
	for attempt := 0; ; attempt++ {
		rem := time.Until(deadline)
		if rem <= 0 {
			return fmt.Errorf("provider.adaptAttempt: plugin timed out")
		}
		if err := m.manager.activateWithTimeout(callCtx, rec, cfg, rem); err != nil {
			if !errors.Is(err, context.Canceled) {
				_ = m.manager.terminate(rec.ID)
			}
			return fmt.Errorf("provider.adaptAttempt: %w", err)
		}
		rem = time.Until(deadline)
		if rem <= 0 {
			_ = m.manager.terminate(rec.ID)
			return fmt.Errorf("provider.adaptAttempt: plugin timed out")
		}
		reply, err = m.manager.roundTrip(callCtx, msg, rem)
		if err != nil {
			if !errors.Is(err, context.Canceled) {
				_ = m.manager.terminate(rec.ID)
			}
			return fmt.Errorf("provider.adaptAttempt: %w", err)
		}
		errMsg, _ := reply["error"].(string)
		if attempt == 0 && (errMsg == "plugin is not active" || errMsg == "plugin exited") {
			m.manager.forget(rec.ID)
			continue
		}
		if errMsg != "" {
			return fmt.Errorf("provider adaptAttempt failed")
		}
		break
	}

	result, ok := reply["result"].(map[string]any)
	if !ok || result == nil {
		return nil
	}
	if req.Headers == nil {
		req.Headers = make(http.Header)
	}
	if removeList, ok := result["removeHeaders"].([]any); ok {
		for _, item := range removeList {
			if name, ok := item.(string); ok && name != "" {
				req.Headers.Del(name)
			}
		}
	}
	for _, field := range []string{"headers", "setHeaders"} {
		if hdrs, ok := result[field].(map[string]any); ok {
			for k, v := range hdrs {
				if s, ok := v.(string); ok {
					req.Headers.Set(k, s)
				}
			}
		}
	}
	if bodyStr, ok := result["body"].(string); ok {
		req.Body = []byte(bodyStr)
	} else if bodyJSON, exists := result["bodyJson"]; exists && bodyJSON != nil {
		encoded, err := json.Marshal(bodyJSON)
		if err != nil {
			return fmt.Errorf("provider adaptAttempt returned invalid bodyJson")
		}
		req.Body = encoded
	}
	if nextState, ok := result["state"].(map[string]any); ok && ctx.State != nil {
		ctx.State.Set(stateKey, cloneJSONMap(nextState))
	}
	return nil
}

func sanitizeTargetContext(t provider.TargetContext) map[string]any {
	out := map[string]any{
		"providerId":    t.ProviderID,
		"planId":        t.PlanID,
		"credentialRef": t.CredentialRef,
		"protocol":      t.Protocol,
		"baseUrl":       t.BaseURL,
		"model":         t.Model,
	}
	if len(t.Endpoints) > 0 {
		eps := make(map[string]string, len(t.Endpoints))
		for k, v := range t.Endpoints {
			eps[k] = v
		}
		out["endpoints"] = eps
	}
	return out
}

func isProtectedHeaderName(name string, extra ...string) bool {
	lower := strings.ToLower(name)
	if lower == "authorization" || lower == "proxy-authorization" ||
		lower == "x-api-key" || lower == "x-goog-api-key" ||
		strings.Contains(lower, "api-key") || strings.Contains(lower, "token") ||
		lower == "cookie" || lower == "set-cookie" ||
		lower == "host" || lower == "content-length" || lower == "transfer-encoding" {
		return true
	}
	for _, p := range extra {
		if p != "" && strings.EqualFold(name, p) {
			return true
		}
	}
	return false
}

func flattenSafeHeaders(h http.Header, extra ...string) map[string]string {
	out := make(map[string]string)
	for k, vs := range h {
		if isProtectedHeaderName(k, extra...) || len(vs) == 0 {
			continue
		}
		out[k] = vs[0]
	}
	return out
}

func cloneJSONMap(m map[string]any) map[string]any {
	if m == nil {
		return nil
	}
	b, err := json.Marshal(m)
	if err != nil {
		return nil
	}
	var out map[string]any
	if json.Unmarshal(b, &out) != nil {
		return nil
	}
	return out
}
