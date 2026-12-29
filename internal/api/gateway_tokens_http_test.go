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

	"github.com/lidessen/crabbro/internal/gateway"
	"github.com/lidessen/crabbro/internal/secret"
	"github.com/lidessen/crabbro/internal/shared"
)

func TestGatewayTokensHTTPAPI(t *testing.T) {
	root := t.TempDir()
	gwDir := filepath.Join(root, "gateway")
	secDir := filepath.Join(root, "secrets")
	if err := os.MkdirAll(filepath.Join(gwDir, "plans"), 0o700); err != nil {
		t.Fatal(err)
	}
	planYAML := `version: 1
id: chatgpt-oauth
credential: key-1
endpoints:
  openai-responses:
    baseUrl: https://example.invalid/v1
models:
  gpt-6.2-sol:
    endpoints: [openai-responses]
`
	if err := os.WriteFile(filepath.Join(gwDir, "plans", "chatgpt-oauth.yaml"), []byte(planYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	secrets := secret.New(secDir)
	gw, err := gateway.New(gateway.Options{ListenAddr: "127.0.0.1:0", RootDir: gwDir}, secrets, nil)
	if err != nil {
		t.Fatalf("gateway.New: %v", err)
	}
	defer func() { _ = gw.Stop() }()

	srv := testMITMServer(t)
	srv.SetGateway(gw)

	do := func(method, path string, body any) *httptest.ResponseRecorder {
		var rdr *bytes.Reader
		if body != nil {
			b, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			rdr = bytes.NewReader(b)
		} else {
			rdr = bytes.NewReader(nil)
		}
		req := httptest.NewRequest(method, path, rdr)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		return rec
	}

	// Create token
	rec := do(http.MethodPost, "/v1/gateway/tokens", shared.GatewayTokenCreateRequest{
		ID:          "ipad",
		Description: "iPad LAN",
		AllowPlans:  []string{"chatgpt-oauth"},
		Limits:      []shared.GatewayTokenLimit{{Metric: "cost_usd", Amount: 5, Window: "24h"}},
		ExpiresIn:   "7d",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST /v1/gateway/tokens = %d (%s), want 201", rec.Code, rec.Body.String())
	}
	var created shared.GatewayTokenSecretResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode create: %v", err)
	}
	if !strings.HasPrefix(created.Secret, "cb_gw_") || created.Token.ID != "ipad" {
		t.Fatalf("unexpected create response: %+v", created)
	}

	// Duplicate ID -> 409 Conflict
	if dup := do(http.MethodPost, "/v1/gateway/tokens", shared.GatewayTokenCreateRequest{
		ID:       "ipad",
		AllowAll: true,
	}); dup.Code != http.StatusConflict {
		t.Fatalf("duplicate create = %d, want 409", dup.Code)
	}

	// List must NOT expose plaintext secret
	listRec := do(http.MethodGet, "/v1/gateway/tokens", nil)
	if listRec.Code != http.StatusOK {
		t.Fatalf("GET /v1/gateway/tokens = %d, want 200", listRec.Code)
	}
	if strings.Contains(listRec.Body.String(), created.Secret) {
		t.Fatal("GET /v1/gateway/tokens leaked plaintext secret!")
	}

	// Patch description
	newDesc := "iPad Pro"
	patchRec := do(http.MethodPatch, "/v1/gateway/tokens/ipad", shared.GatewayTokenUpdateRequest{
		Description: &newDesc,
	})
	if patchRec.Code != http.StatusOK {
		t.Fatalf("PATCH = %d (%s), want 200", patchRec.Code, patchRec.Body.String())
	}

	// Toggle disable
	togRec := do(http.MethodPost, "/v1/gateway/tokens/ipad/toggle", shared.GatewayTokenToggleRequest{Enabled: false})
	if togRec.Code != http.StatusOK {
		t.Fatalf("POST toggle = %d (%s), want 200", togRec.Code, togRec.Body.String())
	}

	// Rotate -> new secret
	rotRec := do(http.MethodPost, "/v1/gateway/tokens/ipad/rotate", nil)
	if rotRec.Code != http.StatusOK {
		t.Fatalf("POST rotate = %d (%s), want 200", rotRec.Code, rotRec.Body.String())
	}
	var rotated shared.GatewayTokenSecretResponse
	_ = json.Unmarshal(rotRec.Body.Bytes(), &rotated)
	if rotated.Secret == "" || rotated.Secret == created.Secret {
		t.Fatalf("expected fresh secret on rotate, got %q", rotated.Secret)
	}

	// Delete
	delRec := do(http.MethodDelete, "/v1/gateway/tokens/ipad", nil)
	if delRec.Code != http.StatusOK {
		t.Fatalf("DELETE = %d (%s), want 200", delRec.Code, delRec.Body.String())
	}
	if getRec := do(http.MethodGet, "/v1/gateway/tokens/ipad", nil); getRec.Code != http.StatusNotFound {
		t.Fatalf("GET deleted = %d, want 404", getRec.Code)
	}
}
