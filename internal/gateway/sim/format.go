package sim

import (
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"
)

// FormatScorecard writes a human-readable scorecard summary to w.
func FormatScorecard(w io.Writer, s *Scorecard) {
	if s == nil {
		return
	}
	fmt.Fprintf(w, "Gateway Policy Simulation Scorecard\n")
	fmt.Fprintf(w, "  Config:   %s\n", s.ConfigDir)
	fmt.Fprintf(w, "  Source:   %s\n", s.Source)
	if s.Window != "" {
		fmt.Fprintf(w, "  Window:   %s (%s .. %s)\n", s.Window, s.Since.Format(time.RFC3339), s.Until.Format(time.RFC3339))
	}
	reqLine := fmt.Sprintf("  Requests: %d total | %d ok | %d sim-502 | %d sim-429 | %d other | %d retries",
		s.TotalRequests, s.SucceededRequests, s.Simulated502s, s.RateLimited429s, s.OtherErrors, s.Retries)
	if s.HistoricalUnmatched > 0 {
		reqLine += fmt.Sprintf(" | %d historical-unmatched", s.HistoricalUnmatched)
	}
	fmt.Fprintln(w, reqLine+"\n")

	fmt.Fprintln(w, "Route x Plan Traffic Split")
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "  ROUTE\tPLAN\tREQUESTS\tSHARE\tTOKENS\tEST USD")
	for _, c := range s.RoutePlanMatrix {
		fmt.Fprintf(tw, "  %s\t%s\t%d\t%.1f%%\t%d\t$%.2f\n", c.Route, c.Plan, c.Requests, c.SharePct, c.Tokens, c.USD)
	}
	_ = tw.Flush()

	fmt.Fprintln(w, "\nSpeed & Latency (post-TTFT tok/s, turn duration = ttft + gen_tokens/tok_s)")
	tw = tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "  CLASS\tREQUESTS\tEFF TOK/S\tTTFT P50\tTTFT P90\tLAT P50\tLAT P90")
	printLatRow := func(label string, l LatencySummary) {
		fmt.Fprintf(tw, "  %s\t%d\t%.1f\t%.0fms\t%.0fms\t%.0fms\t%.0fms\n",
			label, l.Requests, l.EffectiveTokPerSec, l.TTFTP50Ms, l.TTFTP90Ms, l.LatencyP50Ms, l.LatencyP90Ms)
	}
	printLatRow("foreground", s.SpeedLatency.Foreground)
	printLatRow(":background", s.SpeedLatency.Background)
	printLatRow("overall", s.SpeedLatency.Overall)
	_ = tw.Flush()

	fmt.Fprintln(w, "\nPolicy & Risk Metrics")
	fmt.Fprintf(w, "  Pay-per-token leakage:    $%.2f (%d reqs, %.1f%% of ok; total est $%.2f)\n",
		s.PayPerTokenLeakageUSD, s.PayPerTokenRequests, s.PayPerTokenSharePct, s.TotalEstimatedUSD)
	fmt.Fprintf(w, "  Emergency fallback reqs:  %d\n", s.EmergencyFallbackRequests)
	fmt.Fprintf(w, "  Floor breaches:           %d\n", s.FloorBreaches)
	fmt.Fprintf(w, "  Hot-cache break rate:     %.1f%% (%d / %d warm-eligible)\n",
		s.HotCacheBreakRatePct, s.HotCacheBreaks, s.HotCacheEligible)
	if len(s.ExpiringWindows) > 0 {
		fmt.Fprintf(w, "  Expiring-quota waste:     %.1f%% (%d windows)\n",
			s.ExpiringQuotaWasteRatePct, len(s.ExpiringWindows))
	} else {
		fmt.Fprintf(w, "  Expiring-quota waste:     n/a (no expiring scheduled windows observed)\n")
	}

	fmt.Fprintln(w, "\nRoute Availability")
	tw = tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "  ROUTE\tPRI\tREQS\tAVAIL\t502\t429\tOTHER\tFLOOR BREACH")
	for _, r := range s.RouteAvailability {
		fmt.Fprintf(tw, "  %s\t%d\t%d\t%.1f%%\t%d\t%d\t%d\t%d\n",
			r.RouteID, r.Priority, r.Requests, r.AvailabilityPct, r.Failed502, r.Failed429, r.OtherErrors, r.FloorBreaches)
	}
	_ = tw.Flush()

	if len(s.PlanQuotaBounds) > 0 {
		bounded, unbounded := 0, 0
		for _, pb := range s.PlanQuotaBounds {
			if pb.Bounded {
				bounded++
			} else {
				unbounded++
			}
		}
		fmt.Fprintf(w, "\nQuota Capacity Bounds (%d bounded | %d unbounded)\n", bounded, unbounded)
		tw = tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "  PLAN\tSTATE\tSOURCE\tLIMITS")
		for _, pb := range s.PlanQuotaBounds {
			state := "unbounded"
			if pb.Bounded {
				state = "bounded"
			}
			limits := formatQuotaWindowBounds(pb.Windows, pb.Note)
			fmt.Fprintf(tw, "  %s\t%s\t%s\t%s\n", pb.Plan, state, pb.Source, limits)
		}
		_ = tw.Flush()
	}

	if len(s.Notes) > 0 {
		fmt.Fprintln(w, "\nNotes")
		for _, n := range s.Notes {
			fmt.Fprintf(w, "  - %s\n", n)
		}
	}
}

func formatQuotaWindowBounds(ws []QuotaWindowBound, note string) string {
	if len(ws) == 0 {
		if note != "" {
			return note
		}
		return "none"
	}
	parts := make([]string, 0, len(ws))
	for _, w := range ws {
		var caps []string
		if w.MaxUSD > 0 {
			caps = append(caps, fmt.Sprintf("$%.2f", w.MaxUSD))
		}
		if w.MaxTokens > 0 {
			caps = append(caps, fmt.Sprintf("%d tok", w.MaxTokens))
		}
		if w.MaxRequests > 0 {
			caps = append(caps, fmt.Sprintf("%d req", w.MaxRequests))
		}
		if len(caps) == 0 {
			parts = append(parts, w.Name)
		} else {
			parts = append(parts, fmt.Sprintf("%s (%s)", w.Name, strings.Join(caps, ", ")))
		}
	}
	out := strings.Join(parts, ", ")
	if note != "" {
		out += " [" + note + "]"
	}
	return out
}

// FormatCompare writes a side-by-side baseline vs candidate comparison report.
func FormatCompare(w io.Writer, r *CompareReport) {
	if r == nil {
		return
	}
	fmt.Fprintf(w, "Gateway Policy Simulation A/B Comparison\n")
	fmt.Fprintf(w, "  Baseline:  %s\n", r.Baseline.ConfigDir)
	fmt.Fprintf(w, "  Candidate: %s\n", r.Candidate.ConfigDir)
	fmt.Fprintf(w, "  Source:    %s (%d requests)\n\n", r.Baseline.Source, r.Baseline.TotalRequests)

	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "  METRIC\tBASELINE\tCANDIDATE\tDELTA")
	fmt.Fprintf(tw, "  FG eff tok/s\t%.1f\t%.1f\t%+.1f\n", r.Baseline.SpeedLatency.Foreground.EffectiveTokPerSec, r.Candidate.SpeedLatency.Foreground.EffectiveTokPerSec, r.Delta.FGTokPerSecDelta)
	fmt.Fprintf(tw, "  FG TTFT p50\t%.0fms\t%.0fms\t%+.0fms\n", r.Baseline.SpeedLatency.Foreground.TTFTP50Ms, r.Candidate.SpeedLatency.Foreground.TTFTP50Ms, r.Delta.FGTTFTP50DeltaMs)
	fmt.Fprintf(tw, "  FG latency p50\t%.0fms\t%.0fms\t%+.0fms\n", r.Baseline.SpeedLatency.Foreground.LatencyP50Ms, r.Candidate.SpeedLatency.Foreground.LatencyP50Ms, r.Delta.FGLatencyP50DeltaMs)
	fmt.Fprintf(tw, "  FG latency p90\t%.0fms\t%.0fms\t%+.0fms\n", r.Baseline.SpeedLatency.Foreground.LatencyP90Ms, r.Candidate.SpeedLatency.Foreground.LatencyP90Ms, r.Delta.FGLatencyP90DeltaMs)
	fmt.Fprintf(tw, "  BG eff tok/s\t%.1f\t%.1f\t%+.1f\n", r.Baseline.SpeedLatency.Background.EffectiveTokPerSec, r.Candidate.SpeedLatency.Background.EffectiveTokPerSec, r.Delta.BGTokPerSecDelta)
	fmt.Fprintf(tw, "  BG latency p50\t%.0fms\t%.0fms\t%+.0fms\n", r.Baseline.SpeedLatency.Background.LatencyP50Ms, r.Candidate.SpeedLatency.Background.LatencyP50Ms, r.Delta.BGLatencyP50DeltaMs)
	fmt.Fprintf(tw, "  Pay-per-token USD\t$%.2f\t$%.2f\t$%+.2f\n", r.Baseline.PayPerTokenLeakageUSD, r.Candidate.PayPerTokenLeakageUSD, r.Delta.PayPerTokenLeakageUSD)
	fmt.Fprintf(tw, "  Pay-per-token share\t%.1f%%\t%.1f%%\t%+.1f%%\n", r.Baseline.PayPerTokenSharePct, r.Candidate.PayPerTokenSharePct, r.Delta.PayPerTokenSharePctDelta)
	fmt.Fprintf(tw, "  Simulated 502s\t%d\t%d\t%+d\n", r.Baseline.Simulated502s, r.Candidate.Simulated502s, r.Delta.Simulated502Delta)
	fmt.Fprintf(tw, "  Rate-limited 429s\t%d\t%d\t%+d\n", r.Baseline.RateLimited429s, r.Candidate.RateLimited429s, r.Delta.RateLimited429Delta)
	fmt.Fprintf(tw, "  Floor breaches\t%d\t%d\t%+d\n", r.Baseline.FloorBreaches, r.Candidate.FloorBreaches, r.Delta.FloorBreachesDelta)
	fmt.Fprintf(tw, "  Hot-cache break rate\t%.1f%%\t%.1f%%\t%+.1f%%\n", r.Baseline.HotCacheBreakRatePct, r.Candidate.HotCacheBreakRatePct, r.Delta.HotCacheBreakRatePctDelta)
	fmt.Fprintf(tw, "  Expiring-quota waste\t%.1f%%\t%.1f%%\t%+.1f%%\n", r.Baseline.ExpiringQuotaWasteRatePct, r.Candidate.ExpiringQuotaWasteRatePct, r.Delta.ExpiringWastePctDelta)
	_ = tw.Flush()

	if len(r.Delta.RoutePlanDeltas) > 0 {
		fmt.Fprintln(w, "\nRoute x Plan Traffic Shift")
		tw = tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "  ROUTE\tPLAN\tBASE\tCAND\tDELTA\tSHARE DELTA")
		for _, d := range r.Delta.RoutePlanDeltas {
			fmt.Fprintf(tw, "  %s\t%s\t%d (%.1f%%)\t%d (%.1f%%)\t%+d\t%+.1f%%\n",
				d.Route, d.Plan, d.BaselineRequests, d.BaselineSharePct, d.CandidateRequests, d.CandidateSharePct, d.DeltaRequests, d.DeltaSharePct)
		}
		_ = tw.Flush()
	}
}
