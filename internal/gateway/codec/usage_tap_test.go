package codec

import (
	"testing"

	"github.com/lidessen/crabbro/internal/gateway/config"
)

// FeedThroughChatDone must report the number of bytes of the current chunk
// that belong to the prefix ending at the terminal [DONE] event, even when
// the event is split across chunks or followed by trailing bytes.
func TestUsageTapFeedThroughChatDoneSplitAcrossChunks(t *testing.T) {
	tap := NewUsageTap(config.ProtocolOpenAIChat)

	first := `data: {"choices":[],"usage":{"prompt_tokens":10,"completion_tokens":5}}` + "\n\n" + "data: [DO"
	if n, done := tap.FeedThroughChatDone([]byte(first)); n != len(first) || done {
		t.Fatalf("first chunk: n=%d, want %d, done=%v", n, len(first), done)
	}

	second := "NE]\n"
	if n, done := tap.FeedThroughChatDone([]byte(second)); n != len(second) || done {
		t.Fatalf("second chunk: n=%d, want %d, done=%v", n, len(second), done)
	}

	// The blank line that terminates the event is the last byte of the chunk.
	third := "\n"
	if n, done := tap.FeedThroughChatDone([]byte(third)); n != len(third) || !done {
		t.Fatalf("third chunk: n=%d, want %d, done=%v", n, len(third), done)
	}

	if u := tap.Usage(); u.InputTokens != 10 || u.OutputTokens != 5 {
		t.Fatalf("usage = %+v", u)
	}
}

// Bytes after the terminal event in the same chunk must not be reported as
// part of the prefix, and the reported offset must never leave the chunk.
func TestUsageTapFeedThroughChatDoneTrailingBytes(t *testing.T) {
	tap := NewUsageTap(config.ProtocolOpenAIChat)

	chunk := "data: [DONE]\n\ntrailing-bytes"
	want := len("data: [DONE]\n\n")
	n, done := tap.FeedThroughChatDone([]byte(chunk))
	if !done {
		t.Fatalf("expected done, got n=%d", n)
	}
	if n != want {
		t.Fatalf("n = %d, want %d", n, want)
	}
	if n < 0 || n > len(chunk) {
		t.Fatalf("n = %d out of range for chunk of %d bytes", n, len(chunk))
	}
}

// A chunk that carries the whole event plus trailing data must report the
// exact prefix length, and the tap must stay usable afterwards.
func TestUsageTapFeedThroughChatDoneWholeEventWithTrailing(t *testing.T) {
	tap := NewUsageTap(config.ProtocolOpenAIChat)

	chunk := `data: {"choices":[],"usage":{"prompt_tokens":3,"completion_tokens":4}}` + "\n\n" + "data: [DONE]\n\n" + "noise"
	want := len(`data: {"choices":[],"usage":{"prompt_tokens":3,"completion_tokens":4}}` + "\n\n" + "data: [DONE]\n\n")
	n, done := tap.FeedThroughChatDone([]byte(chunk))
	if !done {
		t.Fatalf("expected done, got n=%d", n)
	}
	if n != want {
		t.Fatalf("n = %d, want %d", n, want)
	}
	if u := tap.Usage(); u.InputTokens != 3 || u.OutputTokens != 4 {
		t.Fatalf("usage = %+v", u)
	}
}

// The [DONE] marker of a non Chat Completions protocol must not stop the tap.
func TestUsageTapFeedThroughChatDoneIgnoresOtherProtocols(t *testing.T) {
	tap := NewUsageTap(config.ProtocolAnthropic)

	chunk := "data: [DONE]\n\n"
	if n, done := tap.FeedThroughChatDone([]byte(chunk)); n != len(chunk) || done {
		t.Fatalf("anthropic chunk: n=%d, want %d, done=%v", n, len(chunk), done)
	}
}
