package ledger

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/lidessen/crabbro/internal/gateway/protocol"
	"github.com/lidessen/crabbro/pkg/api"
)

func TestAggregateWeightsNonzeroSamples(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "usage.db"), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	now := time.Now().UTC()
	for _, entry := range []UsageEntry{
		{Timestamp: now, PlanID: "a", Model: "m", TTFTMs: 100, DurationMs: 400},
		{Timestamp: now, PlanID: "a", Model: "m"},
		{Timestamp: now, PlanID: "b", Model: "m", TTFTMs: 300, DurationMs: 200},
		{Timestamp: now, PlanID: "c", Model: "m", DurationMs: 600},
	} {
		if err := st.Record(entry); err != nil {
			t.Fatal(err)
		}
	}
	got, err := st.Aggregate("test", now.Add(-time.Second), now.Add(time.Second), "")
	if err != nil {
		t.Fatal(err)
	}
	if got.Totals.Requests != 4 || got.Totals.AvgTTFTMs != 200 || got.Totals.AvgDurationMs != 400 {
		t.Fatalf("totals = %+v, want 4 requests, TTFT 200, duration 400", got.Totals)
	}
	filtered, err := st.Aggregate("test", now.Add(-time.Second), now.Add(time.Second), "a")
	if err != nil || filtered.Totals.AvgTTFTMs != 100 || filtered.Totals.AvgDurationMs != 400 {
		t.Fatalf("filtered totals = %+v, err = %v", filtered.Totals, err)
	}
}

func TestMigrateLegacyUsage(t *testing.T) {
	path := filepath.Join(t.TempDir(), "usage.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`CREATE TABLE gateway_usage (
		id INTEGER PRIMARY KEY, ts INTEGER NOT NULL, plan_id TEXT NOT NULL, model TEXT NOT NULL,
		protocol TEXT NOT NULL, route_id TEXT NOT NULL, session_key TEXT NOT NULL,
		status INTEGER NOT NULL, error_kind TEXT NOT NULL DEFAULT '', input_tokens INTEGER NOT NULL DEFAULT 0,
		output_tokens INTEGER NOT NULL DEFAULT 0, cache_read_tokens INTEGER NOT NULL DEFAULT 0,
		cache_write_tokens INTEGER NOT NULL DEFAULT 0, reasoning_tokens INTEGER NOT NULL DEFAULT 0,
		total_tokens INTEGER NOT NULL DEFAULT 0, ttft_ms INTEGER NOT NULL DEFAULT 0,
		duration_ms INTEGER NOT NULL DEFAULT 0)`)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	_, err = db.Exec(`INSERT INTO gateway_usage (ts, plan_id, model, protocol, route_id, session_key, status, output_tokens, ttft_ms, duration_ms) VALUES (?, 'p', 'm', '', '', '', 200, 20, 100, 500)`, now.UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		st, err := Open(path, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		got, err := st.Aggregate("test", now.Add(-time.Second), now.Add(time.Second), "")
		if err != nil || got.Totals.Requests != 1 || got.Totals.Retries != 0 || got.Totals.OutputTokens != 20 || got.Totals.AvgTokensPerSec != 0 {
			t.Fatalf("legacy totals = %+v, err = %v", got.Totals, err)
		}
		switch i {
		case 0:
			id, err := st.StartReset(context.Background(), api.GatewayResetHistoryEntry{
				StartedAt: now, Plan: "p", Scope: "monthly", Automatic: true,
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := st.FinishReset(id, now, false); err != nil {
				t.Fatal(err)
			}
		case 1:
			history, err := st.ResetHistory(context.Background(), "p", 0, 10)
			if err != nil || len(history) != 1 || history[0].Outcome != "unverified" ||
				!history[0].Automatic || history[0].Scope != "monthly" || history[0].CompletedAt == nil ||
				history[0].StartedAt.UnixMilli() != now.UnixMilli() {
				t.Fatalf("reopened reset history = %+v, err = %v", history, err)
			}

			rows, err := st.db.Query("SELECT * FROM gateway_reset_history")
			if err != nil {
				t.Fatal(err)
			}
			columns, err := rows.Columns()
			rows.Close()
			expected := []string{"id", "started_at", "completed_at", "plan_id", "scope", "automatic", "coupon_expires_at", "outcome"}
			if err != nil || !slices.Equal(columns, expected) {
				t.Fatalf("reset history columns = %v, err = %v", columns, err)
			}
		}

		if err := st.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestLedgerRecordWindowAndAggregate(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "usage.db")
	st, err := Open(dbPath, 30*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	now := time.Now().UTC()
	entries := []UsageEntry{
		{
			Timestamp:       now.Add(-2 * time.Hour),
			PlanID:          "glm-coding",
			Model:           "glm-4.7",
			Protocol:        "anthropic",
			RouteID:         "coding-main",
			SessionKey:      "ses_1",
			Status:          200,
			InputTokens:     1000,
			OutputTokens:    200,
			CacheReadTokens: 3000,
			TTFTMs:          320,
			DurationMs:      1100,
		},
		{
			Timestamp:    now.Add(-30 * time.Minute),
			PlanID:       "glm-coding",
			Model:        "glm-4.7",
			Protocol:     "openai-chat",
			RouteID:      "coding-main",
			SessionKey:   "ses_2",
			Status:       429,
			ErrorKind:    "rate_limit",
			InputTokens:  50,
			OutputTokens: 0,
			TTFTMs:       120,
			DurationMs:   120,
		},
		{
			Timestamp:    now.Add(-40 * 24 * time.Hour), // outside 30d retention -> pruned on explicit prune
			PlanID:       "old-plan",
			Model:        "old-model",
			Protocol:     "openai-chat",
			RouteID:      "r",
			SessionKey:   "s",
			Status:       200,
			InputTokens:  500,
			OutputTokens: 100,
		},
	}
	for _, e := range entries {
		if err := st.Record(e); err != nil {
			t.Fatal(err)
		}
	}

	reqs, toks, err := st.WindowTotals("glm-coding", now.Add(-5*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if reqs != 2 || toks != 4250 {
		t.Fatalf("WindowTotals = (%d, %d), want (2, 4250)", reqs, toks)
	}

	agg, err := st.Aggregate("5h", now.Add(-5*time.Hour), now, "")
	if err != nil {
		t.Fatal(err)
	}
	if agg.Totals.Requests != 2 || agg.Totals.Errors != 1 || agg.Totals.TotalTokens != 4250 {
		t.Fatalf("agg totals = %+v", agg.Totals)
	}
	if agg.Totals.CacheHitRatio <= 0.7 {
		t.Fatalf("cache hit ratio = %v, want > 0.7", agg.Totals.CacheHitRatio)
	}

	pruned, err := st.Prune()
	if err != nil || pruned != 1 {
		t.Fatalf("Prune = %d, %v (want 1)", pruned, err)
	}
}

func TestCalibratorHeadersAndAIMD(t *testing.T) {
	cal := NewCalibrator()
	now := time.Now().UTC()
	h := http.Header{}
	h.Set("anthropic-ratelimit-tokens-limit", "100000")
	h.Set("anthropic-ratelimit-tokens-remaining", "25000")
	h.Set("anthropic-ratelimit-tokens-reset", now.Add(2*time.Minute).Format(time.RFC3339))

	cal.UpdateHeaders("ant", h, now)
	snap, ok := cal.HeaderQuota("ant", now)
	if !ok || !snap.HasTokens || snap.TokensLimit != 100000 || snap.TokensRemaining != 25000 {
		t.Fatalf("HeaderQuota = %+v, ok=%v", snap, ok)
	}

	cal.NoteRateLimit("ant", now)
	if f := cal.EffectiveCapFactor("ant", now); f != 0.5 {
		t.Fatalf("factor after 429 = %v, want 0.5", f)
	}
	cal.NoteSuccess("ant")
	if f := cal.EffectiveCapFactor("ant", now); f != 0.6 {
		t.Fatalf("factor after success = %v, want 0.6", f)
	}
}

func TestAggregateGenerationSpeed(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "usage.db"), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	now := time.Now().UTC()
	entries := []UsageEntry{
		// Hidden reasoning: only visible output counts (100 - 30 = 70).
		{Timestamp: now, PlanID: "a", Model: "m", Protocol: "openai-chat", Status: 200, OutputTokens: 100, ReasoningTokens: 30, GenMs: 1000},
		// Streamed reasoning: gen_ms covers thinking + text, keep full output.
		{Timestamp: now, PlanID: "a", Model: "m", Protocol: "anthropic", Status: 200, OutputTokens: 50, ReasoningTokens: 20, GenMs: 500, ReasoningStreamed: true},
		// Too few tokens for a meaningful sample.
		{Timestamp: now, PlanID: "a", Model: "m", Protocol: "openai-chat", Status: 200, OutputTokens: 20, GenMs: 1000},
		// Gemini hidden thoughts are independent of candidates and excluded.
		{Timestamp: now, PlanID: "b", Model: "m", Protocol: "gemini", Status: 200, OutputTokens: 40, ReasoningTokens: 10, GenMs: 1000},
		// Gemini streamed thoughts are independent and included (60 + 20 = 80).
		{Timestamp: now, PlanID: "b", Model: "m", Protocol: "gemini", Status: 200, OutputTokens: 60, ReasoningTokens: 20, GenMs: 1000, ReasoningStreamed: true},
		// Short buffered burst rejected by the 250ms floor.
		{Timestamp: now, PlanID: "c", Model: "m", Protocol: "openai-responses", Status: 200, OutputTokens: 337, GenMs: 51},
		// Implausible rate rejected (500 tokens / 300ms = 1667 tok/s).
		{Timestamp: now, PlanID: "c", Model: "m", Protocol: "openai-responses", Status: 200, OutputTokens: 500, GenMs: 300},
		// Normal high-speed sample preserved (300 tokens / 600ms = 500 tok/s).
		{Timestamp: now, PlanID: "c", Model: "m", Protocol: "openai-chat", Status: 200, OutputTokens: 300, GenMs: 600},
		// Failures, missing output, and non-streaming rows are excluded.
		{Timestamp: now, PlanID: "a", Model: "m", Protocol: "openai-chat", Status: 500, OutputTokens: 500, GenMs: 1000},
		{Timestamp: now, PlanID: "a", Model: "m", Protocol: "openai-chat", Status: 200, ErrorKind: "stream_error", OutputTokens: 500, GenMs: 1000},
		{Timestamp: now, PlanID: "a", Model: "m", Protocol: "openai-chat", Status: 200, GenMs: 1000},
		{Timestamp: now, PlanID: "a", Model: "m", Protocol: "openai-chat", Status: 200, OutputTokens: 100, GenMs: 0},
	}
	for _, e := range entries {
		if err := st.Record(e); err != nil {
			t.Fatal(err)
		}
	}
	got, err := st.Aggregate("test", now.Add(-time.Second), now.Add(time.Second), "")
	if err != nil {
		t.Fatal(err)
	}
	// a: (70 + 50) / 1.5s = 80; b: (40 + 80) / 2s = 60; c: 300 / 0.6s = 500.
	if want := float64(540000) / 4100; got.Totals.AvgTokensPerSec != want {
		t.Fatalf("total speed = %v, want %v", got.Totals.AvgTokensPerSec, want)
	}
	want := map[string]float64{"a": 80, "b": 60, "c": 500}
	for _, b := range got.Buckets {
		if b.AvgTokensPerSec != want[b.Plan] {
			t.Errorf("%s speed = %v, want %v", b.Plan, b.AvgTokensPerSec, want[b.Plan])
		}
	}
	filtered, err := st.Aggregate("test", now.Add(-time.Second), now.Add(time.Second), "a")
	if err != nil || filtered.Totals.AvgTokensPerSec != 80 {
		t.Fatalf("filtered speed = %v, err = %v", filtered.Totals.AvgTokensPerSec, err)
	}
}

func TestMigrateReasoningStreamedLegacyDefault(t *testing.T) {
	path := filepath.Join(t.TempDir(), "usage.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`CREATE TABLE gateway_usage (
		id INTEGER PRIMARY KEY AUTOINCREMENT, ts INTEGER NOT NULL, plan_id TEXT NOT NULL, model TEXT NOT NULL,
		protocol TEXT NOT NULL, route_id TEXT NOT NULL, session_key TEXT NOT NULL,
		client_id TEXT NOT NULL DEFAULT '', status INTEGER NOT NULL, error_kind TEXT NOT NULL DEFAULT '',
		input_tokens INTEGER NOT NULL DEFAULT 0, output_tokens INTEGER NOT NULL DEFAULT 0,
		cache_read_tokens INTEGER NOT NULL DEFAULT 0, cache_write_tokens INTEGER NOT NULL DEFAULT 0,
		reasoning_tokens INTEGER NOT NULL DEFAULT 0, total_tokens INTEGER NOT NULL DEFAULT 0,
		ttft_ms INTEGER NOT NULL DEFAULT 0, duration_ms INTEGER NOT NULL DEFAULT 0,
		gen_ms INTEGER NOT NULL DEFAULT 0, is_retry INTEGER NOT NULL DEFAULT 0)`)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	_, err = db.Exec(`INSERT INTO gateway_usage
		(ts, plan_id, model, protocol, route_id, session_key, status, output_tokens, reasoning_tokens, total_tokens, ttft_ms, duration_ms, gen_ms)
		VALUES (?, 'p', 'm', 'openai-chat', '', '', 200, 100, 30, 130, 100, 1100, 1000)`, now.UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	st, err := Open(path, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	// Legacy rows default to reasoning_streamed=1, preserving their prior
	// full-token numerator (100 tokens / 1s = 100 tok/s).
	got, err := st.Aggregate("test", now.Add(-time.Second), now.Add(time.Second), "")
	if err != nil || got.Totals.AvgTokensPerSec != 100 || got.Totals.ReasoningTokens != 30 {
		t.Fatalf("legacy totals = %+v, err = %v", got.Totals, err)
	}
	attempts, err := st.RecentAttempts(t.Context(), now.Add(-time.Second), now.Add(time.Second), 10)
	if err != nil || len(attempts) != 1 || !attempts[0].ReasoningStreamed || attempts[0].ReasoningTokens != 30 {
		t.Fatalf("legacy attempts = %+v, err = %v", attempts, err)
	}
	// New hidden-reasoning rows record explicit false and exclude reasoning.
	if err := st.Record(UsageEntry{
		Timestamp: now, PlanID: "p", Model: "m", Protocol: protocol.ProtocolOpenAIChat, Status: 200,
		OutputTokens: 100, ReasoningTokens: 30, TotalTokens: 130, GenMs: 1000,
	}); err != nil {
		t.Fatal(err)
	}
	got, err = st.Aggregate("test", now.Add(-time.Second), now.Add(time.Second), "")
	if err != nil || got.Totals.AvgTokensPerSec != 85 { // (100 + 70) / 2s
		t.Fatalf("mixed totals = %+v, err = %v", got.Totals, err)
	}
}

func TestRecentAttemptsBoundedAndOrdered(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "usage.db"), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	now := time.Now().Truncate(time.Millisecond)
	for i, offset := range []time.Duration{-time.Minute, 0, -time.Second, 0, time.Second} {
		if err := db.Record(UsageEntry{Timestamp: now.Add(offset), Status: 200, OutputTokens: int64(i)}); err != nil {
			t.Fatal(err)
		}
	}
	entries, err := db.RecentAttempts(t.Context(), now.Add(-time.Minute), now, 3)
	if err != nil || len(entries) != 3 || entries[0].OutputTokens != 2 || entries[1].OutputTokens != 1 || entries[2].OutputTokens != 3 {
		t.Fatalf("entries %+v err %v", entries, err)
	}
}

func TestAggregateWithTrendWindowsAndBoundaries(t *testing.T) {
	end := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		window      string
		wantBuckets int
		wantStep    time.Duration
	}{
		{window: "1h", wantBuckets: 60, wantStep: time.Minute},
		{window: "24h", wantBuckets: 48, wantStep: 30 * time.Minute},
		{window: "7d", wantBuckets: 56, wantStep: 3 * time.Hour},
	}

	for _, tc := range cases {
		t.Run(tc.window, func(t *testing.T) {
			st, err := Open(filepath.Join(t.TempDir(), "usage.db"), 30*24*time.Hour)
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()

			stepMs := tc.wantStep.Milliseconds()
			windowDur := time.Duration(tc.wantBuckets) * tc.wantStep
			start := end.Add(-windowDur)
			prevStart := start.Add(-windowDur)

			entries := []UsageEntry{
				// Outside previous window (excluded).
				{Timestamp: prevStart.Add(-time.Millisecond), PlanID: "p1", Model: "m1", Status: 200, TotalTokens: 999},
				// Exactly at prevStart -> previous[0].
				{Timestamp: prevStart, PlanID: "p1", Model: "m1", Status: 200, TotalTokens: 11},
				// End of previous[0] (1ms before bucket boundary).
				{Timestamp: prevStart.Add(tc.wantStep - time.Millisecond), PlanID: "p1", Model: "m1", Status: 500, TotalTokens: 13},
				// Exactly at start of previous[1].
				{Timestamp: prevStart.Add(tc.wantStep), PlanID: "p1", Model: "m1", IsRetry: true, Status: 429, TotalTokens: 17},
				// 1ms before current start -> previous[last].
				{Timestamp: start.Add(-time.Millisecond), PlanID: "p1", Model: "m1", Status: 200, ErrorKind: "stream_error", TotalTokens: 19},
				// Exactly at current start -> current[0] (must NOT appear in previous).
				{Timestamp: start, PlanID: "p1", Model: "m1", Status: 200, TotalTokens: 100},
				// 1ms before bucket 1 -> current[0].
				{Timestamp: start.Add(tc.wantStep - time.Millisecond), PlanID: "p1", Model: "m1", IsRetry: true, Status: 200, TotalTokens: 50},
				// Exactly at bucket 1 start -> current[1].
				{Timestamp: start.Add(tc.wantStep), PlanID: "p1", Model: "m1", Status: 200, ErrorKind: "upstream_error", TotalTokens: 200},
				// Middle bucket for another plan (excluded when filtering by p1).
				{Timestamp: start.Add(10 * tc.wantStep), PlanID: "p2", Model: "m2", Status: 502, TotalTokens: 700},
				// 1ms before exclusive end -> current[last].
				{Timestamp: end.Add(-time.Millisecond), PlanID: "p1", Model: "m1", IsRetry: true, Status: 503, TotalTokens: 300},
				// Exactly at exclusive end (excluded from both Totals and current).
				{Timestamp: end, PlanID: "p1", Model: "m1", Status: 200, TotalTokens: 888},
			}
			for _, e := range entries {
				if err := st.Record(e); err != nil {
					t.Fatal(err)
				}
			}

			got, err := st.AggregateWithTrend(tc.window, end, "")
			if err != nil {
				t.Fatal(err)
			}
			if got.Trend == nil {
				t.Fatal("expected non-nil Trend")
			}
			if got.Trend.StartMs != start.UnixMilli() || got.Trend.StepMs != stepMs {
				t.Fatalf("trend bounds = (%d, %d), want (%d, %d)", got.Trend.StartMs, got.Trend.StepMs, start.UnixMilli(), stepMs)
			}
			if got.Since.UnixMilli() != start.UnixMilli() || got.Until.UnixMilli() != end.UnixMilli() {
				t.Fatalf("response bounds = (%d, %d), want (%d, %d)", got.Since.UnixMilli(), got.Until.UnixMilli(), start.UnixMilli(), end.UnixMilli())
			}
			if len(got.Trend.Current) != tc.wantBuckets {
				t.Fatalf("len(current) = %d, want %d", len(got.Trend.Current), tc.wantBuckets)
			}
			if len(got.Trend.Previous) != tc.wantBuckets {
				t.Fatalf("len(previous) = %d, want %d", len(got.Trend.Previous), tc.wantBuckets)
			}

			wantPrev0 := api.GatewayUsagePoint{Requests: 2, Errors: 1, TotalTokens: 24, Retries: 0}
			wantPrev1 := api.GatewayUsagePoint{Requests: 0, Errors: 1, TotalTokens: 17, Retries: 1}
			wantPrevLast := api.GatewayUsagePoint{Requests: 1, Errors: 1, TotalTokens: 19, Retries: 0}
			if got.Trend.Previous[0] != wantPrev0 || got.Trend.Previous[1] != wantPrev1 || got.Trend.Previous[tc.wantBuckets-1] != wantPrevLast {
				t.Fatalf("unexpected previous boundary buckets: [0]=%+v [1]=%+v [last]=%+v",
					got.Trend.Previous[0], got.Trend.Previous[1], got.Trend.Previous[tc.wantBuckets-1])
			}

			wantCur0 := api.GatewayUsagePoint{Requests: 1, Errors: 0, TotalTokens: 150, Retries: 1}
			wantCur1 := api.GatewayUsagePoint{Requests: 1, Errors: 1, TotalTokens: 200, Retries: 0}
			wantCur10 := api.GatewayUsagePoint{Requests: 1, Errors: 1, TotalTokens: 700, Retries: 0}
			wantCurLast := api.GatewayUsagePoint{Requests: 0, Errors: 1, TotalTokens: 300, Retries: 1}
			if got.Trend.Current[0] != wantCur0 || got.Trend.Current[1] != wantCur1 || got.Trend.Current[10] != wantCur10 || got.Trend.Current[tc.wantBuckets-1] != wantCurLast {
				t.Fatalf("unexpected current boundary buckets: [0]=%+v [1]=%+v [10]=%+v [last]=%+v",
					got.Trend.Current[0], got.Trend.Current[1], got.Trend.Current[10], got.Trend.Current[tc.wantBuckets-1])
			}

			// Sum of current buckets must match Totals exactly.
			var sum api.GatewayUsagePoint
			for _, pt := range got.Trend.Current {
				sum.Requests += pt.Requests
				sum.Errors += pt.Errors
				sum.TotalTokens += pt.TotalTokens
				sum.Retries += pt.Retries
			}
			wantSum := api.GatewayUsagePoint{
				Requests:    got.Totals.Requests,
				Errors:      got.Totals.Errors,
				TotalTokens: got.Totals.TotalTokens,
				Retries:     got.Totals.Retries,
			}
			if sum != wantSum {
				t.Fatalf("sum(current) = %+v, Totals = %+v", sum, wantSum)
			}

			// Plan filter applies consistently to Totals, current, and previous.
			filtered, err := st.AggregateWithTrend(tc.window, end, "p2")
			if err != nil {
				t.Fatal(err)
			}
			if filtered.Totals.Requests != 1 || filtered.Totals.TotalTokens != 700 {
				t.Fatalf("filtered totals = %+v", filtered.Totals)
			}
			if filtered.Trend == nil || filtered.Trend.Previous != nil {
				t.Fatalf("expected previous omitted for p2 (no prior records), got %+v", filtered.Trend)
			}
		})
	}
}

func TestAggregateWithTrendEmptyAndPreviousOmission(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "usage.db"), 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	end := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)

	// Completely empty DB: current has 60 zero points, previous is omitted in JSON.
	empty, err := st.AggregateWithTrend("1h", end, "")
	if err != nil {
		t.Fatal(err)
	}
	if empty.Trend == nil || len(empty.Trend.Current) != 60 || empty.Trend.Previous != nil {
		t.Fatalf("unexpected empty trend: %+v", empty.Trend)
	}
	raw, err := json.Marshal(empty)
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	trendMap, ok := decoded["trend"].(map[string]any)
	if !ok {
		t.Fatalf("missing trend object in JSON: %s", raw)
	}
	if _, hasPrev := trendMap["previous"]; hasPrev {
		t.Fatalf("expected previous key to be omitted in JSON: %s", raw)
	}

	// Verify zero fields on UsagePoint are explicitly serialized.
	currentArr := trendMap["current"].([]any)
	pt0 := currentArr[0].(map[string]any)
	for _, key := range []string{"requests", "errors", "totalTokens", "retries"} {
		if _, exists := pt0[key]; !exists {
			t.Fatalf("expected UsagePoint field %q to be serialized: %v", key, pt0)
		}
	}

	// Previous period has only a zero-token retry record: previous MUST be included.
	if err := st.Record(UsageEntry{
		Timestamp: end.Add(-90 * time.Minute),
		PlanID:    "p1",
		Model:     "m1",
		Status:    200,
		IsRetry:   true,
	}); err != nil {
		t.Fatal(err)
	}
	prevOnly, err := st.AggregateWithTrend("1h", end, "")
	if err != nil {
		t.Fatal(err)
	}
	if prevOnly.Totals.Requests != 0 || prevOnly.Totals.Retries != 0 || prevOnly.Totals.TotalTokens != 0 {
		t.Fatalf("expected zero current totals, got %+v", prevOnly.Totals)
	}
	if prevOnly.Trend == nil || len(prevOnly.Trend.Previous) != 60 {
		t.Fatalf("expected 60 previous points for prior retry row, got %+v", prevOnly.Trend)
	}
	if prevOnly.Trend.Previous[30].Retries != 1 || prevOnly.Trend.Previous[30].Requests != 0 {
		t.Fatalf("unexpected previous[30]: %+v", prevOnly.Trend.Previous[30])
	}

	// Unsupported window returns an error.
	if _, err := st.AggregateWithTrend("5h", end, ""); err == nil {
		t.Fatal("expected error for unsupported trend window 5h")
	}

	// Nil store degrades gracefully without panicking or emitting trend.
	var nilStore *Store
	nilResp, err := nilStore.AggregateWithTrend("24h", end, "")
	if err != nil || nilResp.Trend != nil || nilResp.Buckets == nil {
		t.Fatalf("unexpected nil store response: %+v, err=%v", nilResp, err)
	}
}

func TestNilAndEmptyStoreAggregate(t *testing.T) {
	end := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	start := end.Add(-24 * time.Hour)

	for _, tc := range []struct {
		name string
		st   *Store
	}{
		{name: "nil store", st: nil},
		{name: "nil db", st: &Store{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			agg, err := tc.st.Aggregate("24h", start, end, "")
			if err != nil || agg.Window != "24h" || agg.Since != start || agg.Until != end || agg.Buckets == nil || len(agg.Buckets) != 0 || agg.Totals != (api.GatewayUsageBucket{}) {
				t.Fatalf("Aggregate() = %+v, err=%v", agg, err)
			}
			trendResp, err := tc.st.AggregateWithTrend("24h", end, "")
			if err != nil || trendResp.Window != "24h" || trendResp.Since != start || trendResp.Until != end || trendResp.Buckets == nil || len(trendResp.Buckets) != 0 || trendResp.Trend != nil {
				t.Fatalf("AggregateWithTrend() = %+v, err=%v", trendResp, err)
			}
		})
	}
}

func TestAggregateWithTrendPartialFailure(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "usage.db"), 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	end := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	start := end.Add(-time.Hour)
	for _, entry := range []UsageEntry{
		{Timestamp: start.Add(5 * time.Minute), PlanID: "p1", Model: "m1", Status: 200, TotalTokens: 100},
		{Timestamp: start.Add(10 * time.Minute), PlanID: "p1", Model: "m1", Status: 500, IsRetry: true, TotalTokens: 23},
	} {
		if err := st.Record(entry); err != nil {
			t.Fatal(err)
		}
	}

	spec, ok := LookupTrendWindow("1h")
	if !ok {
		t.Fatal("missing 1h trend spec")
	}
	tx, err := st.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()

	trendBoom := errors.New("trend sql failed")
	resp, err := aggregateWithTrend(tx, spec, "1h", start, end, "", "", func(rowQueryer, TrendWindow, int64, int64, string, string) (*api.GatewayUsageTrend, error) {
		return nil, trendBoom
	})
	if !errors.Is(err, ErrTrendUnavailable) || !errors.Is(err, trendBoom) {
		t.Fatalf("expected ErrTrendUnavailable wrapping trendBoom, got %v", err)
	}
	if resp.Trend != nil {
		t.Fatalf("expected nil Trend on trend SQL failure, got %+v", resp.Trend)
	}
	if resp.Totals.Requests != 1 || resp.Totals.Retries != 1 || resp.Totals.Errors != 1 || resp.Totals.TotalTokens != 123 || len(resp.Buckets) != 1 {
		t.Fatalf("expected intact totals and buckets on trend failure, got %+v", resp)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}

	// Primary aggregate SQL failure must keep returning its own error without ErrTrendUnavailable.
	if _, err := st.db.Exec(`DROP TABLE gateway_usage`); err != nil {
		t.Fatal(err)
	}
	_, aggErr := st.AggregateWithTrend("1h", end, "")
	if aggErr == nil || errors.Is(aggErr, ErrTrendUnavailable) {
		t.Fatalf("expected primary aggregate error without ErrTrendUnavailable, got %v", aggErr)
	}
}

func TestAggregatePopulatesBucketWeightFields(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "usage.db"), 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	base := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	entries := []UsageEntry{
		// Bucket 1: commandcode / claude-sonnet-4-6 (2 weighted samples, 1 error without genMs)
		{Timestamp: base.Add(time.Minute), PlanID: "commandcode", Model: "claude-sonnet-4-6", Protocol: "anthropic", Status: 200, InputTokens: 1000, OutputTokens: 500, TotalTokens: 1500, TTFTMs: 200, DurationMs: 1200, GenMs: 1000},
		{Timestamp: base.Add(2 * time.Minute), PlanID: "commandcode", Model: "claude-sonnet-4-6", Protocol: "anthropic", Status: 200, InputTokens: 1000, OutputTokens: 1500, TotalTokens: 2500, TTFTMs: 400, DurationMs: 2800, GenMs: 3000},
		{Timestamp: base.Add(3 * time.Minute), PlanID: "commandcode", Model: "claude-sonnet-4-6", Protocol: "anthropic", Status: 500, ErrorKind: "upstream", DurationMs: 500},
		// Bucket 2: commandcode / gpt-5.4 (1 fast sample, uneven weight)
		{Timestamp: base.Add(4 * time.Minute), PlanID: "commandcode", Model: "gpt-5.4", Protocol: "openai-responses", Status: 200, InputTokens: 500, OutputTokens: 200, TotalTokens: 700, TTFTMs: 100, DurationMs: 400, GenMs: 1000},
	}
	for _, e := range entries {
		if err := st.Record(e); err != nil {
			t.Fatal(err)
		}
	}

	resp, err := st.Aggregate("24h", base, base.Add(time.Hour), "")
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.Buckets) != 2 {
		t.Fatalf("expected 2 buckets, got %d", len(resp.Buckets))
	}
	// Buckets sorted by totalTokens desc: claude-sonnet-4-6 (4000) then gpt-5.4 (700).
	b0 := resp.Buckets[0]
	if b0.TTFTSamples != 2 || b0.DurationSamples != 3 || b0.GenTokens != 2000 || b0.GenMs != 4000 {
		t.Fatalf("unexpected bucket[0] weights: %+v", b0)
	}
	b1 := resp.Buckets[1]
	if b1.TTFTSamples != 1 || b1.DurationSamples != 1 || b1.GenTokens != 200 || b1.GenMs != 1000 {
		t.Fatalf("unexpected bucket[1] weights: %+v", b1)
	}
	if resp.Totals.TTFTSamples != 3 || resp.Totals.DurationSamples != 4 || resp.Totals.GenTokens != 2200 || resp.Totals.GenMs != 5000 {
		t.Fatalf("unexpected totals weights: %+v", resp.Totals)
	}
	// Weighted speed across both buckets = 2200 * 1000 / 5000 = 440 tok/s (NOT simple mean (500 + 200)/2 = 350).
	if math.Abs(resp.Totals.AvgTokensPerSec-440) > 1e-6 {
		t.Fatalf("expected weighted totals speed 440, got %v", resp.Totals.AvgTokensPerSec)
	}
}

func TestRecordTotalTokensByProtocol(t *testing.T) {
	now := time.Date(2026, 12, 25, 1, 0, 0, 0, time.UTC)
	cases := []struct {
		name          string
		entry         UsageEntry
		wantTotal     int64
		wantReasoning int64
	}{
		{
			name: "openai-chat overrides double-counted caller total",
			entry: UsageEntry{
				Protocol:        protocol.ProtocolOpenAIChat,
				InputTokens:     100,
				OutputTokens:    50,
				ReasoningTokens: 20,
				TotalTokens:     170,
			},
			wantTotal:     150,
			wantReasoning: 20,
		},
		{
			name: "openai-chat computes total when omitted",
			entry: UsageEntry{
				Protocol:        protocol.ProtocolOpenAIChat,
				InputTokens:     100,
				OutputTokens:    50,
				ReasoningTokens: 20,
			},
			wantTotal:     150,
			wantReasoning: 20,
		},
		{
			name: "openai-chat includes cache fields without reasoning",
			entry: UsageEntry{
				Protocol:         protocol.ProtocolOpenAIChat,
				InputTokens:      80,
				OutputTokens:     50,
				CacheReadTokens:  20,
				CacheWriteTokens: 10,
				ReasoningTokens:  20,
				TotalTokens:      180,
			},
			wantTotal:     160,
			wantReasoning: 20,
		},
		{
			name: "openai-chat preserves summary-only total",
			entry: UsageEntry{
				Protocol:    protocol.ProtocolOpenAIChat,
				TotalTokens: 500,
			},
			wantTotal:     500,
			wantReasoning: 0,
		},
		{
			name: "openai-responses overrides double-counted caller total",
			entry: UsageEntry{
				Protocol:        protocol.ProtocolOpenAIResponses,
				InputTokens:     100,
				OutputTokens:    50,
				ReasoningTokens: 20,
				TotalTokens:     170,
			},
			wantTotal:     150,
			wantReasoning: 20,
		},
		{
			name: "openai-responses includes cache fields without reasoning",
			entry: UsageEntry{
				Protocol:         protocol.ProtocolOpenAIResponses,
				InputTokens:      80,
				OutputTokens:     50,
				CacheReadTokens:  20,
				CacheWriteTokens: 10,
				ReasoningTokens:  20,
				TotalTokens:      180,
			},
			wantTotal:     160,
			wantReasoning: 20,
		},
		{
			name: "gemini adds independent thoughts when total omitted",
			entry: UsageEntry{
				Protocol:        protocol.ProtocolGemini,
				InputTokens:     100,
				OutputTokens:    50,
				ReasoningTokens: 20,
			},
			wantTotal:     170,
			wantReasoning: 20,
		},
		{
			name: "gemini includes independent thoughts even if caller omitted them",
			entry: UsageEntry{
				Protocol:        protocol.ProtocolGemini,
				InputTokens:     100,
				OutputTokens:    50,
				ReasoningTokens: 20,
				TotalTokens:     150,
			},
			wantTotal:     170,
			wantReasoning: 20,
		},
		{
			name: "gemini preserves summary-only total",
			entry: UsageEntry{
				Protocol:    protocol.ProtocolGemini,
				TotalTokens: 500,
			},
			wantTotal:     500,
			wantReasoning: 0,
		},
		{
			name: "gemini includes cache read and thoughts",
			entry: UsageEntry{
				Protocol:        protocol.ProtocolGemini,
				InputTokens:     80,
				OutputTokens:    50,
				CacheReadTokens: 20,
				ReasoningTokens: 20,
				TotalTokens:     170,
			},
			wantTotal:     170,
			wantReasoning: 20,
		},
		{
			name: "anthropic fallback sums all fields when total is zero",
			entry: UsageEntry{
				Protocol:        protocol.ProtocolAnthropic,
				InputTokens:     100,
				OutputTokens:    50,
				ReasoningTokens: 20,
			},
			wantTotal:     170,
			wantReasoning: 20,
		},
		{
			name: "anthropic preserves caller-supplied total",
			entry: UsageEntry{
				Protocol:        protocol.ProtocolAnthropic,
				InputTokens:     100,
				OutputTokens:    50,
				ReasoningTokens: 20,
				TotalTokens:     150,
			},
			wantTotal:     150,
			wantReasoning: 20,
		},
		{
			name: "openai-decisions keeps existing default behavior",
			entry: UsageEntry{
				Protocol:        protocol.ProtocolOpenAIDecisions,
				InputTokens:     100,
				OutputTokens:    50,
				ReasoningTokens: 20,
				TotalTokens:     170,
			},
			wantTotal:     170,
			wantReasoning: 20,
		},
		{
			name: "empty protocol preserves caller-supplied total",
			entry: UsageEntry{
				TotalTokens: 999,
			},
			wantTotal:     999,
			wantReasoning: 0,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st, err := Open(filepath.Join(t.TempDir(), "usage.db"), time.Hour)
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()

			e := tc.entry
			e.Timestamp = now
			e.PlanID = "plan"
			e.Model = "model"
			e.Status = 200
			if err := st.Record(e); err != nil {
				t.Fatal(err)
			}

			var gotTotal, gotReasoning int64
			if err := st.db.QueryRow(`SELECT total_tokens, reasoning_tokens FROM gateway_usage`).Scan(&gotTotal, &gotReasoning); err != nil {
				t.Fatal(err)
			}
			if gotTotal != tc.wantTotal || gotReasoning != tc.wantReasoning {
				t.Fatalf("stored row = (total=%d, reasoning=%d), want (total=%d, reasoning=%d)", gotTotal, gotReasoning, tc.wantTotal, tc.wantReasoning)
			}

			reqs, toks, err := st.WindowTotals("plan", now.Add(-time.Second))
			if err != nil || reqs != 1 || toks != tc.wantTotal {
				t.Fatalf("WindowTotals = (%d, %d, %v), want (1, %d, nil)", reqs, toks, err, tc.wantTotal)
			}

			agg, err := st.Aggregate("test", now.Add(-time.Second), now.Add(time.Second), "plan")
			if err != nil {
				t.Fatal(err)
			}
			if agg.Totals.TotalTokens != tc.wantTotal || agg.Totals.ReasoningTokens != tc.wantReasoning {
				t.Fatalf("Aggregate totals = (total=%d, reasoning=%d), want (total=%d, reasoning=%d)",
					agg.Totals.TotalTokens, agg.Totals.ReasoningTokens, tc.wantTotal, tc.wantReasoning)
			}
		})
	}
}
