package client

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	daemon "github.com/lidessen/crabbro/internal/api"
	"github.com/lidessen/crabbro/internal/capture"
	"github.com/lidessen/crabbro/internal/fixture"
	"github.com/lidessen/crabbro/internal/inspect"
	"github.com/lidessen/crabbro/internal/ring"
	"github.com/lidessen/crabbro/internal/rule"
	"github.com/lidessen/crabbro/internal/session"
	"github.com/lidessen/crabbro/internal/shared"
	"github.com/lidessen/crabbro/pkg/api"
)

func TestPackagesDoNotImportInternal(t *testing.T) {
	for _, pkg := range []string{
		"github.com/lidessen/crabbro/pkg/api",
		"github.com/lidessen/crabbro/pkg/client",
	} {
		out, err := exec.Command("go", "list", "-deps", pkg).CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v\n%s", pkg, err, out)
		}
		for _, line := range strings.Split(string(out), "\n") {
			if strings.Contains(line, "github.com/lidessen/crabbro/internal") || strings.Contains(line, "mygo") {
				t.Fatalf("%s depends on %s", pkg, line)
			}
		}
	}
}

func testDaemon(t *testing.T) (*daemon.Server, *capture.EventHub, *ring.RequestBuffer, *httptest.Server) {
	t.Helper()
	rb := ring.NewRequestBuffer(32)
	hub := capture.NewEventHub()
	cache := capture.NewBodyCache(1<<20, 1<<20)
	rules := rule.NewRuleStore()
	engine := rule.NewRuleEngine()
	fixtures, err := fixture.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	srv := daemon.New("", "", rb, cache, hub, fixtures, rules, engine, "127.0.0.1:0", nil)
	srv.Sessions = session.New(128)
	srv.Sessions.SetObserver(func(a shared.Activity) {
		hub.Emit(&shared.Event{
			Type:      shared.EventActivity,
			RequestID: shared.RequestID(a.RequestID),
			Timestamp: a.At,
			Payload:   a,
		})
	})
	srv.Inspect = inspect.NewRuntime(t.TempDir())
	srv.Inspect.Scopes = srv.Sessions
	ts := httptest.NewServer(srv)
	t.Cleanup(ts.Close)
	return srv, hub, rb, ts
}

func TestClientAgainstDaemon(t *testing.T) {
	srv, _, rb, ts := testDaemon(t)
	c := New(Options{BaseURL: ts.URL, Timeout: 2 * time.Second})
	ctx := context.Background()

	st, err := c.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if st.Version == "" || st.ProxyAddr == "" {
		t.Fatalf("status = %+v", st)
	}

	kept := rb.Add("GET", "https", "app.example", "/login", "", "https://app.example/login", "127.0.0.1:1")
	kept.RequestHeaders = shared.Headers{"Accept": "application/json"}
	ref := srv.BodyCache.Store([]byte(`{"ok":true}`))
	kept.RequestBodyRef = ref
	noise := rb.Add("GET", "https", "cdn.example", "/pixel", "", "https://cdn.example/pixel", "127.0.0.1:1")
	noise.Hidden = true
	noise.HiddenReason = []string{"session-pick"}

	list, err := c.ListRequests(ctx, RequestQuery{})
	if err != nil {
		t.Fatal(err)
	}
	if list.HiddenCount != 1 || len(list.Requests) != 1 || list.Requests[0].ID != kept.ID {
		t.Fatalf("list = %+v", list)
	}
	found, err := c.SearchRequests(ctx, "login", RequestQuery{})
	if err != nil || len(found.Requests) != 1 {
		t.Fatalf("search %v %+v", err, found)
	}
	detail, err := c.GetRequest(ctx, string(kept.ID), Include{Headers: true, Body: true, RuleTrace: true})
	if err != nil {
		t.Fatal(err)
	}
	if detail.Body == nil || *detail.Body != `{"ok":true}` {
		t.Fatalf("body = %v", detail.Body)
	}
	if detail.Headers == nil || (*detail.Headers)["Accept"] != "application/json" {
		t.Fatalf("headers = %v", detail.Headers)
	}
	if _, err := c.GetRequest(ctx, "req_missing", Include{}); err == nil {
		t.Fatal("expected missing request")
	}

	sources, err := c.ListSources(ctx)
	if err != nil || len(sources.Sources) != 0 {
		t.Fatalf("sources %v %+v", err, sources)
	}
	hist, err := c.History(ctx)
	if err != nil || hist.Enabled {
		t.Fatalf("history %v %+v", err, hist)
	}
	if _, err := c.CAStatus(ctx); err == nil {
		t.Fatal("expected MITM status to be absent")
	}
	if _, err := c.Replay(ctx, api.VerifyRequest{RequestID: string(kept.ID)}); err == nil {
		t.Fatal("expected replay to be absent")
	}

	initialScope, err := c.Scope(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if initialScope.SessionID != "" || initialScope.ImplicitSession {
		t.Fatalf("initial scope = %+v", initialScope)
	}
	if cur, err := c.CurrentSession(ctx); err != nil || cur != nil {
		t.Fatalf("GET /v1/scope opened session: %v %+v", err, cur)
	}

	scope, err := c.ScopePick(ctx, []string{"host:app.example"})
	if err != nil {
		t.Fatal(err)
	}
	if !scope.ImplicitSession || len(scope.Pick) != 1 || scope.Pick[0] != "host:app.example" {
		t.Fatalf("scope = %+v", scope)
	}
	off, err := c.ScopeOff(ctx, []string{"type:image"})
	if err != nil || len(off.Omit) != 1 {
		t.Fatalf("off %v %+v", err, off)
	}
	reset, err := c.ScopeReset(ctx)
	if err != nil || len(reset.Pick) != 0 || len(reset.Omit) != 0 {
		t.Fatalf("reset %v %+v", err, reset)
	}

	first, err := c.Activity(ctx, "", "", 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Items) != 1 || first.NextCursor == "" || first.Items[0].Kind != "session_started" {
		t.Fatalf("first page = %+v", first)
	}
	second, err := c.Activity(ctx, scope.SessionID, first.NextCursor, 10)
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]bool{}
	for _, item := range second.Items {
		kinds[item.Kind] = true
		if item.SessionID != scope.SessionID {
			t.Fatalf("session = %s", item.SessionID)
		}
	}
	for _, kind := range []string{"scope_picked", "scope_omitted", "scope_reset"} {
		if !kinds[kind] {
			t.Fatalf("missing %s in %+v", kind, second.Items)
		}
	}
	if _, err := c.Activity(ctx, "", "bad", 1); err == nil {
		t.Fatal("expected bad cursor")
	}

	cur, err := c.CurrentSession(ctx)
	if err != nil || cur == nil || !cur.Recording {
		t.Fatalf("current %v %+v", err, cur)
	}
	stopped, err := c.StopRecording(ctx, "")
	if err != nil || stopped.Recording {
		t.Fatalf("stop %v %+v", err, stopped)
	}
	again, err := c.StartRecording(ctx, "manual")
	if err != nil || again.Name != "manual" {
		t.Fatalf("start %v %+v", err, again)
	}

	created, err := srv.RuleStore.Create("demo", 10, "version: 1\nid: demo\non:\n  request:\n    method: GET\nrequest:\n  pipeline:\n    - id: noop\n      uses: crabbro.tag\n      with:\n        tags: [\"demo\"]\n")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := srv.RuleStore.SetEnabled(created.ID, false); err != nil {
		t.Fatal(err)
	}
	enabled, err := c.EnableRule(ctx, string(created.ID))
	if err != nil || !enabled.Enabled {
		t.Fatalf("enable %v %+v", err, enabled)
	}
	disabled, err := c.DisableRule(ctx, string(created.ID))
	if err != nil || disabled.Enabled {
		t.Fatalf("disable %v %+v", err, disabled)
	}
	rules, err := c.ListRules(ctx)
	if err != nil || len(rules) != 1 {
		t.Fatalf("rules %v %+v", err, rules)
	}
	got, err := c.GetRule(ctx, string(created.ID))
	if err != nil || got.Name != "demo" {
		t.Fatalf("get rule %v %+v", err, got)
	}
	updated, err := c.UpdateRule(ctx, string(created.ID), api.UpdateRuleRequest{
		Priority: ptrTo(30),
		Script:   ptrTo("version: 1\nid: demo\non:\n  request:\n    method: GET\nrequest:\n  pipeline:\n    - id: noop\n      uses: crabbro.tag\n      with:\n        tags: [\"demo\"]\n"),
	})
	if err != nil || updated.Priority != 30 || updated.Version != got.Version+1 {
		t.Fatalf("update %v %+v", err, updated)
	}
	renamed, err := c.UpdateRule(ctx, string(created.ID), api.UpdateRuleRequest{Name: ptrTo("demo2")})
	if err != nil || renamed.Name != "demo2" || renamed.Priority != 30 {
		t.Fatalf("rename %v %+v", err, renamed)
	}
	preview, err := c.PreviewRules(ctx, "GET", "app.example", "/login")
	if err != nil || !preview.Complete {
		t.Fatalf("preview %v %+v", err, preview)
	}
	if err := c.DeleteRule(ctx, string(created.ID)); err != nil {
		t.Fatal(err)
	}
	if _, err := c.GetRule(ctx, string(created.ID)); err == nil {
		t.Fatal("expected the deleted rule to be gone")
	}

	if _, err := c.ListPlugins(ctx); err == nil {
		t.Fatal("expected plugins to be unconfigured")
	}
}

func TestEnsureDaemonWhenAlreadyUp(t *testing.T) {
	_, _, _, ts := testDaemon(t)
	c := New(Options{BaseURL: ts.URL, Timeout: 2 * time.Second})
	if err := c.EnsureDaemon(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestEventStreamResume(t *testing.T) {
	_, hub, _, ts := testDaemon(t)
	var mu sync.Mutex
	var uris []string
	var once sync.Once
	base := ts.Client().Transport
	if base == nil {
		base = http.DefaultTransport
	}
	rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		mu.Lock()
		uris = append(uris, r.URL.RequestURI())
		mu.Unlock()
		resp, err := base.RoundTrip(r)
		if err != nil {
			return nil, err
		}
		if r.URL.Path == "/v1/events" {
			once.Do(func() {
				resp.Body = &cutReader{r: resp.Body}
			})
		}
		return resp, nil
	})
	c := New(Options{BaseURL: ts.URL, Transport: rt, Timeout: 2 * time.Second})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch, _, err := c.Subscribe(ctx, EventFilter{})
	if err != nil {
		t.Fatal(err)
	}
	waitSubscribers(t, hub, 1)
	hub.Emit(&shared.Event{Type: shared.EventRequestStarted, RequestID: "req_1", Timestamp: time.Now().UTC()})
	first := readEvent(t, ch)
	if first.ID == 0 || first.Type != api.EventRequestStarted {
		t.Fatalf("first = %+v", first)
	}
	waitSubscribers(t, hub, 0)
	hub.Emit(&shared.Event{Type: shared.EventRuleApplied, RequestID: "req_1", Timestamp: time.Now().UTC(), Payload: map[string]any{"ruleId": "rule_1"}})
	second := readEvent(t, ch)
	if second.ID <= first.ID || second.Type != api.EventRuleApplied {
		t.Fatalf("second = %+v after %d", second, first.ID)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(uris) < 2 || !strings.Contains(uris[1], "after=") {
		t.Fatalf("requests = %v", uris)
	}
}

func waitSubscribers(t *testing.T, hub *capture.EventHub, n int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if hub.Len() == n {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("subscribers = %d, want %d", hub.Len(), n)
}

func readEvent(t *testing.T, ch <-chan api.Event) api.Event {
	t.Helper()
	select {
	case ev, ok := <-ch:
		if !ok {
			t.Fatal("stream closed")
		}
		return ev
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for event")
		return api.Event{}
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type cutReader struct {
	r   io.ReadCloser
	buf bytes.Buffer
	cut bool
}

func (c *cutReader) Read(p []byte) (int, error) {
	if c.cut {
		return 0, io.EOF
	}
	n, err := c.r.Read(p)
	if n > 0 && bytes.Contains(append(c.buf.Bytes(), p[:n]...), []byte("\n\n")) {
		c.cut = true
	}
	if n > 0 {
		c.buf.Write(p[:n])
	}
	return n, err
}

func (c *cutReader) Close() error { return c.r.Close() }

func ptrTo[T any](v T) *T { return &v }

func TestGatewayLifecycleClient(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if errors.Is(err, syscall.EPERM) {
		t.Skip("socket binding denied")
	}
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("method: %s", r.Method)
		}
		switch r.URL.Path {
		case "/v1/gateway/start":
			b, _ := io.ReadAll(r.Body)
			if !strings.Contains(string(b), "127.0.0.1:1234") {
				t.Errorf("body: %s", b)
			}
			_, _ = w.Write([]byte(`{"enabled":true,"listenAddr":"127.0.0.1:1234"}`))
		case "/v1/gateway/stop":
			_, _ = w.Write([]byte(`{"enabled":false}`))
		default:
			http.NotFound(w, r)
		}
	}))
	_ = ts.Listener.Close()
	ts.Listener = ln
	ts.Start()
	defer ts.Close()
	c := New(Options{BaseURL: ts.URL})
	st, err := c.StartGateway(context.Background(), "127.0.0.1:1234")
	if err != nil || !st.Enabled {
		t.Fatalf("start: %+v %v", st, err)
	}
	st, err = c.StopGateway(context.Background())
	if err != nil || st.Enabled {
		t.Fatalf("stop: %+v %v", st, err)
	}
}

func TestGatewayLifecycleClientInMemory(t *testing.T) {
	rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		if r.Method != http.MethodPost {
			t.Errorf("method: %s", r.Method)
		}
		switch r.URL.Path {
		case "/v1/gateway/start":
			b, _ := io.ReadAll(r.Body)
			if !strings.Contains(string(b), "localhost:42") {
				t.Errorf("body: %s", b)
			}
			_, _ = w.Write([]byte(`{"enabled":true}`))
		case "/v1/gateway/stop":
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"error":{"code":"conflict","message":"busy"}}`))
		default:
			t.Errorf("path: %s", r.URL.Path)
		}
		return w.Result(), nil
	})
	c := New(Options{BaseURL: "http://example.test", Transport: rt})
	st, err := c.StartGateway(context.Background(), "localhost:42")
	if err != nil || !st.Enabled {
		t.Fatalf("start: %+v %v", st, err)
	}
	_, err = c.StopGateway(context.Background())
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusConflict || apiErr.Message != "busy" {
		t.Fatalf("stop error: %v", err)
	}
}

func TestRequestTimeout(t *testing.T) {
	for _, tc := range []struct {
		name      string
		path      string
		noTimeout bool
		cancel    bool
		wantErr   error
		wantTime  time.Duration
	}{
		{name: "control default", path: "/v1/status", wantErr: context.DeadlineExceeded, wantTime: 10 * time.Second},
		{name: "slow find", path: "/v1/find", noTimeout: true, wantTime: 11 * time.Second},
		{name: "slow draft", path: "/v1/rules/draft", noTimeout: true, wantTime: 11 * time.Second},
		{name: "canceled model", path: "/v1/find", noTimeout: true, cancel: true, wantErr: context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				started := make(chan struct{})
				c := New(Options{
					BaseURL: "http://daemon",
					Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
						close(started)
						select {
						case <-r.Context().Done():
							return nil, r.Context().Err()
						case <-time.After(11 * time.Second):
							return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
						}
					}),
				})
				if tc.cancel {
					go func() {
						<-started
						cancel()
					}()
				}
				start := time.Now()
				request := c.Do
				if tc.noTimeout {
					request = c.DoWithoutTimeout
				}
				resp, err := request(ctx, http.MethodPost, tc.path, nil)
				if resp != nil {
					defer resp.Body.Close()
				}
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("request error = %v, want %v", err, tc.wantErr)
				}
				if elapsed := time.Since(start); elapsed != tc.wantTime {
					t.Fatalf("request duration = %v, want %v", elapsed, tc.wantTime)
				}
			})
		})
	}
}
