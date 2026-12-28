package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lidessen/crabbro/internal/plugin"
	"github.com/lidessen/crabbro/internal/secret"
	wire "github.com/lidessen/crabbro/pkg/api"
)

func newUnifiedTestServer(t *testing.T, withNative, withOpenCode bool, native []wire.Plugin, providers []wire.OpenCodeProviderJSON) *Server {
	t.Helper()
	s := testMITMServer(t)
	if withNative {
		dir := t.TempDir()
		state := map[string]any{"packages": native}
		raw, err := json.Marshal(state)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "installed.json"), raw, 0o600); err != nil {
			t.Fatal(err)
		}
		mgr, err := plugin.NewManager(dir, secret.New(filepath.Join(dir, "secrets")))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(mgr.Close)
		s.Plugins = mgr
	}
	if withOpenCode {
		s.OpenCode = &fakeOpenCodeService{providers: providers}
	}
	return s
}

func unifiedRequest(t *testing.T, s *Server, method, target string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var reader *strings.Reader
	if body == nil {
		reader = strings.NewReader("")
	} else {
		payload, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reader = strings.NewReader(string(payload))
	}
	req := httptest.NewRequest(method, target, reader)
	w := httptest.NewRecorder()
	s.ServeHTTP(w, req)
	return w
}

func unifiedTestNative() []wire.Plugin {
	return []wire.Plugin{
		{
			ID:          "native-alpha",
			Name:        "Alpha Native",
			Version:     "1.0.0",
			Path:        "/opt/crabbro/plugins/alpha",
			Enabled:     true,
			Isolation:   "worker",
			FailureMode: "skip",
			Permissions: []string{"secrets:read", "net:private"},
		},
		{
			ID:      "native-beta",
			Name:    "Beta Native",
			Version: "0.2.0",
			Path:    "github:org/beta",
			Enabled: false,
		},
	}
}

func unifiedTestProviders() []wire.OpenCodeProviderJSON {
	return []wire.OpenCodeProviderJSON{
		{
			ID:          "oc-gemini",
			PackageName: "opencode-gemini-app",
			Version:     "2.0.0",
			Source:      "npm:opencode-gemini-app",
			Trusted:     true,
			Enabled:     true,
			ProviderID:  "gemini",
			DisplayName: "Gemini App",
			TrustedAt:   "2026-01-01T00:00:00Z",
		},
	}
}

func TestPluginsHTTPUnifiedListAndFilters(t *testing.T) {
	s := newUnifiedTestServer(t, true, true, unifiedTestNative(), unifiedTestProviders())

	w := unifiedRequest(t, s, http.MethodGet, "/v1/plugins", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /v1/plugins = %d: %s", w.Code, w.Body.String())
	}
	var resp wire.UnifiedPluginsResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if !resp.NativeAvailable || !resp.OpenCodeAvailable || resp.OpenCodeStatus != "available" {
		t.Fatalf("availability = %+v", resp)
	}
	if resp.InterfaceFilter != "" {
		t.Fatalf("interface filter = %q", resp.InterfaceFilter)
	}
	if len(resp.Plugins) != 2 || resp.Plugins[0].ID != "native-alpha" {
		t.Fatalf("backward-compatible plugins = %+v", resp.Plugins)
	}
	if len(resp.Items) != 3 {
		t.Fatalf("items = %+v", resp.Items)
	}
	wantOrder := []string{"Alpha Native", "Beta Native", "Gemini App"}
	for i, want := range wantOrder {
		if resp.Items[i].Name != want {
			t.Fatalf("items[%d].Name = %q, want %q", i, resp.Items[i].Name, want)
		}
	}
	if resp.Items[0].Interface != wire.PluginInterfaceNative || resp.Items[0].InterfaceLabel != wire.PluginInterfaceLabelNative {
		t.Fatalf("native interface = %+v", resp.Items[0])
	}
	if resp.Items[2].Interface != wire.PluginInterfaceOpenCode || resp.Items[2].InterfaceLabel != wire.PluginInterfaceLabelOpenCode {
		t.Fatalf("opencode interface = %+v", resp.Items[2])
	}
	if !strings.Contains(resp.Items[0].Access.AccountAccess, "secrets:read") {
		t.Fatalf("native access = %+v", resp.Items[0].Access)
	}
	if !strings.Contains(resp.Items[1].Access.AccountAccess, "No account") {
		t.Fatalf("native without permissions inferred access: %+v", resp.Items[1].Access)
	}
	if !strings.Contains(resp.Items[2].Access.AccountAccess, "bound plan's OAuth credentials") || !strings.Contains(resp.Items[2].Access.AccountAccess, "OS user") {
		t.Fatalf("opencode access = %+v", resp.Items[2].Access)
	}

	for _, tc := range []struct {
		query    string
		filter   string
		plugins  int
		items    int
		onlyIfc  string
		emptyRaw string
	}{
		{query: "?interface=all", filter: "", plugins: 2, items: 3},
		{query: "?interface=native", filter: "native", plugins: 2, items: 2, onlyIfc: "native"},
		{query: "?interface=opencode", filter: "opencode", plugins: 0, items: 1, onlyIfc: "opencode"},
	} {
		w := unifiedRequest(t, s, http.MethodGet, "/v1/plugins"+tc.query, nil)
		if w.Code != http.StatusOK {
			t.Fatalf("%s = %d: %s", tc.query, w.Code, w.Body.String())
		}
		var got wire.UnifiedPluginsResponse
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if got.InterfaceFilter != tc.filter {
			t.Fatalf("%s interfaceFilter = %q", tc.query, got.InterfaceFilter)
		}
		if len(got.Plugins) != tc.plugins || got.Plugins == nil {
			t.Fatalf("%s plugins = %#v", tc.query, got.Plugins)
		}
		if len(got.Items) != tc.items || got.Items == nil {
			t.Fatalf("%s items = %#v", tc.query, got.Items)
		}
		for _, item := range got.Items {
			if tc.onlyIfc != "" && item.Interface != tc.onlyIfc {
				t.Fatalf("%s returned interface %q", tc.query, item.Interface)
			}
		}
		if tc.query == "?interface=opencode" && !strings.Contains(w.Body.String(), `"plugins":[]`) {
			t.Fatalf("opencode filter must encode plugins as []: %s", w.Body.String())
		}
	}

	w = unifiedRequest(t, s, http.MethodGet, "/v1/plugins?interface=bogus", nil)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("invalid interface = %d: %s", w.Code, w.Body.String())
	}
}

func TestPluginsHTTPDeterministicSortTieBreaksByKey(t *testing.T) {
	s := newUnifiedTestServer(t, true, true,
		[]wire.Plugin{
			{ID: "z", Name: "Same", Path: "/plugins/z"},
			{ID: "a", Name: "Same", Path: "/plugins/a"},
		},
		[]wire.OpenCodeProviderJSON{{ID: "m", DisplayName: "Same", PackageName: "same", Enabled: true}},
	)
	w := unifiedRequest(t, s, http.MethodGet, "/v1/plugins", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET = %d: %s", w.Code, w.Body.String())
	}
	var resp wire.UnifiedPluginsResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	got := make([]string, 0, len(resp.Items))
	for _, item := range resp.Items {
		got = append(got, item.Key)
	}
	want := []string{"native:a", "native:z", "opencode:m"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("sorted keys = %v, want %v", got, want)
	}
}

func TestPluginsHTTPOpenCodeUnavailableFallback(t *testing.T) {
	s := newUnifiedTestServer(t, true, false, unifiedTestNative(), nil)

	w := unifiedRequest(t, s, http.MethodGet, "/v1/plugins", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET = %d: %s", w.Code, w.Body.String())
	}
	var resp wire.UnifiedPluginsResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if !resp.NativeAvailable || resp.OpenCodeAvailable || resp.OpenCodeStatus != "unavailable" {
		t.Fatalf("availability = %+v", resp)
	}
	if len(resp.Plugins) != 2 || len(resp.Items) != 2 {
		t.Fatalf("plugins/items = %d/%d", len(resp.Plugins), len(resp.Items))
	}

	w = unifiedRequest(t, s, http.MethodGet, "/v1/plugins?interface=opencode", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("opencode filter = %d: %s", w.Code, w.Body.String())
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Plugins) != 0 || len(resp.Items) != 0 || resp.Plugins == nil || resp.Items == nil {
		t.Fatalf("opencode unavailable filter = %+v", resp)
	}
}

func TestPluginsHTTPNativeUnavailableServesOpenCode(t *testing.T) {
	s := newUnifiedTestServer(t, false, true, nil, unifiedTestProviders())

	w := unifiedRequest(t, s, http.MethodGet, "/v1/plugins", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET = %d: %s", w.Code, w.Body.String())
	}
	var resp wire.UnifiedPluginsResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.NativeAvailable || !resp.OpenCodeAvailable || resp.OpenCodeStatus != "available" {
		t.Fatalf("availability = %+v", resp)
	}
	if resp.Plugins == nil || len(resp.Plugins) != 0 {
		t.Fatalf("plugins = %#v", resp.Plugins)
	}
	if len(resp.Items) != 1 || resp.Items[0].Key != "opencode:oc-gemini" {
		t.Fatalf("items = %+v", resp.Items)
	}

	w = unifiedRequest(t, s, http.MethodGet, "/v1/plugins?interface=native", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("native filter = %d: %s", w.Code, w.Body.String())
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Items) != 0 || resp.Items == nil {
		t.Fatalf("native unavailable filter items = %#v", resp.Items)
	}

	// POST stays backward-compatible: without a native plugin manager it is rejected.
	w = unifiedRequest(t, s, http.MethodPost, "/v1/plugins", map[string]any{"path": "/tmp/x", "enable": true})
	if w.Code != http.StatusBadRequest {
		t.Fatalf("POST without native manager = %d: %s", w.Code, w.Body.String())
	}
}

func TestPluginsHTTPBothUnavailableKeepsLegacyError(t *testing.T) {
	s := testMITMServer(t)
	w := unifiedRequest(t, s, http.MethodGet, "/v1/plugins", nil)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("GET with no plugin services = %d: %s", w.Code, w.Body.String())
	}
}
