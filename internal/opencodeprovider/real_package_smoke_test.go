package opencodeprovider

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lidessen/crabbro/internal/gateway/provider"
	"github.com/lidessen/crabbro/internal/secret"
)

// TestRealOpenCodeGeminiAppSmoke verifies the unmodified opencode-gemini-app
// tarball inside an isolated HOME/XDG sandbox with zero real Google calls and
// zero personal credentials. Set CRABBRO_OPENCODE_GEMINI_APP_TGZ to run.
func TestRealOpenCodeGeminiAppSmoke(t *testing.T) {
	tgz := strings.TrimSpace(os.Getenv("CRABBRO_OPENCODE_GEMINI_APP_TGZ"))
	if tgz == "" {
		t.Skip("CRABBRO_OPENCODE_GEMINI_APP_TGZ is not set")
	}
	bunPath := requireBun(t)

	root := t.TempDir()
	secrets := secret.New(filepath.Join(root, "secrets"))
	reg := provider.NewRegistry()
	m, err := NewManager(filepath.Join(root, "opencode-providers"), secrets, WithBunEnsurer(func(context.Context) (string, error) {
		return bunPath, nil
	}))
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer m.Close()
	if err := m.BindProviderRegistry(reg, nil); err != nil {
		t.Fatalf("BindProviderRegistry: %v", err)
	}

	// a) Install with explicit trust and verify discovered metadata.
	rec, err := m.Install(context.Background(), InstallRequest{
		Source: tgz,
		Trust:  true,
	})
	if err != nil {
		t.Fatalf("Install real opencode-gemini-app: %v", err)
	}
	if rec.ProviderID != "gemini-app" {
		t.Fatalf("providerId = %q, want gemini-app", rec.ProviderID)
	}
	if strings.TrimSpace(rec.DisplayName) == "" {
		t.Fatal("displayName is empty")
	}
	if rec.BaseURL != "https://gemini-app.local/v1" {
		t.Fatalf("baseURL = %q, want https://gemini-app.local/v1", rec.BaseURL)
	}
	if !rec.HasUsage {
		t.Fatal("expected hasUsage == true")
	}
	if !rec.HasModelFilter {
		t.Fatal("expected hasModelFilter == true")
	}
	if len(rec.AuthMethods) != 2 {
		t.Fatalf("authMethods count = %d, want 2 (%+v)", len(rec.AuthMethods), rec.AuthMethods)
	}
	foundModels := make(map[string]bool, len(rec.Models))
	for _, dm := range rec.Models {
		foundModels[dm.ID] = true
	}
	for _, want := range []string{"gemini-neon", "gemini-carbon", "gemini-helium", "gemini-auto"} {
		if !foundModels[want] {
			t.Fatalf("missing expected model %q in %v", want, foundModels)
		}
	}

	// b) Unauthenticated TransportFor().RoundTrip fails closed with 401 OAUTH_NOT_SIGNED_IN.
	mod := lookupTestModule(t, reg, "gemini-app")
	unauthRef := SecretRefForPlan("gemini-app", "plan-unauth")
	rt, ok := mod.TransportFor(provider.TargetContext{
		ProviderID:    "gemini-app",
		PlanID:        "plan-unauth",
		CredentialRef: unauthRef,
		BaseURL:       rec.BaseURL,
	})
	if !ok {
		t.Fatal("TransportFor returned false")
	}
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, rec.BaseURL+"/chat/completions", strings.NewReader(`{"model":"gemini-auto","messages":[]}`))
	resp, err := rt.RoundTrip(req)
	if err != nil {
		t.Fatalf("unauthenticated RoundTrip error: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status = %d, want 401 (body=%q)", resp.StatusCode, string(body))
	}
	var errPayload struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &errPayload); err != nil {
		t.Fatalf("unauthenticated body not json %q: %v", string(body), err)
	}
	if errPayload.Error.Code != "OAUTH_NOT_SIGNED_IN" {
		t.Fatalf("error.code = %q, want OAUTH_NOT_SIGNED_IN", errPayload.Error.Code)
	}

	// c) StartLogin (auto loopback method) returns a Google OAuth loopback authorization URL
	// and CancelLogin kills the ephemeral Bun subprocess so the loopback port immediately refuses connections.
	started, err := m.StartLogin(context.Background(), "gemini-app", 0)
	if err != nil {
		t.Fatalf("StartLogin(auto): %v", err)
	}
	authURL, err := url.Parse(started.URL)
	if err != nil {
		t.Fatalf("parse auth URL %q: %v", started.URL, err)
	}
	redirectRaw := authURL.Query().Get("redirect_uri")
	if redirectRaw == "" {
		t.Fatalf("auth URL missing redirect_uri: %q", started.URL)
	}
	redirectURL, err := url.Parse(redirectRaw)
	if err != nil || redirectURL.Host == "" {
		t.Fatalf("invalid redirect_uri %q: %v", redirectRaw, err)
	}
	if !strings.HasPrefix(redirectURL.Host, "localhost:") && !strings.HasPrefix(redirectURL.Host, "127.0.0.1:") {
		t.Fatalf("redirect_uri host %q is not loopback", redirectURL.Host)
	}
	// CancelLogin must terminate the ephemeral Bun subprocess immediately.
	if err := m.CancelLogin(context.Background(), started.SessionID); err != nil {
		t.Fatalf("CancelLogin: %v", err)
	}
	if conn, err := net.DialTimeout("tcp", redirectURL.Host, 500*time.Millisecond); err == nil {
		_ = conn.Close()
		t.Fatalf("loopback port %s still accepting connections after CancelLogin", redirectURL.Host)
	}
}
