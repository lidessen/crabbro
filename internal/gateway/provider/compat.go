package provider

import (
	"strings"
	"sync"
)

// CompatContext carries credential-free upstream target metadata for request compatibility adapters.
type CompatContext struct {
	ProviderID string
	PlanID     string
	Protocol   string
	BaseURL    string
	Model      string
}

// LegacyRequestAdapter adapts an outgoing upstream request body for a specific upstream compatibility quirk.
type LegacyRequestAdapter interface {
	Name() string
	Match(ctx CompatContext) bool
	AdaptRequest(ctx CompatContext, body []byte) ([]byte, error)
}

// CompatRegistry stores request adapters in registration order.
type CompatRegistry struct {
	mu       sync.RWMutex
	adapters []LegacyRequestAdapter
}

// NewCompatRegistry creates an empty registry.
func NewCompatRegistry() *CompatRegistry { return &CompatRegistry{} }

// Register adds an adapter or replaces an existing adapter of the same name.
func (r *CompatRegistry) Register(a LegacyRequestAdapter) {
	if a == nil || strings.TrimSpace(a.Name()) == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for i, existing := range r.adapters {
		if existing.Name() == a.Name() {
			r.adapters[i] = a
			return
		}
	}
	r.adapters = append(r.adapters, a)
}

// Unregister removes an adapter by name.
func (r *CompatRegistry) Unregister(name string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i, a := range r.adapters {
		if a.Name() == name {
			r.adapters = append(r.adapters[:i], r.adapters[i+1:]...)
			return true
		}
	}
	return false
}

// Names returns adapter names in registration order.
func (r *CompatRegistry) Names() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	names := make([]string, 0, len(r.adapters))
	for _, a := range r.adapters {
		names = append(names, a.Name())
	}
	return names
}

// AdaptRequest applies matching adapters to the request in registration order.
func (r *CompatRegistry) AdaptRequest(ctx CompatContext, body []byte) ([]byte, error) {
	if r == nil || len(body) == 0 {
		return body, nil
	}
	r.mu.RLock()
	adapters := append([]LegacyRequestAdapter(nil), r.adapters...)
	r.mu.RUnlock()
	current := body
	for _, a := range adapters {
		if a.Match(ctx) {
			var err error
			current, err = a.AdaptRequest(ctx, current)
			if err != nil {
				return current, err
			}
		}
	}
	return current, nil
}

var defaultCompatRegistry = NewCompatRegistry()

// DefaultCompatRegistry returns the process-wide registry.
func DefaultCompatRegistry() *CompatRegistry { return defaultCompatRegistry }

// RegisterCompat registers an adapter in the default registry.
func RegisterCompat(a LegacyRequestAdapter) { defaultCompatRegistry.Register(a) }
