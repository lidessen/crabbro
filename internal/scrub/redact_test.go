package scrub

import (
	"strings"
	"testing"
)

func TestRedactPatterns(t *testing.T) {
	in := "GET https://example.test/v1?token=supersecret&keep=yes\nAuthorization: Bearer abcdef123456\n{\"password\":\"hunter2\",\"name\":\"ok\"}\nkey=sk-abcdefghijk"
	got := RedactPatterns(in)
	for _, secret := range []string{"supersecret", "abcdef123456", "hunter2", "sk-abcdefghijk"} {
		if strings.Contains(got, secret) {
			t.Fatalf("RedactPatterns leaked %q in %q", secret, got)
		}
	}
	if !strings.Contains(got, "keep=yes") || !strings.Contains(got, `"name":"ok"`) {
		t.Fatalf("RedactPatterns removed non-sensitive data: %q", got)
	}
}

func TestRedactPatternsIdempotent(t *testing.T) {
	for _, in := range []string{
		"Authorization: Bearer abcdef123456",
		"token=supersecret123&keep=yes",
		`{"password":"hunter2","token":"abc123"}`,
	} {
		once := RedactPatterns(in)
		if twice := RedactPatterns(once); twice != once {
			t.Fatalf("RedactPatterns not idempotent for %q: %q -> %q", in, once, twice)
		}
	}
}

func TestSanitizeTerminal(t *testing.T) {
	in := "safe\x1b[31mred\x1b[0m \x1b]8;;https://evil\x07link\x1b]8;;\x07 \x1b]0;title\x07 done\x07 \u202eevil"
	got := SanitizeTerminal(in)
	for _, bad := range []string{"\x1b", "\x07", "\u202e", "[31m", "]8;;"} {
		if strings.Contains(got, bad) {
			t.Fatalf("SanitizeTerminal left %q in %q", bad, got)
		}
	}
	if !strings.Contains(got, "safe") || !strings.Contains(got, "done") {
		t.Fatalf("SanitizeTerminal lost safe text: %q", got)
	}
	if got2 := SanitizeTerminal(got); got2 != got {
		t.Fatalf("SanitizeTerminal not deterministic/idempotent: %q vs %q", got, got2)
	}
	line := SanitizeTerminalLine("a\nb\tc\rd")
	if strings.ContainsAny(line, "\n\t\r") || !strings.Contains(line, `\n`) || !strings.Contains(line, `\t`) || !strings.Contains(line, `\r`) {
		t.Fatalf("SanitizeTerminalLine = %q", line)
	}
	block := SanitizeTerminalBlock("a\r\n\x1b[2Jb\rc")
	if strings.Contains(block, "\x1b") || strings.Contains(block, "\r") || strings.Contains(block, "[2J") {
		t.Fatalf("SanitizeTerminalBlock leaked escapes: %q", block)
	}
}

func TestSanitizeTSVField(t *testing.T) {
	in := "a\tb\nc\rd\\e\x1b[31mred\x1b[0m\x07\u202e"
	got := SanitizeTSVField(in)
	want := `a\tb\nc\rd\\ered\u0007\u202e`
	if got != want {
		t.Fatalf("SanitizeTSVField = %q, want %q", got, want)
	}
	if strings.ContainsAny(got, "\t\n\r\x1b\x07") {
		t.Fatalf("TSV field contains raw delimiters/controls: %q", got)
	}
}
