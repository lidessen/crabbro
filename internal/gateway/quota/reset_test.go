package quota

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/lidessen/crabbro/internal/gateway/config"
	gatewayprovider "github.com/lidessen/crabbro/internal/gateway/provider"
	"github.com/lidessen/crabbro/internal/secret"
	"github.com/lidessen/crabbro/pkg/api"
)

var shanghaiZone = time.FixedZone("Asia/Shanghai", 8*60*60)

// bigModelMock serves the three BigModel endpoints used by the quota syncer.
type bigModelMock struct {
	mu sync.Mutex

	usagePct      float64 // five-hour window usage reported by /quota/limit
	weeklyPct     float64
	afterUsePct   float64 // five-hour usage reported once a coupon is redeemed
	redeemed      bool
	coupons       string // /list payload
	useStatus     int    // /use HTTP status (0 means 200)
	useEnvelope   string // /use response body ("" means verified success)
	useDelay      time.Duration
	excludeWeekly bool

	limitCalls int
	listCalls  int
	useCalls   int
	lastUse    map[string]any
	lastAuth   string
}

func newBigModelMock(t *testing.T) *bigModelMock {
	t.Helper()
	return &bigModelMock{usagePct: 100, weeklyPct: 50, afterUsePct: 10, useStatus: http.StatusOK}
}

func shanghaiIn(d time.Duration) string {
	return time.Now().In(shanghaiZone).Add(d).Format("2006-01-02 15:04:05")
}

func (m *bigModelMock) listPayload() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.coupons != "" {
		return m.coupons
	}
	if m.redeemed {
		// A consumed coupon disappears from the inventory.
		return `{"code":200,"msg":"ok","success":true,"data":{}}`
	}
	body := fmt.Sprintf(`{"code":200,"msg":"ok","success":true,"data":{"fiveHourResets":[{"recordId":4242,"grantType":"DIRECT","expireTime":%q,"available":true}]}}`, shanghaiIn(90*time.Minute))
	if !m.excludeWeekly {
		body = strings.TrimSuffix(body, "}}") + fmt.Sprintf(`,"weekResets":[{"recordId":"99001","grantType":"DIRECT","expireTime":%q,"available":true}]}}`, shanghaiIn(6*time.Hour))
	}
	return body
}

func (m *bigModelMock) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/api/monitor/usage/quota/limit":
		m.mu.Lock()
		m.limitCalls++
		five, weekly := m.usagePct, m.weeklyPct
		if m.redeemed {
			five = m.afterUsePct
		}
		m.mu.Unlock()
		fmt.Fprintf(w, `{"code":0,"data":{"level":"lite","limits":[{"unit":3,"usage":100,"remaining":%.2f},{"unit":6,"usage":100,"remaining":%.2f}]}}`, 100-five, 100-weekly)
	case "/api/biz/customer-package-reset/list":
		m.mu.Lock()
		m.listCalls++
		m.lastAuth = r.Header.Get("Authorization")
		m.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, m.listPayload())
	case "/api/biz/customer-package-reset/use":
		var body map[string]any
		dec := json.NewDecoder(r.Body)
		dec.UseNumber()
		_ = dec.Decode(&body)
		m.mu.Lock()
		m.useCalls++
		m.lastUse = body
		m.lastAuth = r.Header.Get("Authorization")
		status, envelope, delay := m.useStatus, m.useEnvelope, m.useDelay
		if status == 0 {
			status = http.StatusOK
		}
		verified := status == http.StatusOK && (envelope == "" || strings.Contains(envelope, `"success":true`))
		if verified {
			m.redeemed = true
		}
		m.mu.Unlock()
		if delay > 0 {
			time.Sleep(delay)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		if envelope == "" {
			fmt.Fprint(w, `{"code":200,"msg":"ok","success":true,"data":1}`)
			return
		}
		fmt.Fprint(w, envelope)
	default:
		http.NotFound(w, r)
	}
}

func (m *bigModelMock) stats() (listCalls, useCalls int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.listCalls, m.useCalls
}

func (m *bigModelMock) useBody() map[string]any {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.lastUse
}

func (m *bigModelMock) auth() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.lastAuth
}

func zcodePlan(serverURL string, policy config.AutoResetSpec) *config.Plan {
	return &config.Plan{
		ID:         "zcode",
		Credential: "zcode_key",
		AutoReset:  policy,
		Endpoints: map[string]*config.EndpointSpec{
			"anthropic": {BaseURL: serverURL},
		},
	}
}

func newTestSyncer(t *testing.T) *Syncer {
	t.Helper()
	store := secret.New(t.TempDir())
	if err := store.Set("zcode_key", "sk-zcode-test"); err != nil {
		t.Fatal(err)
	}
	s := New(store, t.TempDir())
	s.client = &http.Client{Timeout: 5 * time.Second}
	return s
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

// TestZcodeExpiryParsedFromShanghaiWallClock verifies that naive
// "2006-01-02 15:04:05" expireTime strings are parsed as Asia/Shanghai
// (+08:00) local time and normalized to UTC.
func TestZcodeExpiryParsedFromShanghaiWallClock(t *testing.T) {
	soon := time.Now().Add(2 * time.Hour)
	past := time.Now().Add(-2 * time.Hour)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/monitor/usage/quota/limit":
			fmt.Fprint(w, `{"code":0,"data":{"level":"lite","limits":[{"unit":3,"usage":100,"remaining":40}]}}`)
		case "/api/biz/customer-package-reset/list":
			fmt.Fprintf(w, `{"code":200,"success":true,"data":{"fiveHourResets":[
				{"recordId":4242,"grantType":"DIRECT","expireTime":%q,"available":true},
				{"recordId":4243,"grantType":"DIRECT","expireTime":%q,"available":true},
				{"recordId":4244,"grantType":"DIRECT","expireTime":"2026-11-22 21:40:36","available":false}
			]}}`, soon.In(shanghaiZone).Format("2006-01-02 15:04:05"), past.In(shanghaiZone).Format("2006-01-02 15:04:05"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	q, err := fetch(context.Background(), server.Client(), zcodePlan(server.URL, config.AutoResetSpec{}), "sk-zcode-test")
	if err != nil {
		t.Fatal(err)
	}
	if q.ResetsRemaining != 1 || len(q.Resets) != 1 {
		t.Fatalf("coupons = %+v", q.Resets)
	}
	want := soon.Truncate(time.Second).UTC()
	got := q.Resets[0].ExpiresAt
	if got == nil || !got.Equal(want) {
		t.Fatalf("expiresAt = %v, want %v (UTC)", got, want)
	}
	if got.Location() != time.UTC {
		t.Fatalf("expiresAt location = %v, want UTC", got.Location())
	}
	if q.SoonestResetExpiry == nil || !q.SoonestResetExpiry.Equal(want) {
		t.Fatalf("soonestResetExpiry = %v, want %v", q.SoonestResetExpiry, want)
	}
	// The wall-clock string "2026-11-22 21:40:36" must map to 13:40:36 UTC.
	if fix := gatewayprovider.ParseShanghaiStamp("2026-11-22 21:40:36"); fix == nil || !fix.Equal(time.Date(2026, 11, 22, 13, 40, 36, 0, time.UTC)) {
		t.Fatalf("gatewayprovider.ParseShanghaiStamp(2026-11-22 21:40:36) = %v", fix)
	}
	if gatewayprovider.ParseShanghaiStamp("") != nil || gatewayprovider.ParseShanghaiStamp("not-a-time") != nil || gatewayprovider.ParseShanghaiStamp("2026-11-22T21:40:36Z") != nil {
		t.Fatal("shanghaiStamp accepted an unsupported value")
	}
}

// TestExplicitResetDryRunAndRedeemption covers the operator control path:
// dry-run selects without spending, a real reset redeems exactly one coupon
// with a unique request id, and the remote snapshot refreshes afterwards.
func TestExplicitResetDryRunAndRedeemption(t *testing.T) {
	mock := newBigModelMock(t)
	server := httptest.NewServer(mock)
	defer server.Close()

	s := newTestSyncer(t)
	plans := map[string]*config.Plan{"zcode": zcodePlan(server.URL, config.AutoResetSpec{})}

	out, err := s.Reset(context.Background(), plans, "zcode", "", true)
	if err != nil {
		t.Fatal(err)
	}
	if !out.DryRun || out.Redeemed || out.CouponsAvailable != 2 || out.Scope != ScopeFiveHour {
		t.Fatalf("dry-run outcome = %+v", out)
	}
	if _, useCalls := mock.stats(); useCalls != 0 {
		t.Fatalf("dry-run spent a coupon (%d /use calls)", useCalls)
	}
	raw, _ := json.Marshal(out)
	if strings.Contains(string(raw), "4242") || strings.Contains(string(raw), "recordId") {
		t.Fatalf("dry-run response leaks a coupon identifier: %s", raw)
	}

	out, err = s.Reset(context.Background(), plans, "zcode", ScopeFiveHour, false)
	if err != nil || !out.Redeemed || out.Scope != ScopeFiveHour || out.CouponsAvailable != 1 {
		t.Fatalf("reset outcome = %+v, err = %v", out, err)
	}
	body := mock.useBody()
	if body["targetType"] != "PERSONAL" || body["resetType"] != "FIVE_HOUR" || body["grantType"] != "DIRECT" {
		t.Fatalf("unexpected /use body: %v", body)
	}
	if fmt.Sprint(body["recordId"]) != "4242" {
		t.Fatalf("recordId passthrough = %v", body["recordId"])
	}
	if id, _ := body["requestId"].(string); len(id) != 36 {
		t.Fatalf("requestId = %v", body["requestId"])
	}
	if mock.auth() != "sk-zcode-test" {
		t.Fatalf("authorization header = %q", mock.auth())
	}
	raw, _ = json.Marshal(out)
	if strings.Contains(string(raw), "4242") || strings.Contains(string(raw), "recordId") {
		t.Fatalf("reset response leaks a coupon identifier: %s", raw)
	}

	// Remote quota refreshes immediately: the post-reset window is no longer
	// exhausted and the coupon inventory dropped to zero.
	q, ok := s.Get("zcode")
	if !ok || q.UsagePct == nil || *q.UsagePct != 10 || q.ResetsRemaining != 0 {
		t.Fatalf("post-reset snapshot = %+v", q)
	}
	if q.SoonestResetExpiry != nil {
		t.Fatalf("post-reset snapshot still reports a coupon expiry: %+v", q.SoonestResetExpiry)
	}

	// A second reset in the same window finds no coupons and fails closed.
	if _, err := s.Reset(context.Background(), plans, "zcode", ScopeFiveHour, false); !errors.Is(err, ErrResetNoCoupons) {
		t.Fatalf("second reset err = %v, want %v", err, ErrResetNoCoupons)
	}
	if _, useCalls := mock.stats(); useCalls != 1 {
		t.Fatalf("/use called %d times, want exactly 1", useCalls)
	}

	// Unknown plans and non-reset providers are rejected without I/O.
	if _, err := s.Reset(context.Background(), plans, "nope", "", false); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("unknown plan err = %v", err)
	}
	other := &config.Plan{ID: "deepseek", Credential: "deepseek_key"}
	plans["deepseek"] = other
	if _, err := s.Reset(context.Background(), plans, "deepseek", "", false); !errors.Is(err, ErrResetUnsupported) {
		t.Fatalf("unsupported provider err = %v", err)
	}
}

func TestResetWithMissingCredential(t *testing.T) {
	s := newTestSyncer(t)
	s.client.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
		t.Fatal("attempted a provider reset without a credential")
		return nil, nil
	})
	p := zcodePlan("https://example.com", config.AutoResetSpec{})
	p.Credential = "missing"
	if _, err := s.Reset(context.Background(), map[string]*config.Plan{p.ID: p}, p.ID, "", true); err == nil {
		t.Fatal("reset accepted a Plan with no stored credential")
	}
}

// TestResetWeeklyScopeAndValidation covers explicit scope selection plus the
// scope/plan guards of the control path.
func TestResetWeeklyScopeAndValidation(t *testing.T) {
	mock := newBigModelMock(t)
	mock.coupons = fmt.Sprintf(`{"code":200,"success":true,"data":{"weekResets":[{"recordId":"99001","grantType":"DIRECT","expireTime":%q,"available":true}]}}`, shanghaiIn(3*time.Hour))
	server := httptest.NewServer(mock)
	defer server.Close()

	s := newTestSyncer(t)
	plans := map[string]*config.Plan{"zcode": zcodePlan(server.URL, config.AutoResetSpec{})}
	if err := NormalizeResetScope("weekly"); err != nil {
		t.Fatal(err)
	}
	if err := NormalizeResetScope(" "); err == nil {
		t.Fatal("blank scope accepted")
	}
	out, err := s.Reset(context.Background(), plans, "zcode", ScopeWeekly, false)
	if err != nil || !out.Redeemed || out.Scope != ScopeWeekly {
		t.Fatalf("weekly reset = %+v, err = %v", out, err)
	}
	if body := mock.useBody(); body["resetType"] != "WEEK" || fmt.Sprint(body["recordId"]) != "99001" {
		t.Fatalf("weekly /use body = %v", body)
	}
}

// TestResetSingleFlightProtections proves the per-plan mutex allows only one
// in-flight redemption cycle.
func TestResetSingleFlightProtections(t *testing.T) {
	mock := newBigModelMock(t)
	mock.useDelay = 250 * time.Millisecond
	server := httptest.NewServer(mock)
	defer server.Close()

	s := newTestSyncer(t)
	plans := map[string]*config.Plan{"zcode": zcodePlan(server.URL, config.AutoResetSpec{})}

	var wg sync.WaitGroup
	results := make(chan error, 4)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := s.Reset(context.Background(), plans, "zcode", "", false)
			results <- err
		}()
	}
	wg.Wait()
	close(results)
	busy, ok := 0, 0
	for err := range results {
		switch {
		case err == nil:
			ok++
		case errors.Is(err, ErrResetInFlight):
			busy++
		default:
			t.Fatalf("unexpected reset error: %v", err)
		}
	}
	if ok != 1 || busy != 3 {
		t.Fatalf("single-flight results = %d ok, %d busy", ok, busy)
	}
	if _, useCalls := mock.stats(); useCalls != 1 {
		t.Fatalf("/use called %d times, want exactly 1", useCalls)
	}
}

// TestAutoResetOnExhaustion covers the opt-in policy end to end: a quota
// refresh that reports an exhausted window redeems exactly one coupon,
// respects minInterval, and never spends when the policy is disabled.
func TestAutoResetOnExhaustion(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		mock := newBigModelMock(t)
		// Keep the provider inside the test so Wait covers the detached reset,
		// including the post-redemption refresh and OnAutoReset callback.
		s := newTestSyncer(t)
		s.client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.Body != nil {
				defer r.Body.Close()
			}
			w := httptest.NewRecorder()
			mock.ServeHTTP(w, r)
			return w.Result(), nil
		})
		var triggered []string
		s.OnAutoReset = func(planID, scope string, out ResetOutcome) {
			triggered = append(triggered, planID+"/"+scope)
		}
		refresh := func(policy config.AutoResetSpec, wantUses int, wantUsage float64) {
			t.Helper()
			s.Refresh(t.Context(), map[string]*config.Plan{"zcode": zcodePlan("https://zcode.example", policy)})
			synctest.Wait()
			if _, got := mock.stats(); got != wantUses {
				t.Fatalf("/use calls = %d, want %d", got, wantUses)
			}
			if len(triggered) != wantUses {
				t.Fatalf("auto-reset callbacks = %v, want %d", triggered, wantUses)
			}
			for _, got := range triggered {
				if got != "zcode/fiveHour" {
					t.Fatalf("unexpected auto-reset callback %q", got)
				}
			}
			q, ok := s.Get("zcode")
			if !ok || q.Stale || q.UsagePct == nil || *q.UsagePct != wantUsage {
				t.Fatalf("expected fresh quota at %.0f%% usage after %d redemptions", wantUsage, wantUses)
			}
		}

		refresh(config.AutoResetSpec{}, 0, 100)
		policy := config.AutoResetSpec{Enabled: true, Scopes: []string{ScopeFiveHour}, MinInterval: "10m"}
		refresh(policy, 1, 10)
		if body := mock.useBody(); body["resetType"] != "FIVE_HOUR" {
			t.Fatalf("auto /use body = %v", body)
		}

		// Re-arm exhaustion and verify the cooldown before advancing virtual time.
		mock.mu.Lock()
		mock.redeemed = false
		mock.mu.Unlock()
		refresh(policy, 1, 100)
		time.Sleep(11 * time.Minute)
		refresh(policy, 2, 10)
	})
}

// TestAutoResetHonorsExpiringWithinAndFailsClosed covers the expiry horizon
// and the fail-closed rule for ambiguous provider responses.
func TestAutoResetHonorsExpiringWithinAndFailsClosed(t *testing.T) {
	t.Run("coupon outside horizon is skipped", func(t *testing.T) {
		mock := newBigModelMock(t)
		mock.coupons = fmt.Sprintf(`{"code":200,"success":true,"data":{"fiveHourResets":[{"recordId":4242,"grantType":"DIRECT","expireTime":%q,"available":true}]}}`, shanghaiIn(48*time.Hour))
		server := httptest.NewServer(mock)
		defer server.Close()
		policy := config.AutoResetSpec{Enabled: true, Scopes: []string{ScopeFiveHour}, ExpiringWithin: "24h", MinInterval: "10m"}
		s := newTestSyncer(t)
		s.Refresh(context.Background(), map[string]*config.Plan{"zcode": zcodePlan(server.URL, policy)})
		waitFor(t, "sync", func() bool { _, ok := s.Get("zcode"); return ok })
		if _, useCalls := mock.stats(); useCalls != 0 {
			t.Fatalf("redeemed a coupon outside expiringWithin (%d calls)", useCalls)
		}
	})
	t.Run("coupon inside horizon is redeemed", func(t *testing.T) {
		mock := newBigModelMock(t)
		mock.coupons = fmt.Sprintf(`{"code":200,"success":true,"data":{"fiveHourResets":[{"recordId":4242,"grantType":"DIRECT","expireTime":%q,"available":true}]}}`, shanghaiIn(30*time.Minute))
		server := httptest.NewServer(mock)
		defer server.Close()
		policy := config.AutoResetSpec{Enabled: true, Scopes: []string{ScopeFiveHour}, ExpiringWithin: "24h", MinInterval: "10m"}
		s := newTestSyncer(t)
		s.Refresh(context.Background(), map[string]*config.Plan{"zcode": zcodePlan(server.URL, policy)})
		waitFor(t, "redemption", func() bool { _, useCalls := mock.stats(); return useCalls == 1 })
	})
	ambiguity := []struct {
		name   string
		status int
		body   string
	}{
		{"http error", http.StatusInternalServerError, `{"code":200,"success":true}`},
		{"provider rejection", http.StatusOK, `{"code":1301,"msg":"denied","success":false}`},
		{"garbage envelope", http.StatusOK, `{"code":200}`},
	}
	for _, tc := range ambiguity {
		t.Run("fail closed on "+tc.name, func(t *testing.T) {
			mock := newBigModelMock(t)
			mock.useStatus = tc.status
			mock.useEnvelope = tc.body
			server := httptest.NewServer(mock)
			defer server.Close()
			policy := config.AutoResetSpec{Enabled: true, Scopes: []string{ScopeFiveHour}, MinInterval: "10m"}
			s := newTestSyncer(t)
			called := false
			s.OnAutoReset = func(planID, scope string, out ResetOutcome) { called = true }
			s.Refresh(context.Background(), map[string]*config.Plan{"zcode": zcodePlan(server.URL, policy)})
			waitFor(t, "single attempt", func() bool { _, useCalls := mock.stats(); return useCalls == 1 })
			time.Sleep(150 * time.Millisecond)
			if _, useCalls := mock.stats(); useCalls != 1 {
				t.Fatalf("/use retried %d times after an ambiguous result", useCalls-1)
			}
			if called {
				t.Fatal("auto-reset callback fired for an unverified redemption")
			}
			q, _ := s.Get("zcode")
			if q == nil || q.Stale {
				t.Fatalf("snapshot degraded after a failed redemption: %+v", q)
			}
		})
	}
}

// A repeated exhausted snapshot must not turn an ambiguous /use into a retry,
// even after the configured minimum interval has elapsed.
func TestAutoResetDoesNotRetryUnverifiedUse(t *testing.T) {
	mock := newBigModelMock(t)
	mock.useStatus = http.StatusInternalServerError
	server := httptest.NewServer(mock)
	defer server.Close()
	s := newTestSyncer(t)
	now := time.Now()
	s.SetClock(func() time.Time { return now })
	policy := config.AutoResetSpec{Enabled: true, Scopes: []string{ScopeFiveHour}, MinInterval: "5m"}
	p := zcodePlan(server.URL, policy)
	s.syncPlan(context.Background(), p, false)
	plans := map[string]*config.Plan{"zcode": p}
	s.AutoReset(context.Background(), plans, "zcode", false)
	now = now.Add(10 * time.Minute)
	// Simulate a new process reading the same persistent guard.
	restarted := New(s.secrets, filepath.Dir(s.resets.stateDir))
	restarted.client = s.client
	restarted.SetClock(func() time.Time { return now })
	restarted.syncPlan(context.Background(), p, false)
	restarted.AutoReset(context.Background(), plans, "zcode", true)
	s.AutoReset(context.Background(), plans, "zcode", true)
	if _, err := restarted.Reset(context.Background(), plans, p.ID, "", false); !errors.Is(err, ErrResetGuarded) {
		t.Fatalf("manual reset after restart = %v, want a persistent guard", err)
	}
	if _, calls := mock.stats(); calls != 1 {
		t.Fatalf("unverified redemption was retried: %d calls", calls)
	}
	guards, err := restarted.ResetGuards()
	if err != nil || len(guards) != 1 || guards[0].Active || guards[0].Scope != ScopeFiveHour {
		t.Fatalf("guards after restart = %+v, err = %v", guards, err)
	}
	if err := restarted.ClearResetGuard(guards[0].ID); err != nil {
		t.Fatal(err)
	}
	restarted.AutoReset(context.Background(), plans, p.ID, true)
	if _, calls := mock.stats(); calls != 2 {
		t.Fatalf("manual clear permitted %d total attempts, want 2", calls)
	}
}

func TestEmptyRegistrySkipsQuotaAndReset(t *testing.T) {
	s := New(nil, t.TempDir())
	s.SetProviders(gatewayprovider.NewEmptyRegistry())
	p := zcodePlan("https://example.com", config.AutoResetSpec{})
	plans := map[string]*config.Plan{p.ID: p}
	s.Refresh(context.Background(), plans)
	if _, ok := s.Get(p.ID); ok {
		t.Fatal("unexpected quota snapshot")
	}
	if _, err := s.Reset(context.Background(), plans, p.ID, ScopeFiveHour, true); !errors.Is(err, ErrResetUnsupported) {
		t.Fatalf("Reset error = %v, want ErrResetUnsupported", err)
	}
}

type customResetModule struct {
	gatewayprovider.SpecModule
	live  []gatewayprovider.ResetCoupon
	used  []gatewayprovider.ResetCoupon
	lists int
}

func (m *customResetModule) SupportedResetScopes(gatewayprovider.TargetContext) []string {
	return []string{ScopeDaily, ScopeMonthly, "channel:burst"}
}

func (m *customResetModule) ListResetCoupons(context.Context, *http.Client, gatewayprovider.TargetContext, string) ([]gatewayprovider.ResetCoupon, error) {
	m.lists++
	return m.live, nil
}

func (m *customResetModule) UseResetCoupon(_ context.Context, _ *http.Client, _ gatewayprovider.TargetContext, _ string, coupon gatewayprovider.ResetCoupon) error {
	m.used = append(m.used, coupon)
	return nil
}

func TestCustomResetScopesUseFreshFEFOInventory(t *testing.T) {
	now := time.Now()
	expired, first, last := now.Add(-time.Minute), now.Add(time.Hour), now.Add(2*time.Hour)
	m := &customResetModule{
		SpecModule: gatewayprovider.SpecModule{ProviderSpec: gatewayprovider.ProviderSpec{ID: "custom", DisplayName: "Custom"}},
		live: []gatewayprovider.ResetCoupon{
			{Scope: "channel:burst", RecordID: "40"},
			{Scope: "channel:burst", RecordID: "41", ExpiresAt: &last},
			{Scope: "channel:burst", RecordID: "42", ExpiresAt: &first},
			{Scope: "channel:burst", RecordID: "43", ExpiresAt: &expired},
			{Scope: ScopeMonthly, RecordID: "44", ExpiresAt: &first},
			{Scope: ScopeDaily, RecordID: "45", ExpiresAt: &first},
		},
	}
	s := newTestSyncer(t)
	s.SetClock(func() time.Time { return now })
	reg := gatewayprovider.NewEmptyRegistry()
	if err := reg.RegisterModule(m); err != nil {
		t.Fatal(err)
	}
	s.SetProviders(reg)
	p := zcodePlan("https://example.com", config.AutoResetSpec{Enabled: true, Scopes: []string{ScopeDaily, ScopeMonthly, "channel:burst"}})
	p.Provider = "custom"
	used := 100.0
	s.values[p.ID] = RemoteQuota{
		Windows: []QuotaWindow{{Name: "Daily", UsagePct: &used}, {Name: "Monthly", UsagePct: &used}, {Name: "channel:burst", UsagePct: &used}},
		Resets:  []api.RemoteResetCoupon{{Scope: "channel:burst", ExpiresAt: &last}},
	}
	s.AutoReset(context.Background(), map[string]*config.Plan{p.ID: p}, p.ID, false)
	if m.lists != 3 || len(m.used) != 3 || m.used[0].RecordID != "45" || m.used[1].RecordID != "44" || m.used[2].RecordID != "42" {
		t.Fatalf("lists = %d, redemptions = %+v", m.lists, m.used)
	}
	if supported, scopes := s.ResetCapabilities(p); !supported || strings.Join(scopes, ",") != "daily,monthly,channel:burst" {
		t.Fatalf("custom capability = %v, scopes = %v", supported, scopes)
	}
}

func TestLegacyResetGuardCanBeInspectedAndCleared(t *testing.T) {
	s := newTestSyncer(t)
	g := s.resets
	if err := os.MkdirAll(g.stateDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(g.guardPath("zcode", ScopeWeekly), []byte("pending\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := g.beginGuard("zcode", ScopeWeekly); !errors.Is(err, ErrResetGuarded) {
		t.Fatalf("legacy guard allowed a new attempt: %v", err)
	}
	guards, err := s.ResetGuards()
	if err != nil || len(guards) != 1 || guards[0].Active {
		t.Fatalf("legacy guards = %+v, err = %v", guards, err)
	}
	if err := s.ClearResetGuard(guards[0].ID); err != nil || g.isUncertain("zcode", ScopeWeekly) {
		t.Fatalf("legacy guard after clear: %v", err)
	}
}

type requestIDResetModule struct {
	gatewayprovider.SpecModule
	live       []gatewayprovider.ResetCoupon
	requestIDs []string
}

func (m *requestIDResetModule) ListResetCoupons(context.Context, *http.Client, gatewayprovider.TargetContext, string) ([]gatewayprovider.ResetCoupon, error) {
	return m.live, nil
}

func (m *requestIDResetModule) UseResetCoupon(context.Context, *http.Client, gatewayprovider.TargetContext, string, gatewayprovider.ResetCoupon) error {
	return errors.New("expected UseResetCouponWithRequestID")
}

func (m *requestIDResetModule) UseResetCouponWithRequestID(_ context.Context, _ *http.Client, _ gatewayprovider.TargetContext, _ string, _ gatewayprovider.ResetCoupon, requestID string) error {
	m.requestIDs = append(m.requestIDs, requestID)
	return nil
}

func TestSyncerPassesCoreGeneratedRequestIDToRedeemer(t *testing.T) {
	now := time.Now()
	exp := now.Add(time.Hour)
	m := &requestIDResetModule{
		SpecModule: gatewayprovider.SpecModule{ProviderSpec: gatewayprovider.ProviderSpec{ID: "reqid", DisplayName: "ReqID"}},
		live:       []gatewayprovider.ResetCoupon{{Scope: ScopeFiveHour, RecordID: "1", ExpiresAt: &exp}},
	}
	s := newTestSyncer(t)
	s.SetClock(func() time.Time { return now })
	reg := gatewayprovider.NewEmptyRegistry()
	if err := reg.RegisterModule(m); err != nil {
		t.Fatal(err)
	}
	s.SetProviders(reg)
	p := zcodePlan("https://example.com", config.AutoResetSpec{})
	p.Provider = "reqid"
	plans := map[string]*config.Plan{p.ID: p}
	for i := 0; i < 2; i++ {
		out, err := s.Reset(context.Background(), plans, p.ID, ScopeFiveHour, false)
		if err != nil || !out.Redeemed {
			t.Fatalf("Reset #%d failed: out=%+v err=%v", i, out, err)
		}
	}
	if len(m.requestIDs) != 2 || len(m.requestIDs[0]) != 36 || len(m.requestIDs[1]) != 36 || m.requestIDs[0] == m.requestIDs[1] {
		t.Fatalf("unexpected requestIDs: %+v", m.requestIDs)
	}
}
