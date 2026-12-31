package sim

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/gateway/ledger"
)

// Default tier-based speed assumptions used when neither (plan, model) nor
// model-level historical observations exist in usage.db.
const (
	defaultFastTokPerSec     = 90.0
	defaultFastTTFTMs        = 450.0
	defaultStrongTokPerSec   = 45.0
	defaultStrongTTFTMs      = 900.0
	defaultFrontierTokPerSec = 30.0
	defaultFrontierTTFTMs    = 1400.0
)

type channelAccum struct {
	genTokens int64
	genMs     int64
	ttftSum   float64
	ttftCount int
	samples   int
}

// Calibrator holds per-(plan, model) and per-model speed profiles derived from
// usage.db using the production ledger.GenSpeedTokens / SpeedEligible bounds.
type Calibrator struct {
	byChannel map[ChannelKey]SpeedProfile
	byModel   map[string]SpeedProfile
	overrides []SpeedOverride
}

// CalibrateSpeeds builds a Calibrator from historical gateway_usage attempts.
func CalibrateSpeeds(entries []ledger.UsageEntry, overrides []SpeedOverride) *Calibrator {
	chanAcc := make(map[ChannelKey]*channelAccum)
	modelAcc := make(map[string]*channelAccum)

	for _, e := range entries {
		if e.PlanID == ledger.RouterPlanID || e.PlanID == "" || e.Model == "" {
			continue
		}
		if e.Status < 200 || e.Status >= 300 || e.ErrorKind != "" {
			continue
		}
		ck := ChannelKey{Plan: e.PlanID, Model: e.Model}
		ca := chanAcc[ck]
		if ca == nil {
			ca = &channelAccum{}
			chanAcc[ck] = ca
		}
		ma := modelAcc[e.Model]
		if ma == nil {
			ma = &channelAccum{}
			modelAcc[e.Model] = ma
		}
		if e.TTFTMs > 0 {
			ca.ttftSum += float64(e.TTFTMs)
			ca.ttftCount++
			ma.ttftSum += float64(e.TTFTMs)
			ma.ttftCount++
		}
		genToks := ledger.GenSpeedTokens(e.Protocol, e.OutputTokens, e.ReasoningTokens, e.ReasoningStreamed)
		if ledger.SpeedEligible(genToks, e.GenMs) {
			ca.genTokens += genToks
			ca.genMs += e.GenMs
			ca.samples++
			ma.genTokens += genToks
			ma.genMs += e.GenMs
			ma.samples++
		}
	}

	byChannel := make(map[ChannelKey]SpeedProfile, len(chanAcc))
	for k, a := range chanAcc {
		if a.genMs <= 0 && a.ttftCount == 0 {
			continue
		}
		p := SpeedProfile{
			SampleCount: a.samples,
			GenTokens:   a.genTokens,
			GenMs:       a.genMs,
			Source:      "calibrated",
		}
		if a.genMs > 0 {
			p.TokPerSec = float64(a.genTokens) * 1000.0 / float64(a.genMs)
		}
		if a.ttftCount > 0 {
			p.TTFTMs = a.ttftSum / float64(a.ttftCount)
		}
		byChannel[k] = p
	}

	byModel := make(map[string]SpeedProfile, len(modelAcc))
	for m, a := range modelAcc {
		if a.genMs <= 0 && a.ttftCount == 0 {
			continue
		}
		p := SpeedProfile{
			SampleCount: a.samples,
			GenTokens:   a.genTokens,
			GenMs:       a.genMs,
			Source:      "model-calibrated",
		}
		if a.genMs > 0 {
			p.TokPerSec = float64(a.genTokens) * 1000.0 / float64(a.genMs)
		}
		if a.ttftCount > 0 {
			p.TTFTMs = a.ttftSum / float64(a.ttftCount)
		}
		byModel[m] = p
	}

	return &Calibrator{
		byChannel: byChannel,
		byModel:   byModel,
		overrides: append([]SpeedOverride(nil), overrides...),
	}
}

// Resolve returns the effective SpeedProfile for (planID, model) with explicit
// overrides applied on top of calibrated or tier-default baselines.
func (c *Calibrator) Resolve(planID, model string, ms *config.ModelSpec) SpeedProfile {
	defTok, defTTFT := tierDefaultSpeed(ms.EffectiveTier())
	p := SpeedProfile{
		TokPerSec: defTok,
		TTFTMs:    defTTFT,
		Source:    "default",
	}
	if c != nil {
		if mp, ok := c.byModel[model]; ok {
			if mp.TokPerSec > 0 {
				p.TokPerSec = mp.TokPerSec
			}
			if mp.TTFTMs > 0 {
				p.TTFTMs = mp.TTFTMs
			}
			p.SampleCount = mp.SampleCount
			p.GenTokens = mp.GenTokens
			p.GenMs = mp.GenMs
			p.Source = mp.Source
		}
		if cp, ok := c.byChannel[ChannelKey{Plan: planID, Model: model}]; ok {
			if cp.TokPerSec > 0 {
				p.TokPerSec = cp.TokPerSec
			}
			if cp.TTFTMs > 0 {
				p.TTFTMs = cp.TTFTMs
			}
			p.SampleCount = cp.SampleCount
			p.GenTokens = cp.GenTokens
			p.GenMs = cp.GenMs
			p.Source = cp.Source
		}
		for _, ov := range c.overrides {
			if !overrideMatches(ov, planID, model) {
				continue
			}
			if ov.TokPerSec > 0 {
				p.TokPerSec = ov.TokPerSec
				p.Source = "override"
			}
			if ov.TTFTMs > 0 {
				p.TTFTMs = ov.TTFTMs
				p.Source = "override"
			}
			if ov.Multiplier > 0 {
				p.TokPerSec *= ov.Multiplier
				p.TTFTMs /= ov.Multiplier
				p.Source = "override"
			}
		}
	}
	if p.TokPerSec < 1 {
		p.TokPerSec = 1
	}
	if p.TTFTMs < 1 {
		p.TTFTMs = 1
	}
	return p
}

// Entries returns sorted profiles across all channels declared in snap.
func (c *Calibrator) Entries(snap *config.Snapshot) []SpeedProfileEntry {
	if snap == nil {
		return nil
	}
	var out []SpeedProfileEntry
	for planID, plan := range snap.Plans {
		if plan == nil {
			continue
		}
		for model, ms := range plan.Models {
			p := c.Resolve(planID, model, ms)
			out = append(out, SpeedProfileEntry{
				Plan:        planID,
				Model:       model,
				TokPerSec:   round2(p.TokPerSec),
				TTFTMs:      round2(p.TTFTMs),
				SampleCount: p.SampleCount,
				Source:      p.Source,
			})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Plan != out[j].Plan {
			return out[i].Plan < out[j].Plan
		}
		return out[i].Model < out[j].Model
	})
	return out
}

func tierDefaultSpeed(tier string) (tokPerSec, ttftMs float64) {
	switch tier {
	case config.TierFast:
		return defaultFastTokPerSec, defaultFastTTFTMs
	case config.TierFrontier:
		return defaultFrontierTokPerSec, defaultFrontierTTFTMs
	default:
		return defaultStrongTokPerSec, defaultStrongTTFTMs
	}
}

func overrideMatches(ov SpeedOverride, planID, model string) bool {
	if ov.Plan != "" && ov.Plan != "*" && ov.Plan != planID {
		return false
	}
	if ov.Model != "" && ov.Model != "*" && ov.Model != model {
		return false
	}
	return true
}

// ParseSpeedOverride parses "plan/model=tok_s[,ttft_ms]" or "*=tok_s[,ttft_ms]".
func ParseSpeedOverride(raw string) (SpeedOverride, error) {
	target, rhs, ok := strings.Cut(strings.TrimSpace(raw), "=")
	if !ok || strings.TrimSpace(target) == "" || strings.TrimSpace(rhs) == "" {
		return SpeedOverride{}, fmt.Errorf("invalid speed override %q: expected plan/model=tok_s[,ttft_ms]", raw)
	}
	var ov SpeedOverride
	target = strings.TrimSpace(target)
	if target == "*" {
		ov.Plan, ov.Model = "*", "*"
	} else if p, m, hasSlash := strings.Cut(target, "/"); hasSlash {
		ov.Plan = strings.TrimSpace(p)
		ov.Model = strings.TrimSpace(m)
	} else {
		ov.Model = target
	}
	parts := strings.Split(strings.TrimSpace(rhs), ",")
	if len(parts) < 1 || len(parts) > 2 {
		return SpeedOverride{}, fmt.Errorf("invalid speed override %q: expected tok_s[,ttft_ms]", raw)
	}
	tok, err := strconv.ParseFloat(strings.TrimSpace(parts[0]), 64)
	if err != nil || tok <= 0 {
		return SpeedOverride{}, fmt.Errorf("invalid tok/s in speed override %q", raw)
	}
	ov.TokPerSec = tok
	if len(parts) == 2 && strings.TrimSpace(parts[1]) != "" {
		ttft, err := strconv.ParseFloat(strings.TrimSpace(parts[1]), 64)
		if err != nil || ttft <= 0 {
			return SpeedOverride{}, fmt.Errorf("invalid ttft_ms in speed override %q", raw)
		}
		ov.TTFTMs = ttft
	}
	return ov, nil
}
