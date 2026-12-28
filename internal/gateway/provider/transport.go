package provider

import (
	"context"
	"net/http"
)

// TransportProvider is an optional Module capability that supplies a custom
// http.RoundTripper for matching targets instead of the default proxy pool.
type TransportProvider interface {
	TransportFor(target TargetContext) (rt http.RoundTripper, ok bool)
}

// ManagedAuthProvider is an optional Module capability indicating that the
// provider's custom transport manages outbound authentication headers itself.
type ManagedAuthProvider interface {
	ManagesAuthHeaders() bool
	ExtractScrubValues(rawSecret string) []string
}

// ModelEligibilityProvider is an optional Module capability that reports
// per-account model eligibility for routing decisions.
type ModelEligibilityProvider interface {
	EligibleModels(ctx context.Context, target TargetContext) (allowed map[string]bool, known bool, err error)
}
