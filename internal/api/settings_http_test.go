package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lidessen/crabbro/internal/shared"
)

func TestSettingsAndMITMPersistHTTPAPI(t *testing.T) {
	srv := testMITMServer(t)

	var lastPatch map[string]any
	srv.GetSettings = func() (shared.SettingsResponse, error) {
		return shared.SettingsResponse{
			Path: "/tmp/config.yaml",
			Settings: []shared.SettingEntry{{
				Key:       "gateway.listen_addr",
				Value:     "127.0.0.1:23881",
				Default:   "127.0.0.1:23881",
				Source:    "default",
				ApplyMode: "gateway-reload",
			}},
		}, nil
	}
	srv.PatchSettings = func(_ context.Context, patch map[string]any) (shared.SettingsPatchResponse, error) {
		lastPatch = patch
		return shared.SettingsPatchResponse{
			Path:    "/tmp/config.yaml",
			Applied: []string{"gateway.listen_addr"},
		}, nil
	}
	persistedMITM := 0
	srv.PersistMITM = func(enabled bool, allow, deny []string) error {
		persistedMITM++
		return nil
	}

	// GET /v1/settings
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/settings", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "gateway.listen_addr") {
		t.Fatalf("GET /v1/settings = %d %s", rec.Code, rec.Body.String())
	}

	// PATCH /v1/settings
	body := `{"settings":{"gateway.listen_addr":"0.0.0.0:23881"}}`
	rec2 := httptest.NewRecorder()
	srv.ServeHTTP(rec2, httptest.NewRequest(http.MethodPatch, "/v1/settings", bytes.NewBufferString(body)))
	if rec2.Code != http.StatusOK {
		t.Fatalf("PATCH /v1/settings = %d %s", rec2.Code, rec2.Body.String())
	}
	if lastPatch["gateway.listen_addr"] != "0.0.0.0:23881" {
		t.Fatalf("unexpected patch forwarded: %+v", lastPatch)
	}

	// POST /v1/mitm/allow rejects invalid pattern and persists valid pattern.
	badAllow := httptest.NewRecorder()
	srv.ServeHTTP(badAllow, httptest.NewRequest(http.MethodPost, "/v1/mitm/allow", bytes.NewBufferString(`{"pattern":"bad host!"}`)))
	if badAllow.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid MITM host pattern, got %d", badAllow.Code)
	}
	goodAllow := httptest.NewRecorder()
	srv.ServeHTTP(goodAllow, httptest.NewRequest(http.MethodPost, "/v1/mitm/allow", bytes.NewBufferString(`{"pattern":"API.OpenAI.com"}`)))
	if goodAllow.Code != http.StatusOK || persistedMITM != 1 {
		t.Fatalf("expected 200 and persisted MITM, got code=%d persisted=%d body=%s", goodAllow.Code, persistedMITM, goodAllow.Body.String())
	}
	var allowOut map[string]string
	_ = json.Unmarshal(goodAllow.Body.Bytes(), &allowOut)
	if allowOut["pattern"] != "api.openai.com" {
		t.Fatalf("expected normalized lowercase pattern, got %+v", allowOut)
	}
}
