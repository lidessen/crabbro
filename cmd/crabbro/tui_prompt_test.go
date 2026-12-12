package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"time"
)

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
		{"\x1b[1;5D", tuiIgnore, ""},
		{"\x1b", tuiCancel, ""},
		{"\x03", tuiCancel, ""},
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

func TestTUISelect(t *testing.T) {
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

func TestTUIPassword(t *testing.T) {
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
	for _, part := range []string{"│  •\r\n", "│  " + strings.Repeat("•", len([]rune(marker))) + "\r\n", "◇  API key  ••••••••\n"} {
		if !strings.Contains(out.String(), part) {
			t.Error("missing expected mask")
		}
	}
}

func TestTUIPromptRestoresTerminal(t *testing.T) {
	for _, tc := range []struct {
		name, input string
		want        error
	}{
		{"escape", "\x1b", errTUICanceled},
		{"interrupt", "\x03", errTUICanceled},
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

type tuiSpinnerOutput struct {
	bytes.Buffer
	frames chan string
}

func (o *tuiSpinnerOutput) WriteString(s string) (int, error) {
	n, err := o.Buffer.WriteString(s)
	o.frames <- s
	return n, err
}

func (o *tuiSpinnerOutput) Write(p []byte) (int, error) {
	return o.WriteString(string(p))
}

func TestTUISpinner(t *testing.T) {
	for _, canceled := range []bool{false, true} {
		ctx, cancel := context.WithCancel(context.Background())
		out := &tuiSpinnerOutput{frames: make(chan string, 32)}
		stop := tuiSpinner(ctx, out, true, "Waiting")
		for updated := false; !updated; {
			select {
			case frame := <-out.frames:
				updated = strings.Contains(frame, "⠙")
			case <-time.After(time.Second):
				cancel()
				stop()
				t.Fatal("spinner did not animate")
			}
		}
		if canceled {
			cancel()
			for restored := false; !restored; {
				select {
				case frame := <-out.frames:
					restored = strings.Contains(frame, tuiShowCursor)
				case <-time.After(time.Second):
					stop()
					t.Fatal("spinner did not restore cursor after cancellation")
				}
			}
		}
		stop()
		stop()
		cancel()
		if !strings.Contains(out.String(), "⠋ Waiting") || !strings.HasSuffix(out.String(), tuiShowCursor) {
			t.Fatal("spinner did not draw or clean up")
		}
	}
}

func TestTUINonTTY(t *testing.T) {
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
	stop := tuiSpinner(context.Background(), &out, false, "Waiting for browser authorization...")
	stop()
	if out.String() != "Waiting for browser authorization...\n" {
		t.Fatal("expected one plain waiting line")
	}
}

func TestTUIConfirm(t *testing.T) {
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
		{"y", "y\r", "Yes", false, true},
		{"n", "n\r", "No", true, false},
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

func TestTUIConfirmNonTTY(t *testing.T) {
	for _, tc := range []struct {
		input string
		want  bool
	}{
		{" YES \r\n", true},
		{"n\n", false},
		{"\n", false},
		{"", false},
		{"y", false},
		{"\x03\n", false},
		{"\x1b\n", false},
	} {
		var out bytes.Buffer
		if got := tuiConfirm(context.Background(), strings.NewReader(tc.input), &out, "Proceed?", false); got != tc.want {
			t.Errorf("input %q returned %t, want %t", tc.input, got, tc.want)
		}
		if out.String() != "Proceed? [y/N] " {
			t.Errorf("unexpected fallback output %q", out.String())
		}
	}
	input := strings.NewReader("n\ny\n")
	if tuiConfirm(context.Background(), input, io.Discard, "First?", false) ||
		!tuiConfirm(context.Background(), input, io.Discard, "Second?", false) {
		t.Error("sequential confirmations did not consume one line each")
	}
}
