package main

import (
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/lidessen/crabbro/pkg/api"
)

func (a *app) gwPlansCard(c *ui.Context, p *palette, st store) {
	plans := st.gwPlans
	if a.gwFocusedPlan != "" {
		if i := slices.IndexFunc(plans, func(p api.GatewayPlanStatus) bool { return p.ID == a.gwFocusedPlan }); i > 0 {
			plans = slices.Clone(plans)
			focused := plans[i]
			copy(plans[1:i+1], plans[:i])
			plans[0] = focused
		}
	}
	ui.Column(c.Key("gw:plans")).FillWidth().Gap(12).Children(func() {
		if st.gwPlansFetch != gwUnknown {
			ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
				ui.Text(c, fmt.Sprintf("%d provider plans", len(plans))).FontSize(13).TextColor(p.muted)
				if st.gwPlansFetch == gwStale {
					gwStaleTag(c, p)
				}
				ui.Spacer(c)
				a.quietButton(c, "gw-refresh-quotas", "Refresh quotas", iconReplay).Clicked(func() { a.actRefreshGatewayQuotas() })
			})
		}
		if !gwFreshnessNote(c, p, st.gwPlansFetch, "plans", "Plans unknown: crabbrod has not answered the plans request, so no plan is asserted configured or absent.") {
			return
		}
		if len(plans) == 0 {
			gwConfigEmpty(c, p, st, st.gwPlansFetch, "plans",
				"Plans unavailable: the gateway is off, so plan and quota state is not reported.",
				"No plans in the kept answer: that empty list is stale and was not freshly observed while the gateway is off, so whether any plans are configured is not known from here.",
				"No plans reported. The gateway's own on/off state is stale or unknown here, so this is neither confirmed as a disabled gateway nor as an empty plan set.")
			return
		}
		gwCardColumns(c, gwGridColumns(c, 334, 2), len(plans), func(i int) {
			a.gwPlanTile(c, p, plans[i], st.gwPlansFetch)
		})
		ui.Text(c, "Plan health reflects configured credentials and active cooldowns; model-level rate limits only cool the affected key and model.").
			FontSize(11.5).TextColor(p.muted).FillWidth()
	})
}

func (a *app) gwPlanTile(c *ui.Context, p *palette, pl api.GatewayPlanStatus, freshness gwFetch) {
	panel(c.Key("gw-plan:"+pl.ID), p).MinWidth(0).Padding(16).Gap(10).Children(func() {
		ui.Row(c).FillWidth().Gap(10).AlignItems(ui.Center).Children(func() {
			gwGlyph(c, p, iconServer, p.accent)
			ui.Text(c, pl.ID).Grow(1).MinWidth(0).FontSize(15).FontWeight(600).Font(mono()).TextColor(p.text)
			editing := a.gwEditPlanID == pl.ID
			label := "Edit details"
			if editing {
				label = "Close"
			}
			btn := a.compactButton(c, "gw-plan-edit:"+pl.ID, label, nil, editing)
			ui.Element(btn).Label(label + " for " + pl.ID)
			btn.Clicked(func() {
				if editing {
					a.gwEditPlanID = ""
					a.gwEditPlanErr = ""
					return
				}
				a.openPlanEditor(pl)
			})
		})
		label, tone := gwPlanState(p, pl)
		gwPlanStatusDot(c, tone, label)
		if desc := strings.TrimSpace(pl.Description); desc != "" {
			ui.Text(c.Key("gw-plan-desc:"+pl.ID), desc).FontSize(12).TextColor(p.muted).FillWidth()
		}
		gwPlanBillingRow(c, p, pl)
		if a.gwEditPlanID == pl.ID {
			a.gwPlanEditor(c, p, pl)
		}
		if len(pl.Windows) > 0 || pl.RemoteQuota != nil {
			hairline(c, p)
		}
		if reason := gwSafeReason(pl.LastError); reason != "" && !pl.Healthy {
			// LastError is populated only while the plan is
			// unhealthy; an expired timer makes the snapshot stale. The
			// reason is sanitized here as well as in the router so
			// raw snapshot text never reaches the frame.
			label := "Current error"
			if pl.CooldownUntil != nil && pl.CooldownUntil.After(time.Now()) {
				label = "Current cooldown reason"
			} else if pl.CooldownUntil != nil && !pl.CooldownUntil.IsZero() {
				label = "Last reported error (state not refreshed)"
			}
			ui.Text(c.Key("gw-plan-err:"+pl.ID),
				fmt.Sprintf("%s: %s", label, reason)).
				FontSize(11.5).TextColor(p.removed).FillWidth()
		}
		if reason := gwSafeReason(pl.HistoricalLastError); reason != "" {
			// HistoricalLastError survives its cooldown and carries
			// no time or model: label it as the historical reason it
			// is, never as a live failure of a plan shown as fine.
			ui.Text(c.Key("gw-plan-hist-err:"+pl.ID),
				fmt.Sprintf("Last cooldown reason (historical, time & model not reported): %s", reason)).
				FontSize(11.5).TextColor(p.muted).FillWidth()
		}
		if pl.RemoteQuota != nil {
			gwRemoteQuota(c, p, pl.RemoteQuota)
		}
		ui.Column(c).FillWidth().Gap(4).Children(func() {
			gwResetCoupons(c, p, pl)
			a.gwPlanResetActions(c, pl, freshness)
		})
		if len(pl.Windows) > 0 {
			caption(c, p, "Local limits")
		}
		for wi, w := range pl.Windows {
			a.gwWindowBar(c, p, fmt.Sprintf("%s:%d", pl.ID, wi), w)
		}
		if pl.KeyState != nil || pl.Credential != "" {
			hairline(c, p)
		}
		a.gwPlanCredentials(c, p, pl)
		gwMetadata(c, p, "Endpoints", pl.Endpoints)
		gwMetadata(c, p, "Models", pl.Models)
		if pl.TransformSummary != "" {
			gwMetadata(c, p, "Transforms", []string{pl.TransformSummary})
		}
		if pl.OffloadCount > 0 {
			gwMetadata(c, p, "Offloads", []string{fmt.Sprintf("%d inline", pl.OffloadCount)})
		}
		if !pl.Healthy {
			a.ghostButton(c, "gw-reset:"+pl.ID, "Reset cooldown", iconUndo).Clicked(func() {
				a.actResetCooldown(pl.ID)
			})
		}
	})
}

func (a *app) gwPlanResetActions(c *ui.Context, pl api.GatewayPlanStatus, freshness gwFetch) {
	q := pl.RemoteQuota
	if !pl.SupportsReset || q == nil || q.ResetsRemaining == 0 || q.ResetListError != "" {
		return
	}
	now := time.Now()
	scopes := make(map[string]bool)
	for _, coupon := range q.Resets {
		if (coupon.ExpiresAt == nil || coupon.ExpiresAt.After(now)) && slices.Contains(pl.SupportedResetScopes, coupon.Scope) {
			scopes[coupon.Scope] = true
		}
	}
	if len(scopes) == 0 {
		return
	}
	ui.Row(c).FillWidth().Gap(6).Wrap().Children(func() {
		for _, scope := range slices.Sorted(maps.Keys(scopes)) {
			label := "Reset " + scope + " quota"
			btn := a.compactButton(c, "gw-quota-reset:"+pl.ID+":"+scope, label, nil, true)
			ui.Element(btn).Label(label + " for " + pl.ID).Tooltip("Spend one reset coupon")
			btn.Disabled(a.busy != "" || a.gwQuotaResetting || freshness != gwFresh || q.Stale).
				Clicked(func() { a.actResetGatewayQuota(pl.ID, scope) })
		}
	})
}

func (a *app) gwPlanCredentials(c *ui.Context, p *palette, pl api.GatewayPlanStatus) {
	if kh := pl.KeyState; kh != nil {
		caption(c, p, "Credential")
		label, tone := gwKeyState(p, *kh)
		borderTone := tone.Alpha(0.25)
		if kh.Disabled || (kh.Healthy && kh.Present && len(kh.CoolingModels) == 0) {
			borderTone = p.text.Alpha(0.08)
		}
		ui.Column(c.Key("gw-key:"+pl.ID+":"+kh.Ref)).FillWidth().MinWidth(0).
			Padding(10).Gap(6).Radius(8).Background(p.text.Alpha(0.04)).Border(1, borderTone).Children(func() {
			ui.Row(c).FillWidth().Gap(6).AlignItems(ui.Center).Children(func() {
				ui.Box(c).Size(6, 6).Radius(3).Shrink(0).Background(tone)
				ui.Text(c, kh.Ref).Grow(1).MinWidth(0).Font(mono()).FontSize(12).FontWeight(600).TextColor(p.text).SingleLine().Tooltip(kh.Ref)
				toggle, faced := "Disable", false
				if kh.Disabled {
					toggle, faced = "Enable", true
				}
				btn := a.compactButton(c, "gw-key-toggle:"+pl.ID+":"+kh.Ref, toggle, nil, faced)
				ui.Element(btn).Label(toggle + " key " + kh.Ref)
				btn.Clicked(func() { a.actSetKeyDisabled(pl.ID, kh.Ref, !kh.Disabled) })
			})
			ui.Row(c).FillWidth().Gap(6).AlignItems(ui.Center).Children(func() {
				ui.Text(c, label).Grow(1).MinWidth(0).FontSize(11).TextColor(tone).SingleLine()
				if !kh.Disabled && (!kh.Healthy || (kh.CooldownUntil != nil && !kh.CooldownUntil.IsZero())) {
					btn := a.compactButton(c, "gw-key-reset:"+pl.ID+":"+kh.Ref, "", iconUndo, false)
					ui.Element(btn).Label("Reset cooldown for " + kh.Ref).Tooltip("Reset cooldown")
					btn.Clicked(func() { a.actResetKeyCooldown(pl.ID, kh.Ref, "") })
				}
			})
			if reason := gwSafeReason(kh.LastError); reason != "" {
				ui.Text(c, "Reason: "+reason).FillWidth().FontSize(11).TextColor(p.muted)
			}
			if len(kh.CoolingModels) > 0 {
				ui.Row(c).FillWidth().Gap(6).Wrap().Children(func() {
					for _, mc := range kh.CoolingModels {
						ui.Row(c.Key("gw-key-model:"+pl.ID+":"+kh.Ref+":"+mc.Model)).Padding(2, 8).Gap(5).Radius(10).
							AlignItems(ui.Center).Background(p.warning().Alpha(p.wash())).Children(func() {
							modelLabel := mc.Model
							if remaining := time.Until(mc.Until); !mc.Until.IsZero() && remaining > 0 {
								modelLabel = fmt.Sprintf("%s (%s left)", mc.Model, gwFormatCooldownRemaining(remaining))
							}
							ui.Text(c, modelLabel).FontSize(11).TextColor(p.text).SingleLine()
							btn := a.compactButton(c, "gw-key-model-reset:"+pl.ID+":"+kh.Ref+":"+mc.Model, "", iconUndo, false)
							ui.Element(btn).Label("Reset cooldown for " + mc.Model + " on " + kh.Ref).Tooltip("Reset cooldown")
							btn.Clicked(func() { a.actResetKeyCooldown(pl.ID, kh.Ref, mc.Model) })
						})
					}
				})
				for _, mc := range kh.CoolingModels {
					if reason := gwSafeReason(mc.Reason); reason != "" {
						ui.Text(c, fmt.Sprintf("%s: %s", mc.Model, reason)).FillWidth().FontSize(11).TextColor(p.muted)
					}
				}
			}
		})
		return
	}
	gwMetadata(c, p, "Credential", []string{pl.Credential})
}

func gwFormatCooldownRemaining(d time.Duration) string {
	if d < time.Minute {
		return "<1m"
	}
	if d < time.Hour {
		return fmt.Sprintf("%dm", int(math.Ceil(d.Minutes())))
	}
	hours, mins := int(d/time.Hour), int((d%time.Hour)/time.Minute)
	if mins == 0 {
		return fmt.Sprintf("%dh", hours)
	}
	return fmt.Sprintf("%dh%dm", hours, mins)
}

func gwKeyState(p *palette, kh api.GatewayKeyHealth) (string, ui.Color) {
	now := time.Now()
	switch kh.StateAt(now) {
	case api.KeyDisabled:
		return "Disabled", p.muted
	case api.KeyMissing:
		return "Missing", p.removed
	case api.KeyCooling:
		return fmt.Sprintf("Cooling (%s left)", gwFormatCooldownRemaining(kh.CooldownUntil.Sub(now))), p.removed
	case api.KeyUnhealthy:
		if kh.CooldownUntil != nil && !kh.CooldownUntil.IsZero() {
			return "Cooldown ended", p.warning()
		}
		return "Unhealthy", p.removed
	case api.KeyModelCooling:
		return fmt.Sprintf("%d model cooling", len(kh.CoolingModels)), p.warning()
	default:
		return "Ready", p.added
	}
}

func gwQuotaTone(p *palette, remaining float64) ui.Color {
	switch api.QuotaState(remaining) {
	case api.QuotaCritical:
		return p.removed
	case api.QuotaWarn:
		return p.warning()
	default:
		return p.added
	}
}

func gwPlanStatusDot(c *ui.Context, tone ui.Color, label string) {
	ui.Row(c).FillWidth().Gap(7).AlignItems(ui.Center).Children(func() {
		ui.Box(c).Size(6, 6).Radius(3).Shrink(0).Background(tone)
		ui.Text(c, label).Grow(1).MinWidth(0).FontSize(12).FontWeight(500).TextColor(tone)
	})
}

func gwPlanState(p *palette, plan api.GatewayPlanStatus) (string, ui.Color) {
	now := time.Now()
	switch plan.StateAt(now) {
	case api.PlanDisabled:
		return "Disabled", p.faint
	case api.PlanMissingCredential:
		return "Missing credential", p.warning()
	case api.PlanReady:
		return "Ready", p.added
	case api.PlanCooling:
		return fmt.Sprintf("Cooling (%s left)", gwFormatCooldownRemaining(plan.CooldownUntil.Sub(now))), p.removed
	case api.PlanCooldownEnded:
		return fmt.Sprintf("Cooldown ended %s ago (as last reported); plan state not refreshed",
			now.Sub(*plan.CooldownUntil).Truncate(time.Second)), p.warning()
	default:
		return "Unhealthy (cooldown time not reported)", p.removed
	}
}

func (a *app) gwWindowBar(c *ui.Context, p *palette, key string, w api.GatewayWindowUsage) {
	rem := max(0, min(1, w.RemainingRatio))
	barCol := gwQuotaTone(p, rem)
	label := w.Name
	if label == "" {
		label = w.Duration
	}
	ui.Column(c.Key("gw-win:"+key)).FillWidth().Gap(5).Padding(9, 10).Radius(7).
		Background(p.text.Alpha(0.04)).Children(func() {
		ui.Row(c).FillWidth().Gap(6).AlignItems(ui.Center).Children(func() {
			ui.Text(c, label).Grow(1).MinWidth(0).FontSize(12).FontWeight(600).TextColor(p.text)
			ui.Text(c, fmt.Sprintf("%.0f%% used", (1-rem)*100)).FontSize(12).FontWeight(500).
				Font(mono()).TextColor(barCol).SingleLine().Shrink(0)
		})
		gwProgress(c, p, float32((1-rem)*100), barCol)
		detail := fmt.Sprintf("%s / %s tokens", gwCount(w.UsedTokens), gwCount(w.MaxTokens))
		if w.MaxRequests > 0 {
			detail = fmt.Sprintf("%s / %s requests", gwCount(w.UsedRequests), gwCount(w.MaxRequests))
		}
		ui.Text(c, fmt.Sprintf("%s · %s %s · surplus %+.2f", detail, w.Duration, w.Mode, w.Surplus)).
			FontSize(10.5).Font(mono()).TextColor(p.muted).FillWidth()
	})
}

func gwProgress(c *ui.Context, p *palette, pct float32, tone ui.Color) {
	ui.Row(c).FillWidth().Height(5).Radius(3).Background(p.text.Alpha(0.08)).Clip().Children(func() {
		ui.Box(c).WidthPercent(max(0, min(100, pct))).Height(5).Radius(3).Background(tone)
	})
}

func (a *app) openPlanEditor(pl api.GatewayPlanStatus) {
	a.gwEditPlanID = pl.ID
	a.gwEditPlanDesc = pl.Description
	a.gwEditPlanKind = ""
	a.gwEditPlanCycle = ""
	a.gwEditPlanAllowance = ""
	a.gwEditPlanExpires = ""
	a.gwEditPlanErr = ""
	if b := pl.Billing.Normalized(); b != nil {
		a.gwEditPlanKind = b.Kind
		a.gwEditPlanCycle = b.Cycle
		a.gwEditPlanAllowance = b.Allowance
		a.gwEditPlanExpires = b.ExpiresAt
	}
}

func gwPlanBillingRow(c *ui.Context, p *palette, pl api.GatewayPlanStatus) {
	b := pl.Billing.Normalized()
	ui.Row(c.Key("gw-plan-billing:" + pl.ID)).FillWidth().Gap(6).Wrap().AlignItems(ui.Center).Children(func() {
		if b == nil {
			wordTag(c, p, "Billing: Unspecified")
			return
		}
		if summary := b.Summary(); summary != "" {
			wordTag(c, p, summary)
		}
		if expiry, ok := b.ParseExpiresAt(); ok {
			if expiry.After(time.Now()) {
				badge(c, p, p.accent, "Expires "+expiry.Local().Format("Jan 2, 2006"))
			} else {
				badge(c, p, p.warning(), "Expired "+expiry.Local().Format("Jan 2, 2006"))
			}
		}
	})
}

func (a *app) gwPlanEditor(c *ui.Context, p *palette, pl api.GatewayPlanStatus) {
	ui.Column(c.Key("gw-plan-editor:"+pl.ID)).FillWidth().MinWidth(0).
		Padding(12).Gap(10).Radius(8).Background(p.text.Alpha(0.035)).Border(1, p.border).Children(func() {
		caption(c, p, "Plan details")
		ui.TextInput(c.Key("gw-plan-desc-in:"+pl.ID), &a.gwEditPlanDesc).
			Placeholder("Description (optional, e.g. Monthly coding plan)").FillWidth()
		a.gwBillingOptionRow(c, p, pl.ID+":kind", "Subscription type", &a.gwEditPlanKind, api.BillingKinds)
		a.gwBillingOptionRow(c, p, pl.ID+":cycle", "Billing cycle", &a.gwEditPlanCycle, api.BillingCycles)
		a.gwBillingOptionRow(c, p, pl.ID+":allowance", "Allowance nature", &a.gwEditPlanAllowance, api.BillingAllowances)
		ui.Column(c).FillWidth().Gap(4).Children(func() {
			caption(c, p, "Expires at (RFC3339)")
			ui.TextInput(c.Key("gw-plan-exp-in:"+pl.ID), &a.gwEditPlanExpires).
				Placeholder("Optional, e.g. 2026-12-31T23:59:59Z").FillWidth()
		})
		ui.Text(c, "Leave fields unspecified to keep them neutral. Expiring credits and recurring allowances gently affect routing only when explicitly set.").
			FontSize(11).TextColor(p.muted).FillWidth()
		if a.gwEditPlanErr != "" {
			ui.Text(c, a.gwEditPlanErr).FontSize(11.5).TextColor(p.removed).FillWidth()
		}
		ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
			save := a.fillButton(c, "gw-plan-save:"+pl.ID, "Save", iconSave, a.busy != "")
			ui.Element(save).Label("Save details for " + pl.ID)
			save.Clicked(func() {
				desc := strings.TrimSpace(a.gwEditPlanDesc)
				billing := &api.PlanBilling{
					Kind:      a.gwEditPlanKind,
					Cycle:     a.gwEditPlanCycle,
					Allowance: a.gwEditPlanAllowance,
					ExpiresAt: strings.TrimSpace(a.gwEditPlanExpires),
				}
				a.actSavePlanMetadata(pl.ID, api.GatewayPlanMetadataRequest{
					Description: &desc,
					Billing:     billing,
				})
			})
			cancel := a.ghostButton(c, "gw-plan-cancel:"+pl.ID, "Cancel", nil)
			ui.Element(cancel).Label("Cancel editing " + pl.ID)
			cancel.Clicked(func() {
				a.gwEditPlanID = ""
				a.gwEditPlanErr = ""
			})
		})
	})
}

func (a *app) gwBillingOptionRow(c *ui.Context, p *palette, key, title string, selected *string, options []api.BillingOption) {
	ui.Column(c).FillWidth().Gap(5).Children(func() {
		caption(c, p, title)
		ui.Row(c).FillWidth().Gap(6).Wrap().Children(func() {
			draw := func(value, label, tip string) {
				active := *selected == value
				btn := ui.ButtonBase(c.Key("gw-bill:"+key+":"+value)).Label(title+": "+label).
					Padding(4, 9).Radius(6).Border(1, p.border)
				bg, fg := p.editor, p.muted
				if active {
					bg, fg = p.accent.Alpha(p.wash()), p.accent
					btn.Border(1, p.accent.Alpha(0.4))
				} else if btn.Hovered() {
					bg, fg = p.text.Alpha(0.05), p.text
				}
				btn.Background(bg)
				if tip != "" {
					btn.Tooltip(tip)
				}
				btn.Children(func() {
					ui.Text(c, label).FontSize(11).FontWeight(500).TextColor(fg).SingleLine()
				})
				if btn.Clicked() {
					*selected = value
				}
			}
			draw("", "Unspecified", "Leave unset")
			for _, opt := range options {
				draw(opt.Value, opt.Label, opt.Description)
			}
		})
	})
}
