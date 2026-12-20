package main

import (
	"testing"
	"time"

	"github.com/lidessen/crabbro/pkg/api"
)

func TestGatewayPlanCardBillingDisplayAndEditor(t *testing.T) {
	now := time.Now().UTC()
	future := now.Add(72 * time.Hour)
	past := now.Add(-72 * time.Hour)

	st := store{
		conn:          connConnected,
		gwStatusFetch: gwFresh,
		gwStatus:      api.GatewayStatusResponse{Enabled: true, PlanCount: 3, HealthyPlans: 3},
		gwPlansFetch:  gwFresh,
		gwPlans: []api.GatewayPlanStatus{
			{ID: "legacy-plan", Enabled: true, Healthy: true, HasSecret: true},
			{
				ID:          "pass-plan",
				Enabled:     true,
				Healthy:     true,
				HasSecret:   true,
				Description: "Promo token pass",
				Billing: &api.PlanBilling{
					Kind:      api.BillingKindTokenPass,
					Cycle:     api.BillingCycleOneTime,
					Allowance: api.BillingAllowanceExpiring,
					ExpiresAt: future.Format(time.RFC3339),
				},
			},
			{
				ID:      "expired-plan",
				Enabled: true,
				Healthy: true,
				Billing: &api.PlanBilling{
					Kind:      api.BillingKindCredit,
					ExpiresAt: past.Format(time.RFC3339),
				},
			},
		},
	}

	view := gwFrame(t, st)
	for _, want := range []string{
		"Billing: Unspecified",
		"Promo token pass",
		"Token pass · One-time · Expiring",
		"Expires " + future.Local().Format("Jan 2, 2006"),
		"Expired " + past.Local().Format("Jan 2, 2006"),
	} {
		if !view.HasText(want) {
			t.Errorf("missing %q", want)
		}
	}

	// Open the inline editor on legacy-plan and select billing metadata.
	if err := view.Click("Edit details for legacy-plan"); err != nil {
		t.Fatal(err)
	}
	view.Frame()
	for _, want := range []string{"Plan details", "Subscription type", "Billing cycle", "Allowance nature", "Expires at (RFC3339)"} {
		if !view.HasText(want) {
			t.Errorf("editor missing %q", want)
		}
	}
	if err := view.Click("Subscription type: Token pass"); err != nil {
		t.Fatal(err)
	}
	if err := view.Click("Billing cycle: One-time"); err != nil {
		t.Fatal(err)
	}
	if err := view.Click("Allowance nature: Expiring"); err != nil {
		t.Fatal(err)
	}
	view.Frame()
	if err := view.Click("Cancel editing legacy-plan"); err != nil {
		t.Fatal(err)
	}
	view.Frame()
	if view.HasText("Plan details") {
		t.Fatal("editor should close after cancel")
	}
}
