package api

import (
	"bytes"
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lidessen/crabbro/internal/capture"
	"github.com/lidessen/crabbro/internal/inspect"
	"github.com/lidessen/crabbro/internal/ring"
	"github.com/lidessen/crabbro/internal/rule"
	"github.com/lidessen/crabbro/internal/session"
	"github.com/lidessen/crabbro/internal/shared"
)

func newScopeTestServer(t *testing.T, scopeDir string) *Server {
	t.Helper()
	hub := capture.NewEventHub()
	srv := New(
		"",
		"",
		ring.NewRequestBuffer(16),
		nil,
		hub,
		nil,
		rule.NewRuleStore(),
		rule.NewRuleEngine(),
		"127.0.0.1:0",
		nil,
	)
	srv.Sessions = session.New(64)
	srv.Inspect = inspect.NewRuntime(scopeDir)
	srv.Inspect.Scopes = srv.Sessions
	return srv
}

func decodeScopeState(t *testing.T, rec *httptest.ResponseRecorder) shared.ScopeState {
	t.Helper()
	var st shared.ScopeState
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
		t.Fatalf("decode scope state: %v (body=%q)", err, rec.Body.String())
	}
	return st
}

func TestHandleScopeGetIsReadOnly(t *testing.T) {
	scopeDir := t.TempDir()
	denyYAML := "version: 1\nid: deny\nentries:\n  - expr: host:*.analytics.example\n    action: hide\n"
	if err := os.WriteFile(filepath.Join(scopeDir, "deny.yaml"), []byte(denyYAML), 0600); err != nil {
		t.Fatal(err)
	}

	srv := newScopeTestServer(t, scopeDir)
	events := srv.EventHub.Subscribe()
	defer srv.EventHub.Unsubscribe(events)

	// GET /v1/scope with no active session must be strictly read-only.
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/scope", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /v1/scope status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	st := decodeScopeState(t, rec)
	if st.SessionID != "" || st.ImplicitSession {
		t.Fatalf("GET /v1/scope returned unexpected session state: %+v", st)
	}
	if len(st.Pick) != 0 || len(st.Omit) != 0 || len(st.Bypass) != 0 {
		t.Fatalf("GET /v1/scope expected empty session lists, got %+v", st)
	}
	if len(st.ConfigDeny) != 1 || st.ConfigDeny[0] != "host:*.analytics.example" {
		t.Fatalf("GET /v1/scope durable deny = %v, want [host:*.analytics.example]", st.ConfigDeny)
	}
	if cur := srv.Sessions.Current(); cur != nil {
		t.Fatalf("GET /v1/scope started a recording session: %+v", cur)
	}
	if list := srv.Sessions.List(); len(list) != 0 {
		t.Fatalf("GET /v1/scope created sessions: %+v", list)
	}
	if act := srv.Sessions.Activity("", 0); len(act) != 0 {
		t.Fatalf("GET /v1/scope recorded activity: %+v", act)
	}
	select {
	case ev := <-events:
		t.Fatalf("GET /v1/scope emitted unexpected event: %+v", ev)
	default:
	}

	// GET /v1/scope with an explicit recording session reports its ID without side effects.
	manual := srv.Sessions.Start("manual")
	actBefore := len(srv.Sessions.Activity("", 0))
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/scope", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /v1/scope status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	st = decodeScopeState(t, rec)
	if st.SessionID != manual.ID || st.ImplicitSession {
		t.Fatalf("GET /v1/scope with active session = %+v, want sessionId=%q implicit=false", st, manual.ID)
	}
	if len(srv.Sessions.List()) != 1 {
		t.Fatalf("GET /v1/scope changed session count: %+v", srv.Sessions.List())
	}
	if got := len(srv.Sessions.Activity("", 0)); got != actBefore {
		t.Fatalf("GET /v1/scope appended activity: got %d, want %d", got, actBefore)
	}
}

func TestHandleScopePostCreatesImplicitSessionAndGetReflectsIt(t *testing.T) {
	srv := newScopeTestServer(t, t.TempDir())
	events := srv.EventHub.Subscribe()
	defer srv.EventHub.Unsubscribe(events)

	// Mutating POST /v1/scope still opens an implicit "scope" session when none is recording.
	postReq := httptest.NewRequest(http.MethodPost, "/v1/scope", strings.NewReader(`{"op":"pick","expr":["host:app.example"]}`))
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, postReq)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /v1/scope status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	postState := decodeScopeState(t, rec)
	if postState.SessionID == "" || !postState.ImplicitSession {
		t.Fatalf("POST /v1/scope = %+v, want implicit session", postState)
	}
	if len(postState.Pick) != 1 || postState.Pick[0] != "host:app.example" {
		t.Fatalf("POST /v1/scope pick = %v", postState.Pick)
	}
	select {
	case ev := <-events:
		if ev.Type != shared.EventScopeChanged {
			t.Fatalf("event type = %q, want %q", ev.Type, shared.EventScopeChanged)
		}
	default:
		t.Fatal("POST /v1/scope did not emit scope_changed event")
	}

	// Subsequent GET /v1/scope reflects that session without recording extra activity.
	actBefore := len(srv.Sessions.Activity("", 0))
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/scope", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /v1/scope status = %d, want 200", rec.Code)
	}
	getState := decodeScopeState(t, rec)
	if getState.SessionID != postState.SessionID || getState.ImplicitSession {
		t.Fatalf("GET /v1/scope = %+v, want sessionId=%q implicit=false", getState, postState.SessionID)
	}
	if len(getState.Pick) != 1 || getState.Pick[0] != "host:app.example" {
		t.Fatalf("GET /v1/scope pick = %v, want [host:app.example]", getState.Pick)
	}
	if got := len(srv.Sessions.Activity("", 0)); got != actBefore {
		t.Fatalf("GET /v1/scope appended activity: got %d, want %d", got, actBefore)
	}

	// After stopping the session, GET /v1/scope returns empty state and does not start another session.
	if _, err := srv.Sessions.Stop(""); err != nil {
		t.Fatal(err)
	}
	sessionsAfterStop := len(srv.Sessions.List())
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/scope", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /v1/scope after stop status = %d, want 200", rec.Code)
	}
	afterStop := decodeScopeState(t, rec)
	if afterStop.SessionID != "" || afterStop.ImplicitSession || len(afterStop.Pick) != 0 {
		t.Fatalf("GET /v1/scope after stop = %+v, want empty session state", afterStop)
	}
	if srv.Sessions.Current() != nil || len(srv.Sessions.List()) != sessionsAfterStop {
		t.Fatalf("GET /v1/scope after stop resurrected session: current=%+v count=%d", srv.Sessions.Current(), len(srv.Sessions.List()))
	}
}

func TestHandleScopeAccessLogging(t *testing.T) {
	srv := newScopeTestServer(t, t.TempDir())

	var buf bytes.Buffer
	origOut := log.Writer()
	origFlags := log.Flags()
	log.SetOutput(&buf)
	log.SetFlags(0)
	t.Cleanup(func() {
		log.SetOutput(origOut)
		log.SetFlags(origFlags)
	})

	// Fast 200 GET /v1/scope is read-only and suppressed from the access log.
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/scope", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /v1/scope status = %d, want 200", rec.Code)
	}
	if srv.Sessions.Current() != nil {
		t.Fatal("suppressed GET /v1/scope mutated session state")
	}
	if got := buf.String(); strings.Contains(got, "GET /v1/scope") {
		t.Fatalf("fast read-only GET /v1/scope should be suppressed, got log: %q", got)
	}

	// Mutating POST /v1/scope is logged in the access log.
	buf.Reset()
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/scope", strings.NewReader(`{"op":"omit","expr":["type:image"]}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /v1/scope status = %d, want 200", rec.Code)
	}
	if got := buf.String(); !strings.Contains(got, "api: POST /v1/scope 200") {
		t.Fatalf("mutating POST /v1/scope must be logged, got log: %q", got)
	}
}
