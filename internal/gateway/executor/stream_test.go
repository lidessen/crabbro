package executor

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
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
	cancel context.CancelFunc
	marker string
}

func (w *cancelingStreamWriter) Write(p []byte) (int, error) {
	n, err := w.ResponseRecorder.Write(p)
	if strings.Contains(string(p), w.marker) {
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
	first := &cancelingStreamWriter{httptest.NewRecorder(), cancel, chatStreamDone}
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
			return &cancelingStreamWriter{rec, cancel, chatStreamDelta}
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
