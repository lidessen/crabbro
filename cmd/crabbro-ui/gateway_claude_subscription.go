package main

import (
	"fmt"
	"math"
	"strconv"
	"time"

	"github.com/egoist/mygo/ui"
)

func (a *app) actRefreshClaudeSubscription() {
	if a.claudeSubscription.refreshing {
		return
	}
	a.claudeSubscription.refreshing = true
	a.invalidate()
	go func() {
		snapshot, err := readClaudeSubscription(a.ctx)
		a.post(func() { a.claudeSubscription.complete(snapshot, err) })
	}()
}

func (a *app) gwClaudeSubscription(c *ui.Context, p *palette) {
	state := a.claudeSubscription
	ui.Column(c.Key("gw-claude-subscription")).FillWidth().Gap(6).Children(func() {
		ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
			title := "Claude subscription"
			if state.snapshot.plan != "" {
				title += " · " + state.snapshot.plan
			}
			ui.Text(c, title).Grow(1).MinWidth(0).FontSize(13).FontWeight(600).TextColor(p.text)
			label := "Refresh Claude usage"
			if state.refreshing {
				label = "Refreshing…"
			}
			a.quietButton(c, "gw-refresh-claude-usage", label, iconReplay).
				Disabled(state.refreshing).Clicked(a.actRefreshClaudeSubscription)
		})
		if state.err != "" {
			ui.Text(c, state.err).FontSize(11.5).TextColor(p.warning()).FillWidth()
		}
		if state.snapshot.readAt.IsZero() {
			if state.err == "" {
				ui.Text(c, "Refresh to check the local Claude Code subscription.").
					FontSize(11.5).TextColor(p.faint).FillWidth()
			}
			return
		}
		now := time.Now()
		if state.snapshot.credits != nil {
			ui.Text(c, claudeSubscriptionCreditsLabel(state.snapshot, now)).
				FontSize(12).TextColor(p.muted).FillWidth()
		}
		for _, window := range state.snapshot.windows {
			usage := strconv.FormatFloat(window.used, 'f', -1, 64) + "% used"
			if !window.resetAt.IsZero() {
				usage += " · Resets " + window.resetAt.Local().Format("Jan 2, 15:04")
				if !window.resetAt.After(now) {
					usage += " · Reset time passed"
				}
			}
			ui.Text(c, window.name+" · "+usage).FontSize(12).TextColor(p.muted).FillWidth()
		}
		if len(state.snapshot.windows) == 0 && state.snapshot.credits == nil {
			ui.Text(c, "Claude Code reported no 5-hour or weekly quota windows.").FontSize(11.5).TextColor(p.muted).FillWidth()
		}
		lastRead := "Last checked " + state.snapshot.readAt.Local().Format("Jan 2, 15:04:05")
		if state.err != "" {
			lastRead += " · Stale"
		}
		ui.Text(c, lastRead).FontSize(11.5).TextColor(p.faint).FillWidth()
	})
}

func claudeSubscriptionCreditsLabel(snapshot claudeSubscriptionSnapshot, now time.Time) string {
	credits := snapshot.credits
	label := fmt.Sprintf("Usage credits · %s / %s spent",
		claudeCreditsAmount(credits.spentCents, credits.currency), claudeCreditsAmount(credits.limitCents, credits.currency))
	if credits.limitCents > 0 {
		if used := (credits.spentCents / credits.limitCents) * 100; !math.IsInf(used, 0) {
			label += fmt.Sprintf(" · %.0f%% used", used)
		}
	}
	resetAt := credits.resetAt
	resetLabel := "Resets "
	if resetAt.IsZero() && snapshot.plan == "Enterprise" && !snapshot.readAt.IsZero() {
		// Claude Enterprise's monthly spend limits reset at 00:00 UTC on
		// the first of the next month. The CLI may omit the timestamp.
		// https://support.claude.com/en/articles/14782391-claude-enterprise-consumption-guide
		readAt := snapshot.readAt.UTC()
		resetAt = time.Date(readAt.Year(), readAt.Month()+1, 1, 0, 0, 0, 0, time.UTC)
		resetLabel = "Expected reset "
	}
	if !resetAt.IsZero() {
		label += " · " + resetLabel + resetAt.Local().Format("Jan 2, 2006 15:04")
		if !resetAt.After(now) {
			label += " · Reset time passed"
		}
	}
	return label
}

func claudeCreditsAmount(cents float64, currency string) string {
	switch currency {
	case "USD":
		return fmt.Sprintf("$%.2f", cents/100)
	case "":
		return fmt.Sprintf("%.2f", cents/100)
	default:
		return fmt.Sprintf("%s %.2f", currency, cents/100)
	}
}
