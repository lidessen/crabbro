package main

import (
	"fmt"

	"github.com/egoist/mygo/ui"
	"github.com/lidessen/crabbro/pkg/api"
)

func (a *app) gwCard(c *ui.Context, p *palette, key, title string, icon *ui.SVG, right func(), body func()) {
	panel(c.Key("gw:"+key), p).FillWidth().Children(func() {
		ui.Row(c).FillWidth().Height(48).Padding(0, 16).Gap(9).AlignItems(ui.Center).
			BorderWidth(0, 0, 1, 0).BorderColor(p.border).Children(func() {
			ui.Icon(c, icon).FontSize(14).TextColor(p.faint)
			ui.Text(c, title).FontSize(14).FontWeight(600).TextColor(p.text).SingleLine()
			ui.Spacer(c)
			if right != nil {
				right()
			}
		})
		ui.Column(c).FillWidth().Padding(16).Gap(12).Children(body)
	})
}

func (a *app) gwStatusCard(c *ui.Context, p *palette, st store) {
	// Without an answered status request there is no Enabled or Disabled to
	// assert: the zero value must not read as off. Only an answer may say.
	answered := st.gwStatusFetch != gwUnknown
	a.gwCard(c, p, "status", "Configuration", iconServer, func() {
		if st.conn != connDown && answered && st.gwStatus.Enabled {
			a.quietButton(c, "gw-reload", "Reload configuration", iconReplay).Disabled(a.busy != "").Clicked(func() { a.actReloadGateway() })
			a.quietButton(c, "gw-stop", "Stop gateway", iconStop).Disabled(a.busy != "").Clicked(func() { a.actStopGateway() })
		}
	}, func() {
		if st.conn == connDown {
			ui.Text(c, "crabbrod is disconnected.").FontSize(13).TextColor(p.muted).FillWidth()
			a.fillButton(c, "gw-daemon-start", "Start crabbrod", iconPlay, a.busy != "").Clicked(func() { a.actStartDaemon() })
			return
		}
		if !gwFreshnessNote(c, p, st.gwStatusFetch, "status", "Gateway state unknown: crabbrod has not answered the status request, so neither on nor off is asserted.") {
			return
		}
		if !st.gwStatus.Enabled {
			ui.Text(c, "The multi-protocol gateway is currently off. You can start it now.").
				FontSize(13).TextColor(p.muted).FillWidth()
			a.quietButton(c, "gw-start", "Start gateway", iconPlay).Disabled(a.busy != "").Clicked(func() { a.actStartGateway() })
			return
		}
		ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Stretch).Children(func() {
			gwMetric(c, p, "Listen address", st.gwStatus.ListenAddr, "", p.faint).Grow(2)
			gwMetric(c, p, "Generation", fmt.Sprintf("v%d", st.gwStatus.SnapshotGeneration), "", p.faint)
			gwMetric(c, p, "Plans", fmt.Sprint(st.gwStatus.PlanCount), "Configured", p.faint)
			gwMetric(c, p, "Routes", fmt.Sprint(st.gwStatus.RouteCount), "Configured", p.faint)
		})
		ui.Text(c, gwPlanCounts(st.gwStatus)).FillWidth().FontSize(12).TextColor(p.muted)
		if len(st.gwStatus.Diagnostics) > 0 {
			hairline(c, p)
			caption(c, p, "Diagnostics")
			for i, d := range st.gwStatus.Diagnostics {
				ui.Text(c.Key(fmt.Sprintf("gw-diag-%d", i)), fmt.Sprintf("%s %s: %s", d.File, d.Path, d.Message)).
					FontSize(12).Font(mono()).TextColor(p.removed).FillWidth()
			}
		}
	})
}

// gwPlanCounts says the plan counts for what each counts: PlanCount counts
// every configured plan, while not-cooling/cooling cover enabled plans
// only, so the plans a config has disabled are said apart, not folded into
// the counts as though they were active.
func gwPlanCounts(st api.GatewayStatusResponse) string {
	enabled := st.HealthyPlans + st.CoolingPlans
	counts := fmt.Sprintf("%d configured · %d enabled (%d not cooling, %d cooling)",
		st.PlanCount, enabled, st.HealthyPlans, st.CoolingPlans)
	// Only a count that can exist is said: a disagreement is not clamped
	// into sense.
	if disabled := st.PlanCount - enabled; disabled > 0 {
		counts += fmt.Sprintf(" · %d disabled", disabled)
	}
	return counts
}

// gwStaleTag marks a card whose badge or count is the last successful
// answer rather than the latest one.
func gwStaleTag(c *ui.Context, p *palette) {
	ui.Text(c, "Stale").FontSize(11).FontWeight(500).Font(mono()).TextColor(p.warning()).
		Padding(2, 7).Radius(6).Background(p.warning().Alpha(p.wash())).SingleLine().Shrink(0)
}

// gwFreshnessNote renders the state of a fetch and reports whether it has data.
func gwFreshnessNote(c *ui.Context, p *palette, fetch gwFetch, what, unknown string) bool {
	switch fetch {
	case gwUnknown:
		ui.Text(c, unknown).FontSize(13).TextColor(p.muted).FillWidth()
		return false
	case gwStale:
		ui.Text(c, fmt.Sprintf("Stale: the latest %s request failed; this is the last successful answer.", what)).
			FontSize(11.5).Font(mono()).TextColor(p.warning()).FillWidth()
	}
	return true
}

// gwOffNow says the status card's answer is fresh and says the gateway is
// off. Only that may read a missing plan list as "unavailable because the
// gateway is off"; a kept or missing status says nothing.
func gwOffNow(st store) bool {
	return st.gwStatusFetch == gwFresh && !st.gwStatus.Enabled
}

// gwEmptyNote is an empty list answer that may not be read as "none
// configured": the gateway being off is one cause, and the answer cannot
// rule out entries it simply does not include. The directory is named as
// where to look, never as a place known to be empty.
func gwEmptyNote(c *ui.Context, p *palette, what, dir string) {
	ui.Text(c, fmt.Sprintf("No %s reported in this answer; that alone does not prove none are configured. Look under %s.", what, dir)).
		FontSize(13).TextColor(p.muted).FillWidth()
	gwOffCaveat(c, p)
}

// gwOffCaveat says the empty-answer case that the answer itself hides: a
// disabled gateway answers these endpoints with an empty list, so an empty
// list is also what a config with entries can look like from here.
func gwOffCaveat(c *ui.Context, p *palette) {
	ui.Text(c, "A gateway started with --gateway-addr=off answers empty here too, so this does not rule out a config that has entries.").
		FontSize(11.5).TextColor(p.faint).FillWidth()
}

// gwEmptyAnswer handles the empty states while the gateway is confirmed off.
func gwEmptyAnswer(c *ui.Context, p *palette, st store, fetch gwFetch, fresh, stale string, otherwise func()) {
	switch {
	case !gwOffNow(st) || fetch == gwUnknown:
		otherwise()
	case fetch == gwStale:
		ui.Text(c, stale).FontSize(13).TextColor(p.muted).FillWidth()
	default:
		ui.Text(c, fresh).FontSize(13).TextColor(p.muted).FillWidth()
	}
}

// gwConfigEmpty shares the fallback for plans and routes, whose empty
// endpoints cannot establish whether the on-disk configuration is empty.
func gwConfigEmpty(c *ui.Context, p *palette, st store, fetch gwFetch, what, freshOff, staleOff, unknownStatus string) {
	gwEmptyAnswer(c, p, st, fetch, freshOff, staleOff, func() {
		if unknownStatus != "" && st.gwStatusFetch != gwFresh {
			ui.Text(c, unknownStatus).FontSize(13).TextColor(p.muted).FillWidth()
		}
		gwEmptyNote(c, p, what, "~/.crabbro/gateway/"+what+"/")
	})
}
