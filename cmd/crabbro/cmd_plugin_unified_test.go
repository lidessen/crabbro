package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/lidessen/crabbro/pkg/api"
)

type unifiedPluginMockRequest struct {
	Method string
	Path   string
	Query  url.Values
	Body   []byte
}

type unifiedPluginMockDaemon struct {
	mu       sync.Mutex
	server   *httptest.Server
	requests []unifiedPluginMockRequest

	native         []api.Plugin
	providers      []api.OpenCodeProviderJSON
	accounts       []api.OpenCodeAccountStatusJSON
	installBodies  []api.OpenCodeInstallRequest
	nativeInstalls []map[string]any
}

func newUnifiedPluginMockDaemon(t *testing.T) *unifiedPluginMockDaemon {
	t.Helper()
	m := &unifiedPluginMockDaemon{
		native: []api.Plugin{
			{
				ID:          "native-alpha",
				Name:        "Alpha Native",
				Version:     "1.2.0",
				Path:        "github:org/alpha",
				API:         "crabbro-plugin/v1",
				Enabled:     true,
				Isolation:   "worker",
				FailureMode: "skip",
				Permissions: []string{"secrets:read", "net:private"},
			},
			{
				ID:        "native-beta",
				Name:      "Beta Native",
				Version:   "0.1.0",
				Path:      "/opt/crabbro/beta",
				Enabled:   false,
				Isolation: "process",
			},
		},
		providers: []api.OpenCodeProviderJSON{{
			ID:          "oc-gemini",
			PackageName: "opencode-gemini-app",
			Version:     "2.0.0",
			Source:      "npm:opencode-gemini-app",
			Trusted:     true,
			Enabled:     true,
			ProviderID:  "gemini",
			DisplayName: "Gemini App",
			BaseURL:     "https://example.invalid/v1",
			AuthMethods: []api.OpenCodeAuthMethodJSON{{Index: 0, Type: "auto", Label: "Browser"}},
			InstalledAt: "2026-01-01T00:00:00Z",
			TrustedAt:   "2026-01-01T00:00:00Z",
		}},
	}
	m.server = httptest.NewServer(http.HandlerFunc(m.handle))
	t.Cleanup(m.server.Close)
	return m
}

func (m *unifiedPluginMockDaemon) config() *clientConfig {
	return &clientConfig{TCP: strings.TrimPrefix(m.server.URL, "http://")}
}

func (m *unifiedPluginMockDaemon) update(fn func(*unifiedPluginMockDaemon)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	fn(m)
}

func (m *unifiedPluginMockDaemon) matching(method, path string) []unifiedPluginMockRequest {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []unifiedPluginMockRequest
	for _, req := range m.requests {
		if req.Method == method && req.Path == path {
			out = append(out, req)
		}
	}
	return out
}

func (m *unifiedPluginMockDaemon) handle(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	m.mu.Lock()
	m.requests = append(m.requests, unifiedPluginMockRequest{
		Method: r.Method, Path: r.URL.Path, Query: r.URL.Query(), Body: body,
	})
	native := append([]api.Plugin(nil), m.native...)
	providers := append([]api.OpenCodeProviderJSON(nil), m.providers...)
	accounts := append([]api.OpenCodeAccountStatusJSON(nil), m.accounts...)
	m.mu.Unlock()

	writeJSON := func(status int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}

	switch {
	case r.URL.Path == "/v1/plugins":
		switch r.Method {
		case http.MethodGet:
			filter, err := api.NormalizeInterfaceFilter(r.URL.Query().Get("interface"))
			if err != nil {
				writeJSON(http.StatusBadRequest, map[string]any{"error": map[string]any{"code": "BAD_REQUEST", "message": err.Error()}})
				return
			}
			resp := api.UnifiedPluginsResponse{
				Plugins:           []api.Plugin{},
				Items:             []api.UnifiedPluginJSON{},
				InterfaceFilter:   filter,
				NativeAvailable:   true,
				OpenCodeAvailable: true,
				OpenCodeStatus:    "available",
			}
			if filter != api.PluginInterfaceOpenCode {
				for _, p := range native {
					resp.Plugins = append(resp.Plugins, p)
					resp.Items = append(resp.Items, api.BuildNativeUnifiedPlugin(p))
				}
			}
			if filter != api.PluginInterfaceNative {
				for _, p := range providers {
					resp.Items = append(resp.Items, api.BuildOpenCodeUnifiedPlugin(p))
				}
			}
			writeJSON(http.StatusOK, resp)
		case http.MethodPost:
			var req map[string]any
			_ = json.Unmarshal(body, &req)
			m.mu.Lock()
			m.nativeInstalls = append(m.nativeInstalls, req)
			m.mu.Unlock()
			path, _ := req["path"].(string)
			enabled, _ := req["enable"].(bool)
			rec := api.Plugin{ID: "installed-native", Name: "Installed Native", Path: path, Enabled: enabled}
			m.mu.Lock()
			m.native = append(m.native, rec)
			m.mu.Unlock()
			writeJSON(http.StatusOK, rec)
		default:
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		}
	case strings.HasPrefix(r.URL.Path, "/v1/plugins/"):
		rest := strings.TrimPrefix(r.URL.Path, "/v1/plugins/")
		parts := strings.Split(rest, "/")
		if len(parts) == 2 && (parts[1] == "enable" || parts[1] == "disable") && r.Method == http.MethodPost {
			writeJSON(http.StatusOK, map[string]any{"id": parts[0], "enabled": parts[1] == "enable"})
			return
		}
		if len(parts) == 1 && r.Method == http.MethodDelete {
			writeJSON(http.StatusOK, map[string]any{"removed": parts[0]})
			return
		}
		http.NotFound(w, r)
	case r.URL.Path == "/v1/opencode-providers":
		switch r.Method {
		case http.MethodGet:
			writeJSON(http.StatusOK, api.OpenCodeProviderListResponse{Providers: providers})
		case http.MethodPost:
			var req api.OpenCodeInstallRequest
			_ = json.Unmarshal(body, &req)
			if !req.Trust {
				writeJSON(http.StatusBadRequest, map[string]any{"error": map[string]any{"code": "BAD_REQUEST", "message": "trust required"}})
				return
			}
			m.mu.Lock()
			m.installBodies = append(m.installBodies, req)
			m.mu.Unlock()
			enabled := req.Enable == nil || *req.Enable
			writeJSON(http.StatusOK, api.OpenCodeProviderJSON{
				ID: "oc-installed", PackageName: req.Source, Source: req.Source,
				Trusted: true, Enabled: enabled, ProviderID: "installed", DisplayName: "Installed Provider",
			})
		default:
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		}
	case r.URL.Path == "/v1/opencode-providers/accounts":
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		writeJSON(http.StatusOK, api.OpenCodeAccountListResponse{Accounts: accounts})
	case strings.HasPrefix(r.URL.Path, "/v1/opencode-providers/"):
		rest := strings.TrimPrefix(r.URL.Path, "/v1/opencode-providers/")
		parts := strings.Split(rest, "/")
		if len(parts) == 2 && (parts[1] == "enable" || parts[1] == "disable") && r.Method == http.MethodPost {
			writeJSON(http.StatusOK, map[string]any{"id": parts[0], "enabled": parts[1] == "enable"})
			return
		}
		if len(parts) == 1 && r.Method == http.MethodDelete {
			writeJSON(http.StatusOK, map[string]any{"removed": parts[0]})
			return
		}
		if len(parts) == 2 && parts[1] == "auth" {
			http.NotFound(w, r)
			return
		}
		http.NotFound(w, r)
	default:
		http.NotFound(w, r)
	}
}

func TestPluginUnifiedListAndPretty(t *testing.T) {
	m := newUnifiedPluginMockDaemon(t)
	cfg := m.config()

	var out bytes.Buffer
	if err := cmdPluginTo(cfg, []string{"list"}, &out); err != nil {
		t.Fatal(err)
	}
	var resp api.UnifiedPluginsResponse
	if err := json.Unmarshal(out.Bytes(), &resp); err != nil {
		t.Fatalf("invalid list JSON: %v\n%s", err, out.String())
	}
	if len(resp.Plugins) != 2 || len(resp.Items) != 3 {
		t.Fatalf("plugins/items = %d/%d", len(resp.Plugins), len(resp.Items))
	}
	if !resp.NativeAvailable || !resp.OpenCodeAvailable || resp.OpenCodeStatus != "available" {
		t.Fatalf("availability = %+v", resp)
	}
	if resp.Items[0].Name != "Alpha Native" || resp.Items[1].Name != "Beta Native" || resp.Items[2].Name != "Gemini App" {
		t.Fatalf("item order = %q, %q, %q", resp.Items[0].Name, resp.Items[1].Name, resp.Items[2].Name)
	}

	out.Reset()
	if err := cmdPluginTo(cfg, []string{"list", "--interface", "native"}, &out); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(out.Bytes(), &resp); err != nil || len(resp.Items) != 2 || len(resp.Plugins) != 2 {
		t.Fatalf("native list = %s err=%v", out.String(), err)
	}
	for _, item := range resp.Items {
		if item.Interface != api.PluginInterfaceNative || item.InterfaceLabel != "Crabbro native" {
			t.Fatalf("native list interface = %+v", item)
		}
	}

	out.Reset()
	if err := cmdPluginTo(cfg, []string{"list", "--interface", "opencode"}, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `"plugins":[]`) {
		t.Fatalf("opencode list must keep empty plugins array: %s", out.String())
	}
	if err := json.Unmarshal(out.Bytes(), &resp); err != nil || len(resp.Items) != 1 || len(resp.Plugins) != 0 {
		t.Fatalf("opencode list = %s err=%v", out.String(), err)
	}
	if resp.Items[0].Interface != api.PluginInterfaceOpenCode || resp.Items[0].InterfaceLabel != "OpenCode compatible" {
		t.Fatalf("opencode list interface = %+v", resp.Items[0])
	}

	out.Reset()
	if err := cmdPluginTo(cfg, []string{"list", "--pretty"}, &out); err != nil {
		t.Fatal(err)
	}
	pretty := out.String()
	for _, want := range []string{
		"Name: Alpha Native",
		"Interface: Crabbro native",
		"Interface: OpenCode compatible",
		"Source: GitHub (github:org/alpha)",
		"Source: Local path (/opt/crabbro/beta)",
		"Source: npm package (npm:opencode-gemini-app)",
		"Trust: Sandboxed (worker)",
		"Trust: Sandboxed (process)",
		"Trust: Explicitly trusted",
		"Access:",
		"Account: Declared secrets:read permission (scoped via broker)",
		"Account: No account or secret access declared",
		"Account: Bound plan OAuth credentials in Crabbro secret store",
		"Requests: Only explicit hook/tool payloads dispatched by Crabbro broker",
		"Requests: Full prompts, tool calls, and responses",
		"Network: No direct outbound network access (blocked by sandbox)",
		"Network: Direct outbound network access",
		"Permissions: secrets:read, net:private",
	} {
		if !strings.Contains(pretty, want) {
			t.Fatalf("pretty list missing %q:\n%s", want, pretty)
		}
	}

	for _, bad := range []string{"bogus", "natives"} {
		if err := cmdPluginTo(cfg, []string{"list", "--interface", bad}, &bytes.Buffer{}); err == nil {
			t.Fatalf("accepted invalid interface %q", bad)
		}
	}
}

func TestPluginUnifiedInspectAndAmbiguity(t *testing.T) {
	m := newUnifiedPluginMockDaemon(t)
	m.update(func(d *unifiedPluginMockDaemon) {
		d.native = append(d.native, api.Plugin{ID: "shared", Name: "Shared Native", Path: "/opt/shared", Enabled: true})
		d.providers = append(d.providers, api.OpenCodeProviderJSON{
			ID: "shared", PackageName: "shared-opencode", DisplayName: "Shared OpenCode",
			Source: "npm:shared-opencode", Trusted: true, Enabled: true,
		})
	})
	cfg := m.config()

	var out bytes.Buffer
	if err := cmdPluginTo(cfg, []string{"inspect", "native-alpha"}, &out); err != nil {
		t.Fatal(err)
	}
	var item api.UnifiedPluginJSON
	if err := json.Unmarshal(out.Bytes(), &item); err != nil {
		t.Fatalf("inspect JSON: %v\n%s", err, out.String())
	}
	if item.Key != "native:native-alpha" || item.InterfaceLabel != "Crabbro native" || item.Source.Kind != "github" {
		t.Fatalf("native inspect = %+v", item)
	}
	if !strings.Contains(item.Access.AccountAccess, "secrets:read") {
		t.Fatalf("native inspect access = %+v", item.Access)
	}

	out.Reset()
	if err := cmdPluginTo(cfg, []string{"inspect", "opencode:oc-gemini"}, &out); err != nil {
		t.Fatal(err)
	}
	item = api.UnifiedPluginJSON{}
	if err := json.Unmarshal(out.Bytes(), &item); err != nil {
		t.Fatalf("inspect opencode JSON: %v\n%s", err, out.String())
	}
	if item.Key != "opencode:oc-gemini" || item.InterfaceLabel != "OpenCode compatible" {
		t.Fatalf("opencode inspect = %+v", item)
	}
	if !strings.Contains(item.Access.NetworkAccess, "Direct outbound network access") {
		t.Fatalf("opencode inspect access = %+v", item.Access)
	}

	out.Reset()
	if err := cmdPluginTo(cfg, []string{"inspect", "native-alpha", "--pretty"}, &out); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Interface: Crabbro native", "Source:", "  Kind: github", "Trust:", "Access:", "  Account:", "  Requests:", "  Network:", "  Permissions:"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("pretty inspect missing %q:\n%s", want, out.String())
		}
	}

	err := cmdPluginTo(cfg, []string{"inspect", "shared"}, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "ambiguous") || !strings.Contains(err.Error(), "--interface native") {
		t.Fatalf("ambiguous inspect error = %v", err)
	}
	if err := cmdPluginTo(cfg, []string{"inspect", "--interface", "native", "shared"}, &out); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := cmdPluginTo(cfg, []string{"inspect", "--interface", "opencode", "shared"}, &out); err != nil {
		t.Fatal(err)
	}
}

func TestPluginUnifiedInstallNativeAndOpenCode(t *testing.T) {
	m := newUnifiedPluginMockDaemon(t)
	cfg := m.config()

	// Default --interface is native and keeps POST /v1/plugins behavior.
	var out bytes.Buffer
	if err := cmdPluginTo(cfg, []string{"install", "/opt/plugins/new", "--enable=false"}, &out); err != nil {
		t.Fatal(err)
	}
	if len(m.matching(http.MethodPost, "/v1/plugins")) != 1 {
		t.Fatal("native install did not call POST /v1/plugins")
	}
	if len(m.nativeInstalls) != 1 || m.nativeInstalls[0]["path"] != "/opt/plugins/new" || m.nativeInstalls[0]["enable"] != false {
		t.Fatalf("native install body = %+v", m.nativeInstalls)
	}

	// Missing --trust prints the complete pre-install disclosure and fails.
	out.Reset()
	err := cmdPluginTo(cfg, []string{"install", "npm:evil-provider", "--interface", "opencode"}, &out)
	if err == nil || !strings.Contains(err.Error(), "--trust") {
		t.Fatalf("untrusted opencode install error = %v", err)
	}
	disclosure := out.String()
	for _, want := range []string{
		"Access disclosure before installing OpenCode compatible plugin",
		"Accounts/Credentials: Bound plan OAuth credentials in Crabbro secret store",
		"Request content: Full prompts, tool calls, and responses",
		"Network: Direct outbound network access",
	} {
		if !strings.Contains(disclosure, want) {
			t.Fatalf("open install disclosure missing %q:\n%s", want, disclosure)
		}
	}
	if len(m.matching(http.MethodPost, "/v1/opencode-providers")) != 0 {
		t.Fatal("untrusted opencode install reached provider API")
	}

	// With --interface opencode, --trust delegates to InstallOpenCodeProvider.
	out.Reset()
	if err := cmdPluginTo(cfg, []string{"install", "--interface", "opencode", "--trust", "npm:good-provider"}, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Access disclosure before installing") || !strings.Contains(out.String(), `"id":"oc-installed"`) {
		t.Fatalf("trusted opencode install output = %s", out.String())
	}
	if len(m.installBodies) != 1 || m.installBodies[0].Source != "npm:good-provider" || !m.installBodies[0].Trust || m.installBodies[0].Enable == nil || !*m.installBodies[0].Enable {
		t.Fatalf("opencode install bodies = %+v", m.installBodies)
	}
	if len(m.matching(http.MethodPost, "/v1/plugins")) != 1 {
		t.Fatal("opencode install must not call native POST /v1/plugins")
	}

	// "--" end-of-options marker is preserved: the source may start with dashes.
	out.Reset()
	if err := cmdPluginTo(cfg, []string{"install", "--interface", "opencode", "--trust", "--enable=false", "--", "--source-only"}, &out); err != nil {
		t.Fatal(err)
	}
	if len(m.installBodies) != 2 || m.installBodies[1].Source != "--source-only" || m.installBodies[1].Enable == nil || *m.installBodies[1].Enable {
		t.Fatalf("terminator install bodies = %+v", m.installBodies)
	}
}

func TestPluginUnifiedEnableDisableUninstallAcrossInterfaces(t *testing.T) {
	m := newUnifiedPluginMockDaemon(t)
	m.update(func(d *unifiedPluginMockDaemon) {
		d.native = append(d.native, api.Plugin{ID: "shared", Name: "Shared Native", Path: "/opt/shared", Enabled: true})
		d.providers = append(d.providers, api.OpenCodeProviderJSON{
			ID: "shared", PackageName: "shared-opencode", DisplayName: "Shared OpenCode",
			Source: "npm:shared-opencode", Trusted: true, Enabled: true,
		})
	})
	cfg := m.config()

	var out bytes.Buffer
	if err := cmdPluginTo(cfg, []string{"enable", "native-alpha"}, &out); err != nil {
		t.Fatal(err)
	}
	if len(m.matching(http.MethodPost, "/v1/plugins/native-alpha/enable")) != 1 {
		t.Fatal("native enable did not call native endpoint")
	}
	out.Reset()
	if err := cmdPluginTo(cfg, []string{"disable", "--interface", "native", "native-beta", "--pretty"}, &out); err != nil {
		t.Fatal(err)
	}
	if len(m.matching(http.MethodPost, "/v1/plugins/native-beta/disable")) != 1 || !strings.Contains(out.String(), "enabled=false") {
		t.Fatalf("native disable result = %s", out.String())
	}
	out.Reset()
	if err := cmdPluginTo(cfg, []string{"uninstall", "native-beta"}, &out); err != nil {
		t.Fatal(err)
	}
	if len(m.matching(http.MethodDelete, "/v1/plugins/native-beta")) != 1 {
		t.Fatal("native uninstall did not call DELETE /v1/plugins/{id}")
	}

	// OpenCode mutations auto-resolve through the unified list and use their own API.
	out.Reset()
	if err := cmdPluginTo(cfg, []string{"enable", "oc-gemini"}, &out); err != nil {
		t.Fatal(err)
	}
	if len(m.matching(http.MethodPost, "/v1/opencode-providers/oc-gemini/enable")) != 1 {
		t.Fatal("opencode enable did not call opencode endpoint")
	}
	out.Reset()
	if err := cmdPluginTo(cfg, []string{"disable", "--interface", "opencode", "oc-gemini"}, &out); err != nil {
		t.Fatal(err)
	}
	if len(m.matching(http.MethodPost, "/v1/opencode-providers/oc-gemini/disable")) != 1 {
		t.Fatal("opencode disable did not call opencode endpoint")
	}
	out.Reset()
	if err := cmdPluginTo(cfg, []string{"uninstall", "oc-gemini", "--pretty"}, &out); err != nil {
		t.Fatal(err)
	}
	if len(m.matching(http.MethodDelete, "/v1/opencode-providers/oc-gemini")) != 1 || !strings.Contains(out.String(), "removed=oc-gemini") {
		t.Fatalf("opencode uninstall output = %s", out.String())
	}

	err := cmdPluginTo(cfg, []string{"enable", "shared"}, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "ambiguous") || !strings.Contains(err.Error(), "--interface") {
		t.Fatalf("ambiguous enable error = %v", err)
	}
	if err := cmdPluginTo(cfg, []string{"enable", "--interface", "native", "shared"}, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if len(m.matching(http.MethodPost, "/v1/plugins/shared/enable")) != 1 {
		t.Fatal("explicit native shared enable missed native endpoint")
	}
	if err := cmdPluginTo(cfg, []string{"disable", "--interface", "opencode", "shared"}, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if len(m.matching(http.MethodPost, "/v1/opencode-providers/shared/disable")) != 1 {
		t.Fatal("explicit opencode shared disable missed opencode endpoint")
	}
}

func TestOpenCodeInstallPrintsAccessDisclosure(t *testing.T) {
	m := newOpenCodeMockDaemon(t)
	cfg := m.config()

	var out bytes.Buffer
	err := cmdOpenCodeTo(cfg, []string{"install", "opencode-gemini-app"}, &out)
	if err == nil || !strings.Contains(err.Error(), "--trust") {
		t.Fatalf("untrusted install error = %v", err)
	}
	for _, want := range []string{
		"Access disclosure before installing OpenCode compatible plugin",
		"Accounts/Credentials: Bound plan OAuth credentials",
		"Request content: Full prompts, tool calls, and responses",
		"Network: Direct outbound network access",
	} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("cmd_opencode install disclosure missing %q:\n%s", want, out.String())
		}
	}
	if got := len(m.requestsMatching(http.MethodPost, "/v1/opencode-providers")); got != 0 {
		t.Fatalf("untrusted install made %d requests", got)
	}

	out.Reset()
	if err := cmdOpenCodeTo(cfg, []string{"install", "--trust", "--pretty", "opencode-gemini-app"}, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Access disclosure before installing") || !strings.Contains(out.String(), "id=oc-installed") {
		t.Fatalf("trusted pretty install output = %s", out.String())
	}
}

func TestGatewayAuthOpenCodeLoginPrintsPreAuthorizationDisclosure(t *testing.T) {
	isolateOpenCodeGatewayAuth(t)
	m := newOpenCodeMockDaemon(t)
	gatewayAuthOpenBrowser = func(_ context.Context, _ string) error { return nil }

	out, err := captureOpenCodeStdout(t, func() error {
		return cmdGateway(m.config(), []string{"auth", "login", "oc-gemini", "--plan", "gemini-plan"})
	})
	if err != nil {
		t.Fatalf("login failed: %v\noutput: %s", err, out)
	}
	for _, want := range []string{
		"Access disclosure before authorizing",
		"gemini-plan",
		"Accounts/Credentials: Bound plan OAuth credentials in Crabbro secret store",
		"Request content: Full prompts, tool calls, and responses",
		"Network: Direct outbound network access",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("login output missing %q:\n%s", want, out)
		}
	}
	disclosureIdx := strings.Index(out, "Access disclosure before authorizing")
	urlIdx := strings.Index(out, "https://auth.example.invalid/authorize?provider=gemini")
	if disclosureIdx < 0 || urlIdx < 0 || disclosureIdx > urlIdx {
		t.Fatalf("disclosure must precede OAuth URL (disclosure=%d url=%d):\n%s", disclosureIdx, urlIdx, out)
	}
	if strings.Contains(out, "[y/N]") {
		t.Fatalf("non-TTY login must not prompt for confirmation:\n%s", out)
	}
	if len(m.requestsMatching(http.MethodGet, "/v1/opencode-providers/accounts")) == 0 {
		t.Fatal("login did not check existing accounts for first authorization")
	}

	// --yes is accepted both before and after positional arguments.
	out, err = captureOpenCodeStdout(t, func() error {
		return cmdGateway(m.config(), []string{"auth", "login", "--yes", "oc-gemini", "--plan", "gemini-plan"})
	})
	if err != nil {
		t.Fatalf("--yes before target failed: %v\n%s", err, out)
	}
	out, err = captureOpenCodeStdout(t, func() error {
		return cmdGateway(m.config(), []string{"auth", "login", "oc-gemini", "--plan", "gemini-plan", "--yes"})
	})
	if err != nil {
		t.Fatalf("--yes after target failed: %v\n%s", err, out)
	}
}
