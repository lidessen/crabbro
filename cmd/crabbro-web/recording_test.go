package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/lidessen/crabbro/pkg/client"
)

const (
	manualSession  = `{"id":"ses_1","name":"login-hunt","recording":true,"requestIds":["req_private"],"headers":{"Authorization":"private-header"},"body":"private-body","responseBody":"private-response","secret":"private-secret"}`
	scopeSession   = `{"id":"ses_2","name":"scope","recording":true}`
	stoppedSession = `{"id":"ses_1","name":"login-hunt","recording":false,"requestIds":["req_private"]}`
	recordingError = `{"error":{"message":"private-secret private-body req_private"}}`
)

func recordingBridge(handler bridgeTransport) *Bridge {
	return &Bridge{ctx: context.Background(), client: client.New(client.Options{
		BaseURL:   "http://recording.test",
		Transport: handler,
	})}
}

func assertRecordingJSON(t *testing.T, got string, err error, want string) {
	t.Helper()
	if err != nil || got != want {
		t.Fatalf("recording result = %q, %v; want %s", got, err, want)
	}
}

func assertRecordingError(t *testing.T, got string, err error) {
	t.Helper()
	if got != "" || err == nil {
		t.Fatalf("expected empty result and error, got %q, %v", got, err)
	}
	for _, sensitive := range []string{"private-", "req_private"} {
		if strings.Contains(err.Error(), sensitive) {
			t.Fatal("error exposed upstream content")
		}
	}
}

func TestRecordingState(t *testing.T) {
	for _, tc := range []struct {
		name, session, want string
	}{
		{"none", "null", `{"recording":false,"id":""}`},
		{"manual", manualSession, `{"recording":true,"id":"ses_1"}`},
		{"scope", scopeSession, `{"recording":false,"id":""}`},
		{"inactive", stoppedSession, `{"recording":false,"id":""}`},
		{"unnamed manual", `{"id":"ses_3","recording":true}`, `{"recording":true,"id":"ses_3"}`},
		{"missing ID", `{"recording":true}`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := recordingBridge(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/v1/sessions/current" {
					t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
				}
				fmt.Fprintf(w, `{"session":%s}`, tc.session)
			})
			got, err := b.RecordingState()
			if tc.want == "" {
				assertRecordingError(t, got, err)
			} else {
				assertRecordingJSON(t, got, err, tc.want)
			}
		})
	}
}

func TestStartRecording(t *testing.T) {
	for _, tc := range []struct {
		name, session string
		wantPost      bool
	}{
		{"none", "null", true},
		{"scope", scopeSession, true},
		{"inactive", stoppedSession, true},
		{"already active", manualSession, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gets, posts := 0, 0
			before := time.Now()
			b := recordingBridge(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions/current":
					gets++
					fmt.Fprintf(w, `{"session":%s}`, tc.session)
				case r.Method == http.MethodPost && r.URL.Path == "/v1/sessions":
					posts++
					var body map[string]string
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Fatal(err)
					}
					name := body["name"]
					if len(body) != 1 || (name != "Recording "+before.Format("15:04") && name != "Recording "+time.Now().Format("15:04")) {
						t.Fatalf("unexpected start body: %v", body)
					}
					w.WriteHeader(http.StatusCreated)
					fmt.Fprint(w, manualSession)
				default:
					t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
				}
			})
			got, err := b.StartRecording()
			assertRecordingJSON(t, got, err, `{"recording":true,"id":"ses_1"}`)
			wantPosts := 0
			if tc.wantPost {
				wantPosts = 1
			}
			if gets != 1 || posts != wantPosts {
				t.Fatalf("got %d reads and %d starts; want 1 and %d", gets, posts, wantPosts)
			}
		})
	}
}

func TestStopRecording(t *testing.T) {
	for _, tc := range []struct {
		name, session, id string
		wantGet, wantStop bool
	}{
		{"match", manualSession, "ses_1", true, true},
		{"empty", manualSession, "", false, false},
		{"whitespace", manualSession, " \t\n", false, false},
		{"mismatch", manualSession, "ses_other", true, false},
		{"padded", manualSession, " ses_1 ", true, false},
		{"none", "null", "ses_1", true, false},
		{"scope", scopeSession, "ses_2", true, false},
		{"inactive", stoppedSession, "ses_1", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gets, stops := 0, 0
			b := recordingBridge(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions/current":
					gets++
					fmt.Fprintf(w, `{"session":%s}`, tc.session)
				case r.Method == http.MethodPost && r.URL.Path == "/v1/sessions/ses_1/stop":
					stops++
					fmt.Fprint(w, stoppedSession)
				default:
					t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
				}
			})
			got, err := b.StopRecording(tc.id)
			if tc.wantStop {
				assertRecordingJSON(t, got, err, `{"recording":false,"id":""}`)
			} else {
				assertRecordingError(t, got, err)
			}
			if (gets == 1) != tc.wantGet || gets > 1 || (stops == 1) != tc.wantStop || stops > 1 {
				t.Fatalf("unexpected calls: %d reads, %d stops", gets, stops)
			}
		})
	}
}

func TestRecordingErrors(t *testing.T) {
	for _, tc := range []struct {
		name             string
		call             func(*Bridge) (string, error)
		current, failure string
	}{
		{"state read", (*Bridge).RecordingState, "", "/v1/sessions/current"},
		{"start read", (*Bridge).StartRecording, "", "/v1/sessions/current"},
		{"start post", (*Bridge).StartRecording, "null", "/v1/sessions"},
		{"stop read", func(b *Bridge) (string, error) { return b.StopRecording("ses_1") }, "", "/v1/sessions/current"},
		{"stop post", func(b *Bridge) (string, error) { return b.StopRecording("ses_1") }, manualSession, "/v1/sessions/ses_1/stop"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			failures := 0
			b := recordingBridge(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == tc.failure {
					failures++
					http.Error(w, recordingError, http.StatusServiceUnavailable)
				} else if r.Method == http.MethodGet && r.URL.Path == "/v1/sessions/current" && tc.current != "" {
					fmt.Fprintf(w, `{"session":%s}`, tc.current)
				} else {
					t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
				}
			})
			got, err := tc.call(b)
			assertRecordingError(t, got, err)
			if failures != 1 {
				t.Fatalf("expected one failed API request, got %d", failures)
			}
			for _, uninitialized := range []*Bridge{nil, {}, {ctx: context.Background(), client: &client.Client{}}} {
				got, err := tc.call(uninitialized)
				assertRecordingError(t, got, err)
			}
		})
	}
}

func TestRecordingUnconfirmedResponses(t *testing.T) {
	for _, tc := range []struct {
		name, current, response string
		call                    func(*Bridge) (string, error)
	}{
		{"start inactive", "null", stoppedSession, (*Bridge).StartRecording},
		{"start scope", "null", scopeSession, (*Bridge).StartRecording},
		{"start missing ID", "null", `{"recording":true}`, (*Bridge).StartRecording},
		{"stop still active", manualSession, manualSession, func(b *Bridge) (string, error) { return b.StopRecording("ses_1") }},
		{"stop missing ID", manualSession, `{}`, func(b *Bridge) (string, error) { return b.StopRecording("ses_1") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := recordingBridge(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet && r.URL.Path == "/v1/sessions/current" {
					fmt.Fprintf(w, `{"session":%s}`, tc.current)
				} else if r.Method == http.MethodPost {
					fmt.Fprint(w, tc.response)
				} else {
					t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
				}
			})
			got, err := tc.call(b)
			assertRecordingError(t, got, err)
		})
	}
}
