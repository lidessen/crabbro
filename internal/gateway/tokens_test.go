package gateway

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/lidessen/crabbro/internal/secret"
	"github.com/lidessen/crabbro/internal/shared"
)

func setupScopedTokenGateway(t *testing.T, listenAddr, masterToken string) (*Gateway, *atomic.Int32, *atomic.Int32, string) {
	t.Helper()
	var hitsA, hitsB atomic.Int32
	upA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hitsA.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl-a","object":"chat.completion","model":"m1","choices":[{"index":0,"message":{"role":"assistant","content":"from-a"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}}`))
	}))
	t.Cleanup(upA.Close)
	upB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hitsB.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl-b","object":"chat.completion","model":"m2","choices":[{"index":0,"message":{"role":"assistant","content":"from-b"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}}`))
	}))
	t.Cleanup(upB.Close)

	root := t.TempDir()
	secDir := filepath.Join(root, "secrets")
	gwDir := filepath.Join(root, "gateway")
	if err := os.MkdirAll(filepath.Join(gwDir, "plans"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(gwDir, "routes"), 0o700); err != nil {
		t.Fatal(err)
	}
	secrets := secret.New(secDir)
	if err := secrets.Set("key-a", "sk-test-a"); err != nil {
		t.Fatal(err)
	}
	if err := secrets.Set("key-b", "sk-test-b"); err != nil {
		t.Fatal(err)
	}

	planA := `version: 1
id: plan-a
credential: key-a
endpoints:
  openai-chat:
    baseUrl: ` + upA.URL + `/v1
models:
  m1:
    endpoints: [openai-chat]
    tier: fast
    codingScore: 0.7
    contextWindow: 128000
`
	planB := `version: 1
id: plan-b
credential: key-b
endpoints:
  openai-chat:
    baseUrl: ` + upB.URL + `/v1
models:
  m2:
    endpoints: [openai-chat]
    tier: frontier
    codingScore: 0.95
    contextWindow: 128000
`
	routeWorker := `version: 1
id: worker
priority: 10
match:
  models: ["worker"]
policy:
  preset: strict-failover
targets:
  - plan: plan-b
    model: m2
    priority: 1
  - plan: plan-a
    model: m1
    priority: 2
`
	if err := os.WriteFile(filepath.Join(gwDir, "plans", "plan-a.yaml"), []byte(planA), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(gwDir, "plans", "plan-b.yaml"), []byte(planB), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(gwDir, "routes", "worker.yaml"), []byte(routeWorker), 0o600); err != nil {
		t.Fatal(err)
	}

	gw, err := New(Options{
		ListenAddr: listenAddr,
		Token:      masterToken,
		RootDir:    gwDir,
	}, secrets, nil)
	if err != nil {
		t.Fatalf("New gateway: %v", err)
	}
	t.Cleanup(func() { _ = gw.Stop() })
	return gw, &hitsA, &hitsB, root
}

func doGatewayChat(gw *Gateway, remoteAddr, bearer, model string) *httptest.ResponseRecorder {
	body := `{"model":"` + model + `","messages":[{"role":"user","content":"hi"}]}`
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	if remoteAddr != "" {
		req.RemoteAddr = remoteAddr
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	rec := httptest.NewRecorder()
	gw.ServeHTTP(rec, req)
	return rec
}

func doGatewayModels(gw *Gateway, remoteAddr, bearer string) (*httptest.ResponseRecorder, []string) {
	req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	if remoteAddr != "" {
		req.RemoteAddr = remoteAddr
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	rec := httptest.NewRecorder()
	gw.ServeHTTP(rec, req)
	var out struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	ids := make([]string, 0, len(out.Data))
	for _, d := range out.Data {
		ids = append(ids, d.ID)
	}
	return rec, ids
}

func TestGatewayScopedTokensAuthRoutingModelsAndLimits(t *testing.T) {
	gw, hitsA, hitsB, root := setupScopedTokenGateway(t, "0.0.0.0:23881", "master-secret")

	// 1. Plan-only least-privilege token: allows plan-a only, blocks plan-b and worker route.
	planOnly, err := gw.CreateToken(shared.GatewayTokenCreateRequest{
		ID:          "phone",
		Description: "Phone access to plan-a",
		AllowPlans:  []string{"plan-a"},
		Limits: []shared.GatewayTokenLimit{
			{Metric: "requests", Amount: 2, Window: "1h"},
		},
	})
	if err != nil {
		t.Fatalf("CreateToken phone: %v", err)
	}
	if !strings.HasPrefix(planOnly.Secret, "cb_gw_") {
		t.Fatalf("unexpected secret format: %q", planOnly.Secret)
	}

	// LAN caller without token is 401.
	if rec := doGatewayChat(gw, "192.168.50.20:54321", "", "plan-a/m1"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("LAN without token = %d, want 401", rec.Code)
	}

	// Direct loopback without token or with dummy SDK key is 200 unrestricted.
	if rec := doGatewayChat(gw, "127.0.0.1:54321", "sk-local-dummy", "plan-b/m2"); rec.Code != http.StatusOK {
		t.Fatalf("loopback dummy key = %d (%s), want 200", rec.Code, rec.Body.String())
	}

	// /v1/models with plan-only token only lists plan-a/m1.
	mRec, ids := doGatewayModels(gw, "192.168.50.20:54321", planOnly.Secret)
	if mRec.Code != http.StatusOK {
		t.Fatalf("/v1/models status = %d, want 200", mRec.Code)
	}
	if len(ids) != 1 || ids[0] != "plan-a/m1" {
		t.Fatalf("scoped /v1/models = %v, want [plan-a/m1]", ids)
	}

	// Unauthorized direct plan -> 403.
	if rec := doGatewayChat(gw, "192.168.50.20:54321", planOnly.Secret, "plan-b/m2"); rec.Code != http.StatusForbidden {
		t.Fatalf("unauthorized plan-b = %d (%s), want 403", rec.Code, rec.Body.String())
	}
	// Unauthorized route -> 403.
	if rec := doGatewayChat(gw, "192.168.50.20:54321", planOnly.Secret, "worker"); rec.Code != http.StatusForbidden {
		t.Fatalf("unauthorized route worker = %d (%s), want 403", rec.Code, rec.Body.String())
	}

	// Allowed direct plan succeeds twice, then 3rd hits token inline request limit (429).
	if rec := doGatewayChat(gw, "192.168.50.20:54321", planOnly.Secret, "plan-a/m1"); rec.Code != http.StatusOK {
		t.Fatalf("req 1 = %d (%s), want 200", rec.Code, rec.Body.String())
	}
	if rec := doGatewayChat(gw, "192.168.50.20:54321", planOnly.Secret, "plan-a/m1"); rec.Code != http.StatusOK {
		t.Fatalf("req 2 = %d (%s), want 200", rec.Code, rec.Body.String())
	}
	if rec := doGatewayChat(gw, "192.168.50.20:54321", planOnly.Secret, "plan-a/m1"); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("req 3 over limit = %d (%s), want 429", rec.Code, rec.Body.String())
	}

	// ListTokens surfaces live usage for the token's inline limit.
	listed, err := gw.ListTokens()
	if err != nil {
		t.Fatalf("ListTokens: %v", err)
	}
	if len(listed.Tokens) != 1 || len(listed.Tokens[0].Usage) != 1 || listed.Tokens[0].Usage[0].Used != 2 {
		t.Fatalf("expected live usage=2 in ListTokens, got %+v", listed.Tokens)
	}

	// 2. Combined route + plan token: allows worker route, but constrains route targets to plan-a only.
	routePlanTok, err := gw.CreateToken(shared.GatewayTokenCreateRequest{
		ID:          "worker-a",
		AllowRoutes: []string{"worker"},
		AllowPlans:  []string{"plan-a"},
	})
	if err != nil {
		t.Fatalf("CreateToken worker-a: %v", err)
	}
	beforeA, beforeB := hitsA.Load(), hitsB.Load()
	if rec := doGatewayChat(gw, "192.168.50.21:54321", routePlanTok.Secret, "worker"); rec.Code != http.StatusOK {
		t.Fatalf("worker-a route = %d (%s), want 200", rec.Code, rec.Body.String())
	}
	if hitsA.Load() != beforeA+1 || hitsB.Load() != beforeB {
		t.Fatalf("expected worker-a to hit plan-a only (not priority-1 plan-b): deltaA=%d deltaB=%d",
			hitsA.Load()-beforeA, hitsB.Load()-beforeB)
	}

	// 3. Disable, enable, rotate, and revoke lifecycle.
	if _, err := gw.ToggleToken("worker-a", false); err != nil {
		t.Fatalf("ToggleToken disable: %v", err)
	}
	if rec := doGatewayChat(gw, "127.0.0.1:54321", routePlanTok.Secret, "worker"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("disabled token even on loopback = %d, want 401", rec.Code)
	}
	if _, err := gw.ToggleToken("worker-a", true); err != nil {
		t.Fatalf("ToggleToken enable: %v", err)
	}
	rotated, err := gw.RotateToken("worker-a")
	if err != nil {
		t.Fatalf("RotateToken: %v", err)
	}
	if rec := doGatewayChat(gw, "192.168.50.21:54321", routePlanTok.Secret, "worker"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("old secret after rotate = %d, want 401", rec.Code)
	}
	if rec := doGatewayChat(gw, "192.168.50.21:54321", rotated.Secret, "worker"); rec.Code != http.StatusOK {
		t.Fatalf("new secret after rotate = %d (%s), want 200", rec.Code, rec.Body.String())
	}
	if err := gw.DeleteToken("worker-a"); err != nil {
		t.Fatalf("DeleteToken: %v", err)
	}
	// Revoked cb_gw_ token fails closed even on loopback.
	if rec := doGatewayChat(gw, "127.0.0.1:54321", rotated.Secret, "worker"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("revoked cb_gw_ token on loopback = %d, want 401", rec.Code)
	}

	// 4. Restart Gateway against same usage.db: token + policy usage counter must survive!
	_ = gw.Stop()
	gw2, err := New(Options{
		ListenAddr: "0.0.0.0:23881",
		Token:      "", // no master token; active named token 'phone' allows non-loopback
		RootDir:    filepath.Join(root, "gateway"),
	}, secret.New(filepath.Join(root, "secrets")), nil)
	if err != nil {
		t.Fatalf("New gw2: %v", err)
	}
	defer func() { _ = gw2.Stop() }()

	if !gw2.hasActiveNamedTokens() {
		t.Fatal("expected persisted active token 'phone' after restart")
	}
	if rec := doGatewayChat(gw2, "192.168.50.20:54321", planOnly.Secret, "plan-a/m1"); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("persisted token limit after restart = %d (%s), want 429", rec.Code, rec.Body.String())
	}
}

func TestGatewayNoAuthCIDRs(t *testing.T) {
	gw, _, _, root := setupScopedTokenGateway(t, "0.0.0.0:23881", "master-secret")
	_ = gw.Stop()

	gw2, err := New(Options{
		ListenAddr:  "0.0.0.0:23881",
		Token:       "master-secret",
		NoAuthCIDRs: []string{"172.17.0.0/16", "10.88.0.2"},
		RootDir:     filepath.Join(root, "gateway"),
	}, secret.New(filepath.Join(root, "secrets")), nil)
	if err != nil {
		t.Fatalf("New gw2: %v", err)
	}
	defer func() { _ = gw2.Stop() }()

	// Whitelisted container bridge IP works without a token or with a dummy key.
	if rec := doGatewayChat(gw2, "172.17.0.5:54321", "", "plan-a/m1"); rec.Code != http.StatusOK {
		t.Fatalf("whitelisted CIDR tokenless = %d (%s), want 200", rec.Code, rec.Body.String())
	}
	if rec := doGatewayChat(gw2, "10.88.0.2:54321", "sk-dummy", "plan-b/m2"); rec.Code != http.StatusOK {
		t.Fatalf("whitelisted single IP dummy key = %d (%s), want 200", rec.Code, rec.Body.String())
	}

	// Non-whitelisted LAN IP still requires authentication.
	if rec := doGatewayChat(gw2, "192.168.50.20:54321", "", "plan-a/m1"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("non-whitelisted LAN IP = %d, want 401", rec.Code)
	}

	// Spoofed X-Forwarded-For from non-trusted LAN IP cannot bypass auth via no_auth_cidrs.
	req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	req.RemoteAddr = "192.168.50.20:54321"
	req.Header.Set("X-Forwarded-For", "172.17.0.5")
	spoofRec := httptest.NewRecorder()
	gw2.ServeHTTP(spoofRec, req)
	if spoofRec.Code != http.StatusUnauthorized {
		t.Fatalf("spoofed X-Forwarded-For to whitelisted CIDR = %d, want 401", spoofRec.Code)
	}

	// Explicitly presented revoked/unknown cb_gw_ token still fails closed even from whitelisted CIDR.
	if rec := doGatewayChat(gw2, "172.17.0.5:54321", "cb_gw_000000000000000000000000000000000000000000000000", "plan-a/m1"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("revoked cb_gw_ token from whitelisted CIDR = %d, want 401", rec.Code)
	}
}
