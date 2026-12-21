package executor

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/lidessen/crabbro/internal/gateway/codec"
	"github.com/lidessen/crabbro/internal/gateway/config"
)

const chatStreamDelta = "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"[DONE]\"}}]}\n\n"
const chatStreamDone = "data: [DONE]\n\n"

func newChatStreamFixture(t *testing.T) (*Executor, *config.Snapshot) {
	t.Helper()
	upstream := newTestUpstream(t, http.NotFound)
	exec, snap := newExecutorFixture(t, upstream)
	snap.Plans["plan-0"].Endpoints = map[string]*config.EndpointSpec{
		config.ProtocolOpenAIChat: {BaseURL: upstream.server.URL},
	}
	snap.Routes[0].Match.Protocols = []string{config.ProtocolOpenAIChat}
	return exec, snap
}

func serveChatStream(exec *Executor, snap *config.Snapshot, ctx context.Context, w http.ResponseWriter) {
	const body = `{"model":"coding-main","messages":[{"role":"user","content":"hello"}],"stream":true}`
	r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body)).WithContext(ctx)
	exec.ServeHTTP(w, r, snap, codec.IngressInfo{
		Protocol:       config.ProtocolOpenAIChat,
		Family:         config.FamilyGenerative,
		Action:         "chat/completions",
		RequestedModel: "coding-main",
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
			exec, snap := newChatStreamFixture(t)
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
			exec, snap := newChatStreamFixture(t)
			snap.Plans["plan-0"].Timeout.Idle = "50ms"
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
