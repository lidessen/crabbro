package sim

import (
	"bytes"
	"context"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/gateway/ledger"
	"github.com/lidessen/crabbro/internal/gateway/protocol"
	"github.com/lidessen/crabbro/internal/gateway/router"
)

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", path, err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func makeTestGatewayDir(t *testing.T, routeYAML string) string {
	t.Helper()
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "plans", "primary.yaml"), `version: 1
id: primary
provider: anthropic
credential: primary_key
billing:
  kind: subscription
  cycle: monthly
  allowance: expiring
limits:
  concurrency: 4
  reservePct: 25
endpoints:
  anthropic:
    baseUrl: https://api.primary.example
models:
  claude-sonnet-4-6:
    tier: strong
    codingScore: 0.9
    contextWindow: 200000
    cacheTtl: 5m
    capabilities:
      tools: true
      thinking: true
      promptCache: true
    pricing:
      inputPerMillion: 3.0
      outputPerMillion: 15.0
      cacheReadPerMillion: 0.3
      cacheWritePerMillion: 3.75
`)
	writeFile(t, filepath.Join(dir, "plans", "secondary.yaml"), `version: 1
id: secondary
provider: anthropic
credential: secondary_key
billing:
  kind: subscription
  cycle: monthly
  allowance: expiring
limits:
  concurrency: 4
endpoints:
  anthropic:
    baseUrl: https://api.secondary.example
models:
  claude-sonnet-4-6:
    tier: strong
    codingScore: 0.85
    contextWindow: 200000
    cacheTtl: 5m
    capabilities:
      tools: true
      thinking: true
      promptCache: true
    pricing:
      inputPerMillion: 3.0
      outputPerMillion: 15.0
      cacheReadPerMillion: 0.3
      cacheWritePerMillion: 3.75
`)
	writeFile(t, filepath.Join(dir, "plans", "metered.yaml"), `version: 1
id: metered
provider: anthropic
credential: metered_key
billing:
  kind: pay-as-you-go
  cycle: usage
  allowance: metered
limits:
  concurrency: 8
endpoints:
  anthropic:
    baseUrl: https://api.metered.example
models:
  claude-sonnet-4-6:
    tier: strong
    codingScore: 0.9
    contextWindow: 200000
    cacheTtl: 5m
    capabilities:
      tools: true
      thinking: true
      promptCache: true
    pricing:
      inputPerMillion: 5.0
      outputPerMillion: 25.0
      cacheReadPerMillion: 0.5
      cacheWritePerMillion: 6.0
`)
	writeFile(t, filepath.Join(dir, "routes", "default.yaml"), routeYAML)
	return dir
}

const baselineRouteYAML = `version: 1
id: default
priority: 10
match:
  protocols: [anthropic]
  models: ["*"]
policy:
  preset: balanced
targets:
  - plan: primary
    model: claude-sonnet-4-6
    priority: 10
  - plan: secondary
    model: claude-sonnet-4-6
    priority: 20
  - plan: metered
    model: claude-sonnet-4-6
    priority: 160
`

const meteredFirstRouteYAML = `version: 1
id: default
priority: 10
match:
  protocols: [anthropic]
  models: ["*"]
policy:
  preset: strict-failover
targets:
  - plan: metered
    model: claude-sonnet-4-6
    priority: 10
  - plan: primary
    model: claude-sonnet-4-6
    priority: 20
`

func TestCalibrateSpeedsReasoningStreamedSemantics(t *testing.T) {
	entries := []ledger.UsageEntry{
		// Anthropic with hidden reasoning: numerator = 200 - 100 = 100 tokens over 2000ms => 50 tok/s.
		{
			PlanID: "p1", Model: "m1", Protocol: protocol.ProtocolAnthropic, Status: 200,
			OutputTokens: 200, ReasoningTokens: 100, ReasoningStreamed: false, TTFTMs: 600, GenMs: 2000,
		},
		// Gemini with streamed reasoning: numerator = 120 + 80 = 200 tokens over 2000ms => 100 tok/s.
		{
			PlanID: "p2", Model: "g1", Protocol: protocol.ProtocolGemini, Status: 200,
			OutputTokens: 120, ReasoningTokens: 80, ReasoningStreamed: true, TTFTMs: 400, GenMs: 2000,
		},
		// Rejected short burst (< 250ms) and implausible spike (> 1000 tok/s).
		{
			PlanID: "p1", Model: "m1", Protocol: protocol.ProtocolAnthropic, Status: 200,
			OutputTokens: 500, GenMs: 100, TTFTMs: 100, ReasoningStreamed: true,
		},
		{
			PlanID: "p1", Model: "m1", Protocol: protocol.ProtocolAnthropic, Status: 200,
			OutputTokens: 5000, GenMs: 1000, TTFTMs: 100, ReasoningStreamed: true,
		},
		// Router sentinel and failed requests ignored.
		{
			PlanID: ledger.RouterPlanID, Model: "m1", Protocol: protocol.ProtocolAnthropic, Status: 429,
			OutputTokens: 100, GenMs: 1000, TTFTMs: 100,
		},
	}

	cal := CalibrateSpeeds(entries, nil)
	p1 := cal.Resolve("p1", "m1", &config.ModelSpec{Tier: config.TierStrong})
	if math.Abs(p1.TokPerSec-50.0) > 0.01 {
		t.Fatalf("p1/m1 tok/s = %.2f, want 50.00", p1.TokPerSec)
	}
	if p1.Source != "calibrated" || p1.SampleCount != 1 {
		t.Fatalf("p1/m1 meta = (source=%s, samples=%d), want (calibrated, 1)", p1.Source, p1.SampleCount)
	}
	p2 := cal.Resolve("p2", "g1", &config.ModelSpec{Tier: config.TierFast})
	if math.Abs(p2.TokPerSec-100.0) > 0.01 {
		t.Fatalf("p2/g1 tok/s = %.2f, want 100.00", p2.TokPerSec)
	}
	// Fallback to model-calibrated when another plan serves m1.
	pOther := cal.Resolve("p9", "m1", &config.ModelSpec{Tier: config.TierStrong})
	if pOther.Source != "model-calibrated" || math.Abs(pOther.TokPerSec-50.0) > 0.01 {
		t.Fatalf("p9/m1 = %+v, want model-calibrated 50 tok/s", pOther)
	}
	// Speed override takes precedence.
	calOv := CalibrateSpeeds(entries, []SpeedOverride{{Plan: "p1", Model: "m1", TokPerSec: 120, TTFTMs: 300}})
	pOv := calOv.Resolve("p1", "m1", &config.ModelSpec{Tier: config.TierStrong})
	if pOv.Source != "override" || pOv.TokPerSec != 120 || pOv.TTFTMs != 300 {
		t.Fatalf("override = %+v, want 120 tok/s / 300ms", pOv)
	}
}

func TestParseSpeedOverride(t *testing.T) {
	ov, err := ParseSpeedOverride("primary/claude-sonnet-4-6=65.5,420")
	if err != nil {
		t.Fatalf("ParseSpeedOverride: %v", err)
	}
	if ov.Plan != "primary" || ov.Model != "claude-sonnet-4-6" || ov.TokPerSec != 65.5 || ov.TTFTMs != 420 {
		t.Fatalf("unexpected override: %+v", ov)
	}
	if _, err := ParseSpeedOverride("bad"); err == nil {
		t.Fatalf("expected error on invalid override")
	}
	if _, err := ParseSpeedOverride("p/m=-5"); err == nil {
		t.Fatalf("expected error on negative tok/s")
	}
}

func TestConcurrencyQueueingFanOut(t *testing.T) {
	dir := makeTestGatewayDir(t, baselineRouteYAML)
	snap, _, err := LoadConfig(dir)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	// Launch 8 overlapping cold-start requests 50ms apart; each takes ~10s active duration.
	start := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	events := make([]Event, 0, 8)
	for i := 0; i < 8; i++ {
		events = append(events, Event{
			ID:                   i + 1,
			Timestamp:            start.Add(time.Duration(i*50) * time.Millisecond),
			Protocol:             config.ProtocolAnthropic,
			Family:               config.FamilyGenerative,
			RequestedModel:       "claude-sonnet-4-6",
			Urgency:              router.UrgencyForeground,
			SessionKey:           "ses-" + string(rune('a'+i)),
			TurnPhase:            router.PhaseColdStart,
			MessageCount:         1,
			EstimatedInputTokens: 2000,
			InputTokens:          2000,
			OutputTokens:         500,
			ReasoningStreamed:    true,
		})
	}
	cal := CalibrateSpeeds(nil, []SpeedOverride{
		{Plan: "primary", Model: "claude-sonnet-4-6", TokPerSec: 50, TTFTMs: 500},
		{Plan: "secondary", Model: "claude-sonnet-4-6", TokPerSec: 50, TTFTMs: 500},
	})
	card, err := Simulate(context.Background(), snap, dir, "unit-test", "1m", events, cal, nil, 1.0, nil)
	if err != nil {
		t.Fatalf("Simulate: %v", err)
	}
	if card.SucceededRequests != 8 {
		t.Fatalf("SucceededRequests = %d, want 8", card.SucceededRequests)
	}
	plansUsed := map[string]int{}
	for _, cell := range card.RoutePlanMatrix {
		plansUsed[cell.Plan] += cell.Requests
	}
	if plansUsed["primary"] == 0 || plansUsed["secondary"] == 0 {
		t.Fatalf("expected balanced fan-out across primary and secondary under concurrency, got %v", plansUsed)
	}
	if card.SpeedLatency.Foreground.LatencyP90Ms <= card.SpeedLatency.Foreground.LatencyP50Ms {
		t.Fatalf("expected queueing delay to widen p90 over p50, got p50=%.1f p90=%.1f",
			card.SpeedLatency.Foreground.LatencyP50Ms, card.SpeedLatency.Foreground.LatencyP90Ms)
	}
}

func TestAllBuiltinScenarios(t *testing.T) {
	dir := makeTestGatewayDir(t, baselineRouteYAML)
	ctx := context.Background()
	for _, info := range BuiltinScenarios() {
		t.Run(info.Name, func(t *testing.T) {
			card, err := Run(ctx, Options{
				ConfigDir:    dir,
				ScenarioName: info.Name,
				Seed:         42,
			})
			if err != nil {
				t.Fatalf("Run(%s): %v", info.Name, err)
			}
			if card.TotalRequests == 0 || card.SucceededRequests == 0 {
				t.Fatalf("scenario %s produced no succeeded requests: %+v", info.Name, card)
			}
			if card.SpeedLatency.Foreground.Requests == 0 || card.SpeedLatency.Background.Requests == 0 {
				t.Fatalf("scenario %s missing fg/bg split: fg=%d bg=%d",
					info.Name, card.SpeedLatency.Foreground.Requests, card.SpeedLatency.Background.Requests)
			}
			var buf bytes.Buffer
			FormatScorecard(&buf, card)
			if !strings.Contains(buf.String(), "Route x Plan Traffic Split") {
				t.Fatalf("formatted scorecard missing matrix header")
			}
			if strings.Contains(buf.String(), "%!") {
				t.Fatalf("formatted scorecard contains invalid fmt verb: %s", buf.String())
			}
		})
	}
}

func TestCompareSameTraceAndMeteredLeakage(t *testing.T) {
	baseDir := makeTestGatewayDir(t, baselineRouteYAML)
	candDir := makeTestGatewayDir(t, meteredFirstRouteYAML)

	report, err := RunCompare(context.Background(), Options{
		ConfigDir:    baseDir,
		CandidateDir: candDir,
		ScenarioName: "primary-429-outage",
		Seed:         7,
	})
	if err != nil {
		t.Fatalf("RunCompare: %v", err)
	}
	if report.Baseline.TotalRequests != report.Candidate.TotalRequests {
		t.Fatalf("trace mismatch: base=%d cand=%d", report.Baseline.TotalRequests, report.Candidate.TotalRequests)
	}
	if report.Candidate.PayPerTokenLeakageUSD <= report.Baseline.PayPerTokenLeakageUSD {
		t.Fatalf("expected metered-first candidate to leak more USD: base=$%.2f cand=$%.2f",
			report.Baseline.PayPerTokenLeakageUSD, report.Candidate.PayPerTokenLeakageUSD)
	}
	if report.Delta.PayPerTokenLeakageUSD <= 0 {
		t.Fatalf("expected positive pay-per-token leakage delta, got %.2f", report.Delta.PayPerTokenLeakageUSD)
	}
	var buf bytes.Buffer
	FormatCompare(&buf, report)
	if strings.Contains(buf.String(), "%!") {
		t.Fatalf("FormatCompare contains invalid fmt verb: %s", buf.String())
	}
}

func TestUsageDBReplayDeduplicatesRetries(t *testing.T) {
	dir := makeTestGatewayDir(t, baselineRouteYAML)
	usagePath := filepath.Join(dir, "usage.db")
	rw, err := ledger.Open(usagePath, 30*24*time.Hour)
	if err != nil {
		t.Fatalf("open usage.db: %v", err)
	}
	base := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	rows := []ledger.UsageEntry{
		{Timestamp: base, PlanID: "primary", Model: "claude-sonnet-4-6", Protocol: protocol.ProtocolAnthropic, RouteID: "default", SessionKey: "s1", Status: 200, InputTokens: 3000, OutputTokens: 400, CacheReadTokens: 0, TTFTMs: 500, GenMs: 4000, DurationMs: 4500, ReasoningStreamed: true},
		{Timestamp: base.Add(10 * time.Second), PlanID: "primary", Model: "claude-sonnet-4-6", Protocol: protocol.ProtocolAnthropic, RouteID: "default", SessionKey: "s1", Status: 200, InputTokens: 1000, OutputTokens: 300, CacheReadTokens: 2000, TTFTMs: 400, GenMs: 3000, DurationMs: 3400, IsRetry: true, ReasoningStreamed: true},
		{Timestamp: base.Add(30 * time.Second), PlanID: "primary", Model: "claude-sonnet-4-6:background", Protocol: protocol.ProtocolAnthropic, RouteID: "default", SessionKey: "s2", Status: 200, InputTokens: 1500, OutputTokens: 200, TTFTMs: 450, GenMs: 2000, DurationMs: 2450, ReasoningStreamed: true},
	}
	for _, r := range rows {
		if err := rw.Record(r); err != nil {
			t.Fatalf("Record: %v", err)
		}
	}
	if err := rw.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	card, err := Run(context.Background(), Options{
		ConfigDir:   dir,
		Window:      7 * 24 * time.Hour,
		WindowLabel: "7d",
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if card.TotalRequests != 2 {
		t.Fatalf("TotalRequests = %d, want 2 (retry must be deduplicated)", card.TotalRequests)
	}
	if card.SpeedLatency.Foreground.Requests != 1 || card.SpeedLatency.Background.Requests != 1 {
		t.Fatalf("unexpected fg/bg split: fg=%d bg=%d",
			card.SpeedLatency.Foreground.Requests, card.SpeedLatency.Background.Requests)
	}
	if math.Abs(card.SpeedLatency.Overall.EffectiveTokPerSec-100.0) > 1.0 {
		t.Fatalf("expected calibrated ~100 tok/s, got %.2f", card.SpeedLatency.Overall.EffectiveTokPerSec)
	}
}
