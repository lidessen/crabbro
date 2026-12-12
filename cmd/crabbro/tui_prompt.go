package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

var (
	errTUICanceled    = errors.New("terminal prompt canceled")
	errTUIKeyTimeout  = errors.New("terminal key timed out")
	errTUIUnavailable = errors.New("inline terminal prompts unavailable")
)

const (
	tuiHideCursor = "\x1b[?25l"
	tuiShowCursor = "\x1b[?25h"
	tuiPasteOn    = "\x1b[?2004h"
	tuiPasteOff   = "\x1b[?2004l"
	tuiSelectHint = "↑/↓ move · type to filter · enter confirm · esc cancel"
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
	tuiEnter
	tuiCancel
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
		key, err := k.escape()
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
			return tuiCancel, "", nil
		case 8, 127:
			return tuiBackspace, "", nil
		case 21:
			return tuiClear, "", nil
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

func (k *tuiKeyboard) escape() (tuiKey, error) {
	const timeout = 50 * time.Millisecond
	b, err := k.read(timeout)
	if errors.Is(err, errTUIKeyTimeout) || errors.Is(err, io.EOF) {
		return tuiCancel, nil
	}
	if err != nil {
		return tuiIgnore, err
	}
	if b != '[' && b != 'O' {
		return tuiCancel, nil
	}
	var sequence []byte
	for {
		b, err := k.read(timeout)
		if errors.Is(err, errTUIKeyTimeout) || errors.Is(err, io.EOF) {
			return tuiIgnore, nil
		}
		if err != nil {
			return tuiIgnore, err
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
		return tuiUp, nil
	case "B":
		return tuiDown, nil
	case "C":
		return tuiRight, nil
	case "D":
		return tuiLeft, nil
	case "H", "1~", "7~":
		return tuiHome, nil
	case "F", "4~", "8~":
		return tuiEnd, nil
	case "200~":
		return tuiPasteStart, nil
	case "201~":
		return tuiPasteEnd, nil
	default:
		return tuiIgnore, nil
	}
}

type tuiPrompt struct {
	out   io.Writer
	color bool
	start func() (tuiRead, func() error, error)
}

func newTUIPrompt(ctx context.Context, input io.Reader, out io.Writer) *tuiPrompt {
	if !tuiIsTerminal(input) || !tuiIsTerminal(out) {
		return nil
	}
	file := input.(*os.File)
	return &tuiPrompt{out: out, color: os.Getenv("NO_COLOR") == "", start: func() (tuiRead, func() error, error) {
		restore, err := tuiRawMode(file)
		return func(timeout time.Duration) (byte, error) { return tuiReadByte(ctx, file, timeout) }, restore, err
	}}
}

type tuiFrame struct {
	out  io.Writer
	rows int
}

func (f *tuiFrame) clear() error {
	if f.rows == 0 {
		return nil
	}
	_, err := fmt.Fprintf(f.out, "\r\x1b[%dA\x1b[J", f.rows)
	f.rows = 0
	return err
}

func (f *tuiFrame) draw(lines []string) error {
	if err := f.clear(); err != nil {
		return err
	}
	f.rows = len(lines)
	_, err := io.WriteString(f.out, strings.Join(lines, "\r\n")+"\r\n")
	return err
}

func (p *tuiPrompt) run(interact func(*tuiKeyboard, *tuiFrame) (string, error)) (summary string, err error) {
	read, restore, err := p.start()
	if err != nil {
		return "", err
	}
	defer func() { err = errors.Join(err, restore()) }()
	frame := &tuiFrame{out: p.out}
	defer func() {
		err = errors.Join(err, frame.clear())
		_, writeErr := io.WriteString(p.out, tuiPasteOff+tuiShowCursor)
		err = errors.Join(err, writeErr)
	}()
	if _, err := io.WriteString(p.out, tuiHideCursor+tuiPasteOn); err != nil {
		return "", err
	}
	return interact(&tuiKeyboard{read: read}, frame)
}

func tuiConfirm(ctx context.Context, input io.Reader, out io.Writer, title string, defaultYes bool) bool {
	if ctx.Err() != nil {
		return false
	}
	if prompt := newTUIPrompt(ctx, input, out); prompt != nil {
		return prompt.Confirm(title, defaultYes)
	}

	hint := " [y/N] "
	if defaultYes {
		hint = " [Y/n] "
	}
	if _, err := fmt.Fprint(out, title+hint); err != nil {
		return false
	}

	// Read only this line so subsequent confirmations can use the same input.
	var answer []byte
	var next [1]byte
	for len(answer) < 64*1024 {
		if _, err := io.ReadFull(input, next[:]); err != nil {
			return false
		}
		switch next[0] {
		case 3, 27:
			return false
		case '\n':
			switch strings.ToLower(strings.TrimSpace(string(answer))) {
			case "y", "yes":
				return true
			case "":
				return defaultYes
			default:
				return false
			}
		}
		answer = append(answer, next[0])
	}
	return false
}

func (p *tuiPrompt) Confirm(title string, defaultYes bool) bool {
	yes := defaultYes
	choice := func() string {
		if yes {
			return "Yes"
		}
		return "No"
	}
	_, err := p.run(func(keys *tuiKeyboard, frame *tuiFrame) (string, error) {
		for {
			width, _ := tuiSize(p.out)
			options := "│  ❯ Yes    No"
			if !yes {
				options = "│    Yes  ❯ No"
			}
			options = tuiFit(options, width)
			if p.color {
				options = strings.Replace(options, "❯ "+choice(), "\x1b[36m❯ "+choice()+"\x1b[0m", 1)
			}
			if err := frame.draw([]string{
				tuiFit("◆  "+title, width),
				options,
				tuiFit("│  ←/→ or tab to move · enter confirm · esc cancel", width),
			}); err != nil {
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
				case tuiCancel:
					return "", errTUICanceled
				case tuiEnter:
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
					case "l", "n", "N":
						yes = false
					}
				}
				break
			}
		}
	})
	return err == nil && p.collapse(title, choice()) == nil && yes
}

type tuiOption struct {
	value string
	label string
	hint  string
}

func (p *tuiPrompt) selectOption(title, label string, options []tuiOption) (string, error) {
	active := 0
	var filter string
	var selected tuiOption
	_, err := p.run(func(keys *tuiKeyboard, frame *tuiFrame) (string, error) {
		for {
			var matches []tuiOption
			for _, option := range options {
				search := strings.ToLower(option.label + " " + option.value + " " + option.hint)
				if strings.Contains(search, strings.ToLower(filter)) {
					matches = append(matches, option)
				}
			}
			if err := p.drawSelect(frame, title, filter, matches, active); err != nil {
				return "", err
			}
			// Read an entire bracketed paste before redrawing.
			for {
				key, value, err := keys.next()
				if err != nil {
					return "", err
				}
				if key == tuiText && filter == "" && !keys.pasting {
					switch value {
					case "j":
						key = tuiDown
					case "k":
						key = tuiUp
					}
				}
				switch key {
				case tuiCancel:
					return "", errTUICanceled
				case tuiEnter:
					if len(matches) > 0 {
						selected = matches[active]
						return "", nil
					}
				case tuiUp, tuiDown:
					if len(matches) > 0 {
						delta := 1
						if key == tuiUp {
							delta = -1
						}
						active = (active + delta + len(matches)) % len(matches)
					}
				case tuiHome:
					active = 0
				case tuiEnd:
					active = max(0, len(matches)-1)
				case tuiText:
					if len(filter) < 256 {
						filter += value
						active = 0
					}
				case tuiBackspace:
					filter = tuiDropRune(filter)
					active = 0
				case tuiClear:
					filter = ""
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
	return selected.value, p.collapse(label, selected.label)
}

func (p *tuiPrompt) drawSelect(frame *tuiFrame, title, filter string, matches []tuiOption, active int) error {
	width, height := tuiSize(p.out)
	rows := 7
	if height > 0 {
		rows = max(1, min(rows, height-5))
	}
	lines := []string{tuiFit("◆  "+title, width), tuiFit("│  Filter: "+filter, width)}
	if len(matches) == 0 {
		lines = append(lines, tuiFit("│  No matching options", width))
	}
	start := min(max(0, active-rows/2), max(0, len(matches)-rows))
	for i, option := range matches[start:min(len(matches), start+rows)] {
		prefix := "│     "
		if start+i == active {
			prefix = "│  ❯  "
		}
		line := tuiFit(prefix+option.label, width)
		hint := tuiFit("  "+option.hint, max(1, width-tuiColumns(line)))
		if width == 0 {
			hint = "  " + option.hint
		}
		if p.color {
			if start+i == active {
				line = "\x1b[36m" + line + "\x1b[0m"
			}
			hint = "\x1b[2m" + hint + "\x1b[0m"
		}
		lines = append(lines, line+hint)
	}
	lines = append(lines, tuiFit("│  "+tuiSelectHint, width))
	return frame.draw(lines)
}

func (p *tuiPrompt) password() (string, error) {
	return p.passwordWithLabel("API key", "API key")
}

func (p *tuiPrompt) passwordWithLabel(title, label string) (string, error) {
	var data []byte
	overflow := false
	value, err := p.run(func(keys *tuiKeyboard, frame *tuiFrame) (string, error) {
		for {
			width, _ := tuiSize(p.out)
			limit := 64
			if width > 0 {
				limit = max(0, (width-5)/2)
			}
			mask := strings.Repeat("•", min(utf8.RuneCount(data), limit))
			if err := frame.draw([]string{tuiFit("◆  "+title, width), tuiFit("│  "+mask, width), tuiFit("│  enter confirm · esc cancel", width)}); err != nil {
				return "", err
			}
			for {
				key, value, err := keys.next()
				if err != nil {
					return "", err
				}
				switch key {
				case tuiCancel:
					return "", errTUICanceled
				case tuiEnter:
					if overflow {
						return "", fmt.Errorf("invalid %s input", label)
					}
					return strings.TrimSpace(string(data)), nil
				case tuiBackspace:
					_, n := utf8.DecodeLastRune(data)
					data = data[:len(data)-n]
				case tuiClear:
					data = data[:0]
					overflow = false
				case tuiText:
					if len(data)+len(value) > 65536 {
						overflow = true
					}
					if !overflow {
						data = append(data, value...)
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
	if value == "" {
		return "", fmt.Errorf("invalid %s input", label)
	}
	return value, p.collapse(label, "••••••••")
}

func (p *tuiPrompt) collapse(label, value string) error {
	_, err := fmt.Fprintf(p.out, "◇  %s  %s\n", label, value)
	return err
}

func tuiDropRune(s string) string {
	_, n := utf8.DecodeLastRuneInString(s)
	return s[:len(s)-n]
}

// Use a conservative width for non-ASCII glyphs to leave space on CJK terminals.
func tuiColumns(s string) int {
	columns := 0
	for _, r := range s {
		columns++
		if r > unicode.MaxASCII {
			columns++
		}
	}
	return columns
}

func tuiFit(s string, width int) string {
	if width <= 0 {
		return s
	}
	columns := 0
	for i, r := range s {
		columns++
		if r > unicode.MaxASCII {
			columns++
		}
		if columns >= width {
			return s[:i]
		}
	}
	return s
}

func tuiSpinner(ctx context.Context, out io.Writer, animate bool, message string) func() {
	if !animate {
		fmt.Fprintln(out, message)
		return func() {}
	}
	frames := []rune("⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏")
	stopped := make(chan struct{})
	done := make(chan struct{})
	width, _ := tuiSize(out)
	draw := func(i int) {
		fmt.Fprint(out, "\r\x1b[K", tuiFit(fmt.Sprintf("│  %c %s", frames[i], message), width))
	}
	fmt.Fprint(out, tuiHideCursor)
	draw(0)
	go func() {
		defer close(done)
		defer fmt.Fprint(out, "\r\x1b[K", tuiShowCursor)
		ticker := time.NewTicker(80 * time.Millisecond)
		defer ticker.Stop()
		for i := 1; ; i = (i + 1) % len(frames) {
			select {
			case <-ctx.Done():
				return
			case <-stopped:
				return
			case <-ticker.C:
				draw(i)
			}
		}
	}()
	return sync.OnceFunc(func() {
		close(stopped)
		<-done
	})
}
