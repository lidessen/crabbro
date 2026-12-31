package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/lidessen/crabbro/internal/shared"
	"github.com/lidessen/crabbro/pkg/api"
)

func cmdGatewayPlans(cfg *clientConfig, args []string) error {
	if len(args) > 0 {
		switch args[0] {
		case "show":
			return gatewayPlanShow(cfg, args[1:], cmdStdout())
		case "set":
			return gatewayPlanSet(cfg, args[1:], cmdStdout())
		}
	}
	return gatewayPlansJSON(cfg, args, func(raw []byte) {
		printGatewayPlansPretty(cmdStdout(), raw, time.Now())
	})
}

func printGatewayPlansPretty(w io.Writer, raw []byte, now time.Time) {
	var out shared.GatewayPlanListResponse
	if json.Unmarshal(raw, &out) != nil {
		fmt.Fprintln(w, string(raw))
		return
	}
	if len(out.Plans) == 0 {
		fmt.Fprintln(w, "no gateway plans configured")
		return
	}
	for _, p := range out.Plans {
		printGatewayPlanPretty(w, p, now)
	}
}

func printGatewayPlanPretty(w io.Writer, p shared.GatewayPlanStatus, now time.Time) {
	health := "healthy"
	if !p.Healthy {
		health = "unhealthy"
	}
	if p.CooldownUntil != nil && !p.Healthy {
		if p.CooldownUntil.After(now) {
			health = fmt.Sprintf("cooling(%s, %s remaining)", p.CooldownScope, p.CooldownUntil.Sub(now).Round(time.Second))
		} else {
			health = fmt.Sprintf("unhealthy (cooldown ended %s ago as last reported; state not refreshed)",
				now.Sub(*p.CooldownUntil).Round(time.Second))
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
	fmt.Fprintf(w, "%-18s enabled=%t secret=%-7s health=%-24s endpoints=%s models=%s\n",
		p.ID, p.Enabled, sec, health, strings.Join(p.Endpoints, ","), strings.Join(p.Models, ","))
	if p.Description != "" {
		fmt.Fprintf(w, "  description: %s\n", p.Description)
	}
	fmt.Fprintf(w, "  billing: %s\n", formatBillingLine(p.Billing, now))
	if p.LastError != "" {
		label := "current error"
		if p.CooldownUntil != nil && !p.CooldownUntil.IsZero() && !p.CooldownUntil.After(now) {
			label = "last reported error (state not refreshed)"
		}
		fmt.Fprintf(w, "  %s: %s\n", label, p.LastError)
	}
	if p.HistoricalLastError != "" {
		fmt.Fprintf(w, "  historical error: %s (time & model not reported)\n", humanText(p.HistoricalLastError))
	}
	fmt.Fprintf(w, "  direct: %s\n", direct)
	fmt.Fprintf(w, "  supportsReset: %t", p.SupportsReset)
	if len(p.SupportedResetScopes) > 0 {
		fmt.Fprintf(w, " scopes=%s", strings.Join(p.SupportedResetScopes, ","))
	}
	fmt.Fprintln(w)
	if ar := p.AutoReset; ar != nil {
		state := "off"
		if ar.Enabled {
			state = "on"
		}
		horizon := ar.ExpiringWithin
		if horizon == "" {
			horizon = "any"
		}
		interval := ar.MinInterval
		if interval == "" {
			interval = "5m"
		}
		fmt.Fprintf(w, "  autoReset: %s scopes=%s expiringWithin=%s minInterval=%s\n",
			state, strings.Join(ar.Scopes, ","), horizon, interval)
		guard := ar.Safeguard
		leadTime := guard.LeadTime
		if leadTime == "" {
			leadTime = "default"
		}
		minUsed := "default"
		if guard.MinUsedPercent != 0 {
			minUsed = fmt.Sprintf("%g", guard.MinUsedPercent)
		}
		fmt.Fprintf(w, "    safeguard: enabled=%t leadTime=%s minUsedPercent=%s\n", guard.Enabled, leadTime, minUsed)
	} else {
		fmt.Fprintln(w, "  autoReset: off")
	}
	if p.QuotaReminder.LeadTime != "" {
		fmt.Fprintf(w, "  quotaReminder: leadTime=%s\n", p.QuotaReminder.LeadTime)
	}
	if q := p.RemoteQuota; q != nil {
		fmt.Fprintf(w, "  remote balance=%s resets=%d source=%s stale=%t", q.Balance, q.ResetsRemaining, q.SyncSource, q.Stale)
		if q.SoonestResetExpiry != nil {
			fmt.Fprintf(w, " expires=%s", q.SoonestResetExpiry.Format(time.RFC3339))
		}
		fmt.Fprintln(w)
		for _, rw := range q.Windows {
			if rw.UsagePct != nil && rw.Note != "" {
				fmt.Fprintf(w, "  remote window %s used=%.0f%% (%s)\n", rw.Name, *rw.UsagePct, rw.Note)
			} else if rw.UsagePct != nil {
				fmt.Fprintf(w, "  remote window %s used=%.0f%%\n", rw.Name, *rw.UsagePct)
			} else if rw.Note != "" {
				fmt.Fprintf(w, "  remote window %s %s\n", rw.Name, rw.Note)
			}
		}
	}
	for _, win := range p.Windows {
		usdPart := ""
		if win.MaxUSD > 0 {
			usdPart = fmt.Sprintf(" usd=$%.2f/$%.2f", win.UsedUSD, win.MaxUSD)
		}
		fmt.Fprintf(w, "  window %-8s (%s %s) tokens=%d/%d requests=%d/%d%s remaining=%.0f%% surplus=%+.2f source=%s\n",
			win.Name, win.Duration, win.Mode, win.UsedTokens, win.MaxTokens, win.UsedRequests, win.MaxRequests,
			usdPart, win.RemainingRatio*100, win.Surplus, win.Source)
	}
	for _, n := range p.Nav {
		fmt.Fprintf(w, "  nav %-20s congestion=%-9s eta=%.1fs queue=%.1fs toll=%.1fs incident=%.1fs total=%.1fs\n",
			n.Model, n.Congestion, n.BaseETASec, n.QueueSec, n.QuotaTollSec, n.IncidentSec, n.TotalCostSec)
	}
}

func formatBillingLine(b *api.PlanBilling, now time.Time) string {
	n := b.Normalized()
	if n == nil {
		return "unspecified"
	}
	line := n.Summary()
	if expiry, ok := n.ParseExpiresAt(); ok {
		state := "expires"
		if !expiry.After(now) {
			state = "expired"
		}
		line += fmt.Sprintf(" (%s %s)", state, expiry.UTC().Format(time.RFC3339))
	}
	return line
}

func gatewayPlanShow(cfg *clientConfig, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("gateway plans show", flag.ContinueOnError)
	fs.SetOutput(out)
	pretty := fs.Bool("pretty", false, "Human-readable output")
	if err := parseFlags(fs, reorderFlags(fs, args)); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return usageErrorf("usage.missing_argument", "usage: crabbro gateway plans show <plan> [--pretty]")
	}
	usePretty := cfg.isPretty(*pretty)
	planID := fs.Arg(0)
	raw, err := gatewayFetch(cfg, http.MethodGet, "/v1/gateway/plans", nil)
	if err != nil {
		return err
	}
	var list shared.GatewayPlanListResponse
	if err := json.Unmarshal(raw, &list); err != nil {
		return err
	}
	for _, p := range list.Plans {
		if p.ID != planID {
			continue
		}
		if usePretty {
			printGatewayPlanPretty(out, p, time.Now())
			return nil
		}
		enc, err := json.MarshalIndent(p, "", "  ")
		if err != nil {
			return err
		}
		fmt.Fprintln(out, string(enc))
		return nil
	}
	return fmt.Errorf("plan %q not found", planID)
}

func gatewayPlanSet(cfg *clientConfig, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("gateway plans set", flag.ContinueOnError)
	fs.SetOutput(out)
	desc := fs.String("description", "", "Plan description (empty clears)")
	kind := fs.String("kind", "", "Subscription type ("+strings.Join(api.BillingKindValues(), "|")+"; empty clears)")
	cycle := fs.String("cycle", "", "Billing cycle ("+strings.Join(api.BillingCycleValues(), "|")+"; empty clears)")
	allowance := fs.String("allowance", "", "Allowance nature ("+strings.Join(api.BillingAllowanceValues(), "|")+"; empty clears)")
	expiresAt := fs.String("expires-at", "", "Expiry timestamp in RFC3339 format (empty clears)")
	clearBilling := fs.Bool("clear-billing", false, "Remove all structured billing metadata")
	pretty := fs.Bool("pretty", false, "Human-readable output")
	if err := parseFlags(fs, reorderFlags(fs, args)); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return usageErrorf("usage.missing_argument", "usage: crabbro gateway plans set <plan> [--description text] [--kind ...] [--cycle ...] [--allowance ...] [--expires-at rfc3339] [--clear-billing] [--pretty]")
	}
	usePretty := cfg.isPretty(*pretty)
	seen := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { seen[f.Name] = true })

	billingChanged := seen["kind"] || seen["cycle"] || seen["allowance"] || seen["expires-at"]
	if *clearBilling && billingChanged {
		return usageErrorf("usage.invalid_arguments", "--clear-billing cannot be combined with --kind, --cycle, --allowance, or --expires-at")
	}
	if !seen["description"] && !*clearBilling && !billingChanged {
		return usageErrorf("usage.missing_argument", "specify at least one field to update (--description, --kind, --cycle, --allowance, --expires-at, or --clear-billing)")
	}

	planID := fs.Arg(0)
	req := shared.GatewayPlanMetadataRequest{}
	if seen["description"] {
		v := *desc
		req.Description = &v
	}
	if *clearBilling {
		req.Billing = &api.PlanBilling{}
	} else if billingChanged {
		// Fetch current billing so omitted flags preserve existing fields.
		curBilling, err := fetchPlanBilling(cfg, planID)
		if err != nil {
			return err
		}
		if curBilling == nil {
			curBilling = &api.PlanBilling{}
		}
		if seen["kind"] {
			curBilling.Kind = *kind
		}
		if seen["cycle"] {
			curBilling.Cycle = *cycle
		}
		if seen["allowance"] {
			curBilling.Allowance = *allowance
		}
		if seen["expires-at"] {
			curBilling.ExpiresAt = *expiresAt
		}
		if err := curBilling.Validate(); err != nil {
			return err
		}
		if normalized := curBilling.Normalized(); normalized != nil {
			req.Billing = normalized
		} else {
			req.Billing = &api.PlanBilling{}
		}
	}

	body, err := json.Marshal(req)
	if err != nil {
		return err
	}
	raw, err := gatewayFetch(cfg, http.MethodPost, "/v1/gateway/plans/"+url.PathEscape(planID)+"/metadata", bytes.NewReader(body))
	if err != nil {
		return err
	}
	if !usePretty {
		fmt.Fprintln(out, strings.TrimSpace(string(raw)))
		return nil
	}
	var updated shared.GatewayPlanStatus
	if err := json.Unmarshal(raw, &updated); err != nil {
		fmt.Fprintln(out, string(raw))
		return nil
	}
	printGatewayPlanPretty(out, updated, time.Now())
	return nil
}

func fetchPlanBilling(cfg *clientConfig, planID string) (*api.PlanBilling, error) {
	raw, err := gatewayFetch(cfg, http.MethodGet, "/v1/gateway/plans", nil)
	if err != nil {
		return nil, err
	}
	var list shared.GatewayPlanListResponse
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, err
	}
	for _, p := range list.Plans {
		if p.ID == planID {
			return p.Billing.Clone(), nil
		}
	}
	return nil, fmt.Errorf("plan %q not found", planID)
}
