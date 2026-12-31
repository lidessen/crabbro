package main

import (
	"fmt"
	"io"
)

// tuiStatus is the terminal state of an interactive control or rail flow.
type tuiStatus int

const (
	tuiStatusSuccess tuiStatus = iota
	tuiStatusFailed
	tuiStatusCanceled
)

// tuiRailWriter renders the single Rail skeleton shared by all interactive
// flows (secrets entry, gateway auth provisioning, confirmations). Keeping the
// glyphs in one place prevents commands from drifting into mixed box styles.
type tuiRailWriter struct {
	out io.Writer
	sym tuiSymbols
}

func newTUIRailWriter(out io.Writer) *tuiRailWriter {
	return &tuiRailWriter{out: out, sym: tuiSymbolsFor(out)}
}

func (r *tuiRailWriter) header(title string) error {
	_, err := fmt.Fprintf(r.out, "%s  %s\n", r.sym.RailTop, title)
	return err
}

func (r *tuiRailWriter) line(text string) error {
	_, err := fmt.Fprintf(r.out, "%s  %s\n", r.sym.Rule, text)
	return err
}

func (r *tuiRailWriter) footer(status tuiStatus, message string) error {
	symbol := r.sym.Success
	switch status {
	case tuiStatusFailed:
		symbol = r.sym.Failure
	case tuiStatusCanceled:
		symbol = r.sym.Cancel
	}
	_, err := fmt.Fprintf(r.out, "%s  %s %s\n", r.sym.RailBottom, symbol, message)
	return err
}

// tuiRailSummaryLine renders a settled question row in the Rail skeleton.
func tuiRailSummaryLine(out io.Writer, sym tuiSymbols, label, value string) error {
	_, err := fmt.Fprintf(out, "%s  %s  %s\n", sym.Settled, label, value)
	return err
}
