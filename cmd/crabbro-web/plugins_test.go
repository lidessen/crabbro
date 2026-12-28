package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	internalapi "github.com/lidessen/crabbro/internal/api"
	"github.com/lidessen/crabbro/internal/capture"
	"github.com/lidessen/crabbro/internal/plugin"
	"github.com/lidessen/crabbro/internal/ring"
	"github.com/lidessen/crabbro/internal/secret"
	"github.com/lidessen/crabbro/pkg/api"
	"github.com/lidessen/crabbro/pkg/client"
)

func newTestBridge(timeout time.Duration, fn http.HandlerFunc) *Bridge {
	return &Bridge{
		ctx: context.Background(),
		client: client.New(client.Options{
			BaseURL:   "http://crabbrod.test",
			Timeout:   timeout,
			Transport: bridgeTransport(fn),
		}),
	}
}

func TestListPluginsSnapshotUnified(t *testing.T) {
	b := newTestBridge(2*time.Second, func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.EscapedPath() {
		case "/v1/plugins":
			fmt.Fprint(w, `{"plugins":[{"id":"header-tag","name":"Header Tag","version":"1.2.0","path":"/plugins/header-tag","entry":"index.js","api":"1.0","enabled":true,"priority":10,"failureMode":"fail-open","isolation":"worker","permissions":["headers.write"],"activation":["request"],"digest":"sha256:abc"}]}`)
		case "/v1/opencode-providers":
			fmt.Fprint(w, `{"providers":[{"id":"oc-acme","packageName":"@acme/opencode-provider","version":"0.4.1","source":"@acme/opencode-provider@0.4.1","trusted":true,"enabled":true,"providerId":"acme","displayName":"Acme Cloud","baseUrl":"https://api.acme.test","models":null,"authMethods":null,"hasUsage":true,"hasModelFilter":true,"installedAt":"2026-12-20T09:00:00Z","trustedAt":"2026-12-20T09:00:00Z"}]}`)
		case "/v1/opencode-providers/accounts":
			fmt.Fprint(w, `{"accounts":[{"planId":"acme-work","providerId":"acme","credentialRef":"opencode-acme-work","signedIn":true,"accountId":"acct_123","expiresAt":"2027-01-20T00:00:00Z","expired":false,"eligibleModels":null}]}`)
		default:
			http.NotFound(w, req)
		}
	})

	snap, err := b.ListPluginsSnapshot()
	if err != nil {
		t.Fatalf("ListPluginsSnapshot error: %v", err)
	}
	if !snap.NativeAvailable || len(snap.NativePlugins) != 1 || snap.NativePlugins[0].ID != "header-tag" {
		t.Fatalf("unexpected native plugins: %+v", snap)
	}
	if !snap.OpenCodeAvailable || snap.OpenCodeStatus != openCodeStatusAvailable || len(snap.OpenCodeProviders) != 1 {
		t.Fatalf("unexpected opencode providers: %+v", snap)
	}
	oc := snap.OpenCodeProviders[0]
	if oc.Models == nil || oc.AuthMethods == nil {
		t.Fatalf("expected non-nil normalized slices on provider: %+v", oc)
	}
	if !snap.AccountsAvailable || len(snap.OpenCodeAccounts) != 1 || snap.OpenCodeAccounts[0].EligibleModels == nil {
		t.Fatalf("unexpected opencode accounts: %+v", snap)
	}
}

func TestListPluginsSnapshotOpenCodeUnavailable(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
	}{
		{name: "not found", status: http.StatusNotFound},
		{name: "service unavailable", status: http.StatusServiceUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := newTestBridge(2*time.Second, func(w http.ResponseWriter, req *http.Request) {
				switch req.URL.EscapedPath() {
				case "/v1/plugins":
					fmt.Fprint(w, `{"plugins":[{"id":"native-1","name":"Native One","version":"0.1.0","path":"builtin:native-1","enabled":true}]}`)
				case "/v1/opencode-providers", "/v1/opencode-providers/accounts":
					w.WriteHeader(tc.status)
					fmt.Fprint(w, `{"error":{"code":"internal","message":"opencode providers are not configured"}}`)
				default:
					http.NotFound(w, req)
				}
			})

			snap, err := b.ListPluginsSnapshot()
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !snap.NativeAvailable || len(snap.NativePlugins) != 1 {
				t.Fatalf("native plugins must stay available: %+v", snap)
			}
			if snap.OpenCodeAvailable || snap.OpenCodeStatus != openCodeStatusUnavail || snap.OpenCodeError == "" {
				t.Fatalf("expected unavailable status with message: %+v", snap)
			}
			if snap.AccountsAvailable || snap.AccountsError != "" {
				t.Fatalf("expected silent accounts unavailability: %+v", snap)
			}
		})
	}
}

func TestListPluginsSnapshotPartialErrors(t *testing.T) {
	b := newTestBridge(2*time.Second, func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.EscapedPath() {
		case "/v1/plugins":
			http.Error(w, "boom", http.StatusInternalServerError)
		case "/v1/opencode-providers":
			http.Error(w, "boom", http.StatusInternalServerError)
		case "/v1/opencode-providers/accounts":
			http.Error(w, "boom", http.StatusInternalServerError)
		}
	})

	snap, err := b.ListPluginsSnapshot()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if snap.NativeAvailable || snap.NativeError == "" {
		t.Fatalf("expected native error: %+v", snap)
	}
	if snap.OpenCodeAvailable || snap.OpenCodeStatus != openCodeStatusError || snap.OpenCodeError == "" {
		t.Fatalf("expected opencode error status: %+v", snap)
	}
	if snap.AccountsAvailable || snap.AccountsError == "" {
		t.Fatalf("expected accounts error: %+v", snap)
	}
}

func TestOpenCodeDTOAliasesMatchCanonicalAPITypes(t *testing.T) {
	// Compile-time checks verifying bridge DTOs are exact aliases of pkg/api.
	var (
		_ = func(v api.OpenCodeAuthMethodJSON) OpenCodeAuthMethod { return v }
		_ = func(v api.OpenCodeModelSummaryJSON) OpenCodeModelSummary { return v }
		_ = func(v api.OpenCodeProviderJSON) OpenCodeProvider { return v }
		_ = func(v api.OpenCodeAccountStatusJSON) OpenCodeAccountStatus { return v }
		_ = func(v api.OpenCodeInstallRequest) OpenCodeInstallRequest { return v }
		_ = func(v api.OpenCodeAuthStartRequest) OpenCodeAuthStartRequest { return v }
		_ = func(v api.OpenCodeAuthStartResponse) OpenCodeAuthStartResponse { return v }
		_ = func(v api.OpenCodeAuthCompleteRequest) OpenCodeAuthCompleteRequest { return v }
		_ = func(v api.OpenCodeAuthCompleteResponse) OpenCodeAuthCompleteResponse { return v }
		_ = func(v api.OpenCodeModelsResponse) OpenCodeModelsResponse { return v }
		_ = func(v api.PluginSourceJSON) UnifiedPluginSourceDTO { return v }
		_ = func(v api.PluginTrustJSON) UnifiedPluginTrustDTO { return v }
		_ = func(v api.PluginAccessJSON) UnifiedPluginAccessDTO { return v }
		_ = func(v api.UnifiedPluginJSON) UnifiedPluginItemDTO { return v }
	)

	provider := OpenCodeProvider{
		ID:          "oc-acme",
		PackageName: "@acme/opencode-provider",
		Version:     "0.4.1",
		Source:      "@acme/opencode-provider@0.4.1",
		Trusted:     true,
		Enabled:     true,
		ProviderID:  "acme",
		DisplayName: "Acme Cloud",
		BaseURL:     "https://api.acme.test",
		Models:      []OpenCodeModelSummary{{ID: "m1", Name: "M1", ContextWindow: 128000, MaxOutputTokens: 8192, Reasoning: true, ToolCall: true}},
		AuthMethods: []OpenCodeAuthMethod{{Index: 0, Type: "oauth", Label: "Browser OAuth"}},
		HasUsage:    true,
		InstalledAt: "2026-12-20T09:00:00Z",
		TrustedAt:   "2026-12-20T09:00:00Z",
	}
	raw, err := json.Marshal(provider)
	if err != nil {
		t.Fatalf("marshal failed: %v", err)
	}
	var roundTrip api.OpenCodeProviderJSON
	if err := json.Unmarshal(raw, &roundTrip); err != nil {
		t.Fatalf("unmarshal into pkg/api type failed: %v", err)
	}
	if roundTrip.ID != provider.ID || roundTrip.BaseURL != provider.BaseURL || len(roundTrip.Models) != 1 || len(roundTrip.AuthMethods) != 1 {
		t.Fatalf("round-trip mismatch: %+v", roundTrip)
	}
}

func TestListPluginsSnapshotUnifiedItemsPassthrough(t *testing.T) {
	b := newTestBridge(2*time.Second, func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.EscapedPath() {
		case "/v1/plugins":
			fmt.Fprint(w, `{
				"items": [
					{
						"key": "native:header-tag",
						"id": "header-tag",
						"name": "Header Tag",
						"subtitle": "API 1.0",
						"version": "1.2.0",
						"enabled": true,
						"interface": "native",
						"interfaceLabel": "Crabbro native",
						"source": {"kind": "local", "label": "Local path", "raw": "/plugins/header-tag"},
						"trust": {"status": "isolated", "label": "Isolated (worker)", "detail": "Failure mode: fail-open", "explicitTrustRequired": false, "trusted": true},
						"access": {"summary": "1 declared permission", "permissions": null, "accountAccess": "None declared", "requestContentAccess": "Headers only", "networkAccess": "No outbound network"},
						"native": {"id": "header-tag", "name": "Header Tag", "version": "1.2.0", "path": "/plugins/header-tag", "api": "1.0", "enabled": true}
					},
					{
						"key": "opencode:oc-acme",
						"id": "oc-acme",
						"name": "Acme Cloud",
						"subtitle": "acme",
						"version": "0.4.1",
						"enabled": true,
						"interface": "opencode",
						"interfaceLabel": "OpenCode compatible",
						"source": {"kind": "npm", "label": "npm package", "raw": "@acme/opencode-provider@0.4.1"},
						"trust": {"status": "trusted", "label": "Trusted", "detail": "Explicitly trusted", "explicitTrustRequired": true, "trusted": true, "trustedAt": "2026-12-20T09:00:00Z"},
						"access": {"summary": "Credentials, requests & network", "permissions": ["credentials", "requests", "network:outbound"], "accountAccess": "Credentials scoped to bound plan", "requestContentAccess": "Prompts, tool calls, and responses", "networkAccess": "Direct outbound network from Bun host"},
						"openCode": {"id": "oc-acme", "providerId": "acme", "displayName": "Acme Cloud", "version": "0.4.1", "source": "@acme/opencode-provider@0.4.1", "trusted": true, "enabled": true, "models": null, "authMethods": null}
					}
				]
			}`)
		case "/v1/opencode-providers":
			fmt.Fprint(w, `{"providers":[{"id":"oc-acme","providerId":"acme","displayName":"Acme Cloud","version":"0.4.1","source":"@acme/opencode-provider@0.4.1","trusted":true,"enabled":true,"models":[],"authMethods":[]}]}`)
		case "/v1/opencode-providers/accounts":
			fmt.Fprint(w, `{"accounts":[]}`)
		default:
			http.NotFound(w, req)
		}
	})

	snap, err := b.ListPluginsSnapshot()
	if err != nil {
		t.Fatalf("ListPluginsSnapshot error: %v", err)
	}
	if !snap.NativeAvailable || len(snap.NativePlugins) != 1 || snap.NativePlugins[0].ID != "header-tag" {
		t.Fatalf("expected backfilled native plugins from unified items: %+v", snap)
	}
	if len(snap.UnifiedItems) != 2 {
		t.Fatalf("expected 2 unified items, got %d", len(snap.UnifiedItems))
	}
	if snap.UnifiedItems[0].InterfaceLabel != "Crabbro native" || snap.UnifiedItems[0].Access.Permissions == nil {
		t.Fatalf("unexpected native unified item: %+v", snap.UnifiedItems[0])
	}
	ocItem := snap.UnifiedItems[1]
	if ocItem.InterfaceLabel != "OpenCode compatible" || ocItem.Source.Label != "npm package" || !ocItem.Trust.ExplicitTrustRequired {
		t.Fatalf("unexpected opencode unified item: %+v", ocItem)
	}
	if ocItem.OpenCode == nil || ocItem.OpenCode.Models == nil || ocItem.OpenCode.AuthMethods == nil {
		t.Fatalf("expected normalized nested opencode slices: %+v", ocItem.OpenCode)
	}
}

func TestListPluginsSnapshotLegacyFallbackOmitsUnifiedItems(t *testing.T) {
	b := newTestBridge(2*time.Second, func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.EscapedPath() {
		case "/v1/plugins":
			fmt.Fprint(w, `{"plugins":[{"id":"legacy-native","name":"Legacy Native","version":"0.1.0","path":"builtin:legacy-native","enabled":true}]}`)
		case "/v1/opencode-providers":
			fmt.Fprint(w, `{"providers":[{"id":"oc-legacy","providerId":"legacy","displayName":"Legacy OC","version":"1.0.0","source":"@legacy/oc","trusted":true,"enabled":true,"models":[],"authMethods":[]}]}`)
		case "/v1/opencode-providers/accounts":
			fmt.Fprint(w, `{"accounts":[]}`)
		default:
			http.NotFound(w, req)
		}
	})

	snap, err := b.ListPluginsSnapshot()
	if err != nil {
		t.Fatalf("ListPluginsSnapshot error: %v", err)
	}
	if snap.UnifiedItems != nil {
		t.Fatalf("expected nil UnifiedItems for legacy daemon response, got %+v", snap.UnifiedItems)
	}
	raw, err := json.Marshal(snap)
	if err != nil {
		t.Fatalf("marshal failed: %v", err)
	}
	if strings.Contains(string(raw), `"unifiedItems"`) {
		t.Fatalf("expected unifiedItems omitted in JSON when absent: %s", raw)
	}
	if len(snap.NativePlugins) != 1 || len(snap.OpenCodeProviders) != 1 {
		t.Fatalf("expected legacy native + opencode slices populated: %+v", snap)
	}
}

type stubOpenCodeService struct {
	providers []api.OpenCodeProviderJSON
	accounts  []api.OpenCodeAccountStatusJSON
}

func (s *stubOpenCodeService) List() []api.OpenCodeProviderJSON {
	return append([]api.OpenCodeProviderJSON(nil), s.providers...)
}
func (s *stubOpenCodeService) Get(string) (api.OpenCodeProviderJSON, bool) {
	return api.OpenCodeProviderJSON{}, false
}
func (s *stubOpenCodeService) Install(context.Context, api.OpenCodeInstallRequest) (api.OpenCodeProviderJSON, error) {
	return api.OpenCodeProviderJSON{}, internalapi.ErrOpenCodeUnavailable
}
func (s *stubOpenCodeService) SetEnabled(string, bool) error { return internalapi.ErrOpenCodeUnavailable }
func (s *stubOpenCodeService) Uninstall(string) error        { return internalapi.ErrOpenCodeUnavailable }
func (s *stubOpenCodeService) StartLogin(context.Context, string, api.OpenCodeAuthStartRequest) (api.OpenCodeAuthStartResponse, error) {
	return api.OpenCodeAuthStartResponse{}, internalapi.ErrOpenCodeUnavailable
}
func (s *stubOpenCodeService) CompleteLogin(context.Context, string, api.OpenCodeAuthCompleteRequest) (api.OpenCodeAuthCompleteResponse, error) {
	return api.OpenCodeAuthCompleteResponse{}, internalapi.ErrOpenCodeUnavailable
}
func (s *stubOpenCodeService) CancelLogin(context.Context, string) error {
	return internalapi.ErrOpenCodeUnavailable
}
func (s *stubOpenCodeService) Logout(context.Context, string, string) error {
	return internalapi.ErrOpenCodeUnavailable
}
func (s *stubOpenCodeService) EligibleModels(context.Context, string, string, bool) (api.OpenCodeModelsResponse, error) {
	return api.OpenCodeModelsResponse{}, internalapi.ErrOpenCodeUnavailable
}
func (s *stubOpenCodeService) ListAccounts(context.Context) ([]api.OpenCodeAccountStatusJSON, error) {
	return s.accounts, nil
}

func TestListPluginsSnapshotEndToEndWithAPIServer(t *testing.T) {
	dir := t.TempDir()
	native := []api.Plugin{{
		ID:          "alpha-native",
		Name:        "Alpha Native",
		Version:     "1.0.0",
		Path:        "github:org/alpha-native",
		API:         "1.0",
		Enabled:     true,
		Isolation:   "worker",
		FailureMode: "fail-open",
		Permissions: []string{"secrets:read", "quota:fetch", "net:private"},
	}}
	rawState, err := json.Marshal(map[string]any{"packages": native})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "installed.json"), rawState, 0o600); err != nil {
		t.Fatal(err)
	}
	mgr, err := plugin.NewManager(dir, secret.New(filepath.Join(dir, "secrets")))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mgr.Close)

	srv := internalapi.New("", "", ring.NewRequestBuffer(8), capture.NewBodyCache(1<<10, 1<<10), capture.NewEventHub(), nil, nil, nil, "127.0.0.1:0", nil)
	srv.Plugins = mgr
	srv.OpenCode = &stubOpenCodeService{
		providers: []api.OpenCodeProviderJSON{{
			ID:          "oc-acme",
			PackageName: "@acme/opencode-provider",
			Version:     "0.4.1",
			Source:      "@acme/opencode-provider@0.4.1",
			Trusted:     true,
			Enabled:     true,
			ProviderID:  "acme",
			DisplayName: "Acme Cloud",
			BaseURL:     "https://api.acme.test",
			TrustedAt:   "2026-12-20T09:00:00Z",
		}},
		accounts: []api.OpenCodeAccountStatusJSON{{
			PlanID:        "acme-work",
			ProviderID:    "acme",
			CredentialRef: "opencode-acme-work",
			SignedIn:      true,
		}},
	}
	ts := httptest.NewServer(srv)
	t.Cleanup(ts.Close)

	b := &Bridge{
		ctx:    context.Background(),
		client: client.New(client.Options{BaseURL: ts.URL, Timeout: 2 * time.Second}),
	}
	snap, err := b.ListPluginsSnapshot()
	if err != nil {
		t.Fatalf("ListPluginsSnapshot error: %v", err)
	}
	if !snap.NativeAvailable || !snap.OpenCodeAvailable || !snap.AccountsAvailable {
		t.Fatalf("expected all services available: %+v", snap)
	}
	if len(snap.UnifiedItems) != 2 {
		t.Fatalf("expected 2 unified items from real api.Server, got %d: %+v", len(snap.UnifiedItems), snap.UnifiedItems)
	}
	byKey := map[string]UnifiedPluginItemDTO{}
	for _, item := range snap.UnifiedItems {
		byKey[item.Key] = item
	}
	gotNative, ok := byKey["native:alpha-native"]
	if !ok {
		t.Fatalf("missing native:alpha-native in %+v", byKey)
	}
	wantNative := api.BuildNativeUnifiedPlugin(native[0])
	if gotNative.InterfaceLabel != "Crabbro native" || gotNative.Source != wantNative.Source || gotNative.Trust != wantNative.Trust {
		t.Fatalf("native item mismatch:\n got: %+v\nwant: %+v", gotNative, wantNative)
	}
	if gotNative.Access.NetworkAccess != wantNative.Access.NetworkAccess || gotNative.Access.AccountAccess != wantNative.Access.AccountAccess {
		t.Fatalf("native access mismatch:\n got: %+v\nwant: %+v", gotNative.Access, wantNative.Access)
	}
	if gotNative.Native == nil || gotNative.Native.ID != "alpha-native" {
		t.Fatalf("expected decoded nested native record: %+v", gotNative)
	}

	gotOC, ok := byKey["opencode:oc-acme"]
	if !ok {
		t.Fatalf("missing opencode:oc-acme in %+v", byKey)
	}
	if gotOC.InterfaceLabel != "OpenCode compatible" || gotOC.Source.Kind != "npm" || !gotOC.Trust.ExplicitTrustRequired || !gotOC.Trust.Trusted {
		t.Fatalf("unexpected opencode item: %+v", gotOC)
	}
	if !strings.Contains(gotOC.Access.AccountAccess, "OS user") || strings.Contains(gotOC.Access.AccountAccess, "no access to other plans") {
		t.Fatalf("unexpected opencode account disclosure: %q", gotOC.Access.AccountAccess)
	}
	if gotOC.OpenCode == nil || gotOC.OpenCode.ID != "oc-acme" || gotOC.OpenCode.Models == nil || gotOC.OpenCode.AuthMethods == nil {
		t.Fatalf("expected decoded and normalized nested openCode record: %+v", gotOC.OpenCode)
	}
}

func TestOpenCodeInstallTrustAndLifecycle(t *testing.T) {
	var seen []string
	var installBody OpenCodeInstallRequest
	b := newTestBridge(2*time.Second, func(w http.ResponseWriter, req *http.Request) {
		seen = append(seen, req.Method+" "+req.URL.EscapedPath())
		switch {
		case req.Method == http.MethodPost && req.URL.EscapedPath() == "/v1/opencode-providers":
			raw, _ := io.ReadAll(req.Body)
			_ = json.Unmarshal(raw, &installBody)
			fmt.Fprint(w, `{"id":"@scope/pkg","packageName":"@scope/pkg","version":"1.0.0","source":"@scope/pkg","trusted":true,"enabled":false,"providerId":"scope","displayName":"Scope","baseUrl":"https://api.scope.test","models":[],"authMethods":[]}`)
		case req.Method == http.MethodGet && req.URL.EscapedPath() == "/v1/opencode-providers/@scope%2Fpkg":
			fmt.Fprint(w, `{"id":"@scope/pkg","providerId":"scope","trusted":true,"enabled":false}`)
		case req.Method == http.MethodPost && req.URL.EscapedPath() == "/v1/opencode-providers/@scope%2Fpkg/enable":
			fmt.Fprint(w, `{"id":"@scope/pkg","enabled":true}`)
		case req.Method == http.MethodPost && req.URL.EscapedPath() == "/v1/opencode-providers/@scope%2Fpkg/disable":
			fmt.Fprint(w, `{"id":"@scope/pkg","enabled":false}`)
		case req.Method == http.MethodDelete && req.URL.EscapedPath() == "/v1/opencode-providers/@scope%2Fpkg":
			fmt.Fprint(w, `{"removed":"@scope/pkg"}`)
		default:
			t.Errorf("unexpected request: %s %s", req.Method, req.URL.EscapedPath())
			http.NotFound(w, req)
		}
	})

	if _, err := b.InstallOpenCodeProvider(OpenCodeInstallRequest{Source: "@scope/pkg", Trust: false}); err == nil {
		t.Fatal("expected trust=false install to fail")
	}
	if _, err := b.InstallOpenCodeProvider(OpenCodeInstallRequest{Source: "   ", Trust: true}); err == nil {
		t.Fatal("expected empty source install to fail")
	}
	if len(seen) != 0 {
		t.Fatalf("client-side validation should reject before HTTP call, got %v", seen)
	}

	enableFalse := false
	provider, err := b.InstallOpenCodeProvider(OpenCodeInstallRequest{Source: " @scope/pkg ", Trust: true, Enable: &enableFalse})
	if err != nil {
		t.Fatalf("install failed: %v", err)
	}
	if !installBody.Trust || installBody.Source != "@scope/pkg" || installBody.Enable == nil || *installBody.Enable {
		t.Fatalf("unexpected install payload: %+v", installBody)
	}
	if provider.ID != "@scope/pkg" || provider.Models == nil || provider.AuthMethods == nil {
		t.Fatalf("unexpected provider: %+v", provider)
	}

	if _, err := b.GetOpenCodeProvider("@scope/pkg"); err != nil {
		t.Fatalf("get failed: %v", err)
	}
	if err := b.SetOpenCodeProviderEnabled("@scope/pkg", true); err != nil {
		t.Fatalf("enable failed: %v", err)
	}
	if err := b.SetOpenCodeProviderEnabled("@scope/pkg", false); err != nil {
		t.Fatalf("disable failed: %v", err)
	}
	if err := b.UninstallOpenCodeProvider("@scope/pkg"); err != nil {
		t.Fatalf("uninstall failed: %v", err)
	}
	want := []string{
		"POST /v1/opencode-providers",
		"GET /v1/opencode-providers/@scope%2Fpkg",
		"POST /v1/opencode-providers/@scope%2Fpkg/enable",
		"POST /v1/opencode-providers/@scope%2Fpkg/disable",
		"DELETE /v1/opencode-providers/@scope%2Fpkg",
	}
	if strings.Join(seen, ",") != strings.Join(want, ",") {
		t.Fatalf("routes mismatch:\n got: %v\nwant: %v", seen, want)
	}
}

func TestOpenCodeAuthModelsAndAccounts(t *testing.T) {
	var seen []string
	var startReq OpenCodeAuthStartRequest
	var completeReq OpenCodeAuthCompleteRequest
	var cancelReq struct {
		SessionID string `json:"sessionId"`
	}
	var logoutReq struct {
		PlanID string `json:"planId"`
	}

	b := newTestBridge(40*time.Millisecond, func(w http.ResponseWriter, req *http.Request) {
		seen = append(seen, req.Method+" "+req.URL.RequestURI())
		switch req.URL.EscapedPath() {
		case "/v1/opencode-providers/oc-1/auth/start":
			_ = json.NewDecoder(req.Body).Decode(&startReq)
			fmt.Fprint(w, `{"sessionId":"sess-1","providerId":"acme","planId":"acme-pro","url":"https://auth.acme.test/login","instructions":"Complete sign-in in your browser.","method":"auto"}`)
		case "/v1/opencode-providers/oc-1/auth/complete":
			_ = json.NewDecoder(req.Body).Decode(&completeReq)
			// Sleep longer than client.Timeout (40ms) to verify DoWithoutTimeout.
			time.Sleep(120 * time.Millisecond)
			fmt.Fprint(w, `{"providerId":"acme","planId":"acme-pro","credentialRef":"oc-acme-pro","accountId":"acct_9","expiresAt":"2027-02-01T00:00:00Z","eligibleModels":["acme-large"],"planProvisioned":true}`)
		case "/v1/opencode-providers/oc-1/auth/cancel":
			_ = json.NewDecoder(req.Body).Decode(&cancelReq)
			fmt.Fprint(w, `{"cancelled":true}`)
		case "/v1/opencode-providers/oc-1/auth/logout":
			_ = json.NewDecoder(req.Body).Decode(&logoutReq)
			fmt.Fprint(w, `{"loggedOut":true,"planId":"acme-pro"}`)
		case "/v1/opencode-providers/oc-1/models":
			fmt.Fprint(w, `{"providerId":"acme","planId":"acme-pro","models":["acme-large","acme-fast"]}`)
		case "/v1/opencode-providers/accounts":
			fmt.Fprint(w, `{"accounts":[{"planId":"acme-pro","providerId":"acme","credentialRef":"oc-acme-pro","signedIn":true,"accountId":"acct_9","expired":false,"eligibleModels":["acme-large"]}]}`)
		default:
			t.Errorf("unexpected request: %s %s", req.Method, req.URL.RequestURI())
			http.NotFound(w, req)
		}
	})

	startResp, err := b.StartOpenCodeAuth("oc-1", OpenCodeAuthStartRequest{PlanID: "acme-pro", MethodIndex: 0})
	if err != nil {
		t.Fatalf("StartOpenCodeAuth failed: %v", err)
	}
	if startReq.PlanID != "acme-pro" || startResp.SessionID != "sess-1" || startResp.Method != "auto" {
		t.Fatalf("unexpected start response/request: %+v / %+v", startReq, startResp)
	}

	completeResp, err := b.CompleteOpenCodeAuth("oc-1", OpenCodeAuthCompleteRequest{SessionID: "sess-1", PlanID: "acme-pro"})
	if err != nil {
		t.Fatalf("CompleteOpenCodeAuth should not hit default client timeout: %v", err)
	}
	if completeReq.SessionID != "sess-1" || completeResp.CredentialRef != "oc-acme-pro" || !completeResp.PlanProvisioned {
		t.Fatalf("unexpected complete response/request: %+v / %+v", completeReq, completeResp)
	}

	if err := b.CancelOpenCodeAuth("oc-1", "sess-1"); err != nil {
		t.Fatalf("CancelOpenCodeAuth failed: %v", err)
	}
	if cancelReq.SessionID != "sess-1" {
		t.Fatalf("unexpected cancel request: %+v", cancelReq)
	}

	if err := b.LogoutOpenCodeAuth("oc-1", "acme-pro"); err != nil {
		t.Fatalf("LogoutOpenCodeAuth failed: %v", err)
	}
	if logoutReq.PlanID != "acme-pro" {
		t.Fatalf("unexpected logout request: %+v", logoutReq)
	}

	models, err := b.GetOpenCodeModels("oc-1", "acme-pro", true)
	if err != nil {
		t.Fatalf("GetOpenCodeModels failed: %v", err)
	}
	if len(models.Models) != 2 {
		t.Fatalf("unexpected models: %+v", models)
	}
	if seen[len(seen)-1] != "GET /v1/opencode-providers/oc-1/models?plan=acme-pro&refresh=true" {
		t.Fatalf("unexpected models query URL: %s", seen[len(seen)-1])
	}

	accounts, err := b.ListOpenCodeAccounts()
	if err != nil {
		t.Fatalf("ListOpenCodeAccounts failed: %v", err)
	}
	if len(accounts) != 1 || accounts[0].CredentialRef != "oc-acme-pro" {
		t.Fatalf("unexpected accounts: %+v", accounts)
	}
}

func TestOpenCodeCancelAbortsInFlightComplete(t *testing.T) {
	started := make(chan struct{})
	b := newTestBridge(50*time.Millisecond, func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.EscapedPath() {
		case "/v1/opencode-providers/oc-1/auth/complete":
			close(started)
			<-req.Context().Done()
			http.Error(w, "cancelled", http.StatusRequestTimeout)
		case "/v1/opencode-providers/oc-1/auth/cancel":
			fmt.Fprint(w, `{"cancelled":true}`)
		default:
			http.NotFound(w, req)
		}
	})

	done := make(chan error, 1)
	go func() {
		_, err := b.CompleteOpenCodeAuth("oc-1", OpenCodeAuthCompleteRequest{SessionID: "sess-abort"})
		done <- err
	}()
	<-started
	if err := b.CancelOpenCodeAuth("oc-1", "sess-abort"); err != nil {
		t.Fatalf("CancelOpenCodeAuth error: %v", err)
	}
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("expected aborted CompleteOpenCodeAuth to return error")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("in-flight CompleteOpenCodeAuth did not abort after cancel")
	}
}
