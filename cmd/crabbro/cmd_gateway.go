package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/lidessen/crabbro/internal/shared"
	"github.com/lidessen/crabbro/pkg/api"
)

func splitTrustedProxies(raw string) []string {
	var out []string
	for _, item := range strings.Split(raw, ",") {
		if s := strings.TrimSpace(item); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func cmdGateway(cfg *clientConfig, args []string) error {
	return swallowHelp(cmdGatewayDispatch(cfg, args))
}

func cmdGatewayDispatch(cfg *clientConfig, args []string) error {
	if len(args) < 1 {
		return usageErrorf("usage.missing_argument", "usage: crabbro gateway <start|stop|status|lan|plans|providers|auth|routes|quotas|usage|token|why|cooldown-clear|preview|sim|reload|client-env|offload>")
	}
	switch args[0] {
	case "help", "--help", "-h":
		fmt.Fprintln(cmdStdout(), "usage: crabbro gateway <start|stop|status|lan|plans|providers|auth|routes|quotas|usage|token|why|cooldown-clear|preview|sim|reload|client-env|offload>")
		return nil
	case "sim":
		return cmdGatewaySim(cfg, args[1:])
	case "lan":
		return gatewayLANCmd(cfg, args[1:])
	case "token", "tokens":
		return gatewayTokensCmd(cfg, args[1:])
	case "offload":
		return gatewayOffload(cfg, args[1:])
	case "client-env":
		return gatewayClientEnv(cfg, args[1:])
	case "providers":
		return gatewayProvidersCmd(cfg, args[1:], cmdStdout())
	case "auth":
		return gatewayAuth(cfg, args[1:])
	case "start", "stop":
		fs := flag.NewFlagSet("gateway "+args[0], flag.ContinueOnError)
		pretty := fs.Bool("pretty", false, "Human-readable output")
		var addr, trustedProxies *string
		var restart, save *bool
		if args[0] == "start" {
			addr = fs.String("addr", "", "Gateway listen address")
			trustedProxies = fs.String("trusted-proxies", "", "Comma-separated trusted proxy IPs/CIDRs")
			restart = fs.Bool("restart", false, "Restart the gateway listener if already running")
			save = fs.Bool("save", false, "Persist listenAddr and trustedProxies to $CRABBRO_HOME/config.yaml (default ~/.crabbro/config.yaml)")
		}
		if err := parseFlags(fs, args[1:]); err != nil {
			return err
		}
		if fs.NArg() != 0 {
			return usageErrorf("usage.invalid_arguments", "unexpected arguments: %s", strings.Join(fs.Args(), " "))
		}
		usePretty := cfg.isPretty(*pretty)
		var body io.Reader
		if addr != nil {
			var tp []string
			fs.Visit(func(f *flag.Flag) {
				if f.Name == "trusted-proxies" {
					tp = splitTrustedProxies(*trustedProxies)
					if tp == nil {
						tp = []string{}
					}
				}
			})
			encoded, err := json.Marshal(struct {
				ListenAddr     string   `json:"listenAddr"`
				TrustedProxies []string `json:"trustedProxies,omitempty"`
				Restart        bool     `json:"restart,omitempty"`
				Persist        bool     `json:"persist,omitempty"`
			}{ListenAddr: *addr, TrustedProxies: tp, Restart: *restart, Persist: *save})
			if err != nil {
				return err
			}
			body = bytes.NewReader(encoded)
		}
		path := "/v1/gateway/" + args[0]
		if !usePretty {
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
		return cmdGatewayPlans(cfg, args[1:])
	case "routes":
		return gatewayGetJSON(cfg, args[1:], "/v1/gateway/routes", func(raw []byte) {
			var out shared.GatewayRouteListResponse
			if json.Unmarshal(raw, &out) != nil {
				fmt.Fprintln(cmdStdout(), humanText(string(raw)))
				return
			}
			rows := make([][]string, 0, len(out.Routes))
			for _, rt := range out.Routes {
				var tgts []string
				for _, t := range rt.Targets {
					tgts = append(tgts, t.Plan+"/"+t.Model)
				}
				rows = append(rows, []string{
					rt.ID,
					rt.Family,
					rt.Preset,
					fmt.Sprintf("%t", rt.Enabled),
					strings.Join(rt.Models, ","),
					strings.Join(tgts, ", "),
				})
			}
			_ = writeHumanTable(cmdStdout(), []string{"ID", "FAMILY", "PRESET", "ENABLED", "MODELS", "TARGETS"}, rows)
		})
	case "quotas":
		return gatewayQuotas(cfg, args[1:])
	case "why":
		return gatewayWhy(cfg, args[1:])
	case "usage":
		fs := flag.NewFlagSet("gateway usage", flag.ContinueOnError)
		window := fs.String("window", "24h", "Rolling duration window (e.g. 1h, 24h, 7d)")
		plan := fs.String("plan", "", "Filter by plan ID")
		clientID := fs.String("client", "", "Filter by client ID (e.g. claude-code, pi, codex)")
		pretty := fs.Bool("pretty", false, "Human-readable output")
		if err := parseFlags(fs, args[1:]); err != nil {
			return err
		}
		if fs.NArg() != 0 {
			return usageErrorf("usage.invalid_arguments", "usage: crabbro gateway usage [--window 24h] [--plan id] [--client id] [--pretty]")
		}
		usePretty := cfg.isPretty(*pretty)
		q := url.Values{}
		q.Set("window", *window)
		if *plan != "" {
			q.Set("plan", *plan)
		}
		if *clientID != "" {
			q.Set("client", *clientID)
		}
		path := "/v1/gateway/usage?" + q.Encode()
		if !usePretty {
			return printAPI(cfg, http.MethodGet, path, nil)
		}
		raw, err := gatewayFetch(cfg, http.MethodGet, path, nil)
		if err != nil {
			return err
		}
		var out shared.GatewayUsageResponse
		if json.Unmarshal(raw, &out) != nil {
			fmt.Fprintln(cmdStdout(), humanText(string(raw)))
			return nil
		}
		headers := []string{"WINDOW", "SCOPE", "PLAN", "MODEL", "CLIENT", "REQUESTS", "ERRORS", "RETRIES", "TOKENS", "CACHE HIT", "AVG TTFT", "AVG DURATION", "TOK/SEC"}
		dash := func(s string) string {
			if strings.TrimSpace(s) == "" {
				return "-"
			}
			return s
		}
		row := func(scope string, b shared.GatewayUsageBucket, client string) []string {
			return []string{
				dash(out.Window),
				scope,
				dash(b.Plan),
				dash(b.Model),
				dash(client),
				fmt.Sprintf("%d", b.Requests),
				fmt.Sprintf("%d", b.Errors),
				fmt.Sprintf("%d", b.Retries),
				fmt.Sprintf("%d", b.TotalTokens),
				fmt.Sprintf("%.0f%%", b.CacheHitRatio*100),
				fmt.Sprintf("%.0fms", b.AvgTTFTMs),
				fmt.Sprintf("%.0fms", b.AvgDurationMs),
				gatewayTokensPerSec(b.AvgTokensPerSec),
			}
		}
		rows := make([][]string, 0, 1+len(out.Buckets)+len(out.ClientBuckets))
		rows = append(rows, row("total", out.Totals, ""))
		for _, b := range out.Buckets {
			rows = append(rows, row("bucket", b, ""))
		}
		for _, b := range out.ClientBuckets {
			label := b.ClientName
			if label == "" {
				label = b.Client
			}
			rows = append(rows, row("client", b, label))
		}
		return writeHumanTable(cmdStdout(), headers, rows)
	case "cooldown-clear":
		pos, err := parsePositionals("gateway cooldown-clear", "crabbro gateway cooldown-clear <plan>", args[1:], 1)
		if err != nil {
			return err
		}
		path := "/v1/gateway/plans/" + url.PathEscape(pos[0]) + "/reset-cooldown"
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
		if err := parseFlags(fs, args[1:]); err != nil {
			return err
		}
		if fs.NArg() != 0 {
			return usageErrorf("usage.invalid_arguments", "usage: crabbro gateway preview --model <model> [options] [--pretty]")
		}
		usePretty := cfg.isPretty(*pretty)
		if *model == "" {
			return usageErrorf("usage.missing_argument", "--model is required for gateway preview")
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
		if !usePretty {
			return printAPI(cfg, http.MethodPost, "/v1/gateway/preview", bytes.NewReader(body))
		}
		raw, err := gatewayFetch(cfg, http.MethodPost, "/v1/gateway/preview", bytes.NewReader(body))
		if err != nil {
			return err
		}
		var out shared.GatewayPreviewResponse
		if json.Unmarshal(raw, &out) != nil {
			fmt.Fprintln(cmdStdout(), string(raw))
			return nil
		}
		fmt.Fprintf(cmdStdout(), "matched=%t route=%s family=%s chosen=%s error=%s\n", out.Matched, out.RouteID, out.Family, out.Chosen, out.Error)
		if out.Decision != nil {
			fmt.Fprintf(cmdStdout(), "  resolution=%s\n", out.Decision.Resolution)
			for _, c := range out.Decision.Candidates {
				fmt.Fprintf(cmdStdout(), "  %-18s model=%-22s protocol=%-14s eligible=%t total=%.3f (Q=%.2f C=%.2f continuity=%.2f U=%.2f P=%.2f W=%.2f H=%.2f) %s\n",
					c.Plan, c.Model, c.Protocol, c.Eligible, c.Scores.Total,
					c.Scores.Quality, c.Scores.Cache, c.Scores.Continuity, c.Scores.Quota, c.Scores.Protocol, c.Scores.Weight, c.Scores.Health, c.RejectReason)
				if n := c.Nav; n != nil {
					fmt.Fprintf(cmdStdout(), "    nav profile=%s congestion=%s eta=%.1fs queue=%.1fs quota_toll=%+.1fs incident=%.1fs cache=%.1fs tier_guard=%.1fs total_cost=%.1fs%s\n",
						n.Profile, n.Congestion, n.BaseETASec, n.QueueSec, n.QuotaTollSec, n.IncidentSec, n.CacheSavingSec, n.TierGuardSec, n.TotalCostSec, formatNavQuotaMeta(n))
				}
			}
		}
		return nil
	case "reload":
		if err := parseNoArgs("gateway reload", "crabbro gateway reload", args[1:]); err != nil {
			return err
		}
		return printAPI(cfg, http.MethodPost, "/v1/gateway/reload", nil)
	default:
		return unknownCommandError("gateway", args[0], []string{"start", "stop", "status", "lan", "plans", "providers", "auth", "routes", "quotas", "usage", "token", "why", "cooldown-clear", "preview", "sim", "reload", "client-env", "offload"})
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
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return usageErrorf("usage.invalid_arguments", "usage: crabbro gateway auth status [--pretty]")
	}
	usePretty := cfg.isPretty(*pretty)
	resp, err := gatewayAuthRequest(cfg, http.MethodGet, "/v1/gateway/plans", nil)
	if err != nil {
		return fmt.Errorf("fetch gateway plans: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return fmt.Errorf("fetch gateway plans: HTTP %d", resp.StatusCode)
	}
	return renderGatewaySIWCStatus(cmdStdout(), resp.Body, usePretty)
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
	pos, err := parsePositionals("gateway why", "crabbro gateway why <request-id>", args, 1)
	if err != nil {
		return err
	}
	raw, err := gatewayFetch(cfg, http.MethodGet, "/v1/requests/"+url.PathEscape(pos[0]), nil)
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
	if cfg.isJSON(false) {
		return json.NewEncoder(cmdStdout()).Encode(trace)
	}
	var plans shared.GatewayPlanListResponse
	planRaw, planErr := gatewayFetch(cfg, http.MethodGet, "/v1/gateway/plans", nil)
	if planErr == nil {
		planErr = json.Unmarshal(planRaw, &plans)
	}
	printGatewayWhy(cmdStdout(), trace, plans.Plans, planErr)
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
				fmt.Fprintf(w, "    nav profile=%s congestion=%s eta=%.1fs queue=%.1fs quota_toll=%.1fs incident=%.1fs cache=%.1fs tier_guard=%.1fs total_cost=%.1fs%s\n",
					n.Profile, n.Congestion, n.BaseETASec, n.QueueSec, n.QuotaTollSec, n.IncidentSec, n.CacheSavingSec, n.TierGuardSec, n.TotalCostSec, formatNavQuotaMeta(n))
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

func formatNavQuotaMeta(n *shared.NavCostBreakdown) string {
	if n == nil {
		return ""
	}
	var b strings.Builder
	if n.Band != "" {
		fmt.Fprintf(&b, " band=%s", n.Band)
	}
	if n.PaceRatio > 0 {
		fmt.Fprintf(&b, " pace=%.2fx", n.PaceRatio)
	}
	if n.ReservePct > 0 {
		fmt.Fprintf(&b, " reserve=%.0f%%", n.ReservePct)
	}
	if n.ReservedOverflow {
		b.WriteString(" overflow=reserved")
	}
	if n.ReserveUnknown {
		b.WriteString(" reserve-guard=unknown")
	}
	return b.String()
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
	hasTerminator := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			hasTerminator = true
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
	out := make([]string, 0, len(flags)+len(positional)+1)
	out = append(out, flags...)
	if hasTerminator {
		// Preserve the end-of-options marker so positional arguments that look
		// like flags are never parsed as flags.
		out = append(out, "--")
	}
	out = append(out, positional...)
	return out
}

const gatewayQuotasUsage = `Usage:
  crabbro gateway quotas [trend] [--json]
  crabbro gateway quotas refresh
  crabbro gateway quotas reset <plan> [--scope <scope>] [--dry-run] [--pretty]
  crabbro gateway quotas reset-history [--plan <id>] [--before <id>] [--limit <n>] [--json]
  crabbro gateway quotas reset-guards [list | clear <id>] [--json]`

func gatewayQuotas(cfg *clientConfig, args []string) error {
	if len(args) == 0 || args[0] == "trend" || strings.HasPrefix(args[0], "-") {
		if len(args) > 0 && args[0] == "trend" {
			args = args[1:]
		}
		fs := flag.NewFlagSet("gateway quotas", flag.ContinueOnError)
		fs.Usage = func() { fmt.Fprintln(fs.Output(), gatewayQuotasUsage) }
		asJSON := fs.Bool("json", false, "JSON output")
		if err := parseFlags(fs, args); err != nil {
			return err
		}
		if fs.NArg() != 0 {
			return usageErrorf("usage.invalid_arguments", "unexpected quota arguments")
		}
		emitJSON := cfg.isJSON(*asJSON)
		if emitJSON {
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
		rows := [][]string{}
		pct := func(p *float64) string {
			if p == nil {
				return "-"
			}
			return fmt.Sprintf("%.1f", *p)
		}
		formatLocalWindowDetail := func(w shared.GatewayWindowUsage) string {
			src := w.Source
			if src == "" {
				src = "local"
			}
			switch {
			case w.MaxUSD > 0:
				return fmt.Sprintf("$%.2f / $%.2f (%s)", w.UsedUSD, w.MaxUSD, src)
			case w.MaxTokens > 0:
				return fmt.Sprintf("%d / %d tokens (%s)", w.UsedTokens, w.MaxTokens, src)
			case w.MaxRequests > 0:
				return fmt.Sprintf("%d / %d req (%s)", w.UsedRequests, w.MaxRequests, src)
			default:
				return src
			}
		}
		printLocalWindows := func(p shared.GatewayPlanStatus, extra string) {
			for _, w := range p.Windows {
				name := w.Name
				if name == "" {
					name = w.Duration
				}
				usedPct := math.Max(0, math.Min(100, (1-w.RemainingRatio)*100))
				elapsedPct := math.Max(0, math.Min(100, (1-w.TimeLeftRatio)*100))
				status := "on_track"
				switch {
				case w.RemainingRatio <= 0:
					status = "exhausted"
				case usedPct >= 95:
					status = "hot"
				case elapsedPct < 2:
					status = "early"
				}
				reset := "-"
				if w.ResetAt != "" {
					if t, err := time.Parse(time.RFC3339, w.ResetAt); err == nil {
						d := time.Until(t)
						if d < 0 {
							d = 0
						}
						reset = d.Round(time.Minute).String()
					}
				}
				detail := strings.TrimSpace(formatLocalWindowDetail(w) + " " + extra)
				rows = append(rows, []string{p.ID, name, fmt.Sprintf("%.1f", usedPct), fmt.Sprintf("%.1f", elapsedPct), "-", reset, status, detail})
				extra = ""
			}
		}
		for _, p := range out.Plans {
			if !p.Enabled {
				continue
			}
			q := p.RemoteQuota
			coupons := "coupons=unsupported"
			if p.SupportsReset {
				coupons = "coupons=unknown"
			}
			if q == nil {
				if len(p.Windows) > 0 {
					printLocalWindows(p, coupons)
				} else {
					rows = append(rows, []string{p.ID, "-", "-", "-", "-", "-", "unknown", coupons})
				}
				continue
			}
			if q.ResetListError != "" {
				coupons = "coupons=unavailable (reset list error: " + q.ResetListError + ")"
			} else if p.SupportsReset || q.ResetsRemaining > 0 {
				coupons = fmt.Sprintf("coupons=%d", q.ResetsRemaining)
				if q.SoonestResetExpiry != nil {
					coupons += " soonest expiry=" + q.SoonestResetExpiry.Format(time.RFC3339)
				}
			}
			details := strings.TrimSpace(q.Balance + " " + coupons)
			if q.Stale {
				details += " (stale)"
				if q.LastError != "" {
					details += " " + q.LastError
				}
			}
			if len(q.Windows) == 0 && len(p.Windows) == 0 {
				rows = append(rows, []string{p.ID, "-", "-", "-", "-", "-", "unknown", details})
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
				rowDetails := details
				if w.Note != "" {
					if rowDetails != "" {
						rowDetails = w.Note + " · " + rowDetails
					} else {
						rowDetails = w.Note
					}
				}
				rows = append(rows, []string{p.ID, w.Name, pct(w.UsagePct), elapsed, projected, reset, status, rowDetails})
				details = ""
			}
			if len(p.Windows) > 0 {
				printLocalWindows(p, details)
			}
		}
		if err := writeHumanTable(cmdStdout(), []string{"PLAN", "WINDOW", "USED%", "ELAPSED%", "PROJECTED%", "RESET IN", "STATUS", "BALANCE / COUPONS"}, rows); err != nil {
			return err
		}
		printed := false
		for _, p := range out.Plans {
			if p.Enabled && p.RemoteQuota != nil {
				for _, coupon := range p.RemoteQuota.Resets {
					if !printed {
						fmt.Fprintln(cmdStdout(), "RESET COUPONS:")
						printed = true
					}
					expiry := "unknown"
					if coupon.ExpiresAt != nil {
						expiry = coupon.ExpiresAt.Format(time.RFC3339)
					}
					fmt.Fprintf(cmdStdout(), "  %s: scope=%s expires=%s\n", humanText(p.ID), humanText(coupon.Scope), expiry)
				}
			}
		}
		printed = false
		for _, p := range out.Plans {
			if p.Enabled && p.RemoteQuota != nil {
				for _, reminder := range p.RemoteQuota.Reminders {
					if !printed {
						fmt.Fprintln(cmdStdout(), "REMINDERS:")
						printed = true
					}
					fmt.Fprintf(cmdStdout(), "  %s: %s (%s)\n", humanText(reminder.PlanID), humanText(reminder.Message), reminder.ExpiresAt.Format(time.RFC3339))
				}
			}
		}
		return nil
	}
	switch args[0] {
	case "refresh":
		if err := parseNoArgs("gateway quotas refresh", "crabbro gateway quotas refresh", args[1:]); err != nil {
			return err
		}
		return printAPI(cfg, http.MethodPost, "/v1/gateway/quotas/refresh", nil)
	case "reset-history":
		return gatewayResetHistory(cfg, args[1:], cmdStdout())
	case "reset-guards":
		return gatewayResetGuards(cfg, args[1:], cmdStdout())
	case "reset":
		fs := flag.NewFlagSet("gateway quotas reset", flag.ContinueOnError)
		scope := fs.String("scope", "", "Provider reset scope (default soonest-expiring)")
		dryRun := fs.Bool("dry-run", false, "Select a coupon without redeeming it")
		fs.BoolVar(dryRun, "n", false, "Select a coupon without redeeming it (shorthand)")
		pretty := fs.Bool("pretty", false, "Human-readable output")
		if err := parseFlags(fs, reorderFlags(fs, args[1:])); err != nil {
			return err
		}
		if fs.NArg() < 1 {
			return usageErrorf("usage.missing_argument", "usage: crabbro gateway quotas reset <plan> [--scope <scope>] [--dry-run]")
		}
		if fs.NArg() > 1 {
			return usageErrorf("usage.invalid_arguments", "usage: crabbro gateway quotas reset <plan> [--scope <scope>] [--dry-run]")
		}
		usePretty := cfg.isPretty(*pretty)
		body, _ := json.Marshal(shared.GatewayQuotaResetRequest{
			Plan:   fs.Arg(0),
			Scope:  *scope,
			DryRun: *dryRun,
		})
		if !usePretty {
			return printAPI(cfg, http.MethodPost, "/v1/gateway/quotas/reset", bytes.NewReader(body))
		}
		raw, err := gatewayFetch(cfg, http.MethodPost, "/v1/gateway/quotas/reset", bytes.NewReader(body))
		if err != nil {
			return err
		}
		var out shared.GatewayQuotaResetResponse
		if json.Unmarshal(raw, &out) != nil {
			fmt.Fprintln(cmdStdout(), string(raw))
			return nil
		}
		action := "redeemed"
		if out.DryRun {
			action = "selected"
		} else if !out.Redeemed {
			action = "not redeemed"
		}
		fmt.Fprintf(cmdStdout(), "plan=%s scope=%s %s coupons=%d", out.Plan, out.Scope, action, out.CouponsAvailable)
		if out.CouponExpiresAt != nil {
			fmt.Fprintf(cmdStdout(), " expires=%s", out.CouponExpiresAt.Format(time.RFC3339))
		}
		fmt.Fprintln(cmdStdout())
		if out.Error != "" {
			fmt.Fprintf(cmdStdout(), "  error: %s\n", humanText(out.Error))
		}
		if q := out.Status; q != nil && q.RemoteQuota != nil {
			fmt.Fprintf(cmdStdout(), "  remote resets=%d source=%s stale=%t\n", q.RemoteQuota.ResetsRemaining, q.RemoteQuota.SyncSource, q.RemoteQuota.Stale)
			for _, w := range q.RemoteQuota.Windows {
				if w.UsagePct != nil {
					fmt.Fprintf(cmdStdout(), "  remote window %s used=%.0f%%\n", w.Name, *w.UsagePct)
				} else if w.Note != "" {
					fmt.Fprintf(cmdStdout(), "  remote window %s %s\n", humanText(w.Name), humanText(w.Note))
				}
			}
		}
		return nil
	default:
		return unknownCommandError("gateway quotas", args[0], []string{"trend", "refresh", "reset", "reset-history", "reset-guards"})
	}
}

func gatewayResetHistory(cfg *clientConfig, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("gateway quotas reset-history", flag.ContinueOnError)
	fs.SetOutput(out)
	plan := fs.String("plan", "", "Filter attempts by plan ID")
	before := fs.Int64("before", 0, "Show attempts before this history ID")
	limit := fs.Int("limit", 0, "Maximum number of attempts (daemon default when omitted)")
	asJSON := fs.Bool("json", false, "JSON output")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return usageErrorf("usage.invalid_arguments", "unexpected reset-history arguments")
	}
	emitJSON := cfg.isJSON(*asJSON)
	if cfg.UDSExplicit && cfg.UDS == "" {
		return fmt.Errorf("explicit Unix socket path is empty")
	}
	c, err := cfg.apiClient()
	if err != nil {
		return err
	}
	history, err := c.GatewayResetHistory(context.Background(), *plan, *before, *limit)
	if err != nil {
		return err
	}
	if emitJSON {
		return json.NewEncoder(out).Encode(history)
	}
	if len(history.Attempts) == 0 {
		_, err := fmt.Fprintln(out, "No reset attempts.")
		return err
	}
	rows := make([][]string, 0, len(history.Attempts))
	for _, a := range history.Attempts {
		trigger, completed, expiry := "manual", "-", "-"
		if a.Automatic {
			trigger = "automatic"
		}
		if a.CompletedAt != nil {
			completed = a.CompletedAt.Format(time.RFC3339)
		}
		if a.CouponExpiresAt != nil {
			expiry = a.CouponExpiresAt.Format(time.RFC3339)
		}
		rows = append(rows, []string{
			fmt.Sprintf("%d", a.ID),
			a.Plan,
			a.Scope,
			trigger,
			a.Outcome,
			a.StartedAt.Format(time.RFC3339),
			completed,
			expiry,
		})
	}
	return writeHumanTable(out, []string{"ID", "PLAN", "SCOPE", "TRIGGER", "OUTCOME", "STARTED", "COMPLETED", "COUPON EXPIRY"}, rows)
}

func gatewayResetGuards(cfg *clientConfig, args []string, out io.Writer) error {
	const usage = "crabbro gateway quotas reset-guards [list | clear <id>] [--json]"
	fs := flag.NewFlagSet("gateway quotas reset-guards", flag.ContinueOnError)
	fs.SetOutput(out)
	fs.Usage = func() { fmt.Fprintln(out, "Usage:", usage) }
	asJSON := fs.Bool("json", false, "JSON output")
	if err := parseFlags(fs, reorderFlags(fs, args)); err != nil {
		return err
	}
	list := fs.NArg() == 0 || fs.NArg() == 1 && fs.Arg(0) == "list"
	clear := fs.NArg() == 2 && fs.Arg(0) == "clear" && fs.Arg(1) != ""
	if !list && !clear {
		return usageErrorf("usage.invalid_arguments", "usage: %s", usage)
	}
	emitJSON := cfg.isJSON(*asJSON)
	if cfg.UDSExplicit && cfg.UDS == "" {
		return fmt.Errorf("explicit Unix socket path is empty")
	}
	c, err := cfg.apiClient()
	if err != nil {
		return err
	}
	ctx := context.Background()
	if clear {
		id := fs.Arg(1)
		if err := c.ClearGatewayResetGuard(ctx, id); err != nil {
			return err
		}
		if emitJSON {
			return json.NewEncoder(out).Encode(struct {
				ID      string `json:"id"`
				Cleared bool   `json:"cleared"`
			}{ID: id, Cleared: true})
		}
		_, err := fmt.Fprintf(out, "Cleared reset guard %s.\n", id)
		return err
	}
	guards, err := c.ListGatewayResetGuards(ctx)
	if err != nil {
		return err
	}
	if emitJSON {
		return json.NewEncoder(out).Encode(api.GatewayResetGuardsResponse{Guards: guards})
	}
	if len(guards) == 0 {
		_, err := fmt.Fprintln(out, "No reset guards.")
		return err
	}
	rows := make([][]string, 0, len(guards))
	for _, guard := range guards {
		rows = append(rows, []string{guard.ID, guard.Plan, guard.Scope, fmt.Sprintf("%t", guard.Active)})
	}
	return writeHumanTable(out, []string{"ID", "PLAN", "SCOPE", "ACTIVE"}, rows)
}

func gatewayPlansJSON(cfg *clientConfig, args []string, render func([]byte)) error {
	fs := flag.NewFlagSet("gateway plans", flag.ContinueOnError)
	pretty := fs.Bool("pretty", false, "Human-readable output")
	refresh := fs.Bool("refresh", false, "Refresh provider quotas")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return usageErrorf("usage.invalid_arguments", "usage: crabbro gateway plans [--pretty] [--refresh]")
	}
	usePretty := cfg.isPretty(*pretty)
	method, path := http.MethodGet, "/v1/gateway/plans"
	if *refresh {
		method, path = http.MethodPost, "/v1/gateway/quotas/refresh"
	}
	if !usePretty {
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
		fmt.Fprintln(cmdStdout(), string(raw))
		return
	}
	fmt.Fprintf(cmdStdout(), "enabled=%t addr=%s generation=%d plans=%d routes=%d healthy=%d cooling=%d\n",
		st.Enabled, st.ListenAddr, st.SnapshotGeneration, st.PlanCount, st.RouteCount, st.HealthyPlans, st.CoolingPlans)
	for _, d := range st.Diagnostics {
		fmt.Fprintf(cmdStdout(), "  diag %s %s: %s\n", humanText(d.File), humanText(d.Path), humanText(d.Message))
	}
}

func gatewayGetJSON(cfg *clientConfig, args []string, path string, render func([]byte)) error {
	fs := flag.NewFlagSet("gateway", flag.ContinueOnError)
	pretty := fs.Bool("pretty", false, "Human-readable output")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return usageErrorf("usage.invalid_arguments", "unexpected arguments: %s", strings.Join(fs.Args(), " "))
	}
	if !cfg.isPretty(*pretty) {
		return printAPI(cfg, http.MethodGet, path, nil)
	}
	raw, err := gatewayFetch(cfg, http.MethodGet, path, nil)
	if err != nil {
		return err
	}
	render(raw)
	return nil
}

func gatewayFetchContext(ctx context.Context, cfg *clientConfig, method, path string, body io.Reader) ([]byte, error) {
	resp, err := doRequestContext(ctx, cfg, method, path, body)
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

func gatewayFetch(cfg *clientConfig, method, path string, body io.Reader) ([]byte, error) {
	return gatewayFetchContext(context.Background(), cfg, method, path, body)
}

func gatewayTokensPerSec(rate float64) string {
	if rate <= 0 {
		return "—"
	}
	return fmt.Sprintf("%.1f", rate)
}
