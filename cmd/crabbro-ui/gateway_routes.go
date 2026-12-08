package main

import (
	"fmt"
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/lidessen/crabbro/pkg/api"
)

func (a *app) gwRoutesCard(c *ui.Context, p *palette, st store) {
	routes := st.gwRoutes
	a.gwCard(c, p, "routes", "Configured routes", iconRoute, func() {
		if st.gwRoutesFetch == gwUnknown {
			tag(c, p, "Routes unknown")
			return
		}
		tag(c, p, fmt.Sprintf("%d routes", len(routes)))
		if st.gwRoutesFetch == gwStale {
			gwStaleTag(c, p)
		}
	}, func() {
		if !gwFreshnessNote(c, p, st.gwRoutesFetch, "routes", "Routes unknown: crabbrod has not answered the routes request.") {
			return
		}
		if len(routes) == 0 {
			gwConfigEmpty(c, p, st, st.gwRoutesFetch, "routes",
				"No routes reported: the gateway is off, and this endpoint answers empty rather than listing a config. Whether any are configured is not known from here.",
				"No routes in the kept answer: that empty list is stale and routes were not freshly observed while the gateway is off, so whether any are configured is not known from here.", "")
			return
		}
		for i, route := range routes {
			if i > 0 {
				hairline(c, p)
			}
			a.gwRouteRow(c, p, route)
		}
	})
}

func (a *app) gwRouteRow(c *ui.Context, p *palette, route api.GatewayRouteStatus) {
	ui.Column(c.Key("gw-route:" + route.ID)).FillWidth().Gap(8).Children(func() {
		expanded := a.gwExpandedRoute == route.ID
		chevron, action := iconChevronRight, "Show route "
		if expanded {
			chevron, action = iconChevronDown, "Hide route "
		}
		b := ui.ButtonBase(c.Key("gw-route-toggle:"+route.ID)).Label(action+route.ID).
			FillWidth().Padding(8, 10).Gap(10).Radius(7).AlignItems(ui.Center)
		if expanded || b.Hovered() {
			b.Background(p.text.Alpha(0.045))
		}
		b.Children(func() {
			ui.Icon(c, chevron).FontSize(14).TextColor(p.faint).Shrink(0)
			ui.Column(c).Grow(1).MinWidth(0).Gap(4).Children(func() {
				ui.Text(c, route.ID).FontSize(14).FontWeight(600).Font(mono()).TextColor(p.text).FillWidth()
				ui.Row(c).Gap(6).Wrap().AlignItems(ui.Center).Children(func() {
					if route.Family != "" {
						tag(c, p, route.Family)
					}
					if route.Preset != "" {
						tag(c, p, route.Preset)
					}
					if !route.Enabled {
						badge(c, p, p.warning(), "Disabled")
					}
				})
			})
			ui.Text(c, fmt.Sprintf("%d targets", len(route.Targets))).FontSize(12).TextColor(p.muted).SingleLine().Shrink(0)
		})
		if b.Clicked() {
			if expanded {
				a.gwExpandedRoute = ""
			} else {
				a.gwExpandedRoute = route.ID
			}
		}
		if expanded {
			a.gwRouteDetails(c, p, route)
		}
	})
}

func (a *app) gwRouteDetails(c *ui.Context, p *palette, route api.GatewayRouteStatus) {
	ui.Column(c).FillWidth().Padding(4, 10, 8, 34).Gap(10).Children(func() {
		if route.Description != "" {
			ui.Text(c, route.Description).FontSize(12.5).TextColor(p.muted).FillWidth()
		}
		gwMetadata(c, p, "Priority", []string{fmt.Sprint(route.Priority)})
		gwMetadata(c, p, "Profiles", route.Profiles)
		gwMetadata(c, p, "Protocols", route.Protocols)
		gwMetadata(c, p, "Models", route.Models)
		if route.HasFallback() {
			caption(c, p, "Fallback candidates configured")
		}
		if len(route.Targets) == 0 {
			return
		}
		caption(c, p, "Targets in configuration order")
		for i, target := range route.Targets {
			ui.Row(c.Key(fmt.Sprintf("gw-target:%d", i))).FillWidth().Padding(8, 10).Gap(10).
				AlignItems(ui.Center).Radius(6).Background(p.text.Alpha(0.035)).Children(func() {
				ui.Text(c, fmt.Sprint(i+1)).Width(24).FontSize(11).Font(mono()).TextColor(p.faint)
				ui.Column(c).Grow(1).MinWidth(0).Gap(3).Children(func() {
					ui.Text(c, target.Model).FontSize(12.5).FontWeight(500).Font(mono()).TextColor(p.text).FillWidth()
					ui.Text(c, target.Plan).FontSize(11.5).TextColor(p.muted).FillWidth()
					gwMetadata(c, p, "Tiers", target.WhenTier)
				})
				ui.Column(c).Width(132).Gap(4).AlignItems(ui.End).Children(func() {
					ui.Text(c, fmt.Sprintf("Priority %d", target.Priority)).FontSize(11).TextColor(p.muted).SingleLine()
					if target.EndpointProtocol != "" {
						ui.Text(c, target.EndpointProtocol).FontSize(11).Font(mono()).TextColor(p.muted).SingleLine()
					}
					if !target.Enabled {
						badge(c, p, p.warning(), "Disabled")
					}
				})
			})
		}
	})
}

func gwMetadata(c *ui.Context, p *palette, label string, values []string) {
	if len(values) == 0 || (len(values) == 1 && values[0] == "") {
		return
	}
	ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Start).Children(func() {
		ui.Text(c, label).Width(62).Shrink(0).FontSize(11.5).FontWeight(500).TextColor(p.muted)
		ui.Text(c, strings.Join(values, " · ")).Grow(1).MinWidth(0).FontSize(11.5).Font(mono()).TextColor(p.text)
	})
}
