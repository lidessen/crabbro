package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/andybalholm/brotli"
	"github.com/lidessen/crabbro/internal/history"
	"github.com/lidessen/crabbro/internal/secret"
	"github.com/lidessen/crabbro/internal/shared"
)

func TestRequestDetailDecodesBrotliHistory(t *testing.T) {
	store, err := history.Open(filepath.Join(t.TempDir(), "history.db"), time.Hour, 10)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	req := &shared.Request{
		ID: "req_brotli", StartedAt: time.Now(), Status: http.StatusOK,
		ResponseHeaders: shared.Headers{"content-encoding": "br", "Content-Type": "application/json"},
	}
	const body = `{"model":"example","message":"你好"}`
	compressed := compressBrotli(t, body)
	if err := store.Save(req, nil, compressed); err != nil {
		t.Fatal(err)
	}
	server := &Server{History: store}
	capture := httptest.NewRecorder()
	server.handleRequestDetail(capture, httptest.NewRequest(http.MethodGet, "/v1/requests/req_brotli?include=body", nil))
	if capture.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", capture.Code)
	}
	var detail shared.RequestDetailResponse
	if err := json.NewDecoder(capture.Body).Decode(&detail); err != nil {
		t.Fatal(err)
	}
	if detail.ResponseBody == nil || *detail.ResponseBody != body {
		t.Fatal("response preview did not return the decoded JSON")
	}
	if detail.Request.ResponseHeaders["content-encoding"] != "br" || detail.Request.ResponseBodyTruncated {
		t.Fatal("response metadata changed")
	}
	_, stored, err := store.Bodies(req.ID)
	if err != nil || !bytes.Equal(stored, compressed) {
		t.Fatal("stored response was modified")
	}
}

func TestResponseBodyPreviewBoundsDecodedText(t *testing.T) {
	body := strings.Repeat("界", shared.MaxBodySize)
	server := &Server{}
	detail := shared.RequestDetailResponse{
		Request: shared.Request{ResponseHeaders: shared.Headers{"Content-Encoding": "br"}},
	}
	server.setResponseBodyPreview(&detail, compressBrotli(t, body))
	want := body[:shared.MaxBodySize-shared.MaxBodySize%len("界")]
	if detail.ResponseBody == nil || *detail.ResponseBody != want || !detail.Request.ResponseBodyTruncated {
		t.Fatal("expected a bounded UTF-8 preview marked truncated")
	}
}

func TestResponseBodyPreviewHidesUndecodableBytes(t *testing.T) {
	server := &Server{}
	detail := shared.RequestDetailResponse{
		Request: shared.Request{ResponseHeaders: shared.Headers{"Content-Encoding": "br"}},
	}
	server.setResponseBodyPreview(&detail, []byte{0xff})
	if detail.ResponseBody != nil || detail.ResponseBodyUnavailableReason == "" {
		t.Fatal("expected an unavailable preview for invalid Brotli")
	}
}

func TestResponseBodyPreviewFailsClosedWhenSecretStoreIsLoose(t *testing.T) {
	const secretValue = "preview-secret-value"
	dir := filepath.Join(t.TempDir(), "secrets")
	sec := secret.New(dir)
	if err := sec.Set("key", secretValue); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	server := &Server{Secrets: sec}
	payload := `{"message":"` + secretValue + `"}`
	for _, tc := range []struct {
		name     string
		encoding string
		body     []byte
	}{
		{name: "identity", encoding: "", body: []byte(payload)},
		{name: "brotli", encoding: "br", body: compressBrotli(t, payload)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			detail := shared.RequestDetailResponse{
				Request: shared.Request{ResponseHeaders: shared.Headers{"Content-Encoding": tc.encoding}},
			}
			server.setResponseBodyPreview(&detail, tc.body)
			if detail.ResponseBody != nil || detail.ResponseBodyUnavailableReason == "" {
				t.Fatalf("preview = %v, reason = %q; want fail-closed unavailable reason", detail.ResponseBody, detail.ResponseBodyUnavailableReason)
			}
			if strings.Contains(detail.ResponseBodyUnavailableReason, secretValue) {
				t.Fatalf("unavailable reason leaked secret: %q", detail.ResponseBodyUnavailableReason)
			}
		})
	}
}

func compressBrotli(t *testing.T, body string) []byte {
	t.Helper()
	var dst bytes.Buffer
	writer := brotli.NewWriter(&dst)
	if _, err := writer.Write([]byte(body)); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return dst.Bytes()
}
