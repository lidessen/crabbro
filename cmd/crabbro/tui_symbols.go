package main

import (
	"io"
	"os"
	"runtime"
	"strconv"
	"strings"
)

// tuiSymbolMode selects the semantic symbol set used by interactive controls,
// progress output, and structured logs.
type tuiSymbolMode int

const (
	tuiSymbolsUnset tuiSymbolMode = iota
	tuiSymbolsUnicode
	tuiSymbolsASCII
	tuiSymbolsAccessible
)

// tuiSymbols is the single semantic symbol table for the CLI. Every control,
// progress line, and log line derives its glyphs from this table so Unicode,
// ASCII, and ACCESSIBLE=1 fallbacks stay consistent.
type tuiSymbols struct {
	mode tuiSymbolMode

	Success    string
	Failure    string
	Warning    string
	Pending    string
	Skip       string
	Cancel     string
	Current    string
	Selected   string
	Unselected string
	Disabled   string
	Info       string
	Collapsed  string
	Expanded   string

	// Rail skeleton glyphs shared by every L1/L2 interactive flow.
	RailTop    string
	RailBottom string
	Rule       string
	Active     string
	Settled    string

	PasswordMask string
	Frame        func(i int) string
	ScrollUp     func(n int) string
	ScrollDown   func(n int) string

	// CurrentSuffix is appended to the highlighted row in ACCESSIBLE line mode.
	CurrentSuffix string
}

func tuiUnicodeSymbols() tuiSymbols {
	return tuiSymbols{
		mode:         tuiSymbolsUnicode,
		Success:      "✔",
		Failure:      "✖",
		Warning:      "!",
		Pending:      "·",
		Skip:         "–",
		Cancel:       "■",
		Current:      "❯",
		Selected:     "◉",
		Unselected:   "◯",
		Disabled:     "⊘",
		Info:         "ℹ",
		Collapsed:    "▸",
		Expanded:     "▾",
		RailTop:      "┌",
		RailBottom:   "└",
		Rule:         "│",
		Active:       "◆",
		Settled:      "◇",
		PasswordMask: "••••••",
		Frame: func(i int) string {
			frames := []rune("⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏")
			return string(frames[i%len(frames)])
		},
		ScrollUp: func(n int) string {
			return "↑ " + strconv.Itoa(n) + " more"
		},
		ScrollDown: func(n int) string {
			return "↓ " + strconv.Itoa(n) + " more"
		},
	}
}

func tuiASCIISymbols() tuiSymbols {
	return tuiSymbols{
		mode:         tuiSymbolsASCII,
		Success:      "[ok]",
		Failure:      "[fail]",
		Warning:      "[warn]",
		Pending:      "[.]",
		Skip:         "[skip]",
		Cancel:       "[cancel]",
		Current:      ">",
		Selected:     "[x]",
		Unselected:   "[ ]",
		Disabled:     "[disabled]",
		Info:         "[info]",
		Collapsed:    "[+]",
		Expanded:     "[-]",
		RailTop:      "+",
		RailBottom:   "+",
		Rule:         "|",
		Active:       "*",
		Settled:      "[.]",
		PasswordMask: "******",
		Frame: func(i int) string {
			frames := []string{"/", "-", "\\", "|"}
			return frames[i%len(frames)]
		},
		ScrollUp: func(n int) string {
			return "^ " + strconv.Itoa(n) + " more"
		},
		ScrollDown: func(n int) string {
			return "v " + strconv.Itoa(n) + " more"
		},
	}
}

func tuiAccessibleSymbols() tuiSymbols {
	return tuiSymbols{
		mode:          tuiSymbolsAccessible,
		Success:       "ok:",
		Failure:       "fail:",
		Warning:       "warn:",
		Pending:       "pending:",
		Skip:          "skip:",
		Cancel:        "cancel:",
		Current:       ">",
		Selected:      "[x]",
		Unselected:    "[ ]",
		Disabled:      "[disabled]",
		Info:          "info:",
		Collapsed:     "[+]",
		Expanded:      "[-]",
		RailTop:       "+",
		RailBottom:    "+",
		Rule:          "|",
		Active:        "?",
		Settled:       "ok:",
		PasswordMask:  "******",
		Frame:         func(int) string { return "" },
		ScrollUp:      func(n int) string { return "more above: " + strconv.Itoa(n) },
		ScrollDown:    func(n int) string { return "more below: " + strconv.Itoa(n) },
		CurrentSuffix: " (current)",
	}
}

// envTruthy follows the shared bool vocabulary used by APP_NO_PROMPT and
// ACCESSIBLE: "1", "true", "yes", and "on" enable; empty and explicit
// negative values disable.
func envTruthy(name string) bool {
	raw := strings.TrimSpace(strings.ToLower(os.Getenv(name)))
	switch raw {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

func tuiAccessibleEnabled() bool {
	return envTruthy("ACCESSIBLE")
}

func tuiExplicitASCII() bool {
	return envTruthy("CRABBRO_ASCII") || envTruthy("ASCII")
}

// tuiLocaleSupportsUTF8 reports whether the active locale declares UTF-8.
func tuiLocaleSupportsUTF8() bool {
	for _, name := range []string{"LC_ALL", "LC_CTYPE", "LANG"} {
		value := os.Getenv(name)
		if value == "" {
			continue
		}
		lower := strings.ToLower(value)
		return strings.Contains(lower, "utf-8") || strings.Contains(lower, "utf8")
	}
	// macOS terminals default to UTF-8 when no locale is configured.
	return runtime.GOOS == "darwin"
}

// tuiUnicodeAllowed reports whether Unicode symbols may be rendered on out.
func tuiUnicodeAllowed(out io.Writer) bool {
	if tuiAccessibleEnabled() || tuiExplicitASCII() {
		return false
	}
	if strings.EqualFold(os.Getenv("TERM"), "dumb") {
		return false
	}
	if !tuiLocaleSupportsUTF8() {
		return false
	}
	if file, ok := out.(*os.File); ok {
		return tuiIsTerminal(file)
	}
	// Non-file writers (tests, in-memory buffers) act as a human TTY.
	return true
}

// tuiSymbolsFor picks the symbol set for out.
func tuiSymbolsFor(out io.Writer) tuiSymbols {
	if tuiAccessibleEnabled() {
		return tuiAccessibleSymbols()
	}
	if tuiUnicodeAllowed(out) {
		return tuiUnicodeSymbols()
	}
	return tuiASCIISymbols()
}

// tuiLogSymbols returns the sequential-log symbol set used when animation is
// disabled (non-TTY, CI, --json, or ACCESSIBLE=1).
func tuiLogSymbols() tuiSymbols {
	if tuiAccessibleEnabled() {
		return tuiAccessibleSymbols()
	}
	sym := tuiASCIISymbols()
	sym.Success = "ok:"
	sym.Failure = "fail:"
	sym.Cancel = "cancel:"
	sym.Warning = "warn:"
	sym.Skip = "skip:"
	sym.Pending = "pending:"
	return sym
}

// tuiKeyHint picks the Unicode or ASCII/ACCESSIBLE key hint text.
func tuiKeyHint(sym tuiSymbols, unicodeHint, plainHint string) string {
	if sym.mode == tuiSymbolsUnicode {
		return unicodeHint
	}
	return plainHint
}

func tuiSelectHintFor(sym tuiSymbols) string {
	return tuiKeyHint(sym, tuiSelectHint, "up/down move; type to filter; enter confirm; esc cancel")
}
