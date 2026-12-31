package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

var (
	errTUICanceled    = errors.New("terminal prompt canceled")
	errTUIInterrupted = errors.New("terminal prompt interrupted")
	errTUIKeyTimeout  = errors.New("terminal key timed out")
	errTUIUnavailable = errors.New("inline terminal prompts unavailable")
)

const (
	tuiHideCursor     = "\x1b[?25l"
	tuiShowCursor     = "\x1b[?25h"
	tuiPasteOn        = "\x1b[?2004h"
	tuiPasteOff       = "\x1b[?2004l"
	tuiSelectHint     = "↑/↓ move · type to filter · enter confirm · esc cancel"
	tuiSelectViewport = 8
	tuiSpinnerDelay   = 250 * time.Millisecond
	tuiSpinnerTick    = 100 * time.Millisecond
)

type tuiKey int

const (
	tuiIgnore tuiKey = iota
	tuiText
	tuiUp
	tuiDown
	tuiLeft
	tuiRight
	tuiTab
	tuiHome
	tuiEnd
	tuiPageUp
	tuiPageDown
	tuiEnter
	tuiCancel
	tuiInterrupt
	tuiBackspace
	tuiClear
	tuiPasteStart
	tuiPasteEnd
)

type tuiRead func(time.Duration) (byte, error)

type tuiKeyboard struct {
	read    tuiRead
	pasting bool
	pending []byte
}

func (k *tuiKeyboard) next() (tuiKey, string, error) {
	var b byte
	var err error
	if len(k.pending) > 0 {
		b = k.pending[0]
		k.pending = k.pending[1:]
	} else {
		b, err = k.read(0)
	}
	if err != nil {
		return tuiIgnore, "", err
	}
	if b == 27 {
		key, leftover, err := k.escape()
		if len(leftover) > 0 {
			k.pending = append(append([]byte{}, leftover...), k.pending...)
		}
		switch key {
		case tuiPasteStart:
			k.pasting = true
		case tuiPasteEnd:
			k.pasting = false
		default:
			if k.pasting {
				key = tuiIgnore
			}
		}
		return key, "", err
	}
	if !k.pasting {
		switch b {
		case '\r', '\n':
			return tuiEnter, "", nil
		case '\t':
			return tuiTab, "", nil
		case 3:
			return tuiInterrupt, "", nil
		case 8, 127:
			return tuiBackspace, "", nil
		case 21:
			return tuiClear, "", nil
		case 14:
			return tuiDown, "", nil
		case 16:
			return tuiUp, "", nil
		}
	}
	if b < 32 || b == 127 {
		return tuiIgnore, "", nil
	}
	data := []byte{b}
	for !utf8.FullRune(data) {
		next, err := k.read(50 * time.Millisecond)
		if errors.Is(err, errTUIKeyTimeout) || errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return tuiIgnore, "", err
		}
		data = append(data, next)
	}
	r, n := utf8.DecodeRune(data)
	k.pending = append(data[n:], k.pending...)
	if (r == utf8.RuneError && n == 1) || unicode.IsControl(r) {
		return tuiIgnore, "", nil
	}
	return tuiText, string(data[:n]), nil
}

func (k *tuiKeyboard) escape() (tuiKey, []byte, error) {
	const timeout = 50 * time.Millisecond
	b, err := k.read(timeout)
	if errors.Is(err, errTUIKeyTimeout) || errors.Is(err, io.EOF) {
		return tuiCancel, nil, nil
	}
	if err != nil {
		return tuiIgnore, nil, err
	}
	if b != '[' && b != 'O' {
		// Lone Esc: keep the followed byte for the next key event.
		return tuiCancel, []byte{b}, nil
	}
	var sequence []byte
	for {
		b, err := k.read(timeout)
		if errors.Is(err, errTUIKeyTimeout) || errors.Is(err, io.EOF) {
			return tuiIgnore, nil, nil
		}
		if err != nil {
			return tuiIgnore, nil, err
		}
		if len(sequence) < 16 {
			sequence = append(sequence, b)
		}
		if b >= '@' && b <= '~' {
			break
		}
	}
	switch string(sequence) {
	case "A":
		return tuiUp, nil, nil
	case "B":
		return tuiDown, nil, nil
	case "C":
		return tuiRight, nil, nil
	case "D":
		return tuiLeft, nil, nil
	case "H", "1~", "7~":
		return tuiHome, nil, nil
	case "F", "4~", "8~":
		return tuiEnd, nil, nil
	case "5~":
		return tuiPageUp, nil, nil
	case "6~":
		return tuiPageDown, nil, nil
	case "200~":
		return tuiPasteStart, nil, nil
	case "201~":
		return tuiPasteEnd, nil, nil
	default:
		return tuiIgnore, nil, nil
	}
}

// tuiLineEditor holds editable text and a cursor position measured in runes.
// Inline validation failures keep both intact so the user can correct input.
type tuiLineEditor struct {
	runes  []rune
	cursor int
}

func (e *tuiLineEditor) insert(text string) {
	inserted := []rune(text)
	next := make([]rune, 0, len(e.runes)+len(inserted))
	next = append(next, e.runes[:e.cursor]...)
	next = append(next, inserted...)
	next = append(next, e.runes[e.cursor:]...)
	e.runes = next
	e.cursor += len(inserted)
}

func (e *tuiLineEditor) backspace() {
	if e.cursor == 0 {
		return
	}
	e.runes = append(e.runes[:e.cursor-1], e.runes[e.cursor:]...)
	e.cursor--
}

func (e *tuiLineEditor) clear() {
	e.runes = nil
	e.cursor = 0
}

func (e *tuiLineEditor) left() {
	if e.cursor > 0 {
		e.cursor--
	}
}

func (e *tuiLineEditor) right() {
	if e.cursor < len(e.runes) {
		e.cursor++
	}
}

func (e *tuiLineEditor) home() { e.cursor = 0 }
func (e *tuiLineEditor) end()  { e.cursor = len(e.runes) }
func (e *tuiLineEditor) String() string {
	return string(e.runes)
}

type tuiPrompt struct {
	ctx   context.Context
	out   io.Writer
	color bool
	sym   tuiSymbols
	start func() (tuiRead, func() error, error)
}

func (p *tuiPrompt) symbols() tuiSymbols {
	if p.sym.mode == tuiSymbolsUnset {
		p.sym = tuiSymbolsFor(p.out)
	}
	return p.sym
}

func newTUIPrompt(ctx context.Context, input io.Reader, out io.Writer) *tuiPrompt {
	if ctx == nil {
		ctx = context.Background()
	}
	if !tuiIsTerminal(input) || !tuiIsTerminal(out) {
		return nil
	}
	file := input.(*os.File)
	sym := tuiSymbolsFor(out)
	return &tuiPrompt{
		ctx:   ctx,
		out:   out,
		color: os.Getenv("NO_COLOR") == "" && sym.mode != tuiSymbolsAccessible,
		sym:   sym,
		start: func() (tuiRead, func() error, error) {
			restore, err := tuiRawMode(file)
			if err != nil {
				return nil, nil, err
			}
			return func(timeout time.Duration) (byte, error) {
				b, err := tuiReadByte(ctx, file, timeout)
				if err != nil && ctx.Err() != nil && !errors.Is(err, errTUIKeyTimeout) {
					return 0, errTUIInterrupted
				}
				return b, err
			}, restore, nil
		},
	}
}

type tuiFrame struct {
	out        io.Writer
	mu         sync.Mutex
	rows       int
	accessible bool
}

func (f *tuiFrame) clear() error {
	return terminalGuard.writeIfOpen(func() error {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.clearLocked()
	})
}

func (f *tuiFrame) clearLocked() error {
	if f.accessible || f.rows == 0 {
		return nil
	}
	_, err := fmt.Fprintf(f.out, "\r\x1b[%dA\x1b[J", f.rows)
	f.rows = 0
	return err
}

func (f *tuiFrame) draw(lines []string) error {
	return terminalGuard.writeIfOpen(func() error {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.accessible {
			// ACCESSIBLE line mode emits plain newline-delimited text with no
			// cursor movement, erase, or other ANSI frame redraws.
			_, err := io.WriteString(f.out, strings.Join(lines, "\n")+"\n")
			return err
		}
		if err := f.clearLocked(); err != nil {
			return err
		}
		f.rows = len(lines)
		_, err := io.WriteString(f.out, strings.Join(lines, "\r\n")+"\r\n")
		return err
	})
}

// clearAndWrite clears the transient frame and writes a terminal suffix
// (cursor/paste restoration) under the same lock so signal cleanup cannot
// interleave with an in-flight draw. It intentionally bypasses writeIfOpen:
// it is only invoked by registered restoration hooks.
func (f *tuiFrame) clearAndWrite(suffix string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.clearLocked(); err != nil {
		return err
	}
	if suffix == "" {
		return nil
	}
	_, err := io.WriteString(f.out, suffix)
	return err
}

func (p *tuiPrompt) run(interact func(*tuiKeyboard, *tuiFrame) (string, error)) (summary string, err error) {
	accessible := p.symbols().mode == tuiSymbolsAccessible
	frame := &tuiFrame{out: p.out, accessible: accessible}
	session := &tuiPromptSession{out: p.out, frame: frame, accessible: accessible}
	var read tuiRead
	entry, err := terminalGuard.startSession(func() (func() error, error) {
		var restoreTerm func() error
		var startErr error
		read, restoreTerm, startErr = p.start()
		if startErr != nil {
			return nil, startErr
		}
		session.restoreTerm = restoreTerm
		return session.restore, nil
	})
	if err != nil {
		return "", err
	}
	defer func() {
		err = errors.Join(err, entry.restore())
	}()
	if !accessible {
		if writeErr := terminalGuard.writeIfOpen(func() error {
			_, writeErr := io.WriteString(p.out, tuiHideCursor+tuiPasteOn)
			return writeErr
		}); writeErr != nil {
			return "", writeErr
		}
		if terminalGuard.isClosed() {
			return "", errTUIInterrupted
		}
	}
	summary, err = interact(&tuiKeyboard{read: read}, frame)
	if err == nil && terminalGuard.isClosed() {
		return "", errTUIInterrupted
	}
	return summary, err
}

// tuiConfirm is the direct low-level confirmation helper. Non-interactive
// inputs fail closed (false); use requireConfirmation/confirmWithTTY for
// destructive operations so /dev/tty and exit codes are handled centrally.
func tuiConfirm(ctx context.Context, input io.Reader, out io.Writer, title string, defaultYes bool) bool {
	if ctx.Err() != nil {
		return false
	}
	prompt := newTUIPrompt(ctx, input, out)
	if prompt == nil {
		return false
	}
	ok, err := prompt.confirmDecision(title, defaultYes)
	return err == nil && ok
}

// confirmDecision renders the Confirm control and reports an explicit choice.
// Cancellation (Esc/EOF) returns errTUICanceled, Ctrl-C returns
// errTUIInterrupted, and Enter in the initial state selects the default.
func (p *tuiPrompt) confirmDecision(title string, defaultYes bool) (bool, error) {
	sym := p.symbols()
	yes := defaultYes
	choice := func() string {
		if yes {
			return "Yes"
		}
		return "No"
	}
	settled := false
	_, err := p.run(func(keys *tuiKeyboard, frame *tuiFrame) (string, error) {
		for {
			width, _ := tuiSize(p.out)
			var lines []string
			if sym.mode == tuiSymbolsAccessible {
				yesMark, noMark := sym.Unselected, sym.Unselected
				yesLine := "unselected Yes"
				noLine := "unselected No"
				if yes {
					yesMark = sym.Selected
					yesLine = "selected Yes" + sym.CurrentSuffix
					noLine = "unselected No"
				} else {
					noMark = sym.Selected
					yesLine = "unselected Yes"
					noLine = "selected No" + sym.CurrentSuffix
				}
				lines = []string{
					tuiFit(sym.Active+"  "+title, width),
					tuiFit(sym.Rule+"  "+yesMark+" "+yesLine, width),
					tuiFit(sym.Rule+"  "+noMark+" "+noLine, width),
					tuiFit(sym.Rule+"  "+tuiKeyHint(sym, "←/→ or tab to move · enter confirm · esc cancel", "left/right or tab to move; enter confirm; esc cancel"), width),
				}
			} else {
				// §10.3 Confirm is a single-line [ No | Yes ] toggle; the current
				// choice also carries a non-color pointer so color is never the
				// only indicator.
				toggle := "[ " + sym.Current + " No | Yes ]"
				if yes {
					toggle = "[ No | " + sym.Current + " Yes ]"
				}
				question := tuiFit(sym.Active+"  "+title+"  "+toggle, width)
				if p.color {
					question = strings.Replace(question, sym.Current+" "+choice(), "\x1b[36m"+sym.Current+" "+choice()+"\x1b[0m", 1)
				}
				lines = []string{
					question,
					tuiFit(sym.Rule+"  "+tuiKeyHint(sym, "←/→ or tab to move · enter confirm · esc cancel", "left/right or tab to move; enter confirm; esc cancel"), width),
				}
			}
			if err := frame.draw(lines); err != nil {
				return "", err
			}
			for {
				key, value, err := keys.next()
				if err != nil {
					return "", err
				}
				if keys.pasting {
					continue
				}
				switch key {
				case tuiInterrupt:
					return "", errTUIInterrupted
				case tuiCancel:
					return "", errTUICanceled
				case tuiEnter:
					settled = true
					return "", nil
				case tuiLeft:
					yes = true
				case tuiRight:
					yes = false
				case tuiTab:
					yes = !yes
				case tuiText:
					switch value {
					case "h", "y", "Y":
						yes = true
						if value == "y" || value == "Y" {
							settled = true
							return "", nil
						}
					case "l", "n", "N":
						yes = false
						if value == "n" || value == "N" {
							settled = true
							return "", nil
						}
					}
				}
				break
			}
		}
	})
	if err != nil {
		return false, err
	}
	if !settled {
		return false, errTUICanceled
	}
	if err := p.collapse(title, choice()); err != nil {
		return false, err
	}
	return yes, nil
}

// Confirm is the bool convenience wrapper kept for simple call sites.
func (p *tuiPrompt) Confirm(title string, defaultYes bool) bool {
	ok, err := p.confirmDecision(title, defaultYes)
	return err == nil && ok
}

type tuiOption struct {
	value          string
	label          string
	hint           string
	Disabled       bool
	DisabledReason string
}

type tuiScoredOption struct {
	option tuiOption
	index  int
	score  int
	length int
}

// tuiFuzzyScore matches query as a case-insensitive subsequence of target and
// scores consecutive and word-boundary hits higher. Ties preserve input order.
func tuiFuzzyScore(query, target string) (int, bool) {
	q := []rune(strings.ToLower(query))
	if len(q) == 0 {
		return 0, true
	}
	t := []rune(strings.ToLower(target))
	qi := 0
	score := 0
	lastMatch := -2
	for ti, r := range t {
		if qi >= len(q) || r != q[qi] {
			continue
		}
		score++
		if ti == lastMatch+1 {
			score += 3
		}
		if ti == 0 || t[ti-1] == ' ' || t[ti-1] == '-' || t[ti-1] == '_' || t[ti-1] == '/' {
			score += 2
		}
		lastMatch = ti
		qi++
		if qi == len(q) {
			return score, true
		}
	}
	return 0, false
}

func tuiMatchOptions(options []tuiOption, filter string) []tuiScoredOption {
	matches := make([]tuiScoredOption, 0, len(options))
	if filter == "" {
		for i, option := range options {
			matches = append(matches, tuiScoredOption{option: option, index: i})
		}
		return matches
	}
	for i, option := range options {
		target := option.label + " " + option.value + " " + option.hint
		if score, ok := tuiFuzzyScore(filter, target); ok {
			matches = append(matches, tuiScoredOption{option: option, index: i, score: score, length: len([]rune(target))})
		}
	}
	sort.SliceStable(matches, func(i, j int) bool {
		if matches[i].score != matches[j].score {
			return matches[i].score > matches[j].score
		}
		if matches[i].length != matches[j].length {
			return matches[i].length < matches[j].length
		}
		return matches[i].index < matches[j].index
	})
	return matches
}

func tuiNextEnabled(matches []tuiScoredOption, from, delta int) int {
	n := len(matches)
	if n == 0 || delta == 0 {
		return -1
	}
	if from < 0 || from >= n {
		from = 0
	}
	for step := 1; step <= n; step++ {
		i := ((from+delta*step)%n + n) % n
		if !matches[i].option.Disabled {
			return i
		}
	}
	return -1
}

func tuiFirstEnabled(matches []tuiScoredOption, reverse bool) int {
	if len(matches) == 0 {
		return -1
	}
	if reverse {
		for i := len(matches) - 1; i >= 0; i-- {
			if !matches[i].option.Disabled {
				return i
			}
		}
		return -1
	}
	for i := range matches {
		if !matches[i].option.Disabled {
			return i
		}
	}
	return -1
}

func (p *tuiPrompt) selectOption(title, label string, options []tuiOption) (string, error) {
	active := 0
	editor := &tuiLineEditor{}
	var selected tuiOption
	_, err := p.run(func(keys *tuiKeyboard, frame *tuiFrame) (string, error) {
		for {
			matches := tuiMatchOptions(options, editor.String())
			if len(matches) == 0 {
				active = -1
			} else if active < 0 || active >= len(matches) || matches[active].option.Disabled {
				active = tuiFirstEnabled(matches, false)
			}
			if err := p.drawSelect(frame, title, editor.String(), matches, active); err != nil {
				return "", err
			}
			// Read an entire bracketed paste before redrawing.
			for {
				key, value, err := keys.next()
				if err != nil {
					return "", err
				}
				switch key {
				case tuiInterrupt:
					return "", errTUIInterrupted
				case tuiCancel:
					if len(editor.runes) > 0 {
						// First Esc clears the query and restores the full list.
						editor.clear()
						active = 0
					} else {
						return "", errTUICanceled
					}
				case tuiEnter:
					if active >= 0 && active < len(matches) && !matches[active].option.Disabled {
						selected = matches[active].option
						return "", nil
					}
				case tuiUp, tuiDown:
					if len(matches) > 0 {
						delta := 1
						if key == tuiUp {
							delta = -1
						}
						if active >= 0 && active < len(matches) && !matches[active].option.Disabled {
							if next := tuiNextEnabled(matches, active, delta); next >= 0 {
								active = next
							}
						} else {
							active = tuiFirstEnabled(matches, delta < 0)
						}
					}
				case tuiPageUp, tuiPageDown:
					if len(matches) > 0 {
						delta := 1
						if key == tuiPageUp {
							delta = -1
						}
						if active < 0 || active >= len(matches) || matches[active].option.Disabled {
							active = tuiFirstEnabled(matches, delta < 0)
						}
						for step := 0; step < tuiSelectViewport && active >= 0; step++ {
							next := tuiNextEnabled(matches, active, delta)
							if next < 0 || next == active {
								break
							}
							active = next
						}
					}
				case tuiHome:
					active = tuiFirstEnabled(matches, false)
				case tuiEnd:
					active = tuiFirstEnabled(matches, true)
				case tuiLeft:
					editor.left()
				case tuiRight:
					editor.right()
				case tuiText:
					if len(editor.runes)+utf8.RuneCountInString(value) <= 256 {
						editor.insert(value)
					}
					active = 0
				case tuiBackspace:
					editor.backspace()
					active = 0
				case tuiClear:
					editor.clear()
					active = 0
				}
				if !keys.pasting {
					break
				}
			}
		}
	})
	if err != nil {
		return "", err
	}
	if err := p.collapse(label, selected.label); err != nil {
		return "", err
	}
	return selected.value, nil
}

func tuiMatchIndices(query, label string) []int {
	q := []rune(strings.ToLower(query))
	if len(q) == 0 || label == "" {
		return nil
	}
	indices := make([]int, 0, len(q))
	qi := 0
	for ti, r := range []rune(label) {
		if qi < len(q) && unicode.ToLower(r) == q[qi] {
			indices = append(indices, ti)
			qi++
			if qi == len(q) {
				return indices
			}
		}
	}
	return nil
}

// tuiHighlightLabel marks fuzzy-matched characters without relying on color:
// ANSI modes use underline, while ASCII/ACCESSIBLE modes wrap matched runs in
// literal brackets.
func tuiHighlightLabel(label, filter string, sym tuiSymbols) string {
	indices := tuiMatchIndices(filter, label)
	if len(indices) == 0 {
		return label
	}
	runes := []rune(label)
	matched := make([]bool, len(runes))
	for _, idx := range indices {
		if idx >= 0 && idx < len(matched) {
			matched[idx] = true
		}
	}
	var b strings.Builder
	ansi := sym.mode != tuiSymbolsASCII && sym.mode != tuiSymbolsAccessible
	inRun := false
	for i, r := range runes {
		if matched[i] && !inRun {
			if ansi {
				b.WriteString("\x1b[4m")
			} else {
				b.WriteByte('[')
			}
			inRun = true
		}
		if !matched[i] && inRun {
			if ansi {
				b.WriteString("\x1b[24m")
			} else {
				b.WriteByte(']')
			}
			inRun = false
		}
		b.WriteRune(r)
	}
	if inRun {
		if ansi {
			b.WriteString("\x1b[24m")
		} else {
			b.WriteByte(']')
		}
	}
	return b.String()
}

func tuiDisabledChoiceLabel(label, reason string, sym tuiSymbols) string {
	reason = boundedText(reason)
	if sym.mode == tuiSymbolsAccessible {
		if reason != "" {
			return label + " [disabled: " + reason + "]"
		}
		return label + " [disabled]"
	}
	if reason != "" {
		if sym.mode == tuiSymbolsUnicode {
			return label + " — " + reason + " (disabled)"
		}
		return label + " - " + reason + " (disabled)"
	}
	return label + " (disabled)"
}

func (p *tuiPrompt) drawSelect(frame *tuiFrame, title, filter string, matches []tuiScoredOption, active int) error {
	sym := p.symbols()
	width, height := tuiSize(p.out)
	rows := tuiSelectViewport
	if height > 0 {
		rows = max(1, min(rows, height-6))
	}
	accessible := sym.mode == tuiSymbolsAccessible
	lines := []string{
		tuiFit(sym.Active+"  "+title, width),
		tuiFit(sym.Rule+"  Filter: "+boundedText(filter), width),
	}
	if len(matches) == 0 {
		lines = append(lines, tuiFit(sym.Rule+"  No matches for \""+boundedText(filter)+"\"", width))
	} else {
		activeRow := active
		if activeRow < 0 {
			activeRow = 0
		}
		start := min(max(0, activeRow-rows/2), max(0, len(matches)-rows))
		end := min(len(matches), start+rows)
		if start > 0 {
			lines = append(lines, tuiFit(sym.Rule+"  "+sym.ScrollUp(start), width))
		}
		if accessible {
			for i, match := range matches[start:end] {
				index := start + i
				labelText := tuiHighlightLabel(match.option.label, filter, sym)
				var line string
				switch {
				case match.option.Disabled:
					marker := sym.Disabled
					if reason := boundedText(match.option.DisabledReason); reason != "" {
						marker = "[disabled: " + reason + "]"
					}
					line = sym.Rule + "  " + marker + " " + labelText + " disabled"
				case index == active:
					line = sym.Current + "  " + sym.Selected + " selected " + labelText + sym.CurrentSuffix
				default:
					line = sym.Rule + "  " + sym.Unselected + " unselected " + labelText
				}
				lines = append(lines, tuiFit(line, width))
			}
		} else {
			labelWidth := 0
			renderedLabels := make([]string, end-start)
			for i, match := range matches[start:end] {
				labelText := tuiHighlightLabel(match.option.label, filter, sym)
				if match.option.Disabled {
					labelText = tuiDisabledChoiceLabel(labelText, match.option.DisabledReason, sym)
				}
				renderedLabels[i] = labelText
				if columns := tuiColumns(labelText); columns > labelWidth {
					labelWidth = columns
				}
			}
			if labelWidth > 32 {
				labelWidth = 32
			}
			for i, match := range matches[start:end] {
				index := start + i
				prefix := sym.Rule + "     "
				marker := sym.Unselected
				if match.option.Disabled {
					prefix = sym.Rule + "  " + sym.Disabled + "  "
					marker = ""
				} else if index == active {
					prefix = sym.Rule + "  " + sym.Current + "  "
					marker = sym.Selected
				}
				labelText := tuiFit(renderedLabels[i], labelWidth)
				labelText += strings.Repeat(" ", max(0, labelWidth-tuiColumns(labelText)))
				line := prefix
				if marker != "" {
					line += marker + " "
				}
				line += labelText
				if index == active && sym.CurrentSuffix != "" {
					line += sym.CurrentSuffix
				}
				hint := match.option.hint
				if match.option.Disabled {
					hint = ""
				}
				if width > 0 {
					remaining := width - tuiColumns(line) - 2
					if remaining <= 0 {
						hint = ""
					} else {
						hint = tuiFit(hint, remaining)
					}
				}
				if hint != "" {
					line += "  " + hint
				}
				if p.color {
					if index == active && !match.option.Disabled {
						line = "\x1b[36m" + line + "\x1b[0m"
					} else if hint != "" {
						line = strings.TrimSuffix(line, hint) + "\x1b[2m" + hint + "\x1b[0m"
					}
				}
				lines = append(lines, tuiFit(line, width))
			}
		}
		if end < len(matches) {
			lines = append(lines, tuiFit(sym.Rule+"  "+sym.ScrollDown(len(matches)-end), width))
		}
		if active < 0 {
			lines = append(lines, tuiFit(sym.Rule+"  All matching options are disabled; press esc to cancel", width))
		}
	}
	lines = append(lines, tuiFit(sym.Rule+"  "+tuiSelectHintFor(sym), width))
	return frame.draw(lines)
}

func (p *tuiPrompt) password() (string, error) {
	return p.passwordWithLabel("API key", "API key")
}

func (p *tuiPrompt) passwordWithLabel(title, label string) (string, error) {
	return p.passwordWithValidation(title, label, nil)
}

// passwordWithValidation reads a secret with a fixed-length mask (the mask
// never reveals the real length), inline validation, and preserved input and
// cursor position across validation failures.
func (p *tuiPrompt) passwordWithValidation(title, label string, validate func(string) string) (string, error) {
	sym := p.symbols()
	editor := &tuiLineEditor{}
	overflow := false
	fieldErr := ""
	var result string
	_, err := p.run(func(keys *tuiKeyboard, frame *tuiFrame) (string, error) {
		for {
			width, _ := tuiSize(p.out)
			mask := ""
			if len(editor.runes) > 0 {
				mask = sym.PasswordMask
			}
			lines := []string{
				tuiFit(sym.Active+"  "+title, width),
				tuiFit(sym.Rule+"  "+mask, width),
			}
			if fieldErr != "" {
				lines = append(lines, tuiFit(sym.Rule+"  "+sym.Failure+" "+fieldErr, width))
			}
			lines = append(lines, tuiFit(sym.Rule+"  "+tuiKeyHint(sym, "enter confirm · esc cancel", "enter confirm; esc cancel"), width))
			if err := frame.draw(lines); err != nil {
				return "", err
			}
			for {
				key, value, err := keys.next()
				if err != nil {
					return "", err
				}
				if key != tuiIgnore {
					fieldErr = ""
				}
				switch key {
				case tuiInterrupt:
					return "", errTUIInterrupted
				case tuiCancel:
					return "", errTUICanceled
				case tuiLeft:
					editor.left()
				case tuiRight:
					editor.right()
				case tuiHome:
					editor.home()
				case tuiEnd:
					editor.end()
				case tuiEnter:
					candidate := strings.TrimSpace(editor.String())
					switch {
					case overflow:
						fieldErr = fmt.Sprintf("invalid %s input", label)
					case candidate == "":
						fieldErr = fmt.Sprintf("%s is required", label)
					default:
						if validate != nil {
							fieldErr = validate(candidate)
						}
						if fieldErr == "" {
							result = candidate
							return "", nil
						}
					}
				case tuiBackspace:
					editor.backspace()
				case tuiClear:
					editor.clear()
					overflow = false
				case tuiText:
					if len(editor.runes)+utf8.RuneCountInString(value) > 65536 {
						overflow = true
						fieldErr = fmt.Sprintf("%s is too long", label)
					} else if !overflow {
						editor.insert(value)
					}
				}
				if !keys.pasting {
					break
				}
			}
		}
	})
	if err != nil {
		return "", err
	}
	if err := p.collapse(label, sym.PasswordMask); err != nil {
		return "", err
	}
	return result, nil
}

func (p *tuiPrompt) collapse(label, value string) error {
	return tuiRailSummaryLine(p.out, p.symbols(), label, value)
}

// tuiEscapeEnd returns the byte index just past the ANSI escape sequence that
// starts at start, or len(s) if the sequence is unterminated.
func tuiEscapeEnd(s string, start int) int {
	if start >= len(s) || s[start] != 0x1b {
		return start
	}
	i := start + 1
	if i >= len(s) {
		return len(s)
	}
	switch s[i] {
	case '[':
		i++
		for i < len(s) {
			b := s[i]
			i++
			if b >= 0x40 && b <= 0x7e {
				return i
			}
		}
		return len(s)
	case ']':
		i++
		for i < len(s) {
			if s[i] == 0x07 {
				return i + 1
			}
			if s[i] == 0x1b && i+1 < len(s) && s[i+1] == '\\' {
				return i + 2
			}
			i++
		}
		return len(s)
	default:
		return i + 1
	}
}

// Use a conservative width for non-ASCII glyphs to leave space on CJK terminals.
func tuiRuneColumns(r rune) int {
	if r > unicode.MaxASCII {
		return 2
	}
	return 1
}

// tuiColumns counts visible terminal columns, ignoring ANSI escape sequences.
func tuiColumns(s string) int {
	columns := 0
	for i := 0; i < len(s); {
		if s[i] == 0x1b {
			i = tuiEscapeEnd(s, i)
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && size == 1 {
			i++
			columns++
			continue
		}
		columns += tuiRuneColumns(r)
		i += size
	}
	return columns
}

// tuiFit truncates s to at most width visible columns without counting escape
// sequence bytes as columns. It never splits an ANSI sequence and preserves all
// escape sequences (including SGR resets) even after the visible text is cut.
func tuiFit(s string, width int) string {
	if width <= 0 {
		return s
	}
	var b strings.Builder
	columns := 0
	truncated := false
	for i := 0; i < len(s); {
		if s[i] == 0x1b {
			end := tuiEscapeEnd(s, i)
			b.WriteString(s[i:end])
			i = end
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && size == 1 {
			size = 1
		}
		if !truncated {
			runesWidth := tuiRuneColumns(r)
			if columns+runesWidth <= width {
				b.WriteString(s[i : i+size])
				columns += runesWidth
			} else {
				truncated = true
			}
		}
		i += size
	}
	return b.String()
}

// tuiSpinnerHandle renders a delayed, elapsed-time-aware spinner that replaces
// its animated line with a terminal status line.
type tuiSpinnerHandle struct {
	ctx     context.Context
	out     io.Writer
	animate bool
	message string
	started time.Time
	sym     tuiSymbols
	logSym  tuiSymbols

	done    chan struct{}
	exited  chan struct{}
	once    sync.Once
	writeMu sync.Mutex

	mu       sync.Mutex
	entry    *tuiGuardEntry
	drew     bool
	finished bool
}

func tuiSpinnerStart(ctx context.Context, out io.Writer, animate bool, message string) *tuiSpinnerHandle {
	if ctx == nil {
		ctx = context.Background()
	}
	if tuiAccessibleEnabled() {
		animate = false
	}
	h := &tuiSpinnerHandle{
		ctx:     ctx,
		out:     out,
		animate: animate,
		message: message,
		started: time.Now(),
		sym:     tuiSymbolsFor(out),
		logSym:  tuiLogSymbols(),
		done:    make(chan struct{}),
		exited:  make(chan struct{}),
	}
	if !animate {
		_ = terminalGuard.writeIfOpen(func() error {
			_, err := fmt.Fprintf(out, "start: %s\n", message)
			return err
		})
		close(h.exited)
		return h
	}
	go h.animateLoop()
	return h
}

func (h *tuiSpinnerHandle) animateLoop() {
	defer close(h.exited)
	timer := time.NewTimer(tuiSpinnerDelay)
	defer timer.Stop()
	select {
	case <-h.done:
		return
	case <-h.ctx.Done():
		return
	case <-timer.C:
	}
	h.mu.Lock()
	if h.finished {
		h.mu.Unlock()
		return
	}
	entry, ok := terminalGuard.registerOpen(func() error {
		h.writeMu.Lock()
		defer h.writeMu.Unlock()
		_, err := fmt.Fprint(h.out, "\r\x1b[K"+tuiShowCursor)
		return err
	})
	if !ok {
		h.mu.Unlock()
		return
	}
	h.entry = entry
	h.drew = true
	h.mu.Unlock()
	_ = terminalGuard.writeIfOpen(func() error {
		h.writeMu.Lock()
		defer h.writeMu.Unlock()
		_, err := io.WriteString(h.out, tuiHideCursor)
		return err
	})
	if terminalGuard.isClosed() {
		return
	}
	frame := 0
	h.drawFrame(frame)
	ticker := time.NewTicker(tuiSpinnerTick)
	defer ticker.Stop()
	elapsedTicker := time.NewTicker(time.Second)
	defer elapsedTicker.Stop()
	for {
		select {
		case <-h.done:
			return
		case <-h.ctx.Done():
			return
		case <-ticker.C:
			frame++
			h.drawFrame(frame)
		case <-elapsedTicker.C:
			h.drawFrame(frame)
		}
	}
}

func (h *tuiSpinnerHandle) drawFrame(frame int) {
	width, _ := tuiSize(h.out)
	elapsed := time.Since(h.started).Truncate(time.Second)
	glyph := h.sym.Frame(frame)
	text := fmt.Sprintf("%s %s %s", glyph, h.message, elapsed)
	_ = terminalGuard.writeIfOpen(func() error {
		h.writeMu.Lock()
		defer h.writeMu.Unlock()
		_, err := fmt.Fprint(h.out, "\r\x1b[K"+tuiFit(text, width))
		return err
	})
}

func tuiFormatElapsed(elapsed time.Duration) string {
	return fmt.Sprintf("%.1fs", elapsed.Seconds())
}

func (h *tuiSpinnerHandle) statusLine(err error, animate bool, elapsed time.Duration) string {
	canceled := errors.Is(err, context.Canceled) || errors.Is(err, errTUICanceled) || errors.Is(err, errTUIInterrupted)
	if !animate {
		sym := h.logSym
		switch {
		case err == nil:
			return sym.Success + " " + h.message
		case canceled:
			return sym.Cancel + " " + h.message + " canceled"
		default:
			return sym.Failure + " " + h.message + ": " + boundedText(err.Error())
		}
	}
	duration := tuiFormatElapsed(elapsed)
	switch {
	case err == nil:
		return h.sym.Success + " " + h.message + " (" + duration + ")"
	case canceled:
		return h.sym.Cancel + " " + h.message + " canceled (" + duration + ")"
	default:
		return h.sym.Failure + " " + h.message + ": " + boundedText(err.Error()) + " (" + duration + ")"
	}
}

// Finish stops the spinner and writes the terminal status line in place of the
// animated frame (or directly when the operation finished before the delay).
func (h *tuiSpinnerHandle) Finish(err error) {
	h.once.Do(func() {
		h.mu.Lock()
		h.finished = true
		drew := h.drew
		entry := h.entry
		h.mu.Unlock()
		if h.animate {
			close(h.done)
			<-h.exited
			if entry != nil {
				_ = entry.restore()
			}
		}
		line := h.statusLine(err, h.animate, time.Since(h.started))
		_ = drew
		_ = terminalGuard.writeIfOpen(func() error {
			h.writeMu.Lock()
			defer h.writeMu.Unlock()
			_, err := fmt.Fprintln(h.out, line)
			return err
		})
	})
}
