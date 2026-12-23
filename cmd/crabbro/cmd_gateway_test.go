package main

import (
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"syscall"
	"testing"
)

func TestGatewayStartStop(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if errors.Is(err, syscall.EPERM) {
		t.Skipf("local TCP listener unavailable: %v", err)
	}
	if err != nil {
		t.Fatal(err)
	}
	listener.Close()

	for _, tc := range []struct {
		name, path, body string
		args             []string
		pretty           bool
	}{
		{"start default", "/v1/gateway/start", `{"listenAddr":""}`, []string{"start"}, false},
		{"start address", "/v1/gateway/start", `{"listenAddr":"127.0.0.1:29999"}`, []string{"start", "--addr", "127.0.0.1:29999", "--pretty"}, true},
		{"start trusted proxies", "/v1/gateway/start", `{"listenAddr":"127.0.0.1:0","trustedProxies":["127.0.0.1","10.0.0.0/8"]}`, []string{"start", "--addr", "127.0.0.1:0", "--trusted-proxies", "127.0.0.1, 10.0.0.0/8"}, false},
		{"stop", "/v1/gateway/stop", "", []string{"stop"}, false},
		{"stop pretty", "/v1/gateway/stop", "", []string{"stop", "--pretty"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != tc.path {
					t.Errorf("request = %s %s, want POST %s", r.Method, r.URL.Path, tc.path)
				}
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
				}
				if string(body) != tc.body {
					t.Errorf("body = %q, want %q", body, tc.body)
				}
				io.WriteString(w, `{"enabled":true,"listenAddr":"127.0.0.1:29999","snapshotGeneration":2}`)
			}))
			defer server.Close()
			cfg := &clientConfig{TCP: strings.TrimPrefix(server.URL, "http://")}
			old := os.Stdout
			r, w, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			os.Stdout = w
			err = cmdGateway(cfg, tc.args)
			w.Close()
			os.Stdout = old
			output, readErr := io.ReadAll(r)
			r.Close()
			if err != nil {
				t.Fatal(err)
			}
			if readErr != nil {
				t.Fatal(readErr)
			}
			if tc.pretty {
				if !strings.Contains(string(output), "enabled=true addr=127.0.0.1:29999") {
					t.Errorf("pretty output = %q", output)
				}
			} else if !json.Valid(output) {
				t.Errorf("raw output is not JSON: %q", output)
			}
		})
	}
}

func TestGatewayStartStopInvalidFlags(t *testing.T) {
	for _, args := range [][]string{{"start", "--addr"}, {"stop", "--addr", "127.0.0.1:29999"}, {"stop", "extra"}} {
		if err := cmdGateway(&clientConfig{}, args); err == nil {
			t.Errorf("cmdGateway(%q) succeeded, want error", args)
		}
	}
}
