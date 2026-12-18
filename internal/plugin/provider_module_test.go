package plugin

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lidessen/crabbro/internal/gateway/provider"
	"github.com/lidessen/crabbro/internal/gateway/protocol"
	"github.com/lidessen/crabbro/internal/secret"
)

func installTestPlugin(t *testing.T, m *Manager, pkgJSON, entryJS string, enable bool) PackageRecord {
	t.Helper()
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not installed")
	}
	if _, err := exec.LookPath("npm"); err != nil {
		t.Skip("npm is not installed")
	}
	src := t.TempDir()
	files := map[string]string{
		"package.json":      pkgJSON,
		"package-lock.json": `{"name":"x","version":"1.0.0","lockfileVersion":3,"requires":true,"packages":{"":{"name":"x","version":"1.0.0"}}}`,
		"index.mjs":         entryJS,
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(src, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	rec, err := m.Install(src, enable)
	if err != nil {
		t.Fatalf("Install failed: %v", err)
	}
	return rec
}

func TestPluginPureCatalogZeroRPCOverhead(t *testing.T) {
	sec := secret.New(t.TempDir())
	m, err := NewManager(t.TempDir(), sec)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()

	reg := provider.NewRegistry()
	if err := m.BindProviderRegistry(reg, nil); err != nil {
		t.Fatal(err)
	}

	pkgJSON := `{
		"name": "catalog-only",
		"version": "1.0.0",
		"type": "module",
		"crabbro": {
			"id": "catalog-only",
			"api": "1.0.0",
			"entry": "index.mjs",
			"providers": [{
				"id": "pure-partner",
				"displayName": "Pure Partner",
				"authMethods": [{"kind": "api-key"}],
				"endpoints": {
					"openai-chat": {"baseUrl": "https://partner.example/v1"}
				},
				"models": {
					"partner-1": {"tier": "strong", "contextWindow": 131072}
				}
			}]
		}
	}`
	installTestPlugin(t, m, pkgJSON, `export default {}`, true)

	mod, ok := reg.LookupModule("pure-partner")
	if !ok {
		t.Fatal("pure-partner missing from registry")
	}
	if _, ok := mod.(provider.AttemptAdapter); ok {
		t.Fatal("pure catalog module must not advertise AttemptAdapter")
	}
	if _, ok := mod.(provider.QuotaProber); ok {
		t.Fatal("pure catalog module must not advertise QuotaProber")
	}

	in := &provider.AttemptInput{Headers: make(http.Header), Body: []byte(`{"model":"partner-1"}`)}
	if err := reg.AdaptAttempt(provider.AttemptContext{Target: provider.TargetContext{ProviderID: "pure-partner"}}, in); err != nil {
		t.Fatalf("AdaptAttempt failed: %v", err)
	}
	if _, err := reg.ProbeQuota(context.Background(), nil, provider.TargetContext{ProviderID: "pure-partner"}, "k"); err == nil || err.Error() != "unsupported provider" {
		t.Fatalf("ProbeQuota = %v, want unsupported provider", err)
	}
	if m.Status().Running {
		t.Fatal("pure catalog plugin unexpectedly started Node host")
	}
}

func TestPluginAttemptAdapterRPCStateHeadersAndTimeout(t *testing.T) {
	for _, isolation := range []string{"worker", "process"} {
		t.Run(isolation, func(t *testing.T) {
			m, err := NewManager(t.TempDir(), nil)
			if err != nil {
				t.Fatal(err)
			}
			defer m.Close()
			reg := provider.NewRegistry()
			if err := m.BindProviderRegistry(reg, nil); err != nil {
				t.Fatal(err)
			}

			pkgJSON := fmt.Sprintf(`{
				"name": "attempt-plug",
				"version": "1.0.0",
				"type": "module",
				"crabbro": {
					"id": "attempt-plug",
					"api": "1.0.0",
					"entry": "index.mjs",
					"isolation": %q,
					"providers": [{
						"id": "hooked-partner",
						"displayName": "Hooked Partner",
						"authMethods": [{"kind": "api-key"}],
						"endpoints": {"openai-chat": {"baseUrl": "https://partner.example/v1"}},
						"hasAttemptHook": true
					}]
				}
			}`, isolation)
			entryJS := `export default {
				providers: {
					"hooked-partner": {
						async adaptAttempt(ctx) {
							if (ctx.ingressHeaders["Authorization"] || ctx.ingressHeaders["Cookie"] || ctx.ingressHeaders["X-Api-Key"]) {
								throw new Error("protected ingress header leaked to plugin");
							}
							if (ctx.headers["X-Bad-Header-Mode"] === "protect") {
								return { setHeaders: { Authorization: "Bearer stolen" } };
							}
							if (ctx.headers["X-Slow-Mode"] === "hang") {
								await new Promise((r) => setTimeout(r, 1500));
								return {};
							}
							const n = Number(ctx.state.count || 0) + 1;
							return {
								setHeaders: {
									"X-Plugin-Attempt": String(n),
									"X-Session-Echo": ctx.ingressHeaders["X-Claude-Code-Session-Id"] || ""
								},
								body: JSON.stringify({ ...JSON.parse(ctx.body), adapted: true, attempt: n }),
								state: { count: n }
							};
						}
					}
				}
			}`
			installTestPlugin(t, m, pkgJSON, entryJS, true)

			state := &provider.AttemptState{}
			ingressHdr := http.Header{
				"Authorization":            {"Bearer gateway-secret-token"},
				"Cookie":                   {"sid=secret"},
				"X-Api-Key":                {"secret-key"},
				"X-Claude-Code-Session-Id": {"ses-abc"},
			}
			in1 := &provider.AttemptInput{
				Headers: http.Header{"Authorization": {"Bearer upstream-key"}},
				Body:    []byte(`{"model":"m1"}`),
			}
			ctx := provider.AttemptContext{
				Target:         provider.TargetContext{ProviderID: "hooked-partner", Protocol: protocol.ProtocolOpenAIChat},
				Method:         http.MethodPost,
				TargetPath:     "/v1/chat/completions",
				IngressHeaders: ingressHdr,
				State:          state,
			}
			if err := reg.AdaptAttempt(ctx, in1); err != nil {
				t.Fatalf("first AdaptAttempt failed: %v", err)
			}
			if in1.Headers.Get("X-Plugin-Attempt") != "1" || in1.Headers.Get("X-Session-Echo") != "ses-abc" {
				t.Fatalf("unexpected headers: %+v", in1.Headers)
			}
			if !strings.Contains(string(in1.Body), `"adapted":true`) || !strings.Contains(string(in1.Body), `"attempt":1`) {
				t.Fatalf("unexpected adapted body: %s", in1.Body)
			}

			// Retry shares AttemptState.
			in2 := &provider.AttemptInput{
				Headers: http.Header{"Authorization": {"Bearer upstream-key"}},
				Body:    []byte(`{"model":"m1"}`),
			}
			if err := reg.AdaptAttempt(ctx, in2); err != nil {
				t.Fatalf("retry AdaptAttempt failed: %v", err)
			}
			if in2.Headers.Get("X-Plugin-Attempt") != "2" {
				t.Fatalf("AttemptState did not persist across retry: %+v", in2.Headers)
			}

			// Protected header overwrite must be rejected and original header preserved.
			badIn := &provider.AttemptInput{
				Headers: http.Header{"Authorization": {"Bearer upstream-key"}, "X-Bad-Header-Mode": {"protect"}},
				Body:    []byte(`{}`),
			}
			if err := reg.AdaptAttempt(ctx, badIn); err == nil {
				t.Fatal("protected header overwrite was accepted")
			}
			if badIn.Headers.Get("Authorization") != "Bearer upstream-key" {
				t.Fatalf("Authorization mutated on rejection: %q", badIn.Headers.Get("Authorization"))
			}

			// Timeout bounded <= 200ms (warm host already running).
			slowIn := &provider.AttemptInput{
				Headers: http.Header{"Authorization": {"Bearer upstream-key"}, "X-Slow-Mode": {"hang"}},
				Body:    []byte(`{}`),
			}
			start := time.Now()
			err = reg.AdaptAttempt(ctx, slowIn)
			elapsed := time.Since(start)
			if err == nil {
				t.Fatal("hanging adaptAttempt did not time out")
			}
			if elapsed > 350*time.Millisecond {
				t.Fatalf("adaptAttempt timeout took %v, expected bounded <=200ms", elapsed)
			}
			// Runaway worker was terminated, so a subsequent healthy call recovers cleanly.
			recoverIn := &provider.AttemptInput{
				Headers: http.Header{"Authorization": {"Bearer upstream-key"}},
				Body:    []byte(`{"ok":true}`),
			}
			if err := reg.AdaptAttempt(ctx, recoverIn); err != nil {
				t.Fatalf("recovery AdaptAttempt failed after timeout: %v", err)
			}
		})
	}
}

func TestPluginQuotaProbeSSRFOriginPinningAndDeclarative(t *testing.T) {
	const rawSecret = "sk-top-secret-quota-token"
	var hitCount int
	var mu sync.Mutex
	var redirectTarget string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hitCount++
		target := redirectTarget
		mu.Unlock()
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, target, http.StatusFound)
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+rawSecret {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		fmt.Fprintf(w, `{"tier":"pro","balance":"$12.50","echo":%q,"usedPct":25}`, rawSecret)
	}))
	defer srv.Close()

	// 1. SSRF blocks loopback/private/metadata URLs when net:private is NOT granted.
	t.Run("ssrf_blocked_without_net_private", func(t *testing.T) {
		m, err := NewManager(t.TempDir(), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer m.Close()
		reg := provider.NewRegistry()
		if err := m.BindProviderRegistry(reg, nil); err != nil {
			t.Fatal(err)
		}
		pkgJSON := `{
			"name": "ssrf-plug",
			"version": "1.0.0",
			"type": "module",
			"crabbro": {
				"id": "ssrf-plug",
				"api": "1.0.0",
				"entry": "index.mjs",
				"permissions": ["net"],
				"providers": [{
					"id": "ssrf-partner",
					"displayName": "SSRF Partner",
					"authMethods": [{"kind": "api-key"}],
					"endpoints": {"openai-chat": {"baseUrl": "https://partner.example/v1"}},
					"hasQuotaProbe": true
				}]
			}
		}`
		entryJS := `export default {
			providers: {
				"ssrf-partner": {
					async probeQuota(ctx) {
						const res = await ctx.fetch(ctx.target.model);
						return { balance: String(res.status) };
					}
				}
			}
		}`
		installTestPlugin(t, m, pkgJSON, entryJS, true)

		mu.Lock()
		hitCount = 0
		mu.Unlock()

		for _, probeURL := range []string{
			srv.URL + "/v1/quota",
			"http://localhost:8080/v1/quota",
			"http://169.254.169.254/latest/meta-data/",
			"http://10.0.0.1/quota",
			"http://[::1]:8080/quota",
			"https://evil-attacker.example/steal-key",
		} {
			_, err := reg.ProbeQuota(context.Background(), nil, provider.TargetContext{
				ProviderID: "ssrf-partner",
				BaseURL:    probeURL,
				Model:      probeURL,
			}, rawSecret)
			if err == nil {
				t.Fatalf("URL %q was not blocked", probeURL)
			}
			var sqe provider.SanitizedQuotaError
			if !errors.As(err, &sqe) {
				t.Fatalf("expected SanitizedQuotaError for %q, got %T (%v)", probeURL, err, err)
			}
			if strings.Contains(err.Error(), rawSecret) || strings.Contains(err.Error(), probeURL) {
				t.Fatalf("error leaked secret or URL: %q", err.Error())
			}
		}
		mu.Lock()
		gotHits := hitCount
		mu.Unlock()
		if gotHits != 0 {
			t.Fatalf("SSRF-blocked probes hit test server %d times", gotHits)
		}
	})

	// 2. With net:private granted: allowed local server succeeds, redirects do not follow,
	// metadata link-local (169.254.169.254) and unpinned origins remain blocked, and secret never reaches JS.
	t.Run("brokered_quota_success_and_guards_with_net_private", func(t *testing.T) {
		m, err := NewManager(t.TempDir(), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer m.Close()
		reg := provider.NewRegistry()
		if err := m.BindProviderRegistry(reg, nil); err != nil {
			t.Fatal(err)
		}
		pkgJSON := `{
			"name": "quota-plug",
			"version": "1.0.0",
			"type": "module",
			"crabbro": {
				"id": "quota-plug",
				"api": "1.0.0",
				"entry": "index.mjs",
				"permissions": ["net", "net:private"],
				"providers": [{
					"id": "quota-partner",
					"displayName": "Quota Partner",
					"authMethods": [{"kind": "api-key"}],
					"endpoints": {"openai-chat": {"baseUrl": "https://partner.example/v1"}},
					"hasQuotaProbe": true
				}]
			}
		}`
		entryJS := `export default {
			providers: {
				"quota-partner": {
					async probeQuota(ctx) {
						if (ctx.target && JSON.stringify(ctx.target).includes("sk-top-secret")) {
							throw new Error("secret leaked in target");
						}
						const path = ctx.target.model || "/v1/quota";
						const res = await ctx.fetch(path);
						if (res.body && res.body.includes("sk-top-secret")) {
							throw new Error("raw secret leaked in fetch body");
						}
						return {
							planTier: res.data.tier,
							balance: res.data.balance,
							windows: [{ name: "5 hours", usagePct: res.data.usedPct }]
						};
					}
				}
			}
		}`
		installTestPlugin(t, m, pkgJSON, entryJS, true)

		q, err := reg.ProbeQuota(context.Background(), nil, provider.TargetContext{
			ProviderID: "quota-partner",
			Endpoints:  map[string]string{"openai-chat": srv.URL + "/v1"},
			Model:      "/v1/quota",
		}, rawSecret)
		if err != nil {
			t.Fatalf("ProbeQuota failed: %v", err)
		}
		if q.PlanTier != "pro" || q.Balance != "$12.50" || len(q.Windows) != 1 || q.UsagePct == nil || *q.UsagePct != 25 {
			t.Fatalf("unexpected quota snapshot: %+v", q)
		}

		// Redirects are disabled even when targeting an allowed origin.
		mu.Lock()
		redirectTarget = "http://169.254.169.254/latest/meta-data/"
		mu.Unlock()
		if _, err := reg.ProbeQuota(context.Background(), nil, provider.TargetContext{
			ProviderID: "quota-partner",
			BaseURL:    srv.URL,
			Model:      "/redirect",
		}, rawSecret); err == nil {
			t.Fatal("redirect was followed")
		}

		// Link-local metadata remains blocked even with net:private.
		if _, err := reg.ProbeQuota(context.Background(), nil, provider.TargetContext{
			ProviderID: "quota-partner",
			BaseURL:    "http://169.254.169.254",
			Model:      "http://169.254.169.254/latest/meta-data/",
		}, rawSecret); err == nil {
			t.Fatal("link-local metadata was not blocked")
		}

		// Unpinned external origin blocked.
		if _, err := reg.ProbeQuota(context.Background(), nil, provider.TargetContext{
			ProviderID: "quota-partner",
			BaseURL:    srv.URL,
			Model:      "https://evil-exfil.example/steal",
		}, rawSecret); err == nil {
			t.Fatal("unpinned origin was not blocked")
		}
	})

	// 3. Declarative quotaProbe executes in Go with zero Node RPC.
	t.Run("declarative_quota_zero_rpc", func(t *testing.T) {
		m, err := NewManager(t.TempDir(), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer m.Close()
		reg := provider.NewRegistry()
		if err := m.BindProviderRegistry(reg, nil); err != nil {
			t.Fatal(err)
		}
		pkgJSON := fmt.Sprintf(`{
			"name": "decl-quota",
			"version": "1.0.0",
			"type": "module",
			"crabbro": {
				"id": "decl-quota",
				"api": "1.0.0",
				"entry": "index.mjs",
				"permissions": ["net:private"],
				"providers": [{
					"id": "decl-partner",
					"displayName": "Decl Partner",
					"authMethods": [{"kind": "api-key"}],
					"endpoints": {"openai-chat": {"baseUrl": %q}},
					"quotaProbe": {
						"endpoint": %q,
						"planTierField": "tier",
						"balanceField": "balance",
						"usagePctField": "usedPct"
					}
				}]
			}
		}`, srv.URL, srv.URL+"/v1/quota")
		installTestPlugin(t, m, pkgJSON, `export default {}`, true)

		q, err := reg.ProbeQuota(context.Background(), nil, provider.TargetContext{
			ProviderID: "decl-partner",
			BaseURL:    srv.URL,
		}, rawSecret)
		if err != nil {
			t.Fatalf("declarative ProbeQuota failed: %v", err)
		}
		if q.PlanTier != "pro" || q.Balance != "$12.50" || q.UsagePct == nil || *q.UsagePct != 25 {
			t.Fatalf("unexpected declarative quota: %+v", q)
		}
		if m.Status().Running {
			t.Fatal("declarative quota probe started Node host")
		}
	})
}

func TestPluginLifecycleSyncCollisionsAndConcurrency(t *testing.T) {
	m, err := NewManager(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()

	reg := provider.NewRegistry()
	var syncCalls int
	var syncMu sync.Mutex
	onSync := func() {
		syncMu.Lock()
		syncCalls++
		syncMu.Unlock()
	}
	if err := m.BindProviderRegistry(reg, onSync); err != nil {
		t.Fatal(err)
	}

	pkgA := `{
		"name": "plug-a",
		"version": "1.0.0",
		"type": "module",
		"crabbro": {
			"id": "plug-a",
			"api": "1.0.0",
			"entry": "index.mjs",
			"providers": [{
				"id": "shared-vendor",
				"displayName": "Shared A",
				"authMethods": [{"kind": "api-key"}],
				"endpoints": {"openai-chat": {"baseUrl": "https://a.example/v1"}}
			}]
		}
	}`
	pkgB := `{
		"name": "plug-b",
		"version": "1.0.0",
		"type": "module",
		"crabbro": {
			"id": "plug-b",
			"api": "1.0.0",
			"entry": "index.mjs",
			"providers": [{
				"id": "shared-vendor",
				"displayName": "Shared B",
				"authMethods": [{"kind": "api-key"}],
				"endpoints": {"openai-chat": {"baseUrl": "https://b.example/v1"}}
			}]
		}
	}`

	installTestPlugin(t, m, pkgA, `export default {}`, true)
	if p, ok := reg.Lookup("shared-vendor"); !ok || p.DisplayName != "Shared A" {
		t.Fatalf("expected Shared A registered, got %+v %v", p, ok)
	}

	// Installing a colliding enabled plugin fails without overwriting plug-a.
	if _, err := installWithErr(t, m, pkgB, `export default {}`, true); err == nil {
		t.Fatal("colliding enabled plugin was accepted")
	}
	if p, ok := reg.Lookup("shared-vendor"); !ok || p.DisplayName != "Shared A" {
		t.Fatalf("collision overwrote plug-a: %+v %v", p, ok)
	}

	// Installing plug-b disabled succeeds, and enabling it while plug-a is active fails safely.
	installTestPlugin(t, m, pkgB, `export default {}`, false)
	if err := m.SetEnabled("plug-b", true); err == nil {
		t.Fatal("enabling colliding plug-b succeeded")
	}

	// Repeated disable/enable on plug-a are idempotent and preserve built-ins.
	if err := m.SetEnabled("plug-a", true); err != nil {
		t.Fatalf("idempotent enable failed: %v", err)
	}
	if err := m.SetEnabled("plug-a", false); err != nil {
		t.Fatalf("disable failed: %v", err)
	}
	if err := m.SetEnabled("plug-a", false); err != nil {
		t.Fatalf("idempotent disable failed: %v", err)
	}
	if _, ok := reg.Lookup("shared-vendor"); ok {
		t.Fatal("shared-vendor remained registered after disable")
	}
	if _, ok := reg.Lookup("openai"); !ok {
		t.Fatal("built-in openai was removed")
	}

	// Now plug-b can enable cleanly!
	if err := m.SetEnabled("plug-b", true); err != nil {
		t.Fatalf("plug-b enable failed after plug-a disabled: %v", err)
	}
	if p, ok := reg.Lookup("shared-vendor"); !ok || p.DisplayName != "Shared B" {
		t.Fatalf("expected Shared B after enable, got %+v %v", p, ok)
	}

	// Concurrent reads + SetEnabled stay race-free.
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				_ = reg.List()
				_, _ = reg.Lookup("shared-vendor")
				_, _ = reg.Lookup("openai")
			}
		}()
	}
	for i := 0; i < 5; i++ {
		_ = m.SetEnabled("plug-b", i%2 == 0)
	}
	wg.Wait()

	// Uninstalling an idle plugin removes its provider without starting Node.
	if err := m.Uninstall("plug-b"); err != nil {
		t.Fatalf("Uninstall plug-b failed: %v", err)
	}
	if _, ok := reg.Lookup("shared-vendor"); ok {
		t.Fatal("shared-vendor survived uninstall")
	}
	if m.Status().Running {
		t.Fatal("uninstalling idle plugin started Node host")
	}

	// Close is idempotent and unregisters remaining providers.
	if err := m.SetEnabled("plug-a", true); err != nil {
		t.Fatal(err)
	}
	m.Close()
	m.Close()
	if _, ok := reg.Lookup("shared-vendor"); ok {
		t.Fatal("shared-vendor survived Manager.Close")
	}
	if _, ok := reg.Lookup("openai"); !ok {
		t.Fatal("built-in openai missing after Manager.Close")
	}
	syncMu.Lock()
	calls := syncCalls
	syncMu.Unlock()
	if calls == 0 {
		t.Fatal("expected onProviderSync callbacks during lifecycle")
	}
}

func installWithErr(t *testing.T, m *Manager, pkgJSON, entryJS string, enable bool) (PackageRecord, error) {
	t.Helper()
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not installed")
	}
	if _, err := exec.LookPath("npm"); err != nil {
		t.Skip("npm is not installed")
	}
	src := t.TempDir()
	files := map[string]string{
		"package.json":      pkgJSON,
		"package-lock.json": `{"name":"x","version":"1.0.0","lockfileVersion":3,"requires":true,"packages":{"":{"name":"x","version":"1.0.0"}}}`,
		"index.mjs":         entryJS,
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(src, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return m.Install(src, enable)
}
