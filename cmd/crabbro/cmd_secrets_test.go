package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
)

type secretsRoundTripper func(*http.Request) (*http.Response, error)

func (f secretsRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestSecretsSetArgumentOrder(t *testing.T) {
	t.Setenv("CRABBRO_TEST_SECRET_VALUE", "  test-value  ")
	tests := []struct {
		name string
		args []string
	}{
		{"name before flag", []string{"set", "my-key", "--from-env", "CRABBRO_TEST_SECRET_VALUE"}},
		{"name before flag with equals", []string{"set", "my-key", "--from-env=CRABBRO_TEST_SECRET_VALUE"}},
		{"flag before name", []string{"set", "--from-env", "CRABBRO_TEST_SECRET_VALUE", "my-key"}},
		{"stdin", []string{"set", "my-key"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			input, err := os.CreateTemp(t.TempDir(), "stdin")
			if err != nil {
				t.Fatal(err)
			}
			defer input.Close()
			stdinValue := "incorrect-stdin-value"
			if tt.name == "stdin" {
				stdinValue = "  test-value  "
			}
			if _, err := input.WriteString(stdinValue); err != nil {
				t.Fatal(err)
			}
			if _, err := input.Seek(0, 0); err != nil {
				t.Fatal(err)
			}
			originalStdin := os.Stdin
			os.Stdin = input
			defer func() { os.Stdin = originalStdin }()

			requests := 0
			originalTransport := http.DefaultTransport
			http.DefaultTransport = secretsRoundTripper(func(r *http.Request) (*http.Response, error) {
				requests++
				if r.Method != http.MethodPost || r.URL.Path != "/v1/secrets" {
					t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
				}
				var body map[string]string
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Errorf("decode request: %v", err)
				}
				if body["name"] != "my-key" || body["value"] != "test-value" {
					t.Errorf("unexpected request body: %v", body)
				}
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("")), Header: make(http.Header)}, nil
			})
			defer func() { http.DefaultTransport = originalTransport }()
			if err := cmdSecrets(&clientConfig{TCP: "127.0.0.1:1", Token: "test"}, tt.args); err != nil {
				t.Fatal(err)
			}
			if requests != 1 {
				t.Errorf("got %d requests, want 1", requests)
			}
		})
	}
}

func TestSecretsSetRejectsInvalidArguments(t *testing.T) {
	tests := []struct {
		args []string
		want string
	}{
		{[]string{"set", "my-key", "--unknown"}, "flag provided but not defined"},
		{[]string{"set", "--unknown", "my-key"}, "flag provided but not defined"},
		{[]string{"set"}, "usage:"},
		{[]string{"set", "--from-env", "CRABBRO_TEST_SECRET_VALUE"}, "usage:"},
		{[]string{"set", "my-key", "extra"}, "usage:"},
		{[]string{"set", "--from-env", "CRABBRO_TEST_SECRET_VALUE", "my-key", "extra"}, "usage:"},
	}
	for _, tt := range tests {
		t.Run(strings.Join(tt.args, " "), func(t *testing.T) {
			if err := cmdSecrets(&clientConfig{}, tt.args); err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("got error %v, want %q", err, tt.want)
			}
		})
	}
}

func TestReadSecretValueMasked(t *testing.T) {
	tuiTestUTF8(t)
	const input = "synthetic-value"
	for _, key := range []string{"\r", "\x1b", "\x03"} {
		var out bytes.Buffer
		prompt := tuiPrompt{out: &out, start: func() (tuiRead, func() error, error) {
			return tuiTestReader(input + key), func() error { return nil }, nil
		}}
		value, err := readSecretValue(nil, &prompt)
		output := out.String()
		if strings.Contains(output, "synthetic") || strings.Contains(output, "-value") {
			t.Fatal("secret input appeared in prompt output")
		}
		if !strings.Contains(output, "┌  Crabbro Secrets\n") || !strings.Contains(output, "◆  Enter secret value") ||
			!strings.Contains(output, "│  ••••••") {
			t.Fatalf("missing fixed-length masked entry or header:\n%s", output)
		}
		if strings.Contains(output, strings.Repeat("•", 7)) {
			t.Fatal("mask leaked secret length")
		}
		if key == "\r" {
			if err != nil || value != input {
				t.Fatal("Enter did not submit masked input")
			}
			if !strings.HasSuffix(output, "◇  Secret value  ••••••\n└  ✔ Secret value entered.\n") {
				t.Fatalf("missing masked summary or footer: %q", output)
			}
		} else if value != "" || !strings.HasSuffix(output, tuiShowCursor+"└  ■ Secret entry canceled.\n") ||
			!(errors.Is(err, errTUICanceled) || errors.Is(err, errTUIInterrupted)) {
			t.Fatalf("secret entry did not cancel cleanly: %q, %v", output, err)
		}
	}
}

func TestReadSecretValuePiped(t *testing.T) {
	input := "  " + strings.Repeat("x", 64*1024) + "\n"
	got, err := readSecretValue(strings.NewReader(input), nil)
	if err != nil || got != input[:64*1024] {
		t.Fatal("piped input did not preserve the first 64 KiB")
	}
}

func TestSecretsDeleteFailClosedWithoutConfirmation(t *testing.T) {
	t.Setenv("CRABBRO_NO_PROMPT", "1")
	requests := 0
	originalTransport := http.DefaultTransport
	http.DefaultTransport = secretsRoundTripper(func(r *http.Request) (*http.Response, error) {
		requests++
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("")), Header: make(http.Header)}, nil
	})
	defer func() { http.DefaultTransport = originalTransport }()

	err := cmdSecrets(&clientConfig{TCP: "127.0.0.1:1", Token: "test"}, []string{"delete", "my-key"})
	ce := asCLIError(err)
	if ce == nil || ce.Code != "confirmation_required" || ce.ExitCode != 2 {
		t.Fatalf("expected confirmation_required exit 2, got %+v", ce)
	}
	if requests != 0 {
		t.Fatalf("destructive command sent %d requests without confirmation", requests)
	}
}

func TestSecretsDeletePipedStdinCannotConfirm(t *testing.T) {
	// Simulate an otherwise interactive terminal while stdin is redirected.
	prevIn, prevErr := gateStdinTTY, gateStderrTTY
	prevOpen := gateTTYOpen
	t.Cleanup(func() {
		gateStdinTTY, gateStderrTTY = prevIn, prevErr
		gateTTYOpen = prevOpen
	})
	gateStderrTTY = func() bool { return true }
	gateStdinTTY = func() bool { return false }
	ttyOpened := false
	gateTTYOpen = func() (*os.File, error) {
		ttyOpened = true
		f, err := os.CreateTemp(t.TempDir(), "tty")
		if err != nil {
			return nil, err
		}
		return f, nil
	}

	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.WriteString("y\n"); err != nil {
		t.Fatal(err)
	}
	_ = w.Close()
	prevStdin := os.Stdin
	os.Stdin = r
	t.Cleanup(func() {
		os.Stdin = prevStdin
		_ = r.Close()
	})

	requests := 0
	originalTransport := http.DefaultTransport
	http.DefaultTransport = secretsRoundTripper(func(req *http.Request) (*http.Response, error) {
		requests++
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("")), Header: make(http.Header)}, nil
	})
	defer func() { http.DefaultTransport = originalTransport }()

	err = cmdSecrets(&clientConfig{TCP: "127.0.0.1:1", Token: "test"}, []string{"delete", "my-key"})
	ce := asCLIError(err)
	if ce == nil || ce.Code != "confirmation_required" || ce.ExitCode != 2 {
		t.Fatalf("piped stdin must fail closed with exit 2, got %+v", ce)
	}
	if ttyOpened {
		t.Fatal("/dev/tty must not be opened when stdin is redirected")
	}
	if requests != 0 {
		t.Fatalf("piped stdin confirmed destructive command (%d requests)", requests)
	}
	remaining, _ := io.ReadAll(r)
	if string(remaining) != "y\n" {
		t.Fatalf("piped stdin was consumed: %q", remaining)
	}
}

func TestSecretsDeleteDryRunZeroSideEffects(t *testing.T) {
	requests, gets := 0, 0
	originalTransport := http.DefaultTransport
	http.DefaultTransport = secretsRoundTripper(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodGet && r.URL.Path == "/v1/secrets" {
			gets++
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"secrets":[{"name":"my-key"}]}`)), Header: make(http.Header)}, nil
		}
		requests++
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("")), Header: make(http.Header)}, nil
	})
	defer func() { http.DefaultTransport = originalTransport }()

	out := captureStdout(func() {
		if err := cmdSecrets(&clientConfig{TCP: "127.0.0.1:1", Token: "test"}, []string{"delete", "my-key", "--dry-run"}); err != nil {
			t.Fatal(err)
		}
	})
	if requests != 0 || gets == 0 {
		t.Fatalf("dry-run mutations=%d gets=%d", requests, gets)
	}
	if !strings.Contains(out, `dry-run: would delete secret "my-key"`) {
		t.Fatalf("unexpected dry-run output: %q", out)
	}
}

func TestSecretsDeleteWithYes(t *testing.T) {
	for _, flag := range []string{"--yes", "-y"} {
		t.Run(flag, func(t *testing.T) {
			var gotMethod, gotPath string
			originalTransport := http.DefaultTransport
			http.DefaultTransport = secretsRoundTripper(func(r *http.Request) (*http.Response, error) {
				if r.Method == http.MethodGet && r.URL.Path == "/v1/secrets" {
					return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"secrets":[{"name":"my-key"}]}`)), Header: make(http.Header)}, nil
				}
				gotMethod, gotPath = r.Method, r.URL.Path
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"deleted":true}`)), Header: make(http.Header)}, nil
			})
			defer func() { http.DefaultTransport = originalTransport }()
			out := captureStdout(func() {
				if err := cmdSecrets(&clientConfig{TCP: "127.0.0.1:1", Token: "test"}, []string{"delete", "my-key", flag}); err != nil {
					t.Fatal(err)
				}
			})
			if gotMethod != http.MethodDelete || gotPath != "/v1/secrets/my-key" {
				t.Fatalf("request = %s %s", gotMethod, gotPath)
			}
			if !strings.Contains(out, `"deleted":true`) {
				t.Fatalf("unexpected output: %q", out)
			}
		})
	}
}
