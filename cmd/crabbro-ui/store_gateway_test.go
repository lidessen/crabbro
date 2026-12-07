package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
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

func TestRefreshNowFetchesGatewayConcurrently(t *testing.T) {
	answers := map[string]string{
		"/v1/gateway/status": `{"enabled":true}`,
		"/v1/gateway/plans":  `{"plans":[{"id":"fresh-plan"}]}`,
		"/v1/gateway/routes": "",
		"/v1/gateway/usage":  `{"window":"24h"}`,
		"/v1/secrets":        `{"secrets":[]}`,
	}
	started := make(chan string, len(answers))
	release := make(chan struct{})
	a := &app{
		mirrorUsage: gwUsageRequest{window: "24h", revision: 1},
		st: store{
			gwRoutesFetch: gwFresh,
			gwRoutes:      []api.GatewayRouteStatus{{ID: "kept-route"}},
		},
	}
	a.c = newTestControlClient(func(w http.ResponseWriter, req *http.Request) {
		answer, gateway := answers[req.URL.Path]
		if !gateway {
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
			http.Error(w, "route endpoint failed", http.StatusServiceUnavailable)
			return
		}
		_, _ = io.WriteString(w, answer)
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	done := make(chan struct{})
	go func() {
		defer close(done)
		a.refreshNow(ctx)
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
				t.Fatalf("duplicate gateway request for %s", path)
			}
			seen[path] = true
		case <-ctx.Done():
			t.Fatalf("only %d gateway requests started before any could finish", len(seen))
		}
	}
	a.mu.Lock()
	a.mirrorUsage = gwUsageRequest{window: "7d", revision: 2}
	a.mu.Unlock()
	close(release)
	<-done

	st := a.snapshotState()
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
