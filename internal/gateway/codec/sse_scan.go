package codec

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"strings"
)

// sseFramer parses complete lines. tapMode preserves the usage tap's historical
// treatment of empty data fields; readers dispatch even a single empty field.
type sseFramer struct {
	event   string
	data    []string
	tapMode bool
}

func (f *sseFramer) line(line string, fn func(string, string) (bool, error)) (bool, error) {
	line = strings.TrimRight(line, "\r")
	switch {
	case line == "":
		return f.flush(fn)
	case strings.HasPrefix(line, ":"):
	case strings.HasPrefix(line, "event:"):
		f.event = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
	case strings.HasPrefix(line, "data:"):
		d := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if f.tapMode && len(f.data) == 0 && d == "" {
			break
		}
		f.data = append(f.data, d)
	}
	return false, nil
}

func (f *sseFramer) flush(fn func(string, string) (bool, error)) (bool, error) {
	event, data := f.event, f.data
	f.event, f.data = "", nil
	if len(data) == 0 {
		return false, nil
	}
	return fn(event, strings.Join(data, "\n"))
}

func readSSEEvents(r io.Reader, fn func(event, data string) (bool, error)) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	var f sseFramer
	for sc.Scan() {
		done, err := f.line(sc.Text(), fn)
		if err != nil || done {
			return err
		}
	}
	if err := sc.Err(); err != nil {
		return err
	}
	_, err := f.flush(fn)
	return err
}

func writeSSE(w io.Writer, event string, payload any) error {
	b, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	var buf bytes.Buffer
	if event != "" {
		buf.WriteString("event: ")
		buf.WriteString(event)
		buf.WriteByte('\n')
	}
	buf.WriteString("data: ")
	buf.Write(b)
	buf.WriteString("\n\n")
	_, err = w.Write(buf.Bytes())
	return err
}

func normalizeJSONObject(raw json.RawMessage) map[string]any {
	if len(raw) == 0 {
		return map[string]any{}
	}
	var m map[string]any
	if json.Unmarshal(raw, &m) == nil && m != nil {
		return m
	}
	return map[string]any{}
}

// normalizeToolArgsJSON prepares tool arguments for protocols that treat null
// or missing arguments as an empty object.
func normalizeToolArgsJSON(raw string) json.RawMessage {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "null" {
		raw = "{}"
	}
	return json.RawMessage(raw)
}

// Some codecs preserve an explicit JSON null in the intermediate representation.
func normalizeToolArgsPreservingNull(raw string) json.RawMessage {
	if strings.TrimSpace(raw) == "null" {
		return json.RawMessage("null")
	}
	return normalizeToolArgsJSON(raw)
}
