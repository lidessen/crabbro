package main

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
)

func TestGatewayClientEnv(t *testing.T) {
	t.Setenv("CRABBRO_GATEWAY_TOKEN", "env-secret-should-not-appear")
	cfg := &clientConfig{UDS: "/nonexistent/crabbro.sock", TCP: "127.0.0.1:1", Pretty: true}
	out := captureStdout(func() {
		if err := cmdGateway(cfg, []string{"client-env", "claude", "--model", "route/test"}); err != nil {
			t.Fatal(err)
		}
	})
	want := "export ANTHROPIC_BASE_URL='http://127.0.0.1:23881'\nexport ANTHROPIC_AUTH_TOKEN=\"$CRABBRO_GATEWAY_TOKEN\"\nexport ANTHROPIC_MODEL='route/test'\n"
	if out != want {
		t.Fatalf("output = %q, want %q", out, want)
	}
	out = captureStdout(func() {
		if err := cmdGateway(cfg, []string{"client-env", "--json", "codex", "--base-url", "https://example.test/v1/", "--model", "plan/model"}); err != nil {
			t.Fatal(err)
		}
	})
	var got map[string]string
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatal(err)
	}
	wantJSON := map[string]string{"OPENAI_BASE_URL": "https://example.test/v1", "OPENAI_API_KEY": "$CRABBRO_GATEWAY_TOKEN", "OPENAI_MODEL": "plan/model"}
	if !reflect.DeepEqual(got, wantJSON) {
		t.Fatalf("output = %#v, want %#v", got, wantJSON)
	}
	if strings.Contains(out, "env-secret-should-not-appear") {
		t.Fatalf("output echoed env secret: %q", out)
	}
	out = captureStdout(func() {
		if err := cmdGateway(cfg, []string{"client-env", "codex", "--base-url", "http://localhost:8081"}); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(out, "OPENAI_BASE_URL='http://localhost:8081/v1'") || !strings.Contains(out, `OPENAI_API_KEY="$CRABBRO_GATEWAY_TOKEN"`) || strings.Contains(out, "OPENAI_MODEL") {
		t.Fatalf("shell output = %q", out)
	}
}

func TestGatewayClientEnvRejectsPlaintextToken(t *testing.T) {
	cfg := &clientConfig{TCP: "127.0.0.1:1"}
	for _, args := range [][]string{
		{"claude", "--token", "plaintext-secret"},
		{"claude", "--token=plaintext-secret"},
		{"--json", "codex", "--token", "plaintext-secret"},
	} {
		out := captureStdout(func() {
			err := cmdGateway(cfg, append([]string{"client-env"}, args...))
			if err == nil {
				t.Fatalf("accepted plaintext token args %v", args)
			}
			if !strings.Contains(err.Error(), "CRABBRO_GATEWAY_TOKEN") {
				t.Fatalf("error = %v, want CRABBRO_GATEWAY_TOKEN hint", err)
			}
			if strings.Contains(err.Error(), "plaintext-secret") {
				t.Fatalf("error echoed secret: %v", err)
			}
		})
		if out != "" {
			t.Fatalf("rejected invocation wrote to stdout: %q", out)
		}
	}
}

func TestGatewayClientEnvInvalid(t *testing.T) {
	for _, args := range [][]string{{}, {"other"}, {"claude", "extra"}, {"codex", "--base-url", "file:///tmp/socket"}} {
		if err := gatewayClientEnv(&clientConfig{}, args); err == nil {
			t.Errorf("accepted %q", args)
		}
	}
}

func TestGatewayDiscovery(t *testing.T) {
	for _, tc := range []struct {
		name, status, legacy, want, errText string
	}{
		{"custom", `{"gatewayEnabled":true,"gatewayAddr":"127.0.0.1:12345"}`, "", "127.0.0.1:12345", ""},
		{"ipv6", `{"gatewayEnabled":true,"gatewayAddr":"[::1]:12345"}`, "", "[::1]:12345", ""},
		{"wildcard", `{"gatewayEnabled":true,"gatewayAddr":"[::]:12345"}`, "", "127.0.0.1:12345", ""},
		{"disabled", `{"gatewayEnabled":false}`, "", "", "disabled"},
		{"zero", `{"gatewayEnabled":true,"gatewayAddr":"127.0.0.1:0"}`, "", "", "invalid"},
		{"legacy", `{}`, `{"enabled":true,"listenAddr":"[::1]:23456"}`, "[::1]:23456", ""},
		{"legacy disabled", `{}`, `{"enabled":false}`, "", "disabled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, err := os.MkdirTemp("", "cb-*")
			if err != nil {
				t.Fatal(err)
			}
			defer os.RemoveAll(dir)
			path := filepath.Join(dir, "s")
			ln, err := net.Listen("unix", path)
			if err != nil {
				t.Fatal(err)
			}
			srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/v1/status" {
					fmt.Fprint(w, tc.status)
				} else if r.URL.Path == "/v1/gateway/status" {
					fmt.Fprint(w, tc.legacy)
				} else {
					http.NotFound(w, r)
				}
			})}
			go srv.Serve(ln)
			defer srv.Close()
			got, err := discoverGatewayAddr(&clientConfig{UDS: path, UDSExplicit: true})
			if tc.errText != "" {
				if err == nil || !strings.Contains(err.Error(), tc.errText) {
					t.Fatalf("error = %v", err)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("got %q, %v; want %q", got, err, tc.want)
			}
		})
	}
}

func TestGatewayDiscoveryExplicitSocketDoesNotFallback(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		fmt.Fprint(w, `{"gatewayEnabled":true,"gatewayAddr":"127.0.0.1:5555"}`)
	}))
	defer srv.Close()
	cfg := &clientConfig{UDS: "/nonexistent/cb.sock", TCP: strings.TrimPrefix(srv.URL, "http://"), UDSExplicit: true}
	if _, err := discoverGatewayAddr(cfg); err == nil || !strings.Contains(err.Error(), "discovery") {
		t.Fatalf("error = %v", err)
	}
	if calls.Load() != 0 {
		t.Fatal("fell back to TCP")
	}
	out := captureStdout(func() {
		if err := gatewayClientEnv(cfg, []string{"claude", "--base-url", "http://example.test"}); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(out, "http://example.test") || calls.Load() != 0 {
		t.Fatalf("explicit base output: %s", out)
	}
}
