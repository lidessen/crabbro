package main

import (
	"fmt"
	"io"
	"strings"
	"text/tabwriter"

	"github.com/lidessen/crabbro/internal/scrub"
)

// humanText makes an external or untrusted single-line field safe for human
// terminal output: credential patterns are redacted, ANSI/OSC/control escapes
// are removed or escaped, and bidi controls are rendered visibly.
func humanText(s string) string {
	return scrub.SanitizeTerminalLine(scrub.RedactPatterns(s))
}

// humanURL redacts URL userinfo and sensitive query parameters before applying
// terminal safety and credential-pattern redaction.
func humanURL(raw string) string {
	return humanText(scrub.ScrubURL(scrub.RedactPatterns(raw)))
}

// humanBlock makes a multi-line external payload (such as a captured body) safe
// for terminal display while preserving readable line boundaries.
func humanBlock(s string) string {
	return scrub.SanitizeTerminalBlock(scrub.RedactPatterns(s))
}

// humanTSV escapes one TSV field after credential redaction and terminal
// sequence removal.
func humanTSV(s string) string {
	return scrub.SanitizeTSVField(scrub.RedactPatterns(s))
}

// writeHumanTable renders a table for a TTY with aligned columns and degrades
// to stable TSV when stdout is not a terminal (pipes, redirects, CI).
func writeHumanTable(out io.Writer, headers []string, rows [][]string) error {
	if tuiIsTerminal(out) {
		tw := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
		if len(headers) > 0 {
			cells := make([]string, len(headers))
			for i, h := range headers {
				cells[i] = humanText(h)
			}
			fmt.Fprintln(tw, strings.Join(cells, "\t"))
		}
		for _, row := range rows {
			cells := make([]string, len(row))
			for i, cell := range row {
				cells[i] = humanText(cell)
			}
			fmt.Fprintln(tw, strings.Join(cells, "\t"))
		}
		return tw.Flush()
	}
	writeLine := func(cells []string) error {
		escaped := make([]string, len(cells))
		for i, cell := range cells {
			escaped[i] = humanTSV(cell)
		}
		_, err := fmt.Fprintln(out, strings.Join(escaped, "\t"))
		return err
	}
	if len(headers) > 0 {
		if err := writeLine(headers); err != nil {
			return err
		}
	}
	for _, row := range rows {
		if err := writeLine(row); err != nil {
			return err
		}
	}
	return nil
}

// redactHeaderValue redacts credential headers while preserving header names
// for human or JSON request detail views.
func redactHeaderValue(name, value string) string {
	lower := strings.ToLower(strings.TrimSpace(name))
	switch lower {
	case "authorization", "proxy-authorization", "cookie", "set-cookie",
		"x-api-key", "x-goog-api-key", "x-auth-token", "x-session-token", "x-csrf-token":
		if strings.TrimSpace(value) == "" {
			return value
		}
		return scrub.RedactedPlaceholder
	}
	return scrub.RedactPatterns(value)
}
