package main

import (
	"bytes"
	"log"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/egoist/mygo"
)

func TestConsoleMessageLevelFiltering(t *testing.T) {
	dropped := []mygo.ConsoleLevel{
		mygo.ConsoleLog,
		mygo.ConsoleInfo,
		mygo.ConsoleWarn,
		mygo.ConsoleDebug,
		"",
		mygo.ConsoleLevel("trace"),
		mygo.ConsoleLevel("assert"),
	}
	for _, level := range dropped {
		if line, ok := formatConsoleErrorSummary(mygo.ConsoleMessage{
			Level: level,
			Text:  "ignored message",
			URL:   "https://example.com/app.js",
			Line:  10,
		}); ok || line != "" {
			t.Fatalf("level %q should be dropped, got ok=%v line=%q", level, ok, line)
		}
	}

	accepted := []string{
		"console error message",
		"Uncaught TypeError: x is null",
		"Uncaught (in promise) Error: network failed",
	}
	for _, text := range accepted {
		s, ok := summarizeConsoleError(mygo.ConsoleMessage{
			Level: mygo.ConsoleError,
			Text:  text,
			URL:   "https://example.com/app.js",
			Line:  42,
		})
		if !ok {
			t.Fatalf("ConsoleError %q should be captured", text)
		}
		if s.Level != mygo.ConsoleError || s.Line != 42 || s.Source != "https://example.com/app.js" || s.Message != text {
			t.Fatalf("unexpected summary for %q: %+v", text, s)
		}
	}
}

func TestSanitizeConsoleSource(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want string
	}{
		{name: "empty", raw: "", want: ""},
		{name: "whitespace", raw: "   \t\n ", want: ""},
		{name: "strips userinfo query fragment", raw: "https://alice:hunter2@example.com:8443/assets/index.js?token=secret&x=1#section", want: "https://example.com:8443/assets/index.js"},
		{name: "strips app scheme query fragment", raw: "mygo://app/assets/main.js?api_key=sk-1234567890#view", want: "mygo://app/assets/main.js"},
		{name: "strips user only", raw: "https://user@example.com/app.js", want: "https://example.com/app.js"},
		{name: "strips trailing empty query", raw: "https://example.com/app.js?", want: "https://example.com/app.js"},
		{name: "strips trailing empty fragment", raw: "https://example.com/app.js#", want: "https://example.com/app.js"},
		{name: "malformed url fallback strips userinfo query fragment", raw: "https://user:p@ss@example.com/bad%ZZ.js?api_key=supersecret#frag", want: "https://example.com/bad%ZZ.js"},
		{name: "opaque data url drops payload", raw: "data:text/html,<script>secret</script>", want: "data:"},
		{name: "opaque javascript url drops payload", raw: "javascript:fetch('https://evil.test?k=1')", want: "javascript:"},
		{name: "redacts token embedded in path", raw: "https://example.com/v1/sk-proj-1234567890abcdef/app.js", want: "https://example.com/v1/[REDACTED]/app.js"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := sanitizeConsoleSource(tc.raw); got != tc.want {
				t.Fatalf("sanitizeConsoleSource(%q) = %q, want %q", tc.raw, got, tc.want)
			}
		})
	}

	// Negative line numbers clamp to 0.
	s, ok := summarizeConsoleError(mygo.ConsoleMessage{Level: mygo.ConsoleError, Line: -5})
	if !ok || s.Line != 0 {
		t.Fatalf("expected negative line to clamp to 0, got %+v (ok=%v)", s, ok)
	}
}

func TestSanitizeConsoleMessageScrubsSecrets(t *testing.T) {
	tests := []struct {
		name      string
		raw       string
		secrets   []string
		forbidden []string
		wantSub   []string
	}{
		{
			name:      "authorization bearer header",
			raw:       "Request failed\nAuthorization: Bearer super-secret-bearer-token\nretry later",
			forbidden: []string{"super-secret-bearer-token", "Bearer"},
			wantSub:   []string{"Authorization: [REDACTED]", "retry later"},
		},
		{
			name:      "cookie and set-cookie headers",
			raw:       "Cookie: sid=abc123; csrf=xyz789\nSet-Cookie: auth=topsecret; HttpOnly",
			forbidden: []string{"abc123", "xyz789", "topsecret", "HttpOnly"},
			wantSub:   []string{"Cookie: [REDACTED]", "Set-Cookie: [REDACTED]"},
		},
		{
			name:      "api key headers",
			raw:       "X-Api-Key: secret-x-key\nX-Goog-Api-Key: secret-goog-key\nProxy-Authorization: Basic dXNlcjpwYXNz",
			forbidden: []string{"secret-x-key", "secret-goog-key", "dXNlcjpwYXNz"},
			wantSub:   []string{"X-Api-Key: [REDACTED]", "X-Goog-Api-Key: [REDACTED]", "Proxy-Authorization: [REDACTED]"},
		},
		{
			name:      "standalone bearer and basic tokens",
			raw:       "failed with Bearer tok_987654321 and Basic Zm9vOmJhcg==",
			forbidden: []string{"tok_987654321", "Zm9vOmJhcg=="},
			wantSub:   []string{"Bearer [REDACTED]", "Basic [REDACTED]"},
		},
		{
			name:      "embedded url strips userinfo query fragment",
			raw:       "TypeError: Failed to fetch https://alice:pass99@api.example.com:8443/v1/chat?api_key=sk-secret999&debug=1#trace.",
			forbidden: []string{"alice", "pass99", "sk-secret999", "debug=1", "#trace"},
			wantSub:   []string{"https://api.example.com:8443/v1/chat."},
		},
		{
			name:      "relative path query secrets stripped",
			raw:       "fetch /v1/models?access_token=abc999def&foo=bar failed",
			forbidden: []string{"access_token", "abc999def", "foo=bar"},
			wantSub:   []string{"/v1/models failed"},
		},
		{
			name:      "request and response bodies redacted",
			raw:       `HTTP 500 responseBody: {"messages":[{"role":"user","content":"private prompt"}]}`,
			forbidden: []string{"private prompt", "messages"},
			wantSub:   []string{"responseBody: [REDACTED]"},
		},
		{
			name:      "inline json object payload redacted",
			raw:       `parse error {"email":"alice@example.com","prompt":"confidential"}`,
			forbidden: []string{"alice@example.com", "confidential"},
			wantSub:   []string{"parse error [REDACTED]"},
		},
		{
			name:      "unclosed json payload redacted",
			raw:       `truncated body {"secret":"never-show-this`,
			forbidden: []string{"never-show-this"},
			wantSub:   []string{"[REDACTED]"},
		},
		{
			name:      "well-known token prefixes and jwt",
			raw:       "keys sk-proj-1234567890abcdef ghp_1234567890abcdef eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.dozjgNryP4J3jVmNHl0w5N_XgL0n3I9PlFUP0THsR8U",
			forbidden: []string{"sk-proj-1234567890abcdef", "ghp_1234567890abcdef", "eyJhbGciOiJIUzI1NiJ9"},
			wantSub:   []string{"[REDACTED]"},
		},
		{
			name:      "explicit runtime secret scrubbed",
			raw:       "control API error with value runtime-api-token-value-12345",
			secrets:   []string{"runtime-api-token-value-12345"},
			forbidden: []string{"runtime-api-token-value-12345"},
			wantSub:   []string{"[REDACTED]"},
		},
		{
			name:      "sensitive key value pairs",
			raw:       "api_key=mysecret123 password=hunter2 session_id=sess9876",
			forbidden: []string{"mysecret123", "hunter2", "sess9876"},
			wantSub:   []string{"api_key=[REDACTED]", "password=[REDACTED]", "session_id=[REDACTED]"},
		},
		{
			name:    "normal error message preserved",
			raw:     "Uncaught TypeError: Cannot read properties of null (reading 'id') [gateway]",
			wantSub: []string{"Uncaught TypeError: Cannot read properties of null (reading 'id') [gateway]"},
		},
		{
			name:    "control characters collapsed",
			raw:     "line1\r\n\tline2\x1b[31merror",
			wantSub: []string{"line1 line2 [31merror"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := sanitizeConsoleMessage(tc.raw, tc.secrets...)
			for _, f := range tc.forbidden {
				if strings.Contains(got, f) {
					t.Errorf("sanitized message leaked %q: %q", f, got)
				}
			}
			for _, w := range tc.wantSub {
				if !strings.Contains(got, w) {
					t.Errorf("sanitized message %q missing expected %q", got, w)
				}
			}
		})
	}
}

func TestConsoleSummaryTruncationAndNoStack(t *testing.T) {
	longText := "Uncaught Error: " + strings.Repeat("é", 400)
	longURL := "https://example.com/" + strings.Repeat("p", 400) + "?token=secret#frag"
	line, ok := formatConsoleErrorSummary(mygo.ConsoleMessage{
		Level: mygo.ConsoleError,
		Text:  longText,
		URL:   longURL,
		Line:  7,
		Stack: "at boom (https://example.com/secret.js?key=stacksecret:1:2)",
	})
	if !ok {
		t.Fatal("expected error summary")
	}
	if strings.Contains(line, "stacksecret") || strings.Contains(line, "token=secret") {
		t.Fatalf("summary leaked stack or query secret: %q", line)
	}
	if strings.ContainsAny(line, "\r\n") {
		t.Fatalf("summary must be single-line: %q", line)
	}

	msg := sanitizeConsoleMessage(longText)
	if !utf8.ValidString(msg) || utf8.RuneCountInString(msg) > maxConsoleMessageLen || !strings.HasSuffix(msg, consoleTruncSuffix) {
		t.Fatalf("unexpected truncated message: valid=%v runes=%d suffix=%v", utf8.ValidString(msg), utf8.RuneCountInString(msg), strings.HasSuffix(msg, consoleTruncSuffix))
	}

	src := sanitizeConsoleSource(longURL)
	if !utf8.ValidString(src) || utf8.RuneCountInString(src) > maxConsoleSourceLen || !strings.HasSuffix(src, consoleTruncSuffix) {
		t.Fatalf("unexpected truncated source: valid=%v runes=%d suffix=%v", utf8.ValidString(src), utf8.RuneCountInString(src), strings.HasSuffix(src, consoleTruncSuffix))
	}
}

func TestHandleConsoleMessageWritesToBackendLog(t *testing.T) {
	var buf bytes.Buffer
	origOut := log.Writer()
	origFlags := log.Flags()
	log.SetOutput(&buf)
	log.SetFlags(0)
	t.Cleanup(func() {
		log.SetOutput(origOut)
		log.SetFlags(origFlags)
	})

	h := &desktopHost{secretValues: []string{"my-runtime-secret-token"}}

	// Non-error levels must produce zero output.
	h.handleConsoleMessage(mygo.ConsoleMessage{Level: mygo.ConsoleInfo, Text: "hello"})
	h.handleConsoleMessage(mygo.ConsoleMessage{Level: mygo.ConsoleWarn, Text: "careful"})
	h.handleConsoleMessage(mygo.ConsoleMessage{Level: mygo.ConsoleDebug, Text: "trace"})
	h.handleConsoleMessage(mygo.ConsoleMessage{Level: mygo.ConsoleLog, Text: "log"})
	if buf.Len() != 0 {
		t.Fatalf("non-error console messages produced log output: %q", buf.String())
	}

	// Error level writes sanitized structured summary.
	h.handleConsoleMessage(mygo.ConsoleMessage{
		Level: mygo.ConsoleError,
		Text:  "Uncaught Error: my-runtime-secret-token Authorization: Bearer secret123",
		URL:   "https://user:pass@example.com/assets/app.js?api_key=abc#hash",
		Line:  19,
	})
	out := buf.String()
	for _, want := range []string{
		"frontend_console",
		"level=error",
		`source="https://example.com/assets/app.js"`,
		"line=19",
		"message=",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("log output %q missing %q", out, want)
		}
	}
	for _, leak := range []string{"my-runtime-secret-token", "secret123", "user:pass", "api_key", "#hash"} {
		if strings.Contains(out, leak) {
			t.Errorf("log output leaked %q: %q", leak, out)
		}
	}
}
