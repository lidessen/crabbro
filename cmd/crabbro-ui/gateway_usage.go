package main

import (
	"cmp"
	"fmt"
	"math"
	"slices"

	"github.com/egoist/mygo/ui"

	"github.com/lidessen/crabbro/pkg/api"
)

type gwUsagePlan struct {
	totals api.GatewayUsageBucket
	models []api.GatewayUsageBucket
}

func gwUsageByPlan(buckets []api.GatewayUsageBucket) []gwUsagePlan {
	var plans []gwUsagePlan
	indices := make(map[string]int)
	for _, bucket := range buckets {
		index, exists := indices[bucket.Plan]
		if !exists {
			index = len(plans)
			indices[bucket.Plan] = index
			plans = append(plans, gwUsagePlan{totals: api.GatewayUsageBucket{Plan: bucket.Plan}})
		}
		plan := &plans[index]
		plan.models = append(plan.models, bucket)
		plan.totals.Requests += bucket.Requests
		plan.totals.Errors += bucket.Errors
		plan.totals.Retries += bucket.Retries
		plan.totals.TotalTokens += bucket.TotalTokens
		plan.totals.InputTokens += bucket.InputTokens
		plan.totals.CacheReadTokens += bucket.CacheReadTokens
	}
	slices.SortFunc(plans, func(a, b gwUsagePlan) int {
		if order := cmp.Compare(b.totals.TotalTokens, a.totals.TotalTokens); order != 0 {
			return order
		}
		return cmp.Compare(a.totals.Plan, b.totals.Plan)
	})
	return plans
}

// gwUsageBreakdown keeps the ranking and model detail in view together on
// larger windows. At smaller widths, model detail opens under its plan.
func (a *app) gwUsageBreakdown(c *ui.Context, p *palette, buckets []api.GatewayUsageBucket) {
	plans := gwUsageByPlan(buckets)
	split := gwContentAreaWidth(c) >= 850
	selected := slices.IndexFunc(plans, func(plan gwUsagePlan) bool { return plan.key() == a.gwSelectedUsage })
	if split {
		selected = max(0, selected)
	}
	ranking := func() {
		panel(c.Key("gw-usage-ranking"), p).FillWidth().MinWidth(0).Children(func() {
			ui.Row(c).FillWidth().Padding(13, 14).Gap(8).AlignItems(ui.Center).Children(func() {
				ui.Text(c, "Plans").FontSize(15).FontWeight(600).TextColor(p.text).SingleLine()
				ui.Spacer(c)
				ui.Text(c, "Ranked by tokens").FontSize(11).TextColor(p.muted).SingleLine()
			})
			hairline(c, p)
			gwUsageRankingHeader(c, p)
			for i, plan := range plans {
				active := i == selected
				if gwUsageRankingRow(c, p, plan, plans[0].totals.TotalTokens, active, split) {
					if active && !split {
						a.gwSelectedUsage, selected = "", -1
					} else {
						a.gwSelectedUsage, selected = plan.key(), i
					}
				}
				if !split && i == selected {
					gwUsageInspector(c.Key("inline:"+plan.key()), p, plan, false)
				}
				if i < len(plans)-1 {
					hairline(c, p)
				}
			}
		})
	}
	if !split {
		ranking()
		return
	}
	ui.Grid(c).FillWidth().ColumnTracks(ui.Fr(3), ui.Fr(2)).Gap(12).AlignItems(ui.Start).Children(func() {
		ranking()
		panel(c.Key("gw-usage-inspector"), p).FillWidth().MinWidth(0).Children(func() {
			gwUsageInspector(c.Key(plans[selected].key()), p, plans[selected], true)
		})
	})
}

func (p gwUsagePlan) key() string { return "gw-usage-plan:" + p.totals.Plan }

func (p gwUsagePlan) name() string {
	if p.totals.Plan == "" {
		return "Unassigned"
	}
	return p.totals.Plan
}

// gwUsageAccessValue names each figure because the ranking button is an
// accessibility leaf and its visible columns are not exposed separately.
func gwUsageAccessValue(bucket api.GatewayUsageBucket) string {
	return fmt.Sprintf("%s tokens, %s requests, %s", gwCount(bucket.TotalTokens), gwCount(bucket.Requests), gwErrors(bucket.Errors))
}

const (
	gwUsageTokenWidth   = 111
	gwUsageRequestWidth = 66
	gwUsageCacheWidth   = 58
	gwUsageErrorsWidth  = 46
)

func gwUsageRankingHeader(c *ui.Context, p *palette) {
	ui.Row(c).FillWidth().Padding(7, 14).Gap(10).AlignItems(ui.Center).Background(p.text.Alpha(0.03)).Children(func() {
		ui.Text(c, "Plan").FontSize(11).FontWeight(500).TextColor(p.muted).Grow(1).MinWidth(0)
		for _, col := range []struct {
			label string
			width float32
		}{
			{"Tokens", gwUsageTokenWidth},
			{"Requests", gwUsageRequestWidth},
			{"Cache hit", gwUsageCacheWidth},
			{"Errors", gwUsageErrorsWidth},
		} {
			ui.Text(c, col.label).Width(col.width).Shrink(0).TextAlign(ui.End).FontSize(11).FontWeight(500).TextColor(p.muted).SingleLine()
		}
		ui.Box(c).Width(12).Shrink(0)
	})
}

func gwUsageRankingRow(c *ui.Context, p *palette, plan gwUsagePlan, maxTokens int64, active, split bool) bool {
	action, icon := "Show models for ", iconChevronRight
	if active && !split {
		action, icon = "Hide models for ", iconChevronDown
	}
	b := ui.ButtonBase(c.Key(plan.key())).Label(action+plan.name()).Value(gwUsageAccessValue(plan.totals)).Justify(ui.Start).
		FillWidth().MinWidth(0).Padding(9, 14).Gap(10).AlignItems(ui.Center)
	tone := p.teal()
	switch {
	case active:
		b.Background(tone.Alpha(0.10))
	case b.Hovered():
		b.Background(p.text.Alpha(0.055))
	default:
		tone = tone.Alpha(0.63)
	}
	b.Children(func() {
		ui.Column(c).Grow(1).MinWidth(0).Gap(5).Children(func() {
			ui.Text(c, plan.name()).FontSize(12).FontWeight(600).Font(mono()).TextColor(p.text).FillWidth()
			if plan.totals.Retries > 0 {
				ui.Text(c, gwRetries(plan.totals.Retries)).FontSize(11).TextColor(p.muted)
			}
			if maxTokens > 0 {
				pct := 100 * float32(float64(plan.totals.TotalTokens)/float64(maxTokens))
				gwProgress(c, p, pct, tone)
			}
		})
		gwUsageCell(c, p, gwCount(plan.totals.TotalTokens), gwUsageTokenWidth)
		gwUsageCell(c, p, gwCount(plan.totals.Requests), gwUsageRequestWidth)
		cache := "—"
		if denominator := plan.totals.InputTokens + plan.totals.CacheReadTokens; denominator > 0 {
			cache = fmt.Sprintf("%.0f%%", 100*float64(plan.totals.CacheReadTokens)/float64(denominator))
		}
		gwUsageCell(c, p, cache, gwUsageCacheWidth)
		errorTone := p.faint
		if plan.totals.Errors > 0 {
			errorTone = p.removed
		}
		gwUsageCell(c, p, gwCount(plan.totals.Errors), gwUsageErrorsWidth).TextColor(errorTone)
		ui.Icon(c, icon).FontSize(12).TextColor(p.faint).Shrink(0)
	})
	return b.Clicked()
}

func gwUsageCell(c *ui.Context, p *palette, value string, width float32) ui.Element {
	return ui.Text(c, value).Width(width).Shrink(0).TextAlign(ui.End).FontSize(11.5).Font(mono()).TextColor(p.text).SingleLine()
}

func gwUsageInspector(c *ui.Context, p *palette, plan gwUsagePlan, split bool) {
	body := ui.Column(c).FillWidth().MinWidth(0).Padding(14).Gap(10)
	if !split {
		body.Background(p.text.Alpha(0.025))
	}
	body.Children(func() {
		ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
			title := "Models"
			if split {
				title = plan.name()
			}
			ui.Text(c, title).FontSize(15).FontWeight(600).TextColor(p.text).Grow(1).MinWidth(0)
			tag(c, p, gwModelCount(len(plan.models)))
		})
		for _, model := range plan.models {
			hairline(c, p)
			ui.Column(c.Key("gw-usage-model:" + model.Model)).Role(ui.RoleRow).
				Label("Model " + model.Model).Value(gwUsageAccessValue(model)).FillWidth().Gap(4).Children(func() {
				ui.Text(c, model.Model).FontSize(12).FontWeight(600).Font(mono()).TextColor(p.text).FillWidth()
				detail := fmt.Sprintf("%s tokens · %s req · %s cache · %s TTFT · %s duration · %s tok/s",
					gwCount(model.TotalTokens), gwCount(model.Requests), gwCacheHit(model), gwMilliseconds(model.AvgTTFTMs), gwMilliseconds(model.AvgDurationMs), gwTokensPerSec(model.AvgTokensPerSec))
				ui.Text(c, detail).FontSize(11.5).TextColor(p.muted).FillWidth()
				if model.Errors > 0 {
					ui.Text(c, gwErrors(model.Errors)).FontSize(11).TextColor(p.removed)
				}
				if model.Retries > 0 {
					ui.Text(c, gwRetries(model.Retries)).FontSize(11).TextColor(p.muted)
				}
			})
		}
	})
}

func gwModelCount(count int) string {
	if count == 1 {
		return "1 model"
	}
	return fmt.Sprintf("%d models", count)
}

// gwUsageWindowFact is what the usage card can say about the range its kept
// numbers describe: whether that range is the one selected, and which the
// answer itself named. The selected range is view state and the answered
// range is store state, so both are passed rather than read again here.
type gwUsageWindowFact struct {
	selected string
	asked    string
	reported string
}

// unconfirmed says the selected range was requested but the answer did not
// name the window it covers, so the response itself cannot confirm the
// selection.
func (w gwUsageWindowFact) unconfirmed() bool {
	return w.selected == w.asked && w.reported == ""
}

// mismatch says the numbers are not confirmed as the selected range's totals:
// either the answer named another range, or the selected range was not the
// one requested.
func (w gwUsageWindowFact) mismatch() bool {
	return (w.reported != "" && w.reported != w.selected) || w.asked != w.selected
}

// described is the range to name when saying what the numbers cover: the
// range the answer named, else the one it was requested with.
func (w gwUsageWindowFact) described() string {
	if w.reported != "" {
		return w.reported
	}
	return w.asked
}

func (a *app) gwUsageCard(c *ui.Context, p *palette, st store) {
	usage := st.gwUsage
	answered := st.gwUsageFetch != gwUnknown
	hasTotals := answered && !(len(usage.Buckets) == 0 && st.gwUsageFetch == gwFresh && gwOffNow(st))
	pending := a.gwUsageRevision > st.gwUsageCompleted
	ui.Row(c.Key("gw:usage-header")).FillWidth().Gap(12).AlignItems(ui.Center).Children(func() {
		ui.Text(c, "Usage").FontSize(26).FontWeight(600).TextColor(p.text).SingleLine()
		ui.Spacer(c)
		prev := a.gwUsageWinIdx
		a.words(c, "gw-usage-win", &a.gwUsageWinIdx, "1h", "24h", "7d")
		if a.gwUsageWinIdx != prev {
			a.gwUsageRevision++
			pending = true
			a.mirrorView()
			a.nudge(a.search)
		}
		if !pending && st.gwUsageFetch == gwStale {
			gwStaleTag(c, p)
		}
	})
	panel(c.Key("gw:usage-summary"), p).FillWidth().Padding(16).Gap(10).Children(func() {
		selected := windowForIndex(a.gwUsageWinIdx)
		if pending {
			label := "Loading " + selected
			if hasTotals && usage.Window != "" && usage.Window != selected {
				label += " · Showing " + usage.Window
			}
			a.fact(c, p, "Range", label)
			if hasTotals && usage.Window != "" {
				gwUsageMetrics(c, p, usage.Totals)
			}
			return
		}
		win := gwUsageWindowFact{selected: selected, asked: st.gwUsageAsked, reported: usage.Window}
		mismatch, unconfirmed := win.mismatch(), win.unconfirmed()
		if !gwFreshnessNote(c, p, st.gwUsageFetch, "usage", "Usage unknown: crabbrod has not answered the usage request.") {
			return
		}
		switch {
		case mismatch && win.reported != "":
			// The answer named another range: say both rather than let one
			// range's totals wear another's label.
			ui.Text(c, fmt.Sprintf("Range mismatch: %s is selected, but these numbers are the last %s answer. They are not totals for the selected range.",
				selected, win.reported)).
				FontSize(11.5).Font(mono()).TextColor(p.warning()).FillWidth()
		case mismatch:
			// The selected range was never requested, and the answer did not
			// name the window it covers: neither side confirms the range.
			ui.Text(c, fmt.Sprintf("Range mismatch: %s is selected, while this answer came from a %s request and did not name the window it covers; it is not confirmed as totals for the selected range.",
				selected, win.asked)).
				FontSize(11.5).Font(mono()).TextColor(p.warning()).FillWidth()
		case unconfirmed:
			// The selected range was requested, but the response did not
			// name its own window, so agreement cannot be claimed.
			ui.Text(c, fmt.Sprintf("Range unconfirmed: %s was selected and requested, but the response did not name the window it covers.",
				selected)).
				FontSize(11.5).Font(mono()).TextColor(p.warning()).FillWidth()
		default:
			rangeLabel := fmt.Sprintf("%s (as answered)", selected)
			if !usage.Since.IsZero() && !usage.Until.IsZero() {
				const dateTime = "Jan 2, 15:04"
				rangeLabel = usage.Since.Local().Format(dateTime) + " – " + usage.Until.Local().Format(dateTime)
			}
			ui.Text(c, rangeLabel).FontSize(11.5).TextColor(p.muted).FillWidth()
		}
		if hasTotals {
			gwUsageMetrics(c, p, usage.Totals)
		}
		if len(usage.Buckets) == 0 {
			gwEmptyAnswer(c, p, st, st.gwUsageFetch,
				"No usage reported: the gateway is off, and this endpoint answers empty whatever the ledger holds. Whether any usage is recorded is not known from here.",
				"No usage buckets in the kept answer: that empty list is a stale kept answer and was not freshly observed while the gateway is off, so whether any usage is recorded is not known from here.", func() {
					switch {
					case unconfirmed:
						ui.Text(c, "No usage buckets in this answer; the window it covers was not named in the response, and zero buckets does not prove none are recorded elsewhere.").
							FontSize(13).TextColor(p.muted).FillWidth()
					case mismatch:
						ui.Text(c, fmt.Sprintf("No usage buckets in the %s answer; whether the selected %s range has any is not known yet.",
							win.described(), selected)).FontSize(13).TextColor(p.muted).FillWidth()
					default:
						ui.Text(c, fmt.Sprintf("No gateway usage buckets in the answered %s range; zero buckets does not prove no usage was recorded elsewhere.",
							win.described())).FontSize(13).TextColor(p.muted).FillWidth()
						gwOffCaveat(c, p)
					}
				})
			if gwOffNow(st) {
				if st.gwUsageFetch == gwFresh && usage.Window == "" {
					ui.Text(c, "The off answer did not name the range it covers.").
						FontSize(11.5).TextColor(p.faint).FillWidth()
				}
			}
			return
		}
	})
	if answered && len(usage.Buckets) > 0 && (!pending || usage.Window != "") {
		a.gwUsageBreakdown(c, p, usage.Buckets)
	}
}

func gwUsageMetrics(c *ui.Context, p *palette, total api.GatewayUsageBucket) {
	errorTone := p.faint
	if total.Errors > 0 {
		errorTone = p.removed
	}
	requestDetail := gwErrors(total.Errors)
	if total.Retries > 0 {
		requestDetail += " · " + gwRetries(total.Retries)
	}
	ui.Grid(c).FillWidth().Columns(gwGridColumns(c, 150, 5)).Gap(8).AlignItems(ui.Stretch).Children(func() {
		gwUsageMetric(c, p, "Requests", gwCount(total.Requests), requestDetail, errorTone)
		gwUsageMetric(c, p, "Tokens", gwCount(total.TotalTokens), "", p.faint)
		gwUsageMetric(c, p, "Cache hit", gwCacheHit(total), "", p.faint)
		gwUsageMetric(c, p, "Avg. TTFT", gwMilliseconds(total.AvgTTFTMs), "", p.faint)
		gwUsageMetric(c, p, "Avg. tok/s", gwTokensPerSec(total.AvgTokensPerSec), "", p.faint)
	})
	ui.Row(c).FillWidth().Gap(8).Wrap().Children(func() {
		ui.Text(c, fmt.Sprintf("%s input · %s output · %s cache read", gwCount(total.InputTokens),
			gwCount(total.OutputTokens), gwCount(total.CacheReadTokens))).FontSize(11.5).TextColor(p.muted)
		if total.AvgDurationMs > 0 {
			ui.Text(c, "·  Avg. duration "+gwMilliseconds(total.AvgDurationMs)).FontSize(11.5).TextColor(p.muted)
		}
	})
}

func gwUsageMetric(c *ui.Context, p *palette, label, value, detail string, detailTone ui.Color) {
	ui.Column(c).MinWidth(0).Padding(8, 4).Gap(4).Children(func() {
		ui.Text(c, label).FontSize(11.5).FontWeight(500).TextColor(p.muted).FillWidth()
		ui.Text(c, value).FontSize(17).FontWeight(600).Font(mono()).TextColor(p.text).FillWidth()
		if detail != "" {
			ui.Text(c, detail).FontSize(11).TextColor(detailTone).FillWidth()
		}
	})
}

func gwCount(n int64) string {
	digits := fmt.Sprint(n)
	start := 0
	if n < 0 {
		start = 1
	}
	for i := len(digits) - 3; i > start; i -= 3 {
		digits = digits[:i] + "," + digits[i:]
	}
	return digits
}

func gwErrors(count int64) string {
	if count == 1 {
		return "1 error"
	}
	return gwCount(count) + " errors"
}

func gwRetries(count int64) string {
	if count == 1 {
		return "1 retry"
	}
	return gwCount(count) + " retries"
}

func gwMilliseconds(ms float64) string {
	if ms <= 0 {
		return "—"
	}
	return fmt.Sprintf("%s ms", gwCount(int64(math.Round(ms))))
}

func gwCacheHit(bucket api.GatewayUsageBucket) string {
	if bucket.TotalTokens == 0 {
		return "—"
	}
	return fmt.Sprintf("%.0f%%", bucket.CacheHitRatio*100)
}
