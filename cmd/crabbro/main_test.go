package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/lidessen/crabbro/internal/scrub"
	"github.com/lidessen/crabbro/internal/version"
)

type cliResult struct {
	code   int
	stdout string
	stderr string
}

func runCLI(t *testing.T, args []string, stdin string, signals <-chan os.Signal) cliResult {
	t.Helper()
	var out, errBuf bytes.Buffer
	code := Main(args, Deps{
		Stdin:   strings.NewReader(stdin),
		Stdout:  &out,
		Stderr:  &errBuf,
		Signals: signals,
	})
	return cliResult{code: code, stdout: out.String(), stderr: errBuf.String()}
}

type testEnvelope struct {
	OK    bool `json:"ok"`
	Error struct {
		Code     string         `json:"code"`
		Message  string         `json:"message"`
		Hint     string         `json:"hint"`
		Details  map[string]any `json:"details"`
		Recovery *struct {
			Retryable bool    `json:"retryable"`
			Action    string  `json:"action"`
			Command   *string `json:"command"`
		} `json:"recovery"`
		ExitCode int `json:"exit_code"`
	} `json:"error"`
}

func decodeEnvelope(t *testing.T, stdout string) testEnvelope {
	t.Helper()
	var env testEnvelope
	if err := json.Unmarshal([]byte(stdout), &env); err != nil {
		t.Fatalf("stdout is not a valid JSON error envelope: %v\n%s", err, stdout)
	}
	if env.OK {
		t.Fatalf("error envelope must have ok=false: %s", stdout)
	}
	if env.Error.Code == "" || env.Error.Message == "" {
		t.Fatalf("error envelope missing code/message: %s", stdout)
	}
	return env
}

func TestMainVersionAndHelp(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Run("version flag and command", func(t *testing.T) {
		for _, args := range [][]string{{"--version"}, {"version"}} {
			res := runCLI(t, args, "", nil)
			if res.code != 0 {
				t.Fatalf("%v exit = %d, stderr = %q", args, res.code, res.stderr)
			}
			if !strings.Contains(res.stdout, version.Version) {
				t.Fatalf("%v stdout = %q, want version %q", args, res.stdout, version.Version)
			}
			if strings.Contains(res.stdout+res.stderr, "flag: help requested") {
				t.Fatalf("%v leaked flag help error", args)
			}
		}
		res := runCLI(t, []string{"--json", "--version"}, "", nil)
		if res.code != 0 {
			t.Fatalf("--json --version exit = %d", res.code)
		}
		var doc struct {
			OK   bool `json:"ok"`
			Data struct {
				Name    string `json:"name"`
				Version string `json:"version"`
			} `json:"data"`
		}
		if err := json.Unmarshal([]byte(res.stdout), &doc); err != nil {
			t.Fatalf("--json --version output is not JSON: %v\n%s", err, res.stdout)
		}
		if !doc.OK || doc.Data.Name != "crabbro" || doc.Data.Version != version.Version {
			t.Fatalf("unexpected version JSON: %+v", doc)
		}
	})

	t.Run("-v is not version", func(t *testing.T) {
		res := runCLI(t, []string{"-v"}, "", nil)
		if res.code != 2 {
			t.Fatalf("-v exit = %d, want 2", res.code)
		}
		if res.stderr != "" {
			t.Fatalf("-v default JSON error wrote stderr: %q", res.stderr)
		}
		env := decodeEnvelope(t, res.stdout)
		if env.Error.Code != "usage.unknown_flag" || env.Error.ExitCode != 2 {
			t.Fatalf("-v envelope = %+v", env.Error)
		}
		res = runCLI(t, []string{"--pretty", "-v"}, "", nil)
		if res.code != 2 || res.stdout != "" || !strings.Contains(res.stderr, "error:") {
			t.Fatalf("--pretty -v = code=%d stdout=%q stderr=%q", res.code, res.stdout, res.stderr)
		}
	})

	t.Run("root help states default mode on first line", func(t *testing.T) {
		for _, args := range [][]string{{}, {"help"}, {"--help"}, {"-h"}} {
			res := runCLI(t, args, "", nil)
			if res.code != 0 {
				t.Fatalf("%v exit = %d", args, res.code)
			}
			first := strings.SplitN(res.stdout, "\n", 2)[0]
			if !strings.Contains(first, "default output: JSON") {
				t.Fatalf("%v first line = %q, want explicit default output mode", args, first)
			}
			if !strings.Contains(res.stdout, "Usage: crabbro <command>") {
				t.Fatalf("%v root help missing usage line", args)
			}
		}
		res := runCLI(t, []string{"--json"}, "", nil)
		if res.code != 0 || !json.Valid([]byte(res.stdout)) {
			t.Fatalf("--json with no command should emit valid JSON help: exit=%d stdout=%q", res.code, res.stdout)
		}
	})

	t.Run("subcommand help exits zero", func(t *testing.T) {
		cases := []struct {
			args []string
			want string
		}{
			{[]string{"help", "status"}, "Usage: crabbro status"},
			{[]string{"status", "--help"}, "Usage: crabbro status"},
			{[]string{"status", "-h"}, "Usage: crabbro status"},
			{[]string{"--help", "gateway", "quotas"}, "crabbro gateway quotas"},
			{[]string{"gateway", "quotas", "--help"}, "crabbro gateway quotas"},
			{[]string{"help", "config", "draft"}, "crabbro config draft"},
			{[]string{"help", "gateway", "quotas", "reset"}, "crabbro gateway quotas reset"},
			{[]string{"help", "scope", "pick"}, "crabbro scope pick"},
		}
		for _, tc := range cases {
			res := runCLI(t, tc.args, "", nil)
			if res.code != 0 {
				t.Fatalf("%v exit = %d, stderr = %q", tc.args, res.code, res.stderr)
			}
			if strings.Contains(res.stdout+res.stderr, "flag: help requested") {
				t.Fatalf("%v leaked flag: help requested", tc.args)
			}
			if !strings.Contains(res.stdout, tc.want) {
				t.Fatalf("%v stdout missing %q:\n%s", tc.args, tc.want, res.stdout)
			}
			if res.stderr != "" {
				t.Fatalf("%v wrote help to stderr: %q", tc.args, res.stderr)
			}
		}
	})

	t.Run("help --json returns valid JSON", func(t *testing.T) {
		res := runCLI(t, []string{"--json", "help"}, "", nil)
		if res.code != 0 {
			t.Fatalf("--json help exit = %d, stderr = %q", res.code, res.stderr)
		}
		var doc struct {
			OK   bool `json:"ok"`
			Data struct {
				SchemaVersion int      `json:"schema_version"`
				Name          string   `json:"name"`
				Commands      []any    `json:"commands"`
				GlobalFlags   []string `json:"global_flags"`
			} `json:"data"`
		}
		if err := json.Unmarshal([]byte(res.stdout), &doc); err != nil {
			t.Fatalf("--json help is not JSON: %v\n%s", err, res.stdout)
		}
		if !doc.OK || doc.Data.Name != "crabbro" || doc.Data.SchemaVersion != 1 || len(doc.Data.Commands) == 0 {
			t.Fatalf("unexpected help JSON: %+v", doc)
		}
	})

	t.Run("unknown help target is usage error", func(t *testing.T) {
		res := runCLI(t, []string{"help", "bogus"}, "", nil)
		if res.code != 2 {
			t.Fatalf("help bogus exit = %d, want 2", res.code)
		}
		res = runCLI(t, []string{"version", "extra"}, "", nil)
		if res.code != 2 {
			t.Fatalf("version extra exit = %d, want 2", res.code)
		}
	})
}

func TestMainGlobalFlagsBeforeAndAfterSubcommand(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/status" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(`{"version":"9.9.9","pid":42,"uptimeSeconds":5,"proxyAddr":"127.0.0.1:23880","requestCount":1,"ruleCount":2}`))
	}))
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "http://")

	jsonCases := [][]string{
		{"--tcp-addr", addr, "status"},
		{"status", "--tcp-addr", addr},
		{"--tcp-addr=" + addr, "status"},
		{"--json", "--pretty", "--tcp-addr", addr, "status"},
		{"--tcp-addr", addr, "status", "--pretty", "--json"},
		{"--color", "never", "--no-interactive", "--tcp-addr", addr, "status"},
		{"--tcp-addr", addr, "--color=always", "status", "--no-interactive"},
	}
	for _, args := range jsonCases {
		res := runCLI(t, args, "", nil)
		if res.code != 0 {
			t.Fatalf("%v exit = %d, stderr = %q", args, res.code, res.stderr)
		}
		if !json.Valid([]byte(res.stdout)) {
			t.Fatalf("%v stdout is not valid JSON: %q", args, res.stdout)
		}
		if strings.Contains(res.stdout, "Version:") {
			t.Fatalf("%v unexpectedly rendered pretty output", args)
		}
		if !strings.Contains(res.stdout, `"version": "9.9.9"`) && !strings.Contains(res.stdout, `"version":"9.9.9"`) {
			t.Fatalf("%v stdout missing server version: %q", args, res.stdout)
		}
	}

	prettyCases := [][]string{
		{"--pretty", "--tcp-addr", addr, "status"},
		{"status", "--pretty", "--tcp-addr", addr},
		{"--tcp-addr", addr, "--pretty", "status"},
	}
	for _, args := range prettyCases {
		res := runCLI(t, args, "", nil)
		if res.code != 0 {
			t.Fatalf("%v exit = %d, stderr = %q", args, res.code, res.stderr)
		}
		if !strings.Contains(res.stdout, "Version:       9.9.9") {
			t.Fatalf("%v did not render pretty output: %q", args, res.stdout)
		}
	}

	t.Run("value of a global flag is not re-scanned as another global", func(t *testing.T) {
		res := runCLI(t, []string{"--pretty", "status", "--uds-path", "--json", "--tcp-addr", addr}, "", nil)
		if res.code != 1 {
			t.Fatalf("explicit empty-ish uds path exit = %d, want 1 (runtime failure), stdout=%q stderr=%q", res.code, res.stdout, res.stderr)
		}
		if res.stdout != "" {
			res = runCLI(t, []string{"--pretty", "status", "--uds-path", "--json", "--tcp-addr", addr}, "", nil)
		}
		if res.stdout != "" {
			t.Fatalf("--json used as --uds-path value must not enable JSON mode: %q", res.stdout)
		}
		if !strings.Contains(res.stderr, "error:") {
			t.Fatalf("expected plain stderr error, got %q", res.stderr)
		}
	})

	t.Run("invalid color is usage error", func(t *testing.T) {
		res := runCLI(t, []string{"--json", "--color", "rainbow", "version"}, "", nil)
		if res.code != 2 {
			t.Fatalf("invalid color exit = %d, want 2", res.code)
		}
		env := decodeEnvelope(t, res.stdout)
		if env.Error.Code != "usage.invalid_value" || env.Error.ExitCode != 2 {
			t.Fatalf("unexpected envelope: %+v", env.Error)
		}
	})
}

func TestMainExitCodesAndErrorEnvelope(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Run("unknown command default JSON and pretty human mode", func(t *testing.T) {
		res := runCLI(t, []string{"bogus"}, "", nil)
		if res.code != 2 {
			t.Fatalf("exit = %d, want 2", res.code)
		}
		if res.stderr != "" {
			t.Fatalf("default JSON error wrote stderr: %q", res.stderr)
		}
		env := decodeEnvelope(t, res.stdout)
		if env.Error.Code != "usage.unknown_command" || env.Error.ExitCode != 2 {
			t.Fatalf("default envelope = %+v", env.Error)
		}
		res = runCLI(t, []string{"--pretty", "bogus"}, "", nil)
		if res.code != 2 {
			t.Fatalf("pretty exit = %d, want 2", res.code)
		}
		if res.stdout != "" {
			t.Fatalf("human-mode error wrote stdout: %q", res.stdout)
		}
		if !strings.Contains(res.stderr, "error:") || !strings.Contains(res.stderr, "hint:") {
			t.Fatalf("stderr missing error/hint: %q", res.stderr)
		}
	})

	t.Run("json error envelope for unknown command before or after", func(t *testing.T) {
		for _, args := range [][]string{{"--json", "bogus"}, {"bogus", "--json"}} {
			res := runCLI(t, args, "", nil)
			if res.code != 2 {
				t.Fatalf("%v exit = %d, want 2", args, res.code)
			}
			if res.stderr != "" {
				t.Fatalf("%v json mode wrote stderr: %q", args, res.stderr)
			}
			env := decodeEnvelope(t, res.stdout)
			if env.Error.Code != "usage.unknown_command" || env.Error.ExitCode != 2 {
				t.Fatalf("%v envelope = %+v", args, env.Error)
			}
			if env.Error.Hint == "" || env.Error.Recovery == nil {
				t.Fatalf("%v envelope missing hint/recovery: %+v", args, env.Error)
			}
			if env.Error.Recovery.Action != "fix_arguments" || env.Error.Recovery.Retryable || env.Error.Recovery.Command == nil {
				t.Fatalf("%v recovery = %+v", args, env.Error.Recovery)
			}
			if got := env.Error.Details["command"]; got != "bogus" {
				t.Fatalf("%v details.command = %v", args, got)
			}
		}
	})

	t.Run("unknown flag is usage error with consistent envelope", func(t *testing.T) {
		for _, args := range [][]string{
			{"--json", "status", "--bogus"},
			{"--json", "config", "list", "--bogus"},
			{"--json", "rules", "diagnose", "--bogus"},
			{"--json", "mitm", "status", "--bogus"},
			{"--json", "record", "start", "--bogus"},
		} {
			res := runCLI(t, args, "", nil)
			if res.code != 2 {
				t.Fatalf("%v exit = %d, want 2 (stderr=%q)", args, res.code, res.stderr)
			}
			env := decodeEnvelope(t, res.stdout)
			if env.Error.Code != "usage.unknown_flag" || env.Error.ExitCode != 2 {
				t.Fatalf("%v envelope = %+v", args, env.Error)
			}
		}
	})

	t.Run("unknown subcommand in group is usage error", func(t *testing.T) {
		for _, args := range [][]string{
			{"--json", "mitm", "fly"},
			{"--json", "config", "bogus"},
			{"--json", "gateway", "bogus"},
			{"--json", "daemon", "bogus"},
			{"--json", "secrets", "bogus"},
		} {
			res := runCLI(t, args, "", nil)
			if res.code != 2 {
				t.Fatalf("%v exit = %d, want 2 (stderr=%q)", args, res.code, res.stderr)
			}
			env := decodeEnvelope(t, res.stdout)
			if env.Error.Code != "usage.unknown_command" || env.Error.ExitCode != 2 {
				t.Fatalf("%v envelope = %+v", args, env.Error)
			}
		}
	})

	t.Run("missing argument is usage error", func(t *testing.T) {
		for _, args := range [][]string{
			{"--json", "requests", "get"},
			{"--json", "rules", "get"},
			{"--json", "config", "validate"},
			{"--json", "mitm", "allow", "add"},
		} {
			res := runCLI(t, args, "", nil)
			if res.code != 2 {
				t.Fatalf("%v exit = %d, want 2 (stderr=%q)", args, res.code, res.stderr)
			}
			env := decodeEnvelope(t, res.stdout)
			if env.Error.ExitCode != 2 || !strings.HasPrefix(env.Error.Code, "usage.") {
				t.Fatalf("%v envelope = %+v", args, env.Error)
			}
		}
	})

	t.Run("runtime failure is exit 1", func(t *testing.T) {
		for _, args := range [][]string{{"--tcp-addr", "127.0.0.1:1", "status"}, {"--json", "--tcp-addr", "127.0.0.1:1", "status"}} {
			res := runCLI(t, args, "", nil)
			if res.code != 1 {
				t.Fatalf("%v exit = %d, want 1 (stdout=%q stderr=%q)", args, res.code, res.stdout, res.stderr)
			}
			if res.stderr != "" {
				t.Fatalf("%v machine error wrote stderr: %q", args, res.stderr)
			}
			env := decodeEnvelope(t, res.stdout)
			if env.Error.Code != "runtime.error" || env.Error.ExitCode != 1 {
				t.Fatalf("%v runtime envelope = %+v", args, env.Error)
			}
		}
		res := runCLI(t, []string{"--pretty", "--tcp-addr", "127.0.0.1:1", "status"}, "", nil)
		if res.code != 1 || res.stdout != "" || !strings.Contains(res.stderr, "error:") {
			t.Fatalf("pretty runtime failure = code=%d stdout=%q stderr=%q", res.code, res.stdout, res.stderr)
		}
	})

	t.Run("-- terminates global flag scanning", func(t *testing.T) {
		res := runCLI(t, []string{"--pretty", "--", "--json"}, "", nil)
		if res.code != 2 {
			t.Fatalf("-- --json exit = %d, want 2", res.code)
		}
		if strings.TrimSpace(res.stdout) != "" {
			t.Fatalf("--json after -- must not enable JSON output: %q", res.stdout)
		}
		if !strings.Contains(res.stderr, "flag provided but not defined") {
			t.Fatalf("expected plain flag error on stderr: %q", res.stderr)
		}
	})
}

func TestMainRejectsUnknownFlagsAcrossCommands(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cases := [][]string{
		{"status", "--bogus"},
		{"record", "start", "--bogus"},
		{"find", "--bogus"},
		{"verify", "replay", "--bogus"},
		{"mitm", "status", "--bogus"},
		{"mitm", "cert", "--bogus"},
		{"mitm", "enable", "--bogus"},
		{"mitm", "allow", "list", "--bogus"},
		{"mitm", "allow", "add", "example.com", "--bogus"},
		{"rules", "list", "--bogus"},
		{"rules", "get", "id", "--bogus"},
		{"rules", "test", "file.yaml", "--fixture", "f", "--bogus"},
		{"rules", "create", "file.yaml", "--priority", "not-a-number"},
		{"rules", "from", "id", "--bogus"},
		{"rules", "draft", "text", "--bogus"},
		{"rules", "migrate", "file.js", "--bogus"},
		{"rules", "preview", "--bogus"},
		{"rules", "fixture", "list", "--bogus"},
		{"config", "list", "--bogus"},
		{"config", "get", "gateway.listen_addr", "--bogus"},
		{"config", "set", "gateway.listen_addr", "0.0.0.0:1", "--bogus"},
		{"config", "status", "--bogus"},
		{"config", "validate", "id", "--bogus"},
		{"config", "draft", "nonexistent.yaml", "--bogus"},
		{"requests", "list", "--bogus"},
		{"requests", "get", "--bogus"},
		{"secrets", "list", "--bogus"},
		{"plugin", "list", "--bogus"},
		{"opencode", "list", "--bogus"},
		{"gateway", "status", "--bogus"},
		{"gateway", "quotas", "--bogus"},
		{"gateway", "token", "list", "--bogus"},
		{"gateway", "offload", "status", "--bogus"},
		{"gateway", "lan", "status", "--bogus"},
		{"daemon", "start", "--bogus"},
		{"daemon", "stop", "--bogus"},
		{"sources", "list", "--bogus"},
		{"scope", "status", "--bogus"},
	}
	for _, args := range cases {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			full := append([]string{"--json"}, args...)
			res := runCLI(t, full, "", nil)
			if res.code != 2 {
				t.Fatalf("exit = %d, want 2 (stdout=%q stderr=%q)", res.code, res.stdout, res.stderr)
			}
			env := decodeEnvelope(t, res.stdout)
			if env.Error.ExitCode != 2 {
				t.Fatalf("envelope exit_code = %d, want 2", env.Error.ExitCode)
			}
			if !strings.HasPrefix(env.Error.Code, "usage.") {
				t.Fatalf("envelope code = %q, want usage.*", env.Error.Code)
			}
		})
	}
}

func TestMainValidationRunsBeforeConfigAndFileReads(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Run("daemon start validates argv before loading config", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(":\nnot: [valid\n"), 0600); err != nil {
			t.Fatal(err)
		}
		sock := filepath.Join(dir, "proxy.sock")
		res := runCLI(t, []string{"--json", "--uds-path", sock, "daemon", "start", "--bogus"}, "", nil)
		if res.code != 2 {
			t.Fatalf("exit = %d, want 2 (stdout=%q stderr=%q)", res.code, res.stdout, res.stderr)
		}
		env := decodeEnvelope(t, res.stdout)
		if env.Error.Code != "usage.unknown_flag" {
			t.Fatalf("code = %q, want usage.unknown_flag (config error must not mask argv error)", env.Error.Code)
		}
		if strings.Contains(env.Error.Message, "config") {
			t.Fatalf("config error masked argv error: %q", env.Error.Message)
		}
	})

	t.Run("config draft validates argv before reading file", func(t *testing.T) {
		dir := t.TempDir()
		missing := filepath.Join(dir, "missing.yaml")
		res := runCLI(t, []string{"--json", "config", "draft", missing, "--bogus"}, "", nil)
		if res.code != 2 {
			t.Fatalf("exit = %d, want 2 (stdout=%q stderr=%q)", res.code, res.stdout, res.stderr)
		}
		env := decodeEnvelope(t, res.stdout)
		if env.Error.Code != "usage.unknown_flag" {
			t.Fatalf("code = %q, want usage.unknown_flag", env.Error.Code)
		}
		if strings.Contains(strings.ToLower(env.Error.Message), "no such file") {
			t.Fatalf("file read error masked argv error: %q", env.Error.Message)
		}

		// With valid argv, the missing file is a runtime (exit 1) error.
		res = runCLI(t, []string{"--json", "config", "draft", missing}, "", nil)
		if res.code != 1 {
			t.Fatalf("valid argv missing file exit = %d, want 1", res.code)
		}
		env = decodeEnvelope(t, res.stdout)
		if env.Error.Code != "runtime.error" || env.Error.ExitCode != 1 {
			t.Fatalf("unexpected envelope: %+v", env.Error)
		}
	})
}

func TestMainMitmAndDoctorFailuresDoNotExitZero(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Run("mitm uninstall-ca fails closed without confirmation", func(t *testing.T) {
		t.Setenv("HOME", t.TempDir())
		res := runCLI(t, []string{"--json", "mitm", "uninstall-ca"}, "y\n", nil)
		if res.code != 2 {
			t.Fatalf("exit = %d, want 2 (stdout=%q stderr=%q)", res.code, res.stdout, res.stderr)
		}
		env := decodeEnvelope(t, res.stdout)
		if env.Error.Code != "confirmation_required" || env.Error.ExitCode != 2 {
			t.Fatalf("unexpected envelope: %+v", env.Error)
		}
	})

	t.Run("mitm install-ca reports download failure", func(t *testing.T) {
		t.Setenv("HOME", t.TempDir())
		setupMitmSeams(t, 0, nil)
		res := runCLI(t, []string{"--json", "--tcp-addr", "127.0.0.1:1", "mitm", "install-ca", "--yes"}, "", nil)
		if res.code != 1 {
			t.Fatalf("exit = %d, want 1 (stdout=%q stderr=%q)", res.code, res.stdout, res.stderr)
		}
		env := decodeEnvelope(t, res.stdout)
		if env.Error.ExitCode != 1 || !strings.Contains(env.Error.Message, "cannot reach daemon") {
			t.Fatalf("unexpected envelope: %+v", env.Error)
		}
	})

	t.Run("doctor --fix returns failure when issues remain", func(t *testing.T) {
		res := runCLI(t, []string{"--json", "--tcp-addr", "127.0.0.1:1", "doctor", "--fix"}, "", nil)
		if res.code != 1 {
			t.Fatalf("exit = %d, want 1 (stdout=%q stderr=%q)", res.code, res.stdout, res.stderr)
		}
		env := decodeEnvelope(t, res.stdout)
		if env.Error.Code != "doctor.fix_failed" || env.Error.ExitCode != 1 {
			t.Fatalf("unexpected envelope: %+v", env.Error)
		}
		if env.Error.Details == nil {
			t.Fatalf("doctor --fix failure should retain diagnostic details")
		}
	})
}

// newSSEHoldServer starts a control API stub whose /v1/events stream stays
// open until the client disconnects. The returned ready channel closes when
// the subscription request arrives. It lets listen tests exercise signal
// interruption while the stream is live.
func newSSEHoldServer(t *testing.T) (addr string, ready <-chan struct{}) {
	t.Helper()
	hit := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/events" {
			http.NotFound(w, r)
			return
		}
		select {
		case <-hit:
		default:
			close(hit)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		<-r.Context().Done()
	}))
	t.Cleanup(srv.Close)
	return strings.TrimPrefix(srv.URL, "http://"), hit
}

func TestMainListenSignalExitCodes(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	runSignal := func(t *testing.T, sig os.Signal) cliResult {
		t.Helper()
		addr, ready := newSSEHoldServer(t)
		sigCh := make(chan os.Signal, 1)
		go func() {
			select {
			case <-ready:
			case <-time.After(2 * time.Second):
			}
			sigCh <- sig
		}()
		done := make(chan cliResult, 1)
		go func() {
			var out, errBuf bytes.Buffer
			code := Main([]string{"--tcp-addr", addr, "listen"}, Deps{
				Stdin:   strings.NewReader(""),
				Stdout:  &out,
				Stderr:  &errBuf,
				Signals: sigCh,
			})
			done <- cliResult{code: code, stdout: out.String(), stderr: errBuf.String()}
		}()
		select {
		case res := <-done:
			return res
		case <-time.After(5 * time.Second):
			t.Fatal("listen did not exit after signal")
			return cliResult{}
		}
	}

	for _, tc := range []struct {
		sig  os.Signal
		code int
	}{
		{os.Interrupt, 130},
		{syscall.SIGTERM, 143},
	} {
		res := runSignal(t, tc.sig)
		if res.code != tc.code {
			t.Fatalf("%v exit = %d, want %d (stdout=%q stderr=%q)", tc.sig, res.code, tc.code, res.stdout, res.stderr)
		}
		if res.stderr != "" {
			t.Fatalf("%v default listen termination wrote stderr: %q", tc.sig, res.stderr)
		}
		lines := strings.Split(strings.TrimSpace(res.stdout), "\n")
		last := lines[len(lines)-1]
		var rec struct {
			Type  string `json:"type"`
			OK    bool   `json:"ok"`
			Error struct {
				Code     string `json:"code"`
				ExitCode int    `json:"exit_code"`
			} `json:"error"`
		}
		if err := json.Unmarshal([]byte(last), &rec); err != nil {
			t.Fatalf("%v termination record is not valid JSON: %v\n%s", tc.sig, err, res.stdout)
		}
		if rec.Type != "error" || rec.OK || rec.Error.Code != "interrupted" || rec.Error.ExitCode != tc.code {
			t.Fatalf("%v unexpected termination record: %+v", tc.sig, rec)
		}
	}
}

func TestMainListenJSONSignalTerminationRecord(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	addr, ready := newSSEHoldServer(t)
	sigCh := make(chan os.Signal, 1)
	done := make(chan cliResult, 1)
	go func() {
		var out, errBuf bytes.Buffer
		code := Main([]string{"--json", "--tcp-addr", addr, "listen"}, Deps{
			Stdin:   strings.NewReader(""),
			Stdout:  &out,
			Stderr:  &errBuf,
			Signals: sigCh,
		})
		done <- cliResult{code: code, stdout: out.String(), stderr: errBuf.String()}
	}()
	select {
	case <-ready:
	case <-time.After(2 * time.Second):
		t.Fatal("listen did not subscribe")
	}
	sigCh <- os.Interrupt
	select {
	case res := <-done:
		if res.code != 130 {
			t.Fatalf("exit = %d, want 130", res.code)
		}
		lines := strings.Split(strings.TrimSpace(res.stdout), "\n")
		last := lines[len(lines)-1]
		var rec struct {
			Type  string `json:"type"`
			OK    bool   `json:"ok"`
			Error struct {
				Code     string `json:"code"`
				ExitCode int    `json:"exit_code"`
			} `json:"error"`
		}
		if err := json.Unmarshal([]byte(last), &rec); err != nil {
			t.Fatalf("termination record is not valid JSON: %v\n%s", err, res.stdout)
		}
		if rec.Type != "error" || rec.OK || rec.Error.Code != "interrupted" || rec.Error.ExitCode != 130 {
			t.Fatalf("unexpected termination record: %+v", rec)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("listen --json did not exit after signal")
	}
}

func TestMainListenNeverReportsRejectedStreamAsSuccess(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, status := range []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusInternalServerError} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(status)
				_, _ = io.WriteString(w, `{"error":{"code":"REJECTED","message":"stream rejected"}}`)
			}))
			defer srv.Close()
			addr := strings.TrimPrefix(srv.URL, "http://")
			res := runCLI(t, []string{"--tcp-addr", addr, "listen"}, "", nil)
			if res.code == 0 {
				t.Fatalf("rejected stream exit = 0, stdout=%q", res.stdout)
			}
			if res.stderr != "" {
				t.Fatalf("machine listen error wrote stderr: %q", res.stderr)
			}
			lines := strings.Split(strings.TrimSpace(res.stdout), "\n")
			last := lines[len(lines)-1]
			var rec struct {
				Type  string `json:"type"`
				OK    bool   `json:"ok"`
				Error struct {
					Code     string `json:"code"`
					Message  string `json:"message"`
					ExitCode int    `json:"exit_code"`
				} `json:"error"`
			}
			if err := json.Unmarshal([]byte(last), &rec); err != nil {
				t.Fatalf("terminal record is not valid NDJSON: %v\n%s", err, res.stdout)
			}
			if rec.Type != "error" || rec.OK || rec.Error.Code == "" || rec.Error.Message == "" || rec.Error.ExitCode == 0 {
				t.Fatalf("unexpected terminal error record: %+v", rec)
			}
			if strings.Contains(res.stdout, `"type":"result"`) {
				t.Fatalf("rejected stream emitted a success result: %q", res.stdout)
			}
		})
	}
}

func TestMainListenFailurePathsEmitNDJSONError(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	assertListenError := func(t *testing.T, res cliResult) {
		t.Helper()
		if res.code == 0 {
			t.Fatalf("listen failure exited 0: stdout=%q stderr=%q", res.stdout, res.stderr)
		}
		if res.stderr != "" {
			t.Fatalf("machine listen failure wrote stderr: %q", res.stderr)
		}
		line := strings.TrimSpace(res.stdout)
		if line == "" {
			t.Fatal("listen failure emitted no terminal record")
		}
		var rec struct {
			Type  string `json:"type"`
			OK    bool   `json:"ok"`
			Error struct {
				Code     string `json:"code"`
				Message  string `json:"message"`
				ExitCode int    `json:"exit_code"`
			} `json:"error"`
		}
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("terminal record is not valid NDJSON: %v\n%s", err, res.stdout)
		}
		if rec.Type != "error" || rec.OK || rec.Error.Message == "" || rec.Error.ExitCode != res.code {
			t.Fatalf("unexpected terminal error record: %+v (exit=%d)", rec, res.code)
		}
	}

	t.Run("daemon unreachable", func(t *testing.T) {
		res := runCLI(t, []string{"--tcp-addr", "127.0.0.1:1", "listen"}, "", nil)
		assertListenError(t, res)
	})

	t.Run("token file permissions", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "api.token")
		if err := os.WriteFile(path, []byte("secret-token-value"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, 0o644); err != nil {
			t.Fatal(err)
		}
		res := runCLI(t, []string{"--api-token-file", path, "--tcp-addr", "127.0.0.1:1", "listen"}, "", nil)
		assertListenError(t, res)
		if strings.Contains(res.stdout, "secret-token-value") {
			t.Fatalf("token leaked in error output: %q", res.stdout)
		}
	})

	t.Run("pretty interrupt keeps stdout data-only", func(t *testing.T) {
		addr, ready := newSSEHoldServer(t)
		sigCh := make(chan os.Signal, 1)
		done := make(chan cliResult, 1)
		go func() {
			var out, errBuf bytes.Buffer
			code := Main([]string{"--pretty", "--tcp-addr", addr, "listen"}, Deps{
				Stdin:   strings.NewReader(""),
				Stdout:  &out,
				Stderr:  &errBuf,
				Signals: sigCh,
			})
			done <- cliResult{code: code, stdout: out.String(), stderr: errBuf.String()}
		}()
		select {
		case <-ready:
		case <-time.After(2 * time.Second):
			t.Fatal("pretty listen did not subscribe")
		}
		sigCh <- os.Interrupt
		select {
		case res := <-done:
			if res.code != 130 {
				t.Fatalf("pretty interrupt exit = %d, want 130", res.code)
			}
			if strings.Contains(res.stdout, `"type":"error"`) || strings.Contains(res.stdout, "\x1b") {
				t.Fatalf("pretty interrupt wrote a machine/control record to stdout: %q", res.stdout)
			}
			if !strings.Contains(res.stderr, "error:") {
				t.Fatalf("pretty interrupt missing stderr diagnostic: %q", res.stderr)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("pretty listen did not exit after signal")
		}
	})
}

func TestErrorEnvelopeScrubsSecrets(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	payload := describeError(errors.New("request failed with token supersecret-value"), 1, []string{"supersecret-value"})
	if strings.Contains(payload.Message, "supersecret-value") {
		t.Fatalf("secret leaked in message: %q", payload.Message)
	}
	if !strings.Contains(payload.Message, scrub.RedactedPlaceholder) {
		t.Fatalf("message was not scrubbed: %q", payload.Message)
	}
}

func TestMainGlobalJSONPropagatesToCommands(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/gateway/plans", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"plans":[]}`))
	})
	mux.HandleFunc("/v1/gateway/tokens", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"tokens":[]}`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "http://")

	for _, args := range [][]string{
		{"--json", "--tcp-addr", addr, "gateway", "quotas"},
		{"--tcp-addr", addr, "gateway", "quotas", "--json"},
		{"--json", "--tcp-addr", addr, "gateway", "token", "list"},
		{"--tcp-addr", addr, "gateway", "token", "list", "--json"},
	} {
		res := runCLI(t, args, "", nil)
		if res.code != 0 {
			t.Fatalf("%v exit = %d, stderr = %q", args, res.code, res.stderr)
		}
		if !json.Valid([]byte(res.stdout)) {
			t.Fatalf("%v stdout is not JSON: %q", args, res.stdout)
		}
	}
}
