package shared

import "context"

type OffloadFailure string

const (
	OffloadGatewayUnavailable  OffloadFailure = "gateway_unavailable"
	OffloadRoutingUnavailable  OffloadFailure = "routing_unavailable"
	OffloadUpstreamUnavailable OffloadFailure = "upstream_unavailable"
)

type offloadFailureObserverKey struct{}

// WithOffloadFailureObserver attaches an in-process observer. Upstream HTTP
// headers and bodies cannot supply a reason for switching authentication.
func WithOffloadFailureObserver(ctx context.Context, observe func(OffloadFailure)) context.Context {
	return context.WithValue(ctx, offloadFailureObserverKey{}, observe)
}

// ReportOffloadFailure must run before committing the gateway response.
func ReportOffloadFailure(ctx context.Context, failure OffloadFailure) {
	if observe, _ := ctx.Value(offloadFailureObserverKey{}).(func(OffloadFailure)); observe != nil {
		observe(failure)
	}
}
