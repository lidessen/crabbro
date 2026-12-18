package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/lidessen/crabbro/internal/shared"
)

func cmdGateway(cfg *clientConfig, args []string) error {
	if len(args) < 1 {
		return fmt.Errorf("usage: crabbro gateway <start|stop|status|plans|providers|auth|routes|quotas|usage|why|cooldown-clear|preview|reload|client-env|offload>")
	}
	switch args[0] {
	case "help", "--help", "-h":
		fmt.Println("usage: crabbro gateway <start|stop|status|plans|providers|auth|routes|quotas|usage|why|cooldown-clear|preview|reload|client-env|offload>")
		return nil
	case "offload":
		return gatewayOffload(cfg, args[1:])
	case "client-env":
		return gatewayClientEnv(cfg, args[1:])
	case "providers":
		return gatewayProvidersCmd(cfg, args[1:], os.Stdout)
	case "auth":
		return gatewayAuth(cfg, args[1:])
	case "start", "stop":
		fs := flag.NewFlagSet("gateway "+args[0], flag.ContinueOnError)
		pretty := fs.Bool("pretty", false, "Human-readable output")
		var addr *string
		if args[0] == "start" {
			addr = fs.String("addr", "", "Gateway listen address")
		}
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if fs.NArg() != 0 {
			return fmt.Errorf("unexpected arguments: %s", strings.Join(fs.Args(), " "))
		}
		var body io.Reader
		if addr != nil {
			encoded, err := json.Marshal(struct {
				ListenAddr string `json:"listenAddr"`
			}{ListenAddr: *addr})
			if err != nil {
				return err
			}
			body = bytes.NewReader(encoded)
		}
		path := "/v1/gateway/" + args[0]
		if !*pretty {
			return printAPI(cfg, http.MethodPost, path, body)
		}
		raw, err := gatewayFetch(cfg, http.MethodPost, path, body)
		if err != nil {
			return err
		}
		renderGatewayStatus(raw)
		return nil
	case "status":
		return gatewayGetJSON(cfg, args[1:], "/v1/gateway/status", renderGatewayStatus)
	case "plans":
		return gatewayPlansJSON(cfg, args[1:], func(raw []byte) {
			var out shared.GatewayPlanListResponse
			if json.Unmarshal(raw, &out) != nil {
				fmt.Println(string(raw))
				return
			}
			if len(out.Plans) == 0 {
				fmt.Println("no gateway plans configured")
				return
			}
			for _, p := range out.Plans {
				health := "healthy"
				if !p.Healthy {
					health = "unhealthy"
				}
				if p.CooldownUntil != nil && !p.Healthy {
					if p.CooldownUntil.After(time.Now()) {
						health = fmt.Sprintf("cooling(%s, %s remaining)", p.CooldownScope, time.Until(*p.CooldownUntil).Round(time.Second))
					} else {
						// The reported cooldown already closed: the snapshot
						// is older than its own cooldown, so say that
						// instead of implying a still-open window.
						health = fmt.Sprintf("unhealthy (cooldown ended %s ago as last reported; state not refreshed)",
							time.Since(*p.CooldownUntil).Round(time.Second))
					}
				}
				sec := "missing"
				if p.HasSecret {
					sec = "set"
				}
				direct := "off"
				if p.DirectEnabled {
					direct = "on"
				}
				if len(p.DirectProfiles) > 0 {
					direct += " (profiles: " + strings.Join(p.DirectProfiles, ",") + ")"
				}
				fmt.Printf("%-18s enabled=%t secret=%-7s health=%-24s endpoints=%s models=%s\n",
					p.ID, p.Enabled, sec, health, strings.Join(p.Endpoints, ","), strings.Join(p.Models, ","))
				if p.LastError != "" {
					label := "current error"
					if p.CooldownUntil != nil && !p.CooldownUntil.IsZero() && !p.CooldownUntil.After(time.Now()) {
						label = "last reported error (state not refreshed)"
					}
					fmt.Printf("  %s: %s\n", label, p.LastError)
				}
				if p.HistoricalLastError != "" {
					fmt.Printf("  historical error: %s (time & model not reported)\n", p.HistoricalLastError)
				}
				fmt.Printf("  direct: %s\n", direct)
				if ar := p.AutoReset; ar != nil {
					horizon := ar.ExpiringWithin
					if horizon == "" {
						horizon = "any"
					}
					interval := ar.MinInterval
					if interval == "" {
						interval = "5m"
					}
					fmt.Printf("  autoReset: on scopes=%s expiringWithin=%s minInterval=%s\n",
						strings.Join(ar.Scopes, ","), horizon, interval)
				}
				if q := p.RemoteQuota; q != nil {
					fmt.Printf("  remote balance=%s resets=%d source=%s stale=%t", q.Balance, q.ResetsRemaining, q.SyncSource, q.Stale)
					if q.SoonestResetExpiry != nil {
						fmt.Printf(" expires=%s", q.SoonestResetExpiry.Format(time.RFC3339))
					}
					fmt.Println()
					for _, w := range q.Windows {
						if w.UsagePct != nil {
							fmt.Printf("  remote window %s used=%.0f%%\n", w.Name, *w.UsagePct)
						} else if w.Note != "" {
							fmt.Printf("  remote window %s %s\n", w.Name, w.Note)
						}
					}
				}
				for _, w := range p.Windows {
					fmt.Printf("  window %-8s (%s %s) tokens=%d/%d requests=%d/%d remaining=%.0f%% surplus=%+.2f source=%s\n",
						w.Name, w.Duration, w.Mode, w.UsedTokens, w.MaxTokens, w.UsedRequests, w.MaxRequests,
						w.RemainingRatio*100, w.Surplus, w.Source)
				}
				for _, n := range p.Nav {
					fmt.Printf("  nav %-20s congestion=%-9s eta=%.1fs queue=%.1fs toll=%.1fs incident=%.1fs total=%.1fs\n",
						n.Model, n.Congestion, n.BaseETASec, n.QueueSec, n.QuotaTollSec, n.IncidentSec, n.TotalCostSec)
				}
			}
		})
	case "routes":
		return gatewayGetJSON(cfg, args[1:], "/v1/gateway/routes", func(raw []byte) {
			var out shared.GatewayRouteListResponse
			if json.Unmarshal(raw, &out) != nil {
				fmt.Println(string(raw))
				return
			}
			if len(out.Routes) == 0 {
				fmt.Println("no gateway routes configured")
				return
			}
			for _, rt := range out.Routes {
				var tgts []string
				for _, t := range rt.Targets {
					tgts = append(tgts, t.Plan+"/"+t.Model)
				}
				fmt.Printf("%-18s family=%-10s preset=%-16s enabled=%t models=%v targets=%s\n",
					rt.ID, rt.Family, rt.Preset, rt.Enabled, rt.Models, strings.Join(tgts, ", "))
			}
		})
	case "quotas":
		return gatewayQuotas(cfg, args[1:])
	case "why":
		return gatewayWhy(cfg, args[1:])
	case "usage":
		fs := flag.NewFlagSet("gateway usage", flag.ContinueOnError)
		window := fs.String("window", "24h", "Rolling duration window (e.g. 1h, 24h, 7d)")
		plan := fs.String("plan", "", "Filter by plan ID")
		pretty := fs.Bool("pretty", false, "Human-readable output")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		q := url.Values{}
		q.Set("window", *window)
		if *plan != "" {
			q.Set("plan", *plan)
		}
		path := "/v1/gateway/usage?" + q.Encode()
		if !*pretty {
			return printAPI(cfg, http.MethodGet, path, nil)
		}
		raw, err := gatewayFetch(cfg, http.MethodGet, path, nil)
		if err != nil {
			return err
		}
		var out shared.GatewayUsageResponse
		if json.Unmarshal(raw, &out) != nil {
			fmt.Println(string(raw))
			return nil
		}
		fmt.Printf("window=%s total_requests=%d errors=%d retries=%d total_tokens=%d in=%d out=%d cache_read=%d avg_ttft=%.0fms avg_duration=%.0fms avg_tok_per_sec=%s\n",
			out.Window, out.Totals.Requests, out.Totals.Errors, out.Totals.Retries, out.Totals.TotalTokens,
			out.Totals.InputTokens, out.Totals.OutputTokens, out.Totals.CacheReadTokens, out.Totals.AvgTTFTMs, out.Totals.AvgDurationMs, gatewayTokensPerSec(out.Totals.AvgTokensPerSec))
		for _, b := range out.Buckets {
			fmt.Printf("  %-18s %-24s requests=%d errors=%d retries=%d tokens=%d hit=%.0f%% ttft=%.0fms duration=%.0fms tok_per_sec=%s\n",
				b.Plan, b.Model, b.Requests, b.Errors, b.Retries, b.TotalTokens, b.CacheHitRatio*100, b.AvgTTFTMs, b.AvgDurationMs, gatewayTokensPerSec(b.AvgTokensPerSec))
		}
		return nil
	case "cooldown-clear":
		if len(args) < 2 {
			return fmt.Errorf("usage: crabbro gateway cooldown-clear <plan>")
		}
		path := "/v1/gateway/plans/" + url.PathEscape(args[1]) + "/reset-cooldown"
		return printAPI(cfg, http.MethodPost, path, nil)
	case "preview":
		fs := flag.NewFlagSet("gateway preview", flag.ContinueOnError)
		profile := fs.String("profile", "", "Profile name")
		proto := fs.String("protocol", "anthropic", "Ingress protocol (openai-chat|openai-responses|anthropic|gemini|typesafe-jev|openai-decisions)")
		model := fs.String("model", "", "Requested model name")
		tokens := fs.Int("tokens", 0, "Estimated input tokens")
		turnPhase := fs.String("turn-phase", "", "Turn phase override")
		sessionKey := fs.String("session-key", "", "Session affinity key")
		tools := fs.Bool("tools", false, "Request includes tool declarations")
		operation := fs.String("operation", "", "Ingress operation, for example count_tokens")
		webSearch := fs.Bool("web-search", false, "Request requires native Anthropic Web Search")
		vision := fs.Bool("vision", false, "Request includes image parts")
		thinking := fs.Bool("thinking", false, "Request enables extended thinking")
		pretty := fs.Bool("pretty", false, "Human-readable output")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if *model == "" {
			return fmt.Errorf("--model is required for gateway preview")
		}
		body, _ := json.Marshal(shared.GatewayPreviewRequest{
			Profile:              *profile,
			Protocol:             *proto,
			Operation:            *operation,
			Model:                *model,
			EstimatedInputTokens: *tokens,
			TurnPhase:            *turnPhase,
			SessionKey:           *sessionKey,
			Tools:                *tools,
			WebSearch:            *webSearch,
			Vision:               *vision,
			Thinking:             *thinking,
		})
		if !*pretty {
			return printAPI(cfg, http.MethodPost, "/v1/gateway/preview", bytes.NewReader(body))
		}
		raw, err := gatewayFetch(cfg, http.MethodPost, "/v1/gateway/preview", bytes.NewReader(body))
		if err != nil {
			return err
		}
		var out shared.GatewayPreviewResponse
		if json.Unmarshal(raw, &out) != nil {
			fmt.Println(string(raw))
			return nil
		}
		fmt.Printf("matched=%t route=%s family=%s chosen=%s error=%s\n", out.Matched, out.RouteID, out.Family, out.Chosen, out.Error)
		if out.Decision != nil {
			fmt.Printf("  resolution=%s\n", out.Decision.Resolution)
			for _, c := range out.Decision.Candidates {
				fmt.Printf("  %-18s model=%-22s protocol=%-14s eligible=%t total=%.3f (Q=%.2f C=%.2f continuity=%.2f U=%.2f P=%.2f W=%.2f H=%.2f) %s\n",
					c.Plan, c.Model, c.Protocol, c.Eligible, c.Scores.Total,
					c.Scores.Quality, c.Scores.Cache, c.Scores.Continuity, c.Scores.Quota, c.Scores.Protocol, c.Scores.Weight, c.Scores.Health, c.RejectReason)
			}
		}
		return nil
	case "reload":
		return printAPI(cfg, http.MethodPost, "/v1/gateway/reload", nil)
	default:
		return fmt.Errorf("unknown gateway subcommand: %s", args[0])
	}
}

type gatewaySIWCStatusEntry struct {
	PlanID     string `json:"planId"`
	SessionRef string `json:"sessionRef"`
	HostIDRef  string `json:"hostIdRef"`
	Healthy    bool   `json:"healthy"`
}

func gatewaySIWCStatus(cfg *clientConfig, args []string) error {
	fs := flag.NewFlagSet("gateway auth status", flag.ContinueOnError)
	pretty := fs.Bool("pretty", false, "Human-readable output")
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return nil
		}
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("usage: crabbro gateway auth status [--pretty]")
	}
	resp, err := gatewayAuthRequest(cfg, http.MethodGet, "/v1/gateway/plans", nil)
	if err != nil {
		return fmt.Errorf("fetch gateway plans: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return fmt.Errorf("fetch gateway plans: HTTP %d", resp.StatusCode)
	}
	return renderGatewaySIWCStatus(os.Stdout, resp.Body, *pretty)
}

func renderGatewaySIWCStatus(w io.Writer, body io.Reader, pretty bool) error {
	var out struct {
		Plans *[]struct {
			ID      string          `json:"id"`
			Healthy bool            `json:"healthy"`
			SIWC    json.RawMessage `json:"siwc"`
		} `json:"plans"`
	}
	if err := json.NewDecoder(body).Decode(&out); err != nil || out.Plans == nil {
		return fmt.Errorf("invalid gateway plans response")
	}
	entries := make([]gatewaySIWCStatusEntry, 0)
	for _, p := range *out.Plans {
		// The server must explicitly report null for non-SIWC plans. Missing
		// metadata cannot distinguish an older daemon from a non-SIWC plan.
		if len(p.SIWC) == 0 {
			return fmt.Errorf("gateway plans response does not include SIWC metadata; daemon update required")
		}
		if string(p.SIWC) == "null" {
			continue
		}
		var refs struct {
			SessionRef string `json:"sessionRef"`
			HostIDRef  string `json:"hostIdRef"`
		}
		if err := json.Unmarshal(p.SIWC, &refs); err != nil || p.ID == "" || refs.SessionRef == "" || refs.HostIDRef == "" {
			return fmt.Errorf("invalid SIWC metadata in gateway plans response")
		}
		entries = append(entries, gatewaySIWCStatusEntry{p.ID, refs.SessionRef, refs.HostIDRef, p.Healthy})
	}
	if pretty {
		if len(entries) == 0 {
			_, err := fmt.Fprintln(w, "no SIWC plans configured")
			return err
		}
		for _, p := range entries {
			if _, err := fmt.Fprintf(w, "planId=%s sessionRef=%s hostIdRef=%s healthy=%t\n", p.PlanID, p.SessionRef, p.HostIDRef, p.Healthy); err != nil {
				return err
			}
		}
		return nil
	}
	return json.NewEncoder(w).Encode(entries)
}

func gatewayWhy(cfg *clientConfig, args []string) error {
	if len(args) != 1 || args[0] == "" || strings.HasPrefix(args[0], "-") {
		return fmt.Errorf("usage: crabbro gateway why <request-id>")
	}
	raw, err := gatewayFetch(cfg, http.MethodGet, "/v1/requests/"+url.PathEscape(args[0]), nil)
	if err != nil {
		return err
	}
	var detail shared.RequestDetailResponse
	if err := json.Unmarshal(raw, &detail); err != nil {
		return fmt.Errorf("decode request: %w", err)
	}
	trace := detail.Request.Gateway
	if trace == nil {
		return fmt.Errorf("request has no gateway trace")
	}
	var plans shared.GatewayPlanListResponse
	planRaw, planErr := gatewayFetch(cfg, http.MethodGet, "/v1/gateway/plans", nil)
	if planErr == nil {
		planErr = json.Unmarshal(planRaw, &plans)
	}
	printGatewayWhy(os.Stdout, trace, plans.Plans, planErr)
	return nil
}

func printGatewayWhy(w io.Writer, trace *shared.GatewayTrace, plans []shared.GatewayPlanStatus, planErr error) {
	fmt.Fprintf(w, "profile=%s route=%s chosen=%s/%s protocol=%s\n", trace.Profile, trace.RouteID, trace.ChosenPlan, trace.ChosenModel, trace.UpstreamProtocol)
	if trace.RouteDecision == nil || len(trace.RouteDecision.Candidates) == 0 {
		fmt.Fprintln(w, "scores: not recorded")
	} else {
		fmt.Fprintf(w, "resolution=%s\n", trace.RouteDecision.Resolution)
		for _, c := range trace.RouteDecision.Candidates {
			fmt.Fprintf(w, "  candidate=%s/%s eligible=%t quality=%.3f cache=%.3f quota=%.3f total=%.3f continuity=%.3f reason=%s\n", c.Plan, c.Model, c.Eligible, c.Scores.Quality, c.Scores.Cache, c.Scores.Quota, c.Scores.Total, c.Scores.Continuity, c.RejectReason)
			if n := c.Nav; n != nil {
				fmt.Fprintf(w, "    nav profile=%s congestion=%s eta=%.1fs queue=%.1fs quota_toll=%.1fs incident=%.1fs cache=%.1fs tier_guard=%.1fs total_cost=%.1fs\n",
					n.Profile, n.Congestion, n.BaseETASec, n.QueueSec, n.QuotaTollSec, n.IncidentSec, n.CacheSavingSec, n.TierGuardSec, n.TotalCostSec)
			}
		}
	}
	if len(trace.Attempts) == 0 {
		fmt.Fprintln(w, "attempts: not recorded")
	} else {
		for i, a := range trace.Attempts {
			fmt.Fprintf(w, "  attempt=%d target=%s/%s status=%d error=%s reason=%s cooldown_applied=%s\n", i+1, a.Plan, a.Model, a.Status, a.ErrorKind, a.ErrorMessage, a.CooldownApplied)
		}
	}
	fmt.Fprintln(w, "peek-failover: origin not recorded; see attempt errors above")
	if planErr != nil {
		fmt.Fprintf(w, "current cooldown/coupon state: unavailable (%s)\n", planErr)
		return
	}
	fmt.Fprintln(w, "current cooldown/coupon state (not a historical snapshot):")
	relevant := map[string]bool{trace.ChosenPlan: true}
	for _, a := range trace.Attempts {
		relevant[a.Plan] = true
	}
	found := 0
	for _, p := range plans {
		if !relevant[p.ID] {
			continue
		}
		found++
		until := "none reported"
		if p.CooldownUntil != nil {
			until = p.CooldownUntil.Format(time.RFC3339)
		}
		coupon := "unknown"
		if p.RemoteQuota != nil {
			coupon = fmt.Sprintf("%d (stale=%t)", p.RemoteQuota.ResetsRemaining, p.RemoteQuota.Stale)
		}
		fmt.Fprintf(w, "  plan=%s healthy=%t cooldown_until=%s scope=%s coupons=%s\n", p.ID, p.Healthy, until, p.CooldownScope, coupon)
	}
	if found == 0 {
		fmt.Fprintln(w, "  no matching plans reported")
	}
}

// reorderFlags moves flag tokens ahead of positional arguments so invocations
// like `gateway quotas reset zcode --scope fiveHour` parse the same way as
// `gateway quotas reset --scope fiveHour zcode`.
func reorderFlags(fs *flag.FlagSet, args []string) []string {
	boolFlags := map[string]bool{}
	fs.VisitAll(func(f *flag.Flag) {
		if f.DefValue == "true" || f.DefValue == "false" {
			boolFlags[f.Name] = true
		}
	})
	var flags, positional []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			positional = append(positional, args[i+1:]...)
			break
		}
		if len(arg) > 1 && strings.HasPrefix(arg, "-") {
			flags = append(flags, arg)
			name := strings.TrimPrefix(strings.TrimPrefix(arg, "--"), "-")
			if !strings.Contains(arg, "=") && !boolFlags[name] && i+1 < len(args) {
				i++
				flags = append(flags, args[i])
			}
			continue
		}
		positional = append(positional, arg)
	}
	return append(flags, positional...)
}

// gatewayQuotas implements `crabbro gateway quotas <refresh|reset>`.
func gatewayQuotas(cfg *clientConfig, args []string) error {
	if len(args) == 0 || args[0] == "trend" || args[0] == "--json" {
		if len(args) > 0 && args[0] == "trend" {
			args = args[1:]
		}
		fs := flag.NewFlagSet("gateway quotas", flag.ContinueOnError)
		asJSON := fs.Bool("json", false, "JSON output")
		if err := fs.Parse(args); err != nil {
			return err
		}
		if fs.NArg() != 0 {
			return fmt.Errorf("unexpected quota arguments")
		}
		if *asJSON {
			return printAPI(cfg, http.MethodGet, "/v1/gateway/plans", nil)
		}
		raw, err := gatewayFetch(cfg, http.MethodGet, "/v1/gateway/plans", nil)
		if err != nil {
			return err
		}
		var out shared.GatewayPlanListResponse
		if err := json.Unmarshal(raw, &out); err != nil {
			return err
		}
		tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "PLAN\tWINDOW\tUSED%\tELAPSED%\tPROJECTED%\tRESET IN\tSTATUS\tBALANCE / COUPONS")
		pct := func(p *float64) string {
			if p == nil {
				return "-"
			}
			return fmt.Sprintf("%.1f", *p)
		}
		for _, p := range out.Plans {
			if !p.Enabled {
				continue
			}
			q := p.RemoteQuota
			if q == nil {
				fmt.Fprintf(tw, "%s\t-\t-\t-\t-\t-\tunknown\t-\n", p.ID)
				continue
			}
			details := q.Balance
			if q.ResetsRemaining > 0 {
				details += fmt.Sprintf(" coupons=%d", q.ResetsRemaining)
				if q.SoonestResetExpiry != nil {
					details += " expires=" + q.SoonestResetExpiry.Format(time.RFC3339)
				}
			}
			if q.Stale {
				details += " stale: " + q.LastError
			}
			if details == "" {
				details = "-"
			}
			if len(q.Windows) == 0 {
				fmt.Fprintf(tw, "%s\t-\t-\t-\t-\t-\tunknown\t%s\n", p.ID, details)
			}
			for _, w := range q.Windows {
				elapsed, projected, status, reset := "-", "-", "unknown", "-"
				if w.Trend != nil {
					elapsed = fmt.Sprintf("%.1f", w.Trend.ElapsedPct)
					projected = pct(w.Trend.ProjectedEndPct)
					status = w.Trend.Status
				}
				if w.ResetAt != nil {
					d := time.Until(*w.ResetAt)
					if d < 0 {
						d = 0
					}
					reset = d.Round(time.Minute).String()
				}
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", p.ID, w.Name, pct(w.UsagePct), elapsed, projected, reset, status, details)
			}
		}
		if err := tw.Flush(); err != nil {
			return err
		}
		printed := false
		for _, p := range out.Plans {
			if p.Enabled && p.RemoteQuota != nil {
				for _, reminder := range p.RemoteQuota.Reminders {
					if !printed {
						fmt.Println("REMINDERS:")
						printed = true
					}
					fmt.Printf("  %s: %s (%s)\n", reminder.PlanID, reminder.Message, reminder.ExpiresAt.Format(time.RFC3339))
				}
			}
		}
		return nil
	}
	switch args[0] {
	case "refresh":
		return printAPI(cfg, http.MethodPost, "/v1/gateway/quotas/refresh", nil)
	case "reset":
		fs := flag.NewFlagSet("gateway quotas reset", flag.ContinueOnError)
		scope := fs.String("scope", "", "Reset window scope (fiveHour|weekly; default soonest-expiring)")
		dryRun := fs.Bool("dry-run", false, "Select a coupon without redeeming it")
		pretty := fs.Bool("pretty", false, "Human-readable output")
		if err := fs.Parse(reorderFlags(fs, args[1:])); err != nil {
			return err
		}
		if *scope != "" && *scope != "fiveHour" && *scope != "weekly" {
			return fmt.Errorf("--scope must be fiveHour or weekly")
		}
		if fs.NArg() < 1 {
			return fmt.Errorf("usage: crabbro gateway quotas reset <plan> [--scope fiveHour|weekly] [--dry-run]")
		}
		body, _ := json.Marshal(shared.GatewayQuotaResetRequest{
			Plan:   fs.Arg(0),
			Scope:  *scope,
			DryRun: *dryRun,
		})
		if !*pretty {
			return printAPI(cfg, http.MethodPost, "/v1/gateway/quotas/reset", bytes.NewReader(body))
		}
		raw, err := gatewayFetch(cfg, http.MethodPost, "/v1/gateway/quotas/reset", bytes.NewReader(body))
		if err != nil {
			return err
		}
		var out shared.GatewayQuotaResetResponse
		if json.Unmarshal(raw, &out) != nil {
			fmt.Println(string(raw))
			return nil
		}
		action := "redeemed"
		if out.DryRun {
			action = "selected"
		} else if !out.Redeemed {
			action = "not redeemed"
		}
		fmt.Printf("plan=%s scope=%s %s coupons=%d", out.Plan, out.Scope, action, out.CouponsAvailable)
		if out.CouponExpiresAt != nil {
			fmt.Printf(" expires=%s", out.CouponExpiresAt.Format(time.RFC3339))
		}
		fmt.Println()
		if out.Error != "" {
			fmt.Printf("  error: %s\n", out.Error)
		}
		if q := out.Status; q != nil && q.RemoteQuota != nil {
			fmt.Printf("  remote resets=%d source=%s stale=%t\n", q.RemoteQuota.ResetsRemaining, q.RemoteQuota.SyncSource, q.RemoteQuota.Stale)
			for _, w := range q.RemoteQuota.Windows {
				if w.UsagePct != nil {
					fmt.Printf("  remote window %s used=%.0f%%\n", w.Name, *w.UsagePct)
				} else if w.Note != "" {
					fmt.Printf("  remote window %s %s\n", w.Name, w.Note)
				}
			}
		}
		return nil
	default:
		return fmt.Errorf("unknown gateway quotas subcommand: %s", args[0])
	}
}

func gatewayPlansJSON(cfg *clientConfig, args []string, render func([]byte)) error {
	fs := flag.NewFlagSet("gateway plans", flag.ContinueOnError)
	pretty := fs.Bool("pretty", false, "Human-readable output")
	refresh := fs.Bool("refresh", false, "Refresh provider quotas")
	if err := fs.Parse(args); err != nil {
		return err
	}
	method, path := http.MethodGet, "/v1/gateway/plans"
	if *refresh {
		method, path = http.MethodPost, "/v1/gateway/quotas/refresh"
	}
	if !*pretty {
		return printAPI(cfg, method, path, nil)
	}
	raw, err := gatewayFetch(cfg, method, path, nil)
	if err != nil {
		return err
	}
	render(raw)
	return nil
}

func renderGatewayStatus(raw []byte) {
	var st shared.GatewayStatusResponse
	if json.Unmarshal(raw, &st) != nil {
		fmt.Println(string(raw))
		return
	}
	fmt.Printf("enabled=%t addr=%s generation=%d plans=%d routes=%d healthy=%d cooling=%d\n",
		st.Enabled, st.ListenAddr, st.SnapshotGeneration, st.PlanCount, st.RouteCount, st.HealthyPlans, st.CoolingPlans)
	for _, d := range st.Diagnostics {
		fmt.Printf("  diag %s %s: %s\n", d.File, d.Path, d.Message)
	}
}

func gatewayGetJSON(cfg *clientConfig, args []string, path string, render func([]byte)) error {
	fs := flag.NewFlagSet("gateway", flag.ContinueOnError)
	pretty := fs.Bool("pretty", false, "Human-readable output")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if !*pretty {
		return printAPI(cfg, http.MethodGet, path, nil)
	}
	raw, err := gatewayFetch(cfg, http.MethodGet, path, nil)
	if err != nil {
		return err
	}
	render(raw)
	return nil
}

func gatewayFetch(cfg *clientConfig, method, path string, body io.Reader) ([]byte, error) {
	resp, err := doRequest(cfg, method, path, body)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("%s", strings.TrimSpace(string(raw)))
	}
	return raw, nil
}

func gatewayTokensPerSec(rate float64) string {
	if rate <= 0 {
		return "—"
	}
	return fmt.Sprintf("%.1f", rate)
}
