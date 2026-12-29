package policy

import (
	"context"
	"math"
	"sync"
	"testing"
	"time"

	"github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/shared"
)

type mapAttrs map[string]any

func (m mapAttrs) Lookup(field string) (any, bool) {
	v, ok := m[field]
	return v, ok
}

func mustPolicySet(t *testing.T, body string) *config.PolicySet {
	t.Helper()
	set, diags := config.ValidatePoliciesBytes(config.PoliciesFile, []byte(body))
	if len(diags) > 0 {
		t.Fatalf("policy validation failed: %+v", diags)
	}
	return set
}

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func newFakeClock(at time.Time) *fakeClock { return &fakeClock{now: at} }

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Sleep(ctx context.Context, d time.Duration) error {
	if ctx != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
	return nil
}

func TestMatchOperatorsAndGenericBucketKeys(t *testing.T) {
	set := mustPolicySet(t, `version: 1
policies:
  - id: generic-match
    match:
      - {field: model, op: string, value: gpt-4o}
      - {field: model, op: exact, value: gpt-4o}
      - {field: tier, op: bool, value: true}
      - {field: region, op: list, values: [us, eu]}
      - {field: source_addr, op: cidr, values: ["10.0.0.0/8", "2001:db8::/32"]}
    group_by: [tenant, model]
    limit: {metric: requests, amount: 10, window: 1m, action: reject}
`)
	rule := set.Lookup("generic-match")
	base := mapAttrs{"model": "gpt-4o", "tier": true, "region": "eu", "source_addr": "10.2.3.4"}
	if !Matches(rule, base) {
		t.Fatal("expected all generic operators to match")
	}
	for name, mutate := range map[string]func(mapAttrs){
		"wrong string": func(a mapAttrs) { a["model"] = "gpt-4o-mini" },
		"wrong bool":   func(a mapAttrs) { a["tier"] = false },
		"missing bool": func(a mapAttrs) { delete(a, "tier") },
		"not in list":  func(a mapAttrs) { a["region"] = "ap" },
		"outside cidr": func(a mapAttrs) { a["source_addr"] = "192.0.2.1" },
		"bad ip":       func(a mapAttrs) { a["source_addr"] = "not-an-ip" },
		"ipv6 miss":    func(a mapAttrs) { a["source_addr"] = "2001:db9::1" },
	} {
		t.Run(name, func(t *testing.T) {
			attrs := mapAttrs{}
			for k, v := range base {
				attrs[k] = v
			}
			mutate(attrs)
			if Matches(rule, attrs) {
				t.Fatalf("expected no match for %s", name)
			}
		})
	}
	if !Matches(rule, mapAttrs{"model": "gpt-4o", "tier": true, "region": "us", "source_addr": "2001:db8::9"}) {
		t.Fatal("expected IPv6 CIDR match")
	}

	if got := BucketKey(nil, base); got != "*" {
		t.Fatalf("empty group_by key = %q", got)
	}
	k1 := BucketKey([]string{"model", "tenant"}, mapAttrs{"tenant": "acme", "model": "gpt-4o"})
	k2 := BucketKey([]string{"tenant", "model"}, mapAttrs{"tenant": "acme", "model": "gpt-4o"})
	if k1 != k2 || k1 != `model="gpt-4o"&tenant="acme"` {
		t.Fatalf("bucket keys not normalized: %q vs %q", k1, k2)
	}
	if got := BucketKey([]string{"tenant"}, mapAttrs{}); got != "tenant=<missing>" {
		t.Fatalf("missing attr key = %q", got)
	}
}

func TestRequestsSlidingRejectWarnExpiryAndFairShare(t *testing.T) {
	start := time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)
	clock := newFakeClock(start)
	eng := newEngine(clock.Now, clock.Sleep)
	set := mustPolicySet(t, `version: 1
policies:
  - id: per-tenant
    group_by: [tenant]
    limit:
      metric: requests
      amount: 2
      window: 10s
      window_mode: sliding
      action: reject
`)
	ctx := context.Background()
	a := mapAttrs{"tenant": "a"}
	b := mapAttrs{"tenant": "b"}
	for i := 0; i < 2; i++ {
		if adm := eng.PreCheck(ctx, set, a); !adm.Allowed {
			t.Fatalf("request %d should be allowed", i)
		}
	}
	rejected := eng.PreCheck(ctx, set, a)
	if rejected.Allowed || rejected.Status != 429 || rejected.PolicyID != "per-tenant" {
		t.Fatalf("expected reject 429, got %+v", rejected)
	}
	if adm := eng.PreCheck(ctx, set, b); !adm.Allowed {
		t.Fatal("independent bucket should be allowed")
	}
	clock.now = clock.now.Add(11 * time.Second)
	if adm := eng.PreCheck(ctx, set, a); !adm.Allowed {
		t.Fatalf("sliding window should expire old requests: %+v", adm)
	}

	warnSet := mustPolicySet(t, `version: 1
policies:
  - id: warn-tenant
    group_by: [tenant]
    limit:
      metric: requests
      amount: 1
      window: 1m
      action: warn
`)
	warnEng := newEngine(clock.Now, clock.Sleep)
	if adm := warnEng.PreCheck(ctx, warnSet, a); !adm.Allowed || len(adm.Warnings) != 0 {
		t.Fatalf("first warn request unexpected: %+v", adm)
	}
	warnAdm := warnEng.PreCheck(ctx, warnSet, a)
	if !warnAdm.Allowed || len(warnAdm.Warnings) != 1 {
		t.Fatalf("warn request not allowed with warning: %+v", warnAdm)
	}
	w := warnAdm.Warnings[0]
	if w.PolicyID != "warn-tenant" || w.Header != config.DefaultPolicyWarnHeader || w.Value == "" {
		t.Fatalf("unexpected warning: %+v", w)
	}

	fairSet := mustPolicySet(t, `version: 1
policies:
  - id: fair
    group_by: [tenant]
    limit:
      metric: requests
      amount: 4
      window: 1m
      dynamic: {mode: fair_share}
      action: reject
`)
	fairEng := newEngine(clock.Now, clock.Sleep)
	tenants := []string{"a", "b"}
	for i := 0; i < 2; i++ {
		if adm := fairEng.PreCheck(ctx, fairSet, mapAttrs{"tenant": tenants[0]}); !adm.Allowed {
			t.Fatalf("fair bucket a request %d rejected", i)
		}
	}
	if adm := fairEng.PreCheck(ctx, fairSet, mapAttrs{"tenant": tenants[1]}); !adm.Allowed {
		t.Fatalf("fair bucket b first request rejected: %+v", adm)
	}
	if adm := fairEng.PreCheck(ctx, fairSet, mapAttrs{"tenant": tenants[0]}); adm.Allowed {
		t.Fatal("bucket a should be capped at fair share 4/2=2")
	}
	usage := fairEng.Usage(fairSet, clock.Now())
	if len(usage) != 2 {
		t.Fatalf("expected 2 fair usage buckets, got %+v", usage)
	}
	for _, u := range usage {
		if u.ActiveBuckets != 2 || u.EffectiveLimit != 2 {
			t.Fatalf("unexpected fair share usage: %+v", u)
		}
	}
}

func TestFixedWindowAndElasticAdjustment(t *testing.T) {
	base := time.Date(2026, 1, 1, 10, 0, 30, 0, time.UTC)
	clock := newFakeClock(base)
	eng := newEngine(clock.Now, clock.Sleep)
	ctx := context.Background()
	fixedSet := mustPolicySet(t, `version: 1
policies:
  - id: fixed
    group_by: [tenant]
    limit:
      metric: requests
      amount: 1
      window: 1m
      window_mode: fixed
      action: reject
`)
	attrs := mapAttrs{"tenant": "a"}
	if adm := eng.PreCheck(ctx, fixedSet, attrs); !adm.Allowed {
		t.Fatal("first fixed-window request should pass")
	}
	if adm := eng.PreCheck(ctx, fixedSet, attrs); adm.Allowed {
		t.Fatal("second request in same fixed window should be rejected")
	}
	clock.now = time.Date(2026, 1, 1, 10, 1, 1, 0, time.UTC)
	if adm := eng.PreCheck(ctx, fixedSet, attrs); !adm.Allowed {
		t.Fatal("next fixed window boundary should reset count")
	}

	compare := func(mode string) float64 {
		set := mustPolicySet(t, `version: 1
policies:
  - id: dyn
    group_by: [tenant]
    limit:
      metric: requests
      amount: 10
      window: 1m
      dynamic: {mode: `+mode+`}
      action: reject
`)
		e := newEngine(clock.Now, clock.Sleep)
		e.PreCheck(ctx, set, mapAttrs{"tenant": "a"})
		e.PreCheck(ctx, set, mapAttrs{"tenant": "a"})
		e.PreCheck(ctx, set, mapAttrs{"tenant": "b"})
		for _, u := range e.Usage(set, clock.Now()) {
			if u.BucketKey == `tenant="b"` {
				return u.EffectiveLimit
			}
		}
		t.Fatalf("missing bucket b usage in %s", mode)
		return 0
	}
	fair := compare(config.PolicyDynamicFairShare)
	elastic := compare(config.PolicyDynamicElastic)
	if fair != 5 {
		t.Fatalf("fair effective limit = %v, want 5", fair)
	}
	if elastic <= fair {
		t.Fatalf("elastic effective limit = %v should exceed fair share %v while spare capacity exists", elastic, fair)
	}
}

func TestTokensCostSettleAndThrottle(t *testing.T) {
	start := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	clock := newFakeClock(start)
	eng := newEngine(clock.Now, clock.Sleep)
	ctx := context.Background()
	set := mustPolicySet(t, `version: 1
policies:
  - id: token-budget
    group_by: [model]
    limit:
      metric: tokens
      amount: 100
      window: 1m
      action: reject
  - id: cost-budget
    group_by: [model]
    limit:
      metric: cost_usd
      amount: 0.002
      window: 1m
      action: reject
    pricing:
      input_per_million: 1
      output_per_million: 2
`)
	attrs := mapAttrs{"model": "m1"}
	adm := eng.PreCheck(ctx, set, attrs)
	if !adm.Allowed {
		t.Fatalf("pre-check rejected empty bucket: %+v", adm)
	}
	ctx = WithAdmission(ctx, adm)
	EngSettle(eng, ctx, shared.TokenUsage{InputTokens: 600, OutputTokens: 200})
	// tokens=800 >= 100 and cost=600/1e6 + 400/1e6 = 0.001? output 200*2=400 -> 0.001, below 0.002.
	usage := eng.Usage(set, clock.Now())
	if len(usage) != 2 {
		t.Fatalf("expected token and cost buckets, got %+v", usage)
	}
	for _, u := range usage {
		if u.PolicyID == "token-budget" && math.Abs(u.Used-800) > 1e-9 {
			t.Fatalf("tokens settled = %v", u.Used)
		}
		if u.PolicyID == "cost-budget" && math.Abs(u.Used-0.001) > 1e-9 {
			t.Fatalf("cost settled = %v", u.Used)
		}
	}
	// Duplicate settle for the same admission is a no-op.
	EngSettle(eng, ctx, shared.TokenUsage{InputTokens: 600, OutputTokens: 200})
	rejected := eng.PreCheck(context.Background(), set, attrs)
	if rejected.Allowed || rejected.PolicyID != "token-budget" || rejected.Status != 429 {
		t.Fatalf("expected token budget reject, got %+v", rejected)
	}

	// Throttle waits until the sliding window frees capacity.
	throttleClock := newFakeClock(start)
	throttleEng := newEngine(throttleClock.Now, throttleClock.Sleep)
	throttleSet := mustPolicySet(t, `version: 1
policies:
  - id: throttle-tenant
    group_by: [tenant]
    limit:
      metric: requests
      amount: 1
      window: 4s
      action: throttle
      max_wait: 5s
`)
	attrsT := mapAttrs{"tenant": "a"}
	if a := throttleEng.PreCheck(ctx, throttleSet, attrsT); !a.Allowed {
		t.Fatalf("first throttle request rejected: %+v", a)
	}
	before := throttleClock.Now()
	waited := throttleEng.PreCheck(ctx, throttleSet, attrsT)
	if !waited.Allowed {
		t.Fatalf("throttled request should eventually pass: %+v", waited)
	}
	if elapsed := throttleClock.Now().Sub(before); elapsed != 4*time.Second {
		t.Fatalf("throttle wait = %v, want 4s", elapsed)
	}
	// With a waiting budget shorter than the remaining window, throttle rejects with Retry-After.
	shortSet := mustPolicySet(t, `version: 1
policies:
  - id: throttle-short
    group_by: [tenant]
    limit:
      metric: requests
      amount: 1
      window: 10s
      action: throttle
      max_wait: 1s
`)
	if a := throttleEng.PreCheck(ctx, shortSet, attrsT); !a.Allowed {
		t.Fatalf("first short throttle request rejected: %+v", a)
	}
	shortRejected := throttleEng.PreCheck(ctx, shortSet, attrsT)
	if shortRejected.Allowed || shortRejected.Status != 429 || shortRejected.RetryAfter < 10*time.Second {
		t.Fatalf("expected throttle rejection with retry-after, got %+v", shortRejected)
	}
}

// EngSettle is a tiny helper keeping test calls concise.
func EngSettle(e *Engine, ctx context.Context, usage shared.TokenUsage) { e.Settle(ctx, usage) }

func TestHotReloadPreservesUnchangedWindowAndResetsChanged(t *testing.T) {
	start := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	clock := newFakeClock(start)
	eng := newEngine(clock.Now, clock.Sleep)
	ctx := context.Background()
	attrs := mapAttrs{"tenant": "acme"}
	set1 := mustPolicySet(t, `version: 1
policies:
  - id: keep-me
    group_by: [tenant]
    limit: {metric: requests, amount: 5, window: 1m, action: reject}
`)
	for i := 0; i < 3; i++ {
		if adm := eng.PreCheck(ctx, set1, attrs); !adm.Allowed {
			t.Fatalf("request %d rejected", i)
		}
	}
	// Limit/action change with unchanged id+window preserves counts.
	set2 := mustPolicySet(t, `version: 1
policies:
  - id: keep-me
    group_by: [tenant]
    limit: {metric: requests, amount: 3, window: 1m, action: warn}
`)
	eng.Sync(set2)
	usage := eng.Usage(set2, clock.Now())
	if len(usage) != 1 || usage[0].Used != 3 || usage[0].EffectiveLimit != 3 || usage[0].Action != "warn" {
		t.Fatalf("counts not preserved across hot reload: %+v", usage)
	}
	if adm := eng.PreCheck(ctx, set2, attrs); !adm.Allowed || len(adm.Warnings) != 1 {
		t.Fatalf("expected warn with preserved count, got %+v", adm)
	}
	// Changing the window resets the bucket.
	set3 := mustPolicySet(t, `version: 1
policies:
  - id: keep-me
    group_by: [tenant]
    limit: {metric: requests, amount: 3, window: 2m, action: reject}
`)
	eng.Sync(set3)
	if usage := eng.Usage(set3, clock.Now()); len(usage) != 0 {
		t.Fatalf("expected reset after window change, got %+v", usage)
	}
	if adm := eng.PreCheck(ctx, set3, attrs); !adm.Allowed {
		t.Fatalf("fresh window request rejected: %+v", adm)
	}
	if usage := eng.Usage(set3, clock.Now()); len(usage) != 1 || usage[0].Used != 1 {
		t.Fatalf("fresh window usage = %+v", usage)
	}
	// Removing the policy drops its state.
	empty := mustPolicySet(t, "version: 1\npolicies: []\n")
	eng.Sync(empty)
	if usage := eng.Usage(set3, clock.Now()); len(usage) != 0 {
		t.Fatalf("removed policy state should be dropped, got %+v", usage)
	}
}

func TestEngineConcurrentRaceSafety(t *testing.T) {
	clock := newFakeClock(time.Date(2026, 4, 5, 6, 7, 8, 0, time.UTC))
	eng := newEngine(clock.Now, clock.Sleep)
	set := mustPolicySet(t, `version: 1
policies:
  - id: concurrent-req
    group_by: [tenant]
    limit: {metric: requests, amount: 1000, window: 1m, action: reject}
  - id: concurrent-tokens
    group_by: [tenant]
    limit: {metric: tokens, amount: 1000000, window: 1m, action: reject}
`)
	const workers = 20
	const perWorker = 50
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		w := w
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < perWorker; i++ {
				attrs := mapAttrs{"tenant": "t"}
				adm := eng.PreCheck(context.Background(), set, attrs)
				if !adm.Allowed {
					t.Errorf("unexpected reject in concurrent test")
					return
				}
				eng.Settle(WithAdmission(context.Background(), adm), shared.TokenUsage{InputTokens: 1})
				_ = eng.Usage(set, clock.Now())
				if w%5 == 0 {
					eng.Sync(set)
				}
			}
		}()
	}
	wg.Wait()
	usage := eng.Usage(set, clock.Now())
	var requests, tokens float64
	for _, u := range usage {
		switch u.PolicyID {
		case "concurrent-req":
			requests = u.Used
		case "concurrent-tokens":
			tokens = u.Used
		}
	}
	if requests != workers*perWorker {
		t.Fatalf("request count = %v, want %d", requests, workers*perWorker)
	}
	if tokens != workers*perWorker {
		t.Fatalf("token count = %v, want %d", tokens, workers*perWorker)
	}
}

type memPolicyStore struct {
	mu   sync.Mutex
	rows []UsageRecord
}

func (m *memPolicyStore) RecordPolicyUsage(rec UsageRecord) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.rows = append(m.rows, rec)
	return nil
}

func (m *memPolicyStore) LoadPolicyUsage(policyID, fingerprint string, since time.Time) ([]UsageRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []UsageRecord
	for _, r := range m.rows {
		if r.PolicyID == policyID && r.Fingerprint == fingerprint && !r.At.Before(since) {
			out = append(out, r)
		}
	}
	return out, nil
}

func (m *memPolicyStore) ReconcilePolicyUsage(keep map[string]string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	next := m.rows[:0]
	for _, r := range m.rows {
		if fp, ok := keep[r.PolicyID]; ok && fp == r.Fingerprint {
			next = append(next, r)
		}
	}
	m.rows = next
	return nil
}

func (m *memPolicyStore) PrunePolicyUsage(before time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	next := m.rows[:0]
	for _, r := range m.rows {
		if !r.At.Before(before) {
			next = append(next, r)
		}
	}
	m.rows = next
	return nil
}

func TestSettleWithPricingAndPersistence(t *testing.T) {
	start := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	clock := newFakeClock(start)
	store := &memPolicyStore{}
	eng1 := newEngineWithStore(store, clock.Now, clock.Sleep)
	set := mustPolicySet(t, `version: 1
policies:
  - id: auto-cost
    group_by: [client_ip]
    limit: {metric: cost_usd, amount: 0.5, window: 1d, action: reject}
  - id: override-cost
    group_by: [client_ip]
    limit: {metric: cost_usd, amount: 10, window: 1d, action: reject}
    pricing: {input_per_million: 20, output_per_million: 40}
  - id: req-cap
    group_by: [client_ip]
    limit: {metric: requests, amount: 2, window: 1d, action: reject}
`)
	eng1.Sync(set)
	attrs := mapAttrs{"client_ip": "192.168.50.10"}

	// Settle with model pricing: 100k input @ $2/M ($0.20) + 50k output @ $10/M ($0.50) = $0.70.
	adm := eng1.PreCheck(context.Background(), set, attrs)
	if !adm.Allowed {
		t.Fatalf("first call rejected: %+v", adm)
	}
	eng1.SettleWithPricing(WithAdmission(context.Background(), adm), shared.TokenUsage{InputTokens: 100_000, OutputTokens: 50_000}, &config.TokenPricing{
		InputPerMillion:  2.0,
		OutputPerMillion: 10.0,
	})

	// Simulate daemon restart: fresh Engine sharing the same persistent store.
	eng2 := newEngineWithStore(store, clock.Now, clock.Sleep)
	eng2.Sync(set)
	usage := eng2.Usage(set, clock.Now())
	got := map[string]float64{}
	for _, u := range usage {
		got[u.PolicyID] = u.Used
	}
	if math.Abs(got["auto-cost"]-0.70) > 1e-9 {
		t.Fatalf("auto-cost after restart = %v, want 0.70", got["auto-cost"])
	}
	// override-cost uses explicit pricing: 100k * 20/1M ($2) + 50k * 40/1M ($2) = $4.00.
	if math.Abs(got["override-cost"]-4.0) > 1e-9 {
		t.Fatalf("override-cost after restart = %v, want 4.0", got["override-cost"])
	}
	if got["req-cap"] != 1 {
		t.Fatalf("req-cap after restart = %v, want 1", got["req-cap"])
	}
	// Re-syncing unchanged set must NOT duplicate persisted entries.
	eng2.Sync(set)
	for _, u := range eng2.Usage(set, clock.Now()) {
		if u.PolicyID == "req-cap" && u.Used != 1 {
			t.Fatalf("second Sync duplicated persisted usage: %v", u.Used)
		}
	}
	// Next request from same IP must be rejected by persisted auto-cost ($0.70 >= $0.50).
	if next := eng2.PreCheck(context.Background(), set, attrs); next.Allowed || next.PolicyID != "auto-cost" {
		t.Fatalf("expected post-restart reject from auto-cost, got %+v", next)
	}

	// Changing window reconciles persisted rows cleanly.
	setChanged := mustPolicySet(t, `version: 1
policies:
  - id: auto-cost
    group_by: [client_ip]
    limit: {metric: cost_usd, amount: 0.5, window: 1h, action: reject}
`)
	eng2.Sync(setChanged)
	if len(store.rows) != 0 {
		t.Fatalf("expected stale persisted rows to be reconciled, got %+v", store.rows)
	}
}
