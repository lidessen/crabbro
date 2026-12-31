package main

import (
	"errors"
	"io"
	"sync"
)

// tuiGuardEntry is one registered terminal restore hook. restore is idempotent
// so normal returns, panics, and signal cleanup can all call it safely.
type tuiGuardEntry struct {
	once  sync.Once
	fn    func() error
	err   error
	guard *tuiTerminalGuard
}

func (e *tuiGuardEntry) restore() error {
	e.once.Do(func() {
		e.err = e.fn()
		if e.guard != nil {
			e.guard.remove(e)
		}
	})
	return e.err
}

// tuiTerminalGuard is the centralized registry for every terminal state change
// (raw mode / termios, cursor visibility, bracketed paste, transient lines).
// Restores run in reverse registration order on normal return, error, panic,
// and SIGINT/SIGTERM.
type tuiTerminalGuard struct {
	mu      sync.Mutex
	entries []*tuiGuardEntry
}

func (g *tuiTerminalGuard) register(fn func() error) *tuiGuardEntry {
	entry := &tuiGuardEntry{fn: fn, guard: g}
	g.mu.Lock()
	g.entries = append(g.entries, entry)
	g.mu.Unlock()
	return entry
}

func (g *tuiTerminalGuard) remove(target *tuiGuardEntry) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for i, entry := range g.entries {
		if entry == target {
			g.entries = append(g.entries[:i], g.entries[i+1:]...)
			return
		}
	}
}

// restoreAll restores every active terminal state in reverse order. It is
// safe to call from a signal handler and concurrently with normal cleanup.
func (g *tuiTerminalGuard) restoreAll() error {
	g.mu.Lock()
	entries := g.entries
	g.entries = nil
	g.mu.Unlock()
	var err error
	for i := len(entries) - 1; i >= 0; i-- {
		err = errors.Join(err, entries[i].restore())
	}
	return err
}

func (g *tuiTerminalGuard) activeCount() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.entries)
}

var terminalGuard tuiTerminalGuard

// tuiPromptSession owns the terminal state of one inline prompt: termios raw
// mode, hidden cursor, bracketed paste, and the transient frame.
type tuiPromptSession struct {
	out         io.Writer
	frame       *tuiFrame
	restoreTerm func() error
}

func (s *tuiPromptSession) restore() error {
	var err error
	if s.frame != nil {
		err = errors.Join(err, s.frame.clearAndWrite(tuiPasteOff+tuiShowCursor))
	} else {
		_, writeErr := io.WriteString(s.out, tuiPasteOff+tuiShowCursor)
		err = errors.Join(err, writeErr)
	}
	if s.restoreTerm != nil {
		err = errors.Join(err, s.restoreTerm())
	}
	return err
}
