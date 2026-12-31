package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lidessen/crabbro/internal/gateway/sim"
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
