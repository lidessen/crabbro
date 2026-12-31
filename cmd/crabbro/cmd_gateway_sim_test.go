package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lidessen/crabbro/internal/gateway/ledger"
	"github.com/lidessen/crabbro/internal/gateway/protocol"
	"github.com/lidessen/crabbro/internal/gateway/sim"
	"github.com/lidessen/crabbro/pkg/api"
)

func writeSimTestConfig(t *testing.T, primaryFirst string) string {
	t.Helper()
	dir := t.TempDir()
	mustWrite := func(rel, body string) {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	mustWrite("plans/a.yaml", `version: 1
id: a
provider: anthropic
credential: key_a
billing:
  kind: subscription
  cycle: monthly
  allowance: expiring
limits:
  concurrency: 4
endpoints:
  anthropic:
    baseUrl: https://a.example
models:
  claude-sonnet-4-6:
    tier: strong
    contextWindow: 200000
    capabilities:
      tools: true
      promptCache: true
`)
	mustWrite("plans/b.yaml", `version: 1
id: b
provider: anthropic
credential: key_b
billing:
  kind: pay-as-you-go
  cycle: usage
  allowance: metered
limits:
  concurrency: 4
endpoints:
  anthropic:
    baseUrl: https://b.example
models:
  claude-sonnet-4-6:
    tier: strong
    contextWindow: 200000
    capabilities:
      tools: true
      promptCache: true
`)
	second := "b"
	if primaryFirst == "b" {
		second = "a"
	}
	mustWrite("routes/default.yaml", `version: 1
id: default
priority: 10
match:
  protocols: [anthropic]
  models: ["*"]
policy:
  preset: balanced
targets:
  - plan: `+primaryFirst+`
    model: claude-sonnet-4-6
    priority: 10
  - plan: `+second+`
    model: claude-sonnet-4-6
    priority: 20
`)
	return dir
}

func TestGatewaySimCLI(t *testing.T) {
	out := captureStdout(func() {
		if err := cmdGateway(&clientConfig{}, []string{"sim", "--list-scenarios"}); err != nil {
			t.Fatalf("list-scenarios: %v", err)
		}
	})
	var infos []sim.ScenarioInfo
	if err := json.Unmarshal([]byte(out), &infos); err != nil || len(infos) < 4 {
		t.Fatalf("unexpected scenarios JSON: %s (err=%v)", out, err)
	}

	baseDir := writeSimTestConfig(t, "a")
	candDir := writeSimTestConfig(t, "b")

	jsonOut := captureStdout(func() {
		if err := cmdGateway(&clientConfig{}, []string{"sim", "--config-dir", baseDir, "--scenario", "5h-spike"}); err != nil {
			t.Fatalf("sim json: %v", err)
		}
	})
	var card sim.Scorecard
	if err := json.Unmarshal([]byte(jsonOut), &card); err != nil {
		t.Fatalf("unmarshal scorecard: %v\n%s", err, jsonOut)
	}
	if card.TotalRequests == 0 || len(card.RoutePlanMatrix) == 0 {
		t.Fatalf("expected non-empty scorecard: %+v", card)
	}

	cmpOut := captureStdout(func() {
		if err := cmdGateway(&clientConfig{}, []string{"sim", "--config-dir", baseDir, "--compare", candDir, "--scenario", "primary-429-outage", "--pretty"}); err != nil {
			t.Fatalf("sim compare pretty: %v", err)
		}
	})
	for _, want := range []string{"Gateway Policy Simulation A/B Comparison", "Pay-per-token USD", "Route x Plan Traffic Shift"} {
		if !strings.Contains(cmpOut, want) {
			t.Fatalf("compare output missing %q:\n%s", want, cmpOut)
		}
	}

	for _, bad := range [][]string{
		{"sim", "--window", "bogus"},
		{"sim", "--peak-slowdown", "0.5"},
		{"sim", "--speed-override", "invalid"},
		{"sim", "extra-arg"},
	} {
		if err := cmdGateway(&clientConfig{}, bad); err == nil {
			t.Errorf("expected error for args %v", bad)
		}
	}
}

func TestGatewaySimCLILiveQuotaAutoFetchAndProfile(t *testing.T) {
	dir := writeSimTestConfig(t, "a")
	usagePath := filepath.Join(dir, "usage.db")
	rw, err := ledger.Open(usagePath, 30*24*time.Hour)
	if err != nil {
		t.Fatalf("open usage.db: %v", err)
	}
	base := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	for _, e := range []ledger.UsageEntry{
		{Timestamp: base, PlanID: "a", Model: "claude-sonnet-4-6", Protocol: protocol.ProtocolAnthropic, RouteID: "default", SessionKey: "s1", Status: 200, InputTokens: 2000, OutputTokens: 300, TTFTMs: 400, GenMs: 2000, DurationMs: 2400},
		{Timestamp: base.Add(time.Minute), PlanID: ledger.RouterPlanID, Model: "bad-model", Protocol: protocol.ProtocolAnthropic, RouteID: "", Status: 403, ErrorKind: "permission_denied"},
	} {
		if err := rw.Record(e); err != nil {
			t.Fatalf("Record: %v", err)
		}
	}
	if err := rw.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	resetAt := base.Add(24 * time.Hour)
	live := []api.GatewayPlanStatus{
		{
			ID: "a",
			RemoteQuota: &api.RemoteQuotaJSON{
				Windows: []api.RemoteQuotaWindow{
					{Name: "Token Pass", Note: "$10.00 of $25.00 remaining", ResetAt: &resetAt},
				},
			},
		},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/gateway/plans" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		// Real daemon GET /v1/gateway/plans returns {"plans": [...]}.
		_ = json.NewEncoder(w).Encode(api.GatewayPlanListResponse{Plans: live})
	}))
	defer srv.Close()

	cfg := &clientConfig{
		TCP:         strings.TrimPrefix(srv.URL, "http://"),
		TCPExplicit: true,
		UDSExplicit: true,
		UDS:         "",
		Token:       "test-token",
	}
	cfg.UDSExplicit = false

	// 1. Auto-fetch live daemon /v1/gateway/plans (envelope shape).
	jsonOut := captureStdout(func() {
		if err := cmdGateway(cfg, []string{"sim", "--config-dir", dir, "--window", "7d", "--json"}); err != nil {
			t.Fatalf("sim auto-fetch: %v", err)
		}
	})
	var card sim.Scorecard
	if err := json.Unmarshal([]byte(jsonOut), &card); err != nil {
		t.Fatalf("unmarshal: %v\n%s", err, jsonOut)
	}
	if card.HistoricalUnmatched != 1 || card.Simulated502s != 0 {
		t.Fatalf("expected 1 historical-unmatched and 0 sim-502, got %+v", card)
	}
	foundA := false
	for _, pb := range card.PlanQuotaBounds {
		if pb.Plan == "a" && pb.Bounded && pb.Source == "remote-usd" {
			foundA = true
		}
	}
	if !foundA {
		t.Fatalf("expected plan a bounded via remote-usd from live daemon envelope, got %+v", card.PlanQuotaBounds)
	}

	// 1b. Bare array response from older/custom endpoints still decodes.
	bareSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(live)
	}))
	defer bareSrv.Close()
	bareCfg := &clientConfig{
		TCP:         strings.TrimPrefix(bareSrv.URL, "http://"),
		TCPExplicit: true,
		Token:       "test-token",
	}
	bareOut := captureStdout(func() {
		if err := cmdGateway(bareCfg, []string{"sim", "--config-dir", dir, "--window", "7d", "--json"}); err != nil {
			t.Fatalf("sim auto-fetch bare array: %v", err)
		}
	})
	var bareCard sim.Scorecard
	if err := json.Unmarshal([]byte(bareOut), &bareCard); err != nil {
		t.Fatalf("unmarshal bare: %v\n%s", err, bareOut)
	}
	foundBareA := false
	for _, pb := range bareCard.PlanQuotaBounds {
		if pb.Plan == "a" && pb.Bounded && pb.Source == "remote-usd" {
			foundBareA = true
		}
	}
	if !foundBareA {
		t.Fatalf("expected plan a bounded via remote-usd from bare array, got %+v", bareCard.PlanQuotaBounds)
	}

	// 1c. Failed live auto-fetch surfaces a clear note instead of silently falling back.
	errSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"error":"unexpected"}`))
	}))
	defer errSrv.Close()
	errCfg := &clientConfig{
		TCP:         strings.TrimPrefix(errSrv.URL, "http://"),
		TCPExplicit: true,
		Token:       "test-token",
	}
	errOut := captureStdout(func() {
		if err := cmdGateway(errCfg, []string{"sim", "--config-dir", dir, "--window", "7d", "--json"}); err != nil {
			t.Fatalf("sim auto-fetch error fallback: %v", err)
		}
	})
	var errCard sim.Scorecard
	if err := json.Unmarshal([]byte(errOut), &errCard); err != nil {
		t.Fatalf("unmarshal errCard: %v\n%s", err, errOut)
	}
	hasFetchNote := false
	for _, n := range errCard.Notes {
		if strings.Contains(n, "live quota auto-fetch failed") {
			hasFetchNote = true
		}
	}
	if !hasFetchNote {
		t.Fatalf("expected scorecard Notes to contain live quota auto-fetch failure, got %+v", errCard.Notes)
	}

	// 2. --quota-profile none disables auto-fetch.
	noneOut := captureStdout(func() {
		if err := cmdGateway(cfg, []string{"sim", "--config-dir", dir, "--window", "7d", "--quota-profile", "none", "--json"}); err != nil {
			t.Fatalf("sim quota-profile none: %v", err)
		}
	})
	var noneCard sim.Scorecard
	if err := json.Unmarshal([]byte(noneOut), &noneCard); err != nil {
		t.Fatalf("unmarshal none: %v\n%s", err, noneOut)
	}
	for _, pb := range noneCard.PlanQuotaBounds {
		if pb.Bounded {
			t.Fatalf("expected all plans unbounded with --quota-profile none, got %+v", noneCard.PlanQuotaBounds)
		}
	}

	// 3. Explicit --quota-profile file overrides live daemon snapshot.
	profFile := filepath.Join(dir, "profile.json")
	if err := os.WriteFile(profFile, []byte(`{"plans":{"a":{"windows":[{"name":"5 hours","duration":"5h","resetSchedule":"fixed","maxTokens":500000}]}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	prettyOut := captureStdout(func() {
		if err := cmdGateway(cfg, []string{"sim", "--config-dir", dir, "--window", "7d", "--quota-profile", profFile, "--pretty"}); err != nil {
			t.Fatalf("sim quota-profile pretty: %v", err)
		}
	})
	for _, want := range []string{"1 historical-unmatched", "Quota Capacity Bounds (1 bounded | 1 unbounded)", "profile", "500000 tok"} {
		if !strings.Contains(prettyOut, want) {
			t.Fatalf("pretty output missing %q:\n%s", want, prettyOut)
		}
	}
}
