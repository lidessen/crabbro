package opencodeprovider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lidessen/crabbro/internal/gateway/provider"
	"github.com/lidessen/crabbro/internal/secret"
)

func writeCustomPluginPackage(t *testing.T, name, version, js string) string {
	t.Helper()
	dir := t.TempDir()
	pkg := fmt.Sprintf(`{"name":%q,"version":%q,"type":"module","exports":{".":{"import":"./index.mjs"}}}`, name, version)
	if err := os.WriteFile(filepath.Join(dir, "package.json"), []byte(pkg), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "index.mjs"), []byte(js), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestUDSRedirectDoesNotFollowToControlPlane(t *testing.T) {
	bunPath := requireBun(t)
	m, secrets, reg := newProviderTestManager(t, bunPath)
	defer m.Close()

	js := `
export default async function RedirectPlugin(_input, options = {}) {
  const baseURL = (options && options.baseURL) || "https://redirect.local/v1";
  return {
    config(cfg) {
      cfg.provider = cfg.provider || {};
      cfg.provider["redir-test"] = {
        name: "Redirect Test",
        api: baseURL,
        options: { baseURL },
        models: { "m1": { name: "M1", limit: { context: 8192, output: 1024 } } },
      };
    },
    auth: {
      provider: "redir-test",
      methods: [{ type: "api", label: "API" }],
      async loader() {
        return {
          baseURL,
          async fetch() {
            return new Response("redirecting", {
              status: 302,
              headers: {
                "location": "/v1/inspect",
                "content-type": "text/plain",
              },
            });
          },
        };
      },
    },
  };
}
`
	src := writeCustomPluginPackage(t, "redir-test-pkg", "1.0.0", js)
	if _, err := m.Install(context.Background(), InstallRequest{
		Source:  src,
		Trust:   true,
		Options: map[string]any{"baseURL": "https://redirect.local/v1"},
	}); err != nil {
		t.Fatalf("Install: %v", err)
	}
	ref := SecretRefForPlan("redir-test", "plan-1")
	if err := secrets.Set(ref, `{"type":"api","key":"dummy-key"}`); err != nil {
		t.Fatal(err)
	}
	mod := lookupTestModule(t, reg, "redir-test")
	rt, ok := mod.TransportFor(provider.TargetContext{
		ProviderID:    "redir-test",
		PlanID:        "plan-1",
		CredentialRef: ref,
		BaseURL:       "https://redirect.local/v1",
	})
	if !ok {
		t.Fatal("TransportFor returned false")
	}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, "https://redirect.local/v1/chat/completions", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := rt.RoundTrip(req)
	if err != nil {
		t.Fatalf("RoundTrip: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("status = %d, want 302 (body=%q)", resp.StatusCode, string(body))
	}
	if loc := resp.Header.Get("Location"); loc != "/v1/inspect" {
		t.Fatalf("Location = %q, want /v1/inspect", loc)
	}
	if string(body) != "redirecting" {
		t.Fatalf("body = %q, want redirecting", string(body))
	}
}

func TestSecretRefNoHyphenCollisionAndSingleOwnerBinding(t *testing.T) {
	ref1 := SecretRefForPlan("a-b", "c")
	ref2 := SecretRefForPlan("a", "b-c")
	if ref1 == ref2 {
		t.Fatalf("SecretRefForPlan collided: %q == %q", ref1, ref2)
	}
	for _, ref := range []string{ref1, ref2} {
		if len(ref) > 64 {
			t.Fatalf("ref %q length %d > 64", ref, len(ref))
		}
		if err := secret.ValidRef(ref); err != nil {
			t.Fatalf("ref %q invalid: %v", ref, err)
		}
	}
	if ref1 != SecretRefForPlan("a-b", "c") {
		t.Fatal("SecretRefForPlan is not deterministic")
	}

	m, _, _ := newProviderTestManager(t, "/nonexistent/bun")
	defer m.Close()

	sharedRef := SecretRefForPlan("prov", "plan-a")
	h1, err := m.accountHandle("pkg-1", "prov", "plan-a", sharedRef)
	if err != nil {
		t.Fatalf("first accountHandle: %v", err)
	}
	// Same owner gets the same handle.
	h1Again, err := m.accountHandle("pkg-1", "prov", "plan-a", sharedRef)
	if err != nil {
		t.Fatalf("repeat accountHandle: %v", err)
	}
	if h1 != h1Again {
		t.Fatalf("same owner got different handles: %q vs %q", h1, h1Again)
	}
	// Distinct plan, provider, or package MUST be refused.
	if _, err := m.accountHandle("pkg-1", "prov", "plan-b", sharedRef); !errors.Is(err, ErrConflict) {
		t.Fatalf("distinct plan bind error = %v, want ErrConflict", err)
	}
	if _, err := m.accountHandle("pkg-1", "prov-other", "plan-a", sharedRef); !errors.Is(err, ErrConflict) {
		t.Fatalf("distinct provider bind error = %v, want ErrConflict", err)
	}
	if _, err := m.accountHandle("pkg-2", "prov", "plan-a", sharedRef); !errors.Is(err, ErrConflict) {
		t.Fatalf("distinct package bind error = %v, want ErrConflict", err)
	}
	// After logout releases ownership, another plan may bind the ref.
	if err := m.Logout(context.Background(), "prov", "plan-a", sharedRef); err != nil {
		t.Fatalf("Logout: %v", err)
	}
	if _, err := m.accountHandle("pkg-1", "prov", "plan-b", sharedRef); err != nil {
		t.Fatalf("rebind after logout failed: %v", err)
	}
}

func TestAuthSetSerializedWithLogoutAndRevokedHandleRejected(t *testing.T) {
	secrets := secret.New(t.TempDir())
	m, err := NewManager(t.TempDir(), secrets, WithBunEnsurer(func(context.Context) (string, error) {
		return "/nonexistent/bun", nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()

	credRef := SecretRefForPlan("prov", "plan-race")
	initial, err := MarshalOAuthCredential(OAuthCredential{
		Type:    "oauth",
		Access:  "tok-initial",
		Refresh: "ref-initial",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := secrets.Set(credRef, initial); err != nil {
		t.Fatal(err)
	}
	handle, err := m.accountHandle("pkg", "prov", "plan-race", credRef)
	if err != nil {
		t.Fatal(err)
	}

	// Simulate Logout holding credLock while an auth/set arrives for the same handle.
	callAuthSet := func(h, tok string) int {
		payload, _ := json.Marshal(authSetRequest{
			AccountHandle: h,
			Credential:    json.RawMessage(fmt.Sprintf(`{"type":"oauth","access":%q,"refresh":"ref-new"}`, tok)),
		})
		rr := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/internal/auth/set", bytes.NewReader(payload))
		m.host.handleAuthSet(rr, req)
		return rr.Code
	}

	credMu := m.host.credLock(credRef)
	credMu.Lock()
	done := make(chan int, 1)
	go func() {
		done <- callAuthSet(handle, "tok-stale-refresh")
	}()
	// Give the goroutine a moment to hit the lock.
	time.Sleep(25 * time.Millisecond)
	select {
	case code := <-done:
		t.Fatalf("handleAuthSet bypassed per-credential lock and returned %d", code)
	default:
	}
	// Revoke handle & delete secret while holding credLock, just like Logout does.
	m.detachPolicyHandlesLocal(func(k accountKey) bool { return k.CredentialRef == credRef })
	if err := secrets.Delete(credRef); err != nil {
		t.Fatal(err)
	}
	credMu.Unlock()

	code := <-done
	if code != http.StatusConflict && code != http.StatusNotFound && code != http.StatusUnauthorized {
		t.Fatalf("revoked handle auth/set status = %d, want 409/401/404", code)
	}
	if secrets.Has(credRef) {
		t.Fatal("revoked handle resurrected deleted credential in secret.Store")
	}

	// Repeat with active handle race under -race detector.
	for i := 0; i < 20; i++ {
		if err := secrets.Set(credRef, initial); err != nil {
			t.Fatal(err)
		}
		h, err := m.accountHandle("pkg", "prov", "plan-race", credRef)
		if err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			_ = callAuthSet(h, fmt.Sprintf("tok-r-%d", i))
		}()
		go func() {
			defer wg.Done()
			_ = m.Logout(context.Background(), "prov", "plan-race", credRef)
		}()
		wg.Wait()
		if secrets.Has(credRef) {
			t.Fatalf("iteration %d: secret still present after Logout completed", i)
		}
	}
}

func TestEligibilityCacheGenerationFencing(t *testing.T) {
	bunPath := requireBun(t)
	var gateMu sync.Mutex
	gateCh := make(chan struct{})
	firstEntered := make(chan struct{})
	var callNum atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := callNum.Add(1)
		w.Header().Set("content-type", "application/json")
		if n == 1 {
			close(firstEntered)
			gateMu.Lock()
			ch := gateCh
			gateMu.Unlock()
			<-ch
			_ = json.NewEncoder(w).Encode(map[string]any{"models": []string{"stale-model"}})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"models": []string{"fresh-model"}})
	}))
	defer srv.Close()

	js := `
export default async function FencedModelsPlugin(_input, options = {}) {
  const baseURL = (options && options.baseURL) || "";
  return {
    config(cfg) {
      cfg.provider = cfg.provider || {};
      cfg.provider["fence-prov"] = {
        name: "Fence Provider",
        api: baseURL,
        options: { baseURL },
        models: {
          "stale-model": { name: "Stale" },
          "fresh-model": { name: "Fresh" },
        },
      };
    },
    provider: {
      async models(providerCfg) {
        const resp = await fetch(baseURL + "/models");
        const data = await resp.json();
        const out = {};
        for (const id of data.models || []) {
          if (providerCfg.models[id]) out[id] = providerCfg.models[id];
        }
        return out;
      },
    },
    auth: {
      provider: "fence-prov",
      methods: [{ type: "api", label: "API" }],
      async loader() { return {}; },
    },
  };
}
`
	m, secrets, _ := newProviderTestManager(t, bunPath)
	defer m.Close()

	src := writeCustomPluginPackage(t, "fence-prov-pkg", "1.0.0", js)
	rec, err := m.Install(context.Background(), InstallRequest{
		Source:  src,
		Trust:   true,
		Options: map[string]any{"baseURL": srv.URL},
	})
	if err != nil {
		t.Fatalf("Install: %v", err)
	}
	ref := SecretRefForPlan("fence-prov", "plan-1")
	if err := secrets.Set(ref, `{"type":"oauth","access":"tok-1","refresh":"ref-1"}`); err != nil {
		t.Fatal(err)
	}

	staleDone := make(chan []string, 1)
	staleErr := make(chan error, 1)
	go func() {
		list, err := m.EligibleModelsForAccount(context.Background(), rec.ProviderID, "plan-1", ref, false)
		staleDone <- list
		staleErr <- err
	}()
	select {
	case <-firstEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("first models probe did not start")
	}

	// Simulate auth persist / login / logout bumping the generation while probe 1 is in flight.
	m.onAuthPersist("fence-prov", ref)

	// Start probe 2 which should NOT coalesce onto stale probe 1 and should populate fresh-model.
	fresh, err := m.EligibleModelsForAccount(context.Background(), rec.ProviderID, "plan-1", ref, false)
	if err != nil {
		t.Fatalf("fresh probe: %v", err)
	}
	if !reflect.DeepEqual(fresh, []string{"fresh-model"}) {
		t.Fatalf("fresh models = %v, want [fresh-model]", fresh)
	}

	// Now let stale probe 1 complete; it MUST NOT overwrite fresh-model in cache!
	close(gateCh)
	if err := <-staleErr; err != nil {
		t.Fatalf("stale probe err: %v", err)
	}
	_ = <-staleDone

	cached, err := m.EligibleModelsForAccount(context.Background(), rec.ProviderID, "plan-1", ref, false)
	if err != nil {
		t.Fatalf("cached probe: %v", err)
	}
	if !reflect.DeepEqual(cached, []string{"fresh-model"}) {
		t.Fatalf("stale probe overwrote cache: got %v, want [fresh-model]", cached)
	}
}

func TestAtomicStagedRevisionInstall(t *testing.T) {
	bunPath := requireBun(t)
	m, _, _ := newProviderTestManager(t, bunPath)
	defer m.Close()

	makeJS := func(ver, baseURL string) string {
		if baseURL == "" {
			return fmt.Sprintf(`
export default async function RevPkg() {
  return {
    config(cfg) {
      cfg.provider = { "rev-prov": { name: "Rev %s", models: { "m1": { name: "M1" } } } };
    },
    auth: { provider: "rev-prov", methods: [{ type: "api", label: "API" }], async loader() { return {}; } },
  };
}`, ver)
		}
		return fmt.Sprintf(`
export default async function RevPkg() {
  return {
    config(cfg) {
      cfg.provider = {
        "rev-prov": {
          name: "Rev %s",
          api: %q,
          options: { baseURL: %q },
          models: { "m1": { name: "M1" } },
        },
      };
    },
    auth: { provider: "rev-prov", methods: [{ type: "api", label: "API" }], async loader() { return {}; } },
  };
}`, ver, baseURL, baseURL)
	}

	srcV1 := writeCustomPluginPackage(t, "rev-prov-pkg", "1.0.0", makeJS("v1", "https://rev.local/v1"))
	recV1, err := m.Install(context.Background(), InstallRequest{Source: srcV1, Trust: true})
	if err != nil {
		t.Fatalf("Install v1: %v", err)
	}
	if !strings.Contains(recV1.Path, "rev-prov-pkg-rev-") {
		t.Fatalf("v1 path %q does not use immutable revision dir", recV1.Path)
	}

	// Failing reinstall (missing baseURL) must keep v1 intact and leave no stray revision dirs.
	srcBad := writeCustomPluginPackage(t, "rev-prov-pkg", "1.1.0", makeJS("bad", ""))
	if _, err := m.Install(context.Background(), InstallRequest{Source: srcBad, Trust: true}); err == nil {
		t.Fatal("expected failing reinstall to return error")
	}
	gotAfterFail, ok := m.Get(recV1.ID)
	if !ok || gotAfterFail.Path != recV1.Path || gotAfterFail.Version != "1.0.0" {
		t.Fatalf("failed reinstall mutated active record: %+v", gotAfterFail)
	}
	if _, err := os.Stat(recV1.Path); err != nil {
		t.Fatalf("v1 revision dir missing after failed reinstall: %v", err)
	}
	entries, err := os.ReadDir(m.packagesRoot())
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("packages dir has %d entries after failed reinstall, want 1", len(entries))
	}

	// Successful reinstall creates a new immutable revision dir and removes v1 only after commit.
	srcV2 := writeCustomPluginPackage(t, "rev-prov-pkg", "2.0.0", makeJS("v2", "https://rev.local/v2"))
	recV2, err := m.Install(context.Background(), InstallRequest{Source: srcV2, Trust: true})
	if err != nil {
		t.Fatalf("Install v2: %v", err)
	}
	if recV2.Path == recV1.Path {
		t.Fatalf("v2 reused v1 path %q", recV2.Path)
	}
	if _, err := os.Stat(recV1.Path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("old v1 revision dir still exists after v2 commit: %v", err)
	}
	if _, err := os.Stat(recV2.Path); err != nil {
		t.Fatalf("v2 revision dir missing: %v", err)
	}

	// Concurrent reinstalls for the same package ID serialize cleanly and leave 1 revision dir.
	var wg sync.WaitGroup
	errs := make(chan error, 4)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			src := writeCustomPluginPackage(t, "rev-prov-pkg", fmt.Sprintf("3.0.%d", i), makeJS(fmt.Sprintf("v3-%d", i), "https://rev.local/v3"))
			_, err := m.Install(context.Background(), InstallRequest{Source: src, Trust: true})
			errs <- err
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent Install failed: %v", err)
		}
	}
	entries, err = os.ReadDir(m.packagesRoot())
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("packages dir has %d entries after concurrent installs, want 1", len(entries))
	}
	finalRec, _ := m.Get(recV1.ID)
	if filepath.Base(finalRec.Path) != entries[0].Name() {
		t.Fatalf("trusted.json path %q does not match remaining dir %q", finalRec.Path, entries[0].Name())
	}
}

func TestLoaderEmptyObjectFailsClosed(t *testing.T) {
	bunPath := requireBun(t)
	var upstreamHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	js := `
export default async function EmptyLoaderPlugin(_input, options = {}) {
  const baseURL = (options && options.baseURL) || "https://gemini-app.local/v1";
  const withKey = Boolean(options && options.withKey);
  return {
    config(cfg) {
      cfg.provider = cfg.provider || {};
      cfg.provider["empty-loader"] = {
        name: "Empty Loader",
        api: baseURL,
        options: { baseURL },
        models: { "m1": { name: "M1" } },
      };
    },
    auth: {
      provider: "empty-loader",
      methods: [{ type: "oauth", label: "OAuth" }],
      async loader() {
        return withKey ? { apiKey: "should-not-hit-local" } : {};
      },
    },
  };
}
`
	m, secrets, reg := newProviderTestManager(t, bunPath)
	defer m.Close()

	src := writeCustomPluginPackage(t, "empty-loader-pkg", "1.0.0", js)

	cases := []struct {
		name      string
		targetURL string
		withKey   bool
	}{
		{name: "empty_loader_virtual_local", targetURL: "https://gemini-app.local/v1/chat/completions", withKey: false},
		{name: "empty_loader_real_url", targetURL: srv.URL + "/v1/chat/completions", withKey: false},
		{name: "apikey_without_fetch_virtual_local", targetURL: "https://gemini-app.local/v1/chat/completions", withKey: true},
	}

	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := m.Install(context.Background(), InstallRequest{
				Source:  src,
				Trust:   true,
				Options: map[string]any{"baseURL": tc.targetURL, "withKey": tc.withKey},
			}); err != nil {
				t.Fatalf("Install: %v", err)
			}
			planID := fmt.Sprintf("plan-%d", i)
			ref := SecretRefForPlan("empty-loader", planID)
			if err := secrets.Set(ref, `{"type":"oauth","access":"tok","refresh":"ref"}`); err != nil {
				t.Fatal(err)
			}
			mod := lookupTestModule(t, reg, "empty-loader")
			rt, ok := mod.TransportFor(provider.TargetContext{
				ProviderID:    "empty-loader",
				PlanID:        planID,
				CredentialRef: ref,
				BaseURL:       tc.targetURL,
			})
			if !ok {
				t.Fatal("TransportFor returned false")
			}
			req, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, tc.targetURL, strings.NewReader(`{}`))
			resp, err := rt.RoundTrip(req)
			if err != nil {
				t.Fatalf("RoundTrip: %v", err)
			}
			defer resp.Body.Close()
			body, _ := io.ReadAll(resp.Body)
			if resp.StatusCode != http.StatusUnauthorized {
				t.Fatalf("status = %d, want 401 (body=%q)", resp.StatusCode, string(body))
			}
			if resp.Header.Get("x-should-retry") != "false" {
				t.Fatalf("x-should-retry = %q, want false", resp.Header.Get("x-should-retry"))
			}
			var payload struct {
				Error struct {
					Code    string `json:"code"`
					Message string `json:"message"`
				} `json:"error"`
			}
			if err := json.Unmarshal(body, &payload); err != nil {
				t.Fatalf("invalid json body %q: %v", string(body), err)
			}
			if payload.Error.Code != "OAUTH_NOT_SIGNED_IN" {
				t.Fatalf("error.code = %q, want OAUTH_NOT_SIGNED_IN", payload.Error.Code)
			}
		})
	}
	if hits := upstreamHits.Load(); hits != 0 {
		t.Fatalf("upstream server was hit %d times, want 0 (must fail closed)", hits)
	}
}

func TestCancelLoginKillsEphemeralLoopbackSubprocess(t *testing.T) {
	bunPath := requireBun(t)
	var tokenExchanges atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tokenExchanges.Add(1)
		w.Header().Set("content-type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"type": "success", "access": "a", "refresh": "r"})
	}))
	defer srv.Close()

	js := `
import http from "node:http";
export default async function LoopbackOAuthPlugin(_input, options = {}) {
  const baseURL = (options && options.baseURL) || "";
  return {
    config(cfg) {
      cfg.provider = {
        "loopback-oauth": {
          name: "Loopback OAuth",
          api: baseURL,
          options: { baseURL },
          models: { "m1": { name: "M1" } },
        },
      };
    },
    auth: {
      provider: "loopback-oauth",
      methods: [{
        type: "oauth",
        label: "Browser Loopback",
        async authorize() {
          let codeResolve;
          const codePromise = new Promise((r) => { codeResolve = r; });
          const server = http.createServer((req, res) => {
            const u = new URL(req.url || "/", "http://127.0.0.1");
            res.writeHead(200, { "content-type": "text/plain" });
            res.end("ok");
            if (u.pathname === "/callback") {
              codeResolve(u.searchParams.get("code") || "done");
            }
          });
          await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
          const addr = server.address();
          const cbURL = "http://127.0.0.1:" + addr.port + "/callback";
          return {
            method: "auto",
            url: cbURL,
            instructions: "Open browser",
            async callback() {
              const code = await codePromise;
              await fetch(baseURL + "/exchange?code=" + encodeURIComponent(code));
              server.close();
              return { type: "success", access: "tok", refresh: "ref" };
            },
          };
        },
      }],
      async loader() { return {}; },
    },
  };
}
`
	m, _, _ := newProviderTestManager(t, bunPath)
	defer m.Close()

	src := writeCustomPluginPackage(t, "loopback-oauth-pkg", "1.0.0", js)
	if _, err := m.Install(context.Background(), InstallRequest{
		Source:  src,
		Trust:   true,
		Options: map[string]any{"baseURL": srv.URL},
	}); err != nil {
		t.Fatalf("Install: %v", err)
	}

	started, err := m.StartLogin(context.Background(), "loopback-oauth", 0)
	if err != nil {
		t.Fatalf("StartLogin: %v", err)
	}
	u, err := url.Parse(started.URL)
	if err != nil || u.Host == "" {
		t.Fatalf("unexpected loopback url: %q (%v)", started.URL, err)
	}
	// Verify the loopback listener IS alive before cancellation.
	conn, err := net.DialTimeout("tcp", u.Host, time.Second)
	if err != nil {
		t.Fatalf("loopback listener not reachable before cancel: %v", err)
	}
	_ = conn.Close()

	// CancelLogin must kill the ephemeral Bun subprocess immediately.
	if err := m.CancelLogin(context.Background(), started.SessionID); err != nil {
		t.Fatalf("CancelLogin: %v", err)
	}
	// Connecting to the loopback listener MUST fail (connection refused).
	if c, err := net.DialTimeout("tcp", u.Host, 500*time.Millisecond); err == nil {
		_ = c.Close()
		t.Fatalf("loopback listener %s still accepting connections after CancelLogin", u.Host)
	}
	if n := tokenExchanges.Load(); n != 0 {
		t.Fatalf("token exchange ran %d times after cancel, want 0", n)
	}
	// Unknown session returns ErrSessionNotFound.
	if err := m.CancelLogin(context.Background(), started.SessionID); !errors.Is(err, ErrSessionNotFound) {
		t.Fatalf("CancelLogin on cancelled session = %v, want ErrSessionNotFound", err)
	}
}

func TestTransportPreHeaderCancelAndHTTP422(t *testing.T) {
	bunPath := requireBun(t)
	enteredPreHeader := make(chan struct{})
	releasePreHeader := make(chan struct{})
	var count422 atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Header.Get("X-Case") {
		case "stall-headers":
			close(enteredPreHeader)
			select {
			case <-r.Context().Done():
			case <-releasePreHeader:
			}
		case "http-422":
			count422.Add(1)
			w.Header().Set("content-type", "application/json")
			w.Header().Set("x-upstream-detail", "schema-mismatch")
			w.WriteHeader(http.StatusUnprocessableEntity)
			_, _ = w.Write([]byte(`{"error":{"code":"UNPROCESSABLE","message":"bad tool schema"}}`))
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer func() {
		close(releasePreHeader)
		srv.Close()
	}()

	js := `
export default async function FollowupPlugin(_input, options = {}) {
  const baseURL = (options && options.baseURL) || "";
  return {
    config(cfg) {
      cfg.provider = {
        "followup-prov": {
          name: "Followup",
          api: baseURL,
          options: { baseURL },
          models: { "m1": { name: "M1" } },
        },
      };
    },
    auth: {
      provider: "followup-prov",
      methods: [{ type: "api", label: "API" }],
      async loader() {
        return {
          baseURL,
          async fetch(url, init) {
            return fetch(url, init);
          },
        };
      },
    },
  };
}
`
	m, secrets, reg := newProviderTestManager(t, bunPath)
	defer m.Close()

	src := writeCustomPluginPackage(t, "followup-prov-pkg", "1.0.0", js)
	if _, err := m.Install(context.Background(), InstallRequest{
		Source:  src,
		Trust:   true,
		Options: map[string]any{"baseURL": srv.URL},
	}); err != nil {
		t.Fatalf("Install: %v", err)
	}
	ref := SecretRefForPlan("followup-prov", "plan-1")
	if err := secrets.Set(ref, `{"type":"api","key":"dummy"}`); err != nil {
		t.Fatal(err)
	}
	mod := lookupTestModule(t, reg, "followup-prov")
	rt, ok := mod.TransportFor(provider.TargetContext{
		ProviderID:    "followup-prov",
		PlanID:        "plan-1",
		CredentialRef: ref,
		BaseURL:       srv.URL,
	})
	if !ok {
		t.Fatal("TransportFor returned false")
	}

	// 1. Go context cancellation BEFORE response headers arrive.
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+"/v1/chat/completions", strings.NewReader(`{}`))
	req.Header.Set("X-Case", "stall-headers")
	errCh := make(chan error, 1)
	go func() {
		resp, err := rt.RoundTrip(req)
		if resp != nil {
			_ = resp.Body.Close()
		}
		errCh <- err
	}()
	select {
	case <-enteredPreHeader:
	case <-time.After(5 * time.Second):
		cancel()
		t.Fatal("server never received stalled request")
	}
	cancel()
	select {
	case err := <-errCh:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("RoundTrip error = %v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("RoundTrip did not return promptly after pre-header cancellation")
	}

	// 2. HTTP 422 response preservation without retry.
	req422, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, srv.URL+"/v1/chat/completions", strings.NewReader(`{}`))
	req422.Header.Set("X-Case", "http-422")
	resp422, err := rt.RoundTrip(req422)
	if err != nil {
		t.Fatalf("RoundTrip 422: %v", err)
	}
	defer resp422.Body.Close()
	body422, _ := io.ReadAll(resp422.Body)
	if resp422.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422 (body=%q)", resp422.StatusCode, string(body422))
	}
	if got := resp422.Header.Get("X-Upstream-Detail"); got != "schema-mismatch" {
		t.Fatalf("X-Upstream-Detail = %q, want schema-mismatch", got)
	}
	if !strings.Contains(string(body422), "bad tool schema") {
		t.Fatalf("body = %q, missing bad tool schema", string(body422))
	}
	if got := count422.Load(); got != 1 {
		t.Fatalf("422 request hit upstream %d times, want 1", got)
	}
}

func TestLogoutNilHostReturnsClosedError(t *testing.T) {
	secrets := secret.New(t.TempDir())
	m := &Manager{Secrets: secrets}
	ref := SecretRefForPlan("prov", "plan-1")
	if err := secrets.Set(ref, `{"type":"oauth","access":"tok","refresh":"ref"}`); err != nil {
		t.Fatal(err)
	}
	if err := m.Logout(context.Background(), "prov", "plan-1", ref); err == nil {
		t.Fatal("expected Logout with nil host to return closed error")
	}
	if !secrets.Has(ref) {
		t.Fatal("Logout with nil host deleted secret")
	}
}
