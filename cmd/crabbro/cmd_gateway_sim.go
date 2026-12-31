package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/gateway/sim"
	"github.com/lidessen/crabbro/internal/shared"
	"github.com/lidessen/crabbro/pkg/api"
)

func cmdGatewaySim(cfg *clientConfig, args []string) error {
	fs := flag.NewFlagSet("gateway sim", flag.ContinueOnError)
	configDir := fs.String("config-dir", "", "Gateway config directory (default: ~/.crabbro/gateway)")
	compareDir := fs.String("compare", "", "Candidate gateway config directory for same-trace A/B comparison")
	usageDB := fs.String("usage-db", "", "Path to usage.db ledger (default: <config-dir>/usage.db)")
	window := fs.String("window", "7d", "Replay lookback window (e.g. 24h, 7d, 30d)")
	untilRaw := fs.String("until", "", "End timestamp in RFC3339 format (default: latest usage.db row)")
	scenario := fs.String("scenario", "", "Built-in stress scenario (5h-spike, primary-429-outage, eom-usd-squeeze, expiring-sprint, peak-slowdown)")
	listScenarios := fs.Bool("list-scenarios", false, "List built-in synthetic stress scenarios and exit")
	peakSlowdown := fs.Float64("peak-slowdown", 1.0, "Slowdown factor >= 1.0 applied during the busiest hour")
	seed := fs.Int64("seed", 42, "Random seed for synthetic scenarios")
	quotaProfile := fs.String("quota-profile", "", "Path to quota profile JSON or /v1/gateway/plans snapshot (default: auto-fetch live daemon; 'none' disables)")
	asJSON := fs.Bool("json", false, "Emit JSON output")
	pretty := fs.Bool("pretty", false, "Human-readable output")
	var speedOverridesRaw multiStringFlag
	fs.Var(&speedOverridesRaw, "speed-override", "Override channel speed as plan/model=tok_s[,ttft_ms] or *=tok_s[,ttft_ms] (repeatable)")

	if err := parseFlags(fs, reorderFlags(fs, args)); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return usageErrorf("usage.invalid_arguments", "unexpected arguments: %s", strings.Join(fs.Args(), " "))
	}
	usePretty := cfg.isPretty(*pretty) && !*asJSON

	if *listScenarios {
		items := sim.BuiltinScenarios()
		if !usePretty {
			return json.NewEncoder(cmdStdout()).Encode(items)
		}
		rows := make([][]string, 0, len(items))
		for _, item := range items {
			rows = append(rows, []string{item.Name, item.Description})
		}
		return writeHumanTable(cmdStdout(), []string{"SCENARIO", "DESCRIPTION"}, rows)
	}

	winDur, err := config.ParseDuration(*window)
	if err != nil || winDur <= 0 {
		return usageErrorf("usage.invalid_value", "invalid --window duration %q (expected e.g. 24h, 7d)", *window)
	}
	var until time.Time
	if strings.TrimSpace(*untilRaw) != "" {
		t, parseErr := time.Parse(time.RFC3339, strings.TrimSpace(*untilRaw))
		if parseErr != nil {
			return usageErrorf("usage.invalid_value", "invalid --until RFC3339 timestamp %q", *untilRaw)
		}
		until = t.UTC()
	}
	if *peakSlowdown < 1.0 {
		return usageErrorf("usage.invalid_value", "--peak-slowdown must be >= 1.0")
	}

	var overrides []sim.SpeedOverride
	for _, raw := range speedOverridesRaw {
		ov, ovErr := sim.ParseSpeedOverride(raw)
		if ovErr != nil {
			return usageErrorf("usage.invalid_value", "%s", ovErr.Error())
		}
		overrides = append(overrides, ov)
	}

	dir := strings.TrimSpace(*configDir)
	if dir == "" {
		dir = shared.HomePath("gateway")
	}

	qp := strings.TrimSpace(*quotaProfile)
	opts := sim.Options{
		ConfigDir:        dir,
		CandidateDir:     strings.TrimSpace(*compareDir),
		UsageDBPath:      strings.TrimSpace(*usageDB),
		Window:           winDur,
		WindowLabel:      *window,
		Until:            until,
		ScenarioName:     strings.TrimSpace(*scenario),
		PeakSlowdown:     *peakSlowdown,
		SpeedOverrides:   overrides,
		QuotaProfilePath: qp,
		Seed:             *seed,
	}

	ctx := context.Background()
	if opts.ScenarioName == "" && qp == "" {
		opts.LiveQuotas = fetchLiveGatewayQuotas(ctx, cfg)
	}
	if opts.CandidateDir != "" {
		report, runErr := sim.RunCompare(ctx, opts)
		if runErr != nil {
			return fmt.Errorf("gateway sim: %w", runErr)
		}
		if usePretty {
			sim.FormatCompare(cmdStdout(), report)
			return nil
		}
		return json.NewEncoder(cmdStdout()).Encode(report)
	}

	card, runErr := sim.Run(ctx, opts)
	if runErr != nil {
		return fmt.Errorf("gateway sim: %w", runErr)
	}
	if usePretty {
		sim.FormatScorecard(cmdStdout(), card)
		return nil
	}
	return json.NewEncoder(cmdStdout()).Encode(card)
}

func fetchLiveGatewayQuotas(ctx context.Context, cfg *clientConfig) []api.GatewayPlanStatus {
	if cfg == nil {
		return nil
	}
	qctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	raw, err := gatewayFetchContext(qctx, cfg, http.MethodGet, "/v1/gateway/plans", nil)
	if err != nil {
		return nil
	}
	var plans []api.GatewayPlanStatus
	if err := json.Unmarshal(raw, &plans); err == nil {
		return plans
	}
	var envelope struct {
		Plans []api.GatewayPlanStatus `json:"plans"`
	}
	if err := json.Unmarshal(raw, &envelope); err == nil && len(envelope.Plans) > 0 {
		return envelope.Plans
	}
	return nil
}
