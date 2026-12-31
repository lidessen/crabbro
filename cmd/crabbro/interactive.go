package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// Global gate state populated by main's --json / --no-interactive pre-scan and
// global flag parsing.
var (
	cliJSONOutput    bool
	cliNoInteractive bool
	cliFlagsMu       sync.Mutex
)

// rootCtx is canceled by the early signal handler so every interactive read
// loop and long-running command can unwind and restore the terminal.
var rootCtx, rootCancel = context.WithCancel(context.Background())

// lastSignal stores the first terminating signal number, or 0.
var lastSignal atomic.Int32

// Test seams for terminal availability and the interactive prompt factory.
var (
	gateStdinTTY     = func() bool { return tuiIsTerminal(os.Stdin) }
	gateStderrTTY    = func() bool { return tuiIsTerminal(os.Stderr) }
	gateTTYOpen      = func() (*os.File, error) { return os.OpenFile("/dev/tty", os.O_RDWR, 0) }
	tuiPromptFactory = func(ctx context.Context, input io.Reader, out io.Writer) *tuiPrompt {
		return newTUIPrompt(ctx, input, out)
	}
)

// nonInteractiveReason evaluates the unified non-interactive gate. It returns
// a non-empty reason when prompts, wizards, TUI, and /dev/tty fallbacks must
// not be used; an empty string means human interaction is allowed.
//
// consumesStdin says the command declares stdin as a data channel (for example
// secrets set or gateway auth login --stdin). Such commands may still prompt
// on /dev/tty when stdin is redirected, but only if /dev/tty is available.
func nonInteractiveReason(consumesStdin bool) string {
	cliFlagsMu.Lock()
	jsonOut, noInteractive := cliJSONOutput, cliNoInteractive
	cliFlagsMu.Unlock()
	if jsonOut {
		return "--json"
	}
	if noInteractive {
		return "--no-interactive"
	}
	if os.Getenv("CI") != "" {
		return "CI environment"
	}
	if envTruthy("CRABBRO_NO_PROMPT") {
		return "CRABBRO_NO_PROMPT"
	}
	if !gateStderrTTY() {
		return "stderr is not a terminal"
	}
	if !gateStdinTTY() {
		if !consumesStdin {
			return "stdin is not a terminal"
		}
		tty, err := gateTTYOpen()
		if err != nil {
			return "interactive terminal is unavailable"
		}
		_ = tty.Close()
	}
	return ""
}

// isJSONOutput unifies the global --json flag with command-local --json flags.
func isJSONOutput(localJSON bool) bool {
	if localJSON {
		return true
	}
	cliFlagsMu.Lock()
	defer cliFlagsMu.Unlock()
	return cliJSONOutput
}

// isNoInteractive reports whether either the global or local gate flag is set.
func isNoInteractive(local bool) bool {
	if local {
		return true
	}
	cliFlagsMu.Lock()
	defer cliFlagsMu.Unlock()
	return cliNoInteractive
}

func setCLIGateFlags(jsonOut, noInteractive bool) {
	cliFlagsMu.Lock()
	cliJSONOutput = jsonOut
	cliNoInteractive = noInteractive
	cliFlagsMu.Unlock()
}

// scanGlobalGateFlags performs the global --json / --no-interactive pre-scan
// before command dispatch. It stops at "--" and skips values of known global
// value-taking options so an operand is never mistaken for a flag.
func scanGlobalGateFlags(args []string) (jsonOut, noInteractive bool) {
	opts, _, _ := scanGlobals(args)
	return opts.json, opts.noInteractive
}

// installEarlySignalHandler installs SIGINT/SIGTERM handling at startup. The
// first signal restores terminal state and cancels the root context; a second
// signal forces exit with 128+signal.
func installEarlySignalHandler() {
	ch := make(chan os.Signal, 4)
	signal.Notify(ch, os.Interrupt, syscall.SIGTERM)
	go func() {
		for sig := range ch {
			// Handle each signal in its own goroutine so the receive loop is
			// never blocked by terminal restoration; a second signal is read
			// immediately and forces exit.
			go func(sig os.Signal) {
				if processSignal(sig, terminalGuard.restoreAll, rootCancel) {
					// Second signal: immediate exit, exit code still 128+signal.
					os.Exit(128 + signalNumber(sig))
				}
			}(sig)
		}
	}()
}

// processSignal records the signal, restores terminal state, and cancels
// work. It returns true when a terminating signal was already received.
func processSignal(sig os.Signal, restore func() error, cancel context.CancelFunc) bool {
	number := signalNumber(sig)
	previous := lastSignal.Swap(int32(number))
	// Cancel work first so command goroutines, HTTP calls, and prompt reads
	// start unwinding before terminal restoration writes its final bytes.
	if cancel != nil {
		cancel()
	}
	if previous != 0 {
		return true
	}
	if restore != nil {
		// Terminal restoration must never wedge the signal goroutine. Run it
		// asynchronously and wait only a bounded grace period; second signals
		// are handled independently by installEarlySignalHandler.
		done := make(chan struct{})
		go func() {
			_ = restore()
			close(done)
		}()
		timer := time.NewTimer(250 * time.Millisecond)
		select {
		case <-done:
			timer.Stop()
		case <-timer.C:
		}
	}
	return false
}

func signalNumber(sig os.Signal) int {
	if s, ok := sig.(syscall.Signal); ok {
		return int(s)
	}
	if sig == os.Interrupt {
		return 2
	}
	return 15
}

func signalExitCode() int {
	n := lastSignal.Load()
	if n == 0 {
		return 0
	}
	return 128 + int(n)
}

func lastSignalError() *signalError {
	n := lastSignal.Load()
	if n == 0 {
		return nil
	}
	return newSignalError(syscall.Signal(n))
}

// tuiPromptWriter sends interactive prompt chrome to stderr when the command's
// data writer is stdout, keeping stdout clean for piped consumers.
func tuiPromptWriter(fallback io.Writer) io.Writer {
	if file, ok := fallback.(*os.File); ok && file == os.Stdout {
		return os.Stderr
	}
	return fallback
}

// confirmWithTTY opens /dev/tty directly, prompts with default No, and returns
// true only for an explicit affirmative answer. It never reads stdin.
func confirmWithTTY(ctx context.Context, title string) (bool, error) {
	tty, err := gateTTYOpen()
	if err != nil {
		return false, err
	}
	defer tty.Close()
	if err := ctx.Err(); err != nil {
		return false, interruptedCLIError()
	}
	if prompt := tuiPromptFactory(ctx, tty, tty); prompt != nil {
		ok, err := prompt.confirmDecision(title, false)
		if errors.Is(err, io.EOF) {
			return false, nil
		}
		return ok, err
	}
	// Terminal without inline prompt support: plain line prompt on /dev/tty.
	if _, err := fmt.Fprint(tty, title+" [y/N] "); err != nil {
		return false, err
	}
	line, err := readGatewayAuthLine(tty, 64)
	if err != nil && !errors.Is(err, io.EOF) {
		return false, err
	}
	switch strings.ToLower(strings.TrimSpace(string(line))) {
	case "y", "yes":
		return true, nil
	default:
		return false, nil
	}
}

// confirmInteractive prompts on /dev/tty when human interaction is allowed.
// Any gate trigger or /dev/tty failure means "not confirmed".
func confirmInteractive(ctx context.Context, title string) (bool, error) {
	if reason := nonInteractiveReason(false); reason != "" {
		return false, nil
	}
	ok, err := confirmWithTTY(ctx, title)
	if err != nil {
		if errors.Is(err, errTUIInterrupted) || errors.Is(err, context.Canceled) {
			return false, interruptedCLIError()
		}
		if errors.Is(err, errTUICanceled) {
			return false, canceledError(title)
		}
		var ce *cliError
		if errors.As(err, &ce) {
			return false, err
		}
		return false, nil
	}
	return ok, nil
}

// requireConfirmation enforces fail-closed confirmation for destructive
// operations: --yes skips the prompt; otherwise non-interactive invocation
// exits 2 with confirmation_required; interactive humans must explicitly
// confirm on /dev/tty; declining or canceling exits non-zero.
func requireConfirmation(ctx context.Context, action string, yes bool) error {
	if yes {
		return nil
	}
	if reason := nonInteractiveReason(false); reason != "" {
		return confirmationRequiredError(action, reason)
	}
	ok, err := confirmWithTTY(ctx, fmt.Sprintf("Proceed: %s?", action))
	if err != nil {
		if errors.Is(err, errTUIInterrupted) {
			return interruptedCLIError()
		}
		if errors.Is(err, errTUICanceled) {
			return canceledError(action)
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return fmt.Errorf("%s canceled or timed out: %w", action, err)
		}
		var ce *cliError
		if errors.As(err, &ce) {
			return err
		}
		return confirmationRequiredError(action, "interactive terminal unavailable: "+err.Error())
	}
	if !ok {
		return canceledError(action)
	}
	return nil
}

// writeDryRun reports the planned change for --dry-run without side effects.
func writeDryRun(out io.Writer, summary string) error {
	_, err := fmt.Fprintf(out, "dry-run: would %s\n", summary)
	return err
}

// destructiveOptions is the shared --yes/-y and --dry-run/-n flag pair for
// destructive commands.
type destructiveOptions struct {
	Yes           bool
	DryRun        bool
	JSON          bool
	NoInteractive bool
}

type boolFlagSet interface {
	BoolVar(p *bool, name string, value bool, usage string)
}

func addDestructiveFlags(fs boolFlagSet) *destructiveOptions {
	opts := &destructiveOptions{}
	fs.BoolVar(&opts.Yes, "yes", false, "Skip interactive confirmation")
	fs.BoolVar(&opts.Yes, "y", false, "Skip interactive confirmation (shorthand)")
	fs.BoolVar(&opts.DryRun, "dry-run", false, "Report what would change without side effects")
	fs.BoolVar(&opts.DryRun, "n", false, "Report what would change without side effects (shorthand)")
	fs.BoolVar(&opts.NoInteractive, "no-interactive", false, "Disable interactive prompts")
	return opts
}

// addDestructiveJSONFlags also accepts --json for commands without their own
// JSON flag so the global --json flag works before or after the subcommand.
func addDestructiveJSONFlags(fs boolFlagSet) *destructiveOptions {
	opts := addDestructiveFlags(fs)
	fs.BoolVar(&opts.JSON, "json", false, "Emit JSON output")
	return opts
}

// requireConfirmation applies flags that imply the non-interactive gate even
// when the command was invoked directly (outside main's global pre-scan).
func (o *destructiveOptions) requireConfirmation(action string) error {
	if !o.Yes {
		switch {
		case isJSONOutput(o.JSON):
			return confirmationRequiredError(action, "--json")
		case isNoInteractive(o.NoInteractive):
			return confirmationRequiredError(action, "--no-interactive")
		}
	}
	return requireConfirmation(rootCtx, action, o.Yes)
}

func writeJSONEnvelope(out io.Writer, payload any) error {
	enc := json.NewEncoder(out)
	enc.SetEscapeHTML(false)
	return enc.Encode(payload)
}

// writeSuccessJSON emits the standard success envelope used by destructive
// and mutating commands when JSON output is active.
func writeSuccessJSON(out io.Writer, action, target string, data any) error {
	payload := map[string]any{"ok": true, "action": action}
	if target != "" {
		payload["target"] = target
	}
	if data != nil {
		payload["data"] = data
	}
	return writeJSONEnvelope(out, payload)
}

// writeDryRunResult reports a --dry-run plan in human or JSON form without
// performing any side effect.
func writeDryRunResult(out io.Writer, asJSON bool, action, target, summary string) error {
	if asJSON {
		payload := map[string]any{"ok": true, "dryRun": true, "action": action}
		if target != "" {
			payload["target"] = target
		}
		return writeJSONEnvelope(out, payload)
	}
	return writeDryRun(out, summary)
}
