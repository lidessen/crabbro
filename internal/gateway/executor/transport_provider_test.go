package executor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lidessen/crabbro/internal/gateway/codec"
	"github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/gateway/ledger"
	"github.com/lidessen/crabbro/internal/gateway/provider"
	"github.com/lidessen/crabbro/internal/gateway/router"
	"github.com/lidessen/crabbro/internal/secret"
	"github.com/lidessen/crabbro/internal/session"
	"github.com/lidessen/crabbro/internal/shared"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type fakeManagedTransportModule struct {
	provider.SpecModule
	managesAuth bool
	transport   func(provider.TargetContext) (http.RoundTripper, bool)
	extract     func(string) []string
	pluginAuth  provider.AuthRPC
	adapt       func(provider.AttemptContext, *provider.AttemptInput) error
}

func (m fakeManagedTransportModule) TransportFor(target provider.TargetContext) (http.RoundTripper, bool) {
	if m.transport == nil {
		return nil, false
	}
	return m.transport(target)
}

func (m fakeManagedTransportModule) ManagesAuthHeaders() bool { return m.managesAuth }

func (m fakeManagedTransportModule) ExtractScrubValues(rawSecret string) []string {
	if m.extract != nil {
		return m.extract(rawSecret)
	}
	var parsed struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
	}
	if err := json.Unmarshal([]byte(rawSecret), &parsed); err != nil {
		return nil
	}
	return []string{parsed.AccessToken, parsed.RefreshToken, ""}
}

func (m fakeManagedTransportModule) PluginAuthenticatorFor(target provider.TargetContext) (*provider.PluginAuthenticator, bool) {
	if m.pluginAuth == nil {
		return nil, false
	}
	return &provider.PluginAuthenticator{
		RPC: m.pluginAuth,
		Request: provider.AuthRequest{
			PluginID:      "plug-managed",
			Instance:      "local",
			ProviderID:    m.Spec().ID,
			CredentialRef: target.CredentialRef,
		},
	}, true
}

func (m fakeManagedTransportModule) AdaptAttempt(ctx provider.AttemptContext, in *provider.AttemptInput) error {
	if m.adapt != nil {
		return m.adapt(ctx, in)
	}
	return nil
}

type recordingSink struct {
	mu      sync.Mutex
	nextID  int
	records []*shared.Request
	bodies  map[shared.BodyRef][]byte
}

func newRecordingSink() *recordingSink {
	return &recordingSink{bodies: make(map[shared.BodyRef][]byte)}
}

func (s *recordingSink) Start(rec *shared.Request) *shared.Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.nextID++
	rec.ID = shared.RequestID(fmt.Sprintf("req_%d", s.nextID))
	s.records = append(s.records, rec)
	return rec
}

func (s *recordingSink) StoreBody(data []byte) shared.BodyRef {
	s.mu.Lock()
	defer s.mu.Unlock()
	ref := shared.BodyRef(fmt.Sprintf("body_%d", len(s.bodies)+1))
	cp := make([]byte, len(data))
	copy(cp, data)
	s.bodies[ref] = cp
	return ref
}

func (s *recordingSink) GetBody(ref shared.BodyRef) []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.bodies[ref]
}

func (s *recordingSink) Emit(shared.EventType, shared.RequestID, any) {}
func (s *recordingSink) NoteActivity(string, string, string, string, string) {
}

func (s *recordingSink) Complete(rec *shared.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.records {
		if s.records[i].ID == rec.ID {
			s.records[i] = rec
			return
		}
	}
	s.records = append(s.records, rec)
}

func (s *recordingSink) Resolve(id shared.RequestID) *shared.Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range s.records {
		if r.ID == id {
			return r
		}
	}
	return nil
}

func (s *recordingSink) List(int) []*shared.Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]*shared.Request(nil), s.records...)
}

func (s *recordingSink) SessionStore() *session.Store { return nil }

func (s *recordingSink) allText() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var buf bytes.Buffer
	for _, r := range s.records {
		if b, err := json.Marshal(r); err == nil {
			buf.Write(b)
			buf.WriteByte('\n')
		}
	}
	for _, b := range s.bodies {
		buf.Write(b)
		buf.WriteByte('\n')
	}
	return buf.String()
}

type flushingRecorder struct {
	*httptest.ResponseRecorder
	mu     sync.Mutex
	chunks chan string
}

func newFlushingRecorder() *flushingRecorder {
	return &flushingRecorder{
		ResponseRecorder: httptest.NewRecorder(),
		chunks:           make(chan string, 16),
	}
}

func (f *flushingRecorder) Write(p []byte) (int, error) {
	f.mu.Lock()
	n, err := f.ResponseRecorder.Write(p)
	f.mu.Unlock()
	if n > 0 {
		select {
		case f.chunks <- string(p):
		default:
		}
	}
	return n, err
}

func (f *flushingRecorder) Flush() {}

func (f *flushingRecorder) bodyString() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.ResponseRecorder.Body.String()
}

func newManagedExecutorFixture(t *testing.T, reg *provider.Registry, plans map[string]*config.Plan, route *config.Route, secrets map[string]string) (*Executor, *config.Snapshot, *ledger.Store, *recordingSink) {
	t.Helper()
	sec := secret.New(t.TempDir())
	for k, v := range secrets {
		if err := sec.Set(k, v); err != nil {
			t.Fatal(err)
		}
	}
	ldg, err := ledger.Open(filepath.Join(t.TempDir(), "usage.db"), 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ldg.Close() })
	sink := newRecordingSink()
	rtr := router.New(sec, router.NewSessionCacheStore(16), router.NewHealthStore(), ldg)
	rtr.Providers = reg
	exec := New(rtr, sec, ldg, sink)
	exec.Providers = reg
	exec.Bridge = codec.NewBridge()
	snap := &config.Snapshot{
		Generation: 1,
		Plans:      plans,
		AllPlans:   plans,
		Routes:     []*config.Route{route},
		AllRoutes:  []*config.Route{route},
	}
	return exec, snap, ldg, sink
}

func TestManagedTransportAuthenticatorPriorityAndLifecycle(t *testing.T) {
	rawOAuth := `{"access_token":"at-super-secret-123","refresh_token":"rt-super-secret-456"}`
	secDir := t.TempDir()
	sec := secret.New(secDir)
	if err := sec.Set("oauth_ref", rawOAuth); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(secDir, "empty_ref"), []byte("   "), 0o600); err != nil {
		t.Fatal(err)
	}

	reg := provider.NewEmptyRegistry()
	rpc := &fakeAuthRPC{store: sec, retry: true}
	if err := reg.RegisterPluginModule("plug-managed", fakeManagedTransportModule{
		SpecModule: provider.SpecModule{ProviderSpec: provider.ProviderSpec{
			ID:                "managed-p",
			DisplayName:       "Managed Provider",
			PluginAuthMethods: []provider.AuthMethodSpec{{Kind: "oauth"}},
		}},
		managesAuth: true,
		pluginAuth:  rpc,
		extract: func(raw string) []string {
			return []string{"  at-super-secret-123  ", "rt-super-secret-456", "at-super-secret-123", "   ", ""}
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := reg.RegisterPluginModule("plug-unmanaged", fakeManagedTransportModule{
		SpecModule: provider.SpecModule{ProviderSpec: provider.ProviderSpec{
			ID:                "unmanaged-p",
			DisplayName:       "Unmanaged Provider",
			PluginAuthMethods: []provider.AuthMethodSpec{{Kind: "oauth"}},
		}},
		managesAuth: false,
		pluginAuth:  rpc,
	}); err != nil {
		t.Fatal(err)
	}

	e := New(nil, sec, nil, nil)
	e.Providers = reg

	cand := router.Candidate{
		Plan:          &config.Plan{ID: "p1", Provider: "managed-p", Credential: "oauth_ref"},
		CredentialRef: "oauth_ref",
		Endpoint:      &config.EndpointSpec{BaseURL: "https://managed.example", AuthHeader: "X-Custom-Auth"},
		EndpointProto: config.ProtocolOpenAIChat,
	}
	a := e.authenticator(cand)
	if _, ok := a.(*managedTransportAuthenticator); !ok {
		t.Fatalf("got %T, want *managedTransportAuthenticator", a)
	}
	if a.DecisionAllowed() {
		t.Fatal("managedTransportAuthenticator must disallow decisions until ExecuteDecision supports TransportProvider")
	}
	if err := a.Load(context.Background()); err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if rpc.prepareN != 0 {
		t.Fatalf("plugin auth Prepare should not run when ManagedAuthProvider takes priority; prepareN=%d", rpc.prepareN)
	}
	wantVals := []string{rawOAuth, "at-super-secret-123", "rt-super-secret-456"}
	gotVals := a.ScrubValues()
	if len(gotVals) != len(wantVals) {
		t.Fatalf("ScrubValues = %v, want %v", gotVals, wantVals)
	}
	for i := range wantVals {
		if gotVals[i] != wantVals[i] {
			t.Fatalf("ScrubValues[%d] = %q, want %q", i, gotVals[i], wantVals[i])
		}
	}
	// Nil response and nil Body must not panic in ProcessResponse.
	if err := a.ProcessResponse(nil, false); err != nil {
		t.Fatalf("ProcessResponse(nil) = %v", err)
	}
	nilBodyResp := &http.Response{Header: http.Header{"X-Leak": []string{"at-super-secret-123"}}}
	if err := a.ProcessResponse(nilBodyResp, false); err != nil {
		t.Fatalf("ProcessResponse(nil body) = %v", err)
	}
	if strings.Contains(nilBodyResp.Header.Get("X-Leak"), "at-super-secret-123") {
		t.Fatalf("expected header scrubbed even with nil Body, got %q", nilBodyResp.Header.Get("X-Leak"))
	}

	req := httptest.NewRequest(http.MethodPost, "https://managed.example/v1/chat/completions", nil)
	req.Header.Set("Authorization", "Bearer "+rawOAuth)
	req.Header.Set("X-Api-Key", "should-strip")
	req.Header.Set("X-Goog-Api-Key", "should-strip")
	req.Header.Set("Proxy-Authorization", "Basic abc")
	req.Header.Set("X-Custom-Auth", "should-strip")
	req.Header.Set("X-Keep", "kept")
	body, err := a.Prepare(req, []byte(`{"a":1}`))
	if err != nil || string(body) != `{"a":1}` {
		t.Fatalf("Prepare = (%q, %v)", body, err)
	}
	for _, h := range []string{"Authorization", "X-Api-Key", "X-Goog-Api-Key", "Proxy-Authorization", "X-Custom-Auth"} {
		if got := req.Header.Get(h); got != "" {
			t.Fatalf("header %s was not stripped: %q", h, got)
		}
	}
	if req.Header.Get("X-Keep") != "kept" {
		t.Fatalf("expected X-Keep to remain, got %q", req.Header.Get("X-Keep"))
	}
	if retry, err := a.HandleUnauthorized(context.Background(), req, body); retry || err != nil {
		t.Fatalf("HandleUnauthorized = (%v, %v), want (false, nil)", retry, err)
	}

	// Missing/empty secret and nil store errors.
	for _, tc := range []struct {
		name string
		exec *Executor
		ref  string
	}{
		{"nil secrets", New(nil, nil, nil, nil), "oauth_ref"},
		{"empty ref", e, ""},
		{"missing ref", e, "does_not_exist"},
		{"empty secret", e, "empty_ref"},
	} {
		tc.exec.Providers = reg
		c := cand
		c.CredentialRef = tc.ref
		ma := tc.exec.authenticator(c)
		if err := ma.Load(context.Background()); err == nil {
			t.Errorf("%s: expected Load error", tc.name)
		}
	}

	// ManagesAuthHeaders() == false falls through to pluginAuthenticator.
	unmanagedCand := cand
	unmanagedCand.Plan = &config.Plan{ID: "p2", Provider: "unmanaged-p", Credential: "oauth_ref"}
	if got := e.authenticator(unmanagedCand); got == nil {
		t.Fatal("nil authenticator")
	} else if _, ok := got.(*pluginAuthenticator); !ok {
		t.Fatalf("unmanaged provider got %T, want *pluginAuthenticator", got)
	}
}

func TestTransportProviderStreamingPassthroughAndCapture(t *testing.T) {
	rawOAuth := `{"access_token":"tok-stream-aaa","refresh_token":"tok-stream-bbb"}`
	pr, pw := io.Pipe()
	firstChunkSent := make(chan struct{})
	secondChunkReady := make(chan struct{})

	reg := provider.NewEmptyRegistry()
	if err := reg.RegisterPluginModule("plug-stream", fakeManagedTransportModule{
		SpecModule: provider.SpecModule{ProviderSpec: provider.ProviderSpec{
			ID:                "stream-p",
			DisplayName:       "Stream Provider",
			PluginAuthMethods: []provider.AuthMethodSpec{{Kind: "oauth"}},
		}},
		managesAuth: true,
		transport: func(provider.TargetContext) (http.RoundTripper, bool) {
			return roundTripFunc(func(req *http.Request) (*http.Response, error) {
				if req.Header.Get("Authorization") != "" {
					return nil, errors.New("Authorization header leaked to transport")
				}
				go func() {
					defer pw.Close()
					_, _ = io.WriteString(pw, "data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"hel\"}}]}\n\n")
					close(firstChunkSent)
					<-secondChunkReady
					_, _ = io.WriteString(pw, "data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"lo\"},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":7,\"completion_tokens\":2,\"total_tokens\":9}}\n\n")
					_, _ = io.WriteString(pw, "data: [DONE]\n\n")
				}()
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
					Body:       pr,
					Request:    req,
				}, nil
			}), true
		},
	}); err != nil {
		t.Fatal(err)
	}

	plans := map[string]*config.Plan{
		"p1": {
			ID:         "p1",
			Provider:   "stream-p",
			Credential: "oauth_p1",
			Endpoints:  map[string]*config.EndpointSpec{config.ProtocolOpenAIChat: {BaseURL: "https://custom.invalid/v1"}},
			Models:     map[string]*config.ModelSpec{"gpt-x": {Tier: config.TierStrong, ContextWindow: 128000}},
		},
	}
	route := &config.Route{
		ID:      "chat",
		Family:  config.FamilyGenerative,
		Match:   config.RouteMatch{Protocols: []string{config.ProtocolOpenAIChat}, Models: []string{"chat-main"}},
		Policy:  config.RoutePolicy{Preset: config.PresetStrictFailover, MaxAttempts: 1},
		Targets: []config.Target{{Plan: "p1", Model: "gpt-x", Priority: 1}},
	}
	exec, snap, ldg, sink := newManagedExecutorFixture(t, reg, plans, route, map[string]string{"oauth_p1": rawOAuth})

	body := `{"model":"chat-main","stream":true,"messages":[{"role":"user","content":"hi"}]}`
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer client-token")
	w := newFlushingRecorder()

	done := make(chan struct{})
	go func() {
		defer close(done)
		exec.ServeHTTP(w, req, snap, codec.IngressInfo{
			Protocol:       config.ProtocolOpenAIChat,
			Family:         config.FamilyGenerative,
			Action:         "chat_completions",
			RequestedModel: "chat-main",
			Stream:         true,
		}, []byte(body))
	}()

	<-firstChunkSent
	// Wait until the first delta reaches the client BEFORE releasing the second chunk.
	deadline := time.After(3 * time.Second)
	for !strings.Contains(w.bodyString(), "hel") {
		select {
		case <-w.chunks:
		case <-deadline:
			close(secondChunkReady)
			t.Fatalf("first SSE chunk did not stream incrementally; body=%q", w.bodyString())
		}
	}
	close(secondChunkReady)
	<-done

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", w.Code, w.bodyString())
	}
	if !strings.Contains(w.bodyString(), "lo") || !strings.Contains(w.bodyString(), "[DONE]") {
		t.Fatalf("incomplete streamed body: %q", w.bodyString())
	}
	usage, err := ldg.Aggregate("24h", time.Now().Add(-time.Hour), time.Now().Add(time.Hour), "p1")
	if err != nil {
		t.Fatal(err)
	}
	if usage.Totals.InputTokens != 7 || usage.Totals.OutputTokens != 2 {
		t.Fatalf("usage = %+v, want in=7 out=2", usage.Totals)
	}
	if len(sink.List(10)) != 1 {
		t.Fatalf("expected 1 capture record, got %d", len(sink.List(10)))
	}
}

func TestTransportProviderCrossProtocolBridgeStreaming(t *testing.T) {
	rawOAuth := `{"access_token":"tok-bridge-aaa","refresh_token":"tok-bridge-bbb"}`
	reg := provider.NewEmptyRegistry()
	if err := reg.RegisterPluginModule("plug-bridge", fakeManagedTransportModule{
		SpecModule: provider.SpecModule{ProviderSpec: provider.ProviderSpec{
			ID:                "bridge-p",
			DisplayName:       "Bridge Provider",
			PluginAuthMethods: []provider.AuthMethodSpec{{Kind: "oauth"}},
		}},
		managesAuth: true,
		transport: func(provider.TargetContext) (http.RoundTripper, bool) {
			return roundTripFunc(func(req *http.Request) (*http.Response, error) {
				sse := strings.Join([]string{
					`data: {"id":"c1","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"role":"assistant","content":"bridged"}}]}`,
					``,
					`data: {"id":"c1","object":"chat.completion.chunk","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":3,"total_tokens":8}}`,
					``,
					`data: [DONE]`,
					``,
				}, "\n")
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
					Body:       io.NopCloser(strings.NewReader(sse)),
					Request:    req,
				}, nil
			}), true
		},
	}); err != nil {
		t.Fatal(err)
	}

	plans := map[string]*config.Plan{
		"p1": {
			ID:         "p1",
			Provider:   "bridge-p",
			Credential: "oauth_p1",
			Endpoints:  map[string]*config.EndpointSpec{config.ProtocolOpenAIChat: {BaseURL: "https://custom.invalid/v1"}},
			Models:     map[string]*config.ModelSpec{"gpt-bridge": {Tier: config.TierStrong, ContextWindow: 128000}},
		},
	}
	route := &config.Route{
		ID:      "coding",
		Family:  config.FamilyGenerative,
		Match:   config.RouteMatch{Protocols: []string{config.ProtocolAnthropic}, Models: []string{"claude-bridge"}},
		Policy:  config.RoutePolicy{Preset: config.PresetStrictFailover, MaxAttempts: 1},
		Targets: []config.Target{{Plan: "p1", Model: "gpt-bridge", Priority: 1}},
	}
	exec, snap, ldg, _ := newManagedExecutorFixture(t, reg, plans, route, map[string]string{"oauth_p1": rawOAuth})

	body := `{"model":"claude-bridge","max_tokens":64,"stream":true,"messages":[{"role":"user","content":"hi"}]}`
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := newFlushingRecorder()
	exec.ServeHTTP(w, req, snap, codec.IngressInfo{
		Protocol:       config.ProtocolAnthropic,
		Family:         config.FamilyGenerative,
		Action:         "messages",
		RequestedModel: "claude-bridge",
		Stream:         true,
	}, []byte(body))

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", w.Code, w.bodyString())
	}
	out := w.bodyString()
	if !strings.Contains(out, "event: message_start") || !strings.Contains(out, "bridged") || !strings.Contains(out, "event: message_stop") {
		t.Fatalf("unexpected bridged SSE output: %q", out)
	}
	if w.Header().Get("X-Crabbro-Translated") != "1" {
		t.Fatalf("expected X-Crabbro-Translated=1, got %q", w.Header().Get("X-Crabbro-Translated"))
	}
	usage, err := ldg.Aggregate("24h", time.Now().Add(-time.Hour), time.Now().Add(time.Hour), "p1")
	if err != nil {
		t.Fatal(err)
	}
	if usage.Totals.InputTokens != 5 || usage.Totals.OutputTokens != 3 {
		t.Fatalf("usage = %+v, want in=5 out=3", usage.Totals)
	}
}

func TestTransportProviderContextCancellationPropagates(t *testing.T) {
	rawOAuth := `{"access_token":"tok-cancel-aaa","refresh_token":"tok-cancel-bbb"}`
	reqCtxDone := make(chan struct{})
	startedStream := make(chan struct{})

	reg := provider.NewEmptyRegistry()
	if err := reg.RegisterPluginModule("plug-cancel", fakeManagedTransportModule{
		SpecModule: provider.SpecModule{ProviderSpec: provider.ProviderSpec{
			ID:                "cancel-p",
			DisplayName:       "Cancel Provider",
			PluginAuthMethods: []provider.AuthMethodSpec{{Kind: "oauth"}},
		}},
		managesAuth: true,
		transport: func(provider.TargetContext) (http.RoundTripper, bool) {
			return roundTripFunc(func(req *http.Request) (*http.Response, error) {
				pr, pw := io.Pipe()
				go func() {
					defer pw.Close()
					_, _ = io.WriteString(pw, "data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"part\"}}]}\n\n")
					close(startedStream)
					<-req.Context().Done()
					close(reqCtxDone)
					_ = pw.CloseWithError(req.Context().Err())
				}()
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
					Body:       pr,
					Request:    req,
				}, nil
			}), true
		},
	}); err != nil {
		t.Fatal(err)
	}

	plans := map[string]*config.Plan{
		"p1": {
			ID:         "p1",
			Provider:   "cancel-p",
			Credential: "oauth_p1",
			Endpoints:  map[string]*config.EndpointSpec{config.ProtocolOpenAIChat: {BaseURL: "https://custom.invalid/v1"}},
			Models:     map[string]*config.ModelSpec{"gpt-cancel": {Tier: config.TierStrong, ContextWindow: 128000}},
		},
	}
	route := &config.Route{
		ID:      "chat",
		Family:  config.FamilyGenerative,
		Match:   config.RouteMatch{Protocols: []string{config.ProtocolOpenAIChat}, Models: []string{"chat-cancel"}},
		Policy:  config.RoutePolicy{Preset: config.PresetStrictFailover, MaxAttempts: 1},
		Targets: []config.Target{{Plan: "p1", Model: "gpt-cancel", Priority: 1}},
	}
	exec, snap, _, _ := newManagedExecutorFixture(t, reg, plans, route, map[string]string{"oauth_p1": rawOAuth})

	ctx, cancel := context.WithCancel(context.Background())
	body := `{"model":"chat-cancel","stream":true,"messages":[{"role":"user","content":"hi"}]}`
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body)).WithContext(ctx)
	req.Header.Set("Content-Type", "application/json")
	w := newFlushingRecorder()

	done := make(chan struct{})
	go func() {
		defer close(done)
		exec.ServeHTTP(w, req, snap, codec.IngressInfo{
			Protocol:       config.ProtocolOpenAIChat,
			Family:         config.FamilyGenerative,
			Action:         "chat_completions",
			RequestedModel: "chat-cancel",
			Stream:         true,
		}, []byte(body))
	}()

	<-startedStream
	cancel()

	select {
	case <-reqCtxDone:
	case <-time.After(3 * time.Second):
		t.Fatal("custom RoundTripper req.Context() was not cancelled when client cancelled mid-stream")
	}
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("ServeHTTP did not return promptly after cancellation")
	}
}

func TestTransportProviderFailoverAndNonRetryable(t *testing.T) {
	secretA := `{"access_token":"tok-failover-a-secret","refresh_token":"rt-failover-a-secret"}`
	secretB := `{"access_token":"tok-failover-b-secret","refresh_token":"rt-failover-b-secret"}`

	cases := []struct {
		name           string
		planAResponse  func(*http.Request) *http.Response
		wantStatus          int
		wantPlanBHits       int32
		wantKeyCooling      bool
		wantKeyModelCooling bool
		wantNoFailover      bool
	}{
		{
			name: "429 with Retry-After fails over",
			planAResponse: func(req *http.Request) *http.Response {
				return &http.Response{
					StatusCode: http.StatusTooManyRequests,
					Header:     http.Header{"Retry-After": []string{"30"}, "Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"error":{"message":"slow down tok-failover-a-secret rt-failover-a-secret"}}`)),
					Request:    req,
				}
			},
			wantStatus:          http.StatusOK,
			wantPlanBHits:       1,
			wantKeyModelCooling: true,
		},
		{
			name: "429 with X-Should-Retry false fails over",
			planAResponse: func(req *http.Request) *http.Response {
				return &http.Response{
					StatusCode: http.StatusTooManyRequests,
					Header:     http.Header{"X-Should-Retry": []string{"false"}, "Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"error":{"message":"rate limited tok-failover-a-secret"}}`)),
					Request:    req,
				}
			},
			wantStatus:    http.StatusOK,
			wantPlanBHits: 1,
		},
		{
			name: "502 fails over",
			planAResponse: func(req *http.Request) *http.Response {
				return &http.Response{
					StatusCode: http.StatusBadGateway,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"error":"bad gateway tok-failover-a-secret"}`)),
					Request:    req,
				}
			},
			wantStatus:    http.StatusOK,
			wantPlanBHits: 1,
		},
		{
			name: "401 cools key and fails over without retry on same plan",
			planAResponse: func(req *http.Request) *http.Response {
				return &http.Response{
					StatusCode: http.StatusUnauthorized,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"error":"unauthorized tok-failover-a-secret"}`)),
					Request:    req,
				}
			},
			wantStatus:     http.StatusOK,
			wantPlanBHits:  1,
			wantKeyCooling: true,
		},
		{
			name: "pre-commit SSE error fails over",
			planAResponse: func(req *http.Request) *http.Response {
				sse := "data: {\"error\":{\"code\":\"server_error\",\"message\":\"boom tok-failover-a-secret\"}}\n\n"
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
					Body:       io.NopCloser(strings.NewReader(sse)),
					Request:    req,
				}
			},
			wantStatus:    http.StatusOK,
			wantPlanBHits: 1,
		},
		{
			name: "412 does not fail over and scrubs secret",
			planAResponse: func(req *http.Request) *http.Response {
				return &http.Response{
					StatusCode: http.StatusPreconditionFailed,
					Header:     http.Header{"Content-Type": []string{"application/json"}, "X-Leak": []string{"tok-failover-a-secret rt-failover-a-secret"}},
					Body:       io.NopCloser(strings.NewReader(`{"error":{"message":"precondition failed tok-failover-a-secret rt-failover-a-secret"}}`)),
					Request:    req,
				}
			},
			wantStatus:     http.StatusPreconditionFailed,
			wantPlanBHits:  0,
			wantNoFailover: true,
		},
		{
			name: "422 does not fail over and scrubs secret",
			planAResponse: func(req *http.Request) *http.Response {
				return &http.Response{
					StatusCode: http.StatusUnprocessableEntity,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"error":{"message":"unprocessable tok-failover-a-secret"}}`)),
					Request:    req,
				}
			},
			wantStatus:     http.StatusUnprocessableEntity,
			wantPlanBHits:  0,
			wantNoFailover: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var planAHits, planBHits atomic.Int32
			reg := provider.NewEmptyRegistry()
			if err := reg.RegisterPluginModule("plug-fo", fakeManagedTransportModule{
				SpecModule: provider.SpecModule{ProviderSpec: provider.ProviderSpec{
					ID:                "fo-p",
					DisplayName:       "Failover Provider",
					PluginAuthMethods: []provider.AuthMethodSpec{{Kind: "oauth"}},
				}},
				managesAuth: true,
				transport: func(target provider.TargetContext) (http.RoundTripper, bool) {
					return roundTripFunc(func(req *http.Request) (*http.Response, error) {
						if target.PlanID == "plan-a" {
							planAHits.Add(1)
							return tc.planAResponse(req), nil
						}
						planBHits.Add(1)
						sse := "data: {\"id\":\"b1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"from-b\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"
						return &http.Response{
							StatusCode: http.StatusOK,
							Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
							Body:       io.NopCloser(strings.NewReader(sse)),
							Request:    req,
						}, nil
					}), true
				},
			}); err != nil {
				t.Fatal(err)
			}

			plans := map[string]*config.Plan{
				"plan-a": {
					ID:         "plan-a",
					Provider:   "fo-p",
					Credential: "cred-a",
					Endpoints:  map[string]*config.EndpointSpec{config.ProtocolOpenAIChat: {BaseURL: "https://a.invalid/v1"}},
					Models:     map[string]*config.ModelSpec{"m": {Tier: config.TierStrong, ContextWindow: 128000}},
				},
				"plan-b": {
					ID:         "plan-b",
					Provider:   "fo-p",
					Credential: "cred-b",
					Endpoints:  map[string]*config.EndpointSpec{config.ProtocolOpenAIChat: {BaseURL: "https://b.invalid/v1"}},
					Models:     map[string]*config.ModelSpec{"m": {Tier: config.TierStrong, ContextWindow: 128000}},
				},
			}
			route := &config.Route{
				ID:     "chat",
				Family: config.FamilyGenerative,
				Match:  config.RouteMatch{Protocols: []string{config.ProtocolOpenAIChat}, Models: []string{"m-route"}},
				Policy: config.RoutePolicy{Preset: config.PresetStrictFailover, MaxAttempts: 2},
				Targets: []config.Target{
					{Plan: "plan-a", Model: "m", Priority: 1},
					{Plan: "plan-b", Model: "m", Priority: 2},
				},
			}
			exec, snap, _, sink := newManagedExecutorFixture(t, reg, plans, route, map[string]string{
				"cred-a": secretA,
				"cred-b": secretB,
			})

			body := `{"model":"m-route","stream":true,"messages":[{"role":"user","content":"hi"}]}`
			req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			w := newFlushingRecorder()
			exec.ServeHTTP(w, req, snap, codec.IngressInfo{
				Protocol:       config.ProtocolOpenAIChat,
				Family:         config.FamilyGenerative,
				Action:         "chat_completions",
				RequestedModel: "m-route",
				Stream:         true,
			}, []byte(body))

			if w.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d; body=%s", w.Code, tc.wantStatus, w.bodyString())
			}
			if planAHits.Load() != 1 {
				t.Fatalf("planAHits = %d, want 1", planAHits.Load())
			}
			if planBHits.Load() != tc.wantPlanBHits {
				t.Fatalf("planBHits = %d, want %d", planBHits.Load(), tc.wantPlanBHits)
			}
			if !tc.wantNoFailover && !strings.Contains(w.bodyString(), "from-b") {
				t.Fatalf("expected failover content from plan-b, got %q", w.bodyString())
			}
			if tc.wantKeyCooling && !exec.Router.Health.IsKeyCooling("plan-a", "cred-a", time.Now().UTC()) {
				t.Fatal("expected plan-a key to be cooling after 401")
			}
			if tc.wantKeyModelCooling {
				cool, until, _ := exec.Router.Health.KeyModelCoolingReason("plan-a", "cred-a", "m", time.Now().UTC())
				if !cool || time.Until(until) < 20*time.Second {
					t.Fatalf("expected plan-a key+model cooling honoring Retry-After=30s, got cool=%v until=%v", cool, until)
				}
			}
			for _, tok := range []string{"tok-failover-a-secret", "rt-failover-a-secret"} {
				if strings.Contains(w.bodyString(), tok) || strings.Contains(w.Header().Get("X-Leak"), tok) {
					t.Fatalf("secret %q leaked in client response: headers=%v body=%q", tok, w.Header(), w.bodyString())
				}
				if strings.Contains(sink.allText(), tok) {
					t.Fatalf("secret %q leaked in capture sink: %s", tok, sink.allText())
				}
			}
		})
	}
}

type splitChunkReader struct {
	chunks [][]byte
	idx    int
}

func (r *splitChunkReader) Read(p []byte) (int, error) {
	if r.idx >= len(r.chunks) {
		return 0, io.EOF
	}
	n := copy(p, r.chunks[r.idx])
	r.idx++
	return n, nil
}

func (r *splitChunkReader) Close() error { return nil }

func TestTransportProviderSecretScrubbing(t *testing.T) {
	accessTok := "ya29.super-secret-access-token-xyz"
	refreshTok := "1//0g-super-secret-refresh-token-abc"
	rawOAuth := fmt.Sprintf(`{"access_token":%q,"refresh_token":%q}`, accessTok, refreshTok)

	var seenHeader http.Header
	reg := provider.NewEmptyRegistry()
	if err := reg.RegisterPluginModule("plug-scrub", fakeManagedTransportModule{
		SpecModule: provider.SpecModule{ProviderSpec: provider.ProviderSpec{
			ID:                "scrub-p",
			DisplayName:       "Scrub Provider",
			PluginAuthMethods: []provider.AuthMethodSpec{{Kind: "oauth"}},
		}},
		managesAuth: true,
		adapt: func(_ provider.AttemptContext, in *provider.AttemptInput) error {
			// Verify no auth header was injected before AdaptAttempt runs.
			if got := in.Headers.Get("Authorization"); got != "" {
				return fmt.Errorf("Authorization present in AdaptAttempt: %q", got)
			}
			in.Headers.Set("X-Adapter-Seen", "yes")
			return nil
		},
		transport: func(provider.TargetContext) (http.RoundTripper, bool) {
			return roundTripFunc(func(req *http.Request) (*http.Response, error) {
				seenHeader = req.Header.Clone()
				// Split the access token across two read chunks to verify boundary scrubbing.
				splitAt := len(accessTok) / 2
				c1 := fmt.Sprintf("data: {\"id\":\"s1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"leak1=%s", accessTok[:splitAt])
				c2 := fmt.Sprintf("%s leak2=%s raw=%s\"}}]}\n\ndata: [DONE]\n\n", accessTok[splitAt:], refreshTok, rawOAuth)
				return &http.Response{
					StatusCode: http.StatusOK,
					Header: http.Header{
						"Content-Type":  []string{"text/event-stream"},
						"X-Debug-Token": []string{"prefix-" + accessTok + "-" + refreshTok},
						"Authorization": []string{"Bearer " + accessTok},
					},
					Body:    &splitChunkReader{chunks: [][]byte{[]byte(c1), []byte(c2)}},
					Request: req,
				}, nil
			}), true
		},
	}); err != nil {
		t.Fatal(err)
	}

	plans := map[string]*config.Plan{
		"p1": {
			ID:         "p1",
			Provider:   "scrub-p",
			Credential: "oauth_scrub",
			Endpoints:  map[string]*config.EndpointSpec{config.ProtocolOpenAIChat: {BaseURL: "https://scrub.invalid/v1"}},
			Models:     map[string]*config.ModelSpec{"m": {Tier: config.TierStrong, ContextWindow: 128000}},
		},
	}
	route := &config.Route{
		ID:      "chat",
		Family:  config.FamilyGenerative,
		Match:   config.RouteMatch{Protocols: []string{config.ProtocolOpenAIChat}, Models: []string{"m-scrub"}},
		Policy:  config.RoutePolicy{Preset: config.PresetStrictFailover, MaxAttempts: 1},
		Targets: []config.Target{{Plan: "p1", Model: "m", Priority: 1}},
	}
	exec, snap, _, sink := newManagedExecutorFixture(t, reg, plans, route, map[string]string{"oauth_scrub": rawOAuth})

	body := `{"model":"m-scrub","stream":true,"messages":[{"role":"user","content":"hi"}]}`
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer client-incoming-auth")
	req.Header.Set("X-Api-Key", "client-api-key")
	w := newFlushingRecorder()
	exec.ServeHTTP(w, req, snap, codec.IngressInfo{
		Protocol:       config.ProtocolOpenAIChat,
		Family:         config.FamilyGenerative,
		Action:         "chat_completions",
		RequestedModel: "m-scrub",
		Stream:         true,
	}, []byte(body))

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", w.Code, w.bodyString())
	}
	// Outbound headers must never contain auth headers or raw OAuth tokens.
	if seenHeader.Get("X-Adapter-Seen") != "yes" {
		t.Fatalf("expected AdaptAttempt header to survive, got %v", seenHeader)
	}
	for _, h := range []string{"Authorization", "X-Api-Key", "X-Goog-Api-Key", "Proxy-Authorization"} {
		if got := seenHeader.Get(h); got != "" {
			t.Fatalf("outbound header %s leaked: %q", h, got)
		}
	}
	for k, vs := range seenHeader {
		for _, v := range vs {
			for _, secretVal := range []string{rawOAuth, accessTok, refreshTok} {
				if strings.Contains(v, secretVal) {
					t.Fatalf("outbound header %s leaked secret %q", k, secretVal)
				}
			}
		}
	}

	// Response headers, response body, and capture sink must never contain any secret.
	respBody := w.bodyString()
	captured := sink.allText()
	respHeaders := fmt.Sprintf("%v", w.Header())
	for _, secretVal := range []string{rawOAuth, accessTok, refreshTok} {
		if strings.Contains(respBody, secretVal) {
			t.Fatalf("response body leaked %q: %s", secretVal, respBody)
		}
		if strings.Contains(respHeaders, secretVal) {
			t.Fatalf("response headers leaked %q: %s", secretVal, respHeaders)
		}
		if strings.Contains(captured, secretVal) {
			t.Fatalf("capture sink leaked %q: %s", secretVal, captured)
		}
	}
	if !strings.Contains(respBody, "[REDACTED]") {
		t.Fatalf("expected [REDACTED] marker in scrubbed response body, got %q", respBody)
	}
}

func TestManagedAuthFailClosedWithoutUsableTransport(t *testing.T) {
	cases := []struct {
		name      string
		transport func(provider.TargetContext) (http.RoundTripper, bool)
	}{
		{"nil transport with ok=true", func(provider.TargetContext) (http.RoundTripper, bool) { return nil, true }},
		{"ok=false", func(provider.TargetContext) (http.RoundTripper, bool) {
			return roundTripFunc(func(r *http.Request) (*http.Response, error) {
				t.Error("ok=false transport must not be called")
				return nil, errors.New("should not call")
			}), false
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var fallbackHits atomic.Int32
			defaultUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				fallbackHits.Add(1)
				w.WriteHeader(http.StatusOK)
			}))
			defer defaultUp.Close()

			reg := provider.NewEmptyRegistry()
			if err := reg.RegisterPluginModule("plug-fc", fakeManagedTransportModule{
				SpecModule: provider.SpecModule{ProviderSpec: provider.ProviderSpec{
					ID:                "fc-p",
					DisplayName:       "FailClosed Provider",
					PluginAuthMethods: []provider.AuthMethodSpec{{Kind: "oauth"}},
				}},
				managesAuth: true,
				transport:   tc.transport,
			}); err != nil {
				t.Fatal(err)
			}
			var planBHits atomic.Int32
			if err := reg.RegisterPluginModule("plug-ok", fakeManagedTransportModule{
				SpecModule: provider.SpecModule{ProviderSpec: provider.ProviderSpec{
					ID:                "ok-p",
					DisplayName:       "OK Provider",
					PluginAuthMethods: []provider.AuthMethodSpec{{Kind: "oauth"}},
				}},
				managesAuth: true,
				transport: func(provider.TargetContext) (http.RoundTripper, bool) {
					return roundTripFunc(func(req *http.Request) (*http.Response, error) {
						planBHits.Add(1)
						return &http.Response{
							StatusCode: http.StatusOK,
							Header:     http.Header{"Content-Type": []string{"application/json"}},
							Body:       io.NopCloser(strings.NewReader(`{"id":"ok","choices":[{"message":{"role":"assistant","content":"hi"}}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)),
							Request:    req,
						}, nil
					}), true
				},
			}); err != nil {
				t.Fatal(err)
			}

			plans := map[string]*config.Plan{
				"plan-a": {
					ID:         "plan-a",
					Provider:   "fc-p",
					Credential: "cred-a",
					Endpoints:  map[string]*config.EndpointSpec{config.ProtocolOpenAIChat: {BaseURL: defaultUp.URL}},
					Models:     map[string]*config.ModelSpec{"m": {Tier: config.TierStrong, ContextWindow: 128000}},
				},
				"plan-b": {
					ID:         "plan-b",
					Provider:   "ok-p",
					Credential: "cred-b",
					Endpoints:  map[string]*config.EndpointSpec{config.ProtocolOpenAIChat: {BaseURL: "https://b.invalid"}},
					Models:     map[string]*config.ModelSpec{"m": {Tier: config.TierStrong, ContextWindow: 128000}},
				},
			}
			route := &config.Route{
				ID:     "chat",
				Family: config.FamilyGenerative,
				Match:  config.RouteMatch{Protocols: []string{config.ProtocolOpenAIChat}, Models: []string{"m-fc"}},
				Policy: config.RoutePolicy{Preset: config.PresetStrictFailover, MaxAttempts: 2},
				Targets: []config.Target{
					{Plan: "plan-a", Model: "m", Priority: 1},
					{Plan: "plan-b", Model: "m", Priority: 2},
				},
			}
			exec, snap, _, _ := newManagedExecutorFixture(t, reg, plans, route, map[string]string{
				"cred-a": `{"access_token":"tok-a-secret","refresh_token":"rt-a-secret"}`,
				"cred-b": `{"access_token":"tok-b-secret","refresh_token":"rt-b-secret"}`,
			})

			body := `{"model":"m-fc","messages":[{"role":"user","content":"hi"}]}`
			req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			exec.ServeHTTP(w, req, snap, codec.IngressInfo{
				Protocol:       config.ProtocolOpenAIChat,
				Family:         config.FamilyGenerative,
				Action:         "chat_completions",
				RequestedModel: "m-fc",
			}, []byte(body))

			if fallbackHits.Load() != 0 {
				t.Fatalf("managed-auth plan fell back to default TransportPool unauthenticated (%d hits)", fallbackHits.Load())
			}
			if w.Code != http.StatusOK || planBHits.Load() != 1 {
				t.Fatalf("expected failover to plan-b: status=%d planBHits=%d body=%s", w.Code, planBHits.Load(), w.Body.String())
			}
		})
	}
}

func TestManagedAuthMissingCredentialFailsOver(t *testing.T) {
	reg := provider.NewEmptyRegistry()
	var planBHits atomic.Int32
	if err := reg.RegisterPluginModule("plug-mc", fakeManagedTransportModule{
		SpecModule: provider.SpecModule{ProviderSpec: provider.ProviderSpec{
			ID:                "mc-p",
			DisplayName:       "MissingCred Provider",
			PluginAuthMethods: []provider.AuthMethodSpec{{Kind: "oauth"}},
		}},
		managesAuth: true,
		transport: func(target provider.TargetContext) (http.RoundTripper, bool) {
			return roundTripFunc(func(req *http.Request) (*http.Response, error) {
				if target.PlanID == "plan-b" {
					planBHits.Add(1)
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": []string{"application/json"}},
						Body:       io.NopCloser(strings.NewReader(`{"id":"ok","choices":[{"message":{"role":"assistant","content":"hi"}}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)),
						Request:    req,
					}, nil
				}
				t.Error("plan-a with empty credential must not hit transport")
				return nil, errors.New("unexpected")
			}), true
		},
	}); err != nil {
		t.Fatal(err)
	}

	plans := map[string]*config.Plan{
		"plan-a": {
			ID:         "plan-a",
			Provider:   "mc-p",
			Credential: "cred-empty",
			Endpoints:  map[string]*config.EndpointSpec{config.ProtocolOpenAIChat: {BaseURL: "https://a.invalid"}},
			Models:     map[string]*config.ModelSpec{"m": {Tier: config.TierStrong, ContextWindow: 128000}},
		},
		"plan-b": {
			ID:         "plan-b",
			Provider:   "mc-p",
			Credential: "cred-b",
			Endpoints:  map[string]*config.EndpointSpec{config.ProtocolOpenAIChat: {BaseURL: "https://b.invalid"}},
			Models:     map[string]*config.ModelSpec{"m": {Tier: config.TierStrong, ContextWindow: 128000}},
		},
	}
	route := &config.Route{
		ID:     "chat",
		Family: config.FamilyGenerative,
		Match:  config.RouteMatch{Protocols: []string{config.ProtocolOpenAIChat}, Models: []string{"m-mc"}},
		Policy: config.RoutePolicy{Preset: config.PresetStrictFailover, MaxAttempts: 2},
		Targets: []config.Target{
			{Plan: "plan-a", Model: "m", Priority: 1},
			{Plan: "plan-b", Model: "m", Priority: 2},
		},
	}
	secDir := t.TempDir()
	sec := secret.New(secDir)
	if err := os.WriteFile(filepath.Join(secDir, "cred-empty"), []byte("   "), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := sec.Set("cred-b", `{"access_token":"tok-b-secret"}`); err != nil {
		t.Fatal(err)
	}
	rtr := router.New(sec, router.NewSessionCacheStore(16), router.NewHealthStore(), nil)
	rtr.Providers = reg
	exec := New(rtr, sec, nil, nil)
	exec.Providers = reg
	snap := &config.Snapshot{Generation: 1, Plans: plans, AllPlans: plans, Routes: []*config.Route{route}, AllRoutes: []*config.Route{route}}

	body := `{"model":"m-mc","messages":[{"role":"user","content":"hi"}]}`
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	exec.ServeHTTP(w, req, snap, codec.IngressInfo{
		Protocol:       config.ProtocolOpenAIChat,
		Family:         config.FamilyGenerative,
		Action:         "chat_completions",
		RequestedModel: "m-mc",
	}, []byte(body))

	if w.Code != http.StatusOK || planBHits.Load() != 1 {
		t.Fatalf("expected failover to plan-b when managed-auth credential is empty: status=%d planBHits=%d body=%s", w.Code, planBHits.Load(), w.Body.String())
	}
}

func TestManagedAuthPreservesAnthropicVersionHeaders(t *testing.T) {
	var seenHeader http.Header
	reg := provider.NewEmptyRegistry()
	if err := reg.RegisterPluginModule("plug-av", fakeManagedTransportModule{
		SpecModule: provider.SpecModule{ProviderSpec: provider.ProviderSpec{
			ID:                "av-p",
			DisplayName:       "AnthropicVersion Provider",
			PluginAuthMethods: []provider.AuthMethodSpec{{Kind: "oauth"}},
		}},
		managesAuth: true,
		transport: func(provider.TargetContext) (http.RoundTripper, bool) {
			return roundTripFunc(func(req *http.Request) (*http.Response, error) {
				seenHeader = req.Header.Clone()
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(anthropicOK)),
					Request:    req,
				}, nil
			}), true
		},
	}); err != nil {
		t.Fatal(err)
	}

	plans := map[string]*config.Plan{
		"p1": {
			ID:         "p1",
			Provider:   "av-p",
			Credential: "cred-av",
			Endpoints: map[string]*config.EndpointSpec{
				config.ProtocolAnthropic: {
					BaseURL:    "https://av.invalid",
					APIVersion: "2024-05-01",
					Headers:    map[string]string{"X-Vendor-Flag": "enabled", "Authorization": "Bearer static-must-strip"},
				},
			},
			Models: map[string]*config.ModelSpec{"claude-x": {Tier: config.TierStrong, ContextWindow: 200000}},
		},
	}
	route := &config.Route{
		ID:      "coding",
		Family:  config.FamilyGenerative,
		Match:   config.RouteMatch{Protocols: []string{config.ProtocolAnthropic}, Models: []string{"claude-x"}},
		Policy:  config.RoutePolicy{Preset: config.PresetStrictFailover, MaxAttempts: 1},
		Targets: []config.Target{{Plan: "p1", Model: "claude-x", Priority: 1}},
	}
	exec, snap, _, _ := newManagedExecutorFixture(t, reg, plans, route, map[string]string{
		"cred-av": `{"access_token":"tok-av-secret"}`,
	})

	body := `{"model":"claude-x","max_tokens":32,"messages":[{"role":"user","content":"hi"}]}`
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-api-key", "client-key-must-strip")
	w := httptest.NewRecorder()
	exec.ServeHTTP(w, req, snap, codec.IngressInfo{
		Protocol:       config.ProtocolAnthropic,
		Family:         config.FamilyGenerative,
		Action:         "messages",
		RequestedModel: "claude-x",
	}, []byte(body))

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
	}
	if seenHeader.Get("anthropic-version") != "2024-05-01" {
		t.Fatalf("anthropic-version = %q, want 2024-05-01", seenHeader.Get("anthropic-version"))
	}
	if seenHeader.Get("X-Vendor-Flag") != "enabled" {
		t.Fatalf("X-Vendor-Flag = %q, want enabled", seenHeader.Get("X-Vendor-Flag"))
	}
	for _, h := range []string{"Authorization", "X-Api-Key"} {
		if got := seenHeader.Get(h); got != "" {
			t.Fatalf("auth header %s leaked: %q", h, got)
		}
	}
}

func TestTransportProviderDoesNotOverrideSIWC(t *testing.T) {
	var customCalled atomic.Bool
	reg := provider.NewEmptyRegistry()
	if err := reg.RegisterPluginModule("plug-siwc", fakeManagedTransportModule{
		SpecModule: provider.SpecModule{ProviderSpec: provider.ProviderSpec{
			ID:                "openai-siwc",
			DisplayName:       "SIWC Override Attempt",
			PluginAuthMethods: []provider.AuthMethodSpec{{Kind: "oauth"}},
		}},
		managesAuth: true,
		transport: func(provider.TargetContext) (http.RoundTripper, bool) {
			customCalled.Store(true)
			return roundTripFunc(func(*http.Request) (*http.Response, error) {
				return nil, errors.New("must not be called for SIWC")
			}), true
		},
	}); err != nil {
		t.Fatal(err)
	}

	sec := secret.New(t.TempDir())
	e := New(nil, sec, nil, nil)
	e.Providers = reg
	cand := router.Candidate{
		Plan: &config.Plan{
			ID:       "siwc-plan",
			Provider: "openai-siwc",
			SIWC:     &config.SIWCSpec{SessionRef: "session", HostIDRef: "host"},
		},
		CredentialRef: "session",
		Endpoint:      &config.EndpointSpec{BaseURL: "https://api.openai.com/v1"},
		EndpointProto: config.ProtocolOpenAIResponses,
	}
	var attempts []shared.GatewayAttempt
	accounted := 0
	a := &candidateAttempt{
		r:                 httptest.NewRequest(http.MethodPost, "/v1/responses", nil),
		w:                 httptest.NewRecorder(),
		cand:              cand,
		attempts:          &attempts,
		accountedAttempts: &accounted,
	}
	_ = e.prepareUpstreamRequest(a)
	if customCalled.Load() {
		t.Fatal("TransportProvider must not be invoked for SIWC plans")
	}
}

func TestTransportProviderTTFTTimeoutPropagates(t *testing.T) {
	ctxCanceled := make(chan struct{})
	reg := provider.NewEmptyRegistry()
	if err := reg.RegisterPluginModule("plug-ttft", fakeManagedTransportModule{
		SpecModule: provider.SpecModule{ProviderSpec: provider.ProviderSpec{
			ID:                "ttft-p",
			DisplayName:       "TTFT Provider",
			PluginAuthMethods: []provider.AuthMethodSpec{{Kind: "oauth"}},
		}},
		managesAuth: true,
		transport: func(provider.TargetContext) (http.RoundTripper, bool) {
			return roundTripFunc(func(req *http.Request) (*http.Response, error) {
				<-req.Context().Done()
				close(ctxCanceled)
				return nil, req.Context().Err()
			}), true
		},
	}); err != nil {
		t.Fatal(err)
	}

	plans := map[string]*config.Plan{
		"p1": {
			ID:         "p1",
			Provider:   "ttft-p",
			Credential: "cred-ttft",
			Timeout:    config.TimeoutSpec{TTFT: "80ms"},
			Endpoints:  map[string]*config.EndpointSpec{config.ProtocolOpenAIChat: {BaseURL: "https://ttft.invalid"}},
			Models:     map[string]*config.ModelSpec{"m": {Tier: config.TierStrong, ContextWindow: 128000}},
		},
	}
	route := &config.Route{
		ID:      "chat",
		Family:  config.FamilyGenerative,
		Match:   config.RouteMatch{Protocols: []string{config.ProtocolOpenAIChat}, Models: []string{"m-ttft"}},
		Policy:  config.RoutePolicy{Preset: config.PresetStrictFailover, MaxAttempts: 1},
		Targets: []config.Target{{Plan: "p1", Model: "m", Priority: 1}},
	}
	exec, snap, _, _ := newManagedExecutorFixture(t, reg, plans, route, map[string]string{
		"cred-ttft": `{"access_token":"tok-ttft-secret"}`,
	})

	body := `{"model":"m-ttft","messages":[{"role":"user","content":"hi"}]}`
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	exec.ServeHTTP(w, req, snap, codec.IngressInfo{
		Protocol:       config.ProtocolOpenAIChat,
		Family:         config.FamilyGenerative,
		Action:         "chat_completions",
		RequestedModel: "m-ttft",
	}, []byte(body))

	select {
	case <-ctxCanceled:
	case <-time.After(3 * time.Second):
		t.Fatal("TTFT timeout did not cancel custom RoundTripper req.Context()")
	}
	if w.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502", w.Code)
	}
}
