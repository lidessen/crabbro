package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lidessen/crabbro/pkg/api"
)

type failingWriter struct{ err error }

func (w failingWriter) Write([]byte) (int, error) { return 0, w.err }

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
		if len(parts) == 1 && r.Method == http.MethodGet {
			for i := range providers {
				if providers[i].ID == parts[0] {
					writeJSON(http.StatusOK, providers[i])
					return
				}
			}
			writeJSON(http.StatusNotFound, map[string]any{"error": map[string]any{"code": "NOT_FOUND", "message": "opencode provider not found"}})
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
	if err := cmdPluginTo(cfg, []string{"list", "--format", "all"}, &out); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(out.Bytes(), &resp); err != nil || len(resp.Items) != 3 || len(resp.Plugins) != 2 {
		t.Fatalf("all list = %s err=%v", out.String(), err)
	}

	out.Reset()
	if err := cmdPluginTo(cfg, []string{"list", "--format", "native"}, &out); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(out.Bytes(), &resp); err != nil || len(resp.Items) != 2 || len(resp.Plugins) != 2 {
		t.Fatalf("native list = %s err=%v", out.String(), err)
	}
	listNativeReqs := m.matching(http.MethodGet, "/v1/plugins")
	if got := listNativeReqs[len(listNativeReqs)-1].Query.Get("interface"); got != "native" {
		t.Fatalf("list --format native HTTP query interface = %q, want %q", got, "native")
	}
	for _, item := range resp.Items {
		if item.Interface != api.PluginInterfaceNative || item.InterfaceLabel != "Crabbro native" {
			t.Fatalf("native list interface = %+v", item)
		}
	}

	out.Reset()
	if err := cmdPluginTo(cfg, []string{"list", "--format", "opencode"}, &out); err != nil {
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
	if strings.Contains(pretty, "Interface:") || strings.Contains(pretty, "Type:") {
		t.Fatalf("pretty list must use Format header instead of Interface/Type:\n%s", pretty)
	}
	for _, want := range []string{
		"Name: Alpha Native",
		"Format: Crabbro native",
		"Format: OpenCode compatible",
		"Source: GitHub (github:org/alpha)",
		"Source: Local path (/opt/crabbro/beta)",
		"Source: npm package (npm:opencode-gemini-app)",
		"Trust: Sandboxed (worker)",
		"Trust: Sandboxed (process)",
		"Trust: Explicitly trusted",
		"Access:",
		"Account: Declared secrets:read permission (scoped via broker)",
		"Account: No account or secret access declared",
		"Account: Crabbro supplies only the bound plan's OAuth credentials",
		"OS user",
		"Requests: Only explicit hook/tool payloads dispatched by Crabbro broker",
		"Requests: Full prompts, tool calls, and model responses",
		"Network: Direct outbound network blocked by plugin broker",
		"Network: manifest declaration only (net:private); broker denies net.fetch",
		"Network: Arbitrary direct outbound network connections",
		"Permissions: secrets:read, net:private",
	} {
		if !strings.Contains(pretty, want) {
			t.Fatalf("pretty list missing %q:\n%s", want, pretty)
		}
	}

	for _, bad := range []string{"", "bogus", "natives", "crabbro-native", "opencode-compatible"} {
		err := cmdPluginTo(cfg, []string{"list", "--format", bad}, &bytes.Buffer{})
		if err == nil || !strings.Contains(err.Error(), "--format") || !strings.Contains(err.Error(), "all, native, or opencode") {
			t.Fatalf("list --format %q error = %v", bad, err)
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
	if !strings.Contains(item.Access.NetworkAccess, "direct outbound network connections") {
		t.Fatalf("opencode inspect access = %+v", item.Access)
	}

	out.Reset()
	if err := cmdPluginTo(cfg, []string{"inspect", "native-alpha", "--pretty"}, &out); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "Interface:") || strings.Contains(out.String(), "Type:") {
		t.Fatalf("pretty inspect must use Format header instead of Interface/Type:\n%s", out.String())
	}
	for _, want := range []string{"Format: Crabbro native", "Source:", "  Kind: github", "Trust:", "Access:", "  Account:", "  Requests:", "  Network:", "  Permissions:"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("pretty inspect missing %q:\n%s", want, out.String())
		}
	}

	err := cmdPluginTo(cfg, []string{"inspect", "shared"}, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "ambiguous") || !strings.Contains(err.Error(), "--format native") || !strings.Contains(err.Error(), "--format opencode") {
		t.Fatalf("ambiguous inspect error = %v", err)
	}
	if err := cmdPluginTo(cfg, []string{"inspect", "--format", "native", "shared"}, &out); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := cmdPluginTo(cfg, []string{"inspect", "--format", "opencode", "shared"}, &out); err != nil {
		t.Fatal(err)
	}
	err = cmdPluginTo(cfg, []string{"inspect", "--format", "opencode", "missing"}, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "for format opencode") {
		t.Fatalf("missing formatted inspect error = %v", err)
	}
}

func TestPluginUnifiedInstallNativeAndOpenCode(t *testing.T) {
	m := newUnifiedPluginMockDaemon(t)
	cfg := m.config()

	// Default --format is native and keeps POST /v1/plugins behavior.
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

	// Missing --trust prints the complete pre-install disclosure to stderr and fails.
	out.Reset()
	var errOut bytes.Buffer
	err := cmdPluginToIO(cfg, []string{"install", "npm:evil-provider", "--format", "opencode"}, &out, &errOut)
	if err == nil || !strings.Contains(err.Error(), "--trust") {
		t.Fatalf("untrusted opencode install error = %v", err)
	}
	if out.Len() != 0 {
		t.Fatalf("untrusted non-pretty install must not write disclosure to stdout: %q", out.String())
	}
	disclosure := errOut.String()
	for _, want := range []string{
		"Access disclosure before installing OpenCode compatible plugin",
		"Accounts/Credentials: Crabbro supplies only the bound plan's OAuth credentials",
		"OS user",
		"Request content: Full prompts, tool calls, and model responses",
		"Network: Arbitrary direct outbound network connections",
	} {
		if !strings.Contains(disclosure, want) {
			t.Fatalf("open install disclosure missing %q:\n%s", want, disclosure)
		}
	}
	if len(m.matching(http.MethodPost, "/v1/opencode-providers")) != 0 {
		t.Fatal("untrusted opencode install reached provider API")
	}

	// With --format opencode, --trust writes disclosure to stderr and pure JSON to stdout.
	out.Reset()
	errOut.Reset()
	if err := cmdPluginToIO(cfg, []string{"install", "--format", "opencode", "--trust", "npm:good-provider"}, &out, &errOut); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(errOut.String(), "Access disclosure before installing") {
		t.Fatalf("expected disclosure on stderr, got: %q", errOut.String())
	}
	var installed api.OpenCodeProviderJSON
	if err := json.Unmarshal(out.Bytes(), &installed); err != nil {
		t.Fatalf("stdout must be pure valid JSON: %v\n%s", err, out.String())
	}
	if installed.ID != "oc-installed" {
		t.Fatalf("installed ID = %q", installed.ID)
	}
	if len(m.installBodies) != 1 || m.installBodies[0].Source != "npm:good-provider" || !m.installBodies[0].Trust || m.installBodies[0].Enable == nil || !*m.installBodies[0].Enable {
		t.Fatalf("opencode install bodies = %+v", m.installBodies)
	}
	if len(m.matching(http.MethodPost, "/v1/plugins")) != 1 {
		t.Fatal("opencode install must not call native POST /v1/plugins")
	}

	// Failing disclosure writer must abort BEFORE calling InstallOpenCodeProvider.
	out.Reset()
	writeErr := errors.New("stderr broken pipe")
	err = cmdPluginToIO(cfg, []string{"install", "--format", "opencode", "--trust", "npm:abort-provider"}, &out, failingWriter{err: writeErr})
	if err == nil || !errors.Is(err, writeErr) {
		t.Fatalf("expected disclosure write error, got %v", err)
	}
	if len(m.installBodies) != 1 {
		t.Fatalf("failing disclosure write must abort before install API call; got %d calls", len(m.installBodies))
	}

	// "--" end-of-options marker is preserved: the source may start with dashes.
	out.Reset()
	errOut.Reset()
	if err := cmdPluginToIO(cfg, []string{"install", "--format", "opencode", "--trust", "--enable=false", "--", "--source-only"}, &out, &errOut); err != nil {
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
	if err := cmdPluginTo(cfg, []string{"disable", "--format", "native", "native-beta", "--pretty"}, &out); err != nil {
		t.Fatal(err)
	}
	if len(m.matching(http.MethodPost, "/v1/plugins/native-beta/disable")) != 1 || !strings.Contains(out.String(), "enabled=false") {
		t.Fatalf("native disable result = %s", out.String())
	}
	out.Reset()
	if err := cmdPluginTo(cfg, []string{"uninstall", "native-beta", "--yes"}, &out); err != nil {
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
	if err := cmdPluginTo(cfg, []string{"disable", "--format", "opencode", "oc-gemini"}, &out); err != nil {
		t.Fatal(err)
	}
	if len(m.matching(http.MethodPost, "/v1/opencode-providers/oc-gemini/disable")) != 1 {
		t.Fatal("opencode disable did not call opencode endpoint")
	}
	out.Reset()
	if err := cmdPluginTo(cfg, []string{"uninstall", "oc-gemini", "--yes", "--pretty"}, &out); err != nil {
		t.Fatal(err)
	}
	if len(m.matching(http.MethodDelete, "/v1/opencode-providers/oc-gemini")) != 1 || !strings.Contains(out.String(), "removed=oc-gemini") {
		t.Fatalf("opencode uninstall output = %s", out.String())
	}

	err := cmdPluginTo(cfg, []string{"enable", "shared"}, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "ambiguous") || !strings.Contains(err.Error(), "--format") {
		t.Fatalf("ambiguous enable error = %v", err)
	}
	if err := cmdPluginTo(cfg, []string{"enable", "--format", "native", "shared"}, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if len(m.matching(http.MethodPost, "/v1/plugins/shared/enable")) != 1 {
		t.Fatal("explicit native shared enable missed native endpoint")
	}
	if err := cmdPluginTo(cfg, []string{"disable", "--format", "opencode", "shared"}, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if len(m.matching(http.MethodPost, "/v1/opencode-providers/shared/disable")) != 1 {
		t.Fatal("explicit opencode shared disable missed opencode endpoint")
	}
	if err := cmdPluginTo(cfg, []string{"uninstall", "--format", "native", "--yes", "native-alpha"}, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if len(m.matching(http.MethodDelete, "/v1/plugins/native-alpha")) != 1 {
		t.Fatal("explicit native uninstall missed native endpoint")
	}
}

func TestPluginUnifiedFormatValidationHelpAndRejectsOldFlags(t *testing.T) {
	m := newUnifiedPluginMockDaemon(t)
	cfg := m.config()

	var topHelp bytes.Buffer
	if err := cmdPluginTo(cfg, []string{"--help"}, &topHelp); err != nil {
		t.Fatalf("plugin --help failed: %v", err)
	}
	for _, stale := range []string{"--type", "--interface", "--native", "--opencode"} {
		if strings.Contains(topHelp.String(), stale) {
			t.Fatalf("plugin --help leaked stale flag %q:\n%s", stale, topHelp.String())
		}
	}
	if !strings.Contains(topHelp.String(), "--format") {
		t.Fatalf("plugin --help missing --format:\n%s", topHelp.String())
	}

	nonListSubcommands := [][]string{
		{"inspect", "native-alpha"},
		{"install", "/opt/plugins/new"},
		{"enable", "native-alpha"},
		{"disable", "native-alpha"},
		{"uninstall", "native-alpha"},
	}
	for _, base := range nonListSubcommands {
		for _, bad := range []string{"", "all", "bogus", "crabbro-native", "opencode-compatible"} {
			args := append([]string{base[0], "--format", bad}, base[1:]...)
			err := cmdPluginTo(cfg, args, &bytes.Buffer{})
			if err == nil || !strings.Contains(err.Error(), "--format") || !strings.Contains(err.Error(), "native or opencode") {
				t.Fatalf("cmd %v error = %v", args, err)
			}
		}
	}

	allSubcommands := [][]string{
		{"list"},
		{"inspect", "native-alpha"},
		{"install", "/opt/plugins/new"},
		{"enable", "native-alpha"},
		{"disable", "native-alpha"},
		{"uninstall", "native-alpha"},
	}
	for _, base := range allSubcommands {
		var helpOut bytes.Buffer
		if err := cmdPluginTo(cfg, []string{base[0], "--help"}, &helpOut); err != nil {
			t.Fatalf("%s --help failed: %v", base[0], err)
		}
		if !strings.Contains(helpOut.String(), "--format") {
			t.Fatalf("%s --help output missing --format = %q", base[0], helpOut.String())
		}
		for _, stale := range []string{"--type", "--interface", "--native", "--opencode"} {
			if strings.Contains(helpOut.String(), stale) {
				t.Fatalf("%s --help output leaked stale flag %q = %q", base[0], stale, helpOut.String())
			}
		}

		for _, oldFlag := range []string{"--type", "--interface", "--native", "--opencode"} {
			for _, oldFlagArgs := range [][]string{
				append([]string{base[0], oldFlag, "native"}, base[1:]...),
				append([]string{base[0], oldFlag + "=opencode"}, base[1:]...),
			} {
				err := cmdPluginTo(cfg, oldFlagArgs, &bytes.Buffer{})
				if err == nil {
					t.Fatalf("old flag cmd %v must be rejected, got nil", oldFlagArgs)
				}
				if !strings.Contains(err.Error(), "not defined") && !strings.Contains(err.Error(), "unknown flag") {
					t.Fatalf("old flag cmd %v must be rejected as an unknown flag, got: %v", oldFlagArgs, err)
				}
			}
		}
	}
}

func TestOpenCodeInstallPrintsAccessDisclosure(t *testing.T) {
	m := newOpenCodeMockDaemon(t)
	cfg := m.config()

	var out, errOut bytes.Buffer
	err := cmdOpenCodeToIO(cfg, []string{"install", "opencode-gemini-app"}, &out, &errOut)
	if err == nil || !strings.Contains(err.Error(), "--trust") {
		t.Fatalf("untrusted install error = %v", err)
	}
	if out.Len() != 0 {
		t.Fatalf("untrusted non-pretty opencode install must not write disclosure to stdout: %q", out.String())
	}
	for _, want := range []string{
		"Access disclosure before installing OpenCode compatible plugin",
		"Accounts/Credentials: Crabbro supplies only the bound plan's OAuth credentials",
		"OS user",
		"Request content: Full prompts, tool calls, and model responses",
		"Network: Arbitrary direct outbound network connections",
	} {
		if !strings.Contains(errOut.String(), want) {
			t.Fatalf("cmd_opencode install disclosure missing %q:\n%s", want, errOut.String())
		}
	}
	if got := len(m.requestsMatching(http.MethodPost, "/v1/opencode-providers")); got != 0 {
		t.Fatalf("untrusted install made %d requests", got)
	}

	// Non-pretty --trust keeps stdout pure valid JSON and disclosure on stderr.
	out.Reset()
	errOut.Reset()
	if err := cmdOpenCodeToIO(cfg, []string{"install", "--trust", "opencode-gemini-app"}, &out, &errOut); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(errOut.String(), "Access disclosure before installing") {
		t.Fatalf("expected disclosure on stderr, got %q", errOut.String())
	}
	var installed api.OpenCodeProviderJSON
	if err := json.Unmarshal(out.Bytes(), &installed); err != nil {
		t.Fatalf("opencode install stdout must be pure valid JSON: %v\n%s", err, out.String())
	}
	if installed.ID != "oc-installed" {
		t.Fatalf("installed ID = %q", installed.ID)
	}

	// Failing stderr writer aborts BEFORE calling POST /v1/opencode-providers.
	before := len(m.requestsMatching(http.MethodPost, "/v1/opencode-providers"))
	writeErr := errors.New("stderr broken pipe")
	err = cmdOpenCodeToIO(cfg, []string{"install", "--trust", "opencode-abort-app"}, &bytes.Buffer{}, failingWriter{err: writeErr})
	if err == nil || !errors.Is(err, writeErr) {
		t.Fatalf("expected disclosure write error, got %v", err)
	}
	if after := len(m.requestsMatching(http.MethodPost, "/v1/opencode-providers")); after != before {
		t.Fatalf("failing disclosure write called install API (%d -> %d)", before, after)
	}

	out.Reset()
	errOut.Reset()
	if err := cmdOpenCodeToIO(cfg, []string{"install", "--trust", "--pretty", "opencode-gemini-app"}, &out, &errOut); err != nil {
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

	// Without --yes in a non-interactive process, first authorization fails
	// closed with exit 2 and never starts OAuth.
	out, err := captureOpenCodeStdout(t, func() error {
		return cmdGateway(m.config(), []string{"auth", "login", "oc-gemini", "--plan", "gemini-plan"})
	})
	ce := asCLIError(err)
	if ce == nil || ce.Code != "confirmation_required" || ce.ExitCode != 2 {
		t.Fatalf("expected confirmation_required exit 2, got err=%v output=%s", err, out)
	}
	if strings.TrimSpace(out) != "" {
		t.Fatalf("fail-closed login must not print stdout prose before the gate error: %q", out)
	}
	if got := len(m.requestsMatching(http.MethodPost, "/v1/opencode-providers/oc-gemini/auth/start")); got != 0 {
		t.Fatalf("StartOpenCodeAuth must not be called without confirmation, got %d", got)
	}

	out, err = captureOpenCodeStdout(t, func() error {
		return cmdGateway(m.config(), []string{"auth", "login", "--yes", "oc-gemini", "--plan", "gemini-plan"})
	})
	if err != nil {
		t.Fatalf("login failed: %v\noutput: %s", err, out)
	}
	for _, want := range []string{
		"Access disclosure before authorizing",
		"gemini-plan",
		"Accounts/Credentials: Crabbro supplies only the bound plan's OAuth credentials",
		"OS user",
		"Request content: Full prompts, tool calls, and model responses",
		"Network: Arbitrary direct outbound network connections",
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
	if !strings.Contains(out, "OpenCode authentication saved.") || !strings.Contains(out, "Authentication saved.") {
		t.Fatalf("auth summary missing rail header/footer:\n%s", out)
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

// interactiveConfirmationPrompt installs an interactive gate and returns a
// scripted TUI prompt plus its rendered output buffer.
func interactiveConfirmationPrompt(t *testing.T, script string) *bytes.Buffer {
	t.Helper()
	isolateInteractiveHooks(t)
	gateStdinTTY = func() bool { return true }
	gateStderrTTY = func() bool { return true }
	gateTTYOpen = func() (*os.File, error) {
		return os.CreateTemp(t.TempDir(), "tty")
	}
	var promptOut bytes.Buffer
	tuiPromptFactory = func(ctx context.Context, _ io.Reader, _ io.Writer) *tuiPrompt {
		return &tuiPrompt{
			ctx: ctx,
			out: &promptOut,
			start: func() (tuiRead, func() error, error) {
				return tuiTestReader(script), func() error { return nil }, nil
			},
		}
	}
	return &promptOut
}

func TestGatewayAuthOpenCodeFirstAuthConfirmation(t *testing.T) {
	isolateOpenCodeGatewayAuth(t)
	gatewayAuthOpenBrowser = func(_ context.Context, _ string) error { return nil }

	t.Run("prompts for new plan even when another plan on same provider is signed in", func(t *testing.T) {
		m := newOpenCodeMockDaemon(t)
		m.update(func(d *openCodeMockDaemon) {
			d.accounts = []api.OpenCodeAccountStatusJSON{{
				PlanID:     "gemini-existing",
				ProviderID: "gemini",
				SignedIn:   true,
			}}
		})
		promptOut := interactiveConfirmationPrompt(t, "n\r")
		var out bytes.Buffer
		handled, err := gatewayAuthOpenCodeLogin(context.Background(), m.config(), "oc-gemini", "", "", false, false, strings.NewReader(""), &out)
		if !handled || err == nil || !strings.Contains(err.Error(), "canceled") || asCLIError(err).Code != "canceled" {
			t.Fatalf("handled=%v err=%v out=%s", handled, err, out.String())
		}
		if !strings.Contains(out.String(), "for plan gemini:") {
			t.Fatalf("expected omitted --plan to resolve to providerID default 'gemini': %s", out.String())
		}
		if !strings.Contains(promptOut.String(), "authorize Gemini App for plan gemini") {
			t.Fatalf("expected shared confirmation prompt for new default plan: %s", promptOut.String())
		}
		if !strings.Contains(promptOut.String(), "[ ") || !strings.Contains(promptOut.String(), "No | Yes ]") {
			t.Fatalf("expected single-line [ No | Yes ] confirmation control: %s", promptOut.String())
		}
		if got := len(m.requestsMatching(http.MethodPost, "/v1/opencode-providers/oc-gemini/auth/start")); got != 0 {
			t.Fatalf("StartOpenCodeAuth must not be called when declined, got %d", got)
		}
	})

	t.Run("declining confirmation exits cleanly without starting auth", func(t *testing.T) {
		m := newOpenCodeMockDaemon(t)
		interactiveConfirmationPrompt(t, "n\r")
		var out bytes.Buffer
		handled, err := gatewayAuthOpenCodeLogin(context.Background(), m.config(), "oc-gemini", "gemini-new", "", false, false, strings.NewReader(""), &out)
		if !handled || err == nil || !strings.Contains(err.Error(), "canceled") || asCLIError(err).Code != "canceled" {
			t.Fatalf("handled=%v err=%v out=%s", handled, err, out.String())
		}
		if got := len(m.requestsMatching(http.MethodPost, "/v1/opencode-providers/oc-gemini/auth/start")); got != 0 {
			t.Fatalf("StartOpenCodeAuth must not be called when declined, got %d", got)
		}
	})

	t.Run("confirming starts auth", func(t *testing.T) {
		m := newOpenCodeMockDaemon(t)
		interactiveConfirmationPrompt(t, "y")
		var out bytes.Buffer
		handled, err := gatewayAuthOpenCodeLogin(context.Background(), m.config(), "oc-gemini", "gemini-new", "", false, false, strings.NewReader(""), &out)
		if !handled || err != nil {
			t.Fatalf("handled=%v err=%v out=%s", handled, err, out.String())
		}
		if got := len(m.requestsMatching(http.MethodPost, "/v1/opencode-providers/oc-gemini/auth/start")); got != 1 {
			t.Fatalf("StartOpenCodeAuth calls = %d, want 1", got)
		}
	})

	t.Run("skips confirmation when exact provider and default plan are already signed in", func(t *testing.T) {
		m := newOpenCodeMockDaemon(t)
		m.update(func(d *openCodeMockDaemon) {
			d.accounts = []api.OpenCodeAccountStatusJSON{{
				PlanID:     "gemini",
				ProviderID: "gemini",
				SignedIn:   true,
			}}
		})
		var out bytes.Buffer
		handled, err := gatewayAuthOpenCodeLogin(context.Background(), m.config(), "oc-gemini", "", "", false, false, strings.NewReader(""), &out)
		if !handled || err != nil {
			t.Fatalf("handled=%v err=%v out=%s", handled, err, out.String())
		}
		if strings.Contains(out.String(), "No | Yes ]") {
			t.Fatalf("must not prompt for already signed-in (providerID, default plan): %s", out.String())
		}
	})

	t.Run("context cancel during confirmation prompt exits promptly without starting auth", func(t *testing.T) {
		m := newOpenCodeMockDaemon(t)
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct {
			handled bool
			err     error
		}, 1)
		var out bytes.Buffer
		isolateInteractiveHooks(t)
		gateStdinTTY = func() bool { return true }
		gateStderrTTY = func() bool { return true }
		gateTTYOpen = func() (*os.File, error) {
			return os.CreateTemp(t.TempDir(), "tty")
		}
		var promptOut bytes.Buffer
		tuiPromptFactory = func(ctx context.Context, _ io.Reader, _ io.Writer) *tuiPrompt {
			return &tuiPrompt{
				ctx: ctx,
				out: &promptOut,
				start: func() (tuiRead, func() error, error) {
					return func(time.Duration) (byte, error) {
						<-ctx.Done()
						return 0, ctx.Err()
					}, func() error { return nil }, nil
				},
			}
		}
		go func() {
			h, e := gatewayAuthOpenCodeLogin(ctx, m.config(), "oc-gemini", "gemini-cancel", "", false, false, strings.NewReader(""), &out)
			done <- struct {
				handled bool
				err     error
			}{handled: h, err: e}
		}()

		time.Sleep(50 * time.Millisecond)
		cancel()

		select {
		case res := <-done:
			if !res.handled || res.err == nil || !strings.Contains(res.err.Error(), "canceled or timed out") || !errors.Is(res.err, context.Canceled) {
				t.Fatalf("unexpected cancel result: handled=%v err=%v", res.handled, res.err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("confirmation prompt did not exit promptly on context cancel")
		}
		if got := len(m.requestsMatching(http.MethodPost, "/v1/opencode-providers/oc-gemini/auth/start")); got != 0 {
			t.Fatalf("StartOpenCodeAuth must not be called after context cancel, got %d", got)
		}
	})
}
