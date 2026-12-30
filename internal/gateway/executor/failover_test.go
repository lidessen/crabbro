package executor

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lidessen/crabbro/internal/gateway/codec"
	"github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/gateway/ir"
	"github.com/lidessen/crabbro/internal/gateway/ledger"
	"github.com/lidessen/crabbro/internal/gateway/router"
	"github.com/lidessen/crabbro/internal/secret"
	"github.com/lidessen/crabbro/internal/shared"
)

type testUpstream struct {
	server *httptest.Server
	hits   atomic.Int32
	body   atomic.Value // string
}

func newTestUpstream(t *testing.T, handler http.HandlerFunc) *testUpstream {
	t.Helper()
	up := &testUpstream{}
	up.body.Store("")
	up.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		up.hits.Add(1)
		raw, _ := io.ReadAll(r.Body)
		up.body.Store(string(raw))
		handler(w, r)
	}))
	t.Cleanup(up.server.Close)
	return up
}

func newExecutorFixture(t *testing.T, upstreams ...*testUpstream) (*Executor, *config.Snapshot) {
	t.Helper()
	sec := secret.New(t.TempDir())
	plans := map[string]*config.Plan{}
	targets := make([]config.Target, 0, len(upstreams))
	for i, up := range upstreams {
		id := fmt.Sprintf("plan-%d", i)
		model := fmt.Sprintf("claude-%d", i)
		if err := sec.Set(id, "test-key"); err != nil {
			t.Fatal(err)
		}
		plans[id] = &config.Plan{
			ID:         id,
			Credential: id,
			Endpoints: map[string]*config.EndpointSpec{
				config.ProtocolAnthropic: {BaseURL: up.server.URL},
			},
			Models: map[string]*config.ModelSpec{
				model: {Tier: config.TierStrong, ContextWindow: 200000, Capabilities: config.Capabilities{Tools: true, Thinking: true}},
			},
		}
		targets = append(targets, config.Target{Plan: id, Model: model, Priority: i + 1})
	}
	route := &config.Route{
		ID:      "coding",
		Family:  config.FamilyGenerative,
		Match:   config.RouteMatch{Protocols: []string{config.ProtocolAnthropic}, Models: []string{"coding-main"}},
		Policy:  config.RoutePolicy{Preset: config.PresetStrictFailover, MaxAttempts: len(targets)},
		Targets: targets,
	}
	snap := &config.Snapshot{
		Generation: 1,
		Plans:      plans,
		AllPlans:   plans,
		Routes:     []*config.Route{route},
		AllRoutes:  []*config.Route{route},
	}
	rtr := router.New(sec, router.NewSessionCacheStore(16), router.NewHealthStore(), nil)
	exec := New(rtr, sec, nil, nil)
	exec.Bridge = codec.NewBridge()
	return exec, snap
}

func serveAnthropic(t *testing.T, exec *Executor, snap *config.Snapshot, body string) *httptest.ResponseRecorder {
	return serveAnthropicAs(t, exec, snap, "coding-main", body)
}

func serveAnthropicAs(t *testing.T, exec *Executor, snap *config.Snapshot, model, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	exec.ServeHTTP(rec, req, snap, codec.IngressInfo{
		Protocol:       config.ProtocolAnthropic,
		Family:         config.FamilyGenerative,
		Action:         "messages",
		RequestedModel: model,
	}, []byte(body))
	return rec
}

const anthropicOK = `{"id":"msg_1","type":"message","role":"assistant","model":"claude","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":3,"output_tokens":1}}`

func newResponsesExecutorFixture(t *testing.T, upstreams ...*testUpstream) (*Executor, *config.Snapshot) {
	t.Helper()
	exec, snap := newExecutorFixture(t, upstreams...)
	for _, plan := range snap.Plans {
		plan.Endpoints = map[string]*config.EndpointSpec{
			config.ProtocolOpenAIResponses: plan.Endpoints[config.ProtocolAnthropic],
		}
	}
	route := snap.Routes[0]
	route.Match = config.RouteMatch{Protocols: []string{config.ProtocolOpenAIResponses}, Models: []string{"coding-main"}}
	return exec, snap
}

func serveResponses(t *testing.T, exec *Executor, snap *config.Snapshot, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	exec.ServeHTTP(rec, req, snap, codec.IngressInfo{
		Protocol:       config.ProtocolOpenAIResponses,
		Family:         config.FamilyGenerative,
		Action:         "responses",
		RequestedModel: "coding-main",
	}, []byte(body))
	return rec
}

func TestAnthropicReviewReminderOnCompatibleEndpoint(t *testing.T) {
	up := &testUpstream{server: &httptest.Server{URL: "https://review.example"}}
	exec, snap := newExecutorFixture(t, up)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			System   string
			Messages []struct {
				Role    string
				ClearAt string `json:"clear_at"`
				Content json.RawMessage
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if r.URL.Hostname() == "api.anthropic.com" {
			if len(request.Messages) != 6 || request.Messages[1].Role != "system" ||
				request.Messages[2].ClearAt != "next_user_message" {
				t.Errorf("unexpected native review conversation: %+v", request)
			}
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, anthropicOK)
			return
		}
		for i, message := range request.Messages {
			if message.Role != "user" && message.Role != "assistant" {
				w.WriteHeader(http.StatusBadRequest)
				fmt.Fprintf(w, `{"error":{"type":"invalid_request_error","message":"Invalid discriminator value. Expected user | assistant at messages.%d.role"}}`, i)
				return
			}
		}
		if len(request.Messages) != 5 || request.System != "Review instructions" {
			t.Errorf("unexpected review conversation: %+v", request)
		} else if reminder := request.Messages[4]; request.Messages[1].Role != "user" ||
			request.Messages[1].ClearAt != "" || string(request.Messages[1].Content) != `"Focus on correctness"` ||
			reminder.Role != "user" || reminder.ClearAt != "" ||
			!strings.Contains(string(reminder.Content), "Check for regressions") {
			t.Errorf("unexpected current reminder: %+v", reminder)
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, anthropicOK)
	})
	exec.roundTrip = func(r *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w.Result(), nil
	}
	const body = `{
		"model":"coding-main","max_tokens":64,"system":"Review instructions",
		"messages":[
			{"role":"user","content":"Review the patch"},
			{"role":"system","clear_at":"never","content":"Focus on correctness"},
			{"role":"system","clear_at":"next_user_message","content":"Expired reminder"},
			{"role":"assistant","content":"I reviewed the patch"},
			{"role":"user","content":"Review the latest changes"},
			{"role":"system","clear_at":"next_user_message","content":[{"type":"text","text":"Check for regressions"}]}
		]
	}`
	for _, baseURL := range []string{"https://review.example", "https://api.anthropic.com"} {
		t.Run(baseURL, func(t *testing.T) {
			snap.Plans["plan-0"].Endpoints[config.ProtocolAnthropic].BaseURL = baseURL
			rec := serveAnthropic(t, exec, snap, body)
			if rec.Code != http.StatusOK {
				t.Fatalf("review returned %d: %s", rec.Code, rec.Body)
			}
		})
	}
}

func TestFailoverLedgerSeparatesRetriesAndMissingTTFT(t *testing.T) {
	first := newTestUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(15 * time.Millisecond)
		w.WriteHeader(http.StatusInternalServerError)
		fmt.Fprint(w, `{"error":{"type":"server_error"}}`)
	})
	second := newTestUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(25 * time.Millisecond)
		fmt.Fprint(w, anthropicOK)
	})
	exec, snap := newExecutorFixture(t, first, second)
	st, err := ledger.Open(filepath.Join(t.TempDir(), "usage.db"), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	exec.Ledger = st
	started := time.Now().Add(-time.Second)
	rec := serveAnthropic(t, exec, snap, `{"model":"coding-main","messages":[]}`)
	if rec.Code != http.StatusOK || first.hits.Load() != 1 || second.hits.Load() != 1 {
		t.Fatalf("status=%d first=%d second=%d", rec.Code, first.hits.Load(), second.hits.Load())
	}
	got, err := st.Aggregate("test", started, time.Now().Add(time.Second), "")
	if err != nil {
		t.Fatal(err)
	}
	if got.Totals.Requests != 1 || got.Totals.Retries != 1 || got.Totals.Errors != 1 {
		t.Fatalf("totals = %+v", got.Totals)
	}
	for _, b := range got.Buckets {
		switch b.Plan {
		case "plan-0":
			if b.Requests != 1 || b.Retries != 0 || b.AvgTTFTMs != 0 {
				t.Fatalf("failed bucket = %+v", b)
			}
		case "plan-1":
			if b.Requests != 0 || b.Retries != 1 || b.AvgTTFTMs <= 0 || got.Totals.AvgTTFTMs != b.AvgTTFTMs {
				t.Fatalf("retry bucket = %+v, totals = %+v", b, got.Totals)
			}
		default:
			t.Fatalf("unexpected bucket = %+v", b)
		}
	}
}

// Same-protocol failover across providers must not forward a signature minted
// by the first provider to the fallback provider.
func TestExecutorSameProtocolFailoverStripsForeignThinkingSignature(t *testing.T) {
	first := newTestUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		fmt.Fprint(w, `{"error":{"type":"server_error"}}`)
	})
	second := newTestUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, anthropicOK)
	})
	exec, snap := newExecutorFixture(t, first, second)
	cands := []router.Candidate{
		{Plan: snap.Plans["plan-0"], Target: config.Target{Plan: "plan-0", Model: "claude-0"}, EndpointProto: config.ProtocolAnthropic, Endpoint: snap.Plans["plan-0"].Endpoints[config.ProtocolAnthropic], ModelSpec: snap.Plans["plan-0"].Models["claude-0"]},
		{Plan: snap.Plans["plan-1"], Target: config.Target{Plan: "plan-1", Model: "claude-1"}, EndpointProto: config.ProtocolAnthropic, Endpoint: snap.Plans["plan-1"].Endpoints[config.ProtocolAnthropic], ModelSpec: snap.Plans["plan-1"].Models["claude-1"]},
	}
	exec.Signatures.Record("sig-origin-a", codec.CandidateSignatureOrigin(cands[0]))

	body := `{"model":"coding-main","max_tokens":1024,"messages":[
		{"role":"user","content":"start"},
		{"role":"assistant","content":[{"type":"thinking","thinking":"from a","signature":"sig-origin-a"},{"type":"text","text":"working"}]},
		{"role":"user","content":"continue"}
	]}`
	rec := serveAnthropic(t, exec, snap, body)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if first.hits.Load() != 1 || second.hits.Load() != 1 {
		t.Fatalf("hits first=%d second=%d", first.hits.Load(), second.hits.Load())
	}
	if !strings.Contains(first.body.Load().(string), "sig-origin-a") {
		t.Fatalf("matching signature should survive to its origin upstream: %s", first.body.Load())
	}
	if strings.Contains(second.body.Load().(string), "sig-origin-a") || strings.Contains(second.body.Load().(string), "from a") {
		t.Fatalf("foreign signature leaked to the fallback provider: %s", second.body.Load())
	}
}

// A signature minted in one gateway response is recognized on the next client
// turn; history signed before the process started (unknown provenance) is not.
func TestExecutorRecordsResponseSignatureProvenance(t *testing.T) {
	var turn atomic.Int32
	up := newTestUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if turn.Add(1) == 1 {
			fmt.Fprint(w, `{"id":"m1","model":"claude-0","content":[{"type":"thinking","thinking":"step","signature":"sig-minted"},{"type":"text","text":"answer"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`)
			return
		}
		fmt.Fprint(w, anthropicOK)
	})
	exec, snap := newExecutorFixture(t, up)
	exec.ServeHTTP(httptest.NewRecorder(), func() *http.Request {
		r := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"coding-main","messages":[{"role":"user","content":"one"}]}`))
		return r
	}(), snap, codec.IngressInfo{Protocol: config.ProtocolAnthropic, Family: config.FamilyGenerative, Action: "messages", RequestedModel: "coding-main"}, []byte(`{"model":"coding-main","messages":[{"role":"user","content":"one"}]}`))
	body := `{"model":"coding-main","messages":[
		{"role":"user","content":"one"},
		{"role":"assistant","content":[{"type":"thinking","thinking":"step","signature":"sig-minted"}]},
		{"role":"user","content":"two"}
	]}`
	rec := serveAnthropic(t, exec, snap, body)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(up.body.Load().(string), "sig-minted") {
		t.Fatalf("signature minted by the gateway was not recognized: %s", up.body.Load())
	}
}

// Cross-protocol failover must never serialize Anthropic signatures or
// redacted blobs into an OpenAI/Gemini tool loop, and the converted assistant
// turn must keep its tool_calls/content pairing.
func TestExecutorCrossProtocolFailoverDropsThinkingSignatures(t *testing.T) {
	first := newTestUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		fmt.Fprint(w, `{"error":{"type":"server_error"}}`)
	})
	second := newTestUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"candidates":[{"finishReason":"STOP","content":{"role":"model","parts":[{"text":"bridged"}]}}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":2}}`)
	})
	sec := secret.New(t.TempDir())
	for _, id := range []string{"oa-plan", "gem-plan"} {
		if err := sec.Set(id, "test-key"); err != nil {
			t.Fatal(err)
		}
	}
	oaPlan := &config.Plan{
		ID: "oa-plan", Credential: "oa-plan",
		Endpoints: map[string]*config.EndpointSpec{config.ProtocolOpenAIChat: {BaseURL: first.server.URL}},
		Models:    map[string]*config.ModelSpec{"gpt-5": {Tier: config.TierStrong, Capabilities: config.Capabilities{Tools: true, Thinking: true}}},
	}
	gemPlan := &config.Plan{
		ID: "gem-plan", Credential: "gem-plan",
		Endpoints: map[string]*config.EndpointSpec{config.ProtocolGemini: {BaseURL: second.server.URL}},
		Models:    map[string]*config.ModelSpec{"gemini-pro": {Tier: config.TierStrong, Capabilities: config.Capabilities{Tools: true, Thinking: true}}},
	}
	route := &config.Route{
		ID: "coding", Family: config.FamilyGenerative,
		Match:  config.RouteMatch{Protocols: []string{config.ProtocolAnthropic}, Models: []string{"coding-main"}},
		Policy: config.RoutePolicy{Preset: config.PresetStrictFailover, AllowCrossProtocol: boolPtr(true), PreferNativeProtocol: boolPtr(false), MaxAttempts: 2},
		Targets: []config.Target{
			{Plan: "oa-plan", Model: "gpt-5", EndpointProtocol: config.ProtocolOpenAIChat, Priority: 1},
			{Plan: "gem-plan", Model: "gemini-pro", EndpointProtocol: config.ProtocolGemini, Priority: 2},
		},
	}
	snap := &config.Snapshot{
		Generation: 1,
		Plans:      map[string]*config.Plan{"oa-plan": oaPlan, "gem-plan": gemPlan},
		AllPlans:   map[string]*config.Plan{"oa-plan": oaPlan, "gem-plan": gemPlan},
		Routes:     []*config.Route{route},
		AllRoutes:  []*config.Route{route},
	}
	rtr := router.New(sec, router.NewSessionCacheStore(16), router.NewHealthStore(), nil)
	exec := New(rtr, sec, nil, nil)
	exec.Bridge = codec.NewBridge()

	body := `{
		"model":"coding-main",
		"max_tokens":1024,
		"tools":[{"name":"read_file","input_schema":{"type":"object","properties":{"path":{"type":"string"}}}}],
		"messages":[
			{"role":"user","content":"read"},
			{"role":"assistant","content":[
				{"type":"thinking","thinking":"private plan","signature":"sig-foreign"},
				{"type":"redacted_thinking","data":"encrypted-blob"},
				{"type":"text","text":"calling"},
				{"type":"tool_use","id":"call_1","name":"read_file","input":{"path":"go.mod"}}
			]},
			{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_1","content":"module crabbro"}]}
		]
	}`
	rec := serveAnthropic(t, exec, snap, body)
	if rec.Code != http.StatusOK || first.hits.Load() != 1 || second.hits.Load() != 1 {
		t.Fatalf("cross-protocol failover status=%d first=%d second=%d body=%s", rec.Code, first.hits.Load(), second.hits.Load(), rec.Body.String())
	}
	for _, leaked := range []string{"sig-foreign", "private plan", "encrypted-blob", "redacted_thinking"} {
		if strings.Contains(first.body.Load().(string), leaked) || strings.Contains(second.body.Load().(string), leaked) {
			t.Fatalf("cross-protocol failover leaked %q: first=%s second=%s", leaked, first.body.Load(), second.body.Load())
		}
	}
	firstBody := first.body.Load().(string)
	if !strings.Contains(firstBody, `"tool_calls"`) || !strings.Contains(firstBody, `"tool_call_id":"call_1"`) {
		t.Fatalf("converted tool pairing missing: %s", firstBody)
	}
}

func boolPtr(v bool) *bool { return &v }

// Direct <plan>/<model> addressing is strict unless the plan opts into an
// explicit fallback route.
func TestExecutorDirectFallbackPolicy(t *testing.T) {
	body := `{"model":"plan-0/claude-0","max_tokens":1024,"messages":[{"role":"user","content":"hi"}]}`
	newFixture := func(t *testing.T) (*Executor, *config.Snapshot, *testUpstream, *testUpstream) {
		first := newTestUpstream(t, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			fmt.Fprint(w, `{"error":{"type":"server_error"}}`)
		})
		second := newTestUpstream(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, anthropicOK)
		})
		exec, snap := newExecutorFixture(t, first, second)
		return exec, snap, first, second
	}

	t.Run("default remains single-target", func(t *testing.T) {
		exec, snap, first, second := newFixture(t)
		rec := serveAnthropicAs(t, exec, snap, "plan-0/claude-0", body)
		if first.hits.Load() != 1 || second.hits.Load() != 0 || rec.Code != http.StatusInternalServerError {
			t.Fatalf("default direct must not fall back: first=%d second=%d status=%d", first.hits.Load(), second.hits.Load(), rec.Code)
		}
	})

	t.Run("opt-in fallback route", func(t *testing.T) {
		exec, snap, first, second := newFixture(t)
		snap.Plans["plan-0"].Direct = &config.DirectSpec{FallbackRoute: "coding"}
		rec := serveAnthropicAs(t, exec, snap, "plan-0/claude-0", body)
		if first.hits.Load() != 1 || second.hits.Load() != 1 || rec.Code != http.StatusOK {
			t.Fatalf("opt-in direct fallback: first=%d second=%d status=%d body=%s", first.hits.Load(), second.hits.Load(), rec.Code, rec.Body.String())
		}
	})
}

func TestExecutorRetryBoundaries400Versus429(t *testing.T) {
	t.Run("malformed JSON stops before fallback", func(t *testing.T) {
		first := newTestUpstream(t, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"error":{"type":"invalid_request_error","message":"invalid JSON"}}`)
		})
		second := newTestUpstream(t, func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, anthropicOK)
		})
		exec, snap := newExecutorFixture(t, first, second)
		rec := serveAnthropic(t, exec, snap, `{"model":"coding-main","messages":[{"role":"user","content":"hi"}]}`)
		if rec.Code != http.StatusBadRequest || first.hits.Load() != 1 || second.hits.Load() != 0 {
			t.Fatalf("rec=%d first=%d second=%d body=%s", rec.Code, first.hits.Load(), second.hits.Load(), rec.Body.String())
		}
	})

	t.Run("429 reaches fallback", func(t *testing.T) {
		first := newTestUpstream(t, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusTooManyRequests)
			fmt.Fprint(w, `{"error":{"type":"rate_limit_error"}}`)
		})
		second := newTestUpstream(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, anthropicOK)
		})
		exec, snap := newExecutorFixture(t, first, second)
		rec := serveAnthropic(t, exec, snap, `{"model":"coding-main","messages":[{"role":"user","content":"hi"}]}`)
		if rec.Code != http.StatusOK || first.hits.Load() != 1 || second.hits.Load() != 1 {
			t.Fatalf("rec=%d first=%d second=%d body=%s", rec.Code, first.hits.Load(), second.hits.Load(), rec.Body.String())
		}
	})
}

func TestExecutorSSEPreCommitFailoverAndPostCommitNoRetry(t *testing.T) {
	t.Run("pre-commit error fails over", func(t *testing.T) {
		first := newTestUpstream(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			io.WriteString(w, "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"rate_limit_error\",\"message\":\"slow down\"}}\n\n")
		})
		second := newTestUpstream(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			io.WriteString(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"recovered\"}}\n\n")
			io.WriteString(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
		})
		exec, snap := newExecutorFixture(t, first, second)
		rec := serveAnthropic(t, exec, snap, `{"model":"coding-main","stream":true,"messages":[{"role":"user","content":"hi"}]}`)
		if rec.Code != http.StatusOK || first.hits.Load() != 1 || second.hits.Load() != 1 {
			t.Fatalf("rec=%d first=%d second=%d body=%s", rec.Code, first.hits.Load(), second.hits.Load(), rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), "recovered") {
			t.Fatalf("fallback stream missing: %s", rec.Body.String())
		}
	})

	t.Run("post-commit truncation never retries", func(t *testing.T) {
		first := newTestUpstream(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.Header().Set("Content-Length", "4096")
			w.WriteHeader(http.StatusOK)
			io.WriteString(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"partial\"}}\n\n")
			// Returning with fewer bytes than Content-Length makes the client
			// observe a read error after the response is committed.
		})
		second := newTestUpstream(t, func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, anthropicOK)
		})
		exec, snap := newExecutorFixture(t, first, second)
		rec := serveAnthropic(t, exec, snap, `{"model":"coding-main","stream":true,"messages":[{"role":"user","content":"hi"}]}`)
		if first.hits.Load() != 1 || second.hits.Load() != 0 {
			t.Fatalf("post-commit failover must not run: first=%d second=%d", first.hits.Load(), second.hits.Load())
		}
		if !strings.Contains(rec.Body.String(), "partial") || !strings.Contains(rec.Body.String(), "event: error") {
			t.Fatalf("expected committed partial stream plus mid-stream error: %s", rec.Body.String())
		}
	})
}

func TestRouteRateLimitFailsOverToAnotherLogin(t *testing.T) {
	first := &testUpstream{server: &httptest.Server{URL: "https://first.example"}}
	second := &testUpstream{server: &httptest.Server{URL: "https://second.example"}}
	exec, snap := newExecutorFixture(t, first, second)
	var calls []string
	exec.roundTrip = func(req *http.Request) (*http.Response, error) {
		calls = append(calls, req.URL.Host)
		rec := httptest.NewRecorder()
		switch req.URL.Host {
		case "first.example":
			if req.Header.Get("x-api-key") != "fixture-first" {
				t.Error("first target received the wrong login")
			}
			rec.WriteHeader(http.StatusTooManyRequests)
		case "second.example":
			if req.Header.Get("x-api-key") != "fixture-second" {
				t.Error("second target received the wrong login")
			}
			rec.Header().Set("Content-Type", "application/json")
			_, _ = rec.WriteString(anthropicOK)
		default:
			t.Errorf("unexpected upstream host %s", req.URL.Host)
			rec.WriteHeader(http.StatusInternalServerError)
		}
		return rec.Result(), nil
	}
	if err := exec.Secrets.Set("plan-0", "fixture-first"); err != nil {
		t.Fatal(err)
	}
	if err := exec.Secrets.Set("plan-1", "fixture-second"); err != nil {
		t.Fatal(err)
	}
	rec := serveAnthropic(t, exec, snap, `{"model":"coding-main","messages":[{"role":"user","content":"hi"}],"max_tokens":10}`)
	if rec.Code != http.StatusOK || !slices.Equal(calls, []string{"first.example", "second.example"}) {
		t.Fatalf("status=%d upstreams=%v", rec.Code, calls)
	}
	now := time.Now()
	if !exec.Router.Health.IsKeyModelCooling("plan-0", "plan-0", "claude-0", now) ||
		exec.Router.Health.IsKeyModelCooling("plan-1", "plan-1", "claude-1", now) {
		t.Fatal("model cooldown did not stay with the failing login")
	}
}

func TestUniqueCandidatesPreservesModelAndProtocol(t *testing.T) {
	p := &config.Plan{ID: "p", Credential: "key"}
	candidates := []router.Candidate{
		{Plan: p, Target: config.Target{Model: "a"}, EndpointProto: "one"},
		{Plan: p, Target: config.Target{Model: "b"}, EndpointProto: "one"},
		{Plan: p, Target: config.Target{Model: "a"}, EndpointProto: "two"},
		{Plan: p, Target: config.Target{Model: "a"}, EndpointProto: "one"},
	}
	if got := uniqueCandidates(candidates); len(got) != 3 {
		t.Fatalf("candidates: %+v", got)
	}
}

func TestSamePlanModelFailover(t *testing.T) {
	var upCalls atomic.Int32
	up := newTestUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		if upCalls.Add(1) == 1 {
			http.Error(w, "model not found", 404)
			return
		}
		fmt.Fprint(w, anthropicOK)
	})
	exec, snap := newExecutorFixture(t, up)
	p := snap.Plans["plan-0"]
	p.Models["claude-1"] = p.Models["claude-0"]
	snap.Routes[0].Targets = append(snap.Routes[0].Targets, config.Target{Plan: p.ID, Model: "claude-1", Priority: 2})
	snap.Routes[0].Policy.MaxAttempts = 2
	rec := serveAnthropic(t, exec, snap, `{"model":"coding-main","messages":[{"role":"user","content":"hi"}],"max_tokens":10}`)
	if rec.Code != 200 || up.hits.Load() != 2 {
		t.Fatalf("status=%d hits=%d body=%s", rec.Code, up.hits.Load(), rec.Body.String())
	}
}

func TestDecisionCoolingDoesNotConsumeAttempt(t *testing.T) {
	first := &testUpstream{server: &httptest.Server{URL: "https://first.example"}}
	second := &testUpstream{server: &httptest.Server{URL: "https://second.example"}}
	exec, snap := newExecutorFixture(t, first, second)
	var calls []string
	transport := &http.Transport{}
	transport.RegisterProtocol("https", siwcRoundTripper(func(req *http.Request) (*http.Response, error) {
		calls = append(calls, req.URL.Host)
		rec := httptest.NewRecorder()
		if req.URL.Host == "first.example" {
			rec.WriteHeader(http.StatusPaymentRequired)
		} else {
			fmt.Fprint(rec, `{"model":"ok","answers":{"ok":{"type":"noul","noul":0.8}}}`)
		}
		return rec.Result(), nil
	}))
	exec.Transports.transports[""] = transport
	for _, p := range snap.Plans {
		p.Endpoints = map[string]*config.EndpointSpec{config.ProtocolTypeSafeJev: p.Endpoints[config.ProtocolAnthropic]}
		for _, model := range p.Models {
			model.Capabilities.StructuredOutput = true
		}
	}
	rt := snap.Routes[0]
	rt.ID = "decision"
	rt.Family = config.FamilyDecision
	rt.Match.Protocols = []string{config.ProtocolTypeSafeJev}
	rt.Match.Models = nil
	firstPlan := snap.Plans["plan-0"]
	firstPlan.Models["alternate"] = firstPlan.Models["claude-0"]
	rt.Targets[1].Priority = 3
	rt.Targets = append(rt.Targets, config.Target{Plan: firstPlan.ID, Model: "alternate", Priority: 2})
	rt.Policy.MaxAttempts = 2
	result, err := exec.ExecuteDecision(context.Background(), snap, "decision", &ir.DecisionRequest{State: "hello", Questions: map[string]ir.DecisionQuestion{"ok": {Type: "noul"}}})
	if err != nil || result == nil || !slices.Equal(calls, []string{"first.example", "second.example"}) {
		t.Fatalf("result=%+v error=%v upstreams=%v", result, err, calls)
	}
}

func TestStreamGenerationSpeedExcludesWaitAndRetry(t *testing.T) {
	first := newTestUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(100 * time.Millisecond)
		w.WriteHeader(http.StatusInternalServerError)
	})
	second := newTestUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		time.Sleep(160 * time.Millisecond)
		fmt.Fprint(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg\",\"model\":\"test\"}}\n\n")
		fmt.Fprint(w, "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n")
		w.(http.Flusher).Flush()
		time.Sleep(200 * time.Millisecond)
		fmt.Fprint(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"ok\"}}\n\n")
		w.(http.Flusher).Flush()
		time.Sleep(300 * time.Millisecond)
		fmt.Fprint(w, "event: message_delta\ndata: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":100}}\n\n")
	})
	exec, snap := newExecutorFixture(t, first, second)
	st, err := ledger.Open(filepath.Join(t.TempDir(), "usage.db"), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	exec.Ledger = st
	start := time.Now().Add(-time.Second)
	rec := serveAnthropic(t, exec, snap, `{"model":"coding-main","stream":true,"messages":[]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	got, err := st.Aggregate("test", start, time.Now().Add(time.Second), "")
	if err != nil {
		t.Fatal(err)
	}
	if got.Totals.OutputTokens != 100 || got.Totals.Retries != 1 || got.Totals.AvgTTFTMs < 330 {
		t.Fatalf("totals = %+v", got.Totals)
	}
	// Health receives the same completed attempt as the ledger.
	health := exec.health()
	at := time.Now()
	success := health.ModelSnapshot("plan-1", "claude-1", at)
	failure := health.ModelSnapshot("plan-0", "claude-0", at)
	if success.TTFTEWMA < 330 || success.OutputTokPerSecEWMA < 0.95*got.Totals.AvgTokensPerSec || success.OutputTokPerSecEWMA > 1.05*got.Totals.AvgTokensPerSec || success.ErrorEWMA != 0 {
		t.Fatalf("stream health = %+v, totals = %+v", success, got.Totals)
	}
	if failure.ErrorEWMA <= 0 || failure.OutputTokPerSecEWMA != 0 || failure.TTFTEWMA != 0 {
		t.Fatalf("failed attempt health = %+v", failure)
	}
	// Recover the measured generation time from the rate; it must exclude both
	// the initial failed attempt and the successful attempt's first-token wait.
	genMs := 100000 / got.Totals.AvgTokensPerSec
	if genMs < 220 || genMs > 450 {
		t.Fatalf("generation duration = %.1fms, totals = %+v", genMs, got.Totals)
	}
}

func TestStreamWithoutDeltasHasNoGenerationSpeed(t *testing.T) {
	up := newTestUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg\"}}\n\n")
		w.(http.Flusher).Flush()
		time.Sleep(50 * time.Millisecond)
		fmt.Fprint(w, "event: message_delta\ndata: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":10}}\n\n")
	})
	exec, snap := newExecutorFixture(t, up)
	st, err := ledger.Open(filepath.Join(t.TempDir(), "usage.db"), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	exec.Ledger = st
	start := time.Now().Add(-time.Second)
	serveAnthropic(t, exec, snap, `{"model":"coding-main","stream":true,"messages":[]}`)
	got, err := st.Aggregate("test", start, time.Now().Add(time.Second), "")
	if err != nil || got.Totals.OutputTokens != 10 || got.Totals.AvgTokensPerSec != 0 || got.Totals.AvgTTFTMs < 40 {
		t.Fatalf("totals = %+v, err = %v", got.Totals, err)
	}
}

func TestBridgedStreamGenerationStartsAtDownstreamDelta(t *testing.T) {
	up := newTestUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"role\":\"assistant\"}}]}\n\n")
		w.(http.Flusher).Flush()
		time.Sleep(160 * time.Millisecond)
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\n")
		w.(http.Flusher).Flush()
		time.Sleep(300 * time.Millisecond)
		fmt.Fprint(w, "data: {\"choices\":[],\"usage\":{\"completion_tokens\":100}}\n\ndata: [DONE]\n\n")
	})
	exec, snap := newExecutorFixture(t, up)
	plan := snap.Plans["plan-0"]
	plan.Endpoints = map[string]*config.EndpointSpec{config.ProtocolOpenAIChat: {BaseURL: up.server.URL}}
	st, err := ledger.Open(filepath.Join(t.TempDir(), "usage.db"), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	exec.Ledger = st
	start := time.Now().Add(-time.Second)
	rec := serveAnthropic(t, exec, snap, `{"model":"coding-main","stream":true,"messages":[]}`)
	got, err := st.Aggregate("test", start, time.Now().Add(time.Second), "")
	if err != nil || rec.Code != http.StatusOK || got.Totals.OutputTokens != 100 || got.Totals.AvgTTFTMs < 140 || got.Totals.AvgTokensPerSec == 0 {
		t.Fatalf("status = %d, totals = %+v, err = %v", rec.Code, got.Totals, err)
	}
	genMs := 100000 / got.Totals.AvgTokensPerSec
	if genMs < 220 || genMs > 450 {
		t.Fatalf("generation duration = %.1fms, totals = %+v", genMs, got.Totals)
	}
}

func TestNonStreamingHasNoGenerationSpeed(t *testing.T) {
	up := newTestUpstream(t, func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, anthropicOK) })
	exec, snap := newExecutorFixture(t, up)
	st, err := ledger.Open(filepath.Join(t.TempDir(), "usage.db"), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	exec.Ledger = st
	start := time.Now().Add(-time.Second)
	serveAnthropic(t, exec, snap, `{"model":"coding-main","messages":[]}`)
	got, err := st.Aggregate("test", start, time.Now().Add(time.Second), "")
	if err != nil || got.Totals.OutputTokens != 1 || got.Totals.AvgTokensPerSec != 0 {
		t.Fatalf("totals = %+v, err = %v", got.Totals, err)
	}
}

func TestProtocolHeadersOnUpstreamRequest(t *testing.T) {
	for _, tc := range []struct {
		source, target string
		stripped       bool
	}{
		{config.ProtocolAnthropic, config.ProtocolOpenAIChat, true},
		{config.ProtocolAnthropic, config.ProtocolGemini, true},
		{config.ProtocolAnthropic, config.ProtocolAnthropic, false},
		{config.ProtocolGemini, config.ProtocolOpenAIChat, true},
		{config.ProtocolOpenAIChat, config.ProtocolAnthropic, true},
		{config.ProtocolOpenAIChat, config.ProtocolOpenAIResponses, false},
	} {
		t.Run(tc.source+"/"+tc.target, func(t *testing.T) {
			up := &testUpstream{server: &httptest.Server{URL: "http://example.test"}}
			exec, snap := newExecutorFixture(t, up)
			plan := snap.Plans["plan-0"]
			ep := plan.Endpoints[config.ProtocolAnthropic]
			ep.Headers = map[string]string{"X-Target-Header": "endpoint"}
			ep.RequestTransform.SetHeaders = map[string]string{"X-Target-Transform": "transform"}
			body := `{"model":"m","messages":[{"role":"user","content":"hello"}]}`
			if tc.source == config.ProtocolGemini {
				body = `{"contents":[{"role":"user","parts":[{"text":"hello"}]}]}`
			}
			req := httptest.NewRequest("POST", "/v1/messages", strings.NewReader(body))
			for _, h := range []string{"Anthropic-Beta", "Anthropic-Version", "X-Claude-1P-Request-Class", "X-Goog-Test", "OpenAI-Test"} {
				req.Header.Set(h, "client")
			}
			attempts := []shared.GatewayAttempt{}
			cand := router.Candidate{Plan: plan, Endpoint: ep, EndpointProto: tc.target, Target: config.Target{Model: "claude-0"}, ModelSpec: plan.Models["claude-0"], CredentialRef: plan.Credential}
			a := &candidateAttempt{r: req, cand: cand, ingress: codec.IngressInfo{Protocol: tc.source, Family: config.FamilyGenerative, Action: "messages"}, rawBody: []byte(body), attempts: &attempts}
			if failure := exec.prepareUpstreamRequest(a); failure != nil {
				t.Fatalf("prepare: %+v", failure)
			}
			defer a.cancelReq()
			defer a.ttftTimer.Stop()
			headers := []string{"Anthropic-Beta", "Anthropic-Version", "X-Claude-1P-Request-Class"}
			if tc.source == config.ProtocolGemini {
				headers = []string{"X-Goog-Test"}
			}
			if tc.source == config.ProtocolOpenAIChat {
				headers = []string{"OpenAI-Test"}
			}
			for _, h := range headers {
				if got := a.upReq.Header.Get(h); (got == "") != tc.stripped {
					t.Errorf("%s = %q, stripped=%t", h, got, tc.stripped)
				}
			}
			if a.upReq.Header.Get("X-Target-Header") != "endpoint" || a.upReq.Header.Get("X-Target-Transform") != "transform" {
				t.Errorf("target headers missing: %v", a.upReq.Header)
			}
		})
	}
}

func TestStripSourceProtocolHeaders(t *testing.T) {
	for _, tc := range []struct {
		source, target, header string
		want                   string
	}{
		{config.ProtocolAnthropic, config.ProtocolOpenAIChat, "Anthropic-Beta", ""},
		{config.ProtocolAnthropic, config.ProtocolGemini, "X-Claude-1P-Request-Class", ""},
		{config.ProtocolGeminiDecisions, config.ProtocolOpenAIChat, "X-Goog-Test", ""},
		{config.ProtocolOpenAIDecisions, config.ProtocolAnthropic, "OpenAI-Test", ""},
		{config.ProtocolOpenAIChat, config.ProtocolOpenAIResponses, "OpenAI-Test", "value"},
		{config.ProtocolGemini, config.ProtocolGeminiDecisions, "X-Goog-Test", "value"},
	} {
		t.Run(tc.source+"/"+tc.target+"/"+tc.header, func(t *testing.T) {
			h := http.Header{}
			h.Set(tc.header, "value")
			h.Set("X-Other", "value")
			stripSourceProtocolHeaders(h, tc.source, tc.target)
			if got := h.Get(tc.header); got != tc.want {
				t.Errorf("header = %q, want %q", got, tc.want)
			}
			if h.Get("X-Other") != "value" {
				t.Error("unrelated header removed")
			}
		})
	}
}

func TestStrictRejectionRecovery(t *testing.T) {
	for _, status := range []int{400, 403} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			first := &testUpstream{server: &httptest.Server{URL: "https://primary.example"}}
			second := &testUpstream{server: &httptest.Server{URL: "https://fallback.example"}}
			exec, snap := newExecutorFixture(t, first, second)
			db, err := ledger.Open(filepath.Join(t.TempDir(), "usage.db"), time.Hour)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			exec.Ledger = db
			r := exec.Router
			sig := router.ExtractSignals("", config.ProtocolAnthropic, config.FamilyGenerative, "coding-main", "", nil)
			check := func(want string) router.Candidate {
				t.Helper()
				sel, err := r.Select(t.Context(), snap, sig)
				if err != nil {
					t.Fatal(err)
				}
				if sel.Candidates[0].Plan.ID != want {
					t.Fatalf("want %s, got %+v", want, sel.Decision.Candidates)
				}
				return sel.Candidates[0]
			}
			primary := check("plan-0")
			fail := func() {
				fc := ClassifyHTTPFailure(status, nil, nil, primary.Plan.ID, r.Health, primary.CredentialRef)
				exec.applyFailure(primary, fc, 10, "coding", "", status, nil)
			}
			fail()
			recovery := 10 * time.Minute
			if status == 400 {
				recovery = time.Minute
			}
			check("plan-1")
			now := time.Now()
			r.Now = func() time.Time { return now.Add(recovery) }
			check("plan-0")
			r.Health = router.NewWarmHealthStore(db, now)
			r.Now = func() time.Time { return now }
			check("plan-1")
			now = now.Add(recovery)
			check("plan-0")
		})
	}
}

func TestEmptyGenerationFailover(t *testing.T) {
	for _, body := range []string{
		`{"content":[]}`,
		`{"content":[{"type":"thinking","thinking":"working"}]}`,
	} {
		t.Run(body, func(t *testing.T) {
			first := newTestUpstream(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, body)
			})
			second := newTestUpstream(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, anthropicOK)
			})
			exec, snap := newExecutorFixture(t, first, second)
			rec := serveAnthropic(t, exec, snap, `{"model":"coding-main","messages":[]}`)
			if rec.Code != http.StatusOK || rec.Body.String() != anthropicOK || first.hits.Load() != 1 || second.hits.Load() != 1 {
				t.Fatalf("status=%d body=%q hits=%d/%d", rec.Code, rec.Body.String(), first.hits.Load(), second.hits.Load())
			}
			if cooling, _, _ := exec.Router.Health.IsPlanCooling("plan-0", time.Now()); !cooling {
				t.Fatal("empty generation did not cool upstream")
			}
		})
	}
}

func TestResponsesActionOutputPassesThrough(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
	}{
		{"custom_tool_call", `{"id":"resp_1","output":[{"type":"custom_tool_call","call_id":"call_1","name":"apply_patch","input":"{}"}]}`},
		{"computer_call", `{"id":"resp_1","output":[{"type":"computer_call","call_id":"call_1","action":{"type":"click"}}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			first := newTestUpstream(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, tc.body)
			})
			second := newTestUpstream(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, `{"id":"resp_2","output":[{"type":"message","content":[{"type":"output_text","text":"ok"}]}]}`)
			})
			exec, snap := newResponsesExecutorFixture(t, first, second)
			rec := serveResponses(t, exec, snap, `{"model":"coding-main","input":"hello"}`)
			if rec.Code != http.StatusOK || rec.Body.String() != tc.body || first.hits.Load() != 1 || second.hits.Load() != 0 {
				t.Fatalf("status=%d body=%q hits=%d/%d", rec.Code, rec.Body.String(), first.hits.Load(), second.hits.Load())
			}
			if cooling, _, _ := exec.Router.Health.IsPlanCooling("plan-0", time.Now()); cooling {
				t.Fatal("valid Responses action output cooled upstream")
			}
		})
	}
}

func TestResponsesEmptyGenerationFailover(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
	}{
		{"empty", `{"id":"resp_1","output":[]}`},
		{"reasoning_only", `{"id":"resp_1","output":[{"type":"reasoning","summary":[{"text":"working"}]}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			first := newTestUpstream(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, tc.body)
			})
			ok := `{"id":"resp_2","output":[{"type":"message","content":[{"type":"output_text","text":"ok"}]}]}`
			second := newTestUpstream(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, ok)
			})
			exec, snap := newResponsesExecutorFixture(t, first, second)
			rec := serveResponses(t, exec, snap, `{"model":"coding-main","input":"hello"}`)
			if rec.Code != http.StatusOK || rec.Body.String() != ok || first.hits.Load() != 1 || second.hits.Load() != 1 {
				t.Fatalf("status=%d body=%q hits=%d/%d", rec.Code, rec.Body.String(), first.hits.Load(), second.hits.Load())
			}
			if cooling, _, _ := exec.Router.Health.IsPlanCooling("plan-0", time.Now()); !cooling {
				t.Fatal("empty Responses generation did not cool upstream")
			}
		})
	}
}
