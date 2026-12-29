package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const samplePoliciesYAML = `version: 1
policies:
  - id: per-client-requests
    description: generic field policy
    match:
      - field: client_ip
        op: cidr
        values: ["10.0.0.0/8", "192.168.0.0/16"]
      - field: is_local
        op: bool
        value: true
      - field: model
        op: list
        values: ["gpt-4o", "claude-sonnet"]
      - field: api_key
        op: exact
        value: key-a
      - field: route
        op: string
        value: coding
    group_by: [client_ip, model]
    limit:
      metric: requests
      amount: 10
      window: 1m
      window_mode: sliding
      dynamic:
        mode: fair_share
      action: warn
      warn_header: X-Test-Policy
  - id: cost-budget
    group_by: []
    limit:
      metric: cost_usd
      amount: 2.5
      window: 1h
      window_mode: fixed
      dynamic:
        mode: elastic
      action: reject
      status: 429
    pricing:
      input_per_million: 3
      output_per_million: 15
`

func TestPolicyConfigAbsentIsZeroImpact(t *testing.T) {
	dir := t.TempDir()
	st := Open(dir)
	snap := st.Snapshot()
	if snap.Policies == nil || !snap.Policies.Empty() {
		t.Fatalf("expected empty policy set, got %+v", snap.Policies)
	}
	if diags, complete := st.Reload(); !complete || len(diags) != 0 {
		t.Fatalf("missing policies.yaml should be complete with no diagnostics: %v %+v", complete, diags)
	}
	if files, complete, err := st.Status(); err != nil || !complete || len(files) != 0 {
		t.Fatalf("status for absent policies: files=%+v complete=%v err=%v", files, complete, err)
	}
}

func TestPolicyConfigSchemaAndValidation(t *testing.T) {
	set, diags := ValidatePoliciesBytes(PoliciesFile, []byte(samplePoliciesYAML))
	if len(diags) != 0 {
		t.Fatalf("valid policies rejected: %+v", diags)
	}
	if len(set.All()) != 2 || len(set.Enabled()) != 2 {
		t.Fatalf("unexpected policy count: all=%d enabled=%d", len(set.All()), len(set.Enabled()))
	}
	first := set.Lookup("per-client-requests")
	if first == nil || len(first.Match) != 5 || first.EffectiveWindowMode() != PolicyWindowSliding ||
		first.EffectiveDynamicMode() != PolicyDynamicFairShare || first.EffectiveWarnHeader() != "X-Test-Policy" {
		t.Fatalf("unexpected first policy: %+v", first)
	}
	if got := first.Match[0].CIDRPrefixes(); len(got) != 2 {
		t.Fatalf("expected compiled CIDR prefixes, got %+v", got)
	}
	cost := set.Lookup("cost-budget")
	if cost == nil || cost.Limit.Metric != PolicyMetricCostUSD || cost.EffectiveDynamicMode() != PolicyDynamicElastic ||
		cost.EffectiveStatus() != 429 || cost.Pricing == nil {
		t.Fatalf("unexpected cost policy: %+v", cost)
	}

	cases := map[string]string{
		"unknown field": `version: 1
policies:
  - id: bad
    limit: {metric: requests, amount: 1, window: 1m, action: reject}
    unexpected: true
`,
		"bad version": `version: 2
policies: []
`,
		"bad cidr": `version: 1
policies:
  - id: bad-cidr
    match: [{field: client_ip, op: cidr, value: "not-a-cidr"}]
    limit: {metric: requests, amount: 1, window: 1m, action: reject}
`,
		"bad metric": `version: 1
policies:
  - id: bad-metric
    limit: {metric: bytes, amount: 1, window: 1m, action: reject}
`,
		"cost with zero pricing": `version: 1
policies:
  - id: bad-cost
    limit: {metric: cost_usd, amount: 1, window: 1m, action: reject}
    pricing: {input_per_million: 0}
`,
		"non-integer requests": `version: 1
policies:
  - id: bad-req
    limit: {metric: requests, amount: 1.5, window: 1m, action: reject}
`,
		"duplicate id": `version: 1
policies:
  - id: dup
    limit: {metric: requests, amount: 1, window: 1m, action: reject}
  - id: dup
    limit: {metric: tokens, amount: 1, window: 1m, action: reject}
`,
		"bad match op": `version: 1
policies:
  - id: bad-op
    match: [{field: model, op: regex, value: ".*"}]
    limit: {metric: requests, amount: 1, window: 1m, action: reject}
`,
		"bad group_by": `version: 1
policies:
  - id: bad-group
    group_by: [client_ip, client_ip]
    limit: {metric: requests, amount: 1, window: 1m, action: reject}
`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			if _, diags := ValidatePoliciesBytes(PoliciesFile, []byte(body)); len(diags) == 0 {
				t.Fatalf("expected diagnostics for %s", name)
			}
		})
	}

	// cost_usd without explicit pricing is valid and uses automatic model pricing.
	autoCost := `version: 1
policies:
  - id: auto-cost
    group_by: [client_ip]
    limit: {metric: cost_usd, amount: 2.0, window: 1d, action: reject}
`
	if set, diags := ValidatePoliciesBytes(PoliciesFile, []byte(autoCost)); len(diags) != 0 || set.Lookup("auto-cost").Pricing != nil {
		t.Fatalf("expected cost_usd without pricing to validate cleanly, diags=%+v", diags)
	}
}

func TestResolveModelPricingFallbackChain(t *testing.T) {
	modelPricing := &TokenPricing{InputPerMillion: 2.0, OutputPerMillion: 10.0}
	windowPricing := &TokenPricing{InputPerMillion: 0.5, OutputPerMillion: 1.5}
	plan := &Plan{Limits: LimitsSpec{Windows: []WindowSpec{{Duration: "1d", Pricing: windowPricing}}}}

	if got := ResolveModelPricing(&ModelSpec{Pricing: modelPricing, Tier: TierFast}, plan); got != modelPricing {
		t.Fatalf("expected explicit model pricing, got %+v", got)
	}
	if got := ResolveModelPricing(&ModelSpec{Tier: TierFast}, plan); got != windowPricing {
		t.Fatalf("expected plan window pricing, got %+v", got)
	}
	if got := ResolveModelPricing(&ModelSpec{Tier: TierFrontier}, &Plan{}); got.InputPerMillion != 3.0 || got.OutputPerMillion != 15.0 {
		t.Fatalf("expected frontier default pricing, got %+v", got)
	}
	if got := ResolveModelPricing(&ModelSpec{Tier: TierFast}, &Plan{}); got.InputPerMillion != 0.25 || got.OutputPerMillion != 1.0 {
		t.Fatalf("expected fast default pricing, got %+v", got)
	}
}

func TestPolicyConfigDraftCommitDiscardAndLastKnownGood(t *testing.T) {
	dir := t.TempDir()
	st := Open(dir)
	if err := st.Draft(KindPolicy, "other", []byte(samplePoliciesYAML)); err == nil {
		t.Fatal("non-policies id should be rejected")
	}
	if err := st.Draft(KindPolicy, PoliciesID, []byte(samplePoliciesYAML)); err != nil {
		t.Fatal(err)
	}
	if err := st.ValidateFile(KindPolicy, PoliciesID); len(err) != 0 {
		t.Fatalf("unexpected draft diagnostics: %+v", err)
	}
	if err := st.Commit(KindPolicy, PoliciesID); err != nil {
		t.Fatalf("commit valid policies: %v", err)
	}
	snap := st.Snapshot()
	if snap.Policies == nil || len(snap.Policies.All()) != 2 {
		t.Fatalf("committed policies missing from snapshot: %+v", snap.Policies)
	}
	files, complete, err := st.Status()
	if err != nil || !complete {
		t.Fatalf("status after commit: files=%+v complete=%v err=%v", files, complete, err)
	}
	found := false
	for _, f := range files {
		if f.Kind == KindPolicy && f.ID == PoliciesID && f.Live && f.Enabled {
			found = true
		}
	}
	if !found {
		t.Fatalf("policy status missing: %+v", files)
	}

	// Invalid draft is rejected on commit and live config remains untouched.
	bad := strings.Replace(samplePoliciesYAML, "amount: 10", "amount: -1", 1)
	if err := st.Draft(KindPolicy, PoliciesID, []byte(bad)); err != nil {
		t.Fatal(err)
	}
	if len(st.ValidateFile(KindPolicy, PoliciesID)) == 0 {
		t.Fatal("expected validation diagnostics for bad draft")
	}
	if err := st.Commit(KindPolicy, PoliciesID); err == nil {
		t.Fatal("commit of invalid policy draft should fail")
	}
	if len(st.Snapshot().Policies.All()) != 2 {
		t.Fatal("live policies changed after rejected commit")
	}
	if err := st.Discard(KindPolicy, PoliciesID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, PoliciesFile+".draft")); !os.IsNotExist(err) {
		t.Fatalf("draft still present: %v", err)
	}

	// Broken live file keeps last-known-good policies and reports diagnostics.
	if err := os.WriteFile(filepath.Join(dir, PoliciesFile), []byte("version: 1\npolicies: [bad"), 0o600); err != nil {
		t.Fatal(err)
	}
	diags, complete := st.Reload()
	if complete || len(diags) == 0 {
		t.Fatalf("expected incomplete reload for broken policies, complete=%v diags=%+v", complete, diags)
	}
	if len(st.Snapshot().Policies.All()) != 2 {
		t.Fatal("last-known-good policies were dropped")
	}

	// Removing policies.yaml clears policies cleanly with zero diagnostics.
	if err := os.Remove(filepath.Join(dir, PoliciesFile)); err != nil {
		t.Fatal(err)
	}
	diags, complete = st.Reload()
	if !complete || len(diags) != 0 {
		t.Fatalf("missing policies.yaml should be complete, complete=%v diags=%+v", complete, diags)
	}
	if !st.Snapshot().Policies.Empty() {
		t.Fatalf("expected empty policies after removal, got %+v", st.Snapshot().Policies)
	}

	// Reload picks up an atomic hot update without restarting the store.
	if err := st.Draft(KindPolicy, PoliciesID, []byte(samplePoliciesYAML)); err != nil {
		t.Fatal(err)
	}
	if err := st.Commit(KindPolicy, PoliciesID); err != nil {
		t.Fatal(err)
	}
	if len(st.Snapshot().Policies.All()) != 2 {
		t.Fatal("hot reload did not publish policies")
	}
}
