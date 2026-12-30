package router

import (
	"math"
	"path/filepath"
	"testing"
	"time"

	"github.com/lidessen/crabbro/internal/gateway/ledger"
)

func TestModelSpeedThresholdsOutliersAndReasoning(t *testing.T) {
	now := time.Unix(1000, 0)
	h := NewHealthStore()
	// Short burst: 337 tokens in 51ms would be 6607 tok/s.
	h.RecordAttempt("p", "burst", AttemptMetrics{GenMs: 51, OutputTokens: 337, Protocol: "openai-responses"}, now)
	// Implausible rate above the 1000 tok/s cap: 500 / 0.3s.
	h.RecordAttempt("p", "outlier", AttemptMetrics{GenMs: 300, OutputTokens: 500, Protocol: "openai-chat"}, now)
	// Normal high-speed model preserved exactly at 500 tok/s.
	h.RecordAttempt("p", "fast", AttemptMetrics{GenMs: 600, OutputTokens: 300, Protocol: "openai-chat"}, now)
	// Hidden reasoning is excluded from the speed numerator: 100 - 60 = 40 tok/s.
	h.RecordAttempt("p", "hidden", AttemptMetrics{GenMs: 1000, OutputTokens: 100, ReasoningTokens: 60, Protocol: "openai-responses"}, now)
	// Streamed reasoning keeps the full output count: 100 tok/s.
	h.RecordAttempt("p", "streamed", AttemptMetrics{GenMs: 1000, OutputTokens: 100, ReasoningTokens: 60, ReasoningStreamed: true, Protocol: "openai-responses"}, now)
	// Gemini thoughts are independent: hidden excludes them, streamed adds them.
	h.RecordAttempt("p", "gemHidden", AttemptMetrics{GenMs: 1000, OutputTokens: 40, ReasoningTokens: 20, Protocol: "gemini"}, now)
	h.RecordAttempt("p", "gemStreamed", AttemptMetrics{GenMs: 1000, OutputTokens: 40, ReasoningTokens: 20, ReasoningStreamed: true, Protocol: "gemini"}, now)
	// Hidden reasoning can leave fewer than 32 visible tokens; reject the sample.
	h.RecordAttempt("p", "hiddenSmall", AttemptMetrics{GenMs: 1000, OutputTokens: 100, ReasoningTokens: 80, Protocol: "openai-chat"}, now)

	speed := func(model string) float64 {
		t.Helper()
		return h.ModelSnapshot("p", model, now).OutputTokPerSecEWMA
	}
	if got := speed("burst"); got != 0 {
		t.Errorf("burst speed = %v, want 0", got)
	}
	if got := speed("outlier"); got != 0 {
		t.Errorf("outlier speed = %v, want 0", got)
	}
	if got := speed("hiddenSmall"); got != 0 {
		t.Errorf("hiddenSmall speed = %v, want 0", got)
	}
	for model, want := range map[string]float64{
		"fast":        500,
		"hidden":      40,
		"streamed":    100,
		"gemHidden":   40,
		"gemStreamed": 60,
	} {
		if got := speed(model); math.Abs(got-want) > 1e-9 {
			t.Errorf("%s speed = %v, want %v", model, got, want)
		}
	}
}

func TestWarmHealthReplaysReasoningNumerator(t *testing.T) {
	db, err := ledger.Open(filepath.Join(t.TempDir(), "usage.db"), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	now := time.Now().UTC().Truncate(time.Millisecond)
	for _, e := range []ledger.UsageEntry{
		{Timestamp: now, PlanID: "p", Model: "hidden", Protocol: "openai-responses", Status: 200, OutputTokens: 100, ReasoningTokens: 60, GenMs: 1000},
		{Timestamp: now, PlanID: "p", Model: "streamed", Protocol: "anthropic", Status: 200, OutputTokens: 100, ReasoningTokens: 60, GenMs: 1000, ReasoningStreamed: true},
		{Timestamp: now, PlanID: "p", Model: "burst", Protocol: "openai-responses", Status: 200, OutputTokens: 337, GenMs: 51},
	} {
		if err := db.Record(e); err != nil {
			t.Fatal(err)
		}
	}
	h := NewWarmHealthStore(db, now)
	if got := h.ModelSnapshot("p", "hidden", now).OutputTokPerSecEWMA; got != 40 {
		t.Fatalf("hidden warm speed = %v, want 40", got)
	}
	if got := h.ModelSnapshot("p", "streamed", now).OutputTokPerSecEWMA; got != 100 {
		t.Fatalf("streamed warm speed = %v, want 100", got)
	}
	if got := h.ModelSnapshot("p", "burst", now).OutputTokPerSecEWMA; got != 0 {
		t.Fatalf("burst warm speed = %v, want 0", got)
	}
}
