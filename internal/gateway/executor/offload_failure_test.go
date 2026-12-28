package executor

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/lidessen/crabbro/internal/gateway/codec"
	"github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/shared"
)

func TestOffloadFailureSignals(t *testing.T) {
	for _, tc := range []struct {
		name    string
		status  int
		body    string
		cooling bool
		want    shared.OffloadFailure
	}{
		{name: "cooling", cooling: true, want: shared.OffloadRoutingUnavailable},
		{name: "rate limit", status: 429, body: `{"error":"rate limit"}`, want: shared.OffloadUpstreamUnavailable},
		{name: "quota exhausted", status: 429, body: `{"error":"insufficient_quota"}`, want: shared.OffloadUpstreamUnavailable},
		{name: "auth error", status: 401, body: `{"error":"invalid api key"}`, want: shared.OffloadUpstreamUnavailable},
		{name: "model unavailable", status: 404, body: `{"error":"model_not_found"}`, want: shared.OffloadUpstreamUnavailable},
		{name: "bad request", status: 400, body: `{"error":"invalid request"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			up := &testUpstream{server: &httptest.Server{URL: "http://upstream.test"}}
			exec, snap := newExecutorFixture(t, up)
			exec.roundTrip = func(r *http.Request) (*http.Response, error) {
				up.hits.Add(1)
				return &http.Response{StatusCode: tc.status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(tc.body))}, nil
			}
			if tc.cooling {
				exec.Router.Health.EnterPlanCooldown("plan-0", "plan", "test", time.Minute, time.Now())
			}
			body := `{"model":"coding-main","messages":[]}`
			req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body))
			var got shared.OffloadFailure
			req = req.WithContext(shared.WithOffloadFailureObserver(req.Context(), func(reason shared.OffloadFailure) { got = reason }))
			exec.ServeHTTP(httptest.NewRecorder(), req, snap, codec.IngressInfo{Protocol: config.ProtocolAnthropic, Family: config.FamilyGenerative, Action: "messages", RequestedModel: "coding-main"}, []byte(body))
			if got != tc.want {
				t.Fatalf("failure = %q, want %q", got, tc.want)
			}
			if tc.cooling && up.hits.Load() != 0 {
				t.Fatal("cooling candidate was attempted")
			}
		})
	}
}

func TestOffloadAttemptsIndicateUpstreamUnavailable(t *testing.T) {
	if !offloadAttemptsIndicateUpstreamUnavailable([]shared.GatewayAttempt{
		{ErrorKind: ErrKindUpstreamUnavailable},
		{ErrorKind: ErrKindVendorRejection},
	}) {
		t.Fatal("expected earlier upstream unavailability followed by vendor rejection to report upstream_unavailable")
	}
	if offloadAttemptsIndicateUpstreamUnavailable([]shared.GatewayAttempt{
		{ErrorKind: ErrKindUpstreamUnavailable},
		{ErrorKind: ErrKindClientBadRequest},
	}) {
		t.Fatal("non-retryable client bad request should not report upstream_unavailable")
	}
}
