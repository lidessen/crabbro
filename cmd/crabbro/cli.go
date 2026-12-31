package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"

	"github.com/lidessen/crabbro/internal/scrub"
)

// Exit codes are part of the CLI contract.
const (
	exitOK         = 0
	exitRuntime    = 1
	exitUsage      = 2
	exitSIGINTCode = 130
	exitSIGTERM    = 143
)

// Deps carries the process boundaries Main needs. Zero-valued stream fields
// fall back to the current os.Stdin/os.Stdout/os.Stderr at write time, which
// keeps direct command tests that swap os.Stdout working.
type Deps struct {
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer
	// Signals, when non-nil, replaces OS signal notification. Main cancels
	// the run context and records the first signal received.
	Signals <-chan os.Signal
}

// DefaultDeps binds Main to the operating system's process streams and signals.
func DefaultDeps() Deps {
	return Deps{Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr}
}

type streamSet struct {
	in  io.Reader
	out io.Writer
	err io.Writer
}

var activeStreams atomic.Pointer[streamSet]

// mainMu serializes Main invocations so package-level stream overrides and
// signal state are never shared between concurrent calls.
var mainMu sync.Mutex

func cmdStdin() io.Reader {
	if s := activeStreams.Load(); s != nil && s.in != nil {
		return s.in
	}
	return os.Stdin
}

func cmdStdout() io.Writer {
	if s := activeStreams.Load(); s != nil && s.out != nil {
		return s.out
	}
	return os.Stdout
}

func cmdStderr() io.Writer {
	if s := activeStreams.Load(); s != nil && s.err != nil {
		return s.err
	}
	return os.Stderr
}

// cliError is a typed CLI failure with a stable machine code and exit code.
type cliError struct {
	Code     string
	Message  string
	Hint     string
	Details  map[string]any
	Recovery *recoveryHint
	ExitCode int
	Err      error
}

func (e *cliError) Error() string { return e.Message }
func (e *cliError) Unwrap() error { return e.Err }

type recoveryHint struct {
	Retryable bool    `json:"retryable"`
	Action    string  `json:"action"`
	Command   *string `json:"command"`
}

func stringPtr(s string) *string { return &s }

// usageError builds a stage-1 usage error (exit 2).
func usageError(code, message, hint string) *cliError {
	return &cliError{Code: code, Message: message, Hint: hint, ExitCode: exitUsage}
}

func usageErrorf(code, format string, args ...any) *cliError {
	return usageError(code, fmt.Sprintf(format, args...), "Run 'crabbro help' for usage.")
}

// runtimeError builds a runtime failure (exit 1).
func runtimeError(code, message string) *cliError {
	return &cliError{Code: code, Message: message, ExitCode: exitRuntime}
}

// usageErrorFrom wraps flag/argument syntax errors with exit code 2.
func usageErrorFrom(err error) *cliError {
	if err == nil {
		return nil
	}
	return &cliError{Code: "usage.invalid_arguments", Message: err.Error(), ExitCode: exitUsage, Err: err}
}

// usageMessage marks a usage failure with exit code 2.
func usageMessage(message string) *cliError {
	return &cliError{Code: "usage.invalid_arguments", Message: message, ExitCode: exitUsage}
}

// confirmationRequiredError is the fail-closed error for destructive commands
// invoked without --yes in a non-interactive context.
func confirmationRequiredError(action, reason string) error {
	details := map[string]any{"action": action}
	if reason != "" {
		details["reason"] = reason
	}
	return &cliError{
		Code:     "confirmation_required",
		Message:  fmt.Sprintf("%s requires confirmation", action),
		Hint:     "Re-run with --yes (-y) to confirm, or run in an interactive terminal. Use --dry-run (-n) to preview without side effects.",
		Details:  details,
		ExitCode: exitUsage,
	}
}

func canceledError(action string) error {
	return &cliError{
		Code:     "canceled",
		Message:  fmt.Sprintf("%s canceled; no changes were made", action),
		ExitCode: exitRuntime,
	}
}

func interruptedCLIError() *cliError {
	code := signalExitCode()
	if code == 0 {
		code = exitSIGINTCode
	}
	return &cliError{
		Code:     "interrupted",
		Message:  "interrupted",
		Hint:     "No changes were made. Re-run when ready.",
		ExitCode: code,
	}
}

// asCLIError normalizes any error into a cliError with a stable contract.
func asCLIError(err error) *cliError {
	if err == nil {
		return nil
	}
	if sigCode := signalExitCode(); sigCode != 0 {
		return interruptedCLIError()
	}
	var ce *cliError
	if errors.As(err, &ce) {
		if ce.ExitCode == 0 {
			ce.ExitCode = exitRuntime
		}
		if ce.Code == "" {
			ce.Code = "runtime.error"
		}
		return ce
	}
	if errors.Is(err, errTUIInterrupted) {
		return interruptedCLIError()
	}
	if errors.Is(err, errTUICanceled) {
		return &cliError{Code: "canceled", Message: "operation canceled; no changes were made", ExitCode: exitRuntime}
	}
	if errors.Is(err, context.Canceled) {
		return &cliError{Code: "canceled", Message: "operation canceled; no changes were made", ExitCode: exitRuntime}
	}
	return &cliError{Code: "runtime.error", Message: err.Error(), ExitCode: exitRuntime}
}

func exitCodeFor(err error) int {
	if err == nil {
		return exitOK
	}
	if sigCode := signalExitCode(); sigCode != 0 {
		return sigCode
	}
	return asCLIError(err).ExitCode
}

// reportCLIError writes the canonical error output and returns the exit code.
func reportCLIError(err error) int {
	ce := asCLIError(err)
	if ce == nil {
		return exitOK
	}
	code := ce.ExitCode
	if code == 0 {
		code = exitRuntime
	}
	payload := describeError(ce, code, nil)
	cliFlagsMu.Lock()
	jsonOut := cliJSONOutput
	cliFlagsMu.Unlock()
	if jsonOut {
		writeErrorEnvelope(cmdStdout(), payload)
		return code
	}
	fmt.Fprintf(cmdStderr(), "error: %s\n", humanText(payload.Message))
	if payload.Hint != "" {
		fmt.Fprintf(cmdStderr(), "hint: %s\n", humanText(payload.Hint))
	}
	return code
}

// errHelpRequested signals that help was rendered and the command must stop
// successfully without returning a failure envelope.
var errHelpRequested = errors.New("help requested")

// parseFlags parses args for fs. It converts flag parse failures into usage
// errors (exit 2) and renders --help/-h to stdout without an error.
func parseFlags(fs *flag.FlagSet, args []string) error {
	fs.SetOutput(io.Discard)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fs.SetOutput(cmdStdout())
			fs.Usage()
			return errHelpRequested
		}
		return flagUsageError(err)
	}
	return nil
}

// parseNoArgs parses an empty flag set so unknown flags and --help are
// handled consistently, then rejects unexpected positional arguments.
func parseNoArgs(name, usage string, args []string) error {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return usageErrorf("usage.invalid_arguments", "usage: %s", usage)
	}
	return nil
}

// parsePositionals parses flags (allowing them before or after operands) and
// requires exactly want positional arguments.
func parsePositionals(name, usage string, args []string, want int) ([]string, error) {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	if err := parseFlags(fs, reorderFlags(fs, args)); err != nil {
		return nil, err
	}
	if fs.NArg() < want {
		return nil, usageErrorf("usage.missing_argument", "usage: %s", usage)
	}
	if fs.NArg() > want {
		return nil, usageErrorf("usage.invalid_arguments", "unexpected arguments: %s", strings.Join(fs.Args()[want:], " "))
	}
	return fs.Args(), nil
}

func flagUsageError(err error) *cliError {
	msg := err.Error()
	code := "usage.invalid_arguments"
	switch {
	case strings.Contains(msg, "flag provided but not defined"):
		code = "usage.unknown_flag"
	case strings.Contains(msg, "flag needs an argument"):
		code = "usage.missing_flag_value"
	case strings.Contains(msg, "invalid value"):
		code = "usage.invalid_value"
	}
	return usageError(code, msg, "Run 'crabbro help' for usage.")
}

// swallowHelp maps the internal help sentinel back to nil for callers that
// invoke command functions directly instead of through Main.
func swallowHelp(err error) error {
	if errors.Is(err, errHelpRequested) {
		return nil
	}
	return err
}

// signalError carries the 128+signal exit code for signal-interrupted runs.
type signalError struct {
	Signal   os.Signal
	ExitCode int
}

func (e *signalError) Error() string {
	return fmt.Sprintf("interrupted by signal %v", e.Signal)
}

func newSignalError(sig os.Signal) *signalError {
	if s, ok := sig.(syscall.Signal); ok {
		return &signalError{Signal: sig, ExitCode: 128 + int(s)}
	}
	return &signalError{Signal: sig, ExitCode: exitRuntime}
}

// runState holds the active run context and signal bookkeeping for commands.
type runState struct {
	ctx    context.Context
	cancel context.CancelFunc
	mu     sync.Mutex
	sig    os.Signal
}

var activeRun atomic.Pointer[runState]

func currentRun() *runState {
	if r := activeRun.Load(); r != nil {
		return r
	}
	return nil
}

// commandContext returns the run context installed by Main, or a background
// context when a command is invoked directly by a test.
func commandContext() context.Context {
	if r := currentRun(); r != nil {
		return r.ctx
	}
	return rootCtx
}

// commandSignal reports the first signal observed by Main, if any.
func commandSignal() os.Signal {
	if r := currentRun(); r != nil {
		return r.signal()
	}
	return nil
}

func (r *runState) signal() os.Signal {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.sig
}

func (r *runState) record(sig os.Signal) {
	r.mu.Lock()
	if r.sig == nil {
		r.sig = sig
	}
	r.mu.Unlock()
	r.cancel()
}

func installRunState(deps Deps) (restore func()) {
	ctx, cancel := context.WithCancel(context.Background())
	state := &runState{ctx: ctx, cancel: cancel}

	var sigCh <-chan os.Signal
	var owned chan os.Signal
	if deps.Signals != nil {
		sigCh = deps.Signals
	} else {
		owned = make(chan os.Signal, 2)
		signal.Notify(owned, os.Interrupt, syscall.SIGTERM)
		sigCh = owned
	}
	done := make(chan struct{})
	go func() {
		for {
			select {
			case sig, ok := <-sigCh:
				if !ok {
					return
				}
				if sig != nil {
					state.record(sig)
				}
			case <-done:
				return
			case <-ctx.Done():
				return
			}
		}
	}()

	prev := activeRun.Load()
	activeRun.Store(state)
	return func() {
		if owned != nil {
			signal.Stop(owned)
		}
		close(done)
		cancel()
		if prev != nil {
			activeRun.Store(prev)
		} else {
			activeRun.Store(nil)
		}
	}
}

// errorEnvelope is the machine-readable failure contract emitted for --json.
type errorEnvelope struct {
	OK    bool         `json:"ok"`
	Error errorPayload `json:"error"`
}

type errorPayload struct {
	Code     string         `json:"code"`
	Message  string         `json:"message"`
	Hint     string         `json:"hint,omitempty"`
	Details  map[string]any `json:"details,omitempty"`
	Recovery *recoveryHint  `json:"recovery,omitempty"`
	ExitCode int            `json:"exit_code"`
}

func exitCodeForError(err error) int {
	if err == nil || errors.Is(err, errHelpRequested) {
		return exitOK
	}
	var se *signalError
	if errors.As(err, &se) {
		return se.ExitCode
	}
	var ce *cliError
	if errors.As(err, &ce) {
		if ce.ExitCode != 0 {
			return ce.ExitCode
		}
		return exitRuntime
	}
	return exitRuntime
}

// describeError maps any returned error into a scrubbed errorPayload.
func describeError(err error, exitCode int, secrets []string) errorPayload {
	payload := errorPayload{ExitCode: exitCode}
	var se *signalError
	var ce *cliError
	switch {
	case errors.As(err, &se):
		payload.Code = "interrupted"
		payload.Message = se.Error()
	case errors.As(err, &ce):
		payload.Code = ce.Code
		if payload.Code == "" {
			payload.Code = "runtime.error"
		}
		payload.Message = ce.Message
		payload.Hint = ce.Hint
		payload.Details = ce.Details
		payload.Recovery = ce.Recovery
	default:
		payload.Code = "runtime.error"
		payload.Message = err.Error()
	}
	if payload.Code == "" {
		payload.Code = "runtime.error"
	}
	if exitCode == exitUsage {
		if payload.Hint == "" {
			payload.Hint = "Run 'crabbro help' for usage."
		}
		if payload.Recovery == nil {
			payload.Recovery = &recoveryHint{Retryable: false, Action: "fix_arguments", Command: stringPtr("crabbro help")}
		}
	}
	payload.Message = scrubMessage(payload.Message, secrets)
	payload.Hint = scrubMessage(payload.Hint, secrets)
	if payload.Details != nil {
		if scrubbed, ok := scrub.RedactAny(scrub.ScrubAny(payload.Details, secrets...)).(map[string]any); ok {
			payload.Details = scrubbed
		}
	}
	if payload.Recovery != nil && payload.Recovery.Command != nil {
		cmd := scrubMessage(*payload.Recovery.Command, secrets)
		payload.Recovery.Command = &cmd
	}
	return payload
}

// scrubMessage applies secret substitution and strips credential query
// parameters from URL-like tokens embedded in diagnostics.
func scrubMessage(s string, secrets []string) string {
	s = scrub.RedactPatterns(scrub.ScrubText(s, secrets...))
	if s == "" {
		return s
	}
	fields := strings.FieldsFunc(s, func(r rune) bool {
		return r == ' ' || r == '\n' || r == '\t' || r == '"' || r == '\'' || r == '(' || r == ')' || r == '>'
	})
	seen := make(map[string]bool, len(fields))
	for _, field := range fields {
		if !strings.Contains(field, "://") || seen[field] {
			continue
		}
		seen[field] = true
		if cleaned := scrub.ScrubURL(field); cleaned != field {
			s = strings.ReplaceAll(s, field, cleaned)
		}
	}
	return s
}

// collectErrorSecrets gathers explicit credential values for envelope scrubbing
// without touching configuration files.
func collectErrorSecrets(cfg *clientConfig) []string {
	var secrets []string
	if cfg != nil && cfg.Token != "" {
		secrets = append(secrets, cfg.Token)
	}
	if v := os.Getenv("CRABBRO_API_TOKEN"); v != "" {
		secrets = append(secrets, v)
	}
	if v := cfg.apiTokenFromFile(); v != "" {
		secrets = append(secrets, v)
	}
	return secrets
}

func writeErrorEnvelope(w io.Writer, payload errorPayload) {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(errorEnvelope{OK: false, Error: payload})
}
