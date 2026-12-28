package opencodeprovider

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lidessen/crabbro/internal/gateway/protocol"
	"github.com/lidessen/crabbro/internal/gateway/provider"
	"github.com/lidessen/crabbro/internal/secret"
	"github.com/lidessen/crabbro/pkg/api"
)

const fakeGeminiPluginJS = `
export default async function FakeGeminiApp(input = { client }, options = {}) {
  const client = input && input.client;
  if (client && client.tui !== undefined) {
    throw new Error("client.tui must not be exposed");
  }
  const baseURL = (options && options.baseURL) || "";
  const PROVIDER_ID = "gemini-app";

  const modelCatalog = {
    "free-model": {
      id: "free-model",
      name: "Free Model",
      attachment: false,
      reasoning: false,
      tool_call: true,
      temperature: true,
      modalities: { input: ["text"], output: ["text"] },
      cost: { input: 0, output: 0 },
      limit: { context: 64000, output: 4096 },
      variants: {},
    },
    "shared-model": {
      id: "shared-model",
      name: "Shared Model",
      attachment: true,
      reasoning: true,
      tool_call: true,
      temperature: true,
      modalities: { input: ["text", "image"], output: ["text"] },
      cost: { input: 0, output: 0 },
      limit: { context: 128000, output: 8192 },
      variants: { low: {}, high: {} },
    },
    "ultra-model": {
      id: "ultra-model",
      name: "Ultra Model",
      attachment: true,
      reasoning: true,
      tool_call: true,
      temperature: true,
      modalities: { input: ["text", "image"], output: ["text", "image"] },
      cost: { input: 0, output: 0 },
      limit: { context: 1000000, output: 65536 },
      variants: {},
    },
  };

  async function exchange(code) {
    const resp = await fetch(baseURL + "/token?code=" + encodeURIComponent(code));
    if (!resp.ok) return { type: "failed" };
    const data = await resp.json();
    return {
      type: "success",
      refresh: data.refresh,
      access: data.access,
      expires: data.expires,
      accountId: data.accountId,
    };
  }

  return {
    config(cfg) {
      cfg.provider = cfg.provider || {};
      cfg.provider[PROVIDER_ID] = {
        npm: "@ai-sdk/google",
        name: "Gemini App",
        api: baseURL,
        options: { baseURL: baseURL },
        models: modelCatalog,
      };
    },
    auth: {
      provider: PROVIDER_ID,
      methods: [
        {
          type: "oauth",
          label: "Gemini App (Loopback)",
          async authorize() {
            let resolveCode;
            const codePromise = new Promise((resolve) => {
              resolveCode = resolve;
            });
            const server = Bun.serve({
              hostname: "127.0.0.1",
              port: 0,
              fetch(req) {
                const u = new URL(req.url);
                if (u.pathname === "/callback") {
                  const code = u.searchParams.get("code") || "";
                  resolveCode(code);
                  setTimeout(() => {
                    try {
                      server.stop(true);
                    } catch {}
                  }, 50);
                  return new Response("ok");
                }
                return new Response("not found", { status: 404 });
              },
            });
            return {
              url: "http://127.0.0.1:" + server.port + "/authorize?state=fake-state",
              instructions: "Complete sign-in in your browser",
              method: "auto",
              callback: async () => {
                const code = await codePromise;
                return await exchange(code);
              },
            };
          },
        },
        {
          type: "oauth",
          label: "Gemini App (Code)",
          async authorize() {
            return {
              url: "https://example.invalid/authorize?state=fake-code-state",
              instructions: "Paste the callback URL or code",
              method: "code",
              callback: async (input) => {
                const raw = String(input || "");
                let code = raw;
                if (raw.indexOf("code=") >= 0) {
                  const u = new URL(raw);
                  code = u.searchParams.get("code") || "";
                }
                return await exchange(code);
              },
            };
          },
        },
      ],
      async loader(getAuth, providerConfig) {
        return {
          baseURL: (providerConfig && providerConfig.options && providerConfig.options.baseURL) || baseURL,
          async fetch(url, init = {}) {
            let auth = (await getAuth()) || {};
            const headers = new Headers(init.headers || {});
            if (headers.get("x-test-trigger-refresh") === "1") {
              headers.delete("x-test-trigger-refresh");
              const next = {
                ...auth,
                type: "oauth",
                refresh: String(auth.refresh || "r").replace(/-1$/, "-2"),
                access: String(auth.access || "a").replace(/-1$/, "-2"),
                expires: Number(auth.expires || 0) + 1000,
              };
              await client.auth.set({ path: { id: PROVIDER_ID }, body: next });
              auth = next;
            }
            headers.set("authorization", "Bearer " + (auth.access || auth.key || ""));
            headers.set("x-fake-account", String(auth.accountId || ""));
            return await fetch(url, { ...init, headers: headers });
          },
        };
      },
      async usage(getAuth, providerConfig, opts) {
        const auth = (await getAuth()) || {};
        const accountId = auth.accountId || "";
        if (accountId === "free-acct") {
          return {
            plan: "Free",
            user: "free@example.test",
            windows: [{ name: "5 hours", used: 12.5, resetsAt: "2026-12-29T01:02:03Z" }],
          };
        }
        if (accountId === "ultra-acct") {
          return {
            plan: "Ultra",
            user: "ultra@example.test",
            windows: [
              { name: "5 hours", used: 42, resetsAt: "2026-12-29T04:05:06Z" },
              { name: "Weekly", used: 7.5, resetsAt: "2027-01-05T00:00:00Z" },
            ],
          };
        }
        return { error: "auth failed for " + String(auth.access || "") };
      },
    },
    provider: {
      id: PROVIDER_ID,
      async models(providerConfig, context) {
        const auth = (context && context.auth) || {};
        const accountId = auth.accountId || "";
        if (accountId === "free-acct") {
          if (String(auth.access || "").endsWith("-2")) {
            return {
              "free-model": modelCatalog["free-model"],
              "shared-model": modelCatalog["shared-model"],
              "refreshed-model": modelCatalog["shared-model"],
            };
          }
          return {
            "free-model": modelCatalog["free-model"],
            "shared-model": modelCatalog["shared-model"],
          };
        }
        if (accountId === "ultra-acct") {
          return {
            "free-model": modelCatalog["free-model"],
            "shared-model": modelCatalog["shared-model"],
            "ultra-model": modelCatalog["ultra-model"],
          };
        }
        return {};
      },
    },
  };
}
`

type upstreamRecord struct {
	Path          string
	Authorization string
	Account       string
	Body          string
}

type fakeUpstream struct {
	server    *httptest.Server
	mu        sync.Mutex
	last      upstreamRecord
	tokenHits int
	cancelCh  chan struct{}
	gateCh    chan struct{}
}

func newFakeUpstream(t *testing.T) *fakeUpstream {
	t.Helper()
	u := &fakeUpstream{
		cancelCh: make(chan struct{}, 4),
		gateCh:   make(chan struct{}),
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/token", u.handleToken)
	mux.HandleFunc("/v1/chat/completions", u.handleChat)
	u.server = httptest.NewServer(mux)
	t.Cleanup(u.server.Close)
	return u
}

func (u *fakeUpstream) records() (upstreamRecord, int) {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.last, u.tokenHits
}

func (u *fakeUpstream) handleToken(w http.ResponseWriter, r *http.Request) {
	code := r.URL.Query().Get("code")
	var payload map[string]any
	switch code {
	case "auto-free", "code-free":
		payload = map[string]any{
			"refresh":   "refresh-free-1",
			"access":    "access-free-1",
			"expires":   int64(1893456000000),
			"accountId": "free-acct",
		}
	case "auto-ultra", "code-ultra":
		payload = map[string]any{
			"refresh":   "refresh-ultra-1",
			"access":    "access-ultra-1",
			"expires":   int64(1893456000000),
			"accountId": "ultra-acct",
		}
	default:
		http.Error(w, `{"error":"unknown code"}`, http.StatusBadRequest)
		return
	}
	u.mu.Lock()
	u.tokenHits++
	u.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(payload)
}

func (u *fakeUpstream) handleChat(w http.ResponseWriter, r *http.Request) {
	bodyBytes, _ := io.ReadAll(r.Body)
	u.mu.Lock()
	u.last = upstreamRecord{
		Path:          r.URL.Path,
		Authorization: r.Header.Get("Authorization"),
		Account:       r.Header.Get("X-Fake-Account"),
		Body:          string(bodyBytes),
	}
	u.mu.Unlock()
	mode := r.Header.Get("X-Test-Mode")
	switch mode {
	case "unauthorized":
		http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
		return
	case "precondition":
		http.Error(w, `{"error":"precondition"}`, http.StatusPreconditionFailed)
		return
	case "rate-limit":
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Retry-After", "7")
		w.Header().Set("X-Should-Retry", "false")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":"rate limited"}`))
		return
	case "bad-gateway":
		http.Error(w, `{"error":"bad gateway"}`, http.StatusBadGateway)
		return
	}
	var payload struct {
		Model  string `json:"model"`
		Stream bool   `json:"stream"`
	}
	_ = json.Unmarshal(bodyBytes, &payload)
	account := r.Header.Get("X-Fake-Account")
	if payload.Stream {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)
		_, _ = fmt.Fprintf(w, "data: {\"chunk\":1,\"account\":%q}\n\n", account)
		if flusher != nil {
			flusher.Flush()
		}
		if mode == "cancel" {
			select {
			case <-r.Context().Done():
				select {
				case u.cancelCh <- struct{}{}:
				default:
				}
			case <-time.After(5 * time.Second):
			}
			return
		}
		if r.Header.Get("X-Test-Gate") == "1" {
			select {
			case <-u.gateCh:
			case <-r.Context().Done():
				return
			}
		}
		time.Sleep(10 * time.Millisecond)
		_, _ = w.Write([]byte("data: {\"chunk\":2}\n\n"))
		if flusher != nil {
			flusher.Flush()
		}
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
		if flusher != nil {
			flusher.Flush()
		}
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"id":            "resp-1",
		"object":        "chat.completion",
		"model":         payload.Model,
		"account":       account,
		"authorization": r.Header.Get("Authorization"),
	})
}

func requireBun(t *testing.T) string {
	t.Helper()
	p, err := defaultEnsureBun(context.Background())
	if err != nil {
		t.Skip("bun is not installed")
	}
	return p
}

func writeFakeProviderPackage(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	files := map[string]string{
		"package.json": `{"name":"opencode-gemini-app-test","version":"0.1.33","type":"module","exports":{".":{"import":"./index.mjs"}}}`,
		"index.mjs":    fakeGeminiPluginJS,
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func newProviderTestManager(t *testing.T, bunPath string) (*Manager, *secret.Store, *provider.Registry) {
	t.Helper()
	root := t.TempDir()
	secrets := secret.New(filepath.Join(root, "secrets"))
	m, err := NewManager(filepath.Join(root, "opencode-providers"), secrets, WithBunEnsurer(func(ctx context.Context) (string, error) {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		return bunPath, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close() })
	reg := provider.NewRegistry()
	if err := m.BindProviderRegistry(reg, nil); err != nil {
		t.Fatalf("BindProviderRegistry: %v", err)
	}
	return m, secrets, reg
}

func installTestProvider(t *testing.T, m *Manager, src, baseURL string) TrustedPackageRecord {
	t.Helper()
	rec, err := m.Install(context.Background(), InstallRequest{
		Source:  src,
		Trust:   true,
		Options: map[string]any{"baseURL": baseURL},
	})
	if err != nil {
		t.Fatalf("Install: %v", err)
	}
	return rec
}

type testProviderModule interface {
	provider.Module
	TransportFor(provider.TargetContext) (http.RoundTripper, bool)
	ManagesAuthHeaders() bool
	ExtractScrubValues(string) []string
	EligibleModels(context.Context, provider.TargetContext) (map[string]bool, bool, error)
	ProbeQuota(context.Context, *http.Client, provider.TargetContext, string) (api.RemoteQuotaJSON, error)
}

func lookupTestModule(t *testing.T, reg *provider.Registry, providerID string) testProviderModule {
	t.Helper()
	mod, ok := reg.LookupModule(providerID)
	if !ok {
		t.Fatalf("provider module %q is not registered", providerID)
	}
	tm, ok := mod.(testProviderModule)
	if !ok {
		t.Fatalf("provider module %q does not implement optional transport/quota methods", providerID)
	}
	return tm
}

func loginWithCode(t *testing.T, m *Manager, code, planID string) LoginCompleteResult {
	t.Helper()
	ctx := context.Background()
	started, err := m.StartLogin(ctx, "gemini-app", 1)
	if err != nil {
		t.Fatalf("StartLogin code: %v", err)
	}
	if started.Method != "code" {
		t.Fatalf("StartLogin method = %q, want code", started.Method)
	}
	if started.URL == "" || started.SessionID == "" {
		t.Fatalf("StartLogin returned incomplete result: %+v", started)
	}
	res, err := m.CompleteLogin(ctx, started.SessionID, started.ProviderID, planID,
		"https://app.example/callback?code="+url.QueryEscape(code)+"&state=fake-code-state")
	if err != nil {
		t.Fatalf("CompleteLogin code: %v", err)
	}
	return res
}

func loginWithAuto(t *testing.T, m *Manager, code, planID string) LoginCompleteResult {
	t.Helper()
	ctx := context.Background()
	started, err := m.StartLogin(ctx, "gemini-app", 0)
	if err != nil {
		t.Fatalf("StartLogin auto: %v", err)
	}
	if started.Method != "auto" {
		t.Fatalf("StartLogin method = %q, want auto", started.Method)
	}
	u, err := url.Parse(started.URL)
	if err != nil || u.Hostname() != "127.0.0.1" {
		t.Fatalf("auto login url = %q, want loopback URL", started.URL)
	}
	trigger := "http://" + u.Host + "/callback?code=" + url.QueryEscape(code) + "&state=fake-state"
	resp, err := http.Get(trigger)
	if err != nil {
		t.Fatalf("trigger loopback callback: %v", err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("loopback callback status = %d", resp.StatusCode)
	}
	res, err := m.CompleteLogin(ctx, started.SessionID, started.ProviderID, planID, "")
	if err != nil {
		t.Fatalf("CompleteLogin auto: %v", err)
	}
	return res
}

func isolateUserDirs(t *testing.T) []string {
	t.Helper()
	base := t.TempDir()
	home := filepath.Join(base, "home")
	config := filepath.Join(base, "config")
	data := filepath.Join(base, "data")
	cache := filepath.Join(base, "cache")
	for _, d := range []string{home, config, data, cache} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", config)
	t.Setenv("XDG_DATA_HOME", data)
	t.Setenv("XDG_CACHE_HOME", cache)
	return []string{home, config, data, cache}
}

func assertDirsEmpty(t *testing.T, dirs []string) {
	t.Helper()
	for _, d := range dirs {
		entries, err := os.ReadDir(d)
		if err != nil {
			t.Fatalf("ReadDir(%s): %v", d, err)
		}
		if len(entries) != 0 {
			t.Fatalf("unexpected files written under isolated dir %s: %v", d, entries)
		}
	}
}

func assertNoSecretsInJSON(t *testing.T, label string, v any, tokens ...string) {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal %s: %v", label, err)
	}
	s := string(b)
	for _, tok := range tokens {
		if tok != "" && strings.Contains(s, tok) {
			t.Fatalf("%s leaked secret token %q: %s", label, tok, s)
		}
	}
}

func readSecret(t *testing.T, store *secret.Store, ref string) string {
	t.Helper()
	raw, err := store.Get(ref)
	if err != nil {
		t.Fatalf("secret.Get(%s): %v", ref, err)
	}
	return raw
}

func TestCredentialsAndSecretRefs(t *testing.T) {
	refA := SecretRefForPlan("gemini-app", "plan-a")
	refB := SecretRefForPlan("gemini-app", "plan-b")
	if refA == refB {
		t.Fatalf("distinct plans produced identical ref %q", refA)
	}
	for _, ref := range []string{
		refA,
		SecretRefForPlan("Gemini App!", "Plan With Spaces And A Very Long Name That Exceeds Limits 0123456789"),
	} {
		if err := secret.ValidRef(ref); err != nil {
			t.Fatalf("SecretRefForPlan produced invalid ref %q: %v", ref, err)
		}
		if len(ref) > 64 {
			t.Fatalf("ref %q exceeds 64 chars", ref)
		}
	}
	long := SecretRefForPlan(strings.Repeat("provider", 10), strings.Repeat("plan", 20))
	if long != SecretRefForPlan(strings.Repeat("provider", 10), strings.Repeat("plan", 20)) {
		t.Fatal("SecretRefForPlan is not deterministic")
	}
	if err := secret.ValidRef(long); err != nil {
		t.Fatalf("long ref invalid: %q: %v", long, err)
	}

	cred := OAuthCredential{
		Type:      "oauth",
		Refresh:   "refresh-token-123",
		Access:    "access-token-456",
		Expires:   1893456000000,
		AccountID: "acct-1",
		Provider:  "gemini-app",
		UpdatedAt: "2026-12-28T00:00:00Z",
	}
	raw, err := MarshalOAuthCredential(cred)
	if err != nil {
		t.Fatalf("MarshalOAuthCredential: %v", err)
	}
	parsed, err := ParseOAuthCredential(raw)
	if err != nil {
		t.Fatalf("ParseOAuthCredential: %v", err)
	}
	if parsed != cred {
		t.Fatalf("parsed credential mismatch: %+v", parsed)
	}
	values := ScrubValues(raw)
	for _, want := range []string{raw, cred.Refresh, cred.Access} {
		found := false
		for _, got := range values {
			if got == want {
				found = true
			}
		}
		if !found {
			t.Fatalf("ScrubValues missing %q: %v", want, values)
		}
	}
	if len(values) != 3 {
		t.Fatalf("ScrubValues = %d values, want 3", len(values))
	}
	summary, ok := SafeSummary(raw)
	if !ok {
		t.Fatal("SafeSummary failed")
	}
	if summary.Type != "oauth" || summary.AccountID != "acct-1" || summary.Provider != "gemini-app" ||
		summary.ExpiresAt != cred.Expires || !summary.HasRefresh || summary.UpdatedAt != cred.UpdatedAt {
		t.Fatalf("unexpected summary: %+v", summary)
	}
	assertNoSecretsInJSON(t, "AccountSummary", summary, cred.Access, cred.Refresh, raw)
	if _, ok := SafeSummary("not-json"); ok {
		t.Fatal("SafeSummary accepted invalid JSON")
	}
	if _, err := ParseOAuthCredential(`{"type":"oauth"}`); err == nil {
		t.Fatal("ParseOAuthCredential accepted tokenless oauth credential")
	}
}

func TestInstallExplicitTrustInspectAndRegistry(t *testing.T) {
	bunPath := requireBun(t)
	dirs := isolateUserDirs(t)
	upstream := newFakeUpstream(t)
	src := writeFakeProviderPackage(t)
	m, _, reg := newProviderTestManager(t, bunPath)

	if _, err := m.Install(context.Background(), InstallRequest{
		Source:  src,
		Trust:   false,
		Options: map[string]any{"baseURL": upstream.server.URL},
	}); err == nil || !strings.Contains(strings.ToLower(err.Error()), "trust") {
		t.Fatalf("Install without trust error = %v, want trust rejection", err)
	}
	if len(m.List()) != 0 {
		t.Fatal("untrusted install persisted a record")
	}

	rec := installTestProvider(t, m, src, upstream.server.URL)
	if !rec.Trusted || !rec.Enabled {
		t.Fatalf("record trust/enabled = %v/%v, want true/true", rec.Trusted, rec.Enabled)
	}
	if rec.ProviderID != "gemini-app" || rec.DisplayName != "Gemini App" || rec.BaseURL != upstream.server.URL {
		t.Fatalf("unexpected record metadata: %+v", rec)
	}
	if len(rec.Models) != 3 || len(rec.AuthMethods) != 2 || !rec.HasUsage || !rec.HasModelFilter {
		t.Fatalf("unexpected inspected capabilities: models=%d methods=%d usage=%v filter=%v",
			len(rec.Models), len(rec.AuthMethods), rec.HasUsage, rec.HasModelFilter)
	}
	var shared DiscoveredModel
	for _, model := range rec.Models {
		if model.ID == "shared-model" {
			shared = model
		}
	}
	if shared.ID != "shared-model" || shared.ContextWindow != 128000 || shared.MaxOutputTokens != 8192 ||
		!shared.Reasoning || !shared.ToolCall || !hasModality(shared.Modalities.Input, "image") {
		t.Fatalf("unexpected shared model discovery: %+v", shared)
	}
	if rec.AuthMethods[0].Type != "oauth" || rec.AuthMethods[0].Label != "Gemini App (Loopback)" {
		t.Fatalf("unexpected auth methods: %+v", rec.AuthMethods)
	}
	if _, err := os.Stat(rec.EntryPath()); err != nil {
		t.Fatalf("installed entry missing: %v", err)
	}
	trustedInfo, err := os.Stat(filepath.Join(m.Dir, trustedFileName))
	if err != nil {
		t.Fatalf("trusted.json missing: %v", err)
	}
	if trustedInfo.Mode().Perm() != 0o600 {
		t.Fatalf("trusted.json mode = %o, want 600", trustedInfo.Mode().Perm())
	}

	mod := lookupTestModule(t, reg, "gemini-app")
	spec := mod.Spec()
	if spec.ID != "gemini-app" || spec.Endpoints[protocol.ProtocolOpenAIChat].BaseURL != upstream.server.URL {
		t.Fatalf("unexpected module spec: %+v", spec)
	}
	if spec.Models["shared-model"].ContextWindow != 128000 || spec.Models["ultra-model"].MaxOutputTokens != 65536 {
		t.Fatalf("unexpected model defaults: %+v", spec.Models)
	}
	if len(spec.PluginAuthMethods) != 1 || spec.PluginAuthMethods[0].Kind != provider.OAuthSIWC {
		t.Fatalf("unexpected auth methods: %+v", spec.PluginAuthMethods)
	}
	if !mod.ManagesAuthHeaders() {
		t.Fatal("ManagesAuthHeaders = false, want true")
	}
	scrub := mod.ExtractScrubValues(`{"type":"oauth","access":"tok-abcdef","refresh":"ref-abcdef"}`)
	if len(scrub) < 3 {
		t.Fatalf("ExtractScrubValues = %v, want raw plus tokens", scrub)
	}
	owner, ok := reg.Owner("gemini-app")
	if !ok || owner != "opencode:"+rec.ID {
		t.Fatalf("registry owner = %q (ok=%v), want opencode:%s", owner, ok, rec.ID)
	}
	if err := m.SetEnabled(rec.ID, false); err != nil {
		t.Fatalf("SetEnabled false: %v", err)
	}
	if _, ok := reg.LookupModule("gemini-app"); ok {
		t.Fatal("disabled package remained registered")
	}
	if err := m.SetEnabled(rec.ID, true); err != nil {
		t.Fatalf("SetEnabled true: %v", err)
	}
	if _, ok := reg.LookupModule("gemini-app"); !ok {
		t.Fatal("enabled package was not re-registered")
	}
	if err := m.Uninstall(rec.ID); err != nil {
		t.Fatalf("Uninstall: %v", err)
	}
	if _, ok := reg.LookupModule("gemini-app"); ok {
		t.Fatal("uninstalled package remained registered")
	}
	if _, err := os.Stat(rec.Path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("uninstalled package dir still exists: %v", err)
	}
	assertDirsEmpty(t, dirs)
}

func makeProviderTarball(t *testing.T, unsafe bool) string {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	add := func(name string, body []byte, mode int64) {
		if err := tw.WriteHeader(&tar.Header{
			Name:     name,
			Mode:     mode,
			Size:     int64(len(body)),
			Typeflag: tar.TypeReg,
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(body); err != nil {
			t.Fatal(err)
		}
	}
	add("package/package.json", []byte(`{"name":"tarball-gemini-app","version":"1.0.0","type":"module","main":"./index.mjs"}`), 0o644)
	add("package/index.mjs", []byte(fakeGeminiPluginJS), 0o644)
	if unsafe {
		add("../evil.txt", []byte("escape"), 0o644)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "provider.tgz")
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestInstallLocalTarballAndRejectsUnsafePaths(t *testing.T) {
	bunPath := requireBun(t)
	upstream := newFakeUpstream(t)
	m, _, _ := newProviderTestManager(t, bunPath)

	unsafeTgz := makeProviderTarball(t, true)
	extractDest := t.TempDir()
	if err := extractTarball(unsafeTgz, extractDest); err == nil {
		t.Fatal("extractTarball accepted unsafe path")
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(extractDest), "evil.txt")); err == nil {
		t.Fatal("tarball traversal wrote outside destination")
	}

	tgz := makeProviderTarball(t, false)
	rec := installTestProvider(t, m, tgz, upstream.server.URL)
	if rec.ProviderID != "gemini-app" || rec.Name != "tarball-gemini-app" {
		t.Fatalf("unexpected tarball record: %+v", rec)
	}
	if _, ok := m.FindByProvider("gemini-app"); !ok {
		t.Fatal("FindByProvider failed after tarball install")
	}
}

func TestOAuthAutoAndCodeFlowsIsolation(t *testing.T) {
	bunPath := requireBun(t)
	dirs := isolateUserDirs(t)
	upstream := newFakeUpstream(t)
	src := writeFakeProviderPackage(t)
	m, secrets, _ := newProviderTestManager(t, bunPath)
	installTestProvider(t, m, src, upstream.server.URL)

	autoRes := loginWithAuto(t, m, "auto-free", "plan-auto")
	if autoRes.CredentialRef != SecretRefForPlan("gemini-app", "plan-auto") {
		t.Fatalf("auto credentialRef = %q", autoRes.CredentialRef)
	}
	if autoRes.Account.Type != "oauth" || autoRes.Account.AccountID != "free-acct" ||
		autoRes.Account.Provider != "gemini-app" || !autoRes.Account.HasRefresh ||
		autoRes.Account.ExpiresAt != 1893456000000 || autoRes.Account.UpdatedAt == "" {
		t.Fatalf("unexpected auto account summary: %+v", autoRes.Account)
	}
	if got := append([]string(nil), autoRes.EligibleModels...); len(got) != 2 || got[0] != "free-model" || got[1] != "shared-model" {
		t.Fatalf("auto eligible models = %v, want [free-model shared-model]", got)
	}
	assertNoSecretsInJSON(t, "LoginCompleteResult", autoRes,
		"access-free-1", "refresh-free-1", "access-ultra-1", "refresh-ultra-1")

	rawAuto := readSecret(t, secrets, autoRes.CredentialRef)
	credAuto, err := ParseOAuthCredential(rawAuto)
	if err != nil {
		t.Fatalf("parse auto secret: %v", err)
	}
	if credAuto.Access != "access-free-1" || credAuto.Refresh != "refresh-free-1" {
		t.Fatalf("unexpected auto credential: %+v", credAuto)
	}
	fi, err := os.Stat(filepath.Join(secrets.Dir, autoRes.CredentialRef))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("secret file mode = %o, want 600", fi.Mode().Perm())
	}

	codeRes := loginWithCode(t, m, "code-ultra", "plan-code")
	if codeRes.Account.AccountID != "ultra-acct" {
		t.Fatalf("code account summary = %+v", codeRes.Account)
	}
	if got := append([]string(nil), codeRes.EligibleModels...); len(got) != 3 {
		t.Fatalf("code eligible models = %v, want 3 models", got)
	}
	rawCode := readSecret(t, secrets, codeRes.CredentialRef)
	credCode, err := ParseOAuthCredential(rawCode)
	if err != nil {
		t.Fatalf("parse code secret: %v", err)
	}
	if credCode.Access != "access-ultra-1" || credCode.AccountID != "ultra-acct" {
		t.Fatalf("unexpected code credential: %+v", credCode)
	}

	status := m.AccountStatus("gemini-app", "plan-auto", autoRes.CredentialRef)
	if !status.Present || status.Summary.AccountID != "free-acct" {
		t.Fatalf("unexpected account status: %+v", status)
	}
	assertNoSecretsInJSON(t, "AccountStatus", status, "access-free-1", "refresh-free-1")
	if got := m.AccountStatus("gemini-app", "missing", ""); got.Present {
		t.Fatalf("missing plan reported present: %+v", got)
	}

	// Cancelling a code-flow session removes it and rejects later completion.
	started, err := m.StartLogin(context.Background(), "gemini-app", 1)
	if err != nil {
		t.Fatalf("StartLogin for cancel: %v", err)
	}
	if err := m.CancelLogin(context.Background(), started.SessionID); err != nil {
		t.Fatalf("CancelLogin: %v", err)
	}
	if _, err := m.CompleteLogin(context.Background(), started.SessionID, started.ProviderID, "plan-cancel", "code-free"); err == nil {
		t.Fatal("CompleteLogin succeeded after CancelLogin")
	}
	if m.AccountStatus("gemini-app", "plan-cancel", "").Present {
		t.Fatal("cancelled login persisted a credential")
	}

	entries, err := os.ReadDir(secrets.Dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Fatalf("secret store entries = %d, want exactly 2 plan credentials", len(entries))
	}
	assertDirsEmpty(t, dirs)
}

func TestMultiPlanIsolationRefreshModelsAndQuota(t *testing.T) {
	bunPath := requireBun(t)
	upstream := newFakeUpstream(t)
	src := writeFakeProviderPackage(t)
	m, secrets, reg := newProviderTestManager(t, bunPath)
	installTestProvider(t, m, src, upstream.server.URL)

	planA := loginWithCode(t, m, "code-free", "plan-a")
	planB := loginWithCode(t, m, "code-ultra", "plan-b")
	if planA.CredentialRef == planB.CredentialRef {
		t.Fatal("plan A and plan B share a credential reference")
	}
	mod := lookupTestModule(t, reg, "gemini-app")
	targetA := provider.TargetContext{
		ProviderID:    "gemini-app",
		PlanID:        "plan-a",
		CredentialRef: planA.CredentialRef,
		Protocol:      protocol.ProtocolOpenAIChat,
		BaseURL:       upstream.server.URL,
	}
	targetB := provider.TargetContext{
		ProviderID:    "gemini-app",
		PlanID:        "plan-b",
		CredentialRef: planB.CredentialRef,
		Protocol:      protocol.ProtocolOpenAIChat,
		BaseURL:       upstream.server.URL,
	}

	// Per-account model filtering.
	modelsA, supportedA, err := mod.EligibleModels(context.Background(), targetA)
	if err != nil || !supportedA {
		t.Fatalf("EligibleModels A = (%v, %v, %v)", modelsA, supportedA, err)
	}
	if len(modelsA) != 2 || !modelsA["free-model"] || !modelsA["shared-model"] || modelsA["ultra-model"] {
		t.Fatalf("plan A models = %v", modelsA)
	}
	modelsB, supportedB, err := mod.EligibleModels(context.Background(), targetB)
	if err != nil || !supportedB {
		t.Fatalf("EligibleModels B = (%v, %v, %v)", modelsB, supportedB, err)
	}
	if len(modelsB) != 3 || !modelsB["ultra-model"] {
		t.Fatalf("plan B models = %v", modelsB)
	}
	listA, err := m.EligibleModelsForAccount(context.Background(), "gemini-app", "plan-a", planA.CredentialRef, false)
	if err != nil {
		t.Fatalf("EligibleModelsForAccount A: %v", err)
	}
	if got := strings.Join(listA, ","); got != "free-model,shared-model" {
		t.Fatalf("EligibleModelsForAccount A = %q", got)
	}

	// Trigger a token refresh rotation on plan A via client.auth.set.
	rt, ok := mod.TransportFor(targetA)
	if !ok {
		t.Fatal("TransportFor returned false")
	}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost,
		upstream.server.URL+"/v1/chat/completions",
		strings.NewReader(`{"model":"shared-model","stream":false}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Test-Trigger-Refresh", "1")
	req.Header.Set("Authorization", "Bearer caller-should-not-pass")
	resp, err := rt.RoundTrip(req)
	if err != nil {
		t.Fatalf("refresh RoundTrip: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("refresh response status = %d body=%s", resp.StatusCode, body)
	}
	recLast, tokenHits := upstream.records()
	if tokenHits != 2 {
		t.Fatalf("token endpoint hits = %d, want 2 (logins only)", tokenHits)
	}
	if recLast.Authorization != "Bearer access-free-2" || recLast.Account != "free-acct" {
		t.Fatalf("upstream refresh request = %+v", recLast)
	}

	// Plan A secret rotated; plan B untouched.
	rawA := readSecret(t, secrets, planA.CredentialRef)
	credA, err := ParseOAuthCredential(rawA)
	if err != nil {
		t.Fatalf("parse rotated plan A: %v", err)
	}
	if credA.Access != "access-free-2" || credA.Refresh != "refresh-free-2" {
		t.Fatalf("plan A credential did not rotate: %+v", credA)
	}
	rawB := readSecret(t, secrets, planB.CredentialRef)
	credB, err := ParseOAuthCredential(rawB)
	if err != nil {
		t.Fatalf("parse plan B: %v", err)
	}
	if credB.Access != "access-ultra-1" || credB.Refresh != "refresh-ultra-1" {
		t.Fatalf("plan B credential was modified by plan A refresh: %+v", credB)
	}

	// Model eligibility cache for plan A was invalidated by the auth persist.
	modelsAAfter, _, err := mod.EligibleModels(context.Background(), targetA)
	if err != nil {
		t.Fatalf("EligibleModels A after refresh: %v", err)
	}
	if !modelsAAfter["refreshed-model"] || modelsAAfter["ultra-model"] {
		t.Fatalf("plan A models after refresh = %v, want refreshed-model present and ultra absent", modelsAAfter)
	}
	modelsBAfter, _, err := mod.EligibleModels(context.Background(), targetB)
	if err != nil {
		t.Fatalf("EligibleModels B after refresh: %v", err)
	}
	if len(modelsBAfter) != 3 || !modelsBAfter["ultra-model"] {
		t.Fatalf("plan B models after plan A refresh = %v", modelsBAfter)
	}

	// Plan B request still authenticates with plan B's token.
	rtB, _ := mod.TransportFor(targetB)
	reqB, _ := http.NewRequestWithContext(context.Background(), http.MethodPost,
		upstream.server.URL+"/v1/chat/completions",
		strings.NewReader(`{"model":"ultra-model","stream":false}`))
	reqB.Header.Set("Content-Type", "application/json")
	respB, err := rtB.RoundTrip(reqB)
	if err != nil {
		t.Fatalf("plan B RoundTrip: %v", err)
	}
	_, _ = io.ReadAll(respB.Body)
	_ = respB.Body.Close()
	recLast, _ = upstream.records()
	if recLast.Authorization != "Bearer access-ultra-1" || recLast.Account != "ultra-acct" {
		t.Fatalf("plan B upstream request = %+v", recLast)
	}

	// Per-account usage probes return distinct tiers and windows.
	quotaA, err := mod.ProbeQuota(context.Background(), nil, targetA, rawA)
	if err != nil {
		t.Fatalf("ProbeQuota A: %v", err)
	}
	if quotaA.PlanTier != "Free" || len(quotaA.Windows) != 1 || quotaA.Windows[0].Name != "5 hours" ||
		quotaA.Windows[0].UsagePct == nil || *quotaA.Windows[0].UsagePct != 12.5 ||
		quotaA.Windows[0].ResetAt == nil || quotaA.Windows[0].ResetAt.Format(time.RFC3339) != "2026-12-29T01:02:03Z" {
		t.Fatalf("unexpected plan A quota: %+v", quotaA)
	}
	quotaB, err := mod.ProbeQuota(context.Background(), nil, targetB, rawB)
	if err != nil {
		t.Fatalf("ProbeQuota B: %v", err)
	}
	if quotaB.PlanTier != "Ultra" || len(quotaB.Windows) != 2 ||
		quotaB.Windows[0].UsagePct == nil || *quotaB.Windows[0].UsagePct != 42 ||
		quotaB.Windows[1].Name != "Weekly" || quotaB.Windows[1].UsagePct == nil || *quotaB.Windows[1].UsagePct != 7.5 ||
		quotaB.Windows[1].ResetAt == nil || quotaB.Windows[1].ResetAt.Format(time.RFC3339) != "2027-01-05T00:00:00Z" {
		t.Fatalf("unexpected plan B quota: %+v", quotaB)
	}

	// Usage errors must never leak tokens.
	bogusRef := SecretRefForPlan("gemini-app", "bogus-plan")
	secretToken := "super-secret-access-token-xyz"
	bogusCred := OAuthCredential{
		Type:      "oauth",
		Refresh:   "super-secret-refresh-token-xyz",
		Access:    secretToken,
		AccountID: "bogus-acct",
		Provider:  "gemini-app",
	}
	bogusRaw, err := MarshalOAuthCredential(bogusCred)
	if err != nil {
		t.Fatal(err)
	}
	if err := secrets.Set(bogusRef, bogusRaw); err != nil {
		t.Fatal(err)
	}
	_, err = mod.ProbeQuota(context.Background(), nil, provider.TargetContext{
		ProviderID:    "gemini-app",
		PlanID:        "bogus-plan",
		CredentialRef: bogusRef,
	}, bogusRaw)
	if err == nil {
		t.Fatal("ProbeQuota for unknown account unexpectedly succeeded")
	}
	if strings.Contains(err.Error(), secretToken) || strings.Contains(err.Error(), "super-secret-refresh-token-xyz") {
		t.Fatalf("ProbeQuota error leaked token: %s", err.Error())
	}
}

func TestTransportStreamingCancellationAndErrors(t *testing.T) {
	bunPath := requireBun(t)
	upstream := newFakeUpstream(t)
	src := writeFakeProviderPackage(t)
	m, secrets, reg := newProviderTestManager(t, bunPath)
	installTestProvider(t, m, src, upstream.server.URL)
	login := loginWithCode(t, m, "code-free", "plan-stream")
	_ = readSecret(t, secrets, login.CredentialRef)
	mod := lookupTestModule(t, reg, "gemini-app")
	target := provider.TargetContext{
		ProviderID:    "gemini-app",
		PlanID:        "plan-stream",
		CredentialRef: login.CredentialRef,
		Protocol:      protocol.ProtocolOpenAIChat,
		BaseURL:       upstream.server.URL,
	}
	roundTrip := func(t *testing.T, ctx context.Context, body string, headers map[string]string) (*http.Response, error) {
		t.Helper()
		rt, ok := mod.TransportFor(target)
		if !ok {
			t.Fatal("TransportFor returned false")
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost,
			upstream.server.URL+"/v1/chat/completions", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer caller-token-must-be-stripped")
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		return rt.RoundTrip(req)
	}

	t.Run("non-streaming JSON", func(t *testing.T) {
		resp, err := roundTrip(t, context.Background(), `{"model":"shared-model","stream":false}`, nil)
		if err != nil {
			t.Fatalf("RoundTrip: %v", err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status = %d body=%s", resp.StatusCode, body)
		}
		var out map[string]any
		if err := json.Unmarshal(body, &out); err != nil {
			t.Fatalf("decode response: %v body=%s", err, body)
		}
		if out["model"] != "shared-model" || out["account"] != "free-acct" ||
			out["authorization"] != "Bearer access-free-1" {
			t.Fatalf("unexpected completion response: %v", out)
		}
		rec, _ := upstream.records()
		if rec.Account != "free-acct" || rec.Authorization != "Bearer access-free-1" {
			t.Fatalf("unexpected upstream record: %+v", rec)
		}
		if !strings.Contains(rec.Body, `"model":"shared-model"`) {
			t.Fatalf("upstream body did not preserve request JSON: %s", rec.Body)
		}
	})

	t.Run("streaming SSE incremental", func(t *testing.T) {
		resp, err := roundTrip(t, context.Background(), `{"model":"shared-model","stream":true}`,
			map[string]string{"X-Test-Gate": "1"})
		if err != nil {
			t.Fatalf("RoundTrip: %v", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status = %d", resp.StatusCode)
		}
		if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "text/event-stream") {
			t.Fatalf("content-type = %q, want text/event-stream", ct)
		}
		reader := bufio.NewReader(resp.Body)
		first, err := reader.ReadString('\n')
		if err != nil {
			t.Fatalf("read first SSE line: %v", err)
		}
		if !strings.Contains(first, `"chunk":1`) {
			t.Fatalf("first SSE line = %q", first)
		}
		sep, err := reader.ReadString('\n')
		if err != nil {
			t.Fatalf("read first SSE separator: %v", err)
		}
		if sep != "\n" {
			t.Fatalf("first SSE separator = %q", sep)
		}
		secondCh := make(chan string, 1)
		secondErr := make(chan error, 1)
		go func() {
			line, err := reader.ReadString('\n')
			if err != nil {
				secondErr <- err
				return
			}
			secondCh <- line
		}()
		select {
		case line := <-secondCh:
			t.Fatalf("second SSE chunk arrived before release: %q", line)
		case err := <-secondErr:
			t.Fatalf("second SSE read failed before release: %v", err)
		case <-time.After(100 * time.Millisecond):
		}
		close(upstream.gateCh)
		select {
		case line := <-secondCh:
			if !strings.Contains(line, `"chunk":2`) {
				t.Fatalf("second SSE line = %q", line)
			}
		case err := <-secondErr:
			t.Fatalf("second SSE read failed: %v", err)
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for second SSE chunk")
		}
		rest, err := io.ReadAll(reader)
		if err != nil {
			t.Fatalf("read remaining SSE: %v", err)
		}
		if !strings.Contains(string(rest), "[DONE]") {
			t.Fatalf("remaining SSE missing [DONE]: %q", rest)
		}
	})

	t.Run("mid-stream cancellation aborts upstream", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		resp, err := roundTrip(t, ctx, `{"model":"shared-model","stream":true}`,
			map[string]string{"X-Test-Mode": "cancel"})
		if err != nil {
			cancel()
			t.Fatalf("RoundTrip: %v", err)
		}
		reader := bufio.NewReader(resp.Body)
		first, err := reader.ReadString('\n')
		if err != nil {
			cancel()
			_ = resp.Body.Close()
			t.Fatalf("read first SSE line: %v", err)
		}
		if !strings.Contains(first, `"chunk":1`) {
			cancel()
			_ = resp.Body.Close()
			t.Fatalf("first SSE line = %q", first)
		}
		cancel()
		select {
		case <-upstream.cancelCh:
		case <-time.After(3 * time.Second):
			_ = resp.Body.Close()
			t.Fatal("upstream request was not aborted after Go context cancellation")
		}
		_ = resp.Body.Close()
	})

	t.Run("error statuses and headers preserved", func(t *testing.T) {
		cases := []struct {
			mode   string
			status int
			header map[string]string
		}{
			{mode: "unauthorized", status: http.StatusUnauthorized},
			{mode: "precondition", status: http.StatusPreconditionFailed},
			{mode: "rate-limit", status: http.StatusTooManyRequests, header: map[string]string{
				"Retry-After":    "7",
				"X-Should-Retry": "false",
				"Content-Type":   "application/json",
			}},
			{mode: "bad-gateway", status: http.StatusBadGateway},
		}
		for _, tc := range cases {
			t.Run(tc.mode, func(t *testing.T) {
				resp, err := roundTrip(t, context.Background(), `{"model":"shared-model"}`,
					map[string]string{"X-Test-Mode": tc.mode})
				if err != nil {
					t.Fatalf("RoundTrip: %v", err)
				}
				body, _ := io.ReadAll(resp.Body)
				_ = resp.Body.Close()
				if resp.StatusCode != tc.status {
					t.Fatalf("status = %d, want %d body=%s", resp.StatusCode, tc.status, body)
				}
				for k, v := range tc.header {
					if got := resp.Header.Get(k); got != v {
						t.Fatalf("header %s = %q, want %q", k, got, v)
					}
				}
			})
		}
	})
}

func TestLogoutDeletesSecretAndInvalidatesHostCaches(t *testing.T) {
	bunPath := requireBun(t)
	upstream := newFakeUpstream(t)
	src := writeFakeProviderPackage(t)
	m, secrets, reg := newProviderTestManager(t, bunPath)
	installTestProvider(t, m, src, upstream.server.URL)
	login := loginWithCode(t, m, "code-free", "plan-logout")
	mod := lookupTestModule(t, reg, "gemini-app")
	target := provider.TargetContext{
		ProviderID:    "gemini-app",
		PlanID:        "plan-logout",
		CredentialRef: login.CredentialRef,
		Protocol:      protocol.ProtocolOpenAIChat,
		BaseURL:       upstream.server.URL,
	}
	if models, _, err := mod.EligibleModels(context.Background(), target); err != nil || len(models) != 2 {
		t.Fatalf("pre-logout EligibleModels = (%v, %v)", models, err)
	}
	if !m.host.running() {
		t.Fatal("host should be running before logout")
	}
	if err := m.Logout(context.Background(), "gemini-app", "plan-logout", login.CredentialRef); err != nil {
		t.Fatalf("Logout: %v", err)
	}
	if _, err := secrets.Get(login.CredentialRef); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("secret still present after logout: %v", err)
	}
	status := m.AccountStatus("gemini-app", "plan-logout", login.CredentialRef)
	if status.Present {
		t.Fatalf("AccountStatus present after logout: %+v", status)
	}
	if _, _, err := mod.EligibleModels(context.Background(), target); err == nil {
		t.Fatal("EligibleModels succeeded after logout")
	}
	m.mu.Lock()
	handles := len(m.handles)
	m.mu.Unlock()
	if handles != 0 {
		t.Fatalf("account handles remaining after logout = %d, want 0", handles)
	}
	if err := m.Logout(context.Background(), "gemini-app", "plan-logout", "bad/ref"); err == nil {
		t.Fatal("Logout accepted an invalid credential ref")
	}
	// The host remains usable for a fresh login after logout.
	relogin := loginWithCode(t, m, "code-ultra", "plan-logout")
	if relogin.Account.AccountID != "ultra-acct" {
		t.Fatalf("relogin summary = %+v", relogin.Account)
	}
	models, _, err := mod.EligibleModels(context.Background(), provider.TargetContext{
		ProviderID:    "gemini-app",
		PlanID:        "plan-logout",
		CredentialRef: relogin.CredentialRef,
	})
	if err != nil {
		t.Fatalf("EligibleModels after relogin: %v", err)
	}
	var keys []string
	for k := range models {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	if strings.Join(keys, ",") != "free-model,shared-model,ultra-model" {
		t.Fatalf("relogin models = %v", keys)
	}
	// Force a quota sync path for the relogin credential to ensure the tunnel works.
	if q, err := mod.ProbeQuota(context.Background(), nil, target, ""); err != nil || q.PlanTier != "Ultra" {
		t.Fatalf("ProbeQuota after relogin = (%+v, %v)", q, err)
	}
}

func TestHostRestartsWithCachedAccountHandle(t *testing.T) {
	bunPath := requireBun(t)
	upstream := newFakeUpstream(t)
	src := writeFakeProviderPackage(t)
	m, _, reg := newProviderTestManager(t, bunPath)
	installTestProvider(t, m, src, upstream.server.URL)
	login := loginWithCode(t, m, "code-free", "plan-restart")
	mod := lookupTestModule(t, reg, "gemini-app")
	target := provider.TargetContext{
		ProviderID:    "gemini-app",
		PlanID:        "plan-restart",
		CredentialRef: login.CredentialRef,
		Protocol:      protocol.ProtocolOpenAIChat,
		BaseURL:       upstream.server.URL,
	}
	rt, ok := mod.TransportFor(target)
	if !ok {
		t.Fatal("TransportFor returned false")
	}
	roundTrip := func() (*http.Response, error) {
		req, err := http.NewRequestWithContext(context.Background(), http.MethodPost,
			upstream.server.URL+"/v1/chat/completions",
			strings.NewReader(`{"model":"shared-model","stream":false}`))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		return rt.RoundTrip(req)
	}
	resp, err := roundTrip()
	if err != nil {
		t.Fatalf("initial RoundTrip: %v", err)
	}
	_, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()

	// Simulate an unexpected host death by closing its stdin (which makes the
	// Bun host exit) and wait for the process to be reaped.
	m.host.mu.Lock()
	if m.host.stdin != nil {
		_ = m.host.stdin.Close()
		m.host.stdin = nil
	}
	waitCh := m.host.waitCh
	m.host.mu.Unlock()
	if waitCh == nil {
		t.Fatal("host wait channel missing")
	}
	select {
	case <-waitCh:
	case <-time.After(3 * time.Second):
		t.Fatal("host did not exit after stdin close")
	}

	resp, err = roundTrip()
	if err != nil {
		t.Fatalf("RoundTrip after host death: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status after restart = %d body=%s", resp.StatusCode, body)
	}
	if m.AccountStatus("gemini-app", "plan-restart", login.CredentialRef).Summary.AccountID != "free-acct" {
		t.Fatal("cached account binding/credential did not survive host restart")
	}
}
