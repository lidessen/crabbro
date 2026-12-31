package ledger

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/lidessen/crabbro/internal/gateway/protocol"
)

func TestOpenInMemory(t *testing.T) {
	s, err := OpenInMemory()
	if err != nil {
		t.Fatalf("OpenInMemory: %v", err)
	}
	defer s.Close()

	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	if err := s.Record(UsageEntry{
		Timestamp:    now,
		PlanID:       "plan-a",
		Model:        "m1",
		Protocol:     protocol.ProtocolAnthropic,
		RouteID:      "default",
		Status:       200,
		InputTokens:  1000,
		OutputTokens: 200,
	}); err != nil {
		t.Fatalf("Record: %v", err)
	}
	reqs, toks, err := s.WindowTotals("plan-a", now.Add(-time.Hour))
	if err != nil {
		t.Fatalf("WindowTotals: %v", err)
	}
	if reqs != 1 || toks != 1200 {
		t.Fatalf("WindowTotals = (%d, %d), want (1, 1200)", reqs, toks)
	}
}

func TestOpenReadOnlyAndQueryAttempts(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "usage.db")
	rw, err := Open(path, 24*time.Hour)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	base := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	entries := []UsageEntry{
		{Timestamp: base, PlanID: "p1", Model: "m1", Protocol: protocol.ProtocolAnthropic, Status: 200, InputTokens: 500, OutputTokens: 100, ReasoningTokens: 40, ReasoningStreamed: false, TTFTMs: 400, GenMs: 1000, DurationMs: 1400},
		{Timestamp: base.Add(time.Minute), PlanID: "p1", Model: "m1", Protocol: protocol.ProtocolAnthropic, Status: 200, InputTokens: 600, OutputTokens: 120, IsRetry: true, ClientID: "claude-code", TTFTMs: 500, GenMs: 1200, DurationMs: 1700},
	}
	for _, e := range entries {
		if err := rw.Record(e); err != nil {
			t.Fatalf("Record: %v", err)
		}
	}
	if err := rw.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	ro, err := OpenReadOnly(path)
	if err != nil {
		t.Fatalf("OpenReadOnly: %v", err)
	}
	defer ro.Close()

	ctx := context.Background()
	earliest, latest, count, err := ro.TimestampBounds(ctx)
	if err != nil {
		t.Fatalf("TimestampBounds: %v", err)
	}
	if count != 2 || !earliest.Equal(base) || !latest.Equal(base.Add(time.Minute)) {
		t.Fatalf("bounds = (%v, %v, %d)", earliest, latest, count)
	}

	rows, err := ro.QueryAttempts(ctx, earliest, latest)
	if err != nil {
		t.Fatalf("QueryAttempts: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("len(rows) = %d, want 2", len(rows))
	}
	if rows[0].ReasoningStreamed {
		t.Fatalf("expected rows[0].ReasoningStreamed == false")
	}
	if !rows[1].IsRetry || rows[1].ClientID != "claude-code" {
		t.Fatalf("unexpected rows[1]: %+v", rows[1])
	}
	if err := ro.Record(UsageEntry{Timestamp: base, PlanID: "p1", Model: "m1", Protocol: protocol.ProtocolAnthropic, Status: 200}); err == nil {
		t.Fatalf("expected write to read-only ledger to fail")
	}

	if _, err := OpenReadOnly(filepath.Join(dir, "missing.db")); err == nil {
		t.Fatalf("expected OpenReadOnly on missing file to fail")
	}
}
