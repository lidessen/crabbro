package sim

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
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
	"github.com/lidessen/crabbro/pkg/api"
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

func makeMultiRouteGatewayDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "plans", "chatgpt-oauth.yaml"), `version: 1
id: chatgpt-oauth
provider: openai
credential: openai_key
direct:
  enabled: true
  profiles: [work]
billing:
  kind: subscription
  cycle: monthly
  allowance: expiring
limits:
  concurrency: 4
endpoints:
  openai-responses:
    baseUrl: https://api.openai.example/v1
models:
  gpt-5.4:
    tier: strong
    contextWindow: 200000
    capabilities:
      tools: true
      thinking: true
      promptCache: true
`)
	writeFile(t, filepath.Join(dir, "plans", "vercel.yaml"), `version: 1
id: vercel
provider: vercel
credential: vercel_key
billing:
  kind: subscription
  cycle: monthly
  allowance: expiring
limits:
  concurrency: 4
endpoints:
  anthropic:
    baseUrl: https://ai-gateway.vercel.sh
models:
  claude-opus-4-6:
    tier: frontier
    contextWindow: 200000
    capabilities:
      tools: true
      thinking: true
      promptCache: true
    pricing:
      inputPerMillion: 15.0
      outputPerMillion: 75.0
`)
	writeFile(t, filepath.Join(dir, "plans", "zcode.yaml"), `version: 1
id: zcode
provider: zcode
credential: zcode_key
billing:
  kind: subscription
  cycle: monthly
  allowance: expiring
limits:
  concurrency: 4
endpoints:
  anthropic:
    baseUrl: https://open.bigmodel.cn/api/anthropic
models:
  glm-4.7:
    tier: strong
    contextWindow: 200000
    capabilities:
      tools: true
      promptCache: true
`)
	writeFile(t, filepath.Join(dir, "plans", "capped.yaml"), `version: 1
id: capped
provider: anthropic
credential: capped_key
billing:
  kind: subscription
  cycle: monthly
  allowance: expiring
limits:
  concurrency: 4
  windows:
    - name: 5 hours
      duration: 5h
      maxTokens: 1000000
      resetSchedule: fixed
endpoints:
  anthropic:
    baseUrl: https://api.capped.example
models:
  claude-sonnet-4-6:
    tier: strong
    contextWindow: 200000
    capabilities:
      tools: true
      promptCache: true
`)
	writeFile(t, filepath.Join(dir, "plans", "deepseek.yaml"), `version: 1
id: deepseek
provider: deepseek
credential: deepseek_key
billing:
  kind: pay-as-you-go
  cycle: usage
  allowance: metered
limits:
  concurrency: 4
endpoints:
  openai-chat:
    baseUrl: https://api.deepseek.com/v1
models:
  deepseek-chat:
    tier: fast
    contextWindow: 128000
    capabilities:
      tools: true
    pricing:
      inputPerMillion: 1.0
      outputPerMillion: 2.0
`)
	writeFile(t, filepath.Join(dir, "plans", "free.yaml"), `version: 1
id: free
provider: anthropic
credential: free_key
limits:
  concurrency: 4
endpoints:
  anthropic:
    baseUrl: https://api.free.example
models:
  claude-sonnet-4-6:
    tier: strong
    contextWindow: 200000
    capabilities:
      tools: true
`)
	writeFile(t, filepath.Join(dir, "plans", "jev.yaml"), `version: 1
id: jev
provider: typesafe
credential: jev_key
limits:
  concurrency: 4
endpoints:
  typesafe-jev:
    baseUrl: https://api.jev.example
models:
  jev-1:
    tier: fast
    contextWindow: 32000
    capabilities:
      structuredOutput: true
`)
	writeFile(t, filepath.Join(dir, "routes", "advisor.yaml"), `version: 1
id: advisor
priority: 100
match:
  protocols: [anthropic]
  models: ["advisor", "claude-opus-*"]
policy:
  preset: strict-failover
targets:
  - plan: vercel
    model: claude-opus-4-6
    priority: 10
  - plan: zcode
    model: glm-4.7
    priority: 20
`)
	writeFile(t, filepath.Join(dir, "routes", "review-code.yaml"), `version: 1
id: review-code
priority: 90
match:
  protocols: [anthropic, openai-responses]
  models: ["review-*"]
policy:
  preset: balanced
targets:
  - plan: zcode
    model: glm-4.7
    priority: 10
`)
	writeFile(t, filepath.Join(dir, "routes", "worker.yaml"), `version: 1
id: worker
priority: 10
match:
  protocols: [anthropic]
  models: ["*"]
policy:
  preset: balanced
targets:
  - plan: zcode
    model: glm-4.7
    priority: 10
`)
	writeFile(t, filepath.Join(dir, "routes", "decision.yaml"), `version: 1
id: decision
priority: 80
family: decision
match:
  protocols: [typesafe-jev]
  models: ["decision"]
policy:
  preset: balanced
targets:
  - plan: jev
    model: jev-1
    priority: 10
`)
	return dir
}

func TestEventsFromUsageRouteReconstructionAndUnmatched(t *testing.T) {
	dir := makeMultiRouteGatewayDir(t)
	snap, _, err := LoadConfig(dir)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	base := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	entries := []ledger.UsageEntry{
		// 1. direct:<plan> without prefix, with restricted direct.profiles.
		{Timestamp: base, PlanID: "chatgpt-oauth", Model: "gpt-5.4", Protocol: protocol.ProtocolOpenAIResponses, RouteID: "direct:chatgpt-oauth", Status: 200, InputTokens: 1000, OutputTokens: 200},
		// 2. direct:<plan> already prefixed.
		{Timestamp: base.Add(time.Second), PlanID: "chatgpt-oauth", Model: "chatgpt-oauth/gpt-5.4", Protocol: protocol.ProtocolOpenAIResponses, RouteID: "direct:chatgpt-oauth", Status: 200, InputTokens: 1000, OutputTokens: 200},
		// 3. direct:<plan> with :background suffix.
		{Timestamp: base.Add(2 * time.Second), PlanID: "chatgpt-oauth", Model: "gpt-5.4:background", Protocol: protocol.ProtocolOpenAIResponses, RouteID: "direct:chatgpt-oauth", Status: 200, InputTokens: 1000, OutputTokens: 200},
		// 4. named route with upstream cross-protocol recorded.
		{Timestamp: base.Add(3 * time.Second), PlanID: "zcode", Model: "glm-4.7", Protocol: protocol.ProtocolOpenAIResponses, RouteID: "advisor", Status: 200, InputTokens: 1000, OutputTokens: 200},
		// 5. wildcard route review-*.
		{Timestamp: base.Add(4 * time.Second), PlanID: "zcode", Model: "glm-4.7", Protocol: protocol.ProtocolAnthropic, RouteID: "review-code", Status: 200, InputTokens: 1000, OutputTokens: 200},
		// 6. fallback worker route whose resolved model matches advisor's claude-opus-* pattern.
		{Timestamp: base.Add(5 * time.Second), PlanID: "vercel", Model: "claude-opus-4-6", Protocol: protocol.ProtocolAnthropic, RouteID: "worker", Status: 200, InputTokens: 1000, OutputTokens: 200},
		// 7. decision route recorded with emulated upstream protocol.
		{Timestamp: base.Add(6 * time.Second), PlanID: "jev", Model: "jev-1", Protocol: protocol.ProtocolGemini, RouteID: "decision", Status: 200, InputTokens: 500, OutputTokens: 50},
		// 8. historical unmatched 403 dirty row.
		{Timestamp: base.Add(7 * time.Second), PlanID: ledger.RouterPlanID, Model: "nonexistent-model", Protocol: protocol.ProtocolAnthropic, RouteID: "", Status: 403, ErrorKind: "permission_denied"},
		// 9. real upstream 403 row on a matched route (must NOT be flagged HistoricalUnmatched).
		{Timestamp: base.Add(8 * time.Second), PlanID: "zcode", Model: "glm-4.7", Protocol: protocol.ProtocolAnthropic, RouteID: "worker", Status: 403, ErrorKind: "auth_error"},
	}

	events := EventsFromUsage(entries, snap)
	if len(events) != len(entries) {
		t.Fatalf("len(events) = %d, want %d", len(events), len(entries))
	}
	if events[0].RequestedModel != "chatgpt-oauth/gpt-5.4" || events[0].Profile != "work" {
		t.Fatalf("event[0] = (model=%q profile=%q), want (chatgpt-oauth/gpt-5.4, work)", events[0].RequestedModel, events[0].Profile)
	}
	if events[1].RequestedModel != "chatgpt-oauth/gpt-5.4" {
		t.Fatalf("event[1] double-prefixed: %q", events[1].RequestedModel)
	}
	if events[2].RequestedModel != "chatgpt-oauth/gpt-5.4" || events[2].Urgency != router.UrgencyBackground {
		t.Fatalf("event[2] = (model=%q urgency=%q), want (chatgpt-oauth/gpt-5.4, background)", events[2].RequestedModel, events[2].Urgency)
	}
	if events[3].RequestedModel != "advisor" || events[3].Protocol != protocol.ProtocolAnthropic {
		t.Fatalf("event[3] = (model=%q proto=%q), want (advisor, anthropic)", events[3].RequestedModel, events[3].Protocol)
	}
	if events[4].RequestedModel != "review-code" {
		t.Fatalf("event[4] = %q, want review-code", events[4].RequestedModel)
	}
	if events[5].RequestedModel != "worker" {
		t.Fatalf("event[5] = %q, want worker (must not misroute to advisor)", events[5].RequestedModel)
	}
	if events[6].RequestedModel != "decision" || events[6].Family != config.FamilyDecision || events[6].TurnPhase != router.PhaseDecisionCall {
		t.Fatalf("event[6] = %+v, want decision/decision/decision_call", events[6])
	}
	if !events[7].HistoricalUnmatched {
		t.Fatalf("event[7] should be flagged HistoricalUnmatched")
	}
	if events[8].HistoricalUnmatched {
		t.Fatalf("event[8] upstream 403 must not be flagged HistoricalUnmatched")
	}

	card, err := Simulate(context.Background(), snap, dir, "unit-test", "1h", events, CalibrateSpeeds(entries, nil), nil, 1.0, nil)
	if err != nil {
		t.Fatalf("Simulate: %v", err)
	}
	if card.HistoricalUnmatched != 1 {
		t.Fatalf("HistoricalUnmatched = %d, want 1", card.HistoricalUnmatched)
	}
	if card.Simulated502s != 0 {
		t.Fatalf("Simulated502s = %d, want 0 (unmatched 403 must not become sim-502)", card.Simulated502s)
	}
	if card.TotalRequests != 8 || card.SucceededRequests != 8 {
		t.Fatalf("Total=%d Succeeded=%d, want 8/8", card.TotalRequests, card.SucceededRequests)
	}
	seenRoutes := map[string]int{}
	for _, r := range card.RouteAvailability {
		seenRoutes[r.RouteID] = r.Requests
	}
	for _, want := range []struct {
		route string
		count int
	}{
		{"direct:chatgpt-oauth", 3},
		{"advisor", 1},
		{"review-code", 1},
		{"worker", 2},
		{"decision", 1},
		{"historical-unmatched", 1},
	} {
		if seenRoutes[want.route] != want.count {
			t.Errorf("route %q count = %d, want %d (all=%v)", want.route, seenRoutes[want.route], want.count, seenRoutes)
		}
	}
	if seenRoutes["_unmatched"] != 0 {
		t.Errorf("unexpected _unmatched count: %d", seenRoutes["_unmatched"])
	}
	var buf bytes.Buffer
	FormatScorecard(&buf, card)
	if !strings.Contains(buf.String(), "1 historical-unmatched") {
		t.Fatalf("FormatScorecard missing historical-unmatched summary:\n%s", buf.String())
	}
}

func TestRemoteQuotaInjectionLiveAndProfile(t *testing.T) {
	dir := makeMultiRouteGatewayDir(t)
	usagePath := filepath.Join(dir, "usage.db")
	rw, err := ledger.Open(usagePath, 30*24*time.Hour)
	if err != nil {
		t.Fatalf("open usage.db: %v", err)
	}
	base := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	// 4 expensive advisor requests on vercel (~$0.60 each => ~$2.40 total) and zcode usage.
	for i := 0; i < 4; i++ {
		if err := rw.Record(ledger.UsageEntry{
			Timestamp:    base.Add(time.Duration(i*10) * time.Minute),
			PlanID:       "vercel",
			Model:        "claude-opus-4-6",
			Protocol:     protocol.ProtocolAnthropic,
			RouteID:      "advisor",
			SessionKey:   "adv-" + string(rune('a'+i)),
			Status:       200,
			InputTokens:  10_000,
			OutputTokens: 6_000, // 10k*$15/M + 6k*$75/M = $0.15 + $0.45 = $0.60
			TotalTokens:  16_000,
			TTFTMs:       500,
			GenMs:        2000,
			DurationMs:   2500,
		}); err != nil {
			t.Fatalf("Record vercel: %v", err)
		}
	}
	for i := 0; i < 2; i++ {
		if err := rw.Record(ledger.UsageEntry{
			Timestamp:    base.Add(time.Duration(i*30) * time.Minute),
			PlanID:       "zcode",
			Model:        "glm-4.7",
			Protocol:     protocol.ProtocolAnthropic,
			RouteID:      "worker",
			SessionKey:   "wrk-" + string(rune('a'+i)),
			Status:       200,
			InputTokens:  20_000,
			OutputTokens: 5_000,
			TotalTokens:  25_000,
			TTFTMs:       400,
			GenMs:        1500,
			DurationMs:   1900,
		}); err != nil {
			t.Fatalf("Record zcode: %v", err)
		}
	}
	if err := rw.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// 1. Without live snapshot or profile: only config-limited "capped" is bounded.
	unboundedCard, err := Run(context.Background(), Options{
		ConfigDir:   dir,
		Window:      7 * 24 * time.Hour,
		WindowLabel: "7d",
	})
	if err != nil {
		t.Fatalf("Run unbounded: %v", err)
	}
	boundsOf := func(card *Scorecard) map[string]PlanQuotaBound {
		m := make(map[string]PlanQuotaBound, len(card.PlanQuotaBounds))
		for _, pb := range card.PlanQuotaBounds {
			m[pb.Plan] = pb
		}
		return m
	}
	ub := boundsOf(unboundedCard)
	if !ub["capped"].Bounded || ub["capped"].Source != "config" {
		t.Fatalf("expected capped to be config-bounded, got %+v", ub["capped"])
	}
	if ub["vercel"].Bounded || ub["zcode"].Bounded || ub["deepseek"].Bounded || ub["free"].Bounded {
		t.Fatalf("expected remote/no-window plans to be unbounded without snapshot, got %+v", ub)
	}

	// 2. With live /v1/gateway/plans snapshot: vercel Token Pass ($1.50 cap forces failover to zcode),
	//    zcode inferred from 50% usage of 50k tokens => 100k cap, deepseek cash balance.
	reset5h := base.Add(4 * time.Hour)
	resetWeekly := base.Add(5 * 24 * time.Hour)
	resetTP := base.Add(20 * 24 * time.Hour)
	syncedAt := base.Add(2 * time.Hour)
	live := []api.GatewayPlanStatus{
		{
			ID: "vercel",
			RemoteQuota: &api.RemoteQuotaJSON{
				Balance:  "$0.00",
				SyncedAt: &syncedAt,
				Windows: []api.RemoteQuotaWindow{
					{Name: "Token Pass", Note: "$0.50 of $1.50 remaining", ResetAt: &resetTP},
				},
			},
		},
		{
			ID: "zcode",
			RemoteQuota: &api.RemoteQuotaJSON{
				SyncedAt: &syncedAt,
				Windows: []api.RemoteQuotaWindow{
					{Name: "5 hours", UsagePct: floatPtr(50), ResetAt: &reset5h},
					{Name: "Weekly", UsagePct: floatPtr(25), ResetAt: &resetWeekly},
				},
			},
		},
		{
			ID: "deepseek",
			RemoteQuota: &api.RemoteQuotaJSON{
				Balance:  "$10.00",
				SyncedAt: &syncedAt,
			},
		},
	}

	boundedCard, err := Run(context.Background(), Options{
		ConfigDir:   dir,
		Window:      7 * 24 * time.Hour,
		WindowLabel: "7d",
		LiveQuotas:  live,
	})
	if err != nil {
		t.Fatalf("Run bounded: %v", err)
	}
	bb := boundsOf(boundedCard)
	if !bb["vercel"].Bounded || bb["vercel"].Source != "remote-usd" || bb["vercel"].Windows[0].MaxUSD != 1.5 {
		t.Fatalf("vercel bound = %+v, want remote-usd $1.50", bb["vercel"])
	}
	if !bb["zcode"].Bounded || bb["zcode"].Source != "remote-inferred" {
		t.Fatalf("zcode bound = %+v, want remote-inferred", bb["zcode"])
	}
	if bb["zcode"].Windows[0].MaxTokens != 100_000 {
		t.Fatalf("zcode 5h inferred maxTokens = %d, want 100000", bb["zcode"].Windows[0].MaxTokens)
	}
	if !bb["deepseek"].Bounded || bb["deepseek"].Source != "remote-balance" || bb["deepseek"].Windows[0].MaxUSD != 10.0 {
		t.Fatalf("deepseek bound = %+v, want remote-balance $10.00", bb["deepseek"])
	}
	if bb["free"].Bounded {
		t.Fatalf("free should remain unbounded, got %+v", bb["free"])
	}
	// Verify vercel's $1.50 Token Pass actually capped advisor traffic and spilled over to zcode.
	var advVercel, advZcode int
	for _, c := range boundedCard.RoutePlanMatrix {
		if c.Route == "advisor" && c.Plan == "vercel" {
			advVercel = c.Requests
		}
		if c.Route == "advisor" && c.Plan == "zcode" {
			advZcode = c.Requests
		}
	}
	if advVercel == 0 || advZcode == 0 {
		t.Fatalf("expected vercel Token Pass ($1.50) to cap advisor and spill to zcode, got vercel=%d zcode=%d (matrix=%+v)",
			advVercel, advZcode, boundedCard.RoutePlanMatrix)
	}

	var buf bytes.Buffer
	FormatScorecard(&buf, boundedCard)
	out := buf.String()
	for _, want := range []string{"Quota Capacity Bounds (4 bounded | 3 unbounded)", "remote-usd", "remote-inferred", "remote-balance", "unbounded"} {
		if !strings.Contains(out, want) {
			t.Fatalf("FormatScorecard missing %q:\n%s", want, out)
		}
	}

	// 3. Explicit --quota-profile JSON (both QuotaProfile object and raw snapshot array).
	profPath := filepath.Join(dir, "quota-profile.json")
	prof := QuotaProfile{
		Plans: map[string]QuotaPlanProfile{
			"vercel": {
				Windows: []QuotaProfileWindow{
					{Name: "Token Pass", Duration: "720h", ResetSchedule: "monthly", MaxUSD: 0.50},
				},
			},
			"free": {
				BalanceUSD: 5.0,
			},
		},
	}
	rawProf, _ := json.Marshal(prof)
	writeFile(t, profPath, string(rawProf))
	profCard, err := Run(context.Background(), Options{
		ConfigDir:        dir,
		Window:           7 * 24 * time.Hour,
		WindowLabel:      "7d",
		QuotaProfilePath: profPath,
		LiveQuotas:       live,
	})
	if err != nil {
		t.Fatalf("Run profile: %v", err)
	}
	pb := boundsOf(profCard)
	if !pb["vercel"].Bounded || pb["vercel"].Source != "profile" || pb["vercel"].Windows[0].MaxUSD != 0.50 {
		t.Fatalf("expected profile override on vercel ($0.50), got %+v", pb["vercel"])
	}
	if !pb["free"].Bounded || pb["free"].Source != "profile" || pb["free"].Windows[0].MaxUSD != 5.0 {
		t.Fatalf("expected profile balance on free ($5.00), got %+v", pb["free"])
	}

	snapPath := filepath.Join(dir, "plans-snapshot.json")
	rawSnap, _ := json.Marshal(live)
	writeFile(t, snapPath, string(rawSnap))
	loadedSnap, err := LoadQuotaProfile(snapPath)
	if err != nil {
		t.Fatalf("LoadQuotaProfile snapshot array: %v", err)
	}
	if loadedSnap.Plans["vercel"].RemoteQuota == nil || loadedSnap.Plans["zcode"].RemoteQuota == nil {
		t.Fatalf("expected snapshot array conversion to keep vercel/zcode remoteQuota, got %+v", loadedSnap.Plans)
	}

	// 4. Live daemon {"plans": [...]} envelope shape.
	envPath := filepath.Join(dir, "plans-envelope.json")
	rawEnv, _ := json.Marshal(api.GatewayPlanListResponse{Plans: live})
	writeFile(t, envPath, string(rawEnv))
	loadedEnv, err := LoadQuotaProfile(envPath)
	if err != nil {
		t.Fatalf("LoadQuotaProfile envelope: %v", err)
	}
	if loadedEnv.Plans["vercel"].RemoteQuota == nil || loadedEnv.Plans["zcode"].RemoteQuota == nil {
		t.Fatalf("expected envelope conversion to keep vercel/zcode remoteQuota, got %+v", loadedEnv.Plans)
	}

	// DecodeGatewayPlanStatuses accepts empty envelope and rejects error objects without "plans".
	if empty, err := DecodeGatewayPlanStatuses([]byte(`{"plans":[]}`)); err != nil || len(empty) != 0 {
		t.Fatalf("empty envelope: got (%v, %v), want ([], nil)", empty, err)
	}
	if _, err := DecodeGatewayPlanStatuses([]byte(`{"error":"unauthorized"}`)); err == nil {
		t.Fatalf("expected error for object missing plans array")
	}
}

func TestInferRemoteWindowSpecOrdering(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name      string
		wantDur   time.Duration
		wantSched string
	}{
		{"5 hours", 5 * time.Hour, "fixed"},
		{"5h rolling", 5 * time.Hour, "fixed"},
		{"24 hours", 24 * time.Hour, "daily"},
		{"24h", 24 * time.Hour, "daily"},
		{"Daily", 24 * time.Hour, "daily"},
		{"1 day", 24 * time.Hour, "daily"},
		{"1 hour", time.Hour, "hourly"},
		{"Hourly", time.Hour, "hourly"},
		{"Weekly", 7 * 24 * time.Hour, "weekly"},
		{"7 days", 7 * 24 * time.Hour, "weekly"},
		{"7d", 7 * 24 * time.Hour, "weekly"},
		{"Monthly", 30 * 24 * time.Hour, "monthly"},
		{"30 days", 30 * 24 * time.Hour, "monthly"},
		{"Token Pass", 30 * 24 * time.Hour, "monthly"},
	}
	for _, tc := range cases {
		dur, sched := inferRemoteWindowSpec(api.RemoteQuotaWindow{Name: tc.name}, now)
		if dur != tc.wantDur || sched != tc.wantSched {
			t.Errorf("inferRemoteWindowSpec(%q) = (%v, %q), want (%v, %q)", tc.name, dur, sched, tc.wantDur, tc.wantSched)
		}
	}
}

func TestNestedWindowMonotonicityAndObservedPeak(t *testing.T) {
	dir := makeMultiRouteGatewayDir(t)
	snap, _, err := LoadConfig(dir)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	plan := snap.Plans["zcode"]
	end := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	start := end.Add(-7 * 24 * time.Hour)
	reset5h := end.Add(2 * time.Hour)
	resetDaily := end.Add(12 * time.Hour)
	resetWeekly := end.Add(3 * 24 * time.Hour)

	// Repro minimax-cn shape: 5h infers higher than Daily & Weekly,
	// and observed weekly peak is higher than both.
	// - In current 5h window: 71.25M tok at 80% => 89,062,500 tok
	// - In current 24h window: 48M tok at 80% => 60M tok
	// - Earlier in the week: 25M extra tokens (total weekly cur = 96.25M > Weekly's 90% => 75M)
	// Actually make observed peak > inferred by putting 30M in a previous day bucket inside the week
	// while using a higher usagePct on Weekly.
	rawUsage := []ledger.UsageEntry{
		{Timestamp: end.Add(-1 * time.Hour), PlanID: "zcode", Model: "glm-4.7", Protocol: protocol.ProtocolAnthropic, Status: 200, TotalTokens: 71_250_000, InputTokens: 71_250_000},
		{Timestamp: end.Add(-48 * time.Hour), PlanID: "zcode", Model: "glm-4.7", Protocol: protocol.ProtocolAnthropic, Status: 200, TotalTokens: 25_000_000, InputTokens: 25_000_000},
	}
	live := []api.GatewayPlanStatus{
		{
			ID: "zcode",
			RemoteQuota: &api.RemoteQuotaJSON{
				SyncedAt: &end,
				Windows: []api.RemoteQuotaWindow{
					{Name: "5 hours", UsagePct: floatPtr(80), ResetAt: &reset5h},
					{Name: "24 hours", UsagePct: floatPtr(95), ResetAt: &resetDaily},
					{Name: "Weekly", UsagePct: floatPtr(99), ResetAt: &resetWeekly},
				},
			},
		},
	}
	inj, _, _ := BuildQuotaWindows(snap, rawUsage, nil, live, start, end)
	ws := inj["zcode"]
	if len(ws) != 3 {
		t.Fatalf("expected 3 windows for zcode, got %+v", ws)
	}
	byName := map[string]InitialWindowState{}
	for _, w := range ws {
		byName[w.Name] = w
	}
	if byName["24 hours"].Duration != 24*time.Hour || byName["24 hours"].ResetSchedule != "daily" {
		t.Fatalf("24 hours misclassified: %+v", byName["24 hours"])
	}
	if byName["24 hours"].MaxTokens < byName["5 hours"].MaxTokens {
		t.Fatalf("expected Daily (%d) >= 5h (%d)", byName["24 hours"].MaxTokens, byName["5 hours"].MaxTokens)
	}
	if byName["Weekly"].MaxTokens < byName["24 hours"].MaxTokens || byName["Weekly"].MaxTokens < 96_250_000 {
		t.Fatalf("expected Weekly (%d) >= max(24h=%d, observedWeeklyPeak=96250000)", byName["Weekly"].MaxTokens, byName["24 hours"].MaxTokens)
	}
	_ = plan

	// Direct enforceWindowMonotonicity checks:
	// - Weekly < 5h gets raised to 5h
	// - Monthly < observedPeak gets raised to observedPeak
	// - explicit "profile" windows are left untouched
	direct := []InitialWindowState{
		{Name: "5 hours", Source: "remote-inferred", Duration: 5 * time.Hour, ResetSchedule: "fixed", MaxTokens: 89_067_450},
		{Name: "Weekly", Source: "remote-inferred", Duration: 7 * 24 * time.Hour, ResetSchedule: "weekly", MaxTokens: 75_131_909},
		{Name: "Monthly", Source: "remote-inferred", Duration: 30 * 24 * time.Hour, ResetSchedule: "monthly", MaxTokens: 80_000_000},
	}
	enforceWindowMonotonicity(direct, map[int]int64{2: 120_000_000})
	if direct[1].MaxTokens != 89_067_450 {
		t.Fatalf("Weekly = %d, want 89067450", direct[1].MaxTokens)
	}
	if direct[2].MaxTokens != 120_000_000 {
		t.Fatalf("Monthly = %d, want 120000000", direct[2].MaxTokens)
	}
	prof := []InitialWindowState{
		{Name: "5 hours", Source: "profile", Duration: 5 * time.Hour, ResetSchedule: "fixed", MaxTokens: 1000},
		{Name: "Weekly", Source: "profile", Duration: 7 * 24 * time.Hour, ResetSchedule: "weekly", MaxTokens: 500},
	}
	enforceWindowMonotonicity(prof, map[int]int64{1: 5000})
	if prof[1].MaxTokens != 500 {
		t.Fatalf("explicit profile cap should not be altered, got %d", prof[1].MaxTokens)
	}
}

func TestSimLedgerMatchesSQLiteSemantics(t *testing.T) {
	dir := makeMultiRouteGatewayDir(t)
	snap, _, err := LoadConfig(dir)
	if err != nil {
		t.Fatal(err)
	}
	// Give zcode a MaxUSD window so per-model tracking is exercised.
	snap.Plans["zcode"].Limits.Windows = append(snap.Plans["zcode"].Limits.Windows, config.WindowSpec{
		Name: "daily-usd", Duration: "24h", MaxUSD: 100, ResetSchedule: "daily",
	})
	sl := newSimLedger(snap)
	base := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	entries := []ledger.UsageEntry{
		{Timestamp: base.Add(2 * time.Minute), PlanID: "zcode", Model: "glm-4.7", Protocol: protocol.ProtocolAnthropic, InputTokens: 100, OutputTokens: 50, ReasoningTokens: 20},
		// Out-of-order insert.
		{Timestamp: base, PlanID: "zcode", Model: "glm-4.7", Protocol: protocol.ProtocolAnthropic, InputTokens: 200, OutputTokens: 100},
		// Failed zero-token request still counts toward request total & GROUP BY model.
		{Timestamp: base.Add(3 * time.Minute), PlanID: "zcode", Model: "other-model", Protocol: protocol.ProtocolOpenAIResponses, Status: 502},
		// OpenAI reasoning tokens are not double-counted.
		{Timestamp: base.Add(4 * time.Minute), PlanID: "zcode", Model: "gpt-5", Protocol: protocol.ProtocolOpenAIResponses, InputTokens: 300, OutputTokens: 80, ReasoningTokens: 40},
	}
	for _, e := range entries {
		_ = sl.Record(e)
	}
	reqs, toks, err := sl.WindowTotals("zcode", base.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	// Entries >= base+1m: (100+50+20=170) + (0) + (300+80=380) = 550, 3 reqs.
	if reqs != 3 || toks != 550 {
		t.Fatalf("WindowTotals = (%d, %d), want (3, 550)", reqs, toks)
	}
	byModel, err := sl.WindowTokenUsageByModel("zcode", base.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if len(byModel) != 3 || byModel["glm-4.7"].InputTokens != 100 || byModel["gpt-5"].OutputTokens != 80 {
		t.Fatalf("WindowTokenUsageByModel = %+v", byModel)
	}
}

func TestReplayPerformance50kMultiBoundedPlans(t *testing.T) {
	const n = 50000
	dir := t.TempDir()
	const nPlans = 7
	for i := 0; i < nPlans; i++ {
		id := fmt.Sprintf("plan-%d", i)
		extraWin := ""
		if i == 0 {
			extraWin = `
  windows:
    - name: 5 hours
      duration: 5h
      maxTokens: 1000000000
      resetSchedule: fixed
    - name: Weekly
      duration: 168h
      maxTokens: 1000000000
      resetSchedule: weekly`
		}
		writeFile(t, filepath.Join(dir, "plans", id+".yaml"), fmt.Sprintf(`version: 1
id: %s
provider: anthropic
credential: key_%d
billing:
  kind: subscription
  cycle: monthly
  allowance: expiring
limits:
  concurrency: 8%s
endpoints:
  anthropic:
    baseUrl: https://%s.example
models:
  claude-sonnet-4-6:
    tier: strong
    contextWindow: 200000
    capabilities:
      tools: true
      promptCache: true
`, id, i, extraWin, id))
	}
	var targets strings.Builder
	for i := 0; i < nPlans; i++ {
		fmt.Fprintf(&targets, "  - plan: plan-%d\n    model: claude-sonnet-4-6\n    priority: %d\n", i, (i+1)*10)
	}
	writeFile(t, filepath.Join(dir, "routes", "default.yaml"), "version: 1\nid: default\npriority: 10\nmatch:\n  protocols: [anthropic]\n  models: [\"*\"]\npolicy:\n  preset: balanced\ntargets:\n"+targets.String())
	snap, _, err := LoadConfig(dir)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}

	start := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	events := make([]Event, n)
	step := (7 * 24 * time.Hour) / time.Duration(n)
	for i := 0; i < n; i++ {
		events[i] = Event{
			ID:                   i + 1,
			Timestamp:            start.Add(time.Duration(i) * step),
			Protocol:             protocol.ProtocolAnthropic,
			RequestedModel:       "claude-sonnet-4-6",
			Urgency:              router.UrgencyForeground,
			SessionKey:           fmt.Sprintf("s-%d", i%50),
			EstimatedInputTokens: 2000,
			InputTokens:          2000,
			OutputTokens:         500,
		}
	}
	inj := make(map[string][]InitialWindowState, nPlans-1)
	for i := 1; i < nPlans; i++ {
		id := fmt.Sprintf("plan-%d", i)
		inj[id] = []InitialWindowState{
			{Name: "5 hours", Source: "remote-inferred", Duration: 5 * time.Hour, ResetSchedule: "fixed", MaxTokens: 1_000_000_000, ResetAt: start.Add(5 * time.Hour), Expiring: true},
			{Name: "24 hours", Source: "remote-inferred", Duration: 24 * time.Hour, ResetSchedule: "daily", MaxTokens: 2_000_000_000, ResetAt: start.Add(24 * time.Hour), Expiring: true},
			{Name: "Weekly", Source: "remote-inferred", Duration: 7 * 24 * time.Hour, ResetSchedule: "weekly", MaxTokens: 10_000_000_000, ResetAt: start.Add(7 * 24 * time.Hour), Expiring: true},
		}
	}

	t0 := time.Now()
	card, err := simulateWithBounds(context.Background(), snap, dir, "perf", "7d", events, CalibrateSpeeds(nil, nil), nil, inj, nil, 1.0, nil)
	if err != nil {
		t.Fatalf("simulateWithBounds: %v", err)
	}
	elapsed := time.Since(t0)
	t.Logf("50k events x 7 bounded plans completed in %v", elapsed)
	if card.SucceededRequests != n {
		t.Fatalf("SucceededRequests = %d, want %d", card.SucceededRequests, n)
	}
	// Guard against regression back to O(N^2) SQLite scans (was >34s-219s).
	if elapsed > 15*time.Second {
		t.Fatalf("50k-event replay took %v (expected well under 15s)", elapsed)
	}
}

func floatPtr(v float64) *float64 { return &v }
