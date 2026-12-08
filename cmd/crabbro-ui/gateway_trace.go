package main

import (
	"fmt"
	"regexp"
	"strings"
	"unicode"

	"github.com/egoist/mygo/ui"
	"github.com/lidessen/crabbro/pkg/api"
)

const gwUnclassifiedReason = "unclassified failure (details omitted)"

var (
	// gwClassifiedReasons mirrors the closed set of fixed summaries emitted
	// by internal/gateway/executor/classify.go. The UI keeps its own copy as
	// the last line of defense, so anything else becomes a fixed marker.
	gwClassifiedReasons = map[string]struct{}{
		"rate limited (429)":                       {},
		"quota exhausted":                          {},
		"quota exhausted (429)":                    {},
		"payment or quota required (402)":          {},
		"upstream auth error (401)":                {},
		"upstream permission denied (403)":         {},
		"model or endpoint not found":              {},
		"model or endpoint not found (404)":        {},
		"model capability or endpoint unavailable": {},
		"context length exceeded":                  {},
		"upstream timeout":                         {},
		"transport error":                          {},
		"mid-stream drop":                          {},
		"upstream SSE error":                       {},
		"upstream SSE error (rate_limit)":          {},
		"upstream SSE error (quota_exhausted)":     {},
		"upstream SSE error (auth_error)":          {},
		"429 rate limited":                         {},
		"insufficient balance":                     {},
	}
	gwClassifiedReasonPatterns = []*regexp.Regexp{
		regexp.MustCompile(`^upstream invalid request \(\d{3}\)$`),
		regexp.MustCompile(`^upstream rejected request \(\d{3}\)$`),
		regexp.MustCompile(`^upstream server error \(\d{3}\)$`),
	}
)

// gwSafeReason is the UI's last line of defense for LastError text: even if a
// caller hands the card an unsanitized snapshot, only the gateway classifier's
// fixed summaries reach rendered text. Whitespace and control characters are
// normalized first; an empty result stays empty. Any other non-empty input,
// including bodies, credentials, URLs, prompts, and emails, becomes a fixed
// unclassified marker and is never echoed.
func gwSafeReason(reason string) string {
	reason = strings.Join(strings.Fields(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			return ' '
		}
		return r
	}, reason)), " ")
	if reason == "" {
		return ""
	}
	if _, ok := gwClassifiedReasons[reason]; ok {
		return reason
	}
	for _, pattern := range gwClassifiedReasonPatterns {
		if pattern.MatchString(reason) {
			return reason
		}
	}
	return gwUnclassifiedReason
}

func (a *app) gatewayTraceSection(c *ui.Context, p *palette, gt *api.GatewayTrace) {
	if gt == nil {
		emptyState(c, p, iconServer, "Not a gateway exchange", "This exchange passed through the forward HTTP proxy.", "")
		return
	}
	caption(c, p, "Routing Outcome")
	protoLine := gt.IngressProtocol + " -> " + gt.UpstreamProtocol
	if gt.Translated {
		protoLine += " (translated)"
	} else {
		protoLine += " (passthrough)"
	}
	a.fact(c, p, "Route / Family", gt.RouteID+" ("+gt.Family+")")
	a.fact(c, p, "Chosen Target", gt.ChosenPlan+" / "+gt.ChosenModel)
	a.fact(c, p, "Protocols", protoLine)
	if gt.Profile != "" {
		a.fact(c, p, "Profile", gt.Profile)
	}
	if gt.TurnPhase != "" {
		a.fact(c, p, "Turn Phase", fmt.Sprintf("%s · gravity=%.2f · session=%s", gt.TurnPhase, gt.CacheGravity, gt.SessionKey))
	}
	if gt.DecisionMode != "" {
		cal := false
		if gt.Calibrated != nil {
			cal = *gt.Calibrated
		}
		a.fact(c, p, "Decision Mode", fmt.Sprintf("%s (calibrated=%t)", gt.DecisionMode, cal))
	}
	if gt.Usage != nil {
		u := gt.Usage
		a.fact(c, p, "Tokens", fmt.Sprintf("in=%d out=%d cacheRead=%d cacheWrite=%d reasoning=%d (total=%d)",
			u.InputTokens, u.OutputTokens, u.CacheReadTokens, u.CacheWriteTokens, u.ReasoningTokens, u.Total()))
	}

	if len(gt.Attempts) > 0 {
		hairline(c, p)
		caption(c, p, "Upstream Attempts")
		for i, att := range gt.Attempts {
			msg := fmt.Sprintf("#%d %s/%s (%s) status=%d ttft=%dms dur=%dms",
				i+1, att.Plan, att.Model, att.Protocol, att.Status, att.TTFTMs, att.LatencyMs)
			if att.ErrorKind != "" {
				msg += " err=" + att.ErrorKind
			}
			if att.CooldownApplied != "" {
				msg += " cooldown=" + att.CooldownApplied
			}
			col := p.text
			if att.ErrorKind != "" {
				col = p.removed
			}
			ui.Text(c.Key(fmt.Sprintf("gw-att:%d", i)), msg).FontSize(12).Font(mono()).TextColor(col).FillWidth()
		}
	}

	if gt.RouteDecision != nil && len(gt.RouteDecision.Candidates) > 0 {
		hairline(c, p)
		caption(c, p, "Router Candidate Scores")
		for i, cand := range gt.RouteDecision.Candidates {
			line := fmt.Sprintf("%s/%s (%s) total=%.3f Q=%.2f C=%.2f U=%.2f P=%.2f H=%.2f",
				cand.Plan, cand.Model, cand.Protocol, cand.Scores.Total,
				cand.Scores.Quality, cand.Scores.Cache, cand.Scores.Quota, cand.Scores.Protocol, cand.Scores.Health)
			col := p.text
			if !cand.Eligible {
				col = p.muted
				line = fmt.Sprintf("%s/%s rejected: %s", cand.Plan, cand.Model, cand.RejectReason)
			}
			ui.Text(c.Key(fmt.Sprintf("gw-cand:%d", i)), line).FontSize(11.5).Font(mono()).TextColor(col).FillWidth()
		}
	}
}

func gwTokensPerSec(rate float64) string {
	if rate <= 0 {
		return "—"
	}
	return fmt.Sprintf("%.1f", rate)
}
