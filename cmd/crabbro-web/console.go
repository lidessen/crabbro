package main

import (
	"fmt"
	"log"
	"net/url"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/egoist/mygo"
	"github.com/lidessen/crabbro/internal/scrub"
)

const (
	maxConsoleSourceLen  = 256
	maxConsoleMessageLen = 256
	consoleTruncSuffix   = "..."
)

var (
	consoleEmbeddedURLPattern = regexp.MustCompile(`[a-zA-Z][a-zA-Z0-9+.-]*://[^\s"'<>)]+`)
	consoleRelativeQueryPattern = regexp.MustCompile(`([^\s"'<>?]+)\?[A-Za-z0-9_.-]+=[^\s"'<>#)]*(?:#[^\s"'<>)]*)?`)
	consoleBodyPattern = regexp.MustCompile(`(?im)\b(?:request[-_]?body|response[-_]?body|raw[-_]?body|body|payload)\b["']?\s*[:=]\s*.*$`)
	consoleQuotedHeaderPattern = regexp.MustCompile(`(?i)(["']?(?:(?:proxy-)?authorization|(?:set-)?cookie|x-(?:api-key|goog-api-key|auth-token|session-token|csrf-token)|api-key)["']?\s*[:=]\s*)(?:"[^"]*"|'[^']*')`)
	consoleHeaderLinePattern = regexp.MustCompile(`(?im)(["']?(?:(?:proxy-)?authorization|(?:set-)?cookie|x-(?:api-key|goog-api-key|auth-token|session-token|csrf-token)|api-key)["']?\s*[:=]\s*)[^\r\n]*`)
	consoleAuthSchemePattern = regexp.MustCompile(`(?i)\b(bearer|basic)\s+[^\s"',;)}]+`)
	consoleJSONObjectPattern = regexp.MustCompile(`\{[^\r\n]*\}|\{[^\r\n]*$`)
	consoleJSONArrayPattern = regexp.MustCompile(`\[\s*[\{"][^\r\n]*\]|\[\s*[\{"][^\r\n]*$`)
	consoleSensitiveKVPattern = regexp.MustCompile(`(?i)(\b(?:api[-_]?key|apikey|access[-_]?token|refresh[-_]?token|id[-_]?token|auth[-_]?token|token|secret|client[-_]?secret|password|passwd|pwd|cookie|set[-_]?cookie|session(?:[-_]?id)?|credential(?:s)?|key)\b["']?\s*[:=]\s*)(?:"[^"]*"|'[^']*'|[^\s,;&)}]+)`)
	consoleTokenPattern = regexp.MustCompile(`\b(?:eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}|sk-[A-Za-z0-9._-]{8,}|gh[pousr]_[A-Za-z0-9_]{8,}|github_pat_[A-Za-z0-9_]{8,}|xox[baprs]-[A-Za-z0-9-]{8,}|AKIA[0-9A-Z]{16}|AIza[0-9A-Za-z_-]{20,}|[a-fA-F0-9]{32,})\b`)
)

type consoleErrorSummary struct {
	Level   mygo.ConsoleLevel
	Source  string
	Line    int
	Message string
}

// summarizeConsoleError filters for error/uncaught-exception console messages
// and returns a sanitized, bounded summary safe for diagnostic logging.
func summarizeConsoleError(m mygo.ConsoleMessage, secrets ...string) (consoleErrorSummary, bool) {
	if m.Level != mygo.ConsoleError {
		return consoleErrorSummary{}, false
	}
	line := m.Line
	if line < 0 {
		line = 0
	}
	return consoleErrorSummary{
		Level:   m.Level,
		Source:  sanitizeConsoleSource(m.URL, secrets...),
		Line:    line,
		Message: sanitizeConsoleMessage(m.Text, secrets...),
	}, true
}

// formatConsoleErrorSummary formats an error-level console message as a
// single-line structured log record. Non-error levels return ok=false.
func formatConsoleErrorSummary(m mygo.ConsoleMessage, secrets ...string) (string, bool) {
	s, ok := summarizeConsoleError(m, secrets...)
	if !ok {
		return "", false
	}
	return fmt.Sprintf("frontend_console level=%s source=%q line=%d message=%q", s.Level, s.Source, s.Line, s.Message), true
}

// sanitizeConsoleSource strips userinfo, query parameters, fragments, secrets,
// and control characters from a console message source URL and truncates it.
func sanitizeConsoleSource(raw string, secrets ...string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	s = scrub.ScrubText(s, secrets...)
	s = stripURLParts(s)
	s = consoleTokenPattern.ReplaceAllString(s, scrub.RedactedPlaceholder)
	s = normalizeConsoleWhitespace(s)
	return truncateRunes(s, maxConsoleSourceLen)
}

// sanitizeConsoleMessage removes credentials, auth/cookie headers, bearer/API
// tokens, URL userinfo/query/fragment segments, and request/response bodies
// from a console message before collapsing whitespace and truncating.
func sanitizeConsoleMessage(raw string, secrets ...string) string {
	if raw == "" {
		return ""
	}
	s := scrub.ScrubText(raw, secrets...)
	s = consoleEmbeddedURLPattern.ReplaceAllStringFunc(s, func(match string) string {
		trimmed := strings.TrimRight(match, ".,;:!?")
		trail := match[len(trimmed):]
		return stripURLParts(trimmed) + trail
	})
	s = consoleRelativeQueryPattern.ReplaceAllString(s, "$1")
	s = consoleBodyPattern.ReplaceAllStringFunc(s, func(match string) string {
		if idx := strings.IndexAny(match, ":="); idx >= 0 {
			return strings.TrimRight(match[:idx+1], " \t") + " " + scrub.RedactedPlaceholder
		}
		return scrub.RedactedPlaceholder
	})
	s = consoleQuotedHeaderPattern.ReplaceAllString(s, "${1}"+scrub.RedactedPlaceholder)
	s = consoleHeaderLinePattern.ReplaceAllString(s, "${1}"+scrub.RedactedPlaceholder)
	s = consoleAuthSchemePattern.ReplaceAllString(s, "${1} "+scrub.RedactedPlaceholder)
	s = consoleJSONObjectPattern.ReplaceAllString(s, scrub.RedactedPlaceholder)
	s = consoleJSONArrayPattern.ReplaceAllString(s, scrub.RedactedPlaceholder)
	s = consoleSensitiveKVPattern.ReplaceAllString(s, "${1}"+scrub.RedactedPlaceholder)
	s = consoleTokenPattern.ReplaceAllString(s, scrub.RedactedPlaceholder)
	s = normalizeConsoleWhitespace(s)
	return truncateRunes(s, maxConsoleMessageLen)
}

func stripURLParts(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return stripURLPartsFallback(raw)
	}
	if u.Opaque != "" {
		return strings.ToLower(u.Scheme) + ":"
	}
	u.User = nil
	u.RawQuery = ""
	u.ForceQuery = false
	u.Fragment = ""
	u.RawFragment = ""
	return u.String()
}

func stripURLPartsFallback(raw string) string {
	s := raw
	if idx := strings.IndexAny(s, "?#"); idx >= 0 {
		s = s[:idx]
	}
	if schemeEnd := strings.Index(s, "://"); schemeEnd >= 0 {
		rest := s[schemeEnd+3:]
		pathStart := strings.IndexByte(rest, '/')
		authority := rest
		suffix := ""
		if pathStart >= 0 {
			authority = rest[:pathStart]
			suffix = rest[pathStart:]
		}
		if at := strings.LastIndexByte(authority, '@'); at >= 0 {
			authority = authority[at+1:]
		}
		s = s[:schemeEnd+3] + authority + suffix
	}
	return s
}

func normalizeConsoleWhitespace(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	pendingSpace := false
	for _, r := range s {
		if r < 0x20 || r == 0x7f || r == ' ' {
			if b.Len() > 0 {
				pendingSpace = true
			}
			continue
		}
		if pendingSpace {
			b.WriteByte(' ')
			pendingSpace = false
		}
		b.WriteRune(r)
	}
	return b.String()
}

func truncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	suffixRunes := utf8.RuneCountInString(consoleTruncSuffix)
	if maxRunes <= suffixRunes {
		return string([]rune(s)[:maxRunes])
	}
	limit := maxRunes - suffixRunes
	var b strings.Builder
	count := 0
	for _, r := range s {
		if count >= limit {
			break
		}
		b.WriteRune(r)
		count++
	}
	b.WriteString(consoleTruncSuffix)
	return b.String()
}

func (h *desktopHost) handleConsoleMessage(m mygo.ConsoleMessage) {
	summary, ok := formatConsoleErrorSummary(m, h.secretValues...)
	if !ok {
		return
	}
	logf := h.logf
	if logf == nil {
		logf = log.Printf
	}
	logf("%s", summary)
}
