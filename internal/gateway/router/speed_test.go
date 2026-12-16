package router

import (
	"context"
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/shared"
)

func TestModelHealthIsolationAndDecay(t *testing.T) {
	h := NewHealthStore()
	now := time.Unix(1000, 0)
	h.RecordAttempt("p", "slow", AttemptMetrics{LatencyMs: 8000, TTFTMs: 5000, GenMs: 4000, OutputTokens: 32}, now)
	h.RecordAttempt("p", "fast", AttemptMetrics{TTFTMs: 100, GenMs: 500, OutputTokens: 64}, now)
	h.RecordAttempt("p", "slow", AttemptMetrics{Failed: true}, now)
	for _, a := range []AttemptMetrics{{GenMs: 1, OutputTokens: 31}, {GenMs: 0, OutputTokens: 100}} {
		h.RecordAttempt("p", "fast", a, now)
	}
	slow, fast := h.ModelSnapshot("p", "slow", now), h.ModelSnapshot("p", "fast", now)
	if slow.OutputTokPerSecEWMA != 8 || slow.TTFTEWMA != 5000 || slow.ErrorEWMA != 0.2 || fast.OutputTokPerSecEWMA != 128 || fast.TTFTEWMA != 100 || fast.ErrorEWMA != 0 {
		t.Fatalf("slow %+v fast %+v", slow, fast)
	}
	if plan := h.Snapshot("p", now); plan.ErrorEWMA == 0 || plan.LatencyEWMAMs != 8000 {
		t.Fatal(plan)
	}
	if got := h.ModelSnapshot("other", "slow", now); got != (ModelHealthSnapshot{}) {
		t.Fatal(got)
	}
	halfway := h.ModelSnapshot("p", "slow", now.Add(30*time.Minute))
	if halfway.OutputTokPerSecEWMA != 24 || halfway.TTFTEWMA != 3000 || halfway.speedConfidence != 0.5 || halfway.ttftConfidence != 0.5 {
		t.Fatal(halfway)
	}
	if got := h.ModelSnapshot("p", "slow", now.Add(5*time.Minute)); got.ErrorEWMA != 0.1 {
		t.Fatal(got)
	}
	for _, idle := range []time.Duration{10 * time.Minute, 15 * time.Minute} {
		got := h.ModelSnapshot("p", "slow", now.Add(idle))
		if got.speedConfidence < 0.7 || got.ttftConfidence < 0.7 {
			t.Fatalf("after %v: %+v", idle, got)
		}
	}
	if got := h.ModelSnapshot("p", "slow", now); got != slow {
		t.Fatal("preview mutated history")
	}
	h.RecordAttempt("p", "slow", AttemptMetrics{TTFTMs: 100, OutputTokens: 100, GenMs: 1000}, now.Add(time.Hour))
	// One hour spans two speed half-lives and twelve error half-lives.
	got := h.ModelSnapshot("p", "slow", now.Add(time.Hour))
	if math.Abs(got.OutputTokPerSecEWMA-81.6) > 1e-8 || got.TTFTEWMA != 1080 ||
		math.Abs(got.ErrorEWMA-0.2*0.8/4096) > 1e-10 {
		t.Fatal(got)
	}
	h.RecordAttempt("p", "fast", AttemptMetrics{TTFTMs: 200, GenMs: 1000, OutputTokens: 64}, now)
	if got := h.ModelSnapshot("p", "fast", now); math.Abs(got.OutputTokPerSecEWMA-115.2) > 1e-8 || got.TTFTEWMA != 120 {
		t.Fatal(got)
	}
	h.ResetCooldown("p")
	if got := h.ModelSnapshot("p", "fast", now); got != (ModelHealthSnapshot{}) {
		t.Fatal(got)
	}
}

func TestUrgencyRanksEligiblePeers(t *testing.T) {
	for _, metric := range []string{"throughput", "ttft"} {
		t.Run(metric, func(t *testing.T) {
			r, snap, _, _ := setupRouterFixture(t)
			now := time.Unix(1000, 0)
			r.Now = func() time.Time { return now }
			rt := snap.Routes[0]
			rt.ID = "worker"
			rt.Match.Models = []string{"worker"}
			advisor := *rt
			advisor.ID = "advisor"
			advisor.Match.Models = []string{"advisor"}
			p := snap.Plans["kimi-coding"]
			p.Models["fast"] = p.Models["kimi-k2.5"]
			p.Models["slow"] = p.Models["kimi-k2.5"]
			rt.Targets = []config.Target{{Plan: p.ID, Model: "slow"}, {Plan: p.ID, Model: "fast", Priority: 10}}
			advisor.Targets = rt.Targets
			snap.Routes = append(snap.Routes, &advisor)
			slow, fast := AttemptMetrics{GenMs: 10000, OutputTokens: 100}, AttemptMetrics{GenMs: 1000, OutputTokens: 100}
			if metric == "ttft" {
				slow, fast = AttemptMetrics{TTFTMs: 6000}, AttemptMetrics{TTFTMs: 200}
			}
			r.Health.RecordAttempt(p.ID, "slow", slow, now)
			r.Health.RecordAttempt(p.ID, "fast", fast, now)
			check := func(model, urgency, want string) *Selection {
				t.Helper()
				sig := ExtractSignals("", config.ProtocolAnthropic, config.FamilyGenerative, model, "", nil)
				sel, err := r.Select(context.Background(), snap, sig)
				if err != nil {
					t.Fatal(err)
				}
				if sel.Route.ID != strings.TrimSuffix(model, ":background") || sel.Decision.Urgency != urgency || sel.Candidates[0].Target.Model != want || len(sel.Decision.Speed) != len(sel.Candidates) {
					t.Fatalf("%s %+v", model, sel.Decision)
				}
				return sel
			}
			fg := check("worker", UrgencyForeground, "fast")
			raw, err := json.Marshal(fg.Decision)
			if err != nil {
				t.Fatal(err)
			}
			for _, field := range []string{`"urgency":"foreground"`, `"tokPerSec":`, `"ttftMs":`, `"routeId":"worker"`} {
				if !strings.Contains(string(raw), field) {
					t.Errorf("missing %s in %s", field, raw)
				}
			}
			if d := fg.Decision.Speed[1]; d.Model != "slow" || d.Adjustment >= -0.5 || (metric == "throughput" && d.TokPerSec != 10) || (metric == "ttft" && d.TTFTMs != 6000) {
				t.Fatal(d)
			}
			rt.Targets[0].Priority, rt.Targets[1].Priority = 10, 0
			for _, name := range []string{"worker:background", "advisor:background"} {
				bg := check(name, UrgencyBackground, "slow")
				if d := bg.Decision.Speed[0]; d.Adjustment <= 0 || d.Adjustment > 0.25 {
					t.Fatal(d)
				}
			}
			preview := r.Preview(context.Background(), snap, shared.GatewayPreviewRequest{Model: "worker:background"})
			if !preview.Matched || preview.Decision.Candidates[0].Model != "slow" {
				t.Fatal(preview)
			}
			rt.Policy.Preset = config.PresetStrictFailover
			check("worker:background", UrgencyBackground, "fast")
			rt.Policy.Preset = config.PresetBalanced
			now = now.Add(12 * speedHalfLife)
			r.Health.RecordAttempt(p.ID, "fast", fast, now)
			rt.Targets[0].Priority, rt.Targets[1].Priority = 0, 10
			// After twelve half-lives the stale lane should be near neutral.
			fresh := check("worker", UrgencyForeground, "fast")
			neutralETA := navNeutralTTFTSec + float64(navEstOutputTokens)/float64(neutralTokPerSec)
			if n := fresh.Decision.Candidates[1].Nav; n == nil || math.Abs(n.BaseETASec-neutralETA) > 0.05 {
				t.Fatalf("stale lane must decay to the neutral ETA %.2fs, got %+v", neutralETA, n)
			}
			r.Health.RecordAttempt(p.ID, "slow", slow, now)
			r.Health.EnterModelCooldown(p.ID, "fast", "", time.Minute, now)
			if got := check("worker", UrgencyForeground, "slow"); got.Decision.Speed[0].Adjustment != 0 {
				t.Fatal("rejected peer influenced scoring")
			}
		})
	}
}
