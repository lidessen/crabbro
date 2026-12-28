package provider

import (
	"context"
	"net/http"
)

// TransportProvider is an optional Module capability that supplies a custom
// http.RoundTripper for matching targets instead of the default proxy pool.
// Returned RoundTrippers must be safe for concurrent use by multiple goroutines
// and must honor req.Context() cancellation promptly.
type TransportProvider interface {
	TransportFor(target TargetContext) (rt http.RoundTripper, ok bool)
}

// ManagedAuthProvider is an optional Module capability indicating that the
// provider's custom transport manages outbound authentication headers itself.
// ExtractScrubValues runs strictly in-process to collect secret values (such as
// access and refresh tokens) for header/body/capture redaction and must never
// cross an IPC or RPC boundary.
type ManagedAuthProvider interface {
	ManagesAuthHeaders() bool
	ExtractScrubValues(rawSecret string) []string
}

// ModelEligibilityProvider is an optional Module capability that reports
// per-account model eligibility for routing decisions.
// Implementations must return an immutable snapshot map (callers read it
// without holding locks) and honor ctx cancellation.
type ModelEligibilityProvider interface {
	EligibleModels(ctx context.Context, target TargetContext) (allowed map[string]bool, known bool, err error)
}
