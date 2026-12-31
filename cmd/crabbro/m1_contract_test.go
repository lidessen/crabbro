package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lidessen/crabbro/internal/scrub"
)

func TestMainDefaultMachineErrorContractAllPaths(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cases := []struct {
		name    string
		args    []string
		code    int
		errCode string
	}{
		{"unknown command", []string{"bogus"}, 2, "usage.unknown_command"},
		{"unknown subcommand", []string{"gateway", "bogus"}, 2, "usage.unknown_command"},
		{"unknown flag", []string{"status", "--bogus"}, 2, "usage.unknown_flag"},
		{"missing argument", []string{"requests", "get"}, 2, "usage.missing_argument"},
		{"help unknown target", []string{"help", "bogus"}, 2, "usage.unknown_command"},
		{"help unknown flag", []string{"help", "--bogus"}, 2, "usage.unknown_flag"},
		{"invalid global flag value", []string{"--color", "rainbow", "version"}, 2, "usage.invalid_value"},
		{"runtime failure", []string{"--tcp-addr", "127.0.0.1:1", "status"}, 1, "runtime.error"},
	}
	for _, mode := range []struct {
		name  string
		extra []string
	}{
		{"default", nil},
		{"explicit --json", []string{"--json"}},
	} {
		for _, tc := range cases {
			t.Run(mode.name+"/"+tc.name, func(t *testing.T) {
				args := append(append([]string(nil), mode.extra...), tc.args...)
				res := runCLI(t, args, "", nil)
				if res.code != tc.code {
					t.Fatalf("%v exit = %d, want %d (stdout=%q stderr=%q)", args, res.code, tc.code, res.stdout, res.stderr)
				}
				if res.stderr != "" {
					t.Fatalf("%v machine error wrote stderr: %q", args, res.stderr)
				}
				env := decodeEnvelope(t, res.stdout)
				if env.Error.Code != tc.errCode || env.Error.ExitCode != tc.code {
					t.Fatalf("%v envelope = %+v, want code=%s exit=%d", args, env.Error, tc.errCode, tc.code)
				}
			})
		}
	}
}

func TestMainCanonicalCommandOutputModes(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	var mitmEnabled bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/mitm/enable":
			mitmEnabled = true
			w.WriteHeader(http.StatusOK)
		case "/v1/rules":
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprint(w, `{"rules":[]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "http://")

	// client-env: JSON map by default, shell exports under --pretty, --json wins.
	res := runCLI(t, []string{"--tcp-addr", addr, "gateway", "client-env", "claude", "--base-url", "http://127.0.0.1:23881", "--model", "route/test"}, "", nil)
	if res.code != 0 || res.stderr != "" || !json.Valid([]byte(res.stdout)) {
		t.Fatalf("client-env default: code=%d stdout=%q stderr=%q", res.code, res.stdout, res.stderr)
	}
	var env map[string]string
	if err := json.Unmarshal([]byte(res.stdout), &env); err != nil || env["ANTHROPIC_BASE_URL"] != "http://127.0.0.1:23881" || env["ANTHROPIC_MODEL"] != "route/test" {
		t.Fatalf("client-env default JSON = %#v (err=%v)", env, err)
	}
	res = runCLI(t, []string{"--pretty", "--tcp-addr", addr, "gateway", "client-env", "claude", "--base-url", "http://127.0.0.1:23881", "--model", "route/test"}, "", nil)
	if res.code != 0 || !strings.Contains(res.stdout, "export ANTHROPIC_BASE_URL='http://127.0.0.1:23881'") || json.Valid([]byte(res.stdout)) {
		t.Fatalf("client-env --pretty: code=%d stdout=%q stderr=%q", res.code, res.stdout, res.stderr)
	}
	res = runCLI(t, []string{"--pretty", "--json", "--tcp-addr", addr, "gateway", "client-env", "claude", "--base-url", "http://127.0.0.1:23881"}, "", nil)
	if res.code != 0 || !json.Valid([]byte(res.stdout)) {
		t.Fatalf("client-env --pretty --json must emit JSON: code=%d stdout=%q", res.code, res.stdout)
	}

	// mitm enable: JSON envelope by default, text under --pretty.
	res = runCLI(t, []string{"--tcp-addr", addr, "mitm", "enable"}, "", nil)
	if res.code != 0 || res.stderr != "" || !json.Valid([]byte(res.stdout)) || !mitmEnabled {
		t.Fatalf("mitm enable default: code=%d stdout=%q stderr=%q", res.code, res.stdout, res.stderr)
	}
	var enabled map[string]bool
	if err := json.Unmarshal([]byte(res.stdout), &enabled); err != nil || !enabled["enabled"] {
		t.Fatalf("mitm enable JSON = %q err=%v", res.stdout, err)
	}
	res = runCLI(t, []string{"--pretty", "--tcp-addr", addr, "mitm", "enable"}, "", nil)
	if res.code != 0 || !strings.Contains(res.stdout, "MITM enabled") || json.Valid([]byte(res.stdout)) {
		t.Fatalf("mitm enable --pretty: code=%d stdout=%q stderr=%q", res.code, res.stdout, res.stderr)
	}

	// rules list: raw JSON by default, human table under --pretty.
	res = runCLI(t, []string{"--tcp-addr", addr, "rules", "list"}, "", nil)
	if res.code != 0 || !json.Valid([]byte(res.stdout)) {
		t.Fatalf("rules list default: code=%d stdout=%q stderr=%q", res.code, res.stdout, res.stderr)
	}
	res = runCLI(t, []string{"--pretty", "--tcp-addr", addr, "rules", "list"}, "", nil)
	if res.code != 0 || !strings.Contains(res.stdout, "No rules configured.") || json.Valid([]byte(res.stdout)) {
		t.Fatalf("rules list --pretty: code=%d stdout=%q stderr=%q", res.code, res.stdout, res.stderr)
	}
}

func TestMainLocalValueFlagsConsumedByGlobalPreScan(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	var findBody, previewBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/find":
			_ = json.NewDecoder(r.Body).Decode(&findBody)
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprint(w, `{"hits":[]}`)
		case "/v1/gateway/preview":
			_ = json.NewDecoder(r.Body).Decode(&previewBody)
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprint(w, `{"matched":false}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "http://")

	// `--json` is the value of --type, not a global flag.
	res := runCLI(t, []string{"--tcp-addr", addr, "find", "--type", "--json", "query"}, "", nil)
	if res.code != 0 || res.stderr != "" {
		t.Fatalf("find --type --json query: code=%d stdout=%q stderr=%q", res.code, res.stdout, res.stderr)
	}
	if findBody["type"] != "--json" || findBody["query"] != "query" {
		t.Fatalf("find body = %#v, want type=--json query=query", findBody)
	}
	if !strings.Contains(res.stdout, `"hits":[]`) {
		t.Fatalf("find stdout = %q", res.stdout)
	}

	// `--version` is the value of --model, not a global flag.
	res = runCLI(t, []string{"--tcp-addr", addr, "gateway", "preview", "--model", "--version"}, "", nil)
	if res.code != 0 || res.stderr != "" {
		t.Fatalf("gateway preview --model --version: code=%d stdout=%q stderr=%q", res.code, res.stdout, res.stderr)
	}
	if previewBody["model"] != "--version" {
		t.Fatalf("preview body = %#v, want model=--version", previewBody)
	}
	if strings.Contains(res.stdout, "crabbro ") || strings.Contains(res.stdout, "Usage:") {
		t.Fatalf("gateway preview --model --version triggered global version/help: %q", res.stdout)
	}
}

func TestMainUnknownFlagBypassesRejected(t *testing.T) {
	cases := []struct {
		args    []string
		errCode string
	}{
		{[]string{"scope", "pick", "--bogus"}, "usage.unknown_flag"},
		{[]string{"scope", "off", "--bogus"}, "usage.unknown_flag"},
		{[]string{"plugin", "host", "--bogus"}, "usage.unknown_flag"},
		{[]string{"plugin", "host", "extra"}, "usage.invalid_arguments"},
		{[]string{"mitm", "allow", "add", "--bogus"}, "usage.unknown_flag"},
		{[]string{"mitm", "allow", "remove", "--bogus"}, "usage.unknown_flag"},
		{[]string{"mitm", "deny", "add", "--bogus"}, "usage.unknown_flag"},
		{[]string{"mitm", "deny", "remove", "--bogus"}, "usage.unknown_flag"},
		{[]string{"gateway", "auth", "logout", "--bogus"}, "usage.unknown_flag"},
	}
	for _, tc := range cases {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			res := runCLI(t, tc.args, "", nil)
			if res.code != 2 {
				t.Fatalf("exit = %d, want 2 (stdout=%q stderr=%q)", res.code, res.stdout, res.stderr)
			}
			if res.stderr != "" {
				t.Fatalf("default JSON error wrote stderr: %q", res.stderr)
			}
			env := decodeEnvelope(t, res.stdout)
			if env.Error.Code != tc.errCode || env.Error.ExitCode != 2 {
				t.Fatalf("envelope = %+v, want code=%s", env.Error, tc.errCode)
			}
		})
	}
}

func TestMainEndOfOptionsPreservedForPatternAndScopeArgs(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	var scopeBody map[string]any
	var mitmBody map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/scope":
			_ = json.NewDecoder(r.Body).Decode(&scopeBody)
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprint(w, `{"ok":true}`)
		case "/v1/mitm/allow":
			_ = json.NewDecoder(r.Body).Decode(&mitmBody)
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "http://")

	res := runCLI(t, []string{"--tcp-addr", addr, "scope", "pick", "--", "--bogus"}, "", nil)
	if res.code != 0 {
		t.Fatalf("scope pick -- --bogus: code=%d stdout=%q stderr=%q", res.code, res.stdout, res.stderr)
	}
	expr, _ := scopeBody["expr"].([]any)
	if scopeBody["op"] != "pick" || len(expr) != 1 || expr[0] != "--bogus" {
		t.Fatalf("scope body = %#v", scopeBody)
	}

	res = runCLI(t, []string{"--tcp-addr", addr, "mitm", "allow", "add", "--", "--bogus"}, "", nil)
	if res.code != 0 {
		t.Fatalf("mitm allow add -- --bogus: code=%d stdout=%q stderr=%q", res.code, res.stdout, res.stderr)
	}
	if mitmBody["pattern"] != "--bogus" {
		t.Fatalf("mitm add body = %#v", mitmBody)
	}
}

func TestMainHelpGeneratedSingleSourceAndComplete(t *testing.T) {
	concise := runCLI(t, []string{"-h"}, "", nil)
	detailed := runCLI(t, []string{"--help"}, "", nil)
	for name, res := range map[string]cliResult{"-h": concise, "--help": detailed} {
		if res.code != 0 || res.stderr != "" {
			t.Fatalf("%s exit=%d stderr=%q", name, res.code, res.stderr)
		}
		first := strings.SplitN(res.stdout, "\n", 2)[0]
		if !strings.Contains(first, "default output: JSON") {
			t.Fatalf("%s first line = %q", name, first)
		}
	}
	if !strings.Contains(detailed.stdout, "Global options") || !strings.Contains(detailed.stdout, "Exit codes") {
		t.Fatalf("--help missing detailed sections:\n%s", detailed.stdout)
	}
	if strings.Contains(concise.stdout, "Exit codes") {
		t.Fatalf("-h should be concise, got:\n%s", concise.stdout)
	}
	if len(concise.stdout) >= len(detailed.stdout) {
		t.Fatalf("-h (%d bytes) should be shorter than --help (%d bytes)", len(concise.stdout), len(detailed.stdout))
	}

	paths := [][]string{
		{"status"}, {"doctor"}, {"listen"}, {"requests"}, {"requests", "list"}, {"requests", "search"}, {"requests", "get"}, {"requests", "show"},
		{"rules"}, {"rules", "list"}, {"rules", "diagnose"}, {"rules", "validate"}, {"rules", "migrate"}, {"rules", "preview"}, {"rules", "create"}, {"rules", "from"}, {"rules", "draft"}, {"rules", "get"}, {"rules", "enable"}, {"rules", "disable"}, {"rules", "delete"}, {"rules", "test"}, {"rules", "fixture"}, {"rules", "fixture", "save"}, {"rules", "fixture", "list"}, {"rules", "fixture", "delete"},
		{"mitm"}, {"mitm", "enable"}, {"mitm", "disable"}, {"mitm", "status"}, {"mitm", "cert"}, {"mitm", "install-ca"}, {"mitm", "uninstall-ca"}, {"mitm", "setup-claude"}, {"mitm", "allow"}, {"mitm", "allow", "list"}, {"mitm", "allow", "add"}, {"mitm", "allow", "remove"}, {"mitm", "deny"}, {"mitm", "deny", "list"}, {"mitm", "deny", "add"}, {"mitm", "deny", "remove"},
		{"daemon"}, {"daemon", "start"}, {"daemon", "stop"}, {"daemon", "install-service"}, {"daemon", "uninstall-service"}, {"daemon", "service-status"},
		{"record"}, {"record", "start"}, {"record", "stop"}, {"record", "status"},
		{"find"}, {"verify"}, {"verify", "replay"}, {"decision"}, {"history"}, {"history", "status"}, {"history", "prune"},
		{"plugin"}, {"plugin", "list"}, {"plugin", "install"}, {"plugin", "inspect"}, {"plugin", "enable"}, {"plugin", "disable"}, {"plugin", "uninstall"}, {"plugin", "tools"}, {"plugin", "invoke"}, {"plugin", "instance"}, {"plugin", "instance", "add"}, {"plugin", "instance", "list"}, {"plugin", "instance", "enable"}, {"plugin", "instance", "disable"}, {"plugin", "instance", "remove"}, {"plugin", "host"},
		{"opencode"}, {"opencode", "install"}, {"opencode", "list"}, {"opencode", "inspect"}, {"opencode", "enable"}, {"opencode", "disable"}, {"opencode", "uninstall"}, {"opencode", "models"}, {"opencode", "accounts"},
		{"secrets"}, {"secrets", "list"}, {"secrets", "set"}, {"secrets", "delete"},
		{"gateway"}, {"gateway", "start"}, {"gateway", "stop"}, {"gateway", "status"}, {"gateway", "routes"}, {"gateway", "plans"}, {"gateway", "plans", "show"}, {"gateway", "plans", "set"}, {"gateway", "providers"}, {"gateway", "usage"}, {"gateway", "preview"}, {"gateway", "reload"}, {"gateway", "why"}, {"gateway", "cooldown-clear"}, {"gateway", "client-env"}, {"gateway", "lan"}, {"gateway", "lan", "on"}, {"gateway", "lan", "off"}, {"gateway", "lan", "status"}, {"gateway", "quotas"}, {"gateway", "quotas", "trend"}, {"gateway", "quotas", "refresh"}, {"gateway", "quotas", "reset"}, {"gateway", "quotas", "reset-history"}, {"gateway", "quotas", "reset-guards"}, {"gateway", "quotas", "reset-guards", "list"}, {"gateway", "quotas", "reset-guards", "clear"}, {"gateway", "token"}, {"gateway", "token", "list"}, {"gateway", "token", "show"}, {"gateway", "token", "create"}, {"gateway", "token", "update"}, {"gateway", "token", "enable"}, {"gateway", "token", "disable"}, {"gateway", "token", "rotate"}, {"gateway", "token", "revoke"}, {"gateway", "auth"}, {"gateway", "auth", "providers"}, {"gateway", "auth", "login"}, {"gateway", "auth", "status"}, {"gateway", "auth", "logout"}, {"gateway", "offload"}, {"gateway", "offload", "status"}, {"gateway", "offload", "setup-claude"}, {"gateway", "offload", "enable"}, {"gateway", "offload", "disable"},
		{"sources"}, {"sources", "list"}, {"sources", "get"}, {"scope"}, {"scope", "status"}, {"scope", "pick"}, {"scope", "omit"}, {"scope", "off"}, {"scope", "on"}, {"scope", "reset"}, {"scope", "bypass"},
		{"config"}, {"config", "list"}, {"config", "get"}, {"config", "set"}, {"config", "unset"}, {"config", "path"}, {"config", "status"}, {"config", "draft"}, {"config", "validate"}, {"config", "commit"}, {"config", "discard"},
		{"version"}, {"help"},
	}
	for _, path := range paths {
		n, gotPath, unknown := resolveHelpPath(path)
		if unknown != "" || n == nil || len(gotPath) != len(path) {
			t.Errorf("help path %v not represented in helpTree (unknown=%q matched=%v)", path, unknown, gotPath)
		}
		res := runCLI(t, append([]string{"help"}, path...), "", nil)
		if res.code != 0 || res.stderr != "" {
			t.Errorf("help %v exit=%d stderr=%q", path, res.code, res.stderr)
		}
		if !strings.Contains(res.stdout, "crabbro "+strings.Join(path, " ")) && len(path) > 0 {
			t.Errorf("help %v missing canonical usage:\n%s", path, res.stdout)
		}
	}

	// help --json populates per-command flags.
	res := runCLI(t, []string{"help", "--json"}, "", nil)
	if res.code != 0 || res.stderr != "" {
		t.Fatalf("help --json exit=%d stderr=%q", res.code, res.stderr)
	}
	var rootDoc struct {
		OK   bool `json:"ok"`
		Data struct {
			Commands []struct {
				Path  []string `json:"path"`
				Flags []struct {
					Name        string `json:"name"`
					Description string `json:"description"`
				} `json:"flags"`
			} `json:"commands"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(res.stdout), &rootDoc); err != nil {
		t.Fatalf("help --json not valid JSON: %v\n%s", err, res.stdout)
	}
	if !rootDoc.OK || len(rootDoc.Data.Commands) == 0 {
		t.Fatalf("help --json data = %+v", rootDoc)
	}
	foundStatusFlags := false
	for _, cmd := range rootDoc.Data.Commands {
		if strings.Join(cmd.Path, " ") == "status" {
			for _, f := range cmd.Flags {
				if f.Name == "--pretty" && f.Description != "" {
					foundStatusFlags = true
				}
			}
		}
	}
	if !foundStatusFlags {
		t.Fatalf("help --json status flags missing --pretty description: %s", res.stdout)
	}

	res = runCLI(t, []string{"help", "status", "--json"}, "", nil)
	var nodeDoc struct {
		OK   bool `json:"ok"`
		Data struct {
			Path  []string `json:"path"`
			Flags []struct {
				Name string `json:"name"`
			} `json:"flags"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(res.stdout), &nodeDoc); err != nil {
		t.Fatalf("help status --json not valid JSON: %v\n%s", err, res.stdout)
	}
	if !nodeDoc.OK || len(nodeDoc.Data.Flags) == 0 || nodeDoc.Data.Flags[0].Name != "--pretty" {
		t.Fatalf("help status --json = %+v", nodeDoc)
	}
}

func TestCollectErrorSecretsIncludesTokenFileAndEnvelopeScrubsIt(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := filepath.Join(home, ".crabbro")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	uds := filepath.Join(dir, "proxy.sock")
	token := "file-api-token-super-secret"
	if err := os.WriteFile(filepath.Join(dir, "api.token"), []byte(token+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg := &clientConfig{UDS: uds}
	if got, err := cfg.apiToken(); err != nil || got != token {
		t.Fatalf("apiToken = %q, %v, want file token", got, err)
	}
	secrets := collectErrorSecrets(cfg)
	found := false
	for _, s := range secrets {
		if s == token {
			found = true
		}
	}
	if !found {
		t.Fatalf("collectErrorSecrets = %v, missing token loaded from api.token", secrets)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/find" {
			http.NotFound(w, r)
			return
		}
		if got := r.Header.Get("Authorization"); got != "Bearer "+token {
			t.Errorf("Authorization = %q, want file token", got)
		}
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = fmt.Fprintf(w, `{"error":"upstream rejected token %s"}`, token)
	}))
	defer srv.Close()
	res := runCLI(t, []string{"--tcp-addr", strings.TrimPrefix(srv.URL, "http://"), "find", "query"}, "", nil)
	if res.code != 1 {
		t.Fatalf("exit = %d, want 1 (stdout=%q stderr=%q)", res.code, res.stdout, res.stderr)
	}
	if strings.Contains(res.stdout+res.stderr, token) {
		t.Fatalf("token from api.token leaked in error output: stdout=%q stderr=%q", res.stdout, res.stderr)
	}
	env := decodeEnvelope(t, res.stdout)
	if !strings.Contains(env.Error.Message, scrub.RedactedPlaceholder) {
		t.Fatalf("error message was not scrubbed: %q", env.Error.Message)
	}
}

func TestColorEnabledPrecedence(t *testing.T) {
	var buf bytes.Buffer // non-terminal writer
	envKeys := []string{"NO_COLOR", "CLICOLOR_FORCE", "FORCE_COLOR", "TERM"}
	setEnv := func(t *testing.T, vals map[string]string) {
		t.Helper()
		for _, key := range envKeys {
			t.Setenv(key, vals[key])
		}
	}
	cases := []struct {
		name string
		cfg  clientConfig
		env  map[string]string
		want bool
	}{
		{"auto non-tty", clientConfig{Pretty: true, Color: "auto"}, map[string]string{"TERM": "xterm-256color"}, false},
		{"auto TERM dumb", clientConfig{Pretty: true, Color: "auto"}, map[string]string{"TERM": "dumb"}, false},
		{"auto NO_COLOR", clientConfig{Pretty: true, Color: "auto"}, map[string]string{"NO_COLOR": "1"}, false},
		{"auto NO_COLOR beats FORCE_COLOR", clientConfig{Pretty: true, Color: "auto"}, map[string]string{"NO_COLOR": "1", "FORCE_COLOR": "1"}, false},
		{"auto CLICOLOR_FORCE beats TERM dumb", clientConfig{Pretty: true, Color: "auto"}, map[string]string{"CLICOLOR_FORCE": "1", "TERM": "dumb"}, true},
		{"auto FORCE_COLOR beats TERM dumb", clientConfig{Pretty: true, Color: "auto"}, map[string]string{"FORCE_COLOR": "1", "TERM": "dumb"}, true},
		{"auto FORCE_COLOR nonzero", clientConfig{Pretty: true, Color: "auto"}, map[string]string{"CLICOLOR_FORCE": "0", "FORCE_COLOR": "1", "TERM": "dumb"}, true},
		{"explicit always beats NO_COLOR and TERM dumb", clientConfig{Pretty: true, Color: "always"}, map[string]string{"NO_COLOR": "1", "TERM": "dumb"}, true},
		{"explicit never beats force env", clientConfig{Pretty: true, Color: "never"}, map[string]string{"CLICOLOR_FORCE": "1", "FORCE_COLOR": "1"}, false},
		{"default JSON mode forces off", clientConfig{Color: "always"}, map[string]string{"FORCE_COLOR": "1", "TERM": "xterm"}, false},
		{"explicit JSON mode forces off", clientConfig{JSONExplicit: true, Pretty: true, Color: "always"}, map[string]string{"FORCE_COLOR": "1", "TERM": "xterm"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setEnv(t, tc.env)
			if got := tc.cfg.colorEnabledFor(&buf); got != tc.want {
				t.Fatalf("colorEnabledFor = %v, want %v", got, tc.want)
			}
		})
	}
	setEnv(t, map[string]string{"TERM": "dumb"})
	always := &clientConfig{Pretty: true, Color: "always"}
	if !colorEnabled(always) {
		t.Fatal("colorEnabled(always) = false, want true")
	}
	never := &clientConfig{Pretty: true, Color: "never"}
	if colorEnabled(never) {
		t.Fatal("colorEnabled(never) = true, want false")
	}
}
