package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lidessen/crabbro/pkg/api"
)

// TestGatewayQuotasResetCommand covers `crabbro gateway quotas reset` flag parsing,
// request shaping, and sanitized rendering.
func TestGatewayQuotasResetCommand(t *testing.T) {
	var mu sync.Mutex
	var bodies []api.GatewayQuotaResetRequest
	handlers := map[string]http.HandlerFunc{
		"/v1/gateway/quotas/reset": func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost {
				t.Errorf("method = %s, want POST", r.Method)
			}
			var req api.GatewayQuotaResetRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Errorf("invalid body: %v", err)
			}
			mu.Lock()
			bodies = append(bodies, req)
			mu.Unlock()
			expires := time.Now().Add(90 * time.Minute).UTC()
			writeStatus(w, api.GatewayQuotaResetResponse{
				Plan:             req.Plan,
				Scope:            "fiveHour",
				DryRun:           req.DryRun,
				Redeemed:         !req.DryRun,
				CouponsAvailable: 1,
				CouponExpiresAt:  &expires,
			})
		},
	}
	server, cfg := newTestServer(handlers)
	defer server.Close()

	out := captureStdout(func() {
		if err := cmdGateway(cfg, []string{"quotas", "reset", "zcode", "--scope", "fiveHour", "--dry-run"}); err != nil {
			t.Errorf("dry-run command failed: %v", err)
		}
	})
	mu.Lock()
	last := bodies[len(bodies)-1]
	mu.Unlock()
	if last.Plan != "zcode" || last.Scope != "fiveHour" || !last.DryRun {
		t.Fatalf("request = %+v", last)
	}
	if !strings.Contains(out, `"scope":"fiveHour"`) || !strings.Contains(out, `"dryRun":true`) || !strings.Contains(out, `"redeemed":false`) {
		t.Fatalf("dry-run output = %q", out)
	}
	if strings.Contains(out, "recordId") {
		t.Fatalf("dry-run output leaked a coupon identifier: %q", out)
	}

	out = captureStdout(func() {
		if err := cmdGateway(cfg, []string{"quotas", "reset", "--pretty", "zcode"}); err != nil {
			t.Errorf("reset command failed: %v", err)
		}
	})
	mu.Lock()
	last = bodies[len(bodies)-1]
	mu.Unlock()
	if last.Scope != "" || last.DryRun {
		t.Fatalf("default request = %+v", last)
	}
	if !strings.Contains(out, "redeemed") || !strings.Contains(out, "coupons=1") || !strings.Contains(out, "scope=fiveHour") {
		t.Fatalf("reset output = %q", out)
	}

	captureStdout(func() {
		if err := cmdGateway(cfg, []string{"quotas", "reset", "zcode", "--scope", "channel:burst"}); err != nil {
			t.Errorf("custom reset scope failed: %v", err)
		}
	})
	mu.Lock()
	last = bodies[len(bodies)-1]
	mu.Unlock()
	if last.Scope != "channel:burst" {
		t.Fatalf("custom reset request = %+v", last)
	}
	if err := cmdGateway(cfg, []string{"quotas", "reset"}); err == nil {
		t.Fatal("missing plan accepted")
	}
	if err := cmdGateway(cfg, []string{"quotas", "bogus"}); err == nil {
		t.Fatal("unknown quotas subcommand accepted")
	}
}

func TestGatewayQuotasCouponInventory(t *testing.T) {
	first := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	second := first.Add(time.Hour)
	plans := api.GatewayPlanListResponse{Plans: []api.GatewayPlanStatus{
		{ID: "bank", Enabled: true, SupportsReset: true, RemoteQuota: &api.RemoteQuotaJSON{
			ResetsRemaining: 3, SoonestResetExpiry: &first,
			Resets: []api.RemoteResetCoupon{
				{Scope: "fiveHour", ExpiresAt: &first},
				{Scope: "fiveHour", ExpiresAt: &second},
				{Scope: "weekly"},
			},
			Windows: []api.RemoteQuotaWindow{{Name: "5 hours"}, {Name: "Weekly"}},
		}},
		{ID: "empty", Enabled: true, SupportsReset: true, RemoteQuota: &api.RemoteQuotaJSON{}},
		{ID: "unsupported", Enabled: true, RemoteQuota: &api.RemoteQuotaJSON{}},
		{ID: "unsynced", Enabled: true, SupportsReset: true},
		{ID: "failed", Enabled: true, SupportsReset: true, RemoteQuota: &api.RemoteQuotaJSON{ResetListError: "provider request failed"}},
	}}
	raw, err := json.Marshal(plans)
	if err != nil {
		t.Fatal(err)
	}
	server, cfg := newTestServer(map[string]http.HandlerFunc{
		"/v1/gateway/plans": func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(raw) },
	})
	defer server.Close()

	out := captureStdout(func() {
		if err := cmdGateway(cfg, []string{"quotas"}); err != nil {
			t.Error(err)
		}
	})
	rows := make(map[string]string)
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) > 0 && rows[fields[0]] == "" {
			rows[fields[0]] = line
		}
	}
	for plan, want := range map[string]string{
		"bank":        "coupons=3 soonest expiry=" + first.Format(time.RFC3339),
		"empty":       "coupons=0",
		"unsupported": "coupons=unsupported",
		"unsynced":    "coupons=unknown",
		"failed":      "coupons=unavailable (reset list error: provider request failed)",
	} {
		if !strings.Contains(rows[plan], want) {
			t.Errorf("%s row = %q, want %q", plan, rows[plan], want)
		}
	}
	for _, want := range []string{
		"bank: scope=fiveHour expires=" + first.Format(time.RFC3339),
		"bank: scope=fiveHour expires=" + second.Format(time.RFC3339),
		"bank: scope=weekly expires=unknown",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("quota output missing %q:\n%s", want, out)
		}
	}
	out = captureStdout(func() {
		if err := cmdGateway(cfg, []string{"quotas", "--json"}); err != nil {
			t.Error(err)
		}
	})
	if out != string(raw)+"\n" {
		t.Fatalf("quotas JSON = %q, want original response", out)
	}
}

func TestGatewayQuotasResetHistoryCommand(t *testing.T) {
	start := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	end, expiry := start.Add(time.Second), start.Add(time.Hour)
	attempts := []api.GatewayResetHistoryEntry{
		{ID: 42, Plan: "alpha & beta", Scope: "weekly", StartedAt: start, Outcome: "pending"},
		{ID: 41, Plan: "alpha & beta", Scope: "fiveHour", StartedAt: start,
			CompletedAt: &end, Automatic: true, Outcome: "unverified", CouponExpiresAt: &expiry},
	}
	server, cfg := newTestServer(map[string]http.HandlerFunc{
		"/v1/gateway/quotas/reset-history": func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet {
				t.Errorf("method = %s, want GET", r.Method)
			}
			if r.URL.RawQuery == "" {
				writeStatus(w, api.GatewayResetHistoryResponse{Attempts: attempts})
				return
			}
			if q := r.URL.Query(); q.Get("plan") != "alpha & beta" || q.Get("before") != "43" || q.Get("limit") != "2" || len(q) != 3 {
				t.Errorf("history query = %v", q)
			}
			writeStatus(w, api.GatewayResetHistoryResponse{Attempts: attempts})
		},
	})
	defer server.Close()

	for _, tc := range []struct {
		args []string
		want []string
	}{
		{nil, []string{"ID", "COUPON EXPIRY", "42 alpha & beta weekly manual pending", "41 alpha & beta fiveHour automatic unverified", end.Format(time.RFC3339), expiry.Format(time.RFC3339)}},
		{[]string{"--plan", "alpha & beta", "--before", "43", "--limit", "2", "--json"}, []string{`"attempts":[`, `"id":42`, `"automatic":true`, `"outcome":"unverified"`}},
	} {
		out := captureStdout(func() {
			if err := cmdGateway(cfg, append([]string{"quotas", "reset-history"}, tc.args...)); err != nil {
				t.Error(err)
			}
		})
		normalized := strings.Join(strings.Fields(out), " ")
		for _, want := range tc.want {
			if !strings.Contains(normalized, want) {
				t.Errorf("reset history missing %q:\n%s", want, out)
			}
		}
	}
	for _, args := range [][]string{{"extra"}, {"--before", "abc"}, {"--limit", "abc"}} {
		if err := cmdGateway(nil, append([]string{"quotas", "reset-history"}, args...)); err == nil {
			t.Errorf("accepted invalid arguments %v", args)
		}
	}
}

func TestGatewayQuotasResetGuardsCommand(t *testing.T) {
	const path = "/v1/gateway/quotas/reset-guards"
	const id = "guard/42"
	guards := []api.GatewayResetGuard{{ID: id, Plan: "bank", Scope: "weekly", Active: true}}
	server, cfg := newTestServer(map[string]http.HandlerFunc{
		path: func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet {
				t.Errorf("method = %s, want GET", r.Method)
			}
			writeStatus(w, api.GatewayResetGuardsResponse{Guards: guards})
		},
		path + "/{id}": func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodDelete {
				t.Errorf("method = %s, want DELETE", r.Method)
			}
			switch r.PathValue("id") {
			case id:
				w.WriteHeader(http.StatusNoContent)
			case "active":
				w.WriteHeader(http.StatusConflict)
				_, _ = w.Write([]byte(`{"error":{"message":"reset in progress"}}`))
			default:
				t.Errorf("unexpected guard ID: %q", r.PathValue("id"))
			}
		},
	})
	defer server.Close()

	for _, tc := range []struct {
		args []string
		want string
	}{
		{nil, "guard/42 bank weekly true"},
		{[]string{"list"}, "guard/42 bank weekly true"},
		{[]string{"list", "--json"}, `{"guards":[{"id":"guard/42","plan":"bank","scope":"weekly","active":true}]}`},
		{[]string{"clear", id}, "Cleared reset guard guard/42."},
		{[]string{"clear", id, "--json"}, `{"id":"guard/42","cleared":true}`},
	} {
		out := captureStdout(func() {
			if err := cmdGateway(cfg, append([]string{"quotas", "reset-guards"}, tc.args...)); err != nil {
				t.Error(err)
			}
		})
		if !strings.Contains(strings.Join(strings.Fields(out), " "), tc.want) {
			t.Errorf("reset guards %v = %q, want %q", tc.args, out, tc.want)
		}
	}
	if err := cmdGateway(cfg, []string{"quotas", "reset-guards", "clear", "active"}); err == nil || !strings.Contains(err.Error(), "reset in progress") {
		t.Errorf("clear active guard error = %v", err)
	}
	for _, args := range [][]string{{"clear"}, {"list", id}, {"unknown"}, {"clear", id, "extra"}} {
		if err := cmdGateway(nil, append([]string{"quotas", "reset-guards"}, args...)); err == nil {
			t.Errorf("accepted invalid arguments %v", args)
		}
	}
}

func TestGatewayQuotasHelp(t *testing.T) {
	var out bytes.Buffer
	old := os.Stderr
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr = writer
	defer func() { os.Stderr = old }()
	defer reader.Close()
	err = cmdGateway(nil, []string{"quotas", "--help"})
	writer.Close()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := out.ReadFrom(reader); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"quotas reset-history", "--before <id>", "quotas reset-guards [list | clear <id>]"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("quota help missing %q:\n%s", want, out.String())
		}
	}
}
