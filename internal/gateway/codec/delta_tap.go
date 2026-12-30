package codec

import (
	"bytes"
	"strings"

	"github.com/lidessen/crabbro/internal/gateway/ir"
	"github.com/lidessen/crabbro/internal/gateway/protocol"
)

// StreamDeltaTap observes downstream SSE bytes without delaying delivery. It
// records when the first substantive delta arrives and whether any
// thinking/reasoning delta was actually emitted during the whole stream.
type StreamDeltaTap struct {
	decoder      streamDecoder
	proto        string
	buf          []byte
	event        string
	data         []byte
	found        bool
	sawReasoning bool
	finished     bool
}

func NewStreamDeltaTap(proto string) *StreamDeltaTap {
	t := &StreamDeltaTap{proto: proto}
	if c, err := codecFor(proto); err == nil {
		t.decoder = c.NewStreamDecoder()
	}
	return t
}

// Write observes successfully written bytes without delaying their delivery.
func (t *StreamDeltaTap) Write(p []byte) (int, error) {
	if t.finished || t.decoder == nil {
		return len(p), nil
	}
	t.buf = append(t.buf, p...)
	for {
		idx := bytes.IndexByte(t.buf, '\n')
		if idx < 0 {
			break
		}
		line := string(bytes.TrimSuffix(t.buf[:idx], []byte("\r")))
		t.buf = t.buf[idx+1:]
		t.consumeLine(line)
	}
	return len(p), nil
}

func (t *StreamDeltaTap) consumeLine(line string) {
	switch {
	case line == "":
		t.flushEvent()
	case strings.HasPrefix(line, "event:"):
		t.event = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
	case strings.HasPrefix(line, "data:"):
		if len(t.data) > 0 {
			t.data = append(t.data, '\n')
		}
		t.data = append(t.data, strings.TrimSpace(strings.TrimPrefix(line, "data:"))...)
	}
}

func (t *StreamDeltaTap) flushEvent() {
	if len(t.data) > 0 && t.decoder != nil {
		events, _, _ := t.decoder.Feed(t.event, string(t.data))
		for _, event := range events {
			switch event.Kind {
			case ir.EventThinkingDelta:
				t.sawReasoning = true
				t.found = true
			case ir.EventTextDelta, ir.EventToolCallDelta:
				t.found = true
			case ir.EventToolCallStart:
				// Anthropic block starts are metadata; wait for an actual delta.
				if t.proto != protocol.ProtocolAnthropic {
					t.found = true
				}
			}
		}
	}
	t.event = ""
	t.data = nil
}

// Finish processes any trailing unterminated line or pending event. It must be
// called once the stream ends so the final frame contributes to Found and
// SawReasoningDelta.
func (t *StreamDeltaTap) Finish() {
	if t.finished {
		return
	}
	t.finished = true
	if len(t.buf) > 0 {
		line := string(bytes.TrimSuffix(t.buf, []byte("\r")))
		t.buf = nil
		t.consumeLine(line)
	}
	t.flushEvent()
}

func (t *StreamDeltaTap) Found() bool { return t.found }

// SawReasoningDelta reports whether the stream emitted a thinking/reasoning
// delta. When false, reasoning was hidden and its time belongs to TTFT.
func (t *StreamDeltaTap) SawReasoningDelta() bool { return t.sawReasoning }
