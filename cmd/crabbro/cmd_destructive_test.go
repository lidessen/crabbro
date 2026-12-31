package main

import (
	"bytes"
	"net/http"
	"strings"
	"testing"
)

func TestRulesDeleteConfirmationAndDryRun(t *testing.T) {
	requests, gets := 0, 0
	s, cfg := newTestServer(map[string]http.HandlerFunc{
		"/v1/rules/r1": func(w http.ResponseWriter, r *http.Request) {
			switch r.Method {
			case http.MethodGet:
				gets++
				writeStatus(w, map[string]any{"id": "r1", "name": "Rule 1"})
			case http.MethodDelete:
				requests++
				w.WriteHeader(http.StatusNoContent)
			default:
				t.Errorf("method = %s", r.Method)
			}
		},
	})
	defer s.Close()

	t.Setenv("CRABBRO_NO_PROMPT", "1")
	err := cmdRules(cfg, []string{"delete", "r1"})
	ce := asCLIError(err)
	if ce == nil || ce.Code != "confirmation_required" || ce.ExitCode != 2 || requests != 0 {
		t.Fatalf("fail-closed error = %+v, requests = %d", ce, requests)
	}
	for _, flag := range []string{"--json", "--no-interactive"} {
		err := cmdRules(cfg, []string{"delete", "r1", flag})
		ce := asCLIError(err)
		if ce == nil || ce.Code != "confirmation_required" || ce.ExitCode != 2 || requests != 0 {
			t.Fatalf("%s fail-closed error = %+v, requests = %d", flag, ce, requests)
		}
	}

	out := captureStdout(func() {
		if err := cmdRules(cfg, []string{"delete", "r1", "--dry-run"}); err != nil {
			t.Fatal(err)
		}
	})
	if requests != 0 || gets == 0 || !strings.Contains(out, `dry-run: would delete rule "r1"`) {
		t.Fatalf("dry-run requests=%d output=%q", requests, out)
	}
	if err := cmdRules(cfg, []string{"delete", "-n", "r1"}); err != nil || requests != 0 {
		t.Fatalf("short dry-run failed: %v requests=%d", err, requests)
	}
	if err := cmdRules(cfg, []string{"delete", "r1", "--dry-run", "--yes"}); err != nil || requests != 0 {
		t.Fatalf("--yes must not turn --dry-run into execution: %v requests=%d", err, requests)
	}

	out = captureStdout(func() {
		if err := cmdRules(cfg, []string{"delete", "r1", "-y"}); err != nil {
			t.Fatal(err)
		}
	})
	if requests != 1 || !strings.Contains(out, "Rule r1 deleted") {
		t.Fatalf("confirmed delete requests=%d output=%q", requests, out)
	}
}

func TestHistoryPruneConfirmationAndDryRun(t *testing.T) {
	requests, gets := 0, 0
	s, cfg := newTestServer(map[string]http.HandlerFunc{
		"/v1/history": func(w http.ResponseWriter, r *http.Request) {
			gets++
			writeStatus(w, map[string]any{"enabled": true})
		},
		"/v1/history/prune": func(w http.ResponseWriter, r *http.Request) {
			requests++
			if r.Method != http.MethodPost {
				t.Errorf("method = %s", r.Method)
			}
			writeStatus(w, map[string]int{"pruned": 2})
		},
	})
	defer s.Close()

	t.Setenv("CRABBRO_NO_PROMPT", "1")
	err := cmdHistory(cfg, []string{"prune"})
	ce := asCLIError(err)
	if ce == nil || ce.Code != "confirmation_required" || ce.ExitCode != 2 || requests != 0 {
		t.Fatalf("fail-closed error = %+v, requests = %d", ce, requests)
	}

	out := captureStdout(func() {
		if err := cmdHistory(cfg, []string{"prune", "--dry-run"}); err != nil {
			t.Fatal(err)
		}
	})
	if requests != 0 || gets == 0 || !strings.Contains(out, "dry-run: would prune expired exchanges") {
		t.Fatalf("dry-run requests=%d output=%q", requests, out)
	}

	if err := cmdHistory(cfg, []string{"prune", "--yes"}); err != nil || requests != 1 {
		t.Fatalf("confirmed prune failed: %v requests=%d", err, requests)
	}
}

func TestGatewayTokenRevokeConfirmationAndDryRun(t *testing.T) {
	requests, gets := 0, 0
	s, cfg := newTestServer(map[string]http.HandlerFunc{
		"/v1/gateway/tokens/tok": func(w http.ResponseWriter, r *http.Request) {
			switch r.Method {
			case http.MethodGet:
				gets++
				writeStatus(w, map[string]any{"id": "tok"})
			case http.MethodDelete:
				requests++
				writeStatus(w, map[string]string{"id": "tok"})
			default:
				t.Errorf("method = %s", r.Method)
			}
		},
	})
	defer s.Close()

	t.Setenv("CRABBRO_NO_PROMPT", "1")
	var out bytes.Buffer
	err := gatewayTokensCmdTo(cfg, []string{"revoke", "tok"}, &out)
	ce := asCLIError(err)
	if ce == nil || ce.Code != "confirmation_required" || ce.ExitCode != 2 || requests != 0 {
		t.Fatalf("fail-closed error = %+v, requests = %d", ce, requests)
	}

	out.Reset()
	if err := gatewayTokensCmdTo(cfg, []string{"revoke", "tok", "--dry-run"}, &out); err != nil {
		t.Fatal(err)
	}
	if requests != 0 || gets == 0 || !strings.Contains(out.String(), `dry-run: would revoke gateway token "tok"`) {
		t.Fatalf("dry-run requests=%d output=%q", requests, out.String())
	}

	out.Reset()
	if err := gatewayTokensCmdTo(cfg, []string{"revoke", "tok", "--dry-run", "--json"}, &out); err != nil {
		t.Fatal(err)
	}
	if requests != 0 || !strings.Contains(out.String(), `"dryRun":true`) {
		t.Fatalf("json dry-run requests=%d output=%q", requests, out.String())
	}

	out.Reset()
	if err := gatewayTokensCmdTo(cfg, []string{"revoke", "--yes", "tok"}, &out); err != nil {
		t.Fatal(err)
	}
	if requests != 1 || !strings.Contains(out.String(), `Revoked gateway token "tok"`) {
		t.Fatalf("confirmed revoke requests=%d output=%q", requests, out.String())
	}
}

func TestPluginUninstallConfirmationAndDryRun(t *testing.T) {
	requests := 0
	s, cfg := newTestServer(map[string]http.HandlerFunc{
		"/v1/plugins/p1": func(w http.ResponseWriter, r *http.Request) {
			requests++
			if r.Method != http.MethodDelete {
				t.Errorf("method = %s", r.Method)
			}
			writeStatus(w, map[string]string{"removed": "p1"})
		},
	})
	defer s.Close()

	t.Setenv("CRABBRO_NO_PROMPT", "1")
	var out bytes.Buffer
	err := cmdPluginTo(cfg, []string{"uninstall", "--format", "native", "p1"}, &out)
	ce := asCLIError(err)
	if ce == nil || ce.Code != "confirmation_required" || ce.ExitCode != 2 || requests != 0 {
		t.Fatalf("fail-closed error = %+v, requests = %d", ce, requests)
	}

	out.Reset()
	if err := cmdPluginTo(cfg, []string{"uninstall", "--format", "native", "p1", "--dry-run"}, &out); err != nil {
		t.Fatal(err)
	}
	if requests != 0 || !strings.Contains(out.String(), `dry-run: would uninstall plugin "p1"`) {
		t.Fatalf("dry-run requests=%d output=%q", requests, out.String())
	}

	out.Reset()
	if err := cmdPluginTo(cfg, []string{"uninstall", "--format", "native", "p1", "--yes"}, &out); err != nil {
		t.Fatal(err)
	}
	if requests != 1 || !strings.Contains(out.String(), `"removed":"p1"`) {
		t.Fatalf("confirmed uninstall requests=%d output=%q", requests, out.String())
	}
}

func TestMitmInstallCACancelExitsNonZeroAndYesSkipsConfirmation(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("CRABBRO_NO_PROMPT", "1")
	err := cmdMITM(&clientConfig{TCP: "127.0.0.1:1"}, []string{"install-ca"})
	if ce := asCLIError(err); ce.Code != "confirmation_required" || ce.ExitCode != 2 {
		t.Fatalf("install-ca without --yes = %+v", ce)
	}
	err = cmdMITMUninstallCA(&clientConfig{TCP: "127.0.0.1:1"}, nil)
	if ce := asCLIError(err); ce.Code != "confirmation_required" || ce.ExitCode != 2 {
		t.Fatalf("uninstall-ca without --yes = %+v", ce)
	}
}
