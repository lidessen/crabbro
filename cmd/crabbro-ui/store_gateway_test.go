package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/lidessen/crabbro/pkg/api"
	"github.com/lidessen/crabbro/pkg/client"
)

type testControlTransport http.HandlerFunc

func (transport testControlTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	recorder := httptest.NewRecorder()
	transport(recorder, req)
	return recorder.Result(), nil
}

func newTestControlClient(handler http.HandlerFunc) *client.Client {
	return client.New(client.Options{
		BaseURL:   "http://crabbrod.test",
		Transport: testControlTransport(handler),
	})
}

type resetFailureTransport struct {
	testControlTransport
	err error
}

func (transport resetFailureTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Path == "/v1/gateway/quotas/reset" {
		return nil, transport.err
	}
	return transport.testControlTransport.RoundTrip(req)
}

func TestResetGatewayQuotaReportsFailureAndRefreshesPlans(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"redemption rejected", nil, "no reset coupons available"},
		{"transport failed", errors.New("control connection lost"), "control connection lost"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				transport := testControlTransport(func(w http.ResponseWriter, r *http.Request) {
					switch r.URL.Path {
					case "/v1/gateway/quotas/reset":
						_, _ = io.WriteString(w, `{"error":"no reset coupons available"}`)
					case "/v1/gateway/plans":
						_, _ = io.WriteString(w, `{"plans":[{"id":"coding"}]}`)
					default:
						t.Errorf("unexpected request: %s", r.URL.Path)
						http.NotFound(w, r)
					}
				})
				var rt http.RoundTripper = transport
				if tc.err != nil {
					rt = resetFailureTransport{transport, tc.err}
				}
				a := newApp(client.New(client.Options{BaseURL: "http://crabbrod.test", Transport: rt}), context.Background())
				a.actResetGatewayQuota("coding", "weekly")
				synctest.Wait()
				a.drainQueue()
				if a.busy != "" || a.gwQuotaResetting || len(a.notes) != 1 || !strings.Contains(a.notes[0], tc.want) {
					t.Fatalf("failed reset feedback: busy=%q, resetting=%t, notes=%v", a.busy, a.gwQuotaResetting, a.notes)
				}
				a.st.applyGateway(gwAnswers{plansOK: true, plans: []api.GatewayPlanStatus{{ID: "old"}}})
				st := a.snapshotState()
				if st.gwPlansFetch != gwFresh || len(st.gwPlans) != 1 || st.gwPlans[0].ID != "coding" {
					t.Fatalf("expected refreshed plans to supersede older answers, got %v (%v)", st.gwPlans, st.gwPlansFetch)
				}
			})
		})
	}
}

func TestRefreshNowFetchesIndependentEndpointsConcurrently(t *testing.T) {
	answers := map[string]string{
		"/v1/status":           `{"version":"test"}`,
		"/v1/requests":         `{"requests":[]}`,
		"/v1/rules":            "",
		"/v1/sessions/current": `{}`,
		"/v1/mitm/status":      `{}`,
		"/v1/requests/detail":  `{"request":{"id":"detail"}}`,
		"/v1/gateway/status":   `{"enabled":true}`,
		"/v1/gateway/plans":    `{"plans":[{"id":"fresh-plan"}]}`,
		"/v1/gateway/routes":   "",
		"/v1/gateway/usage":    `{"window":"24h"}`,
		"/v1/secrets":          `{"secrets":[]}`,
	}
	started := make(chan string, len(answers))
	release := make(chan struct{})
	a := &app{
		mirrorHidden: true,
		mirrorPage:   pageDaemon,
		mirrorUsage:  gwUsageRequest{window: "24h", revision: 1},
		st: store{
			detailID:      "detail",
			gwRoutesFetch: gwFresh,
			gwRoutes:      []api.GatewayRouteStatus{{ID: "kept-route"}},
		},
	}
	a.c = newTestControlClient(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/v1/scope" {
			select {
			case <-release:
				_, _ = io.WriteString(w, `{}`)
			default:
				t.Error("scope ran before session response")
			}
			return
		}
		answer, expected := answers[req.URL.Path]
		if !expected {
			http.NotFound(w, req)
			return
		}
		if req.URL.Path == "/v1/gateway/usage" && req.URL.Query().Get("window") != "24h" {
			t.Error("usage request did not use the original range")
		}
		started <- req.URL.Path
		select {
		case <-release:
		case <-req.Context().Done():
			return
		}
		if answer == "" {
			http.Error(w, "endpoint failed", http.StatusServiceUnavailable)
			return
		}
		_, _ = io.WriteString(w, answer)
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	done := make(chan struct{})
	refreshResult := make(chan error, 1)
	go func() {
		defer close(done)
		refreshResult <- a.refreshNow(ctx)
	}()
	defer func() {
		cancel()
		<-done
	}()

	seen := make(map[string]bool, len(answers))
	for range answers {
		select {
		case path := <-started:
			if seen[path] {
				t.Fatalf("duplicate refresh request for %s", path)
			}
			seen[path] = true
		case <-ctx.Done():
			t.Fatalf("only %d refresh requests started before any could finish", len(seen))
		}
	}
	a.mu.Lock()
	a.mirrorUsage = gwUsageRequest{window: "7d", revision: 2}
	a.mu.Unlock()
	close(release)
	<-done

	if err := <-refreshResult; err == nil || !strings.Contains(err.Error(), "gateway routes:") || !strings.Contains(err.Error(), "rules:") {
		t.Fatalf("expected both failed endpoints in refresh error, got %v", err)
	}
	st := a.snapshotState()
	if st.status.Version != "test" || st.detail == nil || !st.hasScope {
		t.Fatal("successful non-gateway endpoints did not update")
	}
	if st.gwRoutesFetch != gwStale || len(st.gwRoutes) != 1 || st.gwRoutes[0].ID != "kept-route" {
		t.Fatal("failed routes request must retain its last successful answer as stale")
	}
	if st.gwStatusFetch != gwFresh || st.gwPlansFetch != gwFresh || st.gwUsageFetch != gwFresh || st.gwSecretsFetch != gwFresh {
		t.Fatal("successful endpoints must update independently of the failed routes request")
	}
	if st.gwUsageCompleted != 1 || st.gwUsageAsked != "24h" || st.gwUsage.Window != "24h" {
		t.Fatal("usage result must retain the range and revision it fetched")
	}
}
