package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"
)

func isolateInteractiveHooks(t *testing.T) {
	t.Helper()
	terminalGuard.resetForTest()
	lastSignal.Store(0)
	prevIn, prevErr := gateStdinTTY, gateStderrTTY
	prevOpen, prevFactory := gateTTYOpen, tuiPromptFactory
	t.Cleanup(func() {
		gateStdinTTY, gateStderrTTY = prevIn, prevErr
		gateTTYOpen, tuiPromptFactory = prevOpen, prevFactory
		setCLIGateFlags(false, false)
		lastSignal.Store(0)
		terminalGuard.resetForTest()
	})
	t.Setenv("CI", "")
	t.Setenv("CRABBRO_NO_PROMPT", "")
	setCLIGateFlags(false, false)
}

func TestNonInteractiveGate(t *testing.T) {
	t.Run("interactive terminal allowed", func(t *testing.T) {
		isolateInteractiveHooks(t)
		tuiTestUTF8(t)
		gateStdinTTY = func() bool { return true }
		gateStderrTTY = func() bool { return true }
		if reason := nonInteractiveReason(false); reason != "" {
			t.Fatalf("unexpected gate reason: %q", reason)
		}
	})
	t.Run("--json", func(t *testing.T) {
		isolateInteractiveHooks(t)
		tuiTestUTF8(t)
		gateStdinTTY = func() bool { return true }
		gateStderrTTY = func() bool { return true }
		setCLIGateFlags(true, false)
		if reason := nonInteractiveReason(false); reason == "" || !strings.Contains(reason, "json") {
			t.Fatalf("expected --json gate, got %q", reason)
		}
	})
	t.Run("--no-interactive", func(t *testing.T) {
		isolateInteractiveHooks(t)
		tuiTestUTF8(t)
		gateStdinTTY = func() bool { return true }
		gateStderrTTY = func() bool { return true }
		setCLIGateFlags(false, true)
		if reason := nonInteractiveReason(false); reason == "" {
			t.Fatal("expected --no-interactive gate")
		}
	})
	t.Run("CI non-empty", func(t *testing.T) {
		isolateInteractiveHooks(t)
		tuiTestUTF8(t)
		gateStdinTTY = func() bool { return true }
		gateStderrTTY = func() bool { return true }
		t.Setenv("CI", "1")
		if reason := nonInteractiveReason(false); reason != "CI environment" {
			t.Fatalf("unexpected reason %q", reason)
		}
	})
	t.Run("CRABBRO_NO_PROMPT truthy", func(t *testing.T) {
		isolateInteractiveHooks(t)
		tuiTestUTF8(t)
		gateStdinTTY = func() bool { return true }
		gateStderrTTY = func() bool { return true }
		for _, value := range []string{"1", "true", "yes", "on", "TRUE"} {
			t.Setenv("CRABBRO_NO_PROMPT", value)
			if reason := nonInteractiveReason(false); reason == "" {
				t.Fatalf("expected gate for CRABBRO_NO_PROMPT=%q", value)
			}
		}
		for _, value := range []string{"", "0", "false", "no", "off"} {
			t.Setenv("CRABBRO_NO_PROMPT", value)
			if reason := nonInteractiveReason(false); reason != "" {
				t.Fatalf("unexpected gate for CRABBRO_NO_PROMPT=%q: %s", value, reason)
			}
		}
	})
	t.Run("stderr not a terminal", func(t *testing.T) {
		isolateInteractiveHooks(t)
		tuiTestUTF8(t)
		gateStdinTTY = func() bool { return true }
		gateStderrTTY = func() bool { return false }
		if reason := nonInteractiveReason(false); reason == "" {
			t.Fatal("expected unavailable-terminal gate")
		}
	})
	t.Run("stdin redirected without data channel", func(t *testing.T) {
		isolateInteractiveHooks(t)
		tuiTestUTF8(t)
		gateStdinTTY = func() bool { return false }
		gateStderrTTY = func() bool { return true }
		if reason := nonInteractiveReason(false); reason == "" {
			t.Fatal("expected stdin redirect gate")
		}
	})
	t.Run("stdin redirected with data channel and tty available", func(t *testing.T) {
		isolateInteractiveHooks(t)
		tuiTestUTF8(t)
		gateStdinTTY = func() bool { return false }
		gateStderrTTY = func() bool { return true }
		gateTTYOpen = func() (*os.File, error) {
			return os.CreateTemp(t.TempDir(), "tty")
		}
		if reason := nonInteractiveReason(true); reason != "" {
			t.Fatalf("expected /dev/tty fallback allowed, got %q", reason)
		}
	})
	t.Run("stdin redirected with data channel and no tty", func(t *testing.T) {
		isolateInteractiveHooks(t)
		tuiTestUTF8(t)
		gateStdinTTY = func() bool { return false }
		gateStderrTTY = func() bool { return true }
		gateTTYOpen = func() (*os.File, error) { return nil, errors.New("no tty") }
		if reason := nonInteractiveReason(true); reason == "" {
			t.Fatal("expected gate when /dev/tty is unavailable")
		}
	})
}

func TestScanGlobalGateFlags(t *testing.T) {
	for _, tc := range []struct {
		name       string
		args       []string
		jsonOut    bool
		noInteract bool
	}{
		{"global json before command", []string{"--json", "rules", "delete", "r1"}, true, false},
		{"global json after command", []string{"rules", "delete", "r1", "--json"}, true, false},
		{"json=false", []string{"--json=false", "rules"}, false, false},
		{"no-interactive", []string{"--no-interactive", "rules"}, false, true},
		{"after terminator", []string{"rules", "--", "--json"}, false, false},
		{"value of global flag", []string{"--api-token", "--json", "rules"}, false, false},
		{"account value", []string{"--uds-path", "--no-interactive", "status"}, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			jsonOut, noInteract := scanGlobalGateFlags(tc.args)
			if jsonOut != tc.jsonOut || noInteract != tc.noInteract {
				t.Fatalf("scan(%v) = (%t, %t), want (%t, %t)", tc.args, jsonOut, noInteract, tc.jsonOut, tc.noInteract)
			}
		})
	}
}

func TestRequireConfirmationInteractive(t *testing.T) {
	for _, tc := range []struct {
		name     string
		input    string
		wantErr  bool
		wantCode string
		wantExit int
	}{
		{"explicit yes", "y\r", false, "", 0},
		{"empty defaults to no", "\r", true, "canceled", 1},
		{"explicit no", "n", true, "canceled", 1},
		{"escape cancels", "\x1b", true, "canceled", 1},
		{"ctrl-c interrupts", "\x03", true, "interrupted", 130},
		{"EOF declines", "", true, "canceled", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolateInteractiveHooks(t)
			tuiTestUTF8(t)
			gateStdinTTY = func() bool { return true }
			gateStderrTTY = func() bool { return true }
			ttyOpened := false
			gateTTYOpen = func() (*os.File, error) {
				ttyOpened = true
				return os.CreateTemp(t.TempDir(), "tty")
			}
			var promptOut bytes.Buffer
			tuiPromptFactory = func(ctx context.Context, input io.Reader, out io.Writer) *tuiPrompt {
				return &tuiPrompt{out: &promptOut, start: func() (tuiRead, func() error, error) {
					return tuiTestReader(tc.input), func() error { return nil }, nil
				}}
			}
			err := requireConfirmation(context.Background(), `delete rule "r1"`, false)
			if !ttyOpened {
				t.Fatal("confirmation did not open /dev/tty")
			}
			if tc.wantErr {
				if err == nil {
					t.Fatal("expected decline/cancel error")
				}
				ce := asCLIError(err)
				if ce.Code != tc.wantCode || ce.ExitCode != tc.wantExit {
					t.Fatalf("error = %+v, want code %s exit %d", ce, tc.wantCode, tc.wantExit)
				}
				return
			}
			if err != nil {
				t.Fatalf("expected confirmation, got %v", err)
			}
			if !strings.Contains(promptOut.String(), "Proceed: delete rule \"r1\"?") {
				t.Fatalf("missing confirmation prompt: %q", promptOut.String())
			}
		})
	}
	t.Run("tty unavailable fails closed", func(t *testing.T) {
		isolateInteractiveHooks(t)
		gateStdinTTY = func() bool { return true }
		gateStderrTTY = func() bool { return true }
		gateTTYOpen = func() (*os.File, error) { return nil, errors.New("no tty") }
		err := requireConfirmation(context.Background(), "delete secret \"x\"", false)
		ce := asCLIError(err)
		if ce.Code != "confirmation_required" || ce.ExitCode != 2 {
			t.Fatalf("expected confirmation_required exit 2, got %+v", ce)
		}
	})
	t.Run("yes skips prompt even non-interactive", func(t *testing.T) {
		isolateInteractiveHooks(t)
		t.Setenv("CI", "1")
		if err := requireConfirmation(context.Background(), "delete secret \"x\"", true); err != nil {
			t.Fatal(err)
		}
	})
}

func TestConfirmationRequiredJSONEnvelope(t *testing.T) {
	isolateInteractiveHooks(t)
	setCLIGateFlags(true, false)
	out := captureStdout(func() {
		code := reportCLIError(confirmationRequiredError(`delete rule "r1"`, "stdin is not a terminal"))
		if code != 2 {
			t.Errorf("exit code = %d, want 2", code)
		}
	})
	var envelope struct {
		OK    bool `json:"ok"`
		Error struct {
			Code     string         `json:"code"`
			Message  string         `json:"message"`
			Hint     string         `json:"hint"`
			Details  map[string]any `json:"details"`
			ExitCode int            `json:"exit_code"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(out), &envelope); err != nil {
		t.Fatalf("invalid JSON envelope %q: %v", out, err)
	}
	if envelope.OK || envelope.Error.Code != "confirmation_required" || envelope.Error.ExitCode != 2 {
		t.Fatalf("unexpected envelope: %+v", envelope)
	}
	if envelope.Error.Hint == "" || envelope.Error.Details["reason"] != "stdin is not a terminal" {
		t.Fatalf("missing hint/details: %+v", envelope.Error)
	}
}

func TestReadGatewayAPIKeyRedirectedStdin(t *testing.T) {
	isolateInteractiveHooks(t)
	ttyOpened := false
	gateTTYOpen = func() (*os.File, error) {
		ttyOpened = true
		return os.CreateTemp(t.TempDir(), "tty")
	}
	key, err := readGatewayAPIKey(false, strings.NewReader("synthetic-secret\n"))
	if key != "" {
		t.Fatalf("redirected stdin returned key %q", key)
	}
	ce := asCLIError(err)
	if ce == nil || ce.ExitCode != 2 || !strings.Contains(ce.Hint, "--stdin") {
		t.Fatalf("expected usage error with --stdin hint, got %+v", ce)
	}
	if ttyOpened {
		t.Fatal("readGatewayAPIKey opened /dev/tty with redirected stdin")
	}
	if strings.Contains(err.Error(), "synthetic-secret") {
		t.Fatal("error leaked API key")
	}

	// A real pipe (not just a strings.Reader) is also rejected.
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w.WriteString("piped-secret\n")
	_ = w.Close()
	defer r.Close()
	if _, err := readGatewayAPIKey(false, r); asCLIError(err).ExitCode != 2 {
		t.Fatalf("expected redirected pipe rejection, got %v", err)
	}

	got, err := readGatewayAPIKey(true, strings.NewReader("  explicit-key  \n"))
	if err != nil || got != "explicit-key" {
		t.Fatalf("--stdin read = %q, %v", got, err)
	}
}

func TestProcessSignalRestoresAndMapsExitCode(t *testing.T) {
	isolateInteractiveHooks(t)
	restored := false
	entry := terminalGuard.register(func() error {
		restored = true
		return nil
	})
	if force := processSignal(os.Interrupt, terminalGuard.restoreAll, nil); force {
		t.Fatal("first signal must not force exit")
	}
	if !restored {
		t.Fatal("first signal did not restore terminal guard")
	}
	if signalExitCode() != 130 {
		t.Fatalf("SIGINT exit code = %d, want 130", signalExitCode())
	}
	if code := exitCodeFor(errors.New("canceled")); code != 130 {
		t.Fatalf("exit code after signal = %d, want 130", code)
	}
	if force := processSignal(os.Interrupt, nil, nil); !force {
		t.Fatal("second signal must force exit")
	}
	_ = entry
}

func TestConfirmInteractiveCtrlCExit130(t *testing.T) {
	isolateInteractiveHooks(t)
	tuiTestUTF8(t)
	gateStdinTTY = func() bool { return true }
	gateStderrTTY = func() bool { return true }
	gateTTYOpen = func() (*os.File, error) { return os.CreateTemp(t.TempDir(), "tty") }
	tuiPromptFactory = func(ctx context.Context, input io.Reader, out io.Writer) *tuiPrompt {
		return &tuiPrompt{out: io.Discard, start: func() (tuiRead, func() error, error) {
			return tuiTestReader("\x03"), func() error { return nil }, nil
		}}
	}
	ok, err := confirmInteractive(context.Background(), "Proceed?")
	if ok || err == nil {
		t.Fatalf("ctrl-c confirm = %t, %v", ok, err)
	}
	ce := asCLIError(err)
	if ce == nil || ce.ExitCode != 130 || ce.Code != "interrupted" {
		t.Fatalf("confirmInteractive ctrl-c mapped to %+v", ce)
	}
}

func TestDoctorFixPropagatesConfirmInterrupt(t *testing.T) {
	isolateInteractiveHooks(t)
	tuiTestUTF8(t)
	gateStdinTTY = func() bool { return true }
	gateStderrTTY = func() bool { return true }
	gateTTYOpen = func() (*os.File, error) { return os.CreateTemp(t.TempDir(), "tty") }
	tuiPromptFactory = func(ctx context.Context, input io.Reader, out io.Writer) *tuiPrompt {
		return &tuiPrompt{out: io.Discard, start: func() (tuiRead, func() error, error) {
			return tuiTestReader("\x03"), func() error { return nil }, nil
		}}
	}
	called := false
	s, cfg := newTestServer(map[string]http.HandlerFunc{
		"/v1/mitm/enable": func(w http.ResponseWriter, r *http.Request) {
			called = true
			writeStatus(w, map[string]any{"enabled": true})
		},
	})
	defer s.Close()
	err := runDoctorFixes(cfg, doctorResult{Issues: []string{"CA certificate is installed but MITM is disabled"}})
	ce := asCLIError(err)
	if ce == nil || ce.ExitCode != 130 || ce.Code != "interrupted" {
		t.Fatalf("doctor --fix error = %+v", ce)
	}
	if called {
		t.Fatal("doctor fix enabled MITM after interrupted confirmation")
	}
}

func TestProcessSignalCancelFirstAndBoundedRestore(t *testing.T) {
	isolateInteractiveHooks(t)
	var order []string
	canceled := false
	force := processSignal(syscall.SIGTERM, func() error {
		order = append(order, "restore")
		return nil
	}, func() {
		canceled = true
		order = append(order, "cancel")
	})
	if force {
		t.Fatal("first signal must not force exit")
	}
	if !canceled || strings.Join(order, ",") != "cancel,restore" {
		t.Fatalf("cancel must occur before restore: canceled=%t order=%v", canceled, order)
	}
	if signalExitCode() != 143 {
		t.Fatalf("SIGTERM exit code = %d, want 143", signalExitCode())
	}

	lastSignal.Store(0)
	block := make(chan struct{})
	defer close(block)
	started := time.Now()
	if force := processSignal(os.Interrupt, func() error {
		<-block
		return nil
	}, nil); force {
		t.Fatal("bounded restore must not force exit")
	}
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("blocking restore exceeded bound: %s", elapsed)
	}
	lastSignal.Store(0)
	started = time.Now()
	if force := processSignal(syscall.SIGTERM, nil, nil); force {
		t.Fatal("first signal must return false")
	}
	if force := processSignal(syscall.SIGTERM, nil, nil); !force {
		t.Fatal("second signal must return true")
	}
	if elapsed := time.Since(started); elapsed > 100*time.Millisecond {
		t.Fatalf("second signal processing was slow: %s", elapsed)
	}
}
