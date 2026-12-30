package executor

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lidessen/crabbro/internal/gateway/codec"
	"github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/gateway/router"
	"github.com/lidessen/crabbro/internal/shared"
)

func vendorModelCooling(e *Executor, planIndex int) bool {
	return e.Router.Health.IsModelCooling(fmt.Sprintf("plan-%d", planIndex), fmt.Sprintf("claude-%d", planIndex), time.Now().UTC())
}

func TestVendorRejectionMultiHopThenSuccessCommitsCooldown(t *testing.T) {
	e, snap := vendorFixture(t, "a", "b", "c")
	var hosts []string
	e.roundTrip = func(r *http.Request) (*http.Response, error) {
		hosts = append(hosts, r.URL.Host)
		switch r.URL.Host {
		case "origin-0.example", "origin-1.example":
			return vendorResponse(400, `{"error":{"type":"invalid_request_error","message":"vendor rejected input"}}`), nil
		default:
			return vendorResponse(200, anthropicOK), nil
		}
	}
	rec := serveAnthropic(t, e, snap, userTurn)
	if rec.Code != 200 {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	if !slices.Equal(hosts, []string{"origin-0.example", "origin-1.example", "origin-2.example"}) {
		t.Fatalf("attempt order: %v", hosts)
	}
	for i, want := range []bool{true, true, false} {
		if got := vendorModelCooling(e, i); got != want {
			t.Fatalf("plan-%d cooling=%v want %v", i, got, want)
		}
	}
	// The next strict-failover request avoids both cooled lanes entirely.
	hosts = nil
	rec = serveAnthropic(t, e, snap, userTurn)
	if rec.Code != 200 || !slices.Equal(hosts, []string{"origin-2.example"}) {
		t.Fatalf("status %d hosts=%v body=%s", rec.Code, hosts, rec.Body.String())
	}
}

func TestVendorRejectionFailsOverAfterEarlierFailure(t *testing.T) {
	e, snap := vendorFixture(t, "a", "b", "c")
	var hosts []string
	e.roundTrip = func(r *http.Request) (*http.Response, error) {
		hosts = append(hosts, r.URL.Host)
		switch r.URL.Host {
		case "origin-0.example":
			return vendorResponse(500, `{"error":{"type":"server_error"}}`), nil
		case "origin-1.example":
			return vendorResponse(400, `{"error":{"message":"vendor rejected input"}}`), nil
		default:
			return vendorResponse(200, anthropicOK), nil
		}
	}
	rec := serveAnthropic(t, e, snap, userTurn)
	if rec.Code != 200 || !slices.Equal(hosts, []string{"origin-0.example", "origin-1.example", "origin-2.example"}) {
		t.Fatalf("status %d hosts=%v body=%s", rec.Code, hosts, rec.Body.String())
	}
	if vendorModelCooling(e, 1) != true || vendorModelCooling(e, 2) {
		t.Fatalf("unexpected cooling: plan-1=%v plan-2=%v", vendorModelCooling(e, 1), vendorModelCooling(e, 2))
	}
}

func TestVendorRejectionAllCandidatesKeepsSoftDemotionOnly(t *testing.T) {
	e, snap := vendorFixture(t, "a", "b", "c")
	hits := 0
	var lastBody string
	e.roundTrip = func(*http.Request) (*http.Response, error) {
		hits++
		lastBody = fmt.Sprintf(`{"error":{"type":"invalid_request_error","message":"rejected-%d"}}`, hits)
		return vendorResponse(400, lastBody), nil
	}
	rec := serveAnthropic(t, e, snap, userTurn)
	if hits != 3 || rec.Code != 400 || rec.Body.String() != lastBody {
		t.Fatalf("hits=%d status=%d body=%s want %s", hits, rec.Code, rec.Body.String(), lastBody)
	}
	for i := 0; i < 3; i++ {
		if vendorModelCooling(e, i) {
			t.Fatalf("plan-%d must not receive a hard cooldown when every candidate rejected", i)
		}
	}
	// No hard cooldown means the next request still evaluates all candidates.
	firstHits := hits
	rec = serveAnthropic(t, e, snap, userTurn)
	if rec.Code != 400 || hits != firstHits+3 {
		t.Fatalf("retry after all-rejected hit %d new candidates, want 3", hits-firstHits)
	}
}

func TestVendorRejectionSkipsSameVendorSiblingsWithoutBudget(t *testing.T) {
	e, snap := vendorFixture(t, "a", "a", "b")
	var hosts []string
	e.roundTrip = func(r *http.Request) (*http.Response, error) {
		hosts = append(hosts, r.URL.Host)
		if r.URL.Host == "origin-0.example" {
			return vendorResponse(400, `{"error":{"message":"rejected"}}`), nil
		}
		return vendorResponse(200, anthropicOK), nil
	}
	rec := serveAnthropic(t, e, snap, userTurn)
	if rec.Code != 200 || !slices.Equal(hosts, []string{"origin-0.example", "origin-2.example"}) {
		t.Fatalf("status %d hosts=%v body=%s", rec.Code, hosts, rec.Body.String())
	}
	if !vendorModelCooling(e, 0) {
		t.Fatal("rejected vendor must be cooled after another vendor succeeded")
	}
	if vendorModelCooling(e, 1) {
		t.Fatal("skipped same-vendor sibling must not be cooled")
	}

	// A skipped sibling does not consume the route attempt budget: with two
	// retries available, three distinct vendors still get evaluated.
	e, snap = vendorFixture(t, "a", "a", "b", "c")
	snap.Routes[0].Policy.MaxAttempts = 3
	hosts = nil
	e.roundTrip = func(r *http.Request) (*http.Response, error) {
		hosts = append(hosts, r.URL.Host)
		return vendorResponse(400, fmt.Sprintf(`{"error":{"message":"rejected-%d"}}`, len(hosts))), nil
	}
	rec = serveAnthropic(t, e, snap, userTurn)
	if rec.Code != 400 || !slices.Equal(hosts, []string{"origin-0.example", "origin-2.example", "origin-3.example"}) {
		t.Fatalf("status %d hosts=%v body=%s", rec.Code, hosts, rec.Body.String())
	}
}

func TestVendorRejectionHonorsMaxAttempts(t *testing.T) {
	e, snap := vendorFixture(t, "a", "b", "c")
	snap.Routes[0].Policy.MaxAttempts = 2
	hits := 0
	var lastBody string
	e.roundTrip = func(*http.Request) (*http.Response, error) {
		hits++
		lastBody = fmt.Sprintf(`{"error":{"message":"rejected-%d"}}`, hits)
		return vendorResponse(400, lastBody), nil
	}
	rec := serveAnthropic(t, e, snap, userTurn)
	if hits != 2 || rec.Code != 400 || rec.Body.String() != lastBody {
		t.Fatalf("hits=%d status=%d body=%s want %s", hits, rec.Code, rec.Body.String(), lastBody)
	}
}

func TestVendorRejectionDoesNotRecoolAfterNewerSuccess(t *testing.T) {
	e, snap := vendorFixture(t, "a", "b")
	qEntered := make(chan struct{})
	releaseQ := make(chan struct{})
	var pCalls atomic.Int32
	var qOnce atomic.Bool
	e.roundTrip = func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "origin-0.example" {
			if pCalls.Add(1) == 1 {
				return vendorResponse(400, `{"error":{"type":"invalid_request_error","message":"rejected"}}`), nil
			}
			return vendorResponse(200, anthropicOK), nil
		}
		if qOnce.CompareAndSwap(false, true) {
			close(qEntered)
		}
		<-releaseQ
		return vendorResponse(200, anthropicOK), nil
	}

	// Request A: plan-0 rejects, then plan-1 blocks in its upstream call.
	respA := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(userTurn))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, req, snap, codec.IngressInfo{
			Protocol: config.ProtocolAnthropic, Family: config.FamilyGenerative, Action: "messages", RequestedModel: "coding-main",
		}, []byte(userTurn))
		respA <- rec
	}()
	<-qEntered

	// Request B: succeeds on the originally rejected plan while A is waiting.
	onlyPrimary := &config.Route{
		ID:      "coding-primary",
		Family:  config.FamilyGenerative,
		Match:   snap.Routes[0].Match,
		Policy:  config.RoutePolicy{Preset: config.PresetStrictFailover, MaxAttempts: 1},
		Targets: []config.Target{snap.Routes[0].Targets[0]},
	}
	snapB := &config.Snapshot{
		Generation: 2,
		Plans:      snap.Plans,
		AllPlans:   snap.AllPlans,
		Routes:     []*config.Route{onlyPrimary},
		AllRoutes:  []*config.Route{onlyPrimary},
	}
	recB := serveAnthropic(t, e, snapB, userTurn)
	if recB.Code != 200 {
		t.Fatalf("request B status %d: %s", recB.Code, recB.Body.String())
	}

	close(releaseQ)
	recA := <-respA
	if recA.Code != 200 {
		t.Fatalf("request A status %d: %s", recA.Code, recA.Body.String())
	}
	if vendorModelCooling(e, 0) {
		t.Fatal("stale vendor rejection re-cooled a model that succeeded later")
	}
}

func TestVendorRejectionCooldownRespectsLaterSuccess(t *testing.T) {
	e, snap := vendorFixture(t, "alpha", "beta")
	sig := router.ExtractSignals("", config.ProtocolAnthropic, config.FamilyGenerative, "coding-main", "", nil)
	sel, err := e.Router.Select(t.Context(), snap, sig)
	if err != nil || sel == nil {
		t.Fatalf("select: sel=%v err=%v", sel, err)
	}
	var rejected router.Candidate
	for _, cand := range sel.Candidates {
		if cand.Plan.ID == "plan-0" {
			rejected = cand
		}
	}
	if rejected.Plan == nil {
		t.Fatal("missing plan-0 candidate")
	}
	reachedBeta := make(chan struct{})
	releaseBeta := make(chan struct{})
	e.roundTrip = func(r *http.Request) (*http.Response, error) {
		switch r.URL.Hostname() {
		case "origin-0.example":
			return vendorResponse(400, `{"error":{"message":"alpha rejected"}}`), nil
		case "origin-1.example":
			close(reachedBeta)
			<-releaseBeta
			return vendorResponse(200, anthropicOK), nil
		}
		return vendorResponse(500, `{"error":{"message":"unexpected host"}}`), nil
	}
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(userTurn))
	req.Header.Set("Content-Type", "application/json")
	recCh := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, req, snap, codec.IngressInfo{
			Protocol: config.ProtocolAnthropic, Family: config.FamilyGenerative,
			Action: "messages", RequestedModel: "coding-main",
		}, []byte(userTurn))
		recCh <- rec
	}()
	<-reachedBeta
	// Request B succeeds on the rejected pair, clearing its demotion and
	// advancing its epoch before request A finishes.
	e.recordSuccess(context.Background(), sel, rejected, shared.TokenUsage{}, 0, 1, 0, false, nil, nil)
	close(releaseBeta)
	rec := <-recCh
	if rec.Code != http.StatusOK {
		t.Fatalf("request A status=%d body=%s", rec.Code, rec.Body.String())
	}
	if vendorModelCooling(e, 0) {
		t.Fatal("stale vendor rejection cooldown was re-applied after a later success on the same pair")
	}
}

func TestVendorRejectionCooldownNotCommittedOnStreamFailure(t *testing.T) {
	first := newTestUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, `{"error":{"message":"vendor rejected input"}}`)
	})
	second := newTestUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Content-Length", "4096")
		w.WriteHeader(http.StatusOK)
		fmt.Fprint(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"partial\"}}\n\n")
	})
	e, snap := newExecutorFixture(t, first, second)
	rec := serveAnthropic(t, e, snap, `{"model":"coding-main","stream":true,"messages":[{"role":"user","content":"hi"}]}`)
	if first.hits.Load() != 1 || second.hits.Load() != 1 {
		t.Fatalf("hits first=%d second=%d", first.hits.Load(), second.hits.Load())
	}
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "partial") || !strings.Contains(rec.Body.String(), "event: error") {
		t.Fatalf("unexpected committed stream response: status=%d body=%s", rec.Code, rec.Body.String())
	}
	if vendorModelCooling(e, 0) {
		t.Fatal("a committed stream that failed mid-stream must not hard-cool the earlier vendor_rejection candidate")
	}
}

func TestVendorRejectionCooldownNotCommittedOnStreamSSEError(t *testing.T) {
	first := newTestUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, `{"error":{"message":"vendor rejected input"}}`)
	})
	second := newTestUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		fmt.Fprint(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"partial\"}}\n\n")
		fmt.Fprint(w, "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\",\"message\":\"busy\"}}\n\n")
	})
	e, snap := newExecutorFixture(t, first, second)
	rec := serveAnthropic(t, e, snap, `{"model":"coding-main","stream":true,"messages":[{"role":"user","content":"hi"}]}`)
	if first.hits.Load() != 1 || second.hits.Load() != 1 {
		t.Fatalf("hits first=%d second=%d", first.hits.Load(), second.hits.Load())
	}
	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, "partial") || !strings.Contains(body, "overloaded_error") {
		t.Fatalf("unexpected committed stream response: status=%d body=%s", rec.Code, body)
	}
	if strings.Count(body, "event: error") != 1 {
		t.Fatalf("fast path must not inject a duplicate error frame: %s", body)
	}
	if vendorModelCooling(e, 0) {
		t.Fatal("a stream carrying a protocol-level error event must not hard-cool the earlier vendor_rejection candidate")
	}
}

func TestVendorRejectionCooldownNotCommittedOnMultiChoiceSSEError(t *testing.T) {
	first := newTestUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, `{"error":{"message":"vendor rejected input"}}`)
	})
	second := newTestUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"partial\"}}]}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"finish_reason\":\"stop\"},{\"index\":1,\"finish_reason\":\"error\"}]}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	})
	e, snap := newExecutorFixture(t, first, second)
	for _, plan := range snap.Plans {
		baseURL := plan.Endpoints[config.ProtocolAnthropic].BaseURL
		plan.Endpoints = map[string]*config.EndpointSpec{
			config.ProtocolOpenAIChat: {BaseURL: baseURL},
		}
	}
	snap.Routes[0].Match.Protocols = []string{config.ProtocolOpenAIChat}
	body := `{"model":"coding-main","stream":true,"messages":[{"role":"user","content":"hi"}]}`
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req, snap, codec.IngressInfo{
		Protocol: config.ProtocolOpenAIChat, Family: config.FamilyGenerative,
		Action: "chat/completions", RequestedModel: "coding-main", Stream: true,
	}, []byte(body))
	if first.hits.Load() != 1 || second.hits.Load() != 1 {
		t.Fatalf("hits first=%d second=%d", first.hits.Load(), second.hits.Load())
	}
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "partial") {
		t.Fatalf("unexpected committed stream response: status=%d body=%s", rec.Code, rec.Body.String())
	}
	if vendorModelCooling(e, 0) {
		t.Fatal("a multi-choice stream carrying a protocol-level error event must not hard-cool the earlier vendor_rejection candidate")
	}
}

func TestSuccessfulAttemptClearsVendorRejectionCooldown(t *testing.T) {
	e, snap := vendorFixture(t, "alpha")
	sig := router.ExtractSignals("", config.ProtocolAnthropic, config.FamilyGenerative, "coding-main", "", nil)
	sel, err := e.Router.Select(t.Context(), snap, sig)
	if err != nil || sel == nil || len(sel.Candidates) == 0 {
		t.Fatalf("select: sel=%v err=%v", sel, err)
	}
	cand := sel.Candidates[0]
	now := time.Now().UTC()
	epoch := e.Router.Health.RecordAttemptWithEpoch(cand.Plan.ID, cand.Target.Model, router.AttemptMetrics{Failed: true, VendorRejected: true}, now)
	if !e.Router.Health.EnterVendorRejectionCooldown(cand.Plan.ID, cand.Target.Model, "upstream rejected request (400)", VendorRejectionCooldown, now, epoch) {
		t.Fatal("precondition: rejected cooldown not committed")
	}
	if !e.Router.Health.IsModelCooling(cand.Plan.ID, cand.Target.Model, now) {
		t.Fatal("precondition: model should be cooling")
	}
	e.recordSuccess(context.Background(), sel, cand, shared.TokenUsage{}, 0, 1, 0, false, nil, nil)
	if e.Router.Health.IsModelCooling(cand.Plan.ID, cand.Target.Model, now.Add(time.Second)) {
		t.Fatal("a success must clear the vendor_rejection cooldown")
	}
}

func TestSuccessfulAttemptDoesNotClearHardModelCooldown(t *testing.T) {
	e, snap := vendorFixture(t, "alpha")
	sig := router.ExtractSignals("", config.ProtocolAnthropic, config.FamilyGenerative, "coding-main", "", nil)
	sel, err := e.Router.Select(t.Context(), snap, sig)
	if err != nil || sel == nil || len(sel.Candidates) == 0 {
		t.Fatalf("select: sel=%v err=%v", sel, err)
	}
	cand := sel.Candidates[0]
	now := time.Now().UTC()
	e.Router.Health.EnterModelCooldown(cand.Plan.ID, cand.Target.Model, "model or endpoint not found (404)", 10*time.Minute, now)
	e.recordSuccess(context.Background(), sel, cand, shared.TokenUsage{}, 0, 1, 0, false, nil, nil)
	if !e.Router.Health.IsModelCooling(cand.Plan.ID, cand.Target.Model, now.Add(time.Second)) {
		t.Fatal("a success must not clear a non-vendor hard model cooldown")
	}
}
