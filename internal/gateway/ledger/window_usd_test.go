package ledger

import (
	"path/filepath"
	"testing"
	"time"
)

func TestWindowTokenUsageByModel(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "usage.db"), 30*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	base := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	entries := []UsageEntry{
		// Previous month: must be excluded when since is Dec 1.
		{
			Timestamp:    time.Date(2026, 11, 30, 23, 59, 0, 0, time.UTC),
			PlanID:       "openai",
			Model:        "gpt-6.2-sol",
			Protocol:     "openai-responses",
			Status:       200,
			InputTokens:  9_000_000,
			OutputTokens: 1_000_000,
		},
		// Current month, model A (2 records summed).
		{
			Timestamp:       base.Add(-2 * time.Hour),
			PlanID:          "openai",
			Model:           "gpt-6.2-sol",
			Protocol:        "openai-responses",
			Status:          200,
			InputTokens:     1_000_000,
			OutputTokens:    500_000,
			CacheReadTokens: 2_000_000,
		},
		{
			Timestamp:        base.Add(-1 * time.Hour),
			PlanID:           "openai",
			Model:            "gpt-6.2-sol",
			Protocol:         "openai-responses",
			Status:           200,
			InputTokens:      500_000,
			OutputTokens:     250_000,
			CacheWriteTokens: 100_000,
			ReasoningTokens:  50_000,
		},
		// Current month, model B.
		{
			Timestamp:    base.Add(-30 * time.Minute),
			PlanID:       "openai",
			Model:        "gpt-6-luna",
			Protocol:     "openai-decisions",
			Status:       200,
			InputTokens:  400_000,
			OutputTokens: 100_000,
		},
		// Other plan: must not leak into openai totals.
		{
			Timestamp:    base.Add(-10 * time.Minute),
			PlanID:       "zcode",
			Model:        "glm-5.4",
			Protocol:     "anthropic",
			Status:       200,
			InputTokens:  5_000_000,
			OutputTokens: 2_000_000,
		},
	}
	for _, e := range entries {
		if err := st.Record(e); err != nil {
			t.Fatal(err)
		}
	}

	since := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	byModel, err := st.WindowTokenUsageByModel("openai", since)
	if err != nil {
		t.Fatal(err)
	}
	if len(byModel) != 2 {
		t.Fatalf("len(byModel) = %d, want 2: %+v", len(byModel), byModel)
	}
	sol := byModel["gpt-6.2-sol"]
	if sol.InputTokens != 1_500_000 || sol.OutputTokens != 750_000 ||
		sol.CacheReadTokens != 2_000_000 || sol.CacheWriteTokens != 100_000 || sol.ReasoningTokens != 50_000 {
		t.Fatalf("gpt-6.2-sol usage = %+v", sol)
	}
	luna := byModel["gpt-6-luna"]
	if luna.InputTokens != 400_000 || luna.OutputTokens != 100_000 {
		t.Fatalf("gpt-6-luna usage = %+v", luna)
	}
}
