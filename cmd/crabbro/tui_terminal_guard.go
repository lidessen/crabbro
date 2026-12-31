package main

import (
	"errors"
	"io"
	"sync"
)

// tuiGuardEntry is one registered terminal restore hook. restore is idempotent
// so normal returns, panics, and signal cleanup can all call it safely.
type tuiGuardEntry struct {
	once    sync.Once
	fn      func() error
	err     error
	guard   *tuiTerminalGuard
	skipped bool
}

func (e *tuiGuardEntry) restore() error {
	if e.skipped {
		return nil
	}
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
//
// Once restoreAll has run, the guard is permanently closed for the process
// lifetime: later registrations and writes are rejected/suppressed so an
// in-flight prompt or spinner can never re-hide the cursor, re-enable bracketed
// paste, or redraw a frame after terminal restoration.
type tuiTerminalGuard struct {
	// writeMu serializes all guarded terminal writes with restoreAll. Lock
	// order is always writeMu -> mu.
	writeMu sync.Mutex
	mu      sync.Mutex
	entries []*tuiGuardEntry
	closed  bool
}

// register adds a restore hook. If the guard is already closed the hook is
// skipped so stale cleanup cannot mutate terminal state after restoreAll.
func (g *tuiTerminalGuard) register(fn func() error) *tuiGuardEntry {
	entry := &tuiGuardEntry{fn: fn, guard: g}
	g.mu.Lock()
	if g.closed {
		entry.skipped = true
		g.mu.Unlock()
		return entry
	}
	g.entries = append(g.entries, entry)
	g.mu.Unlock()
	return entry
}

// registerOpen atomically checks the restored latch and registers fn.
func (g *tuiTerminalGuard) registerOpen(fn func() error) (*tuiGuardEntry, bool) {
	entry := &tuiGuardEntry{fn: fn, guard: g}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed {
		return nil, false
	}
	g.entries = append(g.entries, entry)
	return entry, true
}

// startSession validates the closed latch, runs start (for example termios raw
// mode), and registers the returned restore hook without allowing restoreAll
// to interleave between those steps.
func (g *tuiTerminalGuard) startSession(start func() (func() error, error)) (*tuiGuardEntry, error) {
	g.writeMu.Lock()
	defer g.writeMu.Unlock()
	g.mu.Lock()
	closed := g.closed
	g.mu.Unlock()
	if closed {
		return nil, errTUIInterrupted
	}
	restore, err := start()
	if err != nil {
		return nil, err
	}
	if restore == nil {
		restore = func() error { return nil }
	}
	entry := &tuiGuardEntry{fn: restore, guard: g}
	g.mu.Lock()
	if g.closed {
		// Defensive: writeMu excludes restoreAll, but keep the latch explicit.
		g.mu.Unlock()
		_ = restore()
		return nil, errTUIInterrupted
	}
	g.entries = append(g.entries, entry)
	g.mu.Unlock()
	return entry, nil
}

// writeIfOpen runs fn while holding writeMu only when the guard has not been
// restored. After restoreAll, fn is suppressed and returns nil.
func (g *tuiTerminalGuard) writeIfOpen(fn func() error) error {
	g.writeMu.Lock()
	defer g.writeMu.Unlock()
	g.mu.Lock()
	closed := g.closed
	g.mu.Unlock()
	if closed {
		return nil
	}
	return fn()
}

// isClosed reports whether restoreAll has permanently closed the guard.
func (g *tuiTerminalGuard) isClosed() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.closed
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

// restoreAll closes the guard and restores every active terminal state in
// reverse order. It is safe to call from a signal handler and concurrently
// with normal cleanup. Subsequent calls are no-ops.
func (g *tuiTerminalGuard) restoreAll() error {
	g.writeMu.Lock()
	defer g.writeMu.Unlock()
	g.mu.Lock()
	if g.closed {
		g.mu.Unlock()
		return nil
	}
	g.closed = true
	entries := g.entries
	g.entries = nil
	g.mu.Unlock()
	var err error
	for i := len(entries) - 1; i >= 0; i-- {
		err = errors.Join(err, entries[i].restore())
	}
	return err
}

// resetForTest reopens a closed guard between isolated tests. Production code
// never calls this; restoreAll is terminal for the process.
func (g *tuiTerminalGuard) resetForTest() {
	g.writeMu.Lock()
	defer g.writeMu.Unlock()
	g.mu.Lock()
	g.closed = false
	g.entries = nil
	g.mu.Unlock()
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
	accessible  bool
}

func (s *tuiPromptSession) restore() error {
	var err error
	if s.accessible {
		// ACCESSIBLE line mode emits no cursor/paste control sequences.
		if s.restoreTerm != nil {
			err = errors.Join(err, s.restoreTerm())
		}
		return err
	}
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
