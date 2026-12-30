package gateway

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/secret"
)

func TestGatewayGzipRequestBodyDecompression(t *testing.T) {
	dir := t.TempDir()
	sec := secret.New(filepath.Join(dir, "secrets"))
	if err := sec.Set("gzip-key", "sk-gzip-test"); err != nil {
		t.Fatal(err)
	}

	type capturedRequest struct {
		path            string
		contentEncoding string
		contentLength   int64
		body            string
	}
	var mu sync.Mutex
	var captured []capturedRequest

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		captured = append(captured, capturedRequest{
			path:            r.URL.Path,
			contentEncoding: r.Header.Get("Content-Encoding"),
			contentLength:   r.ContentLength,
			body:            string(raw),
		})
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/chat/completions":
			io.WriteString(w, `{"id":"chatcmpl-1","object":"chat.completion","created":1,"model":"gpt-5","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)
		case "/v1/responses":
			io.WriteString(w, `{"id":"resp_1","object":"response","created_at":1,"status":"completed","model":"gpt-5","output":[{"id":"msg_1","type":"message","status":"completed","role":"assistant","content":[{"type":"output_text","text":"ok","annotations":[]}]}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	const maxBody = 1024
	gw, err := New(Options{
		ListenAddr:     "127.0.0.1:0",
		RootDir:        filepath.Join(dir, "gateway"),
		MaxRequestBody: maxBody,
	}, sec, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer gw.Stop()

	planYAML := fmt.Sprintf(`version: 1
id: gzip-plan
credential: gzip-key
endpoints:
  openai-chat: {baseUrl: %q}
  openai-responses: {baseUrl: %q}
models:
  gpt-5:
    tier: strong
`, upstream.URL, upstream.URL)
	routeYAML := `version: 1
id: gzip-route
family: generative
match:
  protocols: [openai-chat, openai-responses]
  models: [gzip-model]
targets:
  - plan: gzip-plan
    model: gpt-5
`
	for _, file := range []struct{ kind, id, body string }{
		{config.KindPlan, "gzip-plan", planYAML},
		{config.KindRoute, "gzip-route", routeYAML},
	} {
		if err := gw.Config.Draft(file.kind, file.id, []byte(file.body)); err != nil {
			t.Fatal(err)
		}
		if err := gw.Config.Commit(file.kind, file.id); err != nil {
			t.Fatal(err)
		}
	}

	gzipBytes := func(t *testing.T, data string) []byte {
		t.Helper()
		var buf bytes.Buffer
		zw := gzip.NewWriter(&buf)
		if _, err := zw.Write([]byte(data)); err != nil {
			t.Fatal(err)
		}
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	}

	post := func(path, body string, gz []byte, encoding string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(gz))
		req.Header.Set("Content-Type", "application/json")
		if encoding != "" {
			req.Header.Set("Content-Encoding", encoding)
		}
		rec := httptest.NewRecorder()
		gw.ServeHTTP(rec, req)
		if encoding != "" && rec.Code == http.StatusOK {
			if got := req.Header.Get("Content-Encoding"); got != "" {
				t.Errorf("request Content-Encoding not stripped: %q", got)
			}
		}
		return rec
	}

	t.Run("valid gzip on chat and responses", func(t *testing.T) {
		cases := []struct {
			path, body string
			encodings  []string
		}{
			{"/v1/chat/completions", `{"model":"gzip-model","messages":[{"role":"user","content":"hello"}]}`, []string{"gzip", " GZIP ", "Gzip"}},
			{"/v1/responses", `{"model":"gzip-model","input":"hello"}`, []string{"gzip", " GZIP ", "gzip"}},
		}
		for _, tc := range cases {
			gz := gzipBytes(t, tc.body)
			for _, enc := range tc.encodings {
				mu.Lock()
				captured = nil
				mu.Unlock()

				rec := post(tc.path, tc.body, gz, enc)
				if rec.Code != http.StatusOK {
					t.Fatalf("%s encoding %q status = %d body=%s", tc.path, enc, rec.Code, rec.Body.String())
				}
				mu.Lock()
				got := append([]capturedRequest(nil), captured...)
				mu.Unlock()
				if len(got) != 1 {
					t.Fatalf("%s encoding %q upstream calls = %d, want 1", tc.path, enc, len(got))
				}
				if got[0].contentEncoding != "" {
					t.Errorf("%s encoding %q leaked Content-Encoding %q upstream", tc.path, enc, got[0].contentEncoding)
				}
				if got[0].contentLength != int64(len(got[0].body)) {
					t.Errorf("%s encoding %q upstream Content-Length = %d, want %d", tc.path, enc, got[0].contentLength, len(got[0].body))
				}
				if !strings.Contains(got[0].body, `"hello"`) || !strings.Contains(got[0].body, `"model":"gpt-5"`) {
					t.Errorf("%s encoding %q upstream body missing decompressed payload: %q", tc.path, enc, got[0].body)
				}
			}
		}
	})

	t.Run("corrupt gzip returns 400", func(t *testing.T) {
		rec := post("/v1/chat/completions", "", []byte("not a gzip payload"), "gzip")
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("corrupt gzip status = %d, want 400 body=%s", rec.Code, rec.Body.String())
		}
	})

	t.Run("oversized decompressed body returns 413", func(t *testing.T) {
		large := `{"model":"gzip-model","messages":[{"role":"user","content":"` + strings.Repeat("a", maxBody*2) + `"}]}`
		gz := gzipBytes(t, large)
		if len(gz) > maxBody {
			t.Fatalf("test fixture compressed body %d exceeds raw limit %d", len(gz), maxBody)
		}
		rec := post("/v1/chat/completions", large, gz, "gzip")
		if rec.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("zip bomb status = %d, want 413 body=%s", rec.Code, rec.Body.String())
		}
	})
}
