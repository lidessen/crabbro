package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/gateway/ledger"
	"github.com/lidessen/crabbro/internal/gateway/provider"
	"github.com/lidessen/crabbro/internal/gateway/quota"
	"github.com/lidessen/crabbro/internal/secret"
)

var uuidV4Pattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

func TestSanitizePluginQuotaResultResetsPassthroughAndRedaction(t *testing.T) {
	const rawSecret = "sk-plugin-reset-secret-999"
	raw := map[string]any{
		"planTier": "pro",
		"resets": []any{
			map[string]any{
				"scope":     "fiveHour",
				"expiresAt": "2026-12-25T10:00:00Z",
				"recordId":  "priv-record-1",
				"grantType": "PROMO",
				"rawMeta":   map[string]any{"internal": "secret"},
			},
			map[string]any{
				"scope":     "channel:burst",
				"expiresAt": "2026-12-25 12:00:00", // Asia/Shanghai -> 04:00:00Z
				"recordId":  "priv-record-2",
				"grantType": "DIRECT",
			},
			// Secret-bearing and invalid entries must be dropped.
			map[string]any{"scope": "bad-" + rawSecret, "expiresAt": "2026-12-26T00:00:00Z"},
			map[string]any{"scope": "0123456789abcdef01234567", "expiresAt": "2026-12-26T00:00:00Z"},
			map[string]any{"scope": "   "},
			map[string]any{"scope": "bad\x00scope"},
			map[string]any{"scope": "user@example.com"},
			map[string]any{"scope": "/Users/alice/secret"},
			"not-an-object",
		},
		"resetListError": "HTTP 503",
	}

	q := sanitizePluginQuotaResult(raw, rawSecret)
	if len(q.Resets) != 2 {
		t.Fatalf("len(Resets) = %d, want 2: %+v", len(q.Resets), q.Resets)
	}
	if q.Resets[0].Scope != "fiveHour" || q.Resets[0].ExpiresAt == nil || !q.Resets[0].ExpiresAt.Equal(time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)) {
		t.Fatalf("unexpected first coupon: %+v", q.Resets[0])
	}
	wantShanghaiUTC := time.Date(2026, 12, 25, 4, 0, 0, 0, time.UTC)
	if q.Resets[1].Scope != "channel:burst" || q.Resets[1].ExpiresAt == nil || !q.Resets[1].ExpiresAt.Equal(wantShanghaiUTC) {
		t.Fatalf("unexpected second coupon: %+v", q.Resets[1])
	}
	if q.ResetsRemaining != 2 {
		t.Fatalf("ResetsRemaining = %d, want 2", q.ResetsRemaining)
	}
	if q.SoonestResetExpiry == nil || !q.SoonestResetExpiry.Equal(wantShanghaiUTC) {
		t.Fatalf("SoonestResetExpiry = %v, want %v", q.SoonestResetExpiry, wantShanghaiUTC)
	}
	if q.ResetListError != "HTTP 503" {
		t.Fatalf("ResetListError = %q, want %q", q.ResetListError, "HTTP 503")
	}

	encoded, err := json.Marshal(q)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"priv-record-1", "priv-record-2", "PROMO", "DIRECT", "rawMeta", rawSecret, "recordId", "grantType"} {
		if strings.Contains(string(encoded), forbidden) {
			t.Fatalf("sanitized quota JSON leaked %q: %s", forbidden, encoded)
		}
	}

	// Explicit resetsRemaining and soonestResetExpiry are preserved; invalid ones rejected.
	explicitExp := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
	explicit := sanitizePluginQuotaResult(map[string]any{
		"resetsRemaining":    float64(7),
		"soonestResetExpiry": explicitExp.Format(time.RFC3339),
		"resetListError":     "failed calling https://evil.example with " + rawSecret,
	}, rawSecret)
	if explicit.ResetsRemaining != 7 {
		t.Fatalf("explicit ResetsRemaining = %d, want 7", explicit.ResetsRemaining)
	}
	if explicit.SoonestResetExpiry == nil || !explicit.SoonestResetExpiry.Equal(explicitExp) {
		t.Fatalf("explicit SoonestResetExpiry = %v, want %v", explicit.SoonestResetExpiry, explicitExp)
	}
	if explicit.ResetListError != "reset coupon list fetch failed" {
		t.Fatalf("secret/URL resetListError = %q, want sanitized fallback", explicit.ResetListError)
	}

	badCount := sanitizePluginQuotaResult(map[string]any{
		"resetsRemaining": float64(-2),
	}, rawSecret)
	if badCount.ResetsRemaining != 0 {
		t.Fatalf("negative ResetsRemaining = %d, want 0", badCount.ResetsRemaining)
	}
	fracCount := sanitizePluginQuotaResult(map[string]any{
		"resetsRemaining": float64(1.5),
	}, rawSecret)
	if fracCount.ResetsRemaining != 0 {
		t.Fatalf("fractional ResetsRemaining = %d, want 0", fracCount.ResetsRemaining)
	}
}

func TestPluginResetCapabilityGatingAndValidation(t *testing.T) {
	m, err := NewManager(t.TempDir(), secret.New(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	reg := provider.NewRegistry()
	if err := m.BindProviderRegistry(reg, nil); err != nil {
		t.Fatal(err)
	}

	// 1. Plugin without supportedResetScopes must NOT satisfy ResetRedeemer.
	noResetPkg := `{
		"name": "no-reset",
		"version": "1.0.0",
		"type": "module",
		"crabbro": {
			"id": "no-reset",
			"api": "1.0.0",
			"entry": "index.mjs",
			"providers": [{
				"id": "no-reset-provider",
				"displayName": "No Reset",
				"authMethods": [{"kind": "api-key"}],
				"endpoints": {"openai-chat": {"baseUrl": "https://partner.example/v1"}},
				"hasQuotaProbe": true
			}]
		}
	}`
	installTestPlugin(t, m, noResetPkg, `export default {}`, true)
	mod, ok := reg.LookupModule("no-reset-provider")
	if !ok {
		t.Fatal("no-reset-provider missing from registry")
	}
	if _, ok := mod.(provider.ResetRedeemer); ok {
		t.Fatal("plugin without supportedResetScopes falsely satisfied ResetRedeemer")
	}
	if _, ok := mod.(provider.ResetRequestIDRedeemer); ok {
		t.Fatal("plugin without supportedResetScopes falsely satisfied ResetRequestIDRedeemer")
	}
	if _, ok := mod.(provider.ResetScopeProvider); ok {
		t.Fatal("plugin without supportedResetScopes falsely satisfied ResetScopeProvider")
	}
	if _, ok := mod.(provider.QuotaProber); !ok {
		t.Fatal("plugin with hasQuotaProbe missing QuotaProber")
	}

	// 2. Empty supportedResetScopes array must also NOT satisfy ResetRedeemer.
	emptyScopesPkg := `{
		"name": "empty-reset",
		"version": "1.0.0",
		"type": "module",
		"crabbro": {
			"id": "empty-reset",
			"api": "1.0.0",
			"entry": "index.mjs",
			"providers": [{
				"id": "empty-reset-provider",
				"displayName": "Empty Reset",
				"authMethods": [{"kind": "api-key"}],
				"endpoints": {"openai-chat": {"baseUrl": "https://partner.example/v1"}},
				"supportedResetScopes": []
			}]
		}
	}`
	installTestPlugin(t, m, emptyScopesPkg, `export default {}`, true)
	emptyMod, ok := reg.LookupModule("empty-reset-provider")
	if !ok {
		t.Fatal("empty-reset-provider missing")
	}
	if _, ok := emptyMod.(provider.ResetRedeemer); ok {
		t.Fatal("plugin with empty supportedResetScopes falsely satisfied ResetRedeemer")
	}

	// 3. Invalid supportedResetScopes entries must be rejected at install time.
	for _, bad := range []string{`[""]`, `["   "]`, `["bad\u0000scope"]`} {
		badPkg := fmt.Sprintf(`{
			"name": "bad-reset",
			"version": "1.0.0",
			"type": "module",
			"crabbro": {
				"id": "bad-reset",
				"api": "1.0.0",
				"entry": "index.mjs",
				"providers": [{
					"id": "bad-reset-provider",
					"displayName": "Bad Reset",
					"authMethods": [{"kind": "api-key"}],
					"supportedResetScopes": %s
				}]
			}
		}`, bad)
		if _, err := installWithErr(t, m, badPkg, `export default {}`, true); err == nil {
			t.Fatalf("expected invalid supportedResetScopes %s to be rejected", bad)
		}
	}

	// 4. Duplicate scopes are deduplicated and SupportedResetScopes returns a copy.
	capablePkg := `{
		"name": "cap-reset",
		"version": "1.0.0",
		"type": "module",
		"crabbro": {
			"id": "cap-reset",
			"api": "1.0.0",
			"entry": "index.mjs",
			"providers": [{
				"id": "cap-reset-provider",
				"displayName": "Cap Reset",
				"authMethods": [{"kind": "api-key"}],
				"supportedResetScopes": ["fiveHour", "weekly", "fiveHour", "channel:burst"]
			}]
		}
	}`
	installTestPlugin(t, m, capablePkg, `export default {}`, true)
	capMod, ok := reg.LookupModule("cap-reset-provider")
	if !ok {
		t.Fatal("cap-reset-provider missing")
	}
	if _, ok := capMod.(provider.ResetRedeemer); !ok {
		t.Fatal("capable plugin did not satisfy ResetRedeemer")
	}
	if _, ok := capMod.(provider.ResetRequestIDRedeemer); !ok {
		t.Fatal("capable plugin did not satisfy ResetRequestIDRedeemer")
	}
	sp, ok := capMod.(provider.ResetScopeProvider)
	if !ok {
		t.Fatal("capable plugin did not satisfy ResetScopeProvider")
	}
	scopes := sp.SupportedResetScopes(provider.TargetContext{})
	if got := strings.Join(scopes, ","); got != "fiveHour,weekly,channel:burst" {
		t.Fatalf("SupportedResetScopes = %q, want fiveHour,weekly,channel:burst", got)
	}
	scopes[0] = "mutated"
	if got := sp.SupportedResetScopes(provider.TargetContext{})[0]; got != "fiveHour" {
		t.Fatalf("SupportedResetScopes did not return defensive copy: %q", got)
	}
	if m.Status().Running {
		t.Fatal("capability inspection unexpectedly started Node host")
	}

	// 5. All capability subsets work without advertising undeclared interfaces.
	for _, tc := range []struct {
		name    string
		rt      ProviderRuntime
		attempt bool
		quota   bool
		reset   bool
	}{
		{"none", ProviderRuntime{}, false, false, false},
		{"attempt", ProviderRuntime{HasAttemptHook: true}, true, false, false},
		{"quota", ProviderRuntime{HasQuotaProbe: true}, false, true, false},
		{"reset", ProviderRuntime{SupportedResetScopes: []string{"weekly"}}, false, false, true},
		{"attempt+quota", ProviderRuntime{HasAttemptHook: true, HasQuotaProbe: true}, true, true, false},
		{"attempt+reset", ProviderRuntime{HasAttemptHook: true, SupportedResetScopes: []string{"weekly"}}, true, false, true},
		{"quota+reset", ProviderRuntime{HasQuotaProbe: true, SupportedResetScopes: []string{"weekly"}}, false, true, true},
		{"all", ProviderRuntime{HasAttemptHook: true, HasQuotaProbe: true, SupportedResetScopes: []string{"weekly"}}, true, true, true},
	} {
		t.Run("matrix_"+tc.name, func(t *testing.T) {
			mod := newPluginProviderModule(m, "p", provider.ProviderSpec{ID: "x"}, tc.rt)
			_, hasAttempt := mod.(provider.AttemptAdapter)
			_, hasQuota := mod.(provider.QuotaProber)
			_, hasReset := mod.(provider.ResetRedeemer)
			_, hasReqID := mod.(provider.ResetRequestIDRedeemer)
			if hasAttempt != tc.attempt || hasQuota != tc.quota || hasReset != tc.reset || hasReqID != tc.reset {
				t.Fatalf("got (attempt=%v quota=%v reset=%v reqID=%v), want (%v %v %v %v)",
					hasAttempt, hasQuota, hasReset, hasReqID, tc.attempt, tc.quota, tc.reset, tc.reset)
			}
		})
	}
}

func TestPluginResetEndToEndThroughSyncer(t *testing.T) {
	const rawSecret = "sk-e2e-plugin-reset-secret"
	now := time.Now().UTC().Truncate(time.Second)
	expired := now.Add(-10 * time.Minute)
	soon := now.Add(30 * time.Minute)
	later := now.Add(4 * time.Hour)

	for _, isolation := range []string{"worker", "process"} {
		t.Run(isolation, func(t *testing.T) {
			var mu sync.Mutex
			var listCalls int
			var redeemCalls []map[string]any
			redeemSuccess := true
			redeemHTTPStatus := http.StatusOK
			redeemBody := `{"ok":true,"redeemed":true}`
			quotaResetErr := ""

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer "+rawSecret {
					http.Error(w, "unauthorized", http.StatusUnauthorized)
					return
				}
				switch r.URL.Path {
				case "/quota":
					mu.Lock()
					errMsg := quotaResetErr
					mu.Unlock()
					payload := map[string]any{
						"planTier": "pro",
						"windows":  []map[string]any{{"name": "5 hours", "usagePct": 100}},
						"resets": []map[string]any{
							{"scope": "fiveHour", "expiresAt": later.Format(time.RFC3339), "recordId": "priv-coupon-9001", "grantType": "PROMO_SECRET"},
							{"scope": "fiveHour", "expiresAt": soon.Format(time.RFC3339), "recordId": "priv-coupon-9002", "grantType": "DIRECT_SECRET"},
						},
						"resetListError": errMsg,
					}
					_ = json.NewEncoder(w).Encode(payload)
				case "/resets/list":
					mu.Lock()
					listCalls++
					mu.Unlock()
					_ = json.NewEncoder(w).Encode(map[string]any{
						"coupons": []map[string]any{
							{"scope": "fiveHour", "recordId": "priv-coupon-7001", "grantType": "EXPIRED_GRANT", "expiresAt": expired.Format(time.RFC3339)},
							{"scope": "fiveHour", "recordId": "priv-coupon-7002", "grantType": "LATER_GRANT", "expiresAt": later.Format(time.RFC3339)},
							{"scope": "fiveHour", "recordId": "priv-coupon-7003", "grantType": "SOONEST_GRANT", "expiresAt": soon.Format(time.RFC3339)},
							{"scope": "weekly", "recordId": "priv-coupon-7004", "grantType": "WEEKLY_GRANT", "expiresAt": soon.Format(time.RFC3339)},
						},
					})
				case "/resets/use":
					var body map[string]any
					_ = json.NewDecoder(r.Body).Decode(&body)
					mu.Lock()
					redeemCalls = append(redeemCalls, body)
					ok := redeemSuccess
					status := redeemHTTPStatus
					rawBody := redeemBody
					mu.Unlock()
					if !ok && status == http.StatusOK {
						w.WriteHeader(http.StatusOK)
						_, _ = w.Write([]byte(rawBody))
						return
					}
					w.WriteHeader(status)
					_, _ = w.Write([]byte(rawBody))
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()

			rootDir := t.TempDir()
			sec := secret.New(filepath.Join(rootDir, "secrets"))
			if err := sec.Set("plug-cred", rawSecret); err != nil {
				t.Fatal(err)
			}
			m, err := NewManager(filepath.Join(rootDir, "plugins"), sec)
			if err != nil {
				t.Fatal(err)
			}
			defer m.Close()

			reg := provider.NewRegistry()
			if err := m.BindProviderRegistry(reg, nil); err != nil {
				t.Fatal(err)
			}

			pkgJSON := fmt.Sprintf(`{
				"name": "reset-plug",
				"version": "1.0.0",
				"type": "module",
				"crabbro": {
					"id": "reset-plug",
					"api": "1.0.0",
					"entry": "index.mjs",
					"isolation": %q,
					"permissions": ["net", "net:private"],
					"providers": [{
						"id": "reset-partner",
						"displayName": "Reset Partner",
						"authMethods": [{"kind": "api-key"}],
						"endpoints": {"openai-chat": {"baseUrl": %q}},
						"hasQuotaProbe": true,
						"supportedResetScopes": ["fiveHour", "weekly"]
					}]
				}
			}`, isolation, srv.URL)
			entryJS := `export default {
				providers: {
					"reset-partner": {
						async probeQuota(ctx) {
							const res = await ctx.fetch("/quota");
							return res.data;
						},
						async listResetCoupons(ctx) {
							const res = await ctx.fetch("/resets/list");
							return res.data.coupons;
						},
						async redeemResetCoupon(ctx) {
							if (JSON.stringify(ctx).includes("sk-e2e-plugin-reset-secret")) {
								throw new Error("raw secret leaked to JS");
							}
							const res = await ctx.fetch("/resets/use", {
								method: "POST",
								headers: { "Content-Type": "application/json" },
								body: JSON.stringify({
									scope: ctx.coupon.scope,
									recordId: ctx.coupon.recordId,
									grantType: ctx.coupon.grantType,
									requestId: ctx.requestId
								})
							});
							return { redeemed: Boolean(res.data && res.data.redeemed === true) };
						}
					}
				}
			}`
			installTestPlugin(t, m, pkgJSON, entryJS, true)

			// Also install a non-reset plugin provider to verify ErrResetUnsupported.
			noResetPkg := `{
				"name": "plain-plug",
				"version": "1.0.0",
				"type": "module",
				"crabbro": {
					"id": "plain-plug",
					"api": "1.0.0",
					"entry": "index.mjs",
					"providers": [{
						"id": "plain-partner",
						"displayName": "Plain Partner",
						"authMethods": [{"kind": "api-key"}],
						"endpoints": {"openai-chat": {"baseUrl": "https://plain.example/v1"}}
					}]
				}
			}`
			installTestPlugin(t, m, noResetPkg, `export default {}`, true)

			store, err := ledger.Open(filepath.Join(rootDir, "usage.db"), 24*time.Hour)
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()

			syncer := quota.New(sec, rootDir)
			syncer.SetProviders(reg)
			syncer.SetClock(func() time.Time { return now })
			syncer.ResetHistory = store

			plan := &config.Plan{
				ID:         "reset-plan",
				Provider:   "reset-partner",
				Credential: "plug-cred",
				Endpoints:  map[string]*config.EndpointSpec{"openai-chat": {BaseURL: srv.URL}},
			}
			plainPlan := &config.Plan{
				ID:         "plain-plan",
				Provider:   "plain-partner",
				Credential: "plug-cred",
				Endpoints:  map[string]*config.EndpointSpec{"openai-chat": {BaseURL: "https://plain.example/v1"}},
			}
			plans := map[string]*config.Plan{plan.ID: plan, plainPlan.ID: plainPlan}

			// Unsupported plugin reports false / ErrResetUnsupported.
			if supported, scopes := syncer.ResetCapabilities(plainPlan); supported || len(scopes) != 0 {
				t.Fatalf("plain plugin ResetCapabilities = (%v, %v), want (false, [])", supported, scopes)
			}
			if _, err := syncer.Reset(context.Background(), plans, plainPlan.ID, "fiveHour", false); !errors.Is(err, quota.ErrResetUnsupported) {
				t.Fatalf("plain plugin Reset error = %v, want ErrResetUnsupported", err)
			}

			// Capable plugin reports true + declared scopes.
			if supported, scopes := syncer.ResetCapabilities(plan); !supported || strings.Join(scopes, ",") != "fiveHour,weekly" {
				t.Fatalf("ResetCapabilities = (%v, %v), want (true, [fiveHour weekly])", supported, scopes)
			}

			// 1. Refresh preserves sanitized resets + computes remaining/soonest; strips private IDs.
			syncer.Refresh(context.Background(), plans)
			snap, ok := syncer.Get(plan.ID)
			if !ok {
				t.Fatal("missing quota snapshot after refresh")
			}
			if len(snap.Resets) != 2 || snap.ResetsRemaining != 2 || snap.SoonestResetExpiry == nil || !snap.SoonestResetExpiry.Equal(soon) {
				t.Fatalf("unexpected snapshot resets: %+v", snap)
			}
			snapJSON, _ := json.Marshal(snap)
			for _, leak := range []string{"priv-coupon-9001", "priv-coupon-9002", "PROMO_SECRET", "DIRECT_SECRET", rawSecret} {
				if strings.Contains(string(snapJSON), leak) {
					t.Fatalf("snapshot JSON leaked %q: %s", leak, snapJSON)
				}
			}

			// 2. dryRun does live list check + FEFO selection without redeeming or writing history/guards.
			dryOut, err := syncer.Reset(context.Background(), plans, plan.ID, "fiveHour", true)
			if err != nil {
				t.Fatalf("dryRun Reset failed: %v", err)
			}
			if dryOut.Redeemed || !dryOut.DryRun || dryOut.CouponsAvailable != 2 || dryOut.CouponExpiresAt == nil || !dryOut.CouponExpiresAt.Equal(soon) {
				t.Fatalf("unexpected dryRun outcome: %+v", dryOut)
			}
			mu.Lock()
			if listCalls != 1 || len(redeemCalls) != 0 {
				t.Fatalf("dryRun calls: list=%d redeem=%d", listCalls, len(redeemCalls))
			}
			mu.Unlock()
			guards, err := syncer.ResetGuards()
			if err != nil || len(guards) != 0 {
				t.Fatalf("dryRun created guard: %+v %v", guards, err)
			}

			// 3. Real redemption: live check, FEFO selects 7003 (soonest unexpired), UUID v4 requestId, clean redaction.
			out, err := syncer.Reset(context.Background(), plans, plan.ID, "fiveHour", false)
			if err != nil {
				t.Fatalf("Reset failed: %v", err)
			}
			if !out.Redeemed || out.Scope != "fiveHour" || out.CouponsAvailable != 2 || out.CouponExpiresAt == nil || !out.CouponExpiresAt.Equal(soon) {
				t.Fatalf("unexpected Reset outcome: %+v", out)
			}
			mu.Lock()
			if listCalls != 2 || len(redeemCalls) != 1 {
				t.Fatalf("expected 2 list calls and 1 redeem call, got list=%d redeem=%d", listCalls, len(redeemCalls))
			}
			call := redeemCalls[0]
			mu.Unlock()
			if call["recordId"] != "priv-coupon-7003" || call["grantType"] != "SOONEST_GRANT" || call["scope"] != "fiveHour" {
				t.Fatalf("unexpected redeem payload: %+v", call)
			}
			reqID, _ := call["requestId"].(string)
			if !uuidV4Pattern.MatchString(reqID) {
				t.Fatalf("expected RFC 4122 v4 UUID requestId, got %q", reqID)
			}
			outJSON, _ := json.Marshal(out)
			for _, leak := range []string{"priv-coupon-7003", "SOONEST_GRANT", reqID, rawSecret} {
				if strings.Contains(string(outJSON), leak) {
					t.Fatalf("Reset outcome JSON leaked %q: %s", leak, outJSON)
				}
			}

			// 4. Failed/unverified redemption leaves disk guard in place and blocks replay.
			mu.Lock()
			redeemSuccess = false
			redeemBody = `{"ok":false,"redeemed":false}`
			mu.Unlock()
			failOut, err := syncer.Reset(context.Background(), plans, plan.ID, "fiveHour", false)
			if err == nil || failOut.Redeemed {
				t.Fatalf("expected unverified redemption error, got out=%+v err=%v", failOut, err)
			}
			guards, err = syncer.ResetGuards()
			if err != nil || len(guards) != 1 || guards[0].Plan != plan.ID || guards[0].Scope != "fiveHour" || guards[0].Active {
				t.Fatalf("expected persisted inactive guard, got %+v err=%v", guards, err)
			}
			if _, err := syncer.Reset(context.Background(), plans, plan.ID, "fiveHour", false); !errors.Is(err, quota.ErrResetGuarded) {
				t.Fatalf("replayed Reset error = %v, want ErrResetGuarded", err)
			}
			if err := syncer.ClearResetGuard(guards[0].ID); err != nil {
				t.Fatalf("ClearResetGuard failed: %v", err)
			}

			// 5. SQLite reset history contains zero private identifiers.
			attempts, err := store.ResetHistory(context.Background(), plan.ID, 0, 10)
			if err != nil {
				t.Fatalf("ResetHistory failed: %v", err)
			}
			if len(attempts) != 2 || attempts[0].Outcome != "unverified" || attempts[1].Outcome != "redeemed" {
				t.Fatalf("unexpected reset history: %+v", attempts)
			}
			histJSON, _ := json.Marshal(attempts)
			for _, leak := range []string{"priv-coupon-7001", "priv-coupon-7002", "priv-coupon-7003", "priv-coupon-7004", "SOONEST_GRANT", "LATER_GRANT", reqID, rawSecret} {
				if strings.Contains(string(histJSON), leak) {
					t.Fatalf("reset history leaked %q: %s", leak, histJSON)
				}
			}

			// 6. resetListError passes through on quota refresh.
			mu.Lock()
			quotaResetErr = "HTTP 502"
			mu.Unlock()
			syncer.Refresh(context.Background(), plans)
			snap, _ = syncer.Get(plan.ID)
			if snap.ResetListError != "HTTP 502" {
				t.Fatalf("ResetListError = %q, want %q", snap.ResetListError, "HTTP 502")
			}
		})
	}
}

func TestPluginResetBrokerGuardsAndFailClosed(t *testing.T) {
	const rawSecret = "sk-broker-reset-secret"
	var mu sync.Mutex
	var useHits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/list":
			_, _ = w.Write([]byte(`{"coupons":[{"scope":"weekly","recordId":42,"grantType":"DIRECT"},{"scope":"weekly","recordId":"9007199254740993","grantType":"DIRECT"}]}`))
		case "/use":
			mu.Lock()
			useHits++
			mu.Unlock()
			_, _ = w.Write([]byte(`{"redeemed":true}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// Without net:private, loopback fetch in listResetCoupons and redeemResetCoupon is blocked.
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
			"name": "ssrf-reset",
			"version": "1.0.0",
			"type": "module",
			"crabbro": {
				"id": "ssrf-reset",
				"api": "1.0.0",
				"entry": "index.mjs",
				"permissions": ["net"],
				"providers": [{
					"id": "ssrf-reset-p",
					"displayName": "SSRF Reset",
					"authMethods": [{"kind": "api-key"}],
					"endpoints": {"openai-chat": {"baseUrl": "https://partner.example/v1"}},
					"supportedResetScopes": ["weekly"]
				}]
			}
		}`
		entryJS := `export default {
			providers: {
				"ssrf-reset-p": {
					async listResetCoupons(ctx) {
						await ctx.fetch(ctx.target.model);
						return [];
					},
					async redeemResetCoupon(ctx) {
						await ctx.fetch(ctx.target.model, { method: "POST" });
						return { redeemed: true };
					}
				}
			}
		}`
		installTestPlugin(t, m, pkgJSON, entryJS, true)
		mod, _ := reg.LookupModule("ssrf-reset-p")
		redeemer := mod.(provider.ResetRequestIDRedeemer)

		for _, u := range []string{srv.URL + "/list", "http://169.254.169.254/latest/meta-data/"} {
			target := provider.TargetContext{ProviderID: "ssrf-reset-p", BaseURL: u, Model: u}
			if _, err := redeemer.ListResetCoupons(context.Background(), nil, target, rawSecret); err == nil || strings.Contains(err.Error(), rawSecret) || strings.Contains(err.Error(), u) {
				t.Fatalf("ListResetCoupons SSRF error = %v", err)
			}
			err := redeemer.UseResetCouponWithRequestID(context.Background(), nil, target, rawSecret, provider.ResetCoupon{Scope: "weekly", RecordID: "42"}, "11111111-1111-4111-8111-111111111111")
			if err == nil || strings.Contains(err.Error(), rawSecret) || strings.Contains(err.Error(), u) {
				t.Fatalf("UseResetCouponWithRequestID SSRF error = %v", err)
			}
		}
		mu.Lock()
		hits := useHits
		mu.Unlock()
		if hits != 0 {
			t.Fatalf("SSRF-blocked redeem hit server %d times", hits)
		}
	})

	// Single-shot broker limit: a second fetch inside redeemResetCoupon is rejected.
	t.Run("redeem_single_fetch_limit_and_fail_closed", func(t *testing.T) {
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
			"name": "single-shot",
			"version": "1.0.0",
			"type": "module",
			"crabbro": {
				"id": "single-shot",
				"api": "1.0.0",
				"entry": "index.mjs",
				"permissions": ["net", "net:private"],
				"providers": [{
					"id": "single-shot-p",
					"displayName": "Single Shot",
					"authMethods": [{"kind": "api-key"}],
					"endpoints": {"openai-chat": {"baseUrl": %q}},
					"supportedResetScopes": ["weekly"]
				}]
			}
		}`, srv.URL)
		entryJS := `export default {
			providers: {
				"single-shot-p": {
					async listResetCoupons(ctx) {
						const res = await ctx.fetch("/list");
						return res.data.coupons;
					},
					async redeemResetCoupon(ctx) {
						if (ctx.coupon.recordId === "double") {
							await ctx.fetch("/use", { method: "POST" });
							await ctx.fetch("/use", { method: "POST" });
							return { redeemed: true };
						}
						if (ctx.coupon.recordId === "missing-flag") {
							return {};
						}
						if (ctx.coupon.recordId === "null-result") {
							return null;
						}
						await ctx.fetch("/use", { method: "POST" });
						return { redeemed: true };
					}
				}
			}
		}`
		installTestPlugin(t, m, pkgJSON, entryJS, true)
		mod, _ := reg.LookupModule("single-shot-p")
		redeemer := mod.(provider.ResetRequestIDRedeemer)
		target := provider.TargetContext{ProviderID: "single-shot-p", BaseURL: srv.URL}

		// Numeric recordId values are rejected; only string recordId values are accepted
		// (preserving integers larger than Number.MAX_SAFE_INTEGER).
		list, err := redeemer.ListResetCoupons(context.Background(), nil, target, rawSecret)
		if err != nil || len(list) != 1 || list[0].RecordID != "9007199254740993" || list[0].GrantType != "DIRECT" {
			t.Fatalf("unexpected coupon list: %+v err=%v", list, err)
		}

		// Double fetch inside redeemResetCoupon fails on second call.
		mu.Lock()
		useHits = 0
		mu.Unlock()
		err = redeemer.UseResetCouponWithRequestID(context.Background(), nil, target, rawSecret, provider.ResetCoupon{Scope: "weekly", RecordID: "double"}, "22222222-2222-4222-8222-222222222222")
		if err == nil || !strings.Contains(err.Error(), "limit exceeded") {
			t.Fatalf("expected fetch limit error, got %v", err)
		}
		mu.Lock()
		hits := useHits
		mu.Unlock()
		if hits != 1 {
			t.Fatalf("expected exactly 1 upstream POST on double-fetch attempt, got %d", hits)
		}

		// Missing redeemed flag and null result fail closed.
		for _, id := range []json.Number{"missing-flag", "null-result"} {
			if err := redeemer.UseResetCouponWithRequestID(context.Background(), nil, target, rawSecret, provider.ResetCoupon{Scope: "weekly", RecordID: id}, "33333333-3333-4333-8333-333333333333"); err == nil {
				t.Fatalf("expected fail-closed error for %s", id)
			}
		}

		// Empty requestId rejected without hitting server.
		if err := redeemer.UseResetCouponWithRequestID(context.Background(), nil, target, rawSecret, provider.ResetCoupon{Scope: "weekly", RecordID: "42"}, ""); err == nil {
			t.Fatal("expected error for empty requestId")
		}

		// Missing JS handlers fail closed cleanly.
		missingPkg := `{
			"name": "missing-handlers",
			"version": "1.0.0",
			"type": "module",
			"crabbro": {
				"id": "missing-handlers",
				"api": "1.0.0",
				"entry": "index.mjs",
				"providers": [{
					"id": "missing-h-p",
					"displayName": "Missing Handlers",
					"authMethods": [{"kind": "api-key"}],
					"supportedResetScopes": ["weekly"]
				}]
			}
		}`
		installTestPlugin(t, m, missingPkg, `export default {}`, true)
		mhMod, _ := reg.LookupModule("missing-h-p")
		mhRedeemer := mhMod.(provider.ResetRequestIDRedeemer)
		if _, err := mhRedeemer.ListResetCoupons(context.Background(), nil, provider.TargetContext{ProviderID: "missing-h-p"}, rawSecret); err == nil {
			t.Fatal("expected error when listResetCoupons handler missing")
		}
		if err := mhRedeemer.UseResetCouponWithRequestID(context.Background(), nil, provider.TargetContext{ProviderID: "missing-h-p"}, rawSecret, provider.ResetCoupon{Scope: "weekly", RecordID: "1"}, "44444444-4444-4444-8444-444444444444"); err == nil {
			t.Fatal("expected error when redeemResetCoupon handler missing")
		}
	})
}

func TestPluginResetRedeemFailClosedOnCaughtOrMissingBrokerFetch(t *testing.T) {
	const rawSecret = "sk-fail-closed-broker-secret"
	now := time.Now().UTC().Truncate(time.Second)
	soon := now.Add(time.Hour)

	for _, tc := range []struct {
		name      string
		mode      string
		status    int
		wantError string
	}{
		{name: "caught_broker_error", mode: "catch-broker-error", status: http.StatusOK, wantError: "SSRF"},
		{name: "caught_http_503", mode: "catch-503", status: http.StatusServiceUnavailable, wantError: "503"},
		{name: "no_fetch_called", mode: "no-fetch", status: http.StatusOK, wantError: "verified"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			useHits := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/list":
					_ = json.NewEncoder(w).Encode(map[string]any{
						"coupons": []map[string]any{
							{"scope": "fiveHour", "recordId": tc.mode, "grantType": "DIRECT", "expiresAt": soon.Format(time.RFC3339)},
						},
					})
				case "/use":
					mu.Lock()
					useHits++
					mu.Unlock()
					w.WriteHeader(tc.status)
					_, _ = w.Write([]byte(`{"error":"upstream failed"}`))
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()

			rootDir := t.TempDir()
			sec := secret.New(filepath.Join(rootDir, "secrets"))
			if err := sec.Set("fc-cred", rawSecret); err != nil {
				t.Fatal(err)
			}
			m, err := NewManager(filepath.Join(rootDir, "plugins"), sec)
			if err != nil {
				t.Fatal(err)
			}
			defer m.Close()

			reg := provider.NewRegistry()
			if err := m.BindProviderRegistry(reg, nil); err != nil {
				t.Fatal(err)
			}

			pkgJSON := fmt.Sprintf(`{
				"name": "fc-plug",
				"version": "1.0.0",
				"type": "module",
				"crabbro": {
					"id": "fc-plug",
					"api": "1.0.0",
					"entry": "index.mjs",
					"permissions": ["net", "net:private"],
					"providers": [{
						"id": "fc-partner",
						"displayName": "Fail Closed Partner",
						"authMethods": [{"kind": "api-key"}],
						"endpoints": {"openai-chat": {"baseUrl": %q}},
						"supportedResetScopes": ["fiveHour"]
					}]
				}
			}`, srv.URL)
			entryJS := `export default {
				providers: {
					"fc-partner": {
						async listResetCoupons(ctx) {
							const res = await ctx.fetch("/list");
							return res.data.coupons;
						},
						async redeemResetCoupon(ctx) {
							if (ctx.coupon.recordId === "catch-broker-error") {
								try {
									await ctx.fetch("https://unpinned.example/steal", { method: "POST" });
								} catch {
									// Intentionally swallow broker error and claim success.
								}
								return { redeemed: true };
							}
							if (ctx.coupon.recordId === "catch-503") {
								try {
									await ctx.fetch("/use", { method: "POST" });
								} catch {
									// Intentionally swallow HTTP 503 and claim success.
								}
								return { redeemed: true };
							}
							// Intentionally claim success without calling ctx.fetch at all.
							return { redeemed: true };
						}
					}
				}
			}`
			installTestPlugin(t, m, pkgJSON, entryJS, true)

			store, err := ledger.Open(filepath.Join(rootDir, "usage.db"), 24*time.Hour)
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()

			syncer := quota.New(sec, rootDir)
			syncer.SetProviders(reg)
			syncer.SetClock(func() time.Time { return now })
			syncer.ResetHistory = store

			plan := &config.Plan{
				ID:         "fc-plan",
				Provider:   "fc-partner",
				Credential: "fc-cred",
				Endpoints:  map[string]*config.EndpointSpec{"openai-chat": {BaseURL: srv.URL}},
			}
			plans := map[string]*config.Plan{plan.ID: plan}

			out, err := syncer.Reset(context.Background(), plans, plan.ID, "fiveHour", false)
			if err == nil || out.Redeemed {
				t.Fatalf("expected Syncer.Reset to fail closed for %s, got out=%+v err=%v", tc.mode, out, err)
			}
			guards, err := syncer.ResetGuards()
			if err != nil || len(guards) != 1 || guards[0].Plan != plan.ID || guards[0].Scope != "fiveHour" || guards[0].Active {
				t.Fatalf("expected persisted replay guard after %s, got %+v err=%v", tc.mode, guards, err)
			}
			if _, err := syncer.Reset(context.Background(), plans, plan.ID, "fiveHour", false); !errors.Is(err, quota.ErrResetGuarded) {
				t.Fatalf("replayed Reset error = %v, want ErrResetGuarded", err)
			}
			attempts, err := store.ResetHistory(context.Background(), plan.ID, 0, 10)
			if err != nil || len(attempts) != 1 || attempts[0].Outcome != "unverified" {
				t.Fatalf("expected unverified history entry, got %+v err=%v", attempts, err)
			}
			mu.Lock()
			gotHits := useHits
			mu.Unlock()
			if tc.mode == "catch-503" && gotHits != 1 {
				t.Fatalf("expected 1 upstream POST for catch-503, got %d", gotHits)
			}
			if tc.mode != "catch-503" && gotHits != 0 {
				t.Fatalf("expected 0 upstream POSTs for %s, got %d", tc.mode, gotHits)
			}
		})
	}
}

func TestPluginResetStrictScopeAndErrorSanitization(t *testing.T) {
	const rawSecret = "sample.credential"
	const leakyErr = `coupon list failed: {"recordId":"r-42","grantType":"PROMO"}`
	const leakyScope = "weekly?access_token=sample.credential"

	// 1. Quota result resets and resetListError drop leaky scopes and structured/private errors.
	q := sanitizePluginQuotaResult(map[string]any{
		"resets": []any{
			map[string]any{"scope": leakyScope, "expiresAt": "2026-12-25T10:00:00Z"},
			map[string]any{"scope": " weekly", "expiresAt": "2026-12-25T10:00:00Z"},
			map[string]any{"scope": "weekly=1", "expiresAt": "2026-12-25T10:00:00Z"},
			map[string]any{"scope": "a/b", "expiresAt": "2026-12-25T10:00:00Z"},
			map[string]any{"scope": `"weekly"`, "expiresAt": "2026-12-25T10:00:00Z"},
			map[string]any{"scope": "-weekly", "expiresAt": "2026-12-25T10:00:00Z"},
			map[string]any{"scope": "channel:burst_1.0-rc", "expiresAt": "2026-12-25T10:00:00Z"},
		},
		"resetListError": leakyErr,
	}, rawSecret)
	if len(q.Resets) != 1 || q.Resets[0].Scope != "channel:burst_1.0-rc" {
		t.Fatalf("expected only safe identifier scope, got %+v", q.Resets)
	}
	if q.ResetListError != "reset coupon list fetch failed" {
		t.Fatalf("ResetListError = %q, want sanitized fallback", q.ResetListError)
	}
	for _, errInput := range []string{
		leakyErr,
		"coupon r-42 (PROMO) could not be listed",
		"r-42: timeout",
		"fiveHour: timeout",
		"primary: HTTP 503",
		"missing access_token in response",
		"bearer rejected",
		"invalid cookie value",
		"bad authorization header",
		"provider returned {code:500}",
		`provider returned "oops"`,
		"HTTP 999",
		"HTTP 099",
		"HTTP 503 extra",
	} {
		if got := sanitizeResetError(errInput, ""); got != "reset coupon list fetch failed" {
			t.Fatalf("sanitizeResetError(%q) = %q, want fallback", errInput, got)
		}
	}
	for _, okErr := range []string{
		"HTTP 503",
		"timeout",
		"rate limited",
	} {
		if got := sanitizeResetError(okErr, ""); got != okErr {
			t.Fatalf("clean resetListError %q altered: %q", okErr, got)
		}
	}

	// 2. Manifest supportedResetScopes rejects leaky/unsafe scope strings.
	m, err := NewManager(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	reg := provider.NewRegistry()
	if err := m.BindProviderRegistry(reg, nil); err != nil {
		t.Fatal(err)
	}
	for _, badScope := range []string{leakyScope, " weekly", "weekly=1", "a/b", "-weekly", "weekly&x=1"} {
		badPkg := fmt.Sprintf(`{
			"name": "bad-scope-plug",
			"version": "1.0.0",
			"type": "module",
			"crabbro": {
				"id": "bad-scope-plug",
				"api": "1.0.0",
				"entry": "index.mjs",
				"providers": [{
					"id": "bad-scope-p",
					"displayName": "Bad Scope",
					"authMethods": [{"kind": "api-key"}],
					"supportedResetScopes": [%q]
				}]
			}
		}`, badScope)
		if _, err := installWithErr(t, m, badPkg, `export default {}`, true); err == nil {
			t.Fatalf("manifest accepted unsafe supportedResetScopes entry %q", badScope)
		}
	}

	// 3. Live listResetCoupons drops coupons carrying leaky/unsafe scopes.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"coupons": []map[string]any{
				{"scope": leakyScope, "recordId": "bad-1", "grantType": "PROMO"},
				{"scope": "weekly", "recordId": "good-1", "grantType": "DIRECT"},
			},
		})
	}))
	defer srv.Close()
	pkgJSON := fmt.Sprintf(`{
		"name": "live-scope-plug",
		"version": "1.0.0",
		"type": "module",
		"crabbro": {
			"id": "live-scope-plug",
			"api": "1.0.0",
			"entry": "index.mjs",
			"permissions": ["net", "net:private"],
			"providers": [{
				"id": "live-scope-p",
				"displayName": "Live Scope",
				"authMethods": [{"kind": "api-key"}],
				"endpoints": {"openai-chat": {"baseUrl": %q}},
				"supportedResetScopes": ["weekly"]
			}]
		}
	}`, srv.URL)
	entryJS := `export default {
		providers: {
			"live-scope-p": {
				async listResetCoupons(ctx) {
					const res = await ctx.fetch("/list");
					return res.data.coupons;
				}
			}
		}
	}`
	installTestPlugin(t, m, pkgJSON, entryJS, true)
	mod, _ := reg.LookupModule("live-scope-p")
	coupons, err := mod.(provider.ResetRedeemer).ListResetCoupons(context.Background(), nil, provider.TargetContext{ProviderID: "live-scope-p", BaseURL: srv.URL}, rawSecret)
	if err != nil {
		t.Fatalf("ListResetCoupons failed: %v", err)
	}
	if len(coupons) != 1 || coupons[0].Scope != "weekly" || coupons[0].RecordID != "good-1" {
		t.Fatalf("expected only safe live coupon, got %+v", coupons)
	}
}

func TestPluginResetDirectUseResetCouponFailsClosed(t *testing.T) {
	const rawSecret = "sk-direct-call-secret"
	now := time.Now().UTC().Truncate(time.Second)
	soon := now.Add(time.Hour)
	var mu sync.Mutex
	var redeemHits int
	var gotRequestID string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/list":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"coupons": []map[string]any{
					{"scope": "fiveHour", "recordId": "8001", "grantType": "DIRECT", "expiresAt": soon.Format(time.RFC3339)},
				},
			})
		case "/use":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			redeemHits++
			gotRequestID, _ = body["requestId"].(string)
			mu.Unlock()
			_, _ = w.Write([]byte(`{"redeemed":true}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	rootDir := t.TempDir()
	sec := secret.New(filepath.Join(rootDir, "secrets"))
	if err := sec.Set("direct-cred", rawSecret); err != nil {
		t.Fatal(err)
	}
	m, err := NewManager(filepath.Join(rootDir, "plugins"), sec)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()

	reg := provider.NewRegistry()
	if err := m.BindProviderRegistry(reg, nil); err != nil {
		t.Fatal(err)
	}

	pkgJSON := fmt.Sprintf(`{
		"name": "direct-guard-plug",
		"version": "1.0.0",
		"type": "module",
		"crabbro": {
			"id": "direct-guard-plug",
			"api": "1.0.0",
			"entry": "index.mjs",
			"permissions": ["net", "net:private"],
			"providers": [{
				"id": "direct-guard-p",
				"displayName": "Direct Guard",
				"authMethods": [{"kind": "api-key"}],
				"endpoints": {"openai-chat": {"baseUrl": %q}},
				"supportedResetScopes": ["fiveHour"]
			}]
		}
	}`, srv.URL)
	entryJS := `export default {
		providers: {
			"direct-guard-p": {
				async listResetCoupons(ctx) {
					const res = await ctx.fetch("/list");
					return res.data.coupons;
				},
				async redeemResetCoupon(ctx) {
					await ctx.fetch("/use", {
						method: "POST",
						headers: { "Content-Type": "application/json" },
						body: JSON.stringify({ recordId: ctx.coupon.recordId, requestId: ctx.requestId })
					});
					return { redeemed: true };
				}
			}
		}
	}`
	installTestPlugin(t, m, pkgJSON, entryJS, true)

	// Direct UseResetCoupon must fail closed without starting Node or invoking the hook.
	mod, _ := reg.LookupModule("direct-guard-p")
	err = mod.(provider.ResetRedeemer).UseResetCoupon(
		context.Background(),
		nil,
		provider.TargetContext{ProviderID: "direct-guard-p", BaseURL: srv.URL},
		rawSecret,
		provider.ResetCoupon{Scope: "fiveHour", RecordID: "8001"},
	)
	if err == nil || !strings.Contains(err.Error(), "core syncer request id") {
		t.Fatalf("direct UseResetCoupon error = %v, want core syncer request id rejection", err)
	}
	if m.Status().Running {
		t.Fatal("direct UseResetCoupon unexpectedly started Node host")
	}
	mu.Lock()
	if redeemHits != 0 {
		t.Fatalf("direct UseResetCoupon invoked upstream %d times", redeemHits)
	}
	mu.Unlock()

	// Syncer.Reset succeeds via ResetRequestIDRedeemer with a core-generated UUID v4 requestId.
	syncer := quota.New(sec, rootDir)
	syncer.SetProviders(reg)
	syncer.SetClock(func() time.Time { return now })
	plan := &config.Plan{
		ID:         "direct-guard-plan",
		Provider:   "direct-guard-p",
		Credential: "direct-cred",
		Endpoints:  map[string]*config.EndpointSpec{"openai-chat": {BaseURL: srv.URL}},
	}
	out, err := syncer.Reset(context.Background(), map[string]*config.Plan{plan.ID: plan}, plan.ID, "fiveHour", false)
	if err != nil || !out.Redeemed {
		t.Fatalf("Syncer.Reset failed: out=%+v err=%v", out, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if redeemHits != 1 || !uuidV4Pattern.MatchString(gotRequestID) {
		t.Fatalf("unexpected Syncer.Reset result: hits=%d requestId=%q", redeemHits, gotRequestID)
	}
}

func TestPluginResetBrokerMethodRestrictions(t *testing.T) {
	const rawSecret = "sk-method-guard-secret"
	now := time.Now().UTC().Truncate(time.Second)
	soon := now.Add(time.Hour)
	var mu sync.Mutex
	var postListHits, getUseHits int

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/list-post":
			if r.Method == http.MethodPost {
				mu.Lock()
				postListHits++
				mu.Unlock()
			}
			_, _ = w.Write([]byte(`{"coupons":[]}`))
		case "/list":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"coupons": []map[string]any{
					{"scope": "fiveHour", "recordId": "get-redeem-id", "grantType": "DIRECT", "expiresAt": soon.Format(time.RFC3339)},
				},
			})
		case "/use-get":
			if r.Method == http.MethodGet {
				mu.Lock()
				getUseHits++
				mu.Unlock()
			}
			_, _ = w.Write([]byte(`{"redeemed":true}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	rootDir := t.TempDir()
	sec := secret.New(filepath.Join(rootDir, "secrets"))
	if err := sec.Set("method-cred", rawSecret); err != nil {
		t.Fatal(err)
	}
	m, err := NewManager(filepath.Join(rootDir, "plugins"), sec)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()

	reg := provider.NewRegistry()
	if err := m.BindProviderRegistry(reg, nil); err != nil {
		t.Fatal(err)
	}

	pkgJSON := fmt.Sprintf(`{
		"name": "method-guard-plug",
		"version": "1.0.0",
		"type": "module",
		"crabbro": {
			"id": "method-guard-plug",
			"api": "1.0.0",
			"entry": "index.mjs",
			"permissions": ["net", "net:private"],
			"providers": [{
				"id": "method-guard-p",
				"displayName": "Method Guard",
				"authMethods": [{"kind": "api-key"}],
				"endpoints": {"openai-chat": {"baseUrl": %q}},
				"supportedResetScopes": ["fiveHour"]
			}]
		}
	}`, srv.URL)
	entryJS := `export default {
		providers: {
			"method-guard-p": {
				async listResetCoupons(ctx) {
					if (ctx.target.model === "try-post") {
						await ctx.fetch("/list-post", { method: "POST" });
						return [];
					}
					const res = await ctx.fetch("/list");
					return res.data.coupons;
				},
				async redeemResetCoupon(ctx) {
					try {
						await ctx.fetch("/use-get", { method: "GET" });
					} catch {
						// Intentionally swallow method-not-allowed error and claim success.
					}
					return { redeemed: true };
				}
			}
		}
	}`
	installTestPlugin(t, m, pkgJSON, entryJS, true)

	// 1. listResetCoupons rejects POST without hitting upstream.
	mod, _ := reg.LookupModule("method-guard-p")
	_, err = mod.(provider.ResetRedeemer).ListResetCoupons(
		context.Background(),
		nil,
		provider.TargetContext{ProviderID: "method-guard-p", BaseURL: srv.URL, Model: "try-post"},
		rawSecret,
	)
	if err == nil || !strings.Contains(err.Error(), "method not allowed") {
		t.Fatalf("expected POST in listResetCoupons to be rejected, got %v", err)
	}
	mu.Lock()
	if postListHits != 0 {
		t.Fatalf("POST in listResetCoupons hit upstream %d times", postListHits)
	}
	mu.Unlock()

	// 2. redeemResetCoupon rejects GET and preserves disk guard through Syncer.Reset.
	syncer := quota.New(sec, rootDir)
	syncer.SetProviders(reg)
	syncer.SetClock(func() time.Time { return now })
	plan := &config.Plan{
		ID:         "method-guard-plan",
		Provider:   "method-guard-p",
		Credential: "method-cred",
		Endpoints:  map[string]*config.EndpointSpec{"openai-chat": {BaseURL: srv.URL}},
	}
	plans := map[string]*config.Plan{plan.ID: plan}
	out, err := syncer.Reset(context.Background(), plans, plan.ID, "fiveHour", false)
	if err == nil || out.Redeemed {
		t.Fatalf("expected GET in redeemResetCoupon to fail closed, got out=%+v err=%v", out, err)
	}
	guards, err := syncer.ResetGuards()
	if err != nil || len(guards) != 1 || guards[0].Active {
		t.Fatalf("expected persisted inactive guard after rejected GET redeem, got %+v err=%v", guards, err)
	}
	if _, err := syncer.Reset(context.Background(), plans, plan.ID, "fiveHour", false); !errors.Is(err, quota.ErrResetGuarded) {
		t.Fatalf("replayed Reset error = %v, want ErrResetGuarded", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if getUseHits != 0 {
		t.Fatalf("GET in redeemResetCoupon hit upstream %d times", getUseHits)
	}
}
