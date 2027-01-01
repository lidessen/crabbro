package executor

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lidessen/crabbro/internal/capture"
	"github.com/lidessen/crabbro/internal/gateway/codec"
	"github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/gateway/ir"
	"github.com/lidessen/crabbro/internal/gateway/ledger"
	"github.com/lidessen/crabbro/internal/gateway/protocol"
	"github.com/lidessen/crabbro/internal/gateway/router"
	"github.com/lidessen/crabbro/internal/ring"
	"github.com/lidessen/crabbro/internal/secret"
	"github.com/lidessen/crabbro/internal/shared"
)

func newDecisionRefusalFixture(t *testing.T, rt http.RoundTripper) (*Executor, *config.Snapshot, *ledger.Store, *capture.DefaultSink) {
	t.Helper()
	sec := secret.New(t.TempDir())
	if err := sec.Set("openai-key", "sk-test"); err != nil {
		t.Fatal(err)
	}
	if err := sec.Set("backup-key", "bk-test"); err != nil {
		t.Fatal(err)
	}
	ldg, err := ledger.Open(filepath.Join(t.TempDir(), "usage.db"), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ldg.Close() })

	plans := map[string]*config.Plan{
		"openai": {
			ID:         "openai",
			Credential: "openai-key",
			Endpoints: map[string]*config.EndpointSpec{
				config.ProtocolOpenAIDecisions: {BaseURL: "https://openai.example"},
				config.ProtocolOpenAIChat:      {BaseURL: "https://openai.example"},
			},
			Models: map[string]*config.ModelSpec{
				"gpt-6-luna": {Tier: config.TierFast, Endpoints: []string{config.ProtocolOpenAIDecisions}},
				"gpt-5":      {Tier: config.TierStrong, Endpoints: []string{config.ProtocolOpenAIChat}},
			},
		},
		"backup": {
			ID:         "backup",
			Credential: "backup-key",
			Endpoints: map[string]*config.EndpointSpec{
				config.ProtocolTypeSafeJev: {BaseURL: "https://backup.example"},
			},
			Models: map[string]*config.ModelSpec{
				"jev-1": {Tier: config.TierFast},
			},
		},
	}
	route := &config.Route{
		ID:      "decision",
		Enabled: new(true),
		Family:  config.FamilyDecision,
		Match: config.RouteMatch{
			Protocols: []string{config.ProtocolOpenAIDecisions, config.ProtocolTypeSafeJev, config.ProtocolGeminiDecisions},
			Models:    []string{"decision"},
		},
		Policy: config.RoutePolicy{
			Preset:               config.PresetStrictFailover,
			AllowCrossProtocol:   new(true),
			PreferNativeProtocol: new(false),
			MaxAttempts:          2,
		},
		Targets: []config.Target{
			{Plan: "openai", Model: "gpt-6-luna", EndpointProtocol: config.ProtocolOpenAIDecisions, Priority: 1},
			{Plan: "backup", Model: "jev-1", EndpointProtocol: config.ProtocolTypeSafeJev, Priority: 2},
		},
	}
	snap := &config.Snapshot{
		Generation: 1,
		Plans:      plans,
		AllPlans:   plans,
		Routes:     []*config.Route{route},
		AllRoutes:  []*config.Route{route},
	}

	rtr := router.New(sec, router.NewSessionCacheStore(16), router.NewHealthStore(), ldg)
	sink := capture.NewDefaultSink(ring.NewRequestBuffer(16), nil, nil, nil, nil)
	exec := New(rtr, sec, ldg, sink)
	exec.Bridge = codec.NewBridge()
	exec.roundTrip = rt.RoundTrip

	tr := &http.Transport{}
	tr.RegisterProtocol("https", rt)
	exec.Transports.transports[""] = tr

	return exec, snap, ldg, sink
}

func assertNoOpenAIHealthPenalty(t *testing.T, exec *Executor, ldg *ledger.Store) {
	t.Helper()
	now := time.Now().UTC()
	h := exec.health()
	if cooling, _, _ := h.IsPlanCooling("openai", now); cooling {
		t.Fatal("openai plan entered cooling on semantic decision refusal")
	}
	if h.IsModelCooling("openai", "gpt-6-luna", now) {
		t.Fatal("gpt-6-luna entered model cooling on semantic decision refusal")
	}
	if snap := h.Snapshot("openai", now); !snap.Healthy || snap.ErrorEWMA != 0 {
		t.Fatalf("openai plan health penalized: %+v", snap)
	}
	if ms := h.ModelSnapshot("openai", "gpt-6-luna", now); ms.ErrorEWMA != 0 {
		t.Fatalf("gpt-6-luna model health penalized: %+v", ms)
	}
	if ldg != nil {
		warm := router.NewWarmHealthStore(ldg, now)
		if ms := warm.ModelSnapshot("openai", "gpt-6-luna", now); ms.ErrorEWMA != 0 {
			t.Fatalf("replayed warm health penalized: %+v", ms)
		}
	}
}

func TestOpenAIDecisionsNativeRefusalPassThroughAndNoCooling(t *testing.T) {
	const nativeRefusal = `{"model":"gpt-6-luna","answers":[{"name":"a","type":"predicate","probability":0.9},{"name":"x","type":"refusal","reason":"policy"}],"usage":{"input_tokens":14,"output_tokens":2}}`
	var openaiDecHits, openaiChatHits, backupHits atomic.Int32
	rt := siwcRoundTripper(func(r *http.Request) (*http.Response, error) {
		switch {
		case r.URL.Host == "openai.example" && r.URL.Path == "/v1/decisions":
			openaiDecHits.Add(1)
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(nativeRefusal)),
			}, nil
		case r.URL.Host == "openai.example" && r.URL.Path == "/v1/chat/completions":
			openaiChatHits.Add(1)
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"id":"c1","model":"gpt-5","choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":5,"completion_tokens":1}}`)),
			}, nil
		case r.URL.Host == "backup.example":
			backupHits.Add(1)
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"model":"jev-1","answers":{"x":{"type":"noul","noul":0.5}}}`)),
			}, nil
		default:
			t.Fatalf("unexpected upstream call: %s", r.URL.String())
			return nil, nil
		}
	})

	exec, snap, ldg, sink := newDecisionRefusalFixture(t, rt)

	for _, tc := range []struct {
		name  string
		model string
	}{
		{name: "direct openai/gpt-6-luna", model: "openai/gpt-6-luna"},
		{name: "route with backup", model: "decision"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reqBody := `{"model":"` + tc.model + `","input":"hello","questions":[{"type":"predicate","name":"a","instructions":"a?"},{"type":"predicate","name":"x","instructions":"x?"}]}`
			req := httptest.NewRequest(http.MethodPost, "/v1/decisions", strings.NewReader(reqBody))
			var offloadErr shared.OffloadFailure
			req = req.WithContext(shared.WithOffloadFailureObserver(req.Context(), func(reason shared.OffloadFailure) {
				offloadErr = reason
			}))
			rec := httptest.NewRecorder()
			exec.ServeHTTP(rec, req, snap, codec.IngressInfo{
				Protocol:       config.ProtocolOpenAIDecisions,
				Family:         config.FamilyDecision,
				Action:         "decisions",
				RequestedModel: tc.model,
				CleanPath:      "/v1/decisions",
			}, []byte(reqBody))

			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
			}
			if rec.Body.String() != nativeRefusal {
				t.Fatalf("body = %s, want verbatim %s", rec.Body.String(), nativeRefusal)
			}
			if offloadErr != "" {
				t.Fatalf("unexpected offload failure: %q", offloadErr)
			}
			if backupHits.Load() != 0 {
				t.Fatalf("backup hits = %d, want 0 (no retry/failover)", backupHits.Load())
			}
			assertNoOpenAIHealthPenalty(t, exec, ldg)

			// Concurrent/subsequent healthy direct:openai request still succeeds.
			chatBody := `{"model":"openai/gpt-5","messages":[{"role":"user","content":"hi"}]}`
			chatReq := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(chatBody))
			chatRec := httptest.NewRecorder()
			exec.ServeHTTP(chatRec, chatReq, snap, codec.IngressInfo{
				Protocol:       config.ProtocolOpenAIChat,
				Family:         config.FamilyGenerative,
				Action:         "chat",
				RequestedModel: "openai/gpt-5",
				CleanPath:      "/v1/chat/completions",
			}, []byte(chatBody))
			if chatRec.Code != http.StatusOK {
				t.Fatalf("healthy direct:openai chat status = %d, want 200; body=%s", chatRec.Code, chatRec.Body.String())
			}
		})
	}

	if openaiDecHits.Load() != 2 || openaiChatHits.Load() != 2 {
		t.Fatalf("unexpected upstream counts: decisions=%d chat=%d", openaiDecHits.Load(), openaiChatHits.Load())
	}
	for _, r := range sink.List(10) {
		for _, att := range r.Gateway.Attempts {
			if att.ErrorKind == ErrKindUpstreamUnavailable || att.CooldownApplied != "" {
				t.Fatalf("unexpected failure/cooldown in capture attempt: %+v", att)
			}
		}
	}
}

func TestOpenAIDecisionsRefusalUnsupportedTargetsReturnNon5xxAndNoCooling(t *testing.T) {
	const nativeRefusal = `{"model":"gpt-6-luna","answers":[{"name":"x","type":"refusal"}],"usage":{"input_tokens":11,"output_tokens":2}}`
	for _, tc := range []struct {
		name      string
		proto     string
		action    string
		cleanPath string
		body      string
	}{
		{
			name:      "typesafe-jev /v1/systemone",
			proto:     config.ProtocolTypeSafeJev,
			action:    "systemone",
			cleanPath: "/v1/systemone",
			body:      `{"model":"decision","state":"hello","questions":{"x":{"type":"noul","instructions":"x?"}}}`,
		},
		{
			name:      "gemini-decisions /v1beta/decisions",
			proto:     config.ProtocolGeminiDecisions,
			action:    protocol.OperationGeminiDecisions,
			cleanPath: "/v1beta/decisions",
			body:      `{"model":"decision","input":"hello","questions":{"x":{"type":"noul","instructions":"x?"}}}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var openaiHits, backupHits atomic.Int32
			rt := siwcRoundTripper(func(r *http.Request) (*http.Response, error) {
				if r.URL.Host == "openai.example" {
					openaiHits.Add(1)
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": []string{"application/json"}},
						Body:       io.NopCloser(strings.NewReader(nativeRefusal)),
					}, nil
				}
				backupHits.Add(1)
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"model":"jev-1","answers":{"x":{"type":"noul","noul":0.5}}}`)),
				}, nil
			})

			exec, snap, ldg, sink := newDecisionRefusalFixture(t, rt)
			req := httptest.NewRequest(http.MethodPost, tc.cleanPath, strings.NewReader(tc.body))
			var offloadErr shared.OffloadFailure
			req = req.WithContext(shared.WithOffloadFailureObserver(req.Context(), func(reason shared.OffloadFailure) {
				offloadErr = reason
			}))
			rec := httptest.NewRecorder()
			exec.ServeHTTP(rec, req, snap, codec.IngressInfo{
				Protocol:       tc.proto,
				Family:         config.FamilyDecision,
				Action:         tc.action,
				RequestedModel: "decision",
				CleanPath:      tc.cleanPath,
			}, []byte(tc.body))

			if rec.Code != http.StatusUnprocessableEntity {
				t.Fatalf("status = %d, want 422; body=%s", rec.Code, rec.Body.String())
			}
			var errResp struct {
				Error struct {
					Type    string `json:"type"`
					Code    string `json:"code"`
					Message string `json:"message"`
				} `json:"error"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &errResp); err != nil {
				t.Fatalf("invalid error JSON %s: %v", rec.Body.String(), err)
			}
			if errResp.Error.Code != ErrKindDecisionRefusal || errResp.Error.Type != ErrKindDecisionRefusal || !strings.Contains(errResp.Error.Message, `decision question "x" refused`) {
				t.Fatalf("unexpected error payload: %+v", errResp.Error)
			}
			if offloadErr != "" {
				t.Fatalf("unexpected offload failure: %q", offloadErr)
			}
			if openaiHits.Load() != 1 || backupHits.Load() != 0 {
				t.Fatalf("hits openai=%d backup=%d, want 1 and 0", openaiHits.Load(), backupHits.Load())
			}
			assertNoOpenAIHealthPenalty(t, exec, ldg)

			rows := sink.List(5)
			if len(rows) != 1 || rows[0].Status != http.StatusUnprocessableEntity || len(rows[0].Gateway.Attempts) != 1 {
				t.Fatalf("unexpected capture record: %+v", rows)
			}
			att := rows[0].Gateway.Attempts[0]
			if att.ErrorKind != ErrKindDecisionRefusal || att.Status != http.StatusUnprocessableEntity || att.CooldownApplied != "" {
				t.Fatalf("unexpected attempt record: %+v", att)
			}
		})
	}
}

func TestExecuteDecisionRefusalDoesNotRetryOrCoolPlan(t *testing.T) {
	var openaiHits, backupHits atomic.Int32
	rt := siwcRoundTripper(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "openai.example" {
			openaiHits.Add(1)
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"model":"gpt-6-luna","answers":[{"name":"x","type":"refusal"}]}`)),
			}, nil
		}
		backupHits.Add(1)
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"model":"jev-1","answers":{"x":{"type":"noul","noul":0.5}}}`)),
		}, nil
	})

	exec, snap, ldg, sink := newDecisionRefusalFixture(t, rt)
	_, err := exec.ExecuteDecision(context.Background(), snap, "decision", &ir.DecisionRequest{
		Model:     "decision",
		State:     "hello",
		Questions: map[string]ir.DecisionQuestion{"x": {Type: ir.DecisionKindNoul, Instructions: "x?"}},
	})
	var refusalErr *ir.DecisionRefusalError
	if !errors.As(err, &refusalErr) {
		t.Fatalf("got err %v, want *ir.DecisionRefusalError", err)
	}
	if openaiHits.Load() != 1 || backupHits.Load() != 0 {
		t.Fatalf("hits openai=%d backup=%d, want 1 and 0", openaiHits.Load(), backupHits.Load())
	}
	assertNoOpenAIHealthPenalty(t, exec, ldg)

	rows := sink.List(5)
	if len(rows) != 1 || rows[0].Status != http.StatusUnprocessableEntity || len(rows[0].Gateway.Attempts) != 1 || rows[0].Gateway.Attempts[0].ErrorKind != ErrKindDecisionRefusal {
		t.Fatalf("unexpected capture record: %+v", rows)
	}
}

func TestExecuteDecisionCooldownErrorSemantics(t *testing.T) {
	for _, tc := range []struct {
		name        string
		reason      string
		preDispatch bool
		wantStatus  int
		wantKind    string
	}{
		{"select transient is 503", "transport error", false, http.StatusServiceUnavailable, ErrKindUpstreamUnavailable},
		{"select rate limit is 429", "rate limited (429)", false, http.StatusTooManyRequests, ErrKindRateLimit},
		{"pre-dispatch transient is 503", "transport error", true, http.StatusServiceUnavailable, ErrKindUpstreamUnavailable},
		{"pre-dispatch rate limit is 429", "rate limited (429)", true, http.StatusTooManyRequests, ErrKindRateLimit},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var hits atomic.Int32
			exec, snap, ldg, sink := newDecisionRefusalFixture(t, siwcRoundTripper(func(r *http.Request) (*http.Response, error) {
				hits.Add(1)
				return nil, errors.New("unexpected upstream call")
			}))
			realNow := time.Now().UTC()
			if tc.preDispatch {
				// Router sees the cooldown as expired, then the executor enters
				// dispatch with a real-time active cooldown and zero attempts.
				exec.Router.Now = func() time.Time { return realNow.Add(2 * time.Minute) }
			}
			for _, planID := range []string{"openai", "backup"} {
				exec.Router.Health.EnterPlanCooldown(planID, "plan", tc.reason, 45*time.Second, realNow)
			}
			started := time.Now().Add(-time.Second)
			_, err := exec.ExecuteDecision(context.Background(), snap, "decision", &ir.DecisionRequest{
				Model: "decision",
				State: "hello",
				Questions: map[string]ir.DecisionQuestion{
					"x": {Type: ir.DecisionKindNoul, Instructions: "x?"},
				},
			})
			if err == nil {
				t.Fatal("expected cooldown error")
			}
			if tc.wantStatus == http.StatusServiceUnavailable {
				var upstreamErr *router.UpstreamUnavailableError
				if !errors.As(err, &upstreamErr) || !errors.Is(err, router.ErrUpstreamTargetsUnavailable) {
					t.Fatalf("err = %v, want *router.UpstreamUnavailableError", err)
				}
			} else {
				var rateErr *router.RateLimitError
				if !errors.As(err, &rateErr) || !errors.Is(err, router.ErrRateLimited) {
					t.Fatalf("err = %v, want *router.RateLimitError", err)
				}
			}
			if hits.Load() != 0 {
				t.Fatalf("upstream hits = %d, want 0", hits.Load())
			}
			entries, err := ldg.RecentAttempts(context.Background(), started, time.Now().Add(time.Second), 10)
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != 1 || entries[0].Status != tc.wantStatus || entries[0].ErrorKind != tc.wantKind {
				t.Fatalf("ledger entries = %+v, want status=%d kind=%q (not 502 gateway_routing_error)", entries, tc.wantStatus, tc.wantKind)
			}
			if tc.preDispatch {
				rows := sink.List(5)
				if len(rows) != 1 || rows[0].Status != tc.wantStatus {
					t.Fatalf("capture rows = %+v, want status=%d", rows, tc.wantStatus)
				}
			}
		})
	}
}

func TestGenuineUpstreamUnavailableRemainsIntact(t *testing.T) {
	// Guard 1: Transport "connection refused" must still classify as upstream_unavailable with plan cooldown.
	fc := ClassifyHTTPFailure(0, []byte("dial tcp 127.0.0.1:443: connection refused"), nil, "openai", nil)
	if fc.Kind != ErrKindUpstreamUnavailable || !fc.Retryable || fc.CooldownScope != "plan" {
		t.Fatalf("connection refused classification = %+v", fc)
	}

	// Guard 2: Genuine 500 on openai/gpt-6-luna still cools plan, reports upstream_unavailable, and blocks subsequent direct:openai calls.
	rt := siwcRoundTripper(func(r *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusInternalServerError,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"error":"upstream overloaded"}`)),
		}, nil
	})
	exec, snap, _, _ := newDecisionRefusalFixture(t, rt)

	decBody := `{"model":"openai/gpt-6-luna","input":"hello","questions":[{"type":"predicate","name":"x","instructions":"x?"}]}`
	req := httptest.NewRequest(http.MethodPost, "/v1/decisions", strings.NewReader(decBody))
	var offloadErr shared.OffloadFailure
	req = req.WithContext(shared.WithOffloadFailureObserver(req.Context(), func(reason shared.OffloadFailure) {
		offloadErr = reason
	}))
	rec := httptest.NewRecorder()
	exec.ServeHTTP(rec, req, snap, codec.IngressInfo{
		Protocol:       config.ProtocolOpenAIDecisions,
		Family:         config.FamilyDecision,
		Action:         "decisions",
		RequestedModel: "openai/gpt-6-luna",
		CleanPath:      "/v1/decisions",
	}, []byte(decBody))

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	if offloadErr != shared.OffloadUpstreamUnavailable {
		t.Fatalf("offload failure = %q, want %q", offloadErr, shared.OffloadUpstreamUnavailable)
	}
	if cooling, _, _ := exec.health().IsPlanCooling("openai", time.Now().UTC()); !cooling {
		t.Fatal("expected openai plan cooling on genuine 500 upstream failure")
	}

	chatBody := `{"model":"openai/gpt-5","messages":[{"role":"user","content":"hi"}]}`
	chatReq := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(chatBody))
	chatRec := httptest.NewRecorder()
	exec.ServeHTTP(chatRec, chatReq, snap, codec.IngressInfo{
		Protocol:       config.ProtocolOpenAIChat,
		Family:         config.FamilyGenerative,
		Action:         "chat",
		RequestedModel: "openai/gpt-5",
		CleanPath:      "/v1/chat/completions",
	}, []byte(chatBody))
	if chatRec.Code != http.StatusServiceUnavailable {
		t.Fatalf("cooled direct:openai status = %d, want 503", chatRec.Code)
	}
}

func TestNativeDecisionResponseSkipsGenerationOutputValidation(t *testing.T) {
	const result = `{"model":"gpt-6-luna","answers":[{"name":"x","type":"predicate","probability":0.9}]}`
	exec, snap, _, _ := newDecisionRefusalFixture(t, siwcRoundTripper(func(r *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"application/json"}},
			Body:       io.NopCloser(strings.NewReader(result)),
		}, nil
	}))
	const body = `{"model":"openai/gpt-6-luna","input":"hello","questions":[{"type":"predicate","name":"x","instructions":"x?"}]}`
	req := httptest.NewRequest(http.MethodPost, "/v1/decisions", strings.NewReader(body))
	rec := httptest.NewRecorder()
	exec.ServeHTTP(rec, req, snap, codec.IngressInfo{
		Protocol:       config.ProtocolOpenAIDecisions,
		Family:         config.FamilyDecision,
		Action:         "decisions",
		RequestedModel: "openai/gpt-6-luna",
		CleanPath:      "/v1/decisions",
	}, []byte(body))
	if rec.Code != http.StatusOK || rec.Body.String() != result {
		t.Fatalf("status=%d body=%q", rec.Code, rec.Body.String())
	}
	if cooling, _, _ := exec.health().IsPlanCooling("openai", time.Now()); cooling {
		t.Fatal("valid decision cooled upstream")
	}
}
