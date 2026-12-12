// Package provider describes built-in gateway providers and their authentication methods.
package provider

import (
	"context"
	"errors"
	"fmt"
	"github.com/lidessen/crabbro/pkg/api"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"
)

type AuthKind string

const (
	APIKey    AuthKind = "api-key"
	KeyPool   AuthKind = "key-pool"
	OAuthSIWC AuthKind = "oauth-siwc"
)

// PublicName returns the authentication method name used by the CLI.
func (k AuthKind) PublicName() string {
	if k == OAuthSIWC {
		return "oauth"
	}
	return string(k)
}

type AuthMethodSpec struct {
	Kind AuthKind `json:"kind"`
}

type ProviderSpec struct {
	ID               string           `json:"id"`
	DisplayName      string           `json:"displayName"`
	DefaultBaseURL   string           `json:"defaultBaseUrl,omitempty"`
	DefaultEndpoints []string         `json:"defaultEndpoints,omitempty"`
	DefaultModels    []string         `json:"defaultModels,omitempty"`
	SupportedAuth    []AuthMethodSpec `json:"authMethods"`
}

var identifierPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

// ValidatePluginProvider validates a declaration without restricting custom auth kinds.
func ValidatePluginProvider(p ProviderSpec) error {
	if !identifierPattern.MatchString(p.ID) {
		return fmt.Errorf("invalid provider id %q", p.ID)
	}
	if strings.TrimSpace(p.DisplayName) == "" {
		return fmt.Errorf("provider %q requires displayName", p.ID)
	}
	if p.DefaultBaseURL != "" {
		u, err := url.Parse(p.DefaultBaseURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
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
	if len(p.SupportedAuth) == 0 {
		return fmt.Errorf("provider %q requires authMethods", p.ID)
	}
	seen := map[AuthKind]bool{}
	for _, a := range p.SupportedAuth {
		if !identifierPattern.MatchString(string(a.Kind)) || seen[a.Kind] {
			return fmt.Errorf("provider %q has invalid or duplicate auth kind %q", p.ID, a.Kind)
		}
		seen[a.Kind] = true
	}
	return nil
}

func clone(p ProviderSpec) ProviderSpec {
	p.SupportedAuth = append([]AuthMethodSpec(nil), p.SupportedAuth...)
	p.DefaultEndpoints = append([]string(nil), p.DefaultEndpoints...)
	p.DefaultModels = append([]string(nil), p.DefaultModels...)
	return p
}

type registeredProvider struct {
	owner string
	spec  ProviderSpec
}

// Registry holds built-ins and independently owned plugin providers.
type Registry struct {
	mu          sync.RWMutex
	plugins     map[string]registeredProvider
	modules     []Module
	moduleIndex map[string]int
}

func NewEmptyRegistry() *Registry {
	return &Registry{plugins: make(map[string]registeredProvider), moduleIndex: make(map[string]int)}
}
func NewRegistry() *Registry { r := NewEmptyRegistry(); RegisterBuiltins(r); return r }
func normalizedSpec(m Module) ProviderSpec {
	p := m.Spec()
	if len(p.SupportedAuth) == 0 {
		p.SupportedAuth = []AuthMethodSpec{{APIKey}, {KeyPool}}
	}
	return p
}
func (r *Registry) RegisterModule(m Module) error {
	if m == nil {
		return errors.New("nil module")
	}
	p := m.Spec()
	if !identifierPattern.MatchString(p.ID) {
		return fmt.Errorf("invalid provider id %q", p.ID)
	}
	if strings.TrimSpace(p.DisplayName) == "" {
		return fmt.Errorf("provider %q requires displayName", p.ID)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.moduleIndex == nil {
		r.moduleIndex = make(map[string]int)
	}
	if _, ok := r.plugins[p.ID]; ok {
		return fmt.Errorf("provider id %q already registered by plugin", p.ID)
	}
	if i, ok := r.moduleIndex[p.ID]; ok {
		r.modules[i] = m
	} else {
		r.moduleIndex[p.ID] = len(r.modules)
		r.modules = append(r.modules, m)
	}
	return nil
}
func (r *Registry) UnregisterModule(id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	i, ok := r.moduleIndex[id]
	if !ok {
		return false
	}
	r.modules = append(r.modules[:i], r.modules[i+1:]...)
	delete(r.moduleIndex, id)
	for j := i; j < len(r.modules); j++ {
		r.moduleIndex[r.modules[j].Spec().ID] = j
	}
	return true
}
func (r *Registry) LookupModule(id string) (Module, bool) {
	if r == nil {
		return nil, false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	i, ok := r.moduleIndex[id]
	if !ok {
		return nil, false
	}
	return r.modules[i], true
}
func (r *Registry) Resolve(ctx TargetContext) (Module, bool) {
	if r == nil {
		return nil, false
	}
	if p := strings.TrimSpace(ctx.ProviderID); p != "" {
		if m, ok := r.LookupModule(strings.ToLower(p)); ok {
			return m, true
		}
	}
	r.mu.RLock()
	mods := append([]Module(nil), r.modules...)
	r.mu.RUnlock()
	for _, m := range mods {
		if x, ok := m.(Matcher); ok && x.Match(ctx) {
			return m, true
		}
	}
	return r.LookupModule(strings.ToLower(strings.TrimSpace(ctx.PlanID)))
}
func (r *Registry) AdaptRequest(ctx TargetContext, body []byte) ([]byte, error) {
	if r == nil || len(body) == 0 {
		return body, nil
	}
	if m, ok := r.Resolve(ctx); ok {
		if a, ok := m.(RequestAdapter); ok {
			return a.AdaptRequest(ctx, body)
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

// RegisterPluginProviders registers a plugin's declarations atomically.
func (r *Registry) RegisterPluginProviders(pluginID string, specs []ProviderSpec) error {
	if strings.TrimSpace(pluginID) == "" {
		return fmt.Errorf("plugin id is required")
	}
	seen := make(map[string]bool, len(specs))
	for _, p := range specs {
		if err := ValidatePluginProvider(p); err != nil {
			return err
		}
		if seen[p.ID] {
			return fmt.Errorf("provider id %q declared more than once", p.ID)
		}
		seen[p.ID] = true
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, p := range specs {
		if _, ok := r.moduleIndex[p.ID]; ok {
			return fmt.Errorf("provider id %q collides with built-in provider", p.ID)
		}
		if existing, ok := r.plugins[p.ID]; ok {
			return fmt.Errorf("provider id %q already registered by plugin %q", p.ID, existing.owner)
		}
	}
	if r.plugins == nil {
		r.plugins = make(map[string]registeredProvider)
	}
	for _, p := range specs {
		r.plugins[p.ID] = registeredProvider{pluginID, clone(p)}
	}
	return nil
}

func (r *Registry) UnregisterPlugin(pluginID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for id, p := range r.plugins {
		if p.owner == pluginID {
			delete(r.plugins, id)
		}
	}
}

// List returns built-ins in catalog order followed by plugins sorted by ID.
func (r *Registry) List() []ProviderSpec {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]ProviderSpec, 0, len(r.modules)+len(r.plugins))
	for _, m := range r.modules {
		out = append(out, clone(normalizedSpec(m)))
	}
	ids := make([]string, 0, len(r.plugins))
	for id := range r.plugins {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		out = append(out, clone(r.plugins[id].spec))
	}
	return out
}

func (r *Registry) Lookup(id string) (ProviderSpec, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if i, ok := r.moduleIndex[id]; ok {
		return clone(normalizedSpec(r.modules[i])), true
	}
	p, ok := r.plugins[id]
	if !ok {
		return ProviderSpec{}, false
	}
	return clone(p.spec), true
}

var DefaultRegistry = NewRegistry()

// List returns independent copies from the default registry.
func List() []ProviderSpec                  { return DefaultRegistry.List() }
func Lookup(id string) (ProviderSpec, bool) { return DefaultRegistry.Lookup(id) }
