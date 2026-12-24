package quota

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/secret"
)

type rewriteTransport struct{ base *url.URL }

func (t rewriteTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r2 := r.Clone(r.Context())
	u := *r.URL
	u.Scheme = t.base.Scheme
	u.Host = t.base.Host
	r2.URL = &u
	return http.DefaultTransport.RoundTrip(r2)
}
func TestProvidersAndStalePreservation(t *testing.T) {
	failed := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if failed {
			w.WriteHeader(500)
			fmt.Fprint(w, "<html>private@example.com secret-token</html>")
			return
		}
		switch r.URL.Path {
		case "/api/monitor/usage/quota/limit":
			fmt.Fprint(w, `{"code":0,"data":{"level":"lite","limits":[{"unit":3,"usage":100,"remaining":80}]}}`)
		case "/api/biz/customer-package-reset/list":
			fmt.Fprintf(w, `{"code":200,"data":{"fiveHourResets":[{"available":true,"expiresAt":%q}]}}`, time.Now().Add(24*time.Hour).UTC().Format(time.RFC3339))
		case "/alpha/billing/credits":
			fmt.Fprint(w, `{"windowLimits":{"fiveHour":{"used":1,"cap":4}},"monthlyCredits":10,"purchasedCredits":2,"freeCredits":3}`)
		case "/v1/credits":
			fmt.Fprint(w, `{"balance":17.65}`)
		case "/user/balance":
			fmt.Fprint(w, `{"balance_infos":[{"currency":"CNY","total_balance":"97.85"}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	store := secret.New(t.TempDir())
	plans := map[string]*config.Plan{}
	for _, name := range []string{"zcode", "commandcode", "vercel", "deepseek"} {
		if err := store.Set(name, "test-key"); err != nil {
			t.Fatal(err)
		}
		plans[name] = &config.Plan{ID: name, Credential: name}
	}
	s := New(store, t.TempDir())
	u, _ := url.Parse(server.URL)
	s.client.Transport = rewriteTransport{u}
	s.Refresh(context.Background(), plans)
	for name, want := range map[string]string{"commandcode": "15.00 credits", "vercel": "$17.65", "deepseek": "CNY 97.85"} {
		q, ok := s.Get(name)
		if !ok || q.Balance != want || q.Stale {
			t.Fatalf("%s: %+v", name, q)
		}
	}
	q, _ := s.Get("zcode")
	if q.PlanTier != "lite" || q.ResetsRemaining != 1 || len(q.Windows) != 1 || q.UsagePct == nil || *q.UsagePct != 20 {
		t.Fatalf("zcode: %+v", q)
	}
	failed = true
	s.Refresh(context.Background(), plans)
	q, _ = s.Get("zcode")
	raw, _ := json.Marshal(q)
	if !q.Stale || q.PlanTier != "lite" || q.SyncSource != "cached" || strings.Contains(string(raw), "example.com") || strings.Contains(string(raw), "secret-token") {
		t.Fatalf("stale: %s", raw)
	}
}

func TestProviderQuotaPayloads(t *testing.T) {
	tests := []struct {
		name, payload, balance string
		pct                    float64
	}{
		{"zcode", `{"code":0,"data":{"limits":[{"unit":3,"usage":100,"remaining":100}]}}`, "", 0},
		{"zcode", `{"code":0,"data":{"limits":[{"unit":3,"usage":100,"remaining":120}]}}`, "", 0},
		{"zcode", `{"code":0,"data":{"limits":[{"unit":3,"usage":0,"remaining":0,"percentage":42}]}}`, "", 42},
		{"commandcode", `{"data":{"windowLimits":{"fiveHour":{"used":1,"cap":4}},"credits":{"monthlyCredits":10,"extraUsageBalance":2,"totalBalance":15}}}`, "15.00 credits", 25},
		{"commandcode", `{"data":{"windowLimits":{"fiveHour":{"used":1,"cap":4}},"credits":{"monthlyCredits":10,"extraUsageBalance":2}}}`, "12.00 credits", 25},
		{"commandcode", `{"windowLimits":{"fiveHour":{"used":1,"cap":4}},"monthlyCredits":10,"purchasedCredits":2,"freeCredits":3}`, "15.00 credits", 25},
	}
	for _, tt := range tests {
		t.Run(tt.name+"/"+tt.payload, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/biz/customer-package-reset/list" {
					fmt.Fprint(w, `{"code":0,"data":{}}`)
					return
				}
				fmt.Fprint(w, tt.payload)
			}))
			defer server.Close()
			u, _ := url.Parse(server.URL)
			client := &http.Client{Transport: rewriteTransport{u}}
			q, err := fetch(context.Background(), client, &config.Plan{ID: tt.name}, "test-key")
			if err != nil || q.UsagePct == nil || *q.UsagePct != tt.pct || q.Balance != tt.balance {
				t.Fatalf("quota = %+v, error = %v", q, err)
			}
		})
	}
}
func TestUnsafeLabels(t *testing.T) {
	for _, v := range []string{"user@example.com", "/Users/private", "0123456789abcdef", "abcdefghijklmnopqrstuvwx", "<html>"} {
		if safe(v) != "" {
			t.Fatalf("unsafe label accepted")
		}
	}
}

func TestAdditionalProviderQuotas(t *testing.T) {
	tests := []struct {
		name, path, payload string
		pct                 float64
		windows             int
	}{
		{"kimi-code-cn", "/coding/v1/usages", `{"usage":{"limit":"100","used":"29","resetTime":"2026-10-02T12:58:51Z"},"limits":[{"window":{"duration":300,"timeUnit":"TIME_UNIT_MINUTE"},"detail":{"limit":"100","used":"88"}}]}`, 88, 2},
		{"kimi-code-cn", "/coding/v1/usages", `{"limits":[{"window":{"duration":300,"timeUnit":"TIME_UNIT_MINUTE"},"detail":{"limit":100}}]}`, 0, 1},
		{"kimi-code-cn", "/coding/v1/usages", `{"limits":[{"window":{"duration":300,"timeUnit":"TIME_UNIT_MINUTE"},"detail":{"limit":100,"remaining":75}}]}`, 25, 1},
		{"minimax-cn", "/backend/account/token_plan/remains_percent", `{"model_remains":[{"model_name":"general","current_interval_total_count":100,"current_interval_usage_count":75,"current_weekly_total_count":100,"current_weekly_usage_count":50}]}`, 25, 2},
		{"opencode-go", "/zen/go/v1/usage", `{"usage":{"rolling":{"percent":25,"resetsAt":"2026-10-02T12:58:51Z"},"weekly":{"percent":50},"monthly":{"percent":75}}}`, 25, 3},
		{"zenmux", "/api/v1/management/subscription/detail", `{"success":true,"data":{"plan":{"tier":"ultra"},"quota_5_hour":{"max_flows":800,"used_flows":200},"quota_7_day":{"max_flows":1000,"used_flows":500}}}`, 25, 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != tt.path || r.Header.Get("Authorization") != "Bearer test-key" {
					t.Errorf("unexpected request: %s", r.URL.Path)
				}
				fmt.Fprint(w, tt.payload)
			}))
			defer server.Close()
			u, _ := url.Parse(server.URL)
			q, err := fetch(context.Background(), &http.Client{Transport: rewriteTransport{u}}, &config.Plan{ID: tt.name}, "test-key")
			if err != nil || len(q.Windows) != tt.windows || q.UsagePct == nil || *q.UsagePct != tt.pct {
				t.Fatalf("quota = %+v, error = %v", q, err)
			}
		})
	}
}

func TestSyncSeparatePlanLogins(t *testing.T) {
	store := secret.New(t.TempDir())
	for ref, value := range map[string]string{"first": "first-value", "second": "second-value"} {
		if err := store.Set(ref, value); err != nil {
			t.Fatal(err)
		}
	}
	s := New(store, t.TempDir())
	s.client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		remaining := 20
		if strings.Contains(r.Header.Get("Authorization"), "second-value") {
			remaining = 90
		}
		w := httptest.NewRecorder()
		fmt.Fprintf(w, `{"code":0,"data":{"limits":[{"unit":3,"usage":100,"remaining":%d}]}}`, remaining)
		return w.Result(), nil
	})
	first := &config.Plan{ID: "zcode-first", Provider: "zcode", Credential: "first"}
	second := &config.Plan{ID: "zcode-second", Provider: "zcode", Credential: "second"}
	s.Refresh(context.Background(), map[string]*config.Plan{first.ID: first, second.ID: second})
	for id, want := range map[string]float64{"zcode-first": 80, "zcode-second": 10} {
		q, ok := s.Get(id)
		if !ok || q.Stale || q.UsagePct == nil || *q.UsagePct != want {
			t.Fatalf("%s: %+v", id, q)
		}
	}
}

func TestZcodeResetListFailureKeepsFreshWindows(t *testing.T) {
	var fail atomic.Bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/monitor/usage/quota/limit":
			remaining := 80
			if fail.Load() {
				remaining = 30
			}
			fmt.Fprintf(w, `{"code":0,"data":{"limits":[{"unit":3,"usage":100,"remaining":%d}]}}`, remaining)
		case "/api/biz/customer-package-reset/list":
			if fail.Load() {
				w.WriteHeader(http.StatusServiceUnavailable)
				fmt.Fprint(w, `{"recordId":51929384657,"grantType":"PRIVATE_GRANT"}`)
				return
			}
			fmt.Fprint(w, `{"code":200,"data":{"fiveHourResets":[{"available":true,"recordId":12}]}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()
	s := newTestSyncer(t)
	p := zcodePlan(upstream.URL, config.AutoResetSpec{})
	plans := map[string]*config.Plan{p.ID: p}
	s.Refresh(context.Background(), plans)
	if q, _ := s.Get(p.ID); q.ResetsRemaining != 1 || q.ResetListError != "" {
		t.Fatalf("initial quota = %+v", q)
	}
	fail.Store(true)
	s.Refresh(context.Background(), plans)
	q, _ := s.Get(p.ID)
	if q.Stale || q.SyncSource != "live-api" || q.LastError != "" || q.ResetListError != "provider request failed" ||
		q.UsagePct == nil || *q.UsagePct != 70 || len(q.Windows) != 1 || len(q.Resets) != 0 || q.ResetsRemaining != 0 {
		t.Fatalf("quota after list failure = %+v", q)
	}
	fail.Store(false)
	s.Refresh(context.Background(), plans)
	if q, _ := s.Get(p.ID); q.ResetListError != "" || q.ResetsRemaining != 1 {
		t.Fatalf("quota after recovery = %+v", q)
	}
}
