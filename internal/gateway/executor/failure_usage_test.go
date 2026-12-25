package executor

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/lidessen/crabbro/internal/gateway/codec"
	"github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/gateway/ledger"
)

type usageLedgerRow struct {
	planID           string
	model            string
	status           int
	errorKind        string
	inputTokens      int64
	outputTokens     int64
	cacheReadTokens  int64
	cacheWriteTokens int64
	reasoningTokens  int64
	totalTokens      int64
	isRetry          bool
}

func readUsageLedgerRows(t *testing.T, st *ledger.Store) []usageLedgerRow {
	t.Helper()
	db, err := sql.Open("sqlite", st.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rows, err := db.Query(`
SELECT plan_id, model, status, error_kind,
       input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, reasoning_tokens, total_tokens,
       is_retry
FROM gateway_usage ORDER BY id ASC`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []usageLedgerRow
	for rows.Next() {
		var r usageLedgerRow
		var retry int
		if err := rows.Scan(
			&r.planID, &r.model, &r.status, &r.errorKind,
			&r.inputTokens, &r.outputTokens, &r.cacheReadTokens, &r.cacheWriteTokens, &r.reasoningTokens, &r.totalTokens,
			&retry,
		); err != nil {
			t.Fatal(err)
		}
		r.isRetry = retry != 0
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func openTestLedger(t *testing.T) *ledger.Store {
	t.Helper()
	st, err := ledger.Open(filepath.Join(t.TempDir(), "usage.db"), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func TestHTTPErrorBodyUsagePreservedAndRetryMarked(t *testing.T) {
	first := newTestUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		fmt.Fprint(w, `{"error":{"type":"server_error","message":"boom"},"usage":{"input_tokens":19,"output_tokens":7,"cache_read_input_tokens":4,"cache_creation_input_tokens":2,"output_tokens_details":{"thinking_tokens":3}}}`)
	})
	second := newTestUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"msg_2","type":"message","role":"assistant","model":"claude-1","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":11,"output_tokens":5}}`)
	})
	exec, snap := newExecutorFixture(t, first, second)
	st := openTestLedger(t)
	exec.Ledger = st

	rec := serveAnthropic(t, exec, snap, `{"model":"coding-main","messages":[]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}

	rows := readUsageLedgerRows(t, st)
	if len(rows) != 2 {
		t.Fatalf("got %d rows, want 2: %+v", len(rows), rows)
	}
	wantFirst := usageLedgerRow{
		planID: "plan-0", model: "claude-0", status: http.StatusInternalServerError, errorKind: ErrKindUpstreamUnavailable,
		inputTokens: 19, outputTokens: 7, cacheReadTokens: 4, cacheWriteTokens: 2, reasoningTokens: 3, totalTokens: 35,
		isRetry: false,
	}
	wantSecond := usageLedgerRow{
		planID: "plan-1", model: "claude-1", status: http.StatusOK, errorKind: "",
		inputTokens: 11, outputTokens: 5, totalTokens: 16,
		isRetry: true,
	}
	if rows[0] != wantFirst {
		t.Fatalf("row[0] = %+v, want %+v", rows[0], wantFirst)
	}
	if rows[1] != wantSecond {
		t.Fatalf("row[1] = %+v, want %+v", rows[1], wantSecond)
	}
}

func TestHTTPErrorSSEBodyUsagePreserved(t *testing.T) {
	first := newTestUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusBadGateway)
		fmt.Fprint(w, "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\",\"message\":\"busy\"},\"usage\":{\"input_tokens\":13,\"output_tokens\":2}}\n\n")
	})
	exec, snap := newExecutorFixture(t, first)
	st := openTestLedger(t)
	exec.Ledger = st

	rec := serveAnthropic(t, exec, snap, `{"model":"coding-main","stream":true,"messages":[]}`)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status = %d", rec.Code)
	}
	rows := readUsageLedgerRows(t, st)
	if len(rows) != 1 {
		t.Fatalf("got %d rows, want 1: %+v", len(rows), rows)
	}
	if rows[0].status != http.StatusBadGateway || rows[0].inputTokens != 13 || rows[0].outputTokens != 2 || rows[0].totalTokens != 15 || rows[0].isRetry {
		t.Fatalf("row[0] = %+v", rows[0])
	}
}

func TestFirstFrameSSEErrorUsageAndStatusAndRetry(t *testing.T) {
	cases := []struct {
		name       string
		sseBody    string
		wantStatus int
		wantKind   string
		wantIn     int64
		wantOut    int64
	}{
		{
			name:       "rate limit stays 429",
			sseBody:    "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"rate_limit_error\",\"message\":\"slow down\"},\"usage\":{\"input_tokens\":10,\"output_tokens\":1}}\n\n",
			wantStatus: http.StatusTooManyRequests,
			wantKind:   ErrKindRateLimit,
			wantIn:     10,
			wantOut:    1,
		},
		{
			name:       "overloaded uses 502",
			sseBody:    "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\",\"message\":\"busy\"},\"usage\":{\"input_tokens\":21,\"output_tokens\":4}}\n\n",
			wantStatus: http.StatusBadGateway,
			wantKind:   ErrKindUpstreamUnavailable,
			wantIn:     21,
			wantOut:    4,
		},
		{
			name:       "quota exhausted uses 402",
			sseBody:    "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"rate_limit_error\",\"message\":\"insufficient credits\"},\"usage\":{\"input_tokens\":8,\"output_tokens\":0}}\n\n",
			wantStatus: http.StatusPaymentRequired,
			wantKind:   ErrKindQuotaExhausted,
			wantIn:     8,
			wantOut:    0,
		},
		{
			name:       "auth error uses 401",
			sseBody:    "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"authentication_error\",\"message\":\"bad key\"}}\n\n",
			wantStatus: http.StatusUnauthorized,
			wantKind:   ErrKindAuthError,
		},
		{
			name:       "model not found uses 404",
			sseBody:    "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"model_not_found\",\"message\":\"missing\"}}\n\n",
			wantStatus: http.StatusNotFound,
			wantKind:   ErrKindModelUnavailable,
		},
		{
			name:       "context overflow uses 400",
			sseBody:    "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"invalid_request_error\",\"message\":\"prompt is too long\"}}\n\n",
			wantStatus: http.StatusBadRequest,
			wantKind:   ErrKindContextOverflow,
		},
		{
			name:       "empty stream uses 502",
			sseBody:    "",
			wantStatus: http.StatusBadGateway,
			wantKind:   ErrKindUpstreamUnavailable,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			first := newTestUpstream(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, tc.sseBody)
			})
			second := newTestUpstream(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_2\",\"usage\":{\"input_tokens\":9,\"output_tokens\":0}}}\n\nevent: message_delta\ndata: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":6}}\n\n")
			})
			exec, snap := newExecutorFixture(t, first, second)
			if tc.wantKind == ErrKindContextOverflow {
				snap.Plans["plan-1"].Models["claude-1"].ContextWindow = 400000
			}
			st := openTestLedger(t)
			exec.Ledger = st

			req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"coding-main","stream":true,"messages":[]}`))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			exec.ServeHTTP(rec, req, snap, codec.IngressInfo{
				Protocol:       config.ProtocolAnthropic,
				Family:         config.FamilyGenerative,
				Action:         "messages",
				RequestedModel: "coding-main",
				Stream:         true,
			}, []byte(`{"model":"coding-main","stream":true,"messages":[]}`))

			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
			}
			rows := readUsageLedgerRows(t, st)
			if len(rows) != 2 {
				t.Fatalf("got %d rows, want 2: %+v", len(rows), rows)
			}
			if rows[0].status != tc.wantStatus || rows[0].errorKind != tc.wantKind {
				t.Fatalf("row[0] status/kind = %d/%q, want %d/%q", rows[0].status, rows[0].errorKind, tc.wantStatus, tc.wantKind)
			}
			if rows[0].inputTokens != tc.wantIn || rows[0].outputTokens != tc.wantOut || rows[0].totalTokens != tc.wantIn+tc.wantOut || rows[0].isRetry {
				t.Fatalf("row[0] = %+v, want in=%d out=%d isRetry=false", rows[0], tc.wantIn, tc.wantOut)
			}
			if rows[1].status != http.StatusOK || rows[1].inputTokens != 9 || rows[1].outputTokens != 6 || rows[1].totalTokens != 15 || !rows[1].isRetry {
				t.Fatalf("row[1] = %+v, want 200 in=9 out=6 isRetry=true", rows[1])
			}
		})
	}
}

func TestFirstFrameSSECancelRecordsLedgerRowWithUsageWithoutCooldown(t *testing.T) {
	exec, snap := newExecutorFixture(t, newTestUpstream(t, http.NotFound))
	st := openTestLedger(t)
	exec.Ledger = st

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	const firstEvent = "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"usage\":{\"input_tokens\":42,\"output_tokens\":3,\"cache_read_input_tokens\":5}}}\n\n"
	exec.roundTrip = func(*http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"text/event-stream"}},
			Body: io.NopCloser(streamReaderFunc(func(p []byte) (int, error) {
				// Cancel right as the first substantive SSE event is delivered.
				cancel()
				return copy(p, firstEvent), nil
			})),
		}, nil
	}

	const body = `{"model":"coding-main","stream":true,"messages":[]}`
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body)).WithContext(ctx)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	exec.ServeHTTP(rec, req, snap, codec.IngressInfo{
		Protocol:       config.ProtocolAnthropic,
		Family:         config.FamilyGenerative,
		Action:         "messages",
		RequestedModel: "coding-main",
		Stream:         true,
	}, []byte(body))

	rows := readUsageLedgerRows(t, st)
	if len(rows) != 1 {
		t.Fatalf("got %d rows, want 1: %+v", len(rows), rows)
	}
	want := usageLedgerRow{
		planID: "plan-0", model: "claude-0", status: statusClientClosedRequest, errorKind: clientCanceled,
		inputTokens: 42, outputTokens: 3, cacheReadTokens: 5, totalTokens: 50,
		isRetry: false,
	}
	if rows[0] != want {
		t.Fatalf("row[0] = %+v, want %+v", rows[0], want)
	}
	if cooling, _, _ := exec.Router.Health.IsPlanCooling("plan-0", time.Now()); cooling {
		t.Fatal("client cancel after first SSE event must not cool plan health")
	}
}

func TestFirstFrameSSEErrorResponsesFailedUsagePreserved(t *testing.T) {
	first := newTestUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "event: response.failed\ndata: {\"type\":\"response.failed\",\"response\":{\"status\":\"failed\",\"error\":{\"code\":\"server_error\",\"message\":\"upstream failed\"},\"usage\":{\"input_tokens\":30,\"output_tokens\":10,\"input_tokens_details\":{\"cached_tokens\":6},\"output_tokens_details\":{\"reasoning_tokens\":4}}}}\n\n")
	})
	exec, snap := newExecutorFixture(t, first)
	snap.Plans["plan-0"].Endpoints = map[string]*config.EndpointSpec{
		config.ProtocolOpenAIResponses: {BaseURL: first.server.URL},
	}
	snap.Routes[0].Match.Protocols = []string{config.ProtocolOpenAIResponses}
	st := openTestLedger(t)
	exec.Ledger = st

	const body = `{"model":"coding-main","stream":true,"input":"hi"}`
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	exec.ServeHTTP(rec, req, snap, codec.IngressInfo{
		Protocol:       config.ProtocolOpenAIResponses,
		Family:         config.FamilyGenerative,
		Action:         "responses",
		RequestedModel: "coding-main",
		Stream:         true,
	}, []byte(body))

	rows := readUsageLedgerRows(t, st)
	if len(rows) != 1 {
		t.Fatalf("got %d rows, want 1: %+v", len(rows), rows)
	}
	want := usageLedgerRow{
		planID: "plan-0", model: "claude-0", status: http.StatusBadGateway, errorKind: ErrKindUpstreamUnavailable,
		// OpenAI Responses reports cached_tokens within input_tokens (24+6=30)
		// and reasoning_tokens within output_tokens (10), so total_tokens is 40.
		inputTokens: 24, outputTokens: 10, cacheReadTokens: 6, reasoningTokens: 4, totalTokens: 40,
		isRetry: false,
	}
	if rows[0] != want {
		t.Fatalf("row[0] = %+v, want %+v", rows[0], want)
	}
}

func TestResponsesStreamSuccessLedgerExcludesDoubleCountedReasoning(t *testing.T) {
	first := newTestUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_1\",\"status\":\"completed\",\"output\":[],\"usage\":{\"input_tokens\":30,\"output_tokens\":10,\"input_tokens_details\":{\"cached_tokens\":6},\"output_tokens_details\":{\"reasoning_tokens\":4}}}}\n\n")
	})
	exec, snap := newExecutorFixture(t, first)
	snap.Plans["plan-0"].Endpoints = map[string]*config.EndpointSpec{
		config.ProtocolOpenAIResponses: {BaseURL: first.server.URL},
	}
	snap.Routes[0].Match.Protocols = []string{config.ProtocolOpenAIResponses}
	st := openTestLedger(t)
	exec.Ledger = st

	const body = `{"model":"coding-main","stream":true,"input":"hi"}`
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	exec.ServeHTTP(rec, req, snap, codec.IngressInfo{
		Protocol:       config.ProtocolOpenAIResponses,
		Family:         config.FamilyGenerative,
		Action:         "responses",
		RequestedModel: "coding-main",
		Stream:         true,
	}, []byte(body))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	rows := readUsageLedgerRows(t, st)
	if len(rows) != 1 {
		t.Fatalf("got %d rows, want 1: %+v", len(rows), rows)
	}
	want := usageLedgerRow{
		planID: "plan-0", model: "claude-0", status: http.StatusOK,
		inputTokens: 24, outputTokens: 10, cacheReadTokens: 6, reasoningTokens: 4, totalTokens: 40,
		isRetry: false,
	}
	if rows[0] != want {
		t.Fatalf("row[0] = %+v, want %+v", rows[0], want)
	}
}
