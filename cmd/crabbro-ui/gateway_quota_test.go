package main

import (
	"encoding/json"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/lidessen/crabbro/pkg/api"
)

func TestGatewayResetCouponCard(t *testing.T) {
	expiry := time.Now().UTC().Add(time.Hour)
	later := expiry.Add(time.Hour)
	plan := api.GatewayPlanStatus{
		ID: "coding", Enabled: true, Healthy: true, HasSecret: true,
		SupportsReset: true, SupportedResetScopes: []string{"weekly", "fiveHour", "monthly"},
		RemoteQuota: &api.RemoteQuotaJSON{
			ResetsRemaining: 3, SoonestResetExpiry: &expiry,
			Resets: []api.RemoteResetCoupon{
				{Scope: "weekly", ExpiresAt: &later},
				{Scope: "fiveHour", ExpiresAt: &expiry},
				{Scope: "fiveHour"},
			},
		},
	}
	a := newAppForTest(store{gwPlansFetch: gwFresh, gwPlans: []api.GatewayPlanStatus{plan}}, 1)
	resetSent := false
	a.c = newTestControlClient(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/gateway/quotas/reset":
			var req api.GatewayQuotaResetRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Errorf("decode reset request: %v", err)
			}
			if want := (api.GatewayQuotaResetRequest{Plan: "coding", Scope: "weekly"}); req != want || r.Method != http.MethodPost {
				t.Errorf("reset request = %s %+v, want POST %+v", r.Method, req, want)
			}
			resetSent = true
			_, _ = io.WriteString(w, `{"redeemed":true,"scope":"weekly"}`)
		case "/v1/gateway/plans":
			if !resetSent {
				t.Error("plans refreshed before redemption")
			}
			_, _ = io.WriteString(w, `{"plans":[{"id":"coding","supportsReset":true,"remoteQuota":{"resetsRemaining":0}}]}`)
		default:
			t.Errorf("unexpected request: %s", r.URL.Path)
			http.NotFound(w, r)
		}
	})

	view := gwFrameApp(t, a)
	for _, want := range []string{
		"Reset coupons remaining: 3 · fiveHour: 2 · weekly: 1",
		"Soonest coupon expiry: " + expiry.Format("2006-01-02 15:04 MST"),
		"Reset fiveHour quota",
	} {
		if !view.HasText(want) {
			t.Errorf("missing %q", want)
		}
	}
	if view.HasText("Reset monthly quota") {
		t.Error("monthly reset offered without a coupon")
	}
	if err := view.Click("Reset weekly quota for coding"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for a.gwQuotaResetting && time.Now().Before(deadline) {
		a.drainQueue()
		if a.gwQuotaResetting {
			time.Sleep(time.Millisecond)
		}
	}
	if a.gwQuotaResetting {
		t.Fatal("quota reset did not complete")
	}
	view.Frame()
	if !resetSent || !view.HasText("Reset coupons remaining: 0") || view.HasText("Reset weekly quota") {
		t.Fatalf("view did not reflect redemption: %v", view.Texts())
	}
}

func TestGatewayResetCouponAvailability(t *testing.T) {
	for _, tc := range []struct {
		name    string
		support bool
		quota   *api.RemoteQuotaJSON
		want    []string
	}{
		{"unsupported", false, &api.RemoteQuotaJSON{}, []string{"Quota reset unsupported"}},
		{"empty", true, &api.RemoteQuotaJSON{}, []string{"Reset coupons remaining: 0"}},
		{"unfetched", true, nil, []string{"Reset coupon count unavailable"}},
		{"list failed", true, &api.RemoteQuotaJSON{ResetListError: "provider request failed"},
			[]string{"Reset coupon count unavailable", "Reset coupon list: provider request failed"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			view := gwFrame(t, store{gwPlansFetch: gwFresh, gwPlans: []api.GatewayPlanStatus{{
				ID: "coding", SupportsReset: tc.support, SupportedResetScopes: []string{"weekly"}, RemoteQuota: tc.quota,
			}}})
			for _, want := range tc.want {
				if !view.HasText(want) {
					t.Errorf("missing %q", want)
				}
			}
			if view.HasText("Quota reset unsupported") != !tc.support ||
				view.HasText("Reset coupons remaining: 0") != (tc.name == "empty") ||
				view.HasText("Reset weekly quota") {
				t.Errorf("unexpected reset state: %v", view.Texts())
			}
		})
	}
}
