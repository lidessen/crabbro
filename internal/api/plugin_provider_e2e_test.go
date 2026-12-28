package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/lidessen/crabbro/internal/bunruntime"
	"github.com/lidessen/crabbro/internal/gateway"
	"github.com/lidessen/crabbro/internal/gateway/provider"
	"github.com/lidessen/crabbro/internal/plugin"
	"github.com/lidessen/crabbro/internal/secret"
	"github.com/lidessen/crabbro/internal/shared"
)

func requireBunForPluginE2E(t *testing.T) string {
	t.Helper()
	if _, ok := os.LookupEnv("CRABBRO_BUN"); ok {
		bun, err := bunruntime.Ensure(context.Background())
		if err != nil {
			t.Fatalf("CRABBRO_BUN invalid: %v", err)
		}
		return bun
	}
	candidates := []string{"/usr/local/bin/bun", "/opt/homebrew/bin/bun"}
	if home, err := os.UserHomeDir(); err == nil {
		candidates = append(candidates, filepath.Join(home, ".bun", "bin", "bun"))
	}
	if p, err := exec.LookPath("bun"); err == nil {
		candidates = append(candidates, p)
	}
	for _, p := range candidates {
		if info, err := os.Stat(p); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			t.Setenv("CRABBRO_BUN", p)
			return p
		}
	}
	t.Skip("bun is not installed")
	return ""
}

func TestPluginProviderEndToEndGatewayFlow(t *testing.T) {
	requireBunForPluginE2E(t)

	const initialSecret = "sk-plugin-initial-secret-001"
	const refreshedSecret = "sk-plugin-refreshed-secret-002"

	sec := secret.New(t.TempDir())
	if err := sec.Set("partner_tok", initialSecret); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var chatAuths []string
	var attemptHeaders []string
	var quotaAuths []string
	var sawAdaptedBody bool

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/chat/completions":
			bodyBytes, _ := io.ReadAll(r.Body)
			auth := r.Header.Get("Authorization")
			mu.Lock()
			chatAuths = append(chatAuths, auth)
			attemptHeaders = append(attemptHeaders, r.Header.Get("X-Plugin-Attempt"))
			if strings.Contains(string(bodyBytes), `"pluginAdapted":true`) {
				sawAdaptedBody = true
			}
			mu.Unlock()
			if auth == "Bearer "+initialSecret {
				// Simulate token rotation on disk when upstream challenges with 401;
				// gateway succeeds only if PluginAuthenticator.Refresh returns retry:true
				// and re-reads the rotated credential from secret.Store.
				_ = sec.Set("partner_tok", refreshedSecret)
				http.Error(w, `{"error":"token expired"}`, http.StatusUnauthorized)
				return
			}
			if auth != "Bearer "+refreshedSecret {
				http.Error(w, `{"error":"unexpected token"}`, http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			// Echo secret-like text in response header/body to verify scrubbing.
			w.Header().Set("X-Debug-Echo", refreshedSecret)
			fmt.Fprintf(w, `{"id":"chatcmpl-1","object":"chat.completion","model":"partner-pro","choices":[{"index":0,"message":{"role":"assistant","content":"hello from plugin %s"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":5}}`, refreshedSecret)
		case "/v1/quota":
			auth := r.Header.Get("Authorization")
			mu.Lock()
			quotaAuths = append(quotaAuths, auth)
			mu.Unlock()
			if auth != "Bearer "+refreshedSecret {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"tier":"enterprise","balance":"$42.00","usedPct":15}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	reg := provider.NewRegistry()
	mgr, err := plugin.NewManager(t.TempDir(), sec)
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Close()

	gw, err := gateway.New(gateway.Options{
		RootDir:    t.TempDir(),
		ListenAddr: "127.0.0.1:0",
		Providers:  reg,
	}, sec, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = gw.Stop() }()
	if err := gw.Start(); err != nil {
		t.Fatal(err)
	}

	if err := mgr.BindProviderRegistry(reg, func() { gw.Reload() }); err != nil {
		t.Fatal(err)
	}

	s := testMITMServer(t)
	s.Secrets = sec
	s.Plugins = mgr
	s.Providers = reg
	s.Gateway = gw

	// Write and install plugin via POST /v1/plugins.
	pluginSrc := t.TempDir()
	pkgJSON := fmt.Sprintf(`{
		"name": "@example/partner-provider",
		"version": "1.0.0",
		"type": "module",
		"crabbro": {
			"id": "partner-plug",
			"api": "1.0.0",
			"entry": "index.mjs",
			"permissions": ["net", "net:private"],
			"providers": [{
				"id": "partner",
				"displayName": "Partner LLM",
				"authMethods": [{"kind": "plugin-token"}],
				"endpoints": {
					"openai-chat": {"baseUrl": %q}
				},
				"models": {
					"partner-pro": {
						"endpoints": ["openai-chat"],
						"tier": "strong",
						"contextWindow": 131072,
						"capabilities": {"tools": true}
					}
				},
				"hasAttemptHook": true,
				"hasQuotaProbe": true
			}]
		}
	}`, upstream.URL+"/v1")
	entryJS := `export default {
		providers: {
			partner: {
				auth: {
					"plugin-token": {
						prepare: async ({ credentialRef }) => ({ credentialRef }),
						refresh: async ({ credentialRef }) => ({ credentialRef, retry: true })
					}
				},
				adaptAttempt: async (ctx) => {
					const parsed = JSON.parse(ctx.body || "{}");
					parsed.pluginAdapted = true;
					return {
						setHeaders: { "X-Plugin-Attempt": "ok" },
						body: JSON.stringify(parsed)
					};
				},
				probeQuota: async (ctx) => {
					const res = await ctx.fetch("/v1/quota");
					return {
						planTier: res.data.tier,
						balance: res.data.balance,
						windows: [{ name: "Monthly", usagePct: res.data.usedPct }]
					};
				}
			}
		}
	}`
	for name, content := range map[string]string{
		"package.json":      pkgJSON,
		"package-lock.json": `{"name":"x","version":"1.0.0","lockfileVersion":3,"requires":true,"packages":{"":{"name":"x","version":"1.0.0"}}}`,
		"index.mjs":         entryJS,
	} {
		if err := os.WriteFile(filepath.Join(pluginSrc, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	installBody, _ := json.Marshal(map[string]any{"path": pluginSrc, "enable": true})
	w := httptest.NewRecorder()
	s.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/v1/plugins", bytes.NewReader(installBody)))
	if w.Code != http.StatusOK {
		t.Fatalf("POST /v1/plugins = %d: %s", w.Code, w.Body.String())
	}

	// Bind local instance credentials to partner_tok.
	instBody := `{"name":"local","credentials":{"token":"partner_tok"}}`
	w = httptest.NewRecorder()
	s.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/v1/plugins/partner-plug/instances", strings.NewReader(instBody)))
	if w.Code != http.StatusOK {
		t.Fatalf("POST /v1/plugins/.../instances = %d: %s", w.Code, w.Body.String())
	}

	// Verify GET /v1/gateway/providers lists the plugin provider alongside built-ins.
	w = httptest.NewRecorder()
	s.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/v1/gateway/providers", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("GET /v1/gateway/providers = %d: %s", w.Code, w.Body.String())
	}
	var provResp shared.GatewayProviderListResponse
	if err := json.Unmarshal(w.Body.Bytes(), &provResp); err != nil {
		t.Fatal(err)
	}
	var foundPartner *shared.GatewayProviderStatus
	var foundOpenAI bool
	for i := range provResp.Providers {
		p := &provResp.Providers[i]
		if p.ID == "openai" {
			foundOpenAI = true
		}
		if p.ID == "partner" {
			foundPartner = p
		}
	}
	if !foundOpenAI || foundPartner == nil {
		t.Fatalf("expected openai and partner in /v1/gateway/providers, got %+v", provResp.Providers)
	}
	if foundPartner.Source != "plugin" || foundPartner.PluginID != "partner-plug" || !foundPartner.HasAttemptHook || !foundPartner.HasQuotaProbe {
		t.Fatalf("unexpected plugin provider status: %+v", foundPartner)
	}
	if strings.Contains(w.Body.String(), initialSecret) || strings.Contains(w.Body.String(), refreshedSecret) {
		t.Fatal("provider list leaked secret")
	}

	// Draft -> Validate -> Commit a minimal declarative Plan + Route using provider: partner.
	planYAML := `version: 1
id: partner-plan
provider: partner
credential: partner_tok
models: [partner-pro]
`
	w = httptest.NewRecorder()
	s.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/v1/config/draft?kind=gateway-plan&id=partner-plan", strings.NewReader(planYAML)))
	if w.Code != http.StatusOK {
		t.Fatalf("draft plan = %d: %s", w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	s.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/v1/config/validate?kind=gateway-plan&id=partner-plan", nil))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"ok":true`) {
		t.Fatalf("validate plan = %d: %s", w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	s.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/v1/config/commit?kind=gateway-plan&id=partner-plan", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("commit plan = %d: %s", w.Code, w.Body.String())
	}

	routeYAML := `version: 1
id: partner-route
enabled: true
family: generative
match:
  protocols: [openai-chat]
  models: ["partner-main"]
targets:
  - plan: partner-plan
    model: partner-pro
`
	w = httptest.NewRecorder()
	s.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/v1/config/draft?kind=gateway-route&id=partner-route", strings.NewReader(routeYAML)))
	if w.Code != http.StatusOK {
		t.Fatalf("draft route = %d: %s", w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	s.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/v1/config/commit?kind=gateway-route&id=partner-route", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("commit route = %d: %s", w.Code, w.Body.String())
	}

	// Execute a full HTTP request through the live gateway listener.
	resp, err := http.Post("http://"+gw.Addr()+"/v1/chat/completions", "application/json", strings.NewReader(`{"model":"partner-main","messages":[{"role":"user","content":"hi"}]}`))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	respBody, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("gateway status = %d: %s", resp.StatusCode, respBody)
	}
	if strings.Contains(string(respBody), initialSecret) || strings.Contains(string(respBody), refreshedSecret) ||
		strings.Contains(resp.Header.Get("X-Debug-Echo"), refreshedSecret) {
		t.Fatalf("gateway response leaked secret: hdr=%q body=%s", resp.Header.Get("X-Debug-Echo"), respBody)
	}

	mu.Lock()
	gotAuths := append([]string(nil), chatAuths...)
	gotAttemptHdrs := append([]string(nil), attemptHeaders...)
	gotAdapted := sawAdaptedBody
	mu.Unlock()
	if len(gotAuths) != 2 || gotAuths[0] != "Bearer "+initialSecret || gotAuths[1] != "Bearer "+refreshedSecret {
		t.Fatalf("expected 401 refresh flow, got auths=%v", gotAuths)
	}
	if len(gotAttemptHdrs) == 0 || gotAttemptHdrs[0] != "ok" || !gotAdapted {
		t.Fatalf("AdaptAttempt hook did not run: headers=%v adapted=%v", gotAttemptHdrs, gotAdapted)
	}

	// Trigger quota refresh and verify Go-mediated ProbeQuota ran with refreshed secret.
	w = httptest.NewRecorder()
	s.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/v1/gateway/quotas/refresh", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("POST /v1/gateway/quotas/refresh = %d: %s", w.Code, w.Body.String())
	}
	var plansResp shared.GatewayPlanListResponse
	if err := json.Unmarshal(w.Body.Bytes(), &plansResp); err != nil {
		t.Fatal(err)
	}
	if len(plansResp.Plans) != 1 || plansResp.Plans[0].RemoteQuota == nil ||
		plansResp.Plans[0].RemoteQuota.Balance != "$42.00" ||
		plansResp.Plans[0].RemoteQuota.PlanTier != "enterprise" {
		t.Fatalf("unexpected remoteQuota after refresh: %+v", plansResp.Plans)
	}
	mu.Lock()
	gotQuotaAuths := append([]string(nil), quotaAuths...)
	mu.Unlock()
	if len(gotQuotaAuths) == 0 || gotQuotaAuths[0] != "Bearer "+refreshedSecret {
		t.Fatalf("expected quota probe auth %q, got %v", "Bearer "+refreshedSecret, gotQuotaAuths)
	}

	// Disable plugin -> removes provider from registry + /v1/gateway/providers, reloads config
	// preserving lastValidPlans and surfacing $.provider diagnostic, while keeping built-ins intact.
	w = httptest.NewRecorder()
	s.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/v1/plugins/partner-plug/disable", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("POST /v1/plugins/partner-plug/disable = %d: %s", w.Code, w.Body.String())
	}

	w = httptest.NewRecorder()
	s.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/v1/gateway/providers", nil))
	if w.Code != http.StatusOK {
		t.Fatal(w.Code)
	}
	if strings.Contains(w.Body.String(), `"id":"partner"`) || !strings.Contains(w.Body.String(), `"id":"openai"`) {
		t.Fatalf("unexpected providers after disable: %s", w.Body.String())
	}

	w = httptest.NewRecorder()
	s.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/v1/gateway/status", nil))
	var gwStatus shared.GatewayStatusResponse
	if err := json.Unmarshal(w.Body.Bytes(), &gwStatus); err != nil {
		t.Fatal(err)
	}
	if gwStatus.PlanCount != 1 || len(gwStatus.Diagnostics) == 0 || gwStatus.Diagnostics[0].Path != "$.provider" {
		t.Fatalf("expected preserved lastValidPlans and $.provider diagnostic after disable, got %+v", gwStatus)
	}

	// Uninstall plugin cleanly.
	w = httptest.NewRecorder()
	s.ServeHTTP(w, httptest.NewRequest(http.MethodDelete, "/v1/plugins/partner-plug", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("DELETE /v1/plugins/partner-plug = %d: %s", w.Code, w.Body.String())
	}
}
