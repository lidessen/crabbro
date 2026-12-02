package main

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestGatewayClientEnv(t *testing.T) {
	cfg := &clientConfig{UDS: "/nonexistent/crabbro.sock", TCP: "127.0.0.1:1"}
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
		if err := cmdGateway(cfg, []string{"client-env", "--json", "codex", "--base-url", "https://example.test/v1/", "--token", "test'token", "--model", "plan/model"}); err != nil {
			t.Fatal(err)
		}
	})
	var got map[string]string
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatal(err)
	}
	wantJSON := map[string]string{"OPENAI_BASE_URL": "https://example.test/v1", "OPENAI_API_KEY": "test'token", "OPENAI_MODEL": "plan/model"}
	if !reflect.DeepEqual(got, wantJSON) {
		t.Fatalf("output = %#v, want %#v", got, wantJSON)
	}
	out = captureStdout(func() {
		if err := cmdGateway(cfg, []string{"client-env", "codex", "--base-url", "http://localhost:8081", "--token", "a'$(false)"}); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(out, "OPENAI_BASE_URL='http://localhost:8081/v1'") || !strings.Contains(out, `OPENAI_API_KEY='a'"'"'$(false)'`) || strings.Contains(out, "OPENAI_MODEL") {
		t.Fatalf("shell output = %q", out)
	}
}

func TestGatewayClientEnvInvalid(t *testing.T) {
	for _, args := range [][]string{{}, {"other"}, {"claude", "extra"}, {"codex", "--base-url", "file:///tmp/socket"}} {
		if err := gatewayClientEnv(&clientConfig{}, args); err == nil {
			t.Errorf("accepted %q", args)
		}
	}
}
