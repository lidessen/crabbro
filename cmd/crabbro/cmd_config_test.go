package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lidessen/crabbro/internal/settings"
	"github.com/lidessen/crabbro/internal/shared"
)

func TestCmdConfigOfflineAndOnline(t *testing.T) {
	// 1. Offline mode (unreachable UDS, empty TCP): directly reads/writes config.yaml.
	dir := t.TempDir()
	t.Setenv(shared.EnvHome, dir)
	offlineCfg := &clientConfig{UDS: filepath.Join(dir, "proxy.sock"), Pretty: true}

	var buf bytes.Buffer
	if err := cmdConfigTo(offlineCfg, []string{"path"}, &buf); err != nil {
		t.Fatalf("path: %v", err)
	}
	if strings.TrimSpace(buf.String()) != settings.Path(dir) {
		t.Fatalf("path = %q, want %q", strings.TrimSpace(buf.String()), settings.Path(dir))
	}

	buf.Reset()
	if err := cmdConfigTo(offlineCfg, []string{"set", "gateway.listen_addr", "0.0.0.0:23881"}, &buf); err != nil {
		t.Fatalf("offline set: %v", err)
	}
	if !strings.Contains(buf.String(), "saved to") {
		t.Fatalf("unexpected offline set output: %s", buf.String())
	}

	buf.Reset()
	if err := cmdConfigTo(offlineCfg, []string{"get", "gateway.listen_addr"}, &buf); err != nil {
		t.Fatalf("offline get: %v", err)
	}
	if strings.TrimSpace(buf.String()) != "0.0.0.0:23881" {
		t.Fatalf("offline get = %q, want 0.0.0.0:23881", strings.TrimSpace(buf.String()))
	}

	buf.Reset()
	if err := cmdConfigTo(offlineCfg, []string{"unset", "gateway.listen_addr"}, &buf); err != nil {
		t.Fatalf("offline unset: %v", err)
	}
	buf.Reset()
	if err := cmdConfigTo(offlineCfg, []string{"get", "gateway.listen_addr"}, &buf); err != nil {
		t.Fatalf("offline get after unset: %v", err)
	}
	if strings.TrimSpace(buf.String()) != shared.DefaultGatewayAddr {
		t.Fatalf("after unset = %q, want %q", strings.TrimSpace(buf.String()), shared.DefaultGatewayAddr)
	}

	// 2. Online mode: calls GET/PATCH /v1/settings.
	var patched map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/settings":
			_ = json.NewEncoder(w).Encode(shared.SettingsResponse{
				Path: "/tmp/config.yaml",
				Settings: []shared.SettingEntry{{
					Key:       "mitm.enabled",
					Value:     true,
					Source:    "file",
					ApplyMode: "live",
				}},
			})
		case r.Method == http.MethodPatch && r.URL.Path == "/v1/settings":
			var req shared.SettingsPatchRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			patched = req.Settings
			_ = json.NewEncoder(w).Encode(shared.SettingsPatchResponse{
				Path:    "/tmp/config.yaml",
				Applied: []string{"mitm.enabled"},
				Settings: []shared.SettingEntry{{
					Key:       "mitm.enabled",
					Value:     true,
					Source:    "file",
					ApplyMode: "live",
				}},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	onlineCfg := &clientConfig{TCP: strings.TrimPrefix(srv.URL, "http://"), Token: "t", Pretty: true}
	buf.Reset()
	if err := cmdConfigTo(onlineCfg, []string{"set", "mitm.enabled", "true"}, &buf); err != nil {
		t.Fatalf("online set: %v", err)
	}
	if patched["mitm.enabled"] != true {
		t.Fatalf("expected mitm.enabled=true patch, got %+v", patched)
	}
	if !strings.Contains(buf.String(), "applied and saved") {
		t.Fatalf("unexpected online set output: %s", buf.String())
	}

	// 3. --gateway-policies flag support on document configKind.
	if got := configKind([]string{"--gateway-policies"}); got != "&kind=gateway-policies" {
		t.Fatalf("configKind(--gateway-policies) = %q", got)
	}
}
