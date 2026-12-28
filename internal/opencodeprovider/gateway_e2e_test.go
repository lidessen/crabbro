package opencodeprovider

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lidessen/crabbro/internal/capture"
	"github.com/lidessen/crabbro/internal/gateway"
	"github.com/lidessen/crabbro/internal/gateway/provider"
	"github.com/lidessen/crabbro/internal/ring"
	"github.com/lidessen/crabbro/internal/secret"
	"github.com/lidessen/crabbro/internal/session"
	"github.com/lidessen/crabbro/internal/shared"
)

type recordingSink struct {
	inner *capture.DefaultSink
	mu    sync.Mutex
	dump  bytes.Buffer
}

func newRecordingSink() *recordingSink {
	rb := ring.NewRequestBuffer(64)
	bc := capture.NewBodyCache(1<<20, 256<<10)
	eh := capture.NewEventHub()
	ss := session.New(64)
	return &recordingSink{inner: capture.NewDefaultSink(rb, bc, eh, ss, nil)}
}

func (s *recordingSink) Start(rec *shared.Request) *shared.Request {
	s.record("start", rec)
	return s.inner.Start(rec)
}

func (s *recordingSink) StoreBody(data []byte) shared.BodyRef {
	s.mu.Lock()
	s.dump.Write(data)
	s.dump.WriteByte('\n')
	s.mu.Unlock()
	return s.inner.StoreBody(data)
}

func (s *recordingSink) GetBody(ref shared.BodyRef) []byte { return s.inner.GetBody(ref) }

func (s *recordingSink) Emit(typ shared.EventType, id shared.RequestID, payload any) {
	s.record("emit", payload)
	s.inner.Emit(typ, id, payload)
}

func (s *recordingSink) NoteActivity(kind, sessionID, reqID, ruleID, summary string) {
	s.record("activity", summary)
	s.inner.NoteActivity(kind, sessionID, reqID, ruleID, summary)
}

func (s *recordingSink) Complete(rec *shared.Request) {
	s.record("complete", rec)
	s.inner.Complete(rec)
}

func (s *recordingSink) Resolve(id shared.RequestID) *shared.Request { return s.inner.Resolve(id) }
func (s *recordingSink) List(limit int) []*shared.Request           { return s.inner.List(limit) }
func (s *recordingSink) SessionStore() *session.Store               { return s.inner.SessionStore() }

func (s *recordingSink) record(tag string, v any) {
	b, _ := json.Marshal(v)
	s.mu.Lock()
	s.dump.WriteString(tag)
	s.dump.WriteByte(':')
	s.dump.Write(b)
	s.dump.WriteByte('\n')
	s.mu.Unlock()
}

func (s *recordingSink) allText() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.dump.String()
}

const e2eProviderJS = `
export default async function E2EGeminiPlugin(input = { client }, options = {}) {
  const client = input && input.client;
  const baseURL = (options && options.baseURL) || "";
  const PROVIDER_ID = "e2e-gemini";
  const catalog = {
    "gemini-shared": {
      id: "gemini-shared",
      name: "Gemini Shared",
      reasoning: true,
      tool_call: true,
      modalities: { input: ["text"], output: ["text"] },
      limit: { context: 128000, output: 8192 },
    },
    "gemini-neon": {
      id: "gemini-neon",
      name: "Gemini Neon",
      reasoning: true,
      tool_call: true,
      modalities: { input: ["text", "image"], output: ["text"] },
      limit: { context: 1000000, output: 65536 },
    },
  };

  return {
    config(cfg) {
      cfg.provider = cfg.provider || {};
      cfg.provider[PROVIDER_ID] = {
        name: "E2E Gemini",
        api: baseURL,
        options: { baseURL },
        models: catalog,
      };
    },
    provider: {
      async models(providerCfg, ctx) {
        const auth = ctx && ctx.auth;
        if (!auth || !auth.access) return {};
        const resp = await fetch(baseURL + "/models", {
          headers: { authorization: "Bearer " + auth.access },
          signal: ctx && ctx.signal,
        });
        if (!resp.ok) throw new Error("models failed");
        const data = await resp.json();
        const out = {};
        for (const id of data.models || []) {
          if (providerCfg.models[id]) out[id] = providerCfg.models[id];
        }
        return out;
      },
    },
    auth: {
      provider: PROVIDER_ID,
      methods: [{ type: "oauth", label: "OAuth" }],
      async loader(getAuth) {
        return {
          baseURL,
          async fetch(url, init = {}) {
            const auth = await getAuth();
            if (!auth || !auth.access) {
              return new Response(JSON.stringify({ error: { code: "OAUTH_NOT_SIGNED_IN" } }), {
                status: 401,
                headers: { "content-type": "application/json", "x-should-retry": "false" },
              });
            }
            let access = auth.access;
            const headers = new Headers(init.headers || {});
            // Trigger token refresh rotation when upstream asks for it.
            if (headers.get("x-test-rotate") === "1") {
              const r = await fetch(baseURL + "/refresh", {
                method: "POST",
                headers: { "content-type": "application/json" },
                body: JSON.stringify({ refresh: auth.refresh }),
              });
              if (r.ok) {
                const rotated = await r.json();
                access = rotated.access;
                await client.auth.set({
                  body: {
                    type: "oauth",
                    access: rotated.access,
                    refresh: rotated.refresh,
                    expires: rotated.expires,
                    accountId: auth.accountId,
                    provider: PROVIDER_ID,
                  },
                });
              }
            }
            headers.set("authorization", "Bearer " + access);
            return fetch(url, { ...init, headers });
          },
        };
      },
      async usage(getAuth) {
        const auth = await getAuth();
        if (!auth || !auth.access) return { error: "not signed in" };
        const resp = await fetch(baseURL + "/usage", {
          headers: { authorization: "Bearer " + auth.access },
        });
        if (!resp.ok) return { error: "usage failed" };
        return resp.json();
      },
    },
  };
}
`

func TestGatewayE2EOpenCodeProvider(t *testing.T) {
	bunPath := requireBun(t)

	const (
		freeAccessInit  = "free-access-tok-secret-111"
		freeRefreshInit = "free-refresh-tok-secret-111"
		freeAccessNew   = "free-access-rotated-secret-222"
		freeRefreshNew  = "free-refresh-rotated-secret-222"
		ultraAccess     = "ultra-access-tok-secret-333"
		ultraRefresh    = "ultra-refresh-tok-secret-333"
	)

	var (
		mu             sync.Mutex
		chatCalls      []string
		failFreeNext   atomic.Bool
		streamStarted  = make(chan struct{}, 4)
		streamCanceled = make(chan struct{}, 4)
	)

	accountForAuth := func(auth string) string {
		switch auth {
		case "Bearer " + freeAccessInit, "Bearer " + freeAccessNew:
			return "free"
		case "Bearer " + ultraAccess:
			return "ultra"
		default:
			return ""
		}
	}

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/models":
			acct := accountForAuth(r.Header.Get("Authorization"))
			w.Header().Set("content-type", "application/json")
			if acct == "ultra" {
				_ = json.NewEncoder(w).Encode(map[string]any{"models": []string{"gemini-shared", "gemini-neon"}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"models": []string{"gemini-shared"}})

		case "/usage":
			acct := accountForAuth(r.Header.Get("Authorization"))
			w.Header().Set("content-type", "application/json")
			if acct == "ultra" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"plan":    "ultra",
					"windows": []map[string]any{{"name": "daily", "used": 12.5, "resetsAt": "2027-01-01T00:00:00Z"}},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"plan":    "free",
				"windows": []map[string]any{{"name": "daily", "used": 80.0, "resetsAt": "2027-01-01T00:00:00Z"}},
			})

		case "/refresh":
			w.Header().Set("content-type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access":  freeAccessNew,
				"refresh": freeRefreshNew,
				"expires": time.Now().Add(2 * time.Hour).UnixMilli(),
			})

		case "/chat/completions", "/v1/chat/completions":
			acct := accountForAuth(r.Header.Get("Authorization"))
			if acct == "" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			bodyBytes, _ := io.ReadAll(r.Body)
			var reqBody struct {
				Model  string `json:"model"`
				Stream bool   `json:"stream"`
			}
			_ = json.Unmarshal(bodyBytes, &reqBody)
			mu.Lock()
			chatCalls = append(chatCalls, fmt.Sprintf("%s:%s:%s", acct, reqBody.Model, r.Header.Get("Authorization")))
			mu.Unlock()

			if acct == "free" && failFreeNext.CompareAndSwap(true, false) {
				w.Header().Set("Retry-After", "1")
				w.Header().Set("content-type", "application/json")
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = w.Write([]byte(`{"error":{"message":"rate limited"}}`))
				return
			}

			if reqBody.Stream {
				w.Header().Set("content-type", "text/event-stream")
				w.Header().Set("cache-control", "no-cache")
				w.WriteHeader(http.StatusOK)
				fl, ok := w.(http.Flusher)
				if !ok {
					return
				}
				chunk := fmt.Sprintf(`data: {"id":"c1","object":"chat.completion.chunk","model":%q,"choices":[{"index":0,"delta":{"content":"hello-from-%s"}}]}`+"\n\n", reqBody.Model, acct)
				_, _ = io.WriteString(w, chunk)
				fl.Flush()
				if r.Header.Get("X-Test-Hold-Stream") == "1" {
					select {
					case streamStarted <- struct{}{}:
					default:
					}
					select {
					case <-r.Context().Done():
						select {
						case streamCanceled <- struct{}{}:
						default:
						}
						return
					case <-time.After(10 * time.Second):
						return
					}
				}
				_, _ = io.WriteString(w, "data: [DONE]\n\n")
				fl.Flush()
				return
			}

			w.Header().Set("content-type", "application/json")
			// Echo a non-secret account tag; intentionally never echo tokens.
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":      "chatcmpl-" + acct,
				"object":  "chat.completion",
				"model":   reqBody.Model,
				"choices": []map[string]any{{"index": 0, "message": map[string]any{"role": "assistant", "content": "ok-from-" + acct}, "finish_reason": "stop"}},
				"usage":   map[string]any{"prompt_tokens": 5, "completion_tokens": 2, "total_tokens": 7},
			})

		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer upstream.Close()

	root := t.TempDir()
	secrets := secret.New(filepath.Join(root, "secrets"))
	reg := provider.NewRegistry()
	mgr, err := NewManager(filepath.Join(root, "opencode-providers"), secrets, WithBunEnsurer(func(context.Context) (string, error) {
		return bunPath, nil
	}))
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Close()
	if err := mgr.BindProviderRegistry(reg, nil); err != nil {
		t.Fatalf("BindProviderRegistry: %v", err)
	}

	pkgDir := writeCustomPluginPackage(t, "e2e-gemini-pkg", "1.0.0", e2eProviderJS)
	if _, err := mgr.Install(context.Background(), InstallRequest{
		Source:  pkgDir,
		Trust:   true,
		Options: map[string]any{"baseURL": upstream.URL},
	}); err != nil {
		t.Fatalf("Install: %v", err)
	}

	freeRef := SecretRefForPlan("e2e-gemini", "plan-free")
	ultraRef := SecretRefForPlan("e2e-gemini", "plan-ultra")
	if err := secrets.Set(freeRef, fmt.Sprintf(`{"type":"oauth","access":%q,"refresh":%q,"expires":%d,"accountId":"acct-free","provider":"e2e-gemini"}`,
		freeAccessInit, freeRefreshInit, time.Now().Add(time.Hour).UnixMilli())); err != nil {
		t.Fatal(err)
	}
	if err := secrets.Set(ultraRef, fmt.Sprintf(`{"type":"oauth","access":%q,"refresh":%q,"expires":%d,"accountId":"acct-ultra","provider":"e2e-gemini"}`,
		ultraAccess, ultraRefresh, time.Now().Add(time.Hour).UnixMilli())); err != nil {
		t.Fatal(err)
	}

	gwRoot := filepath.Join(root, "gateway")
	if err := os.MkdirAll(filepath.Join(gwRoot, "plans"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(gwRoot, "routes"), 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile := func(rel, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(gwRoot, rel), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeFile("plans/plan-free.yaml", fmt.Sprintf(`version: 1
id: plan-free
provider: e2e-gemini
credential: %s
direct:
  enabled: true
models:
  - gemini-shared
  - gemini-neon
`, freeRef))
	writeFile("plans/plan-ultra.yaml", fmt.Sprintf(`version: 1
id: plan-ultra
provider: e2e-gemini
credential: %s
direct:
  enabled: true
models:
  - gemini-shared
  - gemini-neon
`, ultraRef))
	writeFile("routes/neon.yaml", `version: 1
id: neon
family: generative
match:
  models:
    - neon
targets:
  - plan: plan-free
    model: gemini-neon
  - plan: plan-ultra
    model: gemini-neon
`)
	writeFile("routes/shared.yaml", `version: 1
id: shared
family: generative
match:
  models:
    - shared
policy:
  preset: strict-failover
targets:
  - plan: plan-free
    model: gemini-shared
  - plan: plan-ultra
    model: gemini-shared
`)

	sink := newRecordingSink()
	gw, err := gateway.New(gateway.Options{
		RootDir:     gwRoot,
		ListenAddr:  "127.0.0.1:0",
		Providers:   reg,
		CaptureMode: "preview",
	}, secrets, sink)
	if err != nil {
		t.Fatalf("gateway.New: %v", err)
	}
	if err := gw.Start(); err != nil {
		t.Fatalf("gw.Start: %v", err)
	}
	defer gw.Stop()

	gwURL := "http://" + gw.Addr()
	doChat := func(ctx context.Context, model string, stream bool, hdrs map[string]string) (*http.Response, error) {
		body, _ := json.Marshal(map[string]any{
			"model":    model,
			"stream":   stream,
			"messages": []map[string]any{{"role": "user", "content": "hi"}},
		})
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, gwURL+"/v1/chat/completions", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		for k, v := range hdrs {
			req.Header.Set(k, v)
		}
		return http.DefaultClient.Do(req)
	}

	// 1. Direct addressing plan-free/gemini-neon must reject due to per-account eligibility.
	resp, err := doChat(context.Background(), "plan-free/gemini-neon", false, nil)
	if err != nil {
		t.Fatalf("direct plan-free/gemini-neon request: %v", err)
	}
	bodyFreeNeon, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		t.Fatalf("expected plan-free/gemini-neon to be rejected, got 200: %s", string(bodyFreeNeon))
	}

	// 2. Route "neon" skips ineligible plan-free and streams SSE from plan-ultra!
	resp, err = doChat(context.Background(), "neon", true, nil)
	if err != nil {
		t.Fatalf("neon SSE request: %v", err)
	}
	sseBytes, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("neon SSE status = %d, body = %s", resp.StatusCode, string(sseBytes))
	}
	if !strings.Contains(string(sseBytes), "hello-from-ultra") {
		t.Fatalf("neon SSE did not stream from ultra: %s", string(sseBytes))
	}

	// 3. Mid-stream cancellation propagates to Bun and upstream.
	cancelCtx, cancel := context.WithCancel(context.Background())
	reqHold, err := doChat(cancelCtx, "neon", true, map[string]string{"X-Test-Hold-Stream": "1"})
	if err != nil {
		cancel()
		t.Fatalf("hold SSE request: %v", err)
	}
	line, readErr := bufio.NewReader(reqHold.Body).ReadString('\n')
	if readErr != nil || !strings.Contains(line, "hello-from-ultra") {
		cancel()
		_ = reqHold.Body.Close()
		t.Fatalf("did not receive first SSE chunk: line=%q err=%v", line, readErr)
	}
	select {
	case <-streamStarted:
	case <-time.After(3 * time.Second):
		cancel()
		_ = reqHold.Body.Close()
		t.Fatal("upstream stream did not enter hold")
	}
	cancel()
	_ = reqHold.Body.Close()
	select {
	case <-streamCanceled:
	case <-time.After(5 * time.Second):
		t.Fatal("mid-stream cancellation did not propagate to upstream")
	}

	// 4. Token refresh rotation during execution persists ONLY to plan-free's secret.Store ref (0600)
	// and never leaks into capture sink or outbound headers. (Run before 429 cooldown test.)
	resp, err = doChat(context.Background(), "plan-free/gemini-shared", false, map[string]string{"X-Test-Rotate": "1"})
	if err != nil {
		t.Fatalf("rotation request: %v", err)
	}
	rotBody, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("rotation status = %d, body = %s", resp.StatusCode, string(rotBody))
	}
	rawFreeAfter, err := secrets.Get(freeRef)
	if err != nil {
		t.Fatalf("read freeRef after rotation: %v", err)
	}
	if !strings.Contains(rawFreeAfter, freeAccessNew) || !strings.Contains(rawFreeAfter, freeRefreshNew) {
		t.Fatalf("plan-free credential was not rotated in secret.Store")
	}
	fi, err := os.Stat(filepath.Join(secrets.Dir, freeRef))
	if err != nil {
		t.Fatalf("stat freeRef: %v", err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("rotated secret mode = %o, want 0600", fi.Mode().Perm())
	}
	rawUltraAfter, err := secrets.Get(ultraRef)
	if err != nil {
		t.Fatalf("read ultraRef after rotation: %v", err)
	}
	if !strings.Contains(rawUltraAfter, ultraAccess) || strings.Contains(rawUltraAfter, freeAccessNew) {
		t.Fatalf("plan-ultra credential was corrupted by plan-free rotation")
	}

	// 5. Failover: 429 with Retry-After on plan-free fails over to plan-ultra.
	failFreeNext.Store(true)
	resp, err = doChat(context.Background(), "shared", false, nil)
	if err != nil {
		t.Fatalf("failover request: %v", err)
	}
	foBody, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("failover status = %d, body = %s", resp.StatusCode, string(foBody))
	}
	if !strings.Contains(string(foBody), "ok-from-ultra") {
		t.Fatalf("failover did not land on ultra: %s", string(foBody))
	}

	// 6. Per-account usage: QuotaSyncer.Refresh populates distinct RemoteQuota for plan-free vs plan-ultra.
	gw.Quotas.Refresh(context.Background(), gw.Config.Snapshot().AllPlans)
	qFree, okFree := gw.Quotas.Get("plan-free")
	qUltra, okUltra := gw.Quotas.Get("plan-ultra")
	if !okFree || !okUltra {
		t.Fatalf("missing remote quotas: free=%v ultra=%v", okFree, okUltra)
	}
	if qFree.PlanTier != "free" || qUltra.PlanTier != "ultra" {
		t.Fatalf("unexpected plan tiers: free=%q ultra=%q", qFree.PlanTier, qUltra.PlanTier)
	}
	if len(qFree.Windows) == 0 || len(qUltra.Windows) == 0 ||
		qFree.Windows[0].UsagePct == nil || qUltra.Windows[0].UsagePct == nil ||
		*qFree.Windows[0].UsagePct != 80.0 || *qUltra.Windows[0].UsagePct != 12.5 {
		t.Fatalf("unexpected quota windows: free=%+v ultra=%+v", qFree.Windows, qUltra.Windows)
	}

	sinkDump := sink.allText()
	for _, tok := range []string{
		freeAccessInit, freeRefreshInit,
		freeAccessNew, freeRefreshNew,
		ultraAccess, ultraRefresh,
	} {
		if strings.Contains(sinkDump, tok) {
			t.Fatalf("secret token %q leaked into capture sink", tok)
		}
		if strings.Contains(string(rotBody), tok) || strings.Contains(string(foBody), tok) || strings.Contains(string(sseBytes), tok) {
			t.Fatalf("secret token %q leaked into HTTP response body", tok)
		}
	}
}
