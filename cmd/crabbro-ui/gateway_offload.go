package main

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/lidessen/crabbro/internal/claudecfg"
	"github.com/lidessen/crabbro/internal/gatewayview"
	"github.com/lidessen/crabbro/internal/mitm"
	"github.com/lidessen/crabbro/pkg/api"
)

func (st *store) applyOffloadInputs(rules []api.Rule, offloads []gatewayview.OffloadRule, rulesErr error, requests []api.RequestSummary, traceErr error) {
	st.rulesFetch = gwNext(st.rulesFetch, rulesErr == nil)
	if rulesErr == nil {
		st.rules = rules
		st.offloadRules = offloads
	}
	st.traceReqsFetch = gwNext(st.traceReqsFetch, traceErr == nil)
	if traceErr == nil {
		st.traceReqs = requests
	}
}

type gatewayOffloadHit struct {
	at      time.Time
	status  int
	outcome api.OffloadOutcome
}

func latestOffloadHits(requests []api.RequestSummary) map[api.RuleID]gatewayOffloadHit {
	hits := make(map[api.RuleID]gatewayOffloadHit)
	for _, request := range requests {
		if len(request.OffloadAttempts) == 0 {
			continue
		}
		at, err := time.Parse(time.RFC3339Nano, request.StartedAt)
		if err != nil {
			continue
		}
		for _, attempt := range request.OffloadAttempts {
			if previous := hits[attempt.RuleID]; !at.Before(previous.at) {
				hits[attempt.RuleID] = gatewayOffloadHit{at: at, status: request.Status, outcome: attempt.Outcome}
			}
		}
	}
	return hits
}

func (a *app) gwOffloads(c *ui.Context, p *palette, st store) {
	hits := latestOffloadHits(st.traceReqs)
	a.gwCard(c, p, "offloads", "Offload", iconRoute, nil, func() {
		if !gwFreshnessNote(c, p, st.rulesFetch, "rules", "Offload rules unavailable") {
			return
		}
		if len(st.offloadRules) == 0 {
			ui.Text(c, "No gateway offload rules reported").FontSize(13).TextColor(p.muted)
			ui.Text(c, "1. Create the example rule.  2. Review it in Rules.  3. Configure Claude Code.").FontSize(12).TextColor(p.muted).FillWidth()
			ui.Text(c, "crabbro rules create examples/rules/claude-code-offload.yaml --name claude-code-offload --priority 100").FontSize(12).Font(mono()).TextColor(p.text).Selectable().FillWidth()
			a.ghostButton(c, "offload-open-rules", "Open Rules", nil).Clicked(func() { a.setPage(pageRules) })
			a.gwClaudeProxyActions(c, p, st)
			return
		}
		switch {
		case st.conn != connConnected:
			ui.Text(c, "Daemon disconnected").FontSize(12).TextColor(p.warning())
		case gwOffNow(st):
			ui.Text(c, "Gateway is off").FontSize(12).TextColor(p.warning())
		case st.gwStatusFetch != gwFresh:
			ui.Text(c, "Gateway status unavailable").FontSize(12).TextColor(p.muted)
		case !st.status.MITMEnabled:
			ui.Text(c, "HTTPS interception is off").FontSize(12).TextColor(p.warning())
			a.quietButton(c, "offload-enable-mitm", "Enable HTTPS interception", nil).
				Disabled(a.busy != "").Clicked(func() { a.actSetMITMEnabled(true) })
		case st.mitmKnown && st.mitm.EmptyAllowDenies && len(st.mitm.AllowPatterns) == 0:
			ui.Text(c, "HTTPS interception has no allowed hosts").FontSize(12).TextColor(p.warning())
		}
		if st.conn == connConnected && !gwOffNow(st) && st.gwStatusFetch == gwFresh && st.status.MITMEnabled && st.mitmKnown {
			for _, r := range st.offloadRules {
				if r.Enabled && r.Host != "" && (slices.ContainsFunc(st.mitm.DenyPatterns, func(pattern string) bool { return mitm.HostMatches(r.Host, pattern) }) || !allowsOffloadHost(st.mitm.AllowPatterns, r.Host)) {
					ui.Text(c, "HTTPS interception does not allow "+r.Host).FontSize(12).TextColor(p.warning()).FillWidth()
				}
			}
		}
		for i, r := range st.offloadRules {
			if i > 0 {
				hairline(c, p)
			}
			a.gwOffloadRow(c.Key("gw-offload:"+string(r.ID)), p, st, r, hits[r.ID])
		}
		ui.Text(c, "Rule switches apply at runtime. File-backed rules reload their saved settings.").
			FontSize(11.5).TextColor(p.faint).FillWidth()
		if slices.ContainsFunc(st.offloadRules, func(r gatewayview.OffloadRule) bool { return r.UsesClaude }) {
			hairline(c, p)
			a.gwClaudeProxyActions(c, p, st)
			ui.Text(c, "Updates Claude Code user settings and enables HTTPS interception for api.anthropic.com.").FontSize(12).TextColor(p.muted).FillWidth()
			a.gwClaudeSubscription(c, p)
		}
	})
}

func (a *app) gwClaudeProxyActions(c *ui.Context, p *palette, st store) {
	if !st.claudeCfg.Configured && !st.claudeCfg.Installed {
		a.ghostButton(c, "setup-claude-code", "Install Claude Code proxy", iconSwitch).
			Disabled(a.busy != "" || st.conn != connConnected).Clicked(func() { a.actSetupClaudeCode(false) })
		return
	}
	if st.claudeCfgKnown && st.claudeCfg.Configured {
		ui.Text(c, "Claude Code proxy configured ("+st.claudeCfg.ProxyURL+")").FontSize(12).TextColor(p.added).FillWidth()
	} else if st.claudeCfgKnown && st.claudeCfg.Detail != "" {
		ui.Text(c, st.claudeCfg.Detail).FontSize(12).TextColor(p.warning()).FillWidth()
	}
	ui.Row(c).Gap(8).Wrap().Children(func() {
		a.ghostButton(c, "setup-claude-code", "Update Claude Code proxy", iconSwitch).
			Disabled(a.busy != "" || st.conn != connConnected).Clicked(func() { a.actSetupClaudeCode(true) })
		a.ghostButton(c, "uninstall-claude-code", "Uninstall", nil).
			Disabled(a.busy != "").Clicked(a.actUninstallClaudeCode)
	})
}

func allowsOffloadHost(patterns []string, host string) bool {
	return slices.ContainsFunc(patterns, func(pattern string) bool { return mitm.HostMatches(host, pattern) })
}

func (a *app) gwOffloadRow(c *ui.Context, p *palette, st store, r gatewayview.OffloadRule, hit gatewayOffloadHit) {
	ui.Column(c).FillWidth().Gap(5).Children(func() {
		ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Text(c, r.Name).Grow(1).MinWidth(0).FontSize(13).FontWeight(600).TextColor(p.text)
			state, tone, action := "Disabled", p.muted, "Enable rule"
			if r.Enabled {
				state, tone, action = "Enabled", p.added, "Disable rule"
			}
			if st.rulesFetch != gwFresh || st.conn != connConnected {
				tone = p.muted
				state = "Last seen " + strings.ToLower(state)
			}
			ui.Text(c, state).FontSize(11.5).FontWeight(500).TextColor(tone).SingleLine().Shrink(0)
			if r.Source == "gateway-plan" {
				wordTag(c, p, "Managed by plan")
			} else {
				a.quietButton(c, "offload-edit", "Edit rule", nil).Clicked(func() {
					for i, rule := range st.rules {
						if rule.ID == r.ID {
							a.ruleSel = i
							break
						}
					}
					a.setPage(pageRules)
				})
				a.ghostButton(c, "offload-toggle", action, iconSwitch).
					Disabled(a.busy != "" || st.rulesFetch != gwFresh || st.conn != connConnected).
					Clicked(func() { a.actToggleRule(string(r.ID), !r.Enabled) })
			}
		})
		targets := slices.Clone(r.Targets)
		for i, target := range targets {
			if target == "" || strings.Contains(target, "${{") {
				targets[i] = "Dynamic target"
			}
		}
		ui.Text(c, r.Match+" → "+strings.Join(targets, " · ")).
			FontSize(12).Font(mono()).TextColor(p.muted).FillWidth()
		ui.Text(c, offloadHitLabel(st.traceReqsFetch, hit, r.CreatedAt)).
			FontSize(11.5).TextColor(p.muted).FillWidth()
		for _, target := range configuredOffloadPlans(st, r.Targets) {
			ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
				stale := st.gwPlansFetch == gwStale || st.gwRoutesFetch == gwStale
				summary := offloadQuotaLabel(target, stale)
				if !stale && (!target.plan.Enabled || !target.plan.Healthy || !target.plan.HasSecret) {
					state, _ := gwPlanState(p, target.plan)
					summary += " · " + state
				}
				ui.Text(c, summary).
					Grow(1).MinWidth(0).FontSize(11.5).TextColor(p.muted)
				a.quietButton(c, "offload-plan:"+target.plan.ID, "View plan", nil).Clicked(func() {
					a.gwFocusedPlan = target.plan.ID
					a.gwSection = gwPlans
					a.setPage(pageGateway)
				})
			})
		}
	})
}

func offloadHitLabel(freshness gwFetch, hit gatewayOffloadHit, createdAt time.Time) string {
	if hit.at.IsZero() || hit.at.Before(createdAt) {
		if freshness != gwFresh {
			return "Recent captures unavailable"
		}
		return "No offload hit in recent captures"
	}
	label := "Last captured hit · " + hit.at.Local().Format("Jan 2, 15:04:05")
	switch hit.outcome {
	case api.OffloadForwarded:
		if hit.status > 0 {
			label += fmt.Sprintf(" · Gateway HTTP %d", hit.status)
		}
	case api.OffloadFallback:
		label += " · Offload fallback"
	case api.OffloadFailed:
		label += " · Offload failed"
	}
	return label
}

// Use statically identifiable plans from the current gateway config. A
// wildcard or computed routing target does not prove which plan owns quota.
type gatewayOffloadPlan struct {
	plan   api.GatewayPlanStatus
	models []string
}

func configuredOffloadPlans(st store, targets []string) []gatewayOffloadPlan {
	if gwOffNow(st) || st.gwPlansFetch == gwUnknown || st.gwRoutesFetch == gwUnknown {
		return nil
	}
	models := make(map[string][]string)
	for _, target := range targets {
		if target == "" || strings.Contains(target, "${{") {
			continue
		}
		matched := false
		for _, route := range st.gwRoutes {
			if !route.Enabled || (route.ID != target && !slices.Contains(route.Models, target)) {
				continue
			}
			matched = true
			for _, candidate := range route.Targets {
				if candidate.Enabled && !slices.Contains(models[candidate.Plan], candidate.Model) {
					models[candidate.Plan] = append(models[candidate.Plan], candidate.Model)
				}
			}
		}
		if !matched {
			if plan, model, ok := strings.Cut(target, "/"); ok {
				for _, candidate := range st.gwPlans {
					if candidate.ID == plan && candidate.DirectEnabled && slices.Contains(candidate.Models, model) &&
						!slices.Contains(models[plan], model) {
						models[plan] = append(models[plan], model)
					}
				}
			}
		}
	}
	var plans []gatewayOffloadPlan
	for _, plan := range st.gwPlans {
		if len(models[plan.ID]) != 0 {
			plans = append(plans, gatewayOffloadPlan{plan: plan, models: models[plan.ID]})
		}
	}
	return plans
}

func offloadQuotaLabel(target gatewayOffloadPlan, stale bool) string {
	plan := target.plan
	summary := "Quota unavailable"
	if quota := plan.RemoteQuota; quota != nil {
		var tightest api.RemoteQuotaWindow
		for _, window := range quota.Windows {
			applies := len(window.Models) == 0 || slices.ContainsFunc(target.models, func(model string) bool {
				return slices.Contains(window.Models, model)
			})
			if applies && window.UsagePct != nil && (tightest.UsagePct == nil || *window.UsagePct > *tightest.UsagePct) {
				tightest = window
			}
		}
		if len(quota.Windows) == 0 && quota.UsagePct != nil {
			tightest = api.RemoteQuotaWindow{UsagePct: quota.UsagePct, ResetAt: quota.ResetAt}
		}
		switch {
		case tightest.UsagePct != nil:
			summary = fmt.Sprintf("Provider quota · %.0f%% left", 100-max(0, min(100, *tightest.UsagePct)))
			if tightest.Name != "" {
				summary += " (" + tightest.Name + ")"
			}
			if len(tightest.Models) > 0 {
				summary += " · " + strings.Join(tightest.Models, ", ")
			}
			if tightest.ResetAt != nil {
				summary += " · Resets " + tightest.ResetAt.Local().Format("Jan 2, 15:04")
			}
		case quota.Balance != "":
			summary = "Provider balance · " + quota.Balance
		}
		stale = stale || (quota.Stale && summary != "Quota unavailable")
	}
	if summary == "Quota unavailable" && len(plan.Windows) > 0 {
		tightest := slices.MinFunc(plan.Windows, func(a, b api.GatewayWindowUsage) int {
			switch {
			case a.RemainingRatio < b.RemainingRatio:
				return -1
			case a.RemainingRatio > b.RemainingRatio:
				return 1
			default:
				return 0
			}
		})
		summary = fmt.Sprintf("Local limit · %.0f%% left", max(0, min(1, tightest.RemainingRatio))*100)
		if reset, err := time.Parse(time.RFC3339, tightest.ResetAt); err == nil {
			summary += " · Resets " + reset.Local().Format("Jan 2, 15:04")
		}
	}
	if stale {
		summary += " · Stale"
	}
	return plan.ID + " · " + summary
}

func (a *app) actSetupClaudeCode(update bool) {
	verb, done := "installing", "installed"
	if update {
		verb, done = "updating", "updated"
	}
	a.setBusy(verb + " Claude Code")
	go func() {
		err := claudecfg.Setup(a.ctx, a.c)
		a.post(func() {
			a.setBusy("")
			if err != nil {
				a.note("Claude Code setup: %v", err)
			} else {
				a.note("Claude Code proxy %s. Restart Claude Code to apply.", done)
			}
			a.nudge("")
		})
	}()
}

func (a *app) actUninstallClaudeCode() {
	a.setBusy("uninstalling Claude Code")
	go func() {
		err := claudecfg.Uninstall(a.ctx, a.c)
		a.post(func() {
			a.setBusy("")
			if err != nil {
				a.note("Claude Code uninstall: %v", err)
			} else {
				a.note("Claude Code proxy uninstalled. Restart Claude Code to apply.")
			}
			a.nudge("")
		})
	}()
}
