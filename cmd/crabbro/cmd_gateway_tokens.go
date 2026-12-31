package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/lidessen/crabbro/internal/shared"
)

type multiStringFlag []string

func (m *multiStringFlag) String() string {
	return strings.Join(*m, ",")
}

func (m *multiStringFlag) Set(val string) error {
	for _, part := range strings.Split(val, ",") {
		if s := strings.TrimSpace(part); s != "" {
			*m = append(*m, s)
		}
	}
	return nil
}

type repeatedFlag []string

func (r *repeatedFlag) String() string {
	return strings.Join(*r, ", ")
}

func (r *repeatedFlag) Set(val string) error {
	if s := strings.TrimSpace(val); s != "" {
		*r = append(*r, s)
	}
	return nil
}

const gatewayTokenUsage = `usage: crabbro gateway token <subcommand> [options]

Subcommands:
  list                              List named gateway access tokens
  show <id>                         Show metadata and live limit usage for one token
  create <id> [options]             Create a scoped gateway token (prints secret once)
  update <id> [options]             Update scope, limits, description, or expiry
  enable <id>                       Enable a disabled token
  disable <id>                      Disable a token without deleting it
  rotate <id>                       Mint a new secret for a token (prints secret once)
  revoke <id>                       Permanently delete a token (--yes/-y, --dry-run/-n)

Scope & limit options (create / update):
  --plans <p1,p2>                   Allow direct access to named plans (repeatable)
  --routes <r1,r2>                  Allow named routes (repeatable)
  --all                             Grant unrestricted access to all plans and routes
  --limit <spec>                    Quota limit (repeatable), e.g. $5/24h, 100req/1h,
                                    500ktok/24h, or cost_usd:5:24h:sliding:reject
  --expires-in <duration>           Relative expiry (e.g. 24h, 7d, 30d)
  --expires-at <rfc3339>            Absolute expiry timestamp (RFC3339)
  --description <text>              Optional human note
  --json                            Emit raw JSON response`

func gatewayTokensCmd(cfg *clientConfig, args []string) error {
	return gatewayTokensCmdTo(cfg, args, cmdStdout())
}

func gatewayTokensCmdTo(cfg *clientConfig, args []string, out io.Writer) error {
	if len(args) == 0 {
		return gatewayTokenList(cfg, nil, out)
	}
	switch args[0] {
	case "help", "--help", "-h":
		fmt.Fprintln(out, gatewayTokenUsage)
		return nil
	case "list", "ls":
		return gatewayTokenList(cfg, args[1:], out)
	case "show", "get":
		return gatewayTokenShow(cfg, args[1:], out)
	case "create", "add":
		return gatewayTokenCreate(cfg, args[1:], out)
	case "update", "edit":
		return gatewayTokenUpdate(cfg, args[1:], out)
	case "enable":
		return gatewayTokenToggle(cfg, args[1:], true, out)
	case "disable":
		return gatewayTokenToggle(cfg, args[1:], false, out)
	case "rotate":
		return gatewayTokenRotate(cfg, args[1:], out)
	case "revoke", "delete", "rm":
		return gatewayTokenRevoke(cfg, args[1:], out)
	default:
		return unknownCommandError("gateway token", args[0], []string{"list", "show", "create", "update", "enable", "disable", "rotate", "revoke"})
	}
}

// splitPositionalID allows both `<id> --flag val` and `--flag val <id>`.
func splitPositionalID(args []string) (string, []string) {
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		return args[0], args[1:]
	}
	return "", args
}

func resolvePositionalID(leading string, fs *flag.FlagSet, usage string) (string, error) {
	id := strings.TrimSpace(leading)
	switch fs.NArg() {
	case 0:
		if id == "" {
			return "", usageErrorf("usage.missing_argument", "usage: %s", usage)
		}
		return id, nil
	case 1:
		if id != "" {
			return "", usageErrorf("usage.invalid_arguments", "unexpected extra argument %q\nusage: %s", fs.Arg(0), usage)
		}
		return strings.TrimSpace(fs.Arg(0)), nil
	default:
		return "", usageErrorf("usage.invalid_arguments", "unexpected arguments: %s\nusage: %s", strings.Join(fs.Args(), " "), usage)
	}
}

func gatewayTokenList(cfg *clientConfig, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("gateway token list", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "Emit raw JSON")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return usageErrorf("usage.invalid_arguments", "unexpected arguments: %s", strings.Join(fs.Args(), " "))
	}
	raw, err := gatewayFetch(cfg, http.MethodGet, "/v1/gateway/tokens", nil)
	if err != nil {
		return err
	}
	if cfg.isJSON(*asJSON) {
		fmt.Fprintln(out, string(raw))
		return nil
	}
	var resp shared.GatewayTokenListResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		fmt.Fprintln(out, string(raw))
		return nil
	}
	if len(resp.Tokens) == 0 {
		return writeHumanTable(out, []string{"ID", "PREFIX", "STATUS", "SCOPE", "LIMITS", "EXPIRES", "LAST USED", "DESCRIPTION"}, nil)
	}
	rows := make([][]string, 0, len(resp.Tokens))
	for _, tok := range resp.Tokens {
		rows = append(rows, []string{
			tok.ID,
			tok.Prefix + "...",
			formatTokenStatus(tok),
			formatTokenScope(tok),
			formatTokenLimits(tok),
			formatOptionalTime(tok.ExpiresAt),
			formatTokenLastUsed(tok),
			tok.Description,
		})
	}
	return writeHumanTable(out, []string{"ID", "PREFIX", "STATUS", "SCOPE", "LIMITS", "EXPIRES", "LAST USED", "DESCRIPTION"}, rows)
}

func gatewayTokenShow(cfg *clientConfig, args []string, out io.Writer) error {
	leading, rest := splitPositionalID(args)
	fs := flag.NewFlagSet("gateway token show", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "Emit raw JSON")
	if err := parseFlags(fs, rest); err != nil {
		return err
	}
	id, err := resolvePositionalID(leading, fs, "crabbro gateway token show <id> [--json]")
	if err != nil {
		return err
	}
	raw, err := gatewayFetch(cfg, http.MethodGet, "/v1/gateway/tokens/"+url.PathEscape(id), nil)
	if err != nil {
		return err
	}
	if cfg.isJSON(*asJSON) {
		fmt.Fprintln(out, string(raw))
		return nil
	}
	var tok shared.GatewayTokenSummary
	if err := json.Unmarshal(raw, &tok); err != nil {
		fmt.Fprintln(out, string(raw))
		return nil
	}
	renderTokenDetail(out, tok)
	return nil
}

func gatewayTokenCreate(cfg *clientConfig, args []string, out io.Writer) error {
	leading, rest := splitPositionalID(args)
	fs := flag.NewFlagSet("gateway token create", flag.ContinueOnError)
	var plans multiStringFlag
	var routes multiStringFlag
	var rawLimits repeatedFlag
	fs.Var(&plans, "plans", "Allowed direct plan IDs (comma-separated or repeatable)")
	fs.Var(&routes, "routes", "Allowed route IDs (comma-separated or repeatable)")
	fs.Var(&rawLimits, "limit", "Quota limit spec (repeatable), e.g. $5/24h, 100req/1h, 500ktok/24h")
	allowAll := fs.Bool("all", false, "Grant unrestricted access to all plans and routes")
	desc := fs.String("description", "", "Optional description")
	descAlias := fs.String("desc", "", "Optional description")
	expiresIn := fs.String("expires-in", "", "Relative expiration duration (e.g. 24h, 7d)")
	expiresAt := fs.String("expires-at", "", "Absolute expiration RFC3339 timestamp")
	asJSON := fs.Bool("json", false, "Emit raw JSON")
	if err := parseFlags(fs, rest); err != nil {
		return err
	}
	id, err := resolvePositionalID(leading, fs, "crabbro gateway token create <id> [--plans p1,p2] [--routes r1,r2] [--all] [--limit $5/24h]")
	if err != nil {
		return err
	}
	if *allowAll && (len(plans) > 0 || len(routes) > 0) {
		return usageErrorf("usage.invalid_arguments", "cannot combine --all with --plans or --routes")
	}
	if !*allowAll && len(plans) == 0 && len(routes) == 0 {
		return usageErrorf("usage.missing_argument", "scope is required: specify --plans, --routes, or explicit --all")
	}
	limits, err := parseTokenLimitSpecs(rawLimits)
	if err != nil {
		return usageErrorf("usage.invalid_value", "%v", err)
	}
	description := strings.TrimSpace(*desc)
	if description == "" {
		description = strings.TrimSpace(*descAlias)
	}

	req := shared.GatewayTokenCreateRequest{
		ID:          id,
		Description: description,
		AllowAll:    *allowAll,
		AllowPlans:  plans,
		AllowRoutes: routes,
		Limits:      limits,
		ExpiresAt:   strings.TrimSpace(*expiresAt),
		ExpiresIn:   strings.TrimSpace(*expiresIn),
	}
	payload, err := json.Marshal(req)
	if err != nil {
		return err
	}
	raw, err := gatewayFetch(cfg, http.MethodPost, "/v1/gateway/tokens", bytes.NewReader(payload))
	if err != nil {
		return err
	}
	if cfg.isJSON(*asJSON) {
		fmt.Fprintln(out, string(raw))
		return nil
	}
	var resp shared.GatewayTokenSecretResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		fmt.Fprintln(out, string(raw))
		return nil
	}
	fmt.Fprintf(out, "Created gateway token %q\n", humanText(resp.Token.ID))
	fmt.Fprintf(out, "Secret (shown once, not stored in plaintext):\n  %s\n\n", resp.Secret)
	renderTokenDetail(out, resp.Token)
	return nil
}

func gatewayTokenUpdate(cfg *clientConfig, args []string, out io.Writer) error {
	leading, rest := splitPositionalID(args)
	fs := flag.NewFlagSet("gateway token update", flag.ContinueOnError)
	var plans multiStringFlag
	var routes multiStringFlag
	var rawLimits repeatedFlag
	fs.Var(&plans, "plans", "Replace allowed direct plan IDs")
	fs.Var(&routes, "routes", "Replace allowed route IDs")
	fs.Var(&rawLimits, "limit", "Replace quota limits (repeatable)")
	allowAll := fs.Bool("all", false, "Grant unrestricted access to all plans and routes")
	clearPlans := fs.Bool("clear-plans", false, "Clear allowed direct plan IDs")
	clearRoutes := fs.Bool("clear-routes", false, "Clear allowed route IDs")
	clearLimits := fs.Bool("clear-limits", false, "Remove all inline limits")
	desc := fs.String("description", "", "Update description")
	descAlias := fs.String("desc", "", "Update description")
	expiresIn := fs.String("expires-in", "", "Set relative expiration duration")
	expiresAt := fs.String("expires-at", "", "Set absolute expiration RFC3339 timestamp")
	clearExpiry := fs.Bool("clear-expiry", false, "Remove token expiration")
	asJSON := fs.Bool("json", false, "Emit raw JSON")
	if err := parseFlags(fs, rest); err != nil {
		return err
	}
	id, err := resolvePositionalID(leading, fs, "crabbro gateway token update <id> [options]")
	if err != nil {
		return err
	}

	visited := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { visited[f.Name] = true })

	req := shared.GatewayTokenUpdateRequest{ClearExpiry: *clearExpiry}
	if visited["description"] {
		v := strings.TrimSpace(*desc)
		req.Description = &v
	} else if visited["desc"] {
		v := strings.TrimSpace(*descAlias)
		req.Description = &v
	}
	if visited["all"] {
		v := *allowAll
		req.AllowAll = &v
	}
	if visited["plans"] || *clearPlans {
		p := []string(plans)
		if *clearPlans {
			p = []string{}
		}
		req.AllowPlans = &p
		if !visited["all"] {
			f := false
			req.AllowAll = &f
		}
	}
	if visited["routes"] || *clearRoutes {
		rt := []string(routes)
		if *clearRoutes {
			rt = []string{}
		}
		req.AllowRoutes = &rt
		if !visited["all"] {
			f := false
			req.AllowAll = &f
		}
	}
	if visited["limit"] || *clearLimits {
		var lims []shared.GatewayTokenLimit
		if !*clearLimits {
			lims, err = parseTokenLimitSpecs(rawLimits)
			if err != nil {
				return usageErrorf("usage.invalid_value", "%v", err)
			}
		} else {
			lims = []shared.GatewayTokenLimit{}
		}
		req.Limits = &lims
	}
	if visited["expires-at"] {
		v := strings.TrimSpace(*expiresAt)
		req.ExpiresAt = &v
	}
	if visited["expires-in"] {
		v := strings.TrimSpace(*expiresIn)
		req.ExpiresIn = &v
	}

	payload, err := json.Marshal(req)
	if err != nil {
		return err
	}
	raw, err := gatewayFetch(cfg, http.MethodPatch, "/v1/gateway/tokens/"+url.PathEscape(id), bytes.NewReader(payload))
	if err != nil {
		return err
	}
	if cfg.isJSON(*asJSON) {
		fmt.Fprintln(out, string(raw))
		return nil
	}
	var tok shared.GatewayTokenSummary
	if err := json.Unmarshal(raw, &tok); err != nil {
		fmt.Fprintln(out, string(raw))
		return nil
	}
	fmt.Fprintf(out, "Updated gateway token %q\n", humanText(tok.ID))
	renderTokenDetail(out, tok)
	return nil
}

func gatewayTokenToggle(cfg *clientConfig, args []string, enabled bool, out io.Writer) error {
	verb := "disable"
	if enabled {
		verb = "enable"
	}
	leading, rest := splitPositionalID(args)
	fs := flag.NewFlagSet("gateway token "+verb, flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "Emit raw JSON")
	if err := parseFlags(fs, rest); err != nil {
		return err
	}
	id, err := resolvePositionalID(leading, fs, fmt.Sprintf("crabbro gateway token %s <id> [--json]", verb))
	if err != nil {
		return err
	}
	payload, err := json.Marshal(shared.GatewayTokenToggleRequest{Enabled: enabled})
	if err != nil {
		return err
	}
	raw, err := gatewayFetch(cfg, http.MethodPost, "/v1/gateway/tokens/"+url.PathEscape(id)+"/toggle", bytes.NewReader(payload))
	if err != nil {
		return err
	}
	if cfg.isJSON(*asJSON) {
		fmt.Fprintln(out, string(raw))
		return nil
	}
	var tok shared.GatewayTokenSummary
	if err := json.Unmarshal(raw, &tok); err != nil {
		fmt.Fprintln(out, string(raw))
		return nil
	}
	state := "disabled"
	if tok.Enabled {
		state = "enabled"
	}
	fmt.Fprintf(out, "Gateway token %q is now %s\n", humanText(tok.ID), state)
	return nil
}

func gatewayTokenRotate(cfg *clientConfig, args []string, out io.Writer) error {
	leading, rest := splitPositionalID(args)
	fs := flag.NewFlagSet("gateway token rotate", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "Emit raw JSON")
	if err := parseFlags(fs, rest); err != nil {
		return err
	}
	id, err := resolvePositionalID(leading, fs, "crabbro gateway token rotate <id> [--json]")
	if err != nil {
		return err
	}
	raw, err := gatewayFetch(cfg, http.MethodPost, "/v1/gateway/tokens/"+url.PathEscape(id)+"/rotate", nil)
	if err != nil {
		return err
	}
	if cfg.isJSON(*asJSON) {
		fmt.Fprintln(out, string(raw))
		return nil
	}
	var resp shared.GatewayTokenSecretResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		fmt.Fprintln(out, string(raw))
		return nil
	}
	fmt.Fprintf(out, "Rotated gateway token %q (previous secret invalidated immediately)\n", humanText(resp.Token.ID))
	fmt.Fprintf(out, "New secret (shown once, not stored in plaintext):\n  %s\n", resp.Secret)
	return nil
}

func gatewayTokenRevoke(cfg *clientConfig, args []string, out io.Writer) error {
	leading, rest := splitPositionalID(args)
	fs := flag.NewFlagSet("gateway token revoke", flag.ContinueOnError)
	opts := addDestructiveJSONFlags(fs)
	if err := parseFlags(fs, reorderFlags(fs, rest)); err != nil {
		return err
	}
	id, err := resolvePositionalID(leading, fs, "crabbro gateway token revoke <id> [--json] [--yes|-y] [--dry-run|-n]")
	if err != nil {
		return err
	}
	asJSON := isJSONOutput(opts.JSON)
	if opts.DryRun {
		if err := validateGatewayTokenTarget(rootCtx, cfg, id); err != nil {
			return err
		}
		return writeDryRunResult(out, asJSON, "revoke_token", id, fmt.Sprintf("revoke gateway token %q", id))
	}
	if err := opts.requireConfirmation(fmt.Sprintf("revoke gateway token %q", id)); err != nil {
		return err
	}
	if err := validateGatewayTokenTarget(rootCtx, cfg, id); err != nil {
		return err
	}
	raw, err := gatewayFetchContext(rootCtx, cfg, http.MethodDelete, "/v1/gateway/tokens/"+url.PathEscape(id), nil)
	if err != nil {
		return err
	}
	if asJSON {
		return writeSuccessJSON(out, "revoke_token", id, httpJSONAny(raw))
	}
	_, err = fmt.Fprintf(out, "Revoked gateway token %q\n", humanText(id))
	return err
}

// parseTokenLimitSpecs parses shorthand or explicit limit flags:
//   - Shorthand: "$5/24h", "5usd/24h", "100req/1h", "500ktok/24h", "1mtok/24h"
//   - Explicit:  "cost_usd:5:24h[:sliding|fixed[:reject|throttle|warn]]"
func parseTokenLimitSpecs(specs []string) ([]shared.GatewayTokenLimit, error) {
	if len(specs) == 0 {
		return nil, nil
	}
	out := make([]shared.GatewayTokenLimit, 0, len(specs))
	for _, raw := range specs {
		lim, err := parseOneTokenLimit(raw)
		if err != nil {
			return nil, fmt.Errorf("invalid --limit %q: %w", raw, err)
		}
		out = append(out, lim)
	}
	return out, nil
}

func parseOneTokenLimit(raw string) (shared.GatewayTokenLimit, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return shared.GatewayTokenLimit{}, fmt.Errorf("empty limit spec")
	}
	if strings.Contains(s, ":") {
		parts := strings.Split(s, ":")
		if len(parts) < 3 || len(parts) > 5 {
			return shared.GatewayTokenLimit{}, fmt.Errorf("expected metric:amount:window[:windowMode[:action]]")
		}
		amt, err := strconv.ParseFloat(strings.TrimSpace(parts[1]), 64)
		if err != nil || amt <= 0 {
			return shared.GatewayTokenLimit{}, fmt.Errorf("invalid amount %q", parts[1])
		}
		lim := shared.GatewayTokenLimit{
			Metric: strings.ToLower(strings.TrimSpace(parts[0])),
			Amount: amt,
			Window: strings.TrimSpace(parts[2]),
		}
		if len(parts) >= 4 {
			lim.WindowMode = strings.ToLower(strings.TrimSpace(parts[3]))
		}
		if len(parts) == 5 {
			lim.Action = strings.ToLower(strings.TrimSpace(parts[4]))
		}
		return lim, nil
	}
	lhs, window, ok := strings.Cut(s, "/")
	if !ok || strings.TrimSpace(lhs) == "" || strings.TrimSpace(window) == "" {
		return shared.GatewayTokenLimit{}, fmt.Errorf("expected <amount>/<window> (e.g. $5/24h, 100req/1h, 500ktok/24h) or metric:amount:window")
	}
	lhs = strings.TrimSpace(lhs)
	window = strings.TrimSpace(window)
	lower := strings.ToLower(lhs)
	switch {
	case strings.HasPrefix(lower, "$"):
		amt, err := strconv.ParseFloat(strings.TrimSpace(lower[1:]), 64)
		if err != nil || amt <= 0 {
			return shared.GatewayTokenLimit{}, fmt.Errorf("invalid dollar amount %q", lhs)
		}
		return shared.GatewayTokenLimit{Metric: "cost_usd", Amount: amt, Window: window}, nil
	case strings.HasSuffix(lower, "usd"):
		amt, err := strconv.ParseFloat(strings.TrimSpace(strings.TrimSuffix(lower, "usd")), 64)
		if err != nil || amt <= 0 {
			return shared.GatewayTokenLimit{}, fmt.Errorf("invalid USD amount %q", lhs)
		}
		return shared.GatewayTokenLimit{Metric: "cost_usd", Amount: amt, Window: window}, nil
	case strings.HasSuffix(lower, "requests") || strings.HasSuffix(lower, "req"):
		num := strings.TrimSuffix(strings.TrimSuffix(lower, "requests"), "req")
		amt, err := strconv.ParseFloat(strings.TrimSpace(num), 64)
		if err != nil || amt <= 0 {
			return shared.GatewayTokenLimit{}, fmt.Errorf("invalid request count %q", lhs)
		}
		return shared.GatewayTokenLimit{Metric: "requests", Amount: amt, Window: window}, nil
	case strings.HasSuffix(lower, "tokens") || strings.HasSuffix(lower, "tok"):
		num := strings.TrimSpace(strings.TrimSuffix(strings.TrimSuffix(lower, "tokens"), "tok"))
		mult := 1.0
		switch {
		case strings.HasSuffix(num, "m"):
			mult = 1_000_000
			num = strings.TrimSuffix(num, "m")
		case strings.HasSuffix(num, "k"):
			mult = 1_000
			num = strings.TrimSuffix(num, "k")
		}
		amt, err := strconv.ParseFloat(strings.TrimSpace(num), 64)
		if err != nil || amt <= 0 {
			return shared.GatewayTokenLimit{}, fmt.Errorf("invalid token count %q", lhs)
		}
		return shared.GatewayTokenLimit{Metric: "tokens", Amount: amt * mult, Window: window}, nil
	default:
		return shared.GatewayTokenLimit{}, fmt.Errorf("unrecognized unit in %q (use $, usd, req, or tok)", lhs)
	}
}

func formatTokenStatus(tok shared.GatewayTokenSummary) string {
	switch {
	case !tok.Enabled:
		return "disabled"
	case tok.Expired:
		return "expired"
	default:
		return "active"
	}
}

func formatTokenScope(tok shared.GatewayTokenSummary) string {
	if tok.AllowAll {
		return "all"
	}
	var parts []string
	if len(tok.AllowPlans) > 0 {
		parts = append(parts, "plans:"+strings.Join(tok.AllowPlans, ","))
	}
	if len(tok.AllowRoutes) > 0 {
		parts = append(parts, "routes:"+strings.Join(tok.AllowRoutes, ","))
	}
	if len(parts) == 0 {
		return "none"
	}
	return strings.Join(parts, " ")
}

func formatLimitCompact(metric string, amount float64, window string) string {
	switch metric {
	case "cost_usd":
		return fmt.Sprintf("$%.2f/%s", amount, window)
	case "requests":
		return fmt.Sprintf("%.0freq/%s", amount, window)
	case "tokens":
		if amount >= 1_000_000 {
			return fmt.Sprintf("%.1fMtok/%s", amount/1_000_000, window)
		}
		if amount >= 1_000 {
			return fmt.Sprintf("%.0fktok/%s", amount/1_000, window)
		}
		return fmt.Sprintf("%.0ftok/%s", amount, window)
	default:
		return fmt.Sprintf("%s:%.2f/%s", metric, amount, window)
	}
}

func formatTokenLimits(tok shared.GatewayTokenSummary) string {
	if len(tok.Limits) == 0 {
		return "—"
	}
	parts := make([]string, 0, len(tok.Limits))
	for i, lim := range tok.Limits {
		s := formatLimitCompact(lim.Metric, lim.Amount, lim.Window)
		if i < len(tok.Usage) {
			u := tok.Usage[i]
			switch lim.Metric {
			case "cost_usd":
				s = fmt.Sprintf("$%.2f/$%.2f (%s)", u.Used, u.Limit, lim.Window)
			case "requests":
				s = fmt.Sprintf("%.0f/%.0freq (%s)", u.Used, u.Limit, lim.Window)
			default:
				s = fmt.Sprintf("%.0f/%.0ftok (%s)", u.Used, u.Limit, lim.Window)
			}
		}
		parts = append(parts, s)
	}
	return strings.Join(parts, ", ")
}

func formatOptionalTime(t *time.Time) string {
	if t == nil || t.IsZero() {
		return "—"
	}
	return t.Local().Format("2006-01-02 15:04")
}

func formatTokenLastUsed(tok shared.GatewayTokenSummary) string {
	if tok.LastUsedAt == nil || tok.LastUsedAt.IsZero() {
		return "never"
	}
	ts := tok.LastUsedAt.Local().Format("2006-01-02 15:04")
	if tok.LastUsedIP != "" {
		return ts + " (" + tok.LastUsedIP + ")"
	}
	return ts
}

func renderTokenDetail(out io.Writer, tok shared.GatewayTokenSummary) {
	rows := [][]string{
		{"ID", tok.ID},
		{"PREFIX", tok.Prefix + "..."},
		{"STATUS", formatTokenStatus(tok)},
		{"SCOPE", formatTokenScope(tok)},
	}
	if tok.Description != "" {
		rows = append(rows, []string{"DESCRIPTION", tok.Description})
	}
	if tok.ExpiresAt != nil {
		rows = append(rows, []string{"EXPIRES", tok.ExpiresAt.Local().Format(time.RFC3339)})
	}
	rows = append(rows,
		[]string{"CREATED", tok.CreatedAt.Local().Format(time.RFC3339)},
		[]string{"LAST USED", formatTokenLastUsed(tok)},
	)
	if len(tok.Limits) > 0 {
		rows = append(rows, []string{"LIMITS", formatTokenLimits(tok)})
	}
	_ = writeHumanTable(out, []string{"FIELD", "VALUE"}, rows)
}
