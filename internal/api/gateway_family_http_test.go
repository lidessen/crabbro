package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/lidessen/crabbro/internal/gateway"
	"github.com/lidessen/crabbro/internal/secret"
	"github.com/lidessen/crabbro/internal/shared"
)

func TestGatewaySessionFamiliesHTTP(t *testing.T) {
	s := testMITMServerWithoutHandler(t)
	gw, err := gateway.New(gateway.Options{RootDir: t.TempDir()}, secret.New(t.TempDir()), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = gw.Stop() }()
	s.Gateway = gw

	gw.Router.ServedFamilies.Record("sess-a", "openai", "gpt-b")
	gw.Router.ServedFamilies.Record("sess-a", "anthropic", "claude-a")
	gw.Router.ServedFamilies.Record("sess-a", "openai", "gpt-a")

	req := httptest.NewRequest(http.MethodGet, "/v1/gateway/sessions/sess-a/families", nil)
	w := httptest.NewRecorder()
	s.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	var got shared.GatewaySessionFamiliesResponse
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.ServedFamilies, []string{"anthropic", "openai"}) {
		t.Fatalf("served_families = %v", got.ServedFamilies)
	}
	if !slices.Equal(got.ServedModels, []string{"claude-a", "gpt-a", "gpt-b"}) {
		t.Fatalf("served_models = %v", got.ServedModels)
	}
	if got.RequestCount != 3 {
		t.Fatalf("request_count = %d, want 3", got.RequestCount)
	}

	// Unknown/unrecorded keys fail closed.
	req = httptest.NewRequest(http.MethodGet, "/v1/gateway/sessions/unknown/families", nil)
	w = httptest.NewRecorder()
	s.ServeHTTP(w, req)
	if w.Code != http.StatusNotFound {
		t.Fatalf("unknown session status=%d body=%s", w.Code, w.Body.String())
	}

	// Read-only endpoint rejects mutations.
	req = httptest.NewRequest(http.MethodPost, "/v1/gateway/sessions/sess-a/families", nil)
	w = httptest.NewRecorder()
	s.ServeHTTP(w, req)
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST status=%d body=%s", w.Code, w.Body.String())
	}
}
