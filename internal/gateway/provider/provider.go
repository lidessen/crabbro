// Package provider describes built-in and plugin gateway providers, their
// catalog defaults, authentication methods, and request/quota hooks.
package provider

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/lidessen/crabbro/internal/gateway/protocol"
	"github.com/lidessen/crabbro/internal/transform"
	"github.com/lidessen/crabbro/pkg/api"
)

type AuthKind string

const (
	APIKey    AuthKind = "api-key"
	OAuthSIWC AuthKind = "oauth"
)

// AuthMethodSpec declares a method for the plugin authentication RPC.
type AuthMethodSpec struct {
	Kind AuthKind `json:"kind"`
}

// EndpointDefault declares catalog defaults for one wire protocol on a provider.
type EndpointDefault struct {
	BaseURL           string                 `json:"baseUrl"`
	AuthHeader        string                 `json:"authHeader,omitempty"`
	AuthPrefix        string                 `json:"authPrefix,omitempty"`
	Headers           map[string]string      `json:"headers,omitempty"`
	APIVersion        string                 `json:"apiVersion,omitempty"`
	RequestTransform  transform.Spec         `json:"requestTransform,omitempty"`
	ResponseTransform transform.ResponseSpec `json:"responseTransform,omitempty"`
}

// CapabilitiesPatch carries presence-aware capability defaults for cataloged models.
type CapabilitiesPatch struct {
	Tools            *bool `json:"tools,omitempty"`
	CountTokens      *bool `json:"countTokens,omitempty"`
	WebSearch        *bool `json:"webSearch,omitempty"`
	Vision           *bool `json:"vision,omitempty"`
	Thinking         *bool `json:"thinking,omitempty"`
	StructuredOutput *bool `json:"structuredOutput,omitempty"`
	PromptCache      *bool `json:"promptCache,omitempty"`
}

// DefaultModelContextWindow and DefaultModelMaxOutputTokens provide sensible
// fallback limits for models without explicit metadata in models.yaml or plan YAML.
const (
	DefaultModelContextWindow   = 200000
	DefaultModelMaxOutputTokens = 32768
)

// FullCapabilities returns the default capability patch enabling standard
// model features (tools, vision, thinking, structured output, prompt cache).
func FullCapabilities() CapabilitiesPatch {
	t := true
	tools := t
	vision := t
	thinking := t
	structured := t
	cache := t
	return CapabilitiesPatch{
		Tools:            &tools,
		Vision:           &vision,
		Thinking:         &thinking,
		StructuredOutput: &structured,
		PromptCache:      &cache,
	}
}

// DefaultModelDefaults returns universal fallback metadata applied to any model
// before provider catalog, models.yaml, and plan-level overrides.
func DefaultModelDefaults() ModelDefault {
	return ModelDefault{
		ContextWindow:   DefaultModelContextWindow,
		MaxOutputTokens: DefaultModelMaxOutputTokens,
		Capabilities:    FullCapabilities(),
	}
}

// ModelDefault declares catalog defaults for one model offered by a provider.
type ModelDefault struct {
	Endpoints         []string               `json:"endpoints,omitempty"`
	ModelFamily       string                 `json:"modelFamily,omitempty"`
	Tier              string                 `json:"tier,omitempty"`
	CodingScore       *float64               `json:"codingScore,omitempty"`
	ContextWindow     int                    `json:"contextWindow,omitempty"`
	MaxOutputTokens   int                    `json:"maxOutputTokens,omitempty"`
	CacheTTL          string                 `json:"cacheTtl,omitempty"`
	Capabilities      CapabilitiesPatch      `json:"capabilities,omitempty"`
	ExtraBody         map[string]any         `json:"extraBody,omitempty"`
	RequestTransform  transform.Spec         `json:"requestTransform,omitempty"`
	ResponseTransform transform.ResponseSpec `json:"responseTransform,omitempty"`
}

// ProviderQuirks declares provider-owned protocol normalization opt-outs.
type ProviderQuirks struct {
	NativeAnthropic bool `json:"nativeAnthropic,omitempty"`
}

type ProviderSpec struct {
	ID                string                     `json:"id"`
	DisplayName       string                     `json:"displayName"`
	DefaultBaseURL    string                     `json:"defaultBaseUrl,omitempty"`
	DefaultEndpoints  []string                   `json:"defaultEndpoints,omitempty"`
	DefaultModels     []string                   `json:"defaultModels,omitempty"`
	PluginAuthMethods []AuthMethodSpec           `json:"authMethods,omitempty"`
	Endpoints         map[string]EndpointDefault `json:"endpoints,omitempty"`
	Models            map[string]ModelDefault    `json:"models,omitempty"`
	Billing           *api.PlanBilling           `json:"billing,omitempty"`
	Quirks            ProviderQuirks             `json:"quirks,omitempty"`
}

// Clone returns an independent deep copy of the ProviderSpec.
func (p ProviderSpec) Clone() ProviderSpec { return clone(p) }

const maxModelFamilyLength = 64

var identifierPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

func isCanonicalModelFamily(v string) bool {
	return v != "" && len(v) <= maxModelFamilyLength && v == strings.ToLower(strings.TrimSpace(v)) && identifierPattern.MatchString(v)
}

func validateHTTPBaseURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("invalid baseUrl")
	}
	return nil
}

func validateProviderBase(p ProviderSpec) error {
	if !identifierPattern.MatchString(p.ID) {
		return fmt.Errorf("invalid provider id %q", p.ID)
	}
	if strings.TrimSpace(p.DisplayName) == "" {
		return fmt.Errorf("provider %q requires displayName", p.ID)
	}
	if p.DefaultBaseURL != "" {
		if err := validateHTTPBaseURL(p.DefaultBaseURL); err != nil {
			return fmt.Errorf("provider %q has invalid defaultBaseUrl", p.ID)
		}
	}
	for _, values := range [][]string{p.DefaultEndpoints, p.DefaultModels} {
		for _, v := range values {
			if strings.TrimSpace(v) == "" {
				return fmt.Errorf("provider %q contains an empty default", p.ID)
			}
		}
	}
	protectedHeaders := make([]string, 0, len(p.Endpoints)+1)
	for proto, ep := range p.Endpoints {
		if protocol.ProtocolFamily(proto) == "" {
			return fmt.Errorf("provider %q has unknown endpoint protocol %q", p.ID, proto)
		}
		if err := validateHTTPBaseURL(ep.BaseURL); err != nil {
			return fmt.Errorf("provider %q endpoint %q has invalid baseUrl", p.ID, proto)
		}
		if err := (transform.Spec{SetHeaders: ep.Headers}).Validate(ep.AuthHeader); err != nil {
			return fmt.Errorf("provider %q endpoint %q headers: %w", p.ID, proto, err)
		}
		if err := ep.RequestTransform.Validate(ep.AuthHeader); err != nil {
			return fmt.Errorf("provider %q endpoint %q requestTransform: %w", p.ID, proto, err)
		}
		if err := ep.ResponseTransform.Validate(ep.AuthHeader); err != nil {
			return fmt.Errorf("provider %q endpoint %q responseTransform: %w", p.ID, proto, err)
		}
		if ep.AuthHeader != "" {
			protectedHeaders = append(protectedHeaders, ep.AuthHeader)
		}
	}
	if len(protectedHeaders) == 0 {
		protectedHeaders = append(protectedHeaders, "")
	}
	for modelID, m := range p.Models {
		if strings.TrimSpace(modelID) == "" {
			return fmt.Errorf("provider %q contains an empty model id", p.ID)
		}
		for _, ep := range m.Endpoints {
			if protocol.ProtocolFamily(ep) == "" {
				return fmt.Errorf("provider %q model %q has unknown endpoint protocol %q", p.ID, modelID, ep)
			}
		}
		if m.ModelFamily != "" && !isCanonicalModelFamily(m.ModelFamily) {
			return fmt.Errorf("provider %q model %q has invalid modelFamily %q", p.ID, modelID, m.ModelFamily)
		}
		if m.Tier != "" && m.Tier != "fast" && m.Tier != "strong" && m.Tier != "frontier" {
			return fmt.Errorf("provider %q model %q has invalid tier %q", p.ID, modelID, m.Tier)
		}
		if m.CodingScore != nil && (math.IsNaN(*m.CodingScore) || *m.CodingScore < 0 || *m.CodingScore > 1) {
			return fmt.Errorf("provider %q model %q has invalid codingScore", p.ID, modelID)
		}
		if m.ContextWindow < 0 || (m.ContextWindow > 0 && m.ContextWindow < 1024) {
			return fmt.Errorf("provider %q model %q has invalid contextWindow", p.ID, modelID)
		}
		if m.MaxOutputTokens < 0 {
			return fmt.Errorf("provider %q model %q has invalid maxOutputTokens", p.ID, modelID)
		}
		if err := m.RequestTransform.Validate(protectedHeaders...); err != nil {
			return fmt.Errorf("provider %q model %q requestTransform: %w", p.ID, modelID, err)
		}
		if err := m.ResponseTransform.Validate(protectedHeaders...); err != nil {
			return fmt.Errorf("provider %q model %q responseTransform: %w", p.ID, modelID, err)
		}
	}
	if err := p.Billing.Validate(); err != nil {
		return fmt.Errorf("provider %q billing: %w", p.ID, err)
	}
	return nil
}

// ValidatePluginProvider validates a declaration without restricting custom auth kinds.
func ValidatePluginProvider(p ProviderSpec) error {
	if err := validateProviderBase(p); err != nil {
		return err
	}
	if len(p.PluginAuthMethods) == 0 {
		return fmt.Errorf("provider %q requires authMethods", p.ID)
	}
	seen := map[AuthKind]bool{}
	for _, a := range p.PluginAuthMethods {
		if !identifierPattern.MatchString(string(a.Kind)) || seen[a.Kind] {
			return fmt.Errorf("provider %q has invalid or duplicate auth kind %q", p.ID, a.Kind)
		}
		seen[a.Kind] = true
	}
	return nil
}

func clone(p ProviderSpec) ProviderSpec {
	p.PluginAuthMethods = append([]AuthMethodSpec(nil), p.PluginAuthMethods...)
	p.DefaultEndpoints = append([]string(nil), p.DefaultEndpoints...)
	p.DefaultModels = append([]string(nil), p.DefaultModels...)
	if p.Endpoints != nil {
		eps := make(map[string]EndpointDefault, len(p.Endpoints))
		for k, v := range p.Endpoints {
			eps[k] = cloneEndpointDefault(v)
		}
		p.Endpoints = eps
	}
	if p.Models != nil {
		models := make(map[string]ModelDefault, len(p.Models))
		for k, v := range p.Models {
			models[k] = cloneModelDefault(v)
		}
		p.Models = models
	}
	p.Billing = p.Billing.Clone()
	return p
}

func cloneEndpointDefault(e EndpointDefault) EndpointDefault {
	e.Headers = cloneStringMap(e.Headers)
	e.RequestTransform = cloneTransformSpec(e.RequestTransform)
	e.ResponseTransform = cloneResponseSpec(e.ResponseTransform)
	return e
}

func cloneModelDefault(m ModelDefault) ModelDefault {
	m.Endpoints = append([]string(nil), m.Endpoints...)
	if m.CodingScore != nil {
		v := *m.CodingScore
		m.CodingScore = &v
	}
	m.Capabilities = cloneCapabilitiesPatch(m.Capabilities)
	m.ExtraBody = cloneAnyMap(m.ExtraBody)
	m.RequestTransform = cloneTransformSpec(m.RequestTransform)
	m.ResponseTransform = cloneResponseSpec(m.ResponseTransform)
	return m
}

func cloneCapabilitiesPatch(c CapabilitiesPatch) CapabilitiesPatch {
	return CapabilitiesPatch{
		Tools:            cloneBoolPtr(c.Tools),
		CountTokens:      cloneBoolPtr(c.CountTokens),
		WebSearch:        cloneBoolPtr(c.WebSearch),
		Vision:           cloneBoolPtr(c.Vision),
		Thinking:         cloneBoolPtr(c.Thinking),
		StructuredOutput: cloneBoolPtr(c.StructuredOutput),
		PromptCache:      cloneBoolPtr(c.PromptCache),
	}
}

func cloneBoolPtr(v *bool) *bool {
	if v == nil {
		return nil
	}
	c := *v
	return &c
}

func cloneStringPtr(v *string) *string {
	if v == nil {
		return nil
	}
	c := *v
	return &c
}

func cloneStringMap(m map[string]string) map[string]string {
	if m == nil {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func cloneStringPtrMap(m map[string]*string) map[string]*string {
	if m == nil {
		return nil
	}
	out := make(map[string]*string, len(m))
	for k, v := range m {
		out[k] = cloneStringPtr(v)
	}
	return out
}

func cloneAnyMap(m map[string]any) map[string]any {
	if m == nil {
		return nil
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = cloneAnyValue(v)
	}
	return out
}

func cloneAnyValue(v any) any {
	switch x := v.(type) {
	case map[string]any:
		return cloneAnyMap(x)
	case []any:
		if x == nil {
			return nil
		}
		out := make([]any, len(x))
		for i, elem := range x {
			out[i] = cloneAnyValue(elem)
		}
		return out
	case []string:
		return append([]string(nil), x...)
	default:
		return v
	}
}

func cloneTransformSpec(s transform.Spec) transform.Spec {
	s.StripHeaders = append([]string(nil), s.StripHeaders...)
	s.SetHeaders = cloneStringMap(s.SetHeaders)
	s.Path = cloneStringPtr(s.Path)
	s.PathPrefix = cloneStringPtr(s.PathPrefix)
	s.Query = cloneStringPtrMap(s.Query)
	s.DropBodyFields = append([]string(nil), s.DropBodyFields...)
	s.RenameBodyFields = cloneStringMap(s.RenameBodyFields)
	if s.BodyRewrites != nil {
		rewrites := make([]transform.JSONRewriteSpec, len(s.BodyRewrites))
		for i, rw := range s.BodyRewrites {
			rw.Where = cloneAnyMap(rw.Where)
			rw.Set = cloneAnyMap(rw.Set)
			rw.Remove = append([]string(nil), rw.Remove...)
			rewrites[i] = rw
		}
		s.BodyRewrites = rewrites
	}
	s.SetBodyFields = cloneAnyMap(s.SetBodyFields)
	return s
}

func cloneResponseSpec(s transform.ResponseSpec) transform.ResponseSpec {
	s.StripHeaders = append([]string(nil), s.StripHeaders...)
	s.SetHeaders = cloneStringMap(s.SetHeaders)
	s.DropBodyFields = append([]string(nil), s.DropBodyFields...)
	s.RenameBodyFields = cloneStringMap(s.RenameBodyFields)
	s.SetBodyFields = cloneAnyMap(s.SetBodyFields)
	return s
}

// Registry holds built-in and plugin provider modules in a unified store.
type Registry struct {
	mu      sync.RWMutex
	modules map[string]Module
	order   []string          // deterministic insertion order for non-plugin modules
	owner   map[string]string // providerID -> pluginID for plugin-owned modules
}

func NewEmptyRegistry() *Registry {
	return &Registry{
		modules: make(map[string]Module),
		owner:   make(map[string]string),
	}
}

func NewRegistry() *Registry { r := NewEmptyRegistry(); RegisterBuiltins(r); return r }

func (r *Registry) RegisterModule(m Module) error {
	if m == nil {
		return errors.New("nil module")
	}
	p := m.Spec()
	if err := validateProviderBase(p); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.modules == nil {
		r.modules = make(map[string]Module)
	}
	if r.owner == nil {
		r.owner = make(map[string]string)
	}
	if _, ok := r.owner[p.ID]; ok {
		return fmt.Errorf("provider id %q already registered by plugin", p.ID)
	}
	if _, exists := r.modules[p.ID]; !exists {
		r.order = append(r.order, p.ID)
	}
	r.modules[p.ID] = m
	return nil
}

func (r *Registry) UnregisterModule(id string) bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.modules[id]; !ok {
		return false
	}
	delete(r.modules, id)
	delete(r.owner, id)
	for i, existing := range r.order {
		if existing == id {
			r.order = append(r.order[:i], r.order[i+1:]...)
			break
		}
	}
	return true
}

func (r *Registry) LookupModule(id string) (Module, bool) {
	if r == nil {
		return nil, false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	m, ok := r.modules[id]
	return m, ok
}

func (r *Registry) orderedModulesLocked() []Module {
	out := make([]Module, 0, len(r.modules))
	for _, id := range r.order {
		if m, ok := r.modules[id]; ok {
			out = append(out, m)
		}
	}
	pluginIDs := make([]string, 0, len(r.owner))
	for id := range r.owner {
		pluginIDs = append(pluginIDs, id)
	}
	sort.Strings(pluginIDs)
	for _, id := range pluginIDs {
		if m, ok := r.modules[id]; ok {
			out = append(out, m)
		}
	}
	return out
}

func (r *Registry) Resolve(ctx TargetContext) (Module, bool) {
	if r == nil {
		return nil, false
	}
	if p := strings.ToLower(strings.TrimSpace(ctx.ProviderID)); p != "" {
		return r.LookupModule(p)
	}
	r.mu.RLock()
	mods := r.orderedModulesLocked()
	r.mu.RUnlock()
	for _, m := range mods {
		if x, ok := m.(Matcher); ok && x.Match(ctx) {
			return m, true
		}
	}
	if planID := strings.ToLower(strings.TrimSpace(ctx.PlanID)); planID != "" {
		return r.LookupModule(planID)
	}
	return nil, false
}

func isProtectedHeader(name string, extra ...string) bool {
	lower := strings.ToLower(name)
	if lower == "authorization" || lower == "proxy-authorization" ||
		lower == "x-api-key" || lower == "x-goog-api-key" ||
		strings.Contains(lower, "api-key") || strings.Contains(lower, "token") ||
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

func validHTTPHeaderName(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("!#$%&'*+-.^_`|~", c)) {
			return false
		}
	}
	return true
}

func snapshotProtectedHeaders(h http.Header, extra ...string) map[string][]string {
	snap := make(map[string][]string)
	for k, vs := range h {
		if isProtectedHeader(k, extra...) {
			snap[http.CanonicalHeaderKey(k)] = append([]string(nil), vs...)
		}
	}
	return snap
}

func restoreProtectedHeaders(h http.Header, snap map[string][]string, extra ...string) {
	for k := range h {
		if isProtectedHeader(k, extra...) {
			delete(h, k)
		}
	}
	for k, vs := range snap {
		h[k] = append([]string(nil), vs...)
	}
}

// AdaptAttempt resolves the target provider module and invokes AttemptAdapter
// (falling back to RequestAdapter), enforcing protected-header isolation.
func (r *Registry) AdaptAttempt(ctx AttemptContext, req *AttemptInput, protected ...string) error {
	if r == nil || req == nil {
		return nil
	}
	m, ok := r.Resolve(ctx.Target)
	if !ok {
		return nil
	}
	if ctx.IngressHeaders != nil {
		ctx.IngressHeaders = ctx.IngressHeaders.Clone()
	}
	if aa, ok := m.(AttemptAdapter); ok {
		if req.Headers == nil {
			req.Headers = make(http.Header)
		}
		beforeProtected := snapshotProtectedHeaders(req.Headers, protected...)
		if err := aa.AdaptAttempt(ctx, req); err != nil {
			return err
		}
		if req.Headers == nil {
			req.Headers = make(http.Header)
		}
		for k, vs := range req.Headers {
			if isProtectedHeader(k, protected...) {
				orig, existed := beforeProtected[http.CanonicalHeaderKey(k)]
				if !existed || !slices.Equal(orig, vs) {
					restoreProtectedHeaders(req.Headers, beforeProtected, protected...)
					return fmt.Errorf("protected header %q cannot be set", k)
				}
			}
			if !validHTTPHeaderName(k) {
				return fmt.Errorf("invalid header %q", k)
			}
			for _, v := range vs {
				if strings.ContainsAny(v, "\r\n") {
					return fmt.Errorf("invalid header %q", k)
				}
			}
		}
		for k, orig := range beforeProtected {
			cur, exists := req.Headers[k]
			if !exists || !slices.Equal(orig, cur) {
				restoreProtectedHeaders(req.Headers, beforeProtected, protected...)
				return fmt.Errorf("protected header %q cannot be modified", k)
			}
		}
		return nil
	}
	if ra, ok := m.(RequestAdapter); ok {
		adapted, err := ra.AdaptRequest(ctx.Target, req.Body)
		if err != nil {
			return err
		}
		req.Body = adapted
	}
	return nil
}

func (r *Registry) AdaptRequest(ctx TargetContext, body []byte) ([]byte, error) {
	if r == nil || len(body) == 0 {
		return body, nil
	}
	if m, ok := r.Resolve(ctx); ok {
		if a, ok := m.(RequestAdapter); ok {
			return a.AdaptRequest(ctx, body)
		}
		if _, ok := m.(AttemptAdapter); ok {
			in := &AttemptInput{Headers: make(http.Header), Body: body}
			if err := r.AdaptAttempt(AttemptContext{Target: ctx}, in); err != nil {
				return nil, err
			}
			return in.Body, nil
		}
	}
	return body, nil
}

func (r *Registry) ProbeQuota(ctx context.Context, c *http.Client, t TargetContext, key string) (api.RemoteQuotaJSON, error) {
	if m, ok := r.Resolve(t); ok {
		if q, ok := m.(QuotaProber); ok {
			return q.ProbeQuota(ctx, c, t, key)
		}
	}
	return api.RemoteQuotaJSON{}, errors.New("unsupported provider")
}

func Resolve(ctx TargetContext) (Module, bool) { return DefaultRegistry.Resolve(ctx) }
func AdaptAttempt(ctx AttemptContext, req *AttemptInput, protected ...string) error {
	return DefaultRegistry.AdaptAttempt(ctx, req, protected...)
}
func AdaptRequest(ctx TargetContext, b []byte) ([]byte, error) {
	return DefaultRegistry.AdaptRequest(ctx, b)
}
func ProbeQuota(ctx context.Context, c *http.Client, t TargetContext, key string) (api.RemoteQuotaJSON, error) {
	return DefaultRegistry.ProbeQuota(ctx, c, t, key)
}

// RegisterPluginProvider rejects all collisions, including with built-ins.
func (r *Registry) RegisterPluginProvider(pluginID string, p ProviderSpec) error {
	return r.RegisterPluginProviders(pluginID, []ProviderSpec{p})
}

// RegisterPluginProviders registers a plugin's declarations atomically as Modules.
func (r *Registry) RegisterPluginProviders(pluginID string, specs []ProviderSpec) error {
	mods := make([]Module, len(specs))
	for i, p := range specs {
		mods[i] = SpecModule{clone(p)}
	}
	return r.RegisterPluginModules(pluginID, mods)
}

// RegisterPluginModule registers a single plugin Module, rejecting any collision.
func (r *Registry) RegisterPluginModule(pluginID string, m Module) error {
	return r.RegisterPluginModules(pluginID, []Module{m})
}

// RegisterPluginModules registers a plugin's modules atomically into the unified store.
func (r *Registry) RegisterPluginModules(pluginID string, mods []Module) error {
	return r.registerPluginModules(pluginID, mods, false)
}

// ReplacePluginModules atomically replaces all modules owned by pluginID without
// touching built-in providers or modules owned by other plugins.
func (r *Registry) ReplacePluginModules(pluginID string, mods []Module) error {
	return r.registerPluginModules(pluginID, mods, true)
}

func (r *Registry) registerPluginModules(pluginID string, mods []Module, replace bool) error {
	if strings.TrimSpace(pluginID) == "" {
		return fmt.Errorf("plugin id is required")
	}
	seen := make(map[string]bool, len(mods))
	specs := make([]ProviderSpec, len(mods))
	for i, m := range mods {
		if m == nil {
			return errors.New("nil module")
		}
		p := m.Spec()
		if err := ValidatePluginProvider(p); err != nil {
			return err
		}
		if seen[p.ID] {
			return fmt.Errorf("provider id %q declared more than once", p.ID)
		}
		seen[p.ID] = true
		specs[i] = p
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.modules == nil {
		r.modules = make(map[string]Module)
	}
	if r.owner == nil {
		r.owner = make(map[string]string)
	}
	for _, p := range specs {
		if _, ok := r.modules[p.ID]; ok {
			if owner, isPlugin := r.owner[p.ID]; isPlugin {
				if replace && owner == pluginID {
					continue
				}
				return fmt.Errorf("provider id %q already registered by plugin %q", p.ID, owner)
			}
			return fmt.Errorf("provider id %q collides with built-in provider", p.ID)
		}
	}
	if replace {
		for id, owner := range r.owner {
			if owner == pluginID {
				delete(r.owner, id)
				delete(r.modules, id)
			}
		}
	}
	for i, p := range specs {
		r.modules[p.ID] = mods[i]
		r.owner[p.ID] = pluginID
	}
	return nil
}

// Owner returns the owning plugin ID for a plugin-registered provider, or false
// for built-in and unknown providers.
func (r *Registry) Owner(providerID string) (string, bool) {
	if r == nil {
		return "", false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	owner, ok := r.owner[providerID]
	return owner, ok
}

func (r *Registry) UnregisterPlugin(pluginID string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for id, owner := range r.owner {
		if owner == pluginID {
			delete(r.owner, id)
			delete(r.modules, id)
		}
	}
}

// List returns built-ins in catalog order followed by plugins sorted by ID.
func (r *Registry) List() []ProviderSpec {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	mods := r.orderedModulesLocked()
	r.mu.RUnlock()
	out := make([]ProviderSpec, 0, len(mods))
	for _, m := range mods {
		out = append(out, clone(m.Spec()))
	}
	return out
}

func (r *Registry) Lookup(id string) (ProviderSpec, bool) {
	m, ok := r.LookupModule(id)
	if !ok {
		return ProviderSpec{}, false
	}
	return clone(m.Spec()), true
}

var DefaultRegistry = NewRegistry()

// List returns independent copies from the default registry.
func List() []ProviderSpec                  { return DefaultRegistry.List() }
func Lookup(id string) (ProviderSpec, bool) { return DefaultRegistry.Lookup(id) }
