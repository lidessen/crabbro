package scrub

import (
	"fmt"
	"regexp"
	"strings"
)

var (
	authHeaderLinePattern  = regexp.MustCompile(`(?im)^\s*((?:proxy-)?authorization|(?:set-)?cookie|x-api-key|x-goog-api-key|x-auth-token|x-session-token|x-csrf-token)\s*:\s*.*$`)
	authHeaderKVPattern    = regexp.MustCompile(`(?i)(["']?(?:(?:proxy-)?authorization|(?:set-)?cookie|x-api-key|x-goog-api-key|x-auth-token|x-session-token|x-csrf-token|api-key)["']?\s*[:=]\s*)(?:"[^"]*"|'[^']*'|[^\r\n,;}]+)`)
	authSchemePattern      = regexp.MustCompile(`(?i)\b(bearer|basic)\s+[A-Za-z0-9._~+/=-]{4,}`)
	sensitiveKVPattern     = regexp.MustCompile(`(?i)(\b(?:api[-_]?key|apikey|access[-_]?token|refresh[-_]?token|id[-_]?token|auth[-_]?token|token|secret|client[-_]?secret|password|passwd|pwd|cookie|session(?:[-_]?id)?|credential(?:s)?|authorization)["']?\s*[:=]\s*)(?:"[^"]*"|'[^']*'|\[REDACTED\]|[^\s,;&)}\]]+)`)
	credentialTokenPattern = regexp.MustCompile(`\b(?:eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}|sk-[A-Za-z0-9._-]{8,}|gh[pousr]_[A-Za-z0-9_]{8,}|github_pat_[A-Za-z0-9_]{8,}|xox[baprs]-[A-Za-z0-9-]{8,}|AKIA[0-9A-Z]{16}|AIza[0-9A-Za-z_-]{20,})\b`)
	privateKeyPattern      = regexp.MustCompile(`(?s)-----BEGIN [A-Z ]*PRIVATE KEY-----.*?-----END [A-Z ]*PRIVATE KEY-----`)
	embeddedURLPattern     = regexp.MustCompile(`[a-zA-Z][a-zA-Z0-9+.-]*://[^\s"'<>)]+`)
)

// RedactPatterns applies deterministic, fail-closed redaction to common
// credential shapes in free-form text (headers, key/value secrets, bearer
// tokens, private keys, and embedded URL query credentials). It complements
// ScrubText for known resolved secret values.
func RedactPatterns(s string) string {
	if s == "" {
		return s
	}
	s = privateKeyPattern.ReplaceAllString(s, RedactedPlaceholder)
	s = embeddedURLPattern.ReplaceAllStringFunc(s, func(match string) string {
		trimmed := strings.TrimRight(match, ".,;:!?")
		trail := match[len(trimmed):]
		return ScrubURL(trimmed) + trail
	})
	s = authHeaderLinePattern.ReplaceAllStringFunc(s, func(match string) string {
		if idx := strings.IndexAny(match, ":="); idx >= 0 {
			return strings.TrimRight(match[:idx+1], " \t") + " " + RedactedPlaceholder
		}
		return RedactedPlaceholder
	})
	s = authHeaderKVPattern.ReplaceAllString(s, "${1}"+RedactedPlaceholder)
	s = authSchemePattern.ReplaceAllString(s, "${1} "+RedactedPlaceholder)
	s = sensitiveKVPattern.ReplaceAllString(s, "${1}"+RedactedPlaceholder)
	s = credentialTokenPattern.ReplaceAllString(s, RedactedPlaceholder)
	return s
}

// SanitizeTerminal removes terminal escape sequences (CSI, OSC, DCS/PM/APC and
// two-byte ESC sequences) and escapes remaining control characters and
// bidirectional formatting characters so external text can be written to a
// terminal deterministically without injecting escapes. Newlines and tabs are
// preserved; use SanitizeTerminalLine for single-line fields.
func SanitizeTerminal(s string) string {
	if s == "" {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	runes := []rune(s)
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		if r == 0x1b {
			i += consumeEscape(runes, i)
			continue
		}
		if r == 0x9b || r == 0x9d || r == 0x90 || r == 0x98 || r == 0x9e || r == 0x9f {
			i += consumeC1Sequence(runes, i, r)
			continue
		}
		switch {
		case r == '\n' || r == '\t':
			b.WriteRune(r)
		case r == '\r':
			b.WriteString(`\r`)
		case r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f):
			fmt.Fprintf(&b, `\u%04x`, r)
		case isBidiOrInvisible(r):
			fmt.Fprintf(&b, `\u%04x`, r)
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// SanitizeTerminalLine sanitizes external text for a single-line terminal
// field. Newlines, carriage returns, and tabs are rendered as visible escapes.
func SanitizeTerminalLine(s string) string {
	s = SanitizeTerminal(s)
	s = strings.ReplaceAll(s, "\n", `\n`)
	s = strings.ReplaceAll(s, "\t", `\t`)
	return s
}

// SanitizeTerminalBlock sanitizes multi-line external text while keeping line
// boundaries readable. Carriage returns are normalized to newlines.
func SanitizeTerminalBlock(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	return SanitizeTerminal(s)
}

// consumeEscape consumes an ESC-initiated sequence starting at runes[i] and
// returns the number of additional runes consumed after ESC.
func consumeEscape(runes []rune, i int) int {
	if i+1 >= len(runes) {
		return 0
	}
	next := runes[i+1]
	switch next {
	case '[':
		// CSI: parameter/intermediate bytes followed by a final byte 0x40-0x7E.
		for j := i + 2; j < len(runes); j++ {
			if runes[j] >= 0x40 && runes[j] <= 0x7e {
				return j - i
			}
		}
		return len(runes) - i - 1
	case ']', 'P', '^', '_', 'X':
		// OSC/DCS/SOS/PM/APC: terminated by BEL or ST (ESC \).
		for j := i + 2; j < len(runes); j++ {
			if runes[j] == 0x07 {
				return j - i
			}
			if runes[j] == 0x1b && j+1 < len(runes) && runes[j+1] == '\\' {
				return j + 1 - i
			}
		}
		return len(runes) - i - 1
	default:
		// Two-byte ESC sequence.
		return 1
	}
}

func consumeC1Sequence(runes []rune, i int, c1 rune) int {
	switch c1 {
	case 0x9b:
		for j := i + 1; j < len(runes); j++ {
			if runes[j] >= 0x40 && runes[j] <= 0x7e {
				return j - i
			}
		}
		return len(runes) - i - 1
	case 0x9d, 0x90, 0x98, 0x9e, 0x9f:
		for j := i + 1; j < len(runes); j++ {
			if runes[j] == 0x07 || runes[j] == 0x9c {
				return j - i
			}
			if runes[j] == 0x1b && j+1 < len(runes) && runes[j+1] == '\\' {
				return j + 1 - i
			}
		}
		return len(runes) - i - 1
	default:
		return 0
	}
}

func isBidiOrInvisible(r rune) bool {
	switch {
	case r == 0x061c || r == 0x200e || r == 0x200f || r == 0x2028 || r == 0x2029 || r == 0xfeff:
		return true
	case r >= 0x202a && r <= 0x202e:
		return true
	case r >= 0x2066 && r <= 0x2069:
		return true
	default:
		return false
	}
}

// RemoveTerminalEscapes removes ANSI CSI/OSC/DCS/PM/APC and two-byte ESC
// sequences without altering other control characters. It is used by TSV and
// structured field escaping where callers apply their own control escaping.
func RemoveTerminalEscapes(s string) string {
	if s == "" {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	runes := []rune(s)
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		if r == 0x1b {
			i += consumeEscape(runes, i)
			continue
		}
		if r == 0x9b || r == 0x9d || r == 0x90 || r == 0x98 || r == 0x9e || r == 0x9f {
			i += consumeC1Sequence(runes, i, r)
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// SanitizeTSVField makes an external value safe for a single TSV field. ANSI
// escape sequences are removed; backslash, tab, newline, and carriage return
// are escaped as \\, \t, \n, and \r; other control, C1, and bidi characters are
// rendered as visible \uXXXX escapes so one record always stays on one line.
func SanitizeTSVField(s string) string {
	s = RemoveTerminalEscapes(s)
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch r {
		case '\\':
			b.WriteString(`\\`)
		case '\t':
			b.WriteString(`\t`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		default:
			if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) || isBidiOrInvisible(r) {
				fmt.Fprintf(&b, `\u%04x`, r)
			} else {
				b.WriteRune(r)
			}
		}
	}
	return b.String()
}

// RedactAny recursively applies RedactPatterns to strings in arbitrary JSON-like
// values without changing container shapes.
func RedactAny(v any) any {
	switch t := v.(type) {
	case string:
		return RedactPatterns(t)
	case []string:
		out := make([]string, len(t))
		for i, s := range t {
			out[i] = RedactPatterns(s)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, item := range t {
			out[i] = RedactAny(item)
		}
		return out
	case map[string]string:
		out := make(map[string]string, len(t))
		for k, item := range t {
			out[k] = RedactPatterns(item)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, item := range t {
			out[k] = RedactAny(item)
		}
		return out
	default:
		return v
	}
}
