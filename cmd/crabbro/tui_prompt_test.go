package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func tuiTestUTF8(t *testing.T) {
	t.Helper()
	t.Setenv("LC_ALL", "en_US.UTF-8")
	t.Setenv("LANG", "en_US.UTF-8")
	t.Setenv("TERM", "xterm-256color")
	t.Setenv("ACCESSIBLE", "")
	t.Setenv("CRABBRO_ASCII", "")
	t.Setenv("ASCII", "")
	t.Setenv("NO_COLOR", "")
}

func tuiTestReader(input string) tuiRead {
	reader := strings.NewReader(input)
	return func(timeout time.Duration) (byte, error) {
		b, err := reader.ReadByte()
		if err == io.EOF && timeout > 0 {
			return 0, errTUIKeyTimeout
		}
		return b, err
	}
}

func TestTUIKeyboard(t *testing.T) {
	for _, tc := range []struct {
		input string
		key   tuiKey
		text  string
	}{
		{"\x1b[A", tuiUp, ""},
		{"\x1bOB", tuiDown, ""},
		{"\x1b[H", tuiHome, ""},
		{"\x1b[4~", tuiEnd, ""},
		{"\x1b[5~", tuiPageUp, ""},
		{"\x1b[6~", tuiPageDown, ""},
		{"\x1b[1;5D", tuiIgnore, ""},
		{"\x1b", tuiCancel, ""},
		{"\x03", tuiInterrupt, ""},
		{"\r", tuiEnter, ""},
		{"\x7f", tuiBackspace, ""},
		{"\x08", tuiBackspace, ""},
		{"\x15", tuiClear, ""},
		{"j", tuiText, "j"},
		{"k", tuiText, "k"},
		{"é", tuiText, "é"},
	} {
		keys := tuiKeyboard{read: tuiTestReader(tc.input)}
		if key, value, err := keys.next(); err != nil || key != tc.key || value != tc.text {
			t.Errorf("input %q gave (%v, %q, %v)", tc.input, key, value, err)
		}
	}
}

func TestTUISymbols(t *testing.T) {
	t.Run("unicode", func(t *testing.T) {
		tuiTestUTF8(t)
		sym := tuiSymbolsFor(&bytes.Buffer{})
		if sym.mode != tuiSymbolsUnicode || sym.Success != "✔" || sym.Failure != "✖" || sym.Current != "❯" || sym.PasswordMask != "••••••" {
			t.Fatalf("unexpected unicode symbols: %+v", sym)
		}
		if sym.ScrollUp(2) != "↑ 2 more" || sym.ScrollDown(3) != "↓ 3 more" || sym.Frame(0) == "" {
			t.Fatal("unexpected unicode scroll/frame symbols")
		}
	})
	t.Run("ASCII term dumb", func(t *testing.T) {
		tuiTestUTF8(t)
		t.Setenv("TERM", "dumb")
		sym := tuiSymbolsFor(&bytes.Buffer{})
		if sym.mode != tuiSymbolsASCII || sym.Success != "[ok]" || sym.Failure != "[fail]" || sym.PasswordMask != "******" {
			t.Fatalf("unexpected ASCII symbols: %+v", sym)
		}
		if sym.ScrollUp(2) != "^ 2 more" || sym.ScrollDown(3) != "v 3 more" || sym.Frame(0) != "/" {
			t.Fatal("unexpected ASCII scroll/frame symbols")
		}
	})
	t.Run("non-UTF-8 locale", func(t *testing.T) {
		tuiTestUTF8(t)
		t.Setenv("LC_ALL", "C")
		sym := tuiSymbolsFor(&bytes.Buffer{})
		if sym.mode != tuiSymbolsASCII {
			t.Fatalf("expected ASCII fallback for C locale, got %+v", sym)
		}
	})
	t.Run("explicit ASCII", func(t *testing.T) {
		tuiTestUTF8(t)
		t.Setenv("CRABBRO_ASCII", "1")
		if sym := tuiSymbolsFor(&bytes.Buffer{}); sym.mode != tuiSymbolsASCII {
			t.Fatalf("expected ASCII fallback, got %+v", sym)
		}
	})
	t.Run("accessible", func(t *testing.T) {
		tuiTestUTF8(t)
		t.Setenv("ACCESSIBLE", "1")
		sym := tuiSymbolsFor(&bytes.Buffer{})
		if sym.mode != tuiSymbolsAccessible || sym.Success != "ok:" || sym.Failure != "fail:" || sym.Frame(0) != "" {
			t.Fatalf("unexpected accessible symbols: %+v", sym)
		}
		if sym.CurrentSuffix != " (current)" || sym.ScrollUp(2) != "more above: 2" || sym.ScrollDown(4) != "more below: 4" {
			t.Fatal("unexpected accessible labels")
		}
	})
}

func TestTUISelect(t *testing.T) {
	tuiTestUTF8(t)
	options := []tuiOption{
		{value: "oauth", label: "OAuth", hint: "subscription"},
		{value: "api-key", label: "API Key", hint: "direct"},
		{value: "jet", label: "Jet", hint: "hosted"},
	}
	for _, tc := range []struct {
		name, input, want string
	}{
		{"default", "\r", "oauth"},
		{"arrow", "\x1b[B\r", "api-key"},
		{"vi move down", "j\r", "api-key"},
		{"vi wrap up", "k\r", "jet"},
		{"wrap down", "\x1b[Fj\r", "oauth"},
		{"home", "\x1b[F\x1b[H\r", "oauth"},
		{"filter with backspace and paste", "x\r\x7f\x1b[200~jet\x1b[201~\r", "jet"},
		{"filter case insensitive", "DIRECT\r", "api-key"},
		{"filter and arrows", "t\x1b[B\r", "api-key"},
		{"filter uses k as text", "api k\r", "api-key"},
		{"fuzzy subsequence", "apk\r", "api-key"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			restored := false
			prompt := tuiPrompt{out: &out, start: func() (tuiRead, func() error, error) {
				return tuiTestReader(tc.input), func() error { restored = true; return nil }, nil
			}}
			got, err := prompt.selectOption("Select a method", "Authentication", options)
			if err != nil || got != tc.want || !restored {
				t.Fatalf("selected %q, restore %t, error %v", got, restored, err)
			}
			wantLabel := ""
			for _, option := range options {
				if option.value == tc.want {
					wantLabel = option.label
				}
			}
			for _, part := range []string{tuiHideCursor, "◆  Select a method", "│  ❯  ", tuiSelectHint, "\x1b[J", tuiShowCursor, "◇  Authentication  " + wantLabel + "\n"} {
				if !strings.Contains(out.String(), part) {
					t.Errorf("missing %q", part)
				}
			}
			if strings.Contains(out.String(), "\x1b[36m") || strings.Contains(out.String(), "\x1b[2m") {
				t.Fatal("color disabled but SGR output was present")
			}
		})
	}
}

func TestTUISelectScrollIndicators(t *testing.T) {
	tuiTestUTF8(t)
	options := make([]tuiOption, 20)
	for i := range options {
		options[i] = tuiOption{value: string(rune('a' + i)), label: "Option " + string(rune('A'+i))}
	}
	var out bytes.Buffer
	prompt := tuiPrompt{out: &out, start: func() (tuiRead, func() error, error) {
		return tuiTestReader("\x1b[B\x1b[B\x1b[B\x1b[B\x1b[B\x1b[B\x1b[B\x1b[B\x1b[B\x1b[B\r"), func() error { return nil }, nil
	}}
	got, err := prompt.selectOption("Pick", "Option", options)
	if err != nil || got != "k" {
		t.Fatalf("selected %q, err %v", got, err)
	}
	output := out.String()
	if !strings.Contains(output, "↓ 12 more") {
		t.Fatalf("missing initial down scroll indicator:\n%s", output)
	}
	if !strings.Contains(output, "↑ ") {
		t.Fatalf("missing up scroll indicator after scrolling:\n%s", output)
	}
}

func TestTUISelectNoMatchesAndEscapeClearsFilter(t *testing.T) {
	tuiTestUTF8(t)
	options := []tuiOption{
		{value: "oauth", label: "OAuth"},
		{value: "api-key", label: "API Key"},
	}
	var out bytes.Buffer
	prompt := tuiPrompt{out: &out, start: func() (tuiRead, func() error, error) {
		return tuiTestReader("zzz\r\x1b\r"), func() error { return nil }, nil
	}}
	got, err := prompt.selectOption("Pick", "Auth", options)
	if err != nil || got != "oauth" {
		t.Fatalf("Esc did not clear filter before submit: got %q err %v", got, err)
	}
	if !strings.Contains(out.String(), `No matches for "zzz"`) {
		t.Fatalf("missing explicit no-match message:\n%s", out.String())
	}

	var out2 bytes.Buffer
	prompt2 := tuiPrompt{out: &out2, start: func() (tuiRead, func() error, error) {
		return tuiTestReader("zzz\x1b\x1b"), func() error { return nil }, nil
	}}
	if _, err := prompt2.selectOption("Pick", "Auth", options); !errors.Is(err, errTUICanceled) {
		t.Fatalf("second Esc should cancel, got %v", err)
	}
}

func TestTUIFuzzyMatchScoring(t *testing.T) {
	if _, ok := tuiFuzzyScore("apk", "API Key api-key direct"); !ok {
		t.Fatal("expected subsequence match")
	}
	if _, ok := tuiFuzzyScore("zzz", "API Key api-key direct"); ok {
		t.Fatal("unexpected match")
	}
	matches := tuiMatchOptions([]tuiOption{
		{value: "scattered", label: "alpha beta gamma"},
		{value: "exact", label: "alpha"},
		{value: "none", label: "zeta"},
	}, "alpha")
	if len(matches) != 2 || matches[0].option.value != "exact" {
		t.Fatalf("expected exact match ranked first, got %+v", matches)
	}
}

func TestTUIPassword(t *testing.T) {
	tuiTestUTF8(t)
	const marker = "synthetic-é-value"
	var out bytes.Buffer
	prompt := tuiPrompt{out: &out, start: func() (tuiRead, func() error, error) {
		return tuiTestReader("é\bdiscard\x15\x1b[200~" + marker + "\r\n\x1b[201~!\x7f\r"), func() error { return nil }, nil
	}}
	key, err := prompt.password()
	if err != nil || key != marker {
		t.Fatal("masked input did not return the expected value")
	}
	if strings.Contains(out.String(), marker) || strings.Contains(out.String(), "discard") || strings.Contains(out.String(), "é") {
		t.Fatal("password output exposed input")
	}
	if !strings.Contains(out.String(), "◆  API key") {
		t.Fatal("missing active rail prefix")
	}
	if !strings.Contains(out.String(), "│  "+strings.Repeat("•", 6)+"\r\n") {
		t.Fatalf("missing fixed-length mask:\n%s", out.String())
	}
	if strings.Contains(out.String(), strings.Repeat("•", 7)) {
		t.Fatal("mask length leaked the real input length")
	}
	if !strings.HasSuffix(out.String(), "◇  API key  ••••••\n") {
		t.Fatalf("missing masked summary: %q", out.String())
	}
}

func TestTUIPasswordFixedMaskAcrossLengths(t *testing.T) {
	tuiTestUTF8(t)
	for _, value := range []string{"a", strings.Repeat("x", 5), strings.Repeat("y", 40)} {
		var out bytes.Buffer
		prompt := tuiPrompt{out: &out, start: func() (tuiRead, func() error, error) {
			return tuiTestReader(value + "\r"), func() error { return nil }, nil
		}}
		got, err := prompt.password()
		if err != nil || got != value {
			t.Fatalf("password failed for length %d: %v", len(value), err)
		}
		if strings.Contains(out.String(), strings.Repeat("•", 7)) {
			t.Fatalf("mask grew with length %d", len(value))
		}
		if !strings.Contains(out.String(), "│  ••••••\r\n") {
			t.Fatalf("missing fixed mask for length %d:\n%s", len(value), out.String())
		}
	}
}

func TestTUIPasswordInlineValidationPreservesInputAndCursor(t *testing.T) {
	tuiTestUTF8(t)
	var out bytes.Buffer
	prompt := tuiPrompt{out: &out, start: func() (tuiRead, func() error, error) {
		// Enter on empty triggers inline validation, then type "bad", Enter
		// fails validation, move cursor back twice, insert X, and submit.
		return tuiTestReader("\rbad\r\x1b[D\x1b[DX\r"), func() error { return nil }, nil
	}}
	validate := func(value string) string {
		if strings.Contains(value, "bad") {
			return "value must not contain the blocked word"
		}
		return ""
	}
	got, err := prompt.passwordWithValidation("Enter secret", "Secret", validate)
	if err != nil || got != "bXad" {
		t.Fatalf("validation did not preserve input/cursor: got %q err %v", got, err)
	}
	output := out.String()
	for _, want := range []string{"✖ Secret is required", "✖ value must not contain the blocked word", "◇  Secret  ••••••\n"} {
		if !strings.Contains(output, want) {
			t.Errorf("missing %q in output:\n%s", want, output)
		}
	}
}

func TestTUIPromptRestoresTerminal(t *testing.T) {
	tuiTestUTF8(t)
	for _, tc := range []struct {
		name, input string
		want        error
	}{
		{"escape", "\x1b", errTUICanceled},
		{"interrupt", "\x03", errTUIInterrupted},
		{"read failure", "", io.EOF},
		{"panic", "", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			restored := false
			prompt := tuiPrompt{out: &out, start: func() (tuiRead, func() error, error) {
				return tuiTestReader(tc.input), func() error { restored = true; return nil }, nil
			}}
			if tc.name == "panic" {
				func() {
					defer func() {
						if recover() == nil {
							t.Error("expected panic")
						}
					}()
					_, _ = prompt.run(func(*tuiKeyboard, *tuiFrame) (string, error) { panic("test") })
				}()
			} else if _, err := prompt.password(); !errors.Is(err, tc.want) {
				t.Fatalf("expected %v, got %v", tc.want, err)
			}
			if !restored || !strings.HasSuffix(out.String(), tuiPasteOff+tuiShowCursor) || strings.Contains(out.String(), "◇") {
				t.Fatal("prompt did not restore the terminal")
			}
		})
	}
}

func TestTUIInterruptExitCode(t *testing.T) {
	ce := asCLIError(errTUIInterrupted)
	if ce.ExitCode != 130 || ce.Code != "interrupted" {
		t.Fatalf("interrupt mapped to %+v", ce)
	}
	canceled := asCLIError(errTUICanceled)
	if canceled.ExitCode == 0 {
		t.Fatal("cancel must exit non-zero")
	}
}

func TestTerminalGuardRestoresInReverseOrder(t *testing.T) {
	var order []string
	var mu sync.Mutex
	record := func(name string) func() error {
		return func() error {
			mu.Lock()
			order = append(order, name)
			mu.Unlock()
			return nil
		}
	}
	e1 := terminalGuard.register(record("first"))
	e2 := terminalGuard.register(record("second"))
	e3 := terminalGuard.register(record("third"))
	if terminalGuard.activeCount() != 3 {
		t.Fatalf("active entries = %d", terminalGuard.activeCount())
	}
	if err := terminalGuard.restoreAll(); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(order, ","); got != "third,second,first" {
		t.Fatalf("restore order = %s", got)
	}
	if terminalGuard.activeCount() != 0 {
		t.Fatal("guard entries not cleared")
	}
	// Idempotent: second restore is a no-op.
	_ = e1.restore()
	_ = e2.restore()
	_ = e3.restore()
	if err := terminalGuard.restoreAll(); err != nil {
		t.Fatal(err)
	}
	if len(order) != 3 {
		t.Fatalf("restore ran twice: %v", order)
	}
}

func TestTUIPromptSignalCleanup(t *testing.T) {
	tuiTestUTF8(t)
	var out bytes.Buffer
	var termRestored atomic.Bool
	readCh := make(chan byte)
	started := make(chan struct{})
	prompt := tuiPrompt{out: &out, start: func() (tuiRead, func() error, error) {
		close(started)
		return func(time.Duration) (byte, error) {
				if b, ok := <-readCh; ok {
					return b, nil
				}
				return 0, errTUIInterrupted
			}, func() error {
				termRestored.Store(true)
				return nil
			}, nil
	}}
	done := make(chan error, 1)
	go func() {
		_, err := prompt.password()
		done <- err
	}()
	<-started
	deadline := time.Now().Add(time.Second)
	for terminalGuard.activeCount() == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if terminalGuard.activeCount() == 0 {
		t.Fatal("prompt did not register with the terminal guard")
	}
	// Simulate the early signal handler restoring terminal state.
	if err := terminalGuard.restoreAll(); err != nil {
		t.Fatal(err)
	}
	if !termRestored.Load() {
		t.Fatal("termios restore was not invoked on signal cleanup")
	}
	if !strings.HasSuffix(out.String(), tuiPasteOff+tuiShowCursor) {
		t.Fatalf("cursor/paste state not restored on signal cleanup: %q", out.String())
	}
	close(readCh)
	if err := <-done; !errors.Is(err, errTUIInterrupted) {
		t.Fatalf("expected interrupted prompt, got %v", err)
	}
	if terminalGuard.activeCount() != 0 {
		t.Fatal("guard entry leaked after prompt returned")
	}
}

type tuiSpinnerOutput struct {
	bytes.Buffer
	mu     sync.Mutex
	writes []tuiSpinnerWrite
	frames chan string
}

type tuiSpinnerWrite struct {
	at   time.Time
	text string
}

func (o *tuiSpinnerOutput) WriteString(s string) (int, error) {
	o.mu.Lock()
	o.writes = append(o.writes, tuiSpinnerWrite{at: time.Now(), text: s})
	n, err := o.Buffer.WriteString(s)
	o.mu.Unlock()
	if o.frames != nil {
		select {
		case o.frames <- s:
		default:
		}
	}
	return n, err
}

func (o *tuiSpinnerOutput) Write(p []byte) (int, error) {
	return o.WriteString(string(p))
}

func (o *tuiSpinnerOutput) String() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.Buffer.String()
}

func TestTUISpinnerDelayAndTerminalStatus(t *testing.T) {
	tuiTestUTF8(t)
	t.Run("short operation does not flash spinner", func(t *testing.T) {
		out := &tuiSpinnerOutput{frames: make(chan string, 8)}
		spinner := tuiSpinnerStart(context.Background(), out, true, "Fetch metadata")
		spinner.Finish(nil)
		output := out.String()
		if strings.Contains(output, "⠋") || strings.Contains(output, tuiHideCursor) {
			t.Fatalf("spinner flashed for short operation: %q", output)
		}
		if !strings.Contains(output, "✔ Fetch metadata (") || !strings.HasSuffix(output, "\n") {
			t.Fatalf("missing terminal status: %q", output)
		}
	})
	t.Run("long operation animates with elapsed and status", func(t *testing.T) {
		out := &tuiSpinnerOutput{frames: make(chan string, 64)}
		spinner := tuiSpinnerStart(context.Background(), out, true, "Fetch metadata")
		time.Sleep(100 * time.Millisecond)
		if out.String() != "" {
			t.Fatalf("spinner drew before 200-300ms delay: %q", out.String())
		}
		deadline := time.Now().Add(time.Second)
		for !strings.Contains(out.String(), "⠋") && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		if !strings.Contains(out.String(), "⠋ Fetch metadata 0s") {
			t.Fatalf("spinner did not show frame, message, and elapsed: %q", out.String())
		}
		spinner.Finish(nil)
		output := out.String()
		if !strings.Contains(output, "✔ Fetch metadata (") {
			t.Fatalf("missing terminal status: %q", output)
		}
		if !strings.HasSuffix(output, "\n") || !strings.Contains(output, tuiShowCursor) {
			t.Fatalf("spinner did not restore cursor: %q", output)
		}
	})
	t.Run("failure and cancel statuses", func(t *testing.T) {
		out := &tuiSpinnerOutput{frames: make(chan string, 8)}
		spinner := tuiSpinnerStart(context.Background(), out, true, "Fetch metadata")
		spinner.Finish(errors.New("timeout"))
		if !strings.Contains(out.String(), "✖ Fetch metadata: timeout (") {
			t.Fatalf("missing failure status: %q", out.String())
		}
		ctx, cancel := context.WithCancel(context.Background())
		out2 := &tuiSpinnerOutput{frames: make(chan string, 8)}
		spinner2 := tuiSpinnerStart(ctx, out2, true, "Waiting")
		cancel()
		spinner2.Finish(context.Canceled)
		spinner2.Finish(nil) // idempotent; must not turn cancel into success
		if !strings.Contains(out2.String(), "■ Waiting canceled (") || strings.Contains(out2.String(), "✔") {
			t.Fatalf("missing cancel status: %q", out2.String())
		}
	})
}

func TestTUINonTTY(t *testing.T) {
	tuiTestUTF8(t)
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	defer writer.Close()
	var out bytes.Buffer
	if prompt := newTUIPrompt(context.Background(), reader, writer); prompt != nil {
		t.Fatal("pipe activated inline prompts")
	}
	spinner := tuiSpinnerStart(context.Background(), &out, false, "Waiting for browser authorization...")
	spinner.Finish(nil)
	if out.String() != "start: Waiting for browser authorization...\nok: Waiting for browser authorization...\n" {
		t.Fatalf("unexpected non-TTY spinner output: %q", out.String())
	}
}

func TestTUIConfirm(t *testing.T) {
	tuiTestUTF8(t)
	for _, tc := range []struct {
		name, input, summary string
		defaultYes, want     bool
	}{
		{"default no", "\r", "No", false, false},
		{"default yes", "\r", "Yes", true, true},
		{"left", "\x1b[D\r", "Yes", false, true},
		{"right", "\x1b[C\r", "No", true, false},
		{"h", "h\r", "Yes", false, true},
		{"l", "l\r", "No", true, false},
		{"y", "y", "Yes", false, true},
		{"n", "n", "No", true, false},
		{"tab", "\t\r", "Yes", false, true},
		{"escape", "\x1b", "", true, false},
		{"interrupt", "\x03", "", true, false},
		{"EOF", "", "", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			restored := false
			prompt := tuiPrompt{out: &out, color: true, start: func() (tuiRead, func() error, error) {
				return tuiTestReader(tc.input), func() error { restored = true; return nil }, nil
			}}
			if got := prompt.Confirm("Proceed?", tc.defaultYes); got != tc.want {
				t.Errorf("confirmation = %t, want %t", got, tc.want)
			}
			output := out.String()
			if !restored || !strings.Contains(output, tuiShowCursor) {
				t.Error("terminal was not restored")
			}
			if !strings.Contains(output, "◆  Proceed?") || !strings.Contains(output, "\x1b[36m❯ ") {
				t.Error("missing title or highlighted choice")
			}
			if tc.summary == "" {
				if strings.Contains(output, "◇") {
					t.Error("unexpected collapsed choice")
				}
			} else if !strings.HasSuffix(output, "◇  Proceed?  "+tc.summary+"\n") {
				t.Errorf("missing collapsed %s choice", tc.summary)
			}
		})
	}
}

func TestTUIConfirmNonTTYFailsClosed(t *testing.T) {
	var out bytes.Buffer
	input := strings.NewReader("y\nyes\n\n")
	if tuiConfirm(context.Background(), input, &out, "Proceed?", false) {
		t.Fatal("piped stdin must never confirm")
	}
	if out.String() != "" {
		t.Fatalf("non-TTY confirmation wrote output: %q", out.String())
	}
	// The piped bytes were not consumed as confirmation.
	if remaining, _ := io.ReadAll(input); string(remaining) != "y\nyes\n\n" {
		t.Fatalf("piped stdin was consumed: %q", remaining)
	}
}
