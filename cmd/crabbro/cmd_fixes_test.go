package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func decodeJSONEnvelope(t *testing.T, raw string) map[string]any {
	t.Helper()
	trimmed := strings.TrimSpace(raw)
	if !strings.HasPrefix(trimmed, "{") {
		t.Fatalf("JSON output is not pure JSON: %q", raw)
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(trimmed), &payload); err != nil {
		t.Fatalf("invalid JSON envelope %q: %v", raw, err)
	}
	return payload
}

func TestGlobalJSONBeforeSubcommandDryRunSuccessError(t *testing.T) {
	isolateInteractiveHooks(t)
	setCLIGateFlags(true, false)

	mutations := 0
	server, cfg := newTestServer(map[string]http.HandlerFunc{
		"/v1/rules/r1": func(w http.ResponseWriter, r *http.Request) {
			switch r.Method {
			case http.MethodGet:
				writeStatus(w, map[string]any{"id": "r1"})
			case http.MethodDelete:
				mutations++
				w.WriteHeader(http.StatusNoContent)
			}
		},
		"/v1/rules/missing": func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet {
				http.NotFound(w, r)
				return
			}
			mutations++
			w.WriteHeader(http.StatusNoContent)
		},
	})
	defer server.Close()

	var out bytes.Buffer
	if err := cmdRulesDeleteTo(cfg, []string{"r1", "--dry-run"}, &out); err != nil {
		t.Fatal(err)
	}
	payload := decodeJSONEnvelope(t, out.String())
	if payload["ok"] != true || payload["dryRun"] != true || payload["action"] != "delete_rule" || payload["target"] != "r1" {
		t.Fatalf("global --json dry-run envelope = %+v", payload)
	}
	if strings.Contains(out.String(), "dry-run: would") || mutations != 0 {
		t.Fatalf("global --json dry-run leaked prose or mutated: %q mutations=%d", out.String(), mutations)
	}

	out.Reset()
	if err := cmdRulesDeleteTo(cfg, []string{"r1", "--yes"}, &out); err != nil {
		t.Fatal(err)
	}
	payload = decodeJSONEnvelope(t, out.String())
	if payload["ok"] != true || payload["action"] != "delete_rule" || payload["target"] != "r1" {
		t.Fatalf("global --json success envelope = %+v", payload)
	}
	if mutations != 1 {
		t.Fatalf("mutations = %d, want 1", mutations)
	}
	if strings.Contains(out.String(), "Rule r1 deleted") {
		t.Fatalf("global --json success leaked human prose: %q", out.String())
	}

	// Error path with global --json before subcommand: reportCLIError emits a
	// pure JSON envelope and no human prose.
	err := cmdRulesDeleteTo(cfg, []string{"missing", "--yes"}, &bytes.Buffer{})
	if err == nil {
		t.Fatal("expected missing rule error")
	}
	rawErr := captureStdout(func() {
		if code := reportCLIError(err); code == 0 {
			t.Error("expected non-zero exit code")
		}
	})
	payload = decodeJSONEnvelope(t, rawErr)
	if payload["ok"] != false {
		t.Fatalf("global --json error envelope = %+v", payload)
	}
	if strings.Contains(rawErr, "not found") && strings.HasPrefix(strings.TrimSpace(rawErr), "rule") {
		t.Fatalf("error output contained human prose: %q", rawErr)
	}
}

func setupMitmSeams(t *testing.T, euid int, run func(context.Context, string, []string, io.Writer, io.Writer) error) {
	t.Helper()
	prevGOOS := mitmGOOS
	prevEUID := mitmEUID
	prevLookPath := mitmLookPath
	prevRun := mitmRunSystemCommand
	mitmGOOS = "darwin"
	mitmEUID = func() int { return euid }
	mitmLookPath = func(name string) (string, error) { return "/usr/bin/" + name, nil }
	if run != nil {
		mitmRunSystemCommand = run
	}
	t.Cleanup(func() {
		mitmGOOS = prevGOOS
		mitmEUID = prevEUID
		mitmLookPath = prevLookPath
		mitmRunSystemCommand = prevRun
	})
}

func seedRootCA(t *testing.T) {
	t.Helper()
	if err := os.MkdirAll(caCertDir(), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(defaultCertPath(), []byte("synthetic-cert"), 0644); err != nil {
		t.Fatal(err)
	}
}

func TestMITMGlobalJSONStdoutPurity(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	seedRootCA(t)
	setupMitmSeams(t, 0, func(context.Context, string, []string, io.Writer, io.Writer) error { return nil })
	server, cfg := newTestServer(map[string]http.HandlerFunc{
		"/v1/mitm/cert-installed": func(w http.ResponseWriter, r *http.Request) {
			writeStatus(w, map[string]any{"ok": true})
		},
	})
	defer server.Close()
	isolateInteractiveHooks(t)
	setCLIGateFlags(true, false)

	var out, errOut bytes.Buffer
	if err := cmdMITMInstallCATo(cfg, []string{"--dry-run"}, &out, &errOut); err != nil {
		t.Fatal(err)
	}
	payload := decodeJSONEnvelope(t, out.String())
	if payload["ok"] != true || payload["dryRun"] != true || payload["action"] != "install_ca" {
		t.Fatalf("mitm install-ca global --json dry-run = %+v", payload)
	}
	if strings.Contains(out.String(), "dry-run: would") {
		t.Fatalf("mitm install-ca dry-run leaked prose: %q", out.String())
	}

	out.Reset()
	if err := cmdMITMUninstallCATo(cfg, []string{"--yes"}, &out, &errOut); err != nil {
		t.Fatal(err)
	}
	payload = decodeJSONEnvelope(t, out.String())
	if payload["ok"] != true || payload["action"] != "uninstall_ca" || payload["target"] != defaultCertPath() {
		t.Fatalf("mitm uninstall-ca global --json success = %+v", payload)
	}
	for _, prose := range []string{"Root CA", "WARNING", "The following command", "uninstalled successfully"} {
		if strings.Contains(out.String(), prose) {
			t.Fatalf("mitm uninstall-ca stdout leaked %q: %q", prose, out.String())
		}
	}
	data, ok := payload["data"].(map[string]any)
	if !ok || data["installed"] != false || data["notified"] != true {
		t.Fatalf("mitm uninstall-ca data = %+v", payload["data"])
	}
}

func TestMITMNonInteractiveYesFailsClosed(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	seedRootCA(t)
	called := false
	setupMitmSeams(t, 1000, func(context.Context, string, []string, io.Writer, io.Writer) error {
		called = true
		return nil
	})
	isolateInteractiveHooks(t)
	t.Setenv("CRABBRO_NO_PROMPT", "1")

	var out, errOut bytes.Buffer
	err := cmdMITMInstallCATo(&clientConfig{TCP: "127.0.0.1:1"}, []string{"--yes"}, &out, &errOut)
	if err == nil || !strings.Contains(err.Error(), "interactive OS authorization") {
		t.Fatalf("non-interactive install-ca --yes error = %v", err)
	}
	if called {
		t.Fatal("non-interactive install-ca executed OS command")
	}
	err = cmdMITMUninstallCATo(&clientConfig{TCP: "127.0.0.1:1"}, []string{"--yes"}, &out, &errOut)
	if err == nil || !strings.Contains(err.Error(), "interactive OS authorization") {
		t.Fatalf("non-interactive uninstall-ca --yes error = %v", err)
	}
	if called {
		t.Fatal("non-interactive uninstall-ca executed OS command")
	}
}

func TestMITMSystemCommandFailureNonZero(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	seedRootCA(t)
	fail := func(context.Context, string, []string, io.Writer, io.Writer) error {
		return errors.New("authorization failed")
	}
	setupMitmSeams(t, 0, fail)
	var out, errOut bytes.Buffer
	if err := cmdMITMInstallCATo(&clientConfig{TCP: "127.0.0.1:1"}, []string{"--yes"}, &out, &errOut); err == nil || exitCodeFor(err) == 0 {
		t.Fatalf("install-ca system command failure = %v exit=%d", err, exitCodeFor(err))
	}
	if err := cmdMITMUninstallCATo(&clientConfig{TCP: "127.0.0.1:1"}, []string{"--yes"}, &out, &errOut); err == nil || exitCodeFor(err) == 0 {
		t.Fatalf("uninstall-ca system command failure = %v exit=%d", err, exitCodeFor(err))
	}
}

func TestDryRunValidationTargets(t *testing.T) {
	t.Run("fixture delete missing", func(t *testing.T) {
		deletes := 0
		server, cfg := newTestServer(map[string]http.HandlerFunc{
			"/v1/fixtures/missing": func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodDelete {
					deletes++
				}
				http.NotFound(w, r)
			},
		})
		defer server.Close()
		var out bytes.Buffer
		err := cmdFixtureDeleteTo(cfg, []string{"--dry-run", "missing"}, &out)
		if err == nil || !strings.Contains(err.Error(), `fixture "missing" not found`) || deletes != 0 {
			t.Fatalf("err=%v deletes=%d out=%q", err, deletes, out.String())
		}
	})

	t.Run("secret delete missing", func(t *testing.T) {
		gets, deletes := 0, 0
		originalTransport := http.DefaultTransport
		http.DefaultTransport = secretsRoundTripper(func(r *http.Request) (*http.Response, error) {
			if r.Method == http.MethodGet && r.URL.Path == "/v1/secrets" {
				gets++
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"secrets":[]}`)), Header: make(http.Header)}, nil
			}
			deletes++
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{}`)), Header: make(http.Header)}, nil
		})
		defer func() { http.DefaultTransport = originalTransport }()
		var out bytes.Buffer
		err := cmdSecretsDeleteTo(&clientConfig{TCP: "127.0.0.1:1", Token: "test"}, []string{"--dry-run", "missing"}, &out)
		if err == nil || !strings.Contains(err.Error(), `secret "missing" not found`) || gets != 1 || deletes != 0 {
			t.Fatalf("err=%v gets=%d deletes=%d out=%q", err, gets, deletes, out.String())
		}
	})

	t.Run("gateway token revoke missing", func(t *testing.T) {
		deletes := 0
		server, cfg := newTestServer(map[string]http.HandlerFunc{
			"/v1/gateway/tokens/missing": func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodDelete {
					deletes++
				}
				http.NotFound(w, r)
			},
		})
		defer server.Close()
		var out bytes.Buffer
		err := gatewayTokensCmdTo(cfg, []string{"revoke", "--dry-run", "missing"}, &out)
		if err == nil || !strings.Contains(err.Error(), `gateway token "missing" not found`) || deletes != 0 {
			t.Fatalf("err=%v deletes=%d out=%q", err, deletes, out.String())
		}
	})

	t.Run("history prune disabled", func(t *testing.T) {
		prunes := 0
		server, cfg := newTestServer(map[string]http.HandlerFunc{
			"/v1/history": func(w http.ResponseWriter, r *http.Request) {
				writeStatus(w, map[string]any{"enabled": false})
			},
			"/v1/history/prune": func(w http.ResponseWriter, r *http.Request) {
				prunes++
				writeStatus(w, map[string]any{"pruned": 0})
			},
		})
		defer server.Close()
		var out bytes.Buffer
		err := cmdHistoryPruneTo(cfg, []string{"--dry-run"}, &out)
		if err == nil || !strings.Contains(err.Error(), "history is not enabled") || prunes != 0 {
			t.Fatalf("err=%v prunes=%d out=%q", err, prunes, out.String())
		}
	})

	t.Run("plugin uninstall unknown implicit id resolves real target", func(t *testing.T) {
		m := newUnifiedPluginMockDaemon(t)
		var out bytes.Buffer
		err := cmdPluginTo(m.config(), []string{"uninstall", "does-not-exist", "--dry-run"}, &out)
		if err == nil || !strings.Contains(err.Error(), "not found") {
			t.Fatalf("err=%v out=%q", err, out.String())
		}
		if len(m.matching(http.MethodDelete, "/v1/plugins/does-not-exist")) != 0 {
			t.Fatal("dry-run uninstall sent DELETE")
		}
	})

	t.Run("opencode uninstall missing provider", func(t *testing.T) {
		m := newOpenCodeMockDaemon(t)
		var out bytes.Buffer
		err := cmdOpenCodeTo(m.config(), []string{"uninstall", "missing", "--dry-run"}, &out)
		if err == nil {
			t.Fatalf("expected missing provider error, out=%q", out.String())
		}
		if len(m.requestsMatching(http.MethodDelete, "/v1/opencode-providers/missing")) != 0 {
			t.Fatal("dry-run uninstall sent DELETE")
		}
	})

	t.Run("plugin instance remove missing instance", func(t *testing.T) {
		deletes := 0
		server, cfg := newTestServer(map[string]http.HandlerFunc{
			"/v1/plugins/plug/instances": func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					writeStatus(w, map[string]any{"instances": []map[string]any{{"name": "other"}}})
					return
				}
				deletes++
			},
			"/v1/plugins/plug/instances/missing": func(w http.ResponseWriter, r *http.Request) {
				deletes++
				writeStatus(w, map[string]any{"removed": "missing"})
			},
		})
		defer server.Close()
		var out bytes.Buffer
		err := cmdPluginInstanceTo(cfg, []string{"remove", "plug", "missing", "--dry-run"}, &out)
		if err == nil || !strings.Contains(err.Error(), `plugin "plug" instance "missing" not found`) || deletes != 0 {
			t.Fatalf("err=%v deletes=%d out=%q", err, deletes, out.String())
		}
	})

	t.Run("daemon uninstall service invalid label", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		var out bytes.Buffer
		err := cmdDaemonUninstallServiceTo([]string{
			"--dry-run", "--label", "bad/label",
			"--plist-path", filepath.Join(home, "x.plist"), "--no-unload",
		}, &out)
		if err == nil || !strings.Contains(err.Error(), "invalid service label") {
			t.Fatalf("err=%v out=%q", err, out.String())
		}
	})
}

func TestDestructiveGatesAndJSONForOpenCodePluginInstanceDaemon(t *testing.T) {
	t.Run("opencode uninstall", func(t *testing.T) {
		isolateInteractiveHooks(t)
		t.Setenv("CRABBRO_NO_PROMPT", "1")
		m := newOpenCodeMockDaemon(t)
		var out bytes.Buffer
		err := cmdOpenCodeTo(m.config(), []string{"uninstall", "oc-gemini"}, &out)
		ce := asCLIError(err)
		if ce == nil || ce.Code != "confirmation_required" || ce.ExitCode != 2 {
			t.Fatalf("fail-closed error = %+v", ce)
		}
		if len(m.requestsMatching(http.MethodDelete, "/v1/opencode-providers/oc-gemini")) != 0 {
			t.Fatal("unconfirmed uninstall sent DELETE")
		}
		out.Reset()
		if err := cmdOpenCodeTo(m.config(), []string{"uninstall", "oc-gemini", "--dry-run", "--json"}, &out); err != nil {
			t.Fatal(err)
		}
		payload := decodeJSONEnvelope(t, out.String())
		if payload["dryRun"] != true || payload["action"] != "uninstall_opencode_provider" {
			t.Fatalf("dry-run envelope = %+v", payload)
		}
		if len(m.requestsMatching(http.MethodDelete, "/v1/opencode-providers/oc-gemini")) != 0 {
			t.Fatal("dry-run sent DELETE")
		}
		out.Reset()
		if err := cmdOpenCodeTo(m.config(), []string{"uninstall", "oc-gemini", "--yes", "--json"}, &out); err != nil {
			t.Fatal(err)
		}
		payload = decodeJSONEnvelope(t, out.String())
		if payload["ok"] != true || payload["action"] != "uninstall_opencode_provider" {
			t.Fatalf("success envelope = %+v", payload)
		}
		if len(m.requestsMatching(http.MethodDelete, "/v1/opencode-providers/oc-gemini")) != 1 {
			t.Fatal("confirmed uninstall did not send DELETE")
		}
	})

	t.Run("plugin instance remove", func(t *testing.T) {
		isolateInteractiveHooks(t)
		t.Setenv("CRABBRO_NO_PROMPT", "1")
		gets, deletes := 0, 0
		server, cfg := newTestServer(map[string]http.HandlerFunc{
			"/v1/plugins/plug/instances": func(w http.ResponseWriter, r *http.Request) {
				gets++
				writeStatus(w, map[string]any{"instances": []map[string]any{{"name": "inst"}}})
			},
			"/v1/plugins/plug/instances/inst": func(w http.ResponseWriter, r *http.Request) {
				deletes++
				writeStatus(w, map[string]any{"removed": "inst"})
			},
		})
		defer server.Close()
		var out bytes.Buffer
		err := cmdPluginInstanceTo(cfg, []string{"remove", "plug", "inst"}, &out)
		ce := asCLIError(err)
		if ce == nil || ce.Code != "confirmation_required" || ce.ExitCode != 2 || gets != 0 || deletes != 0 {
			t.Fatalf("fail-closed error=%+v gets=%d deletes=%d", ce, gets, deletes)
		}
		out.Reset()
		if err := cmdPluginInstanceTo(cfg, []string{"remove", "plug", "inst", "--dry-run", "--json"}, &out); err != nil {
			t.Fatal(err)
		}
		payload := decodeJSONEnvelope(t, out.String())
		if payload["ok"] != true || payload["dryRun"] != true || payload["action"] != "remove_plugin_instance" || payload["target"] != "plug/inst" {
			t.Fatalf("dry-run envelope = %+v", payload)
		}
		if gets == 0 || deletes != 0 {
			t.Fatalf("dry-run gets=%d deletes=%d", gets, deletes)
		}
		out.Reset()
		if err := cmdPluginInstanceTo(cfg, []string{"remove", "plug", "inst", "--yes", "--json"}, &out); err != nil {
			t.Fatal(err)
		}
		payload = decodeJSONEnvelope(t, out.String())
		if payload["ok"] != true || payload["action"] != "remove_plugin_instance" {
			t.Fatalf("success envelope = %+v", payload)
		}
		if deletes != 1 {
			t.Fatalf("deletes = %d", deletes)
		}
	})

	t.Run("daemon uninstall-service", func(t *testing.T) {
		isolateInteractiveHooks(t)
		t.Setenv("CRABBRO_NO_PROMPT", "1")
		home := t.TempDir()
		t.Setenv("HOME", home)
		path := filepath.Join(home, "agents", "test.plist")
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("plist"), 0600); err != nil {
			t.Fatal(err)
		}
		base := []string{"--label", "test.service", "--plist-path", path, "--no-unload"}
		var out bytes.Buffer
		err := cmdDaemonUninstallServiceTo(base, &out)
		ce := asCLIError(err)
		if ce == nil || ce.Code != "confirmation_required" || ce.ExitCode != 2 {
			t.Fatalf("fail-closed error = %+v", ce)
		}
		if _, statErr := os.Stat(path); statErr != nil {
			t.Fatalf("unconfirmed uninstall removed plist: %v", statErr)
		}
		out.Reset()
		dryArgs := append([]string{"--dry-run", "--json"}, base...)
		if err := cmdDaemonUninstallServiceTo(dryArgs, &out); err != nil {
			t.Fatal(err)
		}
		payload := decodeJSONEnvelope(t, out.String())
		if payload["dryRun"] != true || payload["action"] != "uninstall_service" {
			t.Fatalf("dry-run envelope = %+v", payload)
		}
		if _, statErr := os.Stat(path); statErr != nil {
			t.Fatalf("dry-run removed plist: %v", statErr)
		}
		out.Reset()
		yesArgs := append([]string{"--yes", "--json"}, base...)
		if err := cmdDaemonUninstallServiceTo(yesArgs, &out); err != nil {
			t.Fatal(err)
		}
		payload = decodeJSONEnvelope(t, out.String())
		if payload["ok"] != true || payload["action"] != "uninstall_service" {
			t.Fatalf("success envelope = %+v", payload)
		}
		if _, statErr := os.Stat(path); !os.IsNotExist(statErr) {
			t.Fatalf("confirmed uninstall left plist: %v", statErr)
		}
	})
}

func TestGatewayAuthOpenCodeLoginRedirectedStdinFailsClosed(t *testing.T) {
	isolateOpenCodeGatewayAuth(t)
	isolateInteractiveHooks(t)
	tuiTestUTF8(t)
	m := newOpenCodeMockDaemon(t)
	gatewayAuthOpenBrowser = func(context.Context, string) error { return nil }
	gateStderrTTY = func() bool { return true }
	gateStdinTTY = func() bool { return false }

	input := strings.NewReader("y\n")
	var out bytes.Buffer
	handled, err := gatewayAuthOpenCodeLogin(context.Background(), m.config(), "oc-gemini", "gemini-plan", "", false, false, input, &out)
	ce := asCLIError(err)
	if !handled || ce == nil || ce.Code != "confirmation_required" || ce.ExitCode != 2 {
		t.Fatalf("handled=%t error=%+v", handled, ce)
	}
	if reason, _ := ce.Details["reason"].(string); !strings.Contains(reason, "stdin") {
		t.Fatalf("expected redirected stdin reason, got %+v", ce.Details)
	}
	if got := len(m.requestsMatching(http.MethodPost, "/v1/opencode-providers/oc-gemini/auth/start")); got != 0 {
		t.Fatalf("StartOpenCodeAuth calls = %d", got)
	}
	remaining, _ := io.ReadAll(input)
	if string(remaining) != "y\n" {
		t.Fatalf("redirected stdin was consumed: %q", remaining)
	}

	// Global --json before subcommand also fails closed and preserves stdin.
	setCLIGateFlags(true, false)
	out.Reset()
	input = strings.NewReader("y\n")
	handled, err = gatewayAuthOpenCodeLogin(context.Background(), m.config(), "oc-gemini", "gemini-plan", "", false, false, input, &out)
	ce = asCLIError(err)
	if !handled || ce == nil || ce.Code != "confirmation_required" || ce.Details["reason"] != "--json" {
		t.Fatalf("global --json handled=%t error=%+v", handled, ce)
	}
	if got := len(m.requestsMatching(http.MethodPost, "/v1/opencode-providers/oc-gemini/auth/start")); got != 0 {
		t.Fatalf("StartOpenCodeAuth calls after --json = %d", got)
	}
	remaining, _ = io.ReadAll(input)
	if string(remaining) != "y\n" {
		t.Fatalf("redirected stdin was consumed under --json: %q", remaining)
	}

	// --yes bypasses the gate even with redirected stdin.
	setCLIGateFlags(false, false)
	out.Reset()
	handled, err = gatewayAuthOpenCodeLogin(context.Background(), m.config(), "oc-gemini", "gemini-plan", "", false, false, strings.NewReader(""), &out, true)
	if !handled || err != nil {
		t.Fatalf("--yes login handled=%t error=%v out=%s", handled, err, out.String())
	}
	if got := len(m.requestsMatching(http.MethodPost, "/v1/opencode-providers/oc-gemini/auth/start")); got != 1 {
		t.Fatalf("StartOpenCodeAuth calls after --yes = %d", got)
	}
}
