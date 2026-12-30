package executor

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lidessen/crabbro/internal/gateway/codec"
	"github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/gateway/ledger"
)

const chatStreamDelta = "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"[DONE]\"}}]}\n\n"
const chatStreamDone = "data: [DONE]\n\n"

func newChatStreamFixture(t *testing.T) (*Executor, *config.Snapshot) {
	t.Helper()
	exec, snap, _, _ := newChatStreamPlansFixture(t, 1)
	return exec, snap
}

func newChatStreamPlansFixture(t *testing.T, count int) (*Executor, *config.Snapshot, *testUpstream, *testUpstream) {
	t.Helper()
	upstreams := make([]*testUpstream, count)
	for i := range upstreams {
		upstreams[i] = newTestUpstream(t, http.NotFound)
	}
	exec, snap := newExecutorFixture(t, upstreams...)
	for _, plan := range snap.Plans {
		plan.Endpoints = map[string]*config.EndpointSpec{
			config.ProtocolOpenAIChat: {BaseURL: plan.Endpoints[config.ProtocolAnthropic].BaseURL},
		}
	}
	snap.Routes[0].Match.Protocols = []string{config.ProtocolOpenAIChat}
	var second *testUpstream
	if count > 1 {
		second = upstreams[1]
	}
	return exec, snap, upstreams[0], second
}

func serveChatStream(exec *Executor, snap *config.Snapshot, ctx context.Context, w http.ResponseWriter) {
	serveChatStreamModel(exec, snap, ctx, w, "coding-main")
}

func serveChatStreamModel(exec *Executor, snap *config.Snapshot, ctx context.Context, w http.ResponseWriter, model string) {
	body := fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":"hello"}],"stream":true}`, model)
	r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body)).WithContext(ctx)
	exec.ServeHTTP(w, r, snap, codec.IngressInfo{
		Protocol:       config.ProtocolOpenAIChat,
		Family:         config.FamilyGenerative,
		Action:         "chat/completions",
		RequestedModel: model,
		Stream:         true,
	}, []byte(body))
}

func chatStreamResponse(body io.Reader) *http.Response {
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"text/event-stream"}},
		Body:       io.NopCloser(body),
	}
}

type streamReaderFunc func([]byte) (int, error)

func (f streamReaderFunc) Read(p []byte) (int, error) { return f(p) }

type cancelingStreamWriter struct {
	*httptest.ResponseRecorder
	cancel    context.CancelFunc
	marker    string
	triggered bool
}

func (w *cancelingStreamWriter) Write(p []byte) (int, error) {
	n, err := w.ResponseRecorder.Write(p)
	if !w.triggered && strings.Contains(w.Body.String(), w.marker) {
		w.triggered = true
		w.cancel()
	}
	return n, err
}

type failingStreamWriter struct{ *httptest.ResponseRecorder }

func (w *failingStreamWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestChatStreamStopsAtDoneBeforeClientCancellation(t *testing.T) {
	exec, snap := newChatStreamFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	const usage = "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":5}}\n\n"
	const stream = chatStreamDelta + usage + chatStreamDone
	hits := 0
	readAfterDone := false
	exec.roundTrip = func(r *http.Request) (*http.Response, error) {
		hits++
		return chatStreamResponse(io.MultiReader(
			strings.NewReader(stream+": trailing bytes\n\n"),
			streamReaderFunc(func([]byte) (int, error) {
				readAfterDone = true
				if err := r.Context().Err(); err != nil {
					return 0, err
				}
				return 0, io.ErrUnexpectedEOF
			}),
		)), nil
	}
	first := &cancelingStreamWriter{ResponseRecorder: httptest.NewRecorder(), cancel: cancel, marker: chatStreamDone}
	serveChatStream(exec, snap, ctx, first)
	second := httptest.NewRecorder()
	serveChatStream(exec, snap, t.Context(), second)
	for _, rec := range []*httptest.ResponseRecorder{first.ResponseRecorder, second} {
		if rec.Code != http.StatusOK || rec.Body.String() != stream {
			t.Fatalf("status=%d, body=%q", rec.Code, rec.Body.String())
		}
	}
	if readAfterDone || hits != 2 || ctx.Err() != context.Canceled {
		t.Fatalf("read after DONE=%v, upstream hits=%d, client context error=%v", readAfterDone, hits, ctx.Err())
	}
}

func TestChatStreamFailureOnlyCoolsPlanForUpstreamReadError(t *testing.T) {
	for _, tc := range []struct {
		name      string
		writer    func(*httptest.ResponseRecorder, context.CancelFunc) http.ResponseWriter
		wantCool  bool
		wantError bool
	}{
		{name: "client canceled", writer: func(rec *httptest.ResponseRecorder, cancel context.CancelFunc) http.ResponseWriter {
			return &cancelingStreamWriter{ResponseRecorder: rec, cancel: cancel, marker: chatStreamDelta}
		}},
		{name: "downstream write failed", writer: func(rec *httptest.ResponseRecorder, _ context.CancelFunc) http.ResponseWriter {
			return &failingStreamWriter{rec}
		}},
		{name: "upstream read failed", wantCool: true, wantError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			exec, snap, _, _ := newChatStreamPlansFixture(t, 2)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			exec.roundTrip = func(r *http.Request) (*http.Response, error) {
				return chatStreamResponse(io.MultiReader(
					strings.NewReader(chatStreamDelta),
					streamReaderFunc(func([]byte) (int, error) {
						if err := r.Context().Err(); err != nil {
							return 0, err
						}
						return 0, io.ErrUnexpectedEOF
					}),
				)), nil
			}
			rec := httptest.NewRecorder()
			var w http.ResponseWriter = rec
			if tc.writer != nil {
				w = tc.writer(rec, cancel)
			}
			serveChatStream(exec, snap, ctx, w)
			cooling, _, _ := exec.Router.Health.IsPlanCooling("plan-0", time.Now())
			gotError := strings.Contains(rec.Body.String(), "upstream_stream_error")
			if rec.Code != http.StatusOK || cooling != tc.wantCool || gotError != tc.wantError {
				t.Fatalf("status=%d, cooling=%v, body=%q", rec.Code, cooling, rec.Body.String())
			}
		})
	}
}

func TestMidStreamDropDoesNotSelfLockSoleCandidate(t *testing.T) {
	for _, tc := range []struct {
		name      string
		model     string
		wantRoute string
	}{
		{name: "single candidate route", model: "coding-main", wantRoute: "coding"},
		{name: "direct route", model: "plan-0/claude-0", wantRoute: "direct:plan-0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			exec, snap := newChatStreamFixture(t)
			var calls atomic.Int32
			exec.roundTrip = func(*http.Request) (*http.Response, error) {
				if calls.Add(1) == 1 {
					return chatStreamResponse(io.MultiReader(
						strings.NewReader(chatStreamDelta),
						streamReaderFunc(func([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }),
					)), nil
				}
				return chatStreamResponse(strings.NewReader(chatStreamDelta + chatStreamDone)), nil
			}
			first := httptest.NewRecorder()
			serveChatStreamModel(exec, snap, t.Context(), first, tc.model)
			if first.Code != http.StatusOK || !strings.Contains(first.Body.String(), "upstream_stream_error") {
				t.Fatalf("first status=%d body=%q", first.Code, first.Body.String())
			}
			now := time.Now()
			if cooling, _, _ := exec.Router.Health.IsPlanCooling("plan-0", now); cooling {
				t.Fatal("sole candidate plan was cooled by its own mid-stream drop")
			}
			if cooling := exec.Router.Health.IsModelCooling("plan-0", "claude-0", now); cooling {
				t.Fatal("sole candidate model was cooled by its own mid-stream drop")
			}
			second := httptest.NewRecorder()
			serveChatStreamModel(exec, snap, t.Context(), second, tc.model)
			if second.Code != http.StatusOK || second.Body.String() != chatStreamDelta+chatStreamDone {
				t.Fatalf("follow-up status=%d body=%q", second.Code, second.Body.String())
			}
			if got := second.Header().Get("X-Crabbro-Route"); got != tc.wantRoute {
				t.Fatalf("follow-up route = %q, want %q", got, tc.wantRoute)
			}
			if calls.Load() != 2 {
				t.Fatalf("upstream calls = %d, want 2", calls.Load())
			}
		})
	}
}

func TestMidStreamDropCoolsPlanWhenAlternateCandidateExists(t *testing.T) {
	exec, snap, firstUpstream, secondUpstream := newChatStreamPlansFixture(t, 2)
	var calls atomic.Int32
	exec.roundTrip = func(r *http.Request) (*http.Response, error) {
		if calls.Add(1) == 1 {
			if !strings.HasPrefix(r.URL.String(), firstUpstream.server.URL) {
				t.Fatalf("first attempt hit %s, want %s", r.URL, firstUpstream.server.URL)
			}
			return chatStreamResponse(io.MultiReader(
				strings.NewReader(chatStreamDelta),
				streamReaderFunc(func([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }),
			)), nil
		}
		if !strings.HasPrefix(r.URL.String(), secondUpstream.server.URL) {
			t.Fatalf("second attempt hit %s, want %s", r.URL, secondUpstream.server.URL)
		}
		return chatStreamResponse(strings.NewReader(chatStreamDelta + chatStreamDone)), nil
	}
	first := httptest.NewRecorder()
	serveChatStream(exec, snap, t.Context(), first)
	if first.Code != http.StatusOK || !strings.Contains(first.Body.String(), "upstream_stream_error") {
		t.Fatalf("first status=%d body=%q", first.Code, first.Body.String())
	}
	if cooling, _, _ := exec.Router.Health.IsPlanCooling("plan-0", time.Now()); !cooling {
		t.Fatal("multi-candidate route did not cool the plan after a mid-stream drop")
	}
	second := httptest.NewRecorder()
	serveChatStream(exec, snap, t.Context(), second)
	if second.Code != http.StatusOK || second.Body.String() != chatStreamDelta+chatStreamDone {
		t.Fatalf("follow-up status=%d body=%q", second.Code, second.Body.String())
	}
	if got := second.Header().Get("X-Crabbro-Plan"); got != "plan-1" {
		t.Fatalf("follow-up plan = %q, want plan-1", got)
	}
	if calls.Load() != 2 {
		t.Fatalf("upstream calls = %d, want 2", calls.Load())
	}
}

func TestChatStreamDoesNotDuplicateForwardedUpstreamErrorAfterTransportError(t *testing.T) {
	exec, snap := newChatStreamFixture(t)
	const upstreamError = "data: {\"error\":{\"type\":\"upstream_error\",\"message\":\"upstream boom\"}}\n\n"
	const stream = chatStreamDelta + upstreamError
	exec.roundTrip = func(*http.Request) (*http.Response, error) {
		return chatStreamResponse(io.MultiReader(
			strings.NewReader(stream),
			streamReaderFunc(func([]byte) (int, error) {
				return 0, io.ErrUnexpectedEOF
			}),
		)), nil
	}
	rec := httptest.NewRecorder()
	serveChatStream(exec, snap, t.Context(), rec)
	body := rec.Body.String()
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%q", rec.Code, body)
	}
	if strings.Contains(body, "upstream_stream_error") || strings.Count(body, `"type":"upstream_error"`) != 1 {
		t.Fatalf("duplicate terminal error frame after forwarded upstream error: %q", body)
	}
	if body != stream {
		t.Fatalf("body=%q want %q", body, stream)
	}
}

func TestChatStreamIDWriter(t *testing.T) {
	for _, tc := range []struct {
		name   string
		writes []string
		want   string
	}{
		{name: "mixed", writes: []string{"data: {\"id\":\"id-a\"}\n\ndata: {\"id\":\"id-b\"}\n\ndata: {\"id\":\"id-a\"}\n\ndata: [DONE]\n\n"}, want: "data: {\"id\":\"id-a\"}\n\ndata: {\"id\":\"id-a\"}\n\ndata: {\"id\":\"id-a\"}\n\ndata: [DONE]\n\n"},
		{name: "consistent", writes: []string{"data: { \"id\": \"id-a\" }\r\n\ndata: {\"id\":\"id-a\"}\n"}, want: "data: { \"id\": \"id-a\" }\r\n\ndata: {\"id\":\"id-a\"}\n"},
		{name: "split and partial", writes: []string{"data: {\"id\":\"id-", "a\"}\n: comment\nevent: x\ndata: {\"id\":\"id-", "b\"}"}, want: "data: {\"id\":\"id-a\"}\n: comment\nevent: x\ndata: {\"id\":\"id-a\"}"},
		{name: "untouched", writes: []string{"data: [DONE]\ndata: bad\ndata: {}\ndata: {\"id\":\"\"}\ndata: {\"id\":42}\nretry: 1\n"}, want: "data: [DONE]\ndata: bad\ndata: {}\ndata: {\"id\":\"\"}\ndata: {\"id\":42}\nretry: 1\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out strings.Builder
			w := &chatStreamIDWriter{w: &out}
			for _, part := range tc.writes {
				if n, err := w.Write([]byte(part)); err != nil || n != len(part) {
					t.Fatalf("Write = %d, %v", n, err)
				}
			}
			if err := w.Close(); err != nil {
				t.Fatal(err)
			}
			if out.String() != tc.want {
				t.Fatalf("got %q, want %q", out.String(), tc.want)
			}
		})
	}
}

func TestChatStreamIDWriterPreservesContent(t *testing.T) {
	var out strings.Builder
	w := &chatStreamIDWriter{w: &out}
	input := "data: {\"id\":\"id-a\"}\n" + `data: {"id":"id-b","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"content":"a < b && c > d"}}]}` + "\n"
	if _, err := w.Write([]byte(input)); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(out.String(), "\n")
	if len(lines) < 2 {
		t.Fatalf("missing rewritten line: %q", out.String())
	}
	var got, want any
	if err := json.Unmarshal([]byte(strings.TrimPrefix(lines[1], "data: ")), &got); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(`{"id":"id-a","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"content":"a < b && c > d"}}]}`), &want); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) || !strings.Contains(lines[1], "a < b && c > d") || strings.Contains(lines[1], `\u003c`) || strings.Contains(lines[1], `\u003e`) || strings.Contains(lines[1], `\u0026`) {
		t.Fatalf("unexpected rewritten chunk: %s", lines[1])
	}
}

func TestChatStreamIDWriterOverflowRecovery(t *testing.T) {
	var out strings.Builder
	w := &chatStreamIDWriter{w: &out, maxPartial: 64}
	first := "data: {\"id\":\"id-a\"}\n"
	oversized := strings.Repeat("x", 100)
	for _, part := range []string{first, oversized[:40], oversized[40:], "more", "\ndata: {\"id\":\"id-b\"}\n"} {
		if n, err := w.Write([]byte(part)); err != nil || n != len(part) {
			t.Fatalf("Write = %d, %v", n, err)
		}
		if len(w.partial) > w.maxPartial {
			t.Fatalf("partial buffer exceeds limit: %d", len(w.partial))
		}
		if part == oversized[40:] && (out.String() != first+oversized || !w.overflow) {
			t.Fatalf("oversized line was not passed through: %q", out.String())
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	want := first + oversized + "more\ndata: {\"id\":\"id-a\"}\n"
	if out.String() != want {
		t.Fatalf("got %q, want %q", out.String(), want)
	}
}

func TestStreamIDNormalizationProtocol(t *testing.T) {
	const input = "data: {\"id\":\"id-a\"}\n\ndata: {\"id\":\"id-b\"}\n\n"
	for _, proto := range []string{config.ProtocolOpenAIChat, config.ProtocolAnthropic} {
		t.Run(proto, func(t *testing.T) {
			upstream := newTestUpstream(t, http.NotFound)
			exec, snap := newExecutorFixture(t, upstream)
			if proto == config.ProtocolOpenAIChat {
				snap.Plans["plan-0"].Endpoints = map[string]*config.EndpointSpec{proto: {BaseURL: upstream.server.URL}}
				snap.Routes[0].Match.Protocols = []string{proto}
			}
			exec.roundTrip = func(*http.Request) (*http.Response, error) { return chatStreamResponse(strings.NewReader(input)), nil }
			rec := httptest.NewRecorder()
			body := `{"model":"coding-main","messages":[{"role":"user","content":"hello"}],"stream":true}`
			req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
			exec.ServeHTTP(rec, req, snap, codec.IngressInfo{Protocol: proto, Family: config.FamilyGenerative, Action: "messages", RequestedModel: "coding-main", Stream: true}, []byte(body))
			want := input
			if proto == config.ProtocolOpenAIChat {
				want = strings.Replace(input, "id-b", "id-a", 1)
			}
			if rec.Body.String() != want {
				t.Fatalf("got %q, want %q", rec.Body.String(), want)
			}
		})
	}
}

func TestChatStreamIdleTimeout(t *testing.T) {
	for _, committed := range []bool{false, true} {
		name := "before first event"
		if committed {
			name = "after commit"
		}
		t.Run(name, func(t *testing.T) {
			exec, snap, _, _ := newChatStreamPlansFixture(t, 2)
			for _, plan := range snap.Plans {
				plan.Timeout.Idle = "50ms"
			}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			rec := httptest.NewRecorder()
			exec.roundTrip = func(r *http.Request) (*http.Response, error) {
				var prefix string
				if committed {
					prefix = chatStreamDelta
				}
				return chatStreamResponse(io.MultiReader(strings.NewReader(prefix),
					streamReaderFunc(func([]byte) (int, error) {
						if committed && (!rec.Flushed || !strings.Contains(rec.Body.String(), chatStreamDelta)) {
							t.Error("first delta was not flushed before waiting for more upstream bytes")
						}
						<-r.Context().Done()
						return 0, r.Context().Err()
					}),
				)), nil
			}
			serveChatStream(exec, snap, ctx, rec)
			if ctx.Err() != nil {
				t.Fatal("stream stalled until client deadline")
			}
			if cooling, _, _ := exec.Router.Health.IsPlanCooling("plan-0", time.Now()); !cooling {
				t.Fatal("idle stream did not cool upstream")
			}
			if committed && (rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "upstream_stream_error")) {
				t.Fatalf("status=%d body=%q", rec.Code, rec.Body.String())
			}
			if !committed && rec.Code < 500 {
				t.Fatalf("status=%d body=%q", rec.Code, rec.Body.String())
			}
		})
	}
}

const (
	anthropicStreamUsage = "event: message_start\n" +
		"data: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"model\":\"claude-0\",\"usage\":{\"input_tokens\":11,\"output_tokens\":5,\"cache_read_input_tokens\":7,\"cache_creation_input_tokens\":3,\"output_tokens_details\":{\"thinking_tokens\":2}}}}\n\n"
	anthropicStreamText = "event: content_block_start\n" +
		"data: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n" +
		"event: content_block_delta\n" +
		"data: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"hi\"}}\n\n"
	anthropicStreamError = "event: error\n" +
		"data: {\"type\":\"error\",\"error\":{\"type\":\"rate_limit_error\",\"message\":\"slow down\"}}\n\n"
)

func serveAnthropicStream(exec *Executor, snap *config.Snapshot, ctx context.Context, w http.ResponseWriter) {
	const body = `{"model":"coding-main","messages":[{"role":"user","content":"hello"}],"stream":true}`
	r := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body)).WithContext(ctx)
	exec.ServeHTTP(w, r, snap, codec.IngressInfo{
		Protocol:       config.ProtocolAnthropic,
		Family:         config.FamilyGenerative,
		Action:         "messages",
		RequestedModel: "coding-main",
		Stream:         true,
	}, []byte(body))
}

func newStreamPathFixture(t *testing.T, ingressProto string) (*Executor, *config.Snapshot) {
	t.Helper()
	upstream := newTestUpstream(t, http.NotFound)
	exec, snap := newExecutorFixture(t, upstream)
	if ingressProto != config.ProtocolAnthropic {
		snap.Routes[0].Match.Protocols = []string{ingressProto}
	}
	return exec, snap
}

func blockingStreamReader(r *http.Request) io.Reader {
	return streamReaderFunc(func([]byte) (int, error) {
		<-r.Context().Done()
		return 0, r.Context().Err()
	})
}

type markerFailingWriter struct {
	*httptest.ResponseRecorder
	marker string
}

func (w *markerFailingWriter) Write(p []byte) (int, error) {
	if strings.Contains(string(p), w.marker) {
		return 0, io.ErrClosedPipe
	}
	return w.ResponseRecorder.Write(p)
}

func TestChatStreamFailureRecordsCapturedUsage(t *testing.T) {
	const (
		wantInput      int64 = 11
		wantOutput     int64 = 5
		wantCacheRead  int64 = 7
		wantCacheWrite int64 = 3
		wantReasoning  int64 = 2
	)
	wantTotal := wantInput + wantOutput + wantCacheRead + wantCacheWrite + wantReasoning

	paths := []struct {
		name            string
		ingressProto    string
		serve           func(*Executor, *config.Snapshot, context.Context, http.ResponseWriter)
		cancelMarker    string
		writeFailMarker string
	}{
		{
			name:            "fast",
			ingressProto:    config.ProtocolAnthropic,
			serve:           serveAnthropicStream,
			cancelMarker:    `"input_tokens":11`,
			writeFailMarker: `"text":"hi"`,
		},
		{
			name:            "ir",
			ingressProto:    config.ProtocolOpenAIChat,
			serve:           serveChatStream,
			cancelMarker:    `"role":"assistant"`,
			writeFailMarker: `"content":"hi"`,
		},
	}
	modes := []struct {
		name          string
		wantErrorKind string
		wantStatus    int
	}{
		{name: "client_canceled", wantErrorKind: clientCanceled, wantStatus: statusClientClosedRequest},
		{name: "downstream_stream", wantErrorKind: "downstream_stream", wantStatus: http.StatusBadGateway},
		{name: "idle_timeout", wantErrorKind: "upstream_stream", wantStatus: http.StatusBadGateway},
		{name: "rate_limit", wantErrorKind: ErrKindRateLimit, wantStatus: http.StatusTooManyRequests},
		{name: "quota_exhausted", wantErrorKind: ErrKindQuotaExhausted, wantStatus: http.StatusPaymentRequired},
	}

	for _, path := range paths {
		for _, mode := range modes {
			t.Run(path.name+"/"+mode.name, func(t *testing.T) {
				exec, snap := newStreamPathFixture(t, path.ingressProto)
				st, err := ledger.Open(filepath.Join(t.TempDir(), "usage.db"), time.Hour)
				if err != nil {
					t.Fatal(err)
				}
				defer st.Close()
				exec.Ledger = st

				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				rec := httptest.NewRecorder()
				var w http.ResponseWriter = rec
				switch mode.name {
				case "client_canceled":
					w = &cancelingStreamWriter{ResponseRecorder: rec, cancel: cancel, marker: path.cancelMarker}
					exec.roundTrip = func(r *http.Request) (*http.Response, error) {
						return chatStreamResponse(io.MultiReader(strings.NewReader(anthropicStreamUsage), blockingStreamReader(r))), nil
					}
				case "downstream_stream":
					w = &markerFailingWriter{ResponseRecorder: rec, marker: path.writeFailMarker}
					exec.roundTrip = func(*http.Request) (*http.Response, error) {
						return chatStreamResponse(strings.NewReader(anthropicStreamUsage + anthropicStreamText)), nil
					}
				case "idle_timeout":
					snap.Plans["plan-0"].Timeout.Idle = "50ms"
					idleCtx, idleCancel := context.WithTimeout(t.Context(), 5*time.Second)
					defer idleCancel()
					ctx = idleCtx
					exec.roundTrip = func(r *http.Request) (*http.Response, error) {
						return chatStreamResponse(io.MultiReader(strings.NewReader(anthropicStreamUsage), blockingStreamReader(r))), nil
					}
				case "rate_limit", "quota_exhausted":
					frame := anthropicStreamError
					if mode.name == "quota_exhausted" {
						frame = strings.Replace(frame, "slow down", "insufficient credits", 1)
					}
					exec.roundTrip = func(*http.Request) (*http.Response, error) {
						return chatStreamResponse(strings.NewReader(anthropicStreamUsage + anthropicStreamText + frame)), nil
					}
				}

				since := time.Now().Add(-time.Second)
				path.serve(exec, snap, ctx, w)
				until := time.Now().Add(time.Second)
				if mode.name == "idle_timeout" && ctx.Err() != nil {
					t.Fatal("stream stalled until client deadline")
				}

				if mode.name == "rate_limit" || mode.name == "quota_exhausted" {
					h := exec.Router.Health
					if h.IsQuotaBlocked("plan-0", "plan-0") != (mode.name == "quota_exhausted") ||
						h.IsKeyModelCooling("plan-0", "plan-0", "claude-0", time.Now()) != (mode.name == "rate_limit") {
						t.Fatal("post-commit error applied the wrong isolation scope")
					}
					if rec.Code != http.StatusOK {
						t.Fatalf("committed response status changed to %d", rec.Code)
					}
				}

				got, err := st.Aggregate("test", since, until, "")
				if err != nil {
					t.Fatal(err)
				}
				if got.Totals.Requests != 1 || got.Totals.Retries != 0 || got.Totals.Errors != 1 {
					t.Fatalf("totals = %+v, want exactly one failed attempt row", got.Totals)
				}
				if got.Totals.InputTokens != wantInput || got.Totals.OutputTokens != wantOutput ||
					got.Totals.CacheReadTokens != wantCacheRead || got.Totals.CacheWriteTokens != wantCacheWrite ||
					got.Totals.ReasoningTokens != wantReasoning || got.Totals.TotalTokens != wantTotal {
					t.Fatalf("tokens = %+v, want input=%d output=%d cache_read=%d cache_write=%d reasoning=%d total=%d",
						got.Totals, wantInput, wantOutput, wantCacheRead, wantCacheWrite, wantReasoning, wantTotal)
				}
				attempts, err := st.RecentAttempts(context.Background(), since, until, 10)
				if err != nil {
					t.Fatal(err)
				}
				if len(attempts) != 1 {
					t.Fatalf("ledger rows = %d, want 1", len(attempts))
				}
				if attempts[0].Status != mode.wantStatus || attempts[0].ErrorKind != mode.wantErrorKind || attempts[0].OutputTokens != wantOutput {
					t.Fatalf("attempt = %+v, want status=%d error_kind=%q output_tokens=%d",
						attempts[0], mode.wantStatus, mode.wantErrorKind, wantOutput)
				}
			})
		}
	}
}
