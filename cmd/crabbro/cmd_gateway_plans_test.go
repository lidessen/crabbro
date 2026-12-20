package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/lidessen/crabbro/pkg/api"
)

func TestGatewayPlansPrettyBillingAndShow(t *testing.T) {
	now := time.Now().UTC()
	future := now.Add(48 * time.Hour).Format(time.RFC3339)
	past := now.Add(-48 * time.Hour).Format(time.RFC3339)

	plans := api.GatewayPlanListResponse{
		Plans: []api.GatewayPlanStatus{
			{ID: "legacy", Enabled: true, Healthy: true, HasSecret: true},
			{
				ID:          "pass",
				Enabled:     true,
				Healthy:     true,
				HasSecret:   true,
				Description: "One-month coding pass",
				Billing: &api.PlanBilling{
					Kind:      api.BillingKindTokenPass,
					Cycle:     api.BillingCycleOneTime,
					Allowance: api.BillingAllowanceExpiring,
					ExpiresAt: future,
				},
			},
			{
				ID:      "old-pass",
				Enabled: true,
				Healthy: true,
				Billing: &api.PlanBilling{
					Kind:      api.BillingKindTokenPass,
					ExpiresAt: past,
				},
			},
		},
	}

	server, cfg := newTestServer(map[string]http.HandlerFunc{
		"/v1/gateway/plans": func(w http.ResponseWriter, r *http.Request) {
			writeStatus(w, plans)
		},
	})
	defer server.Close()

	pretty := captureStdout(func() {
		if err := cmdGateway(cfg, []string{"plans", "--pretty"}); err != nil {
			t.Fatalf("plans --pretty: %v", err)
		}
	})
	for _, want := range []string{
		"legacy",
		"billing: unspecified",
		"description: One-month coding pass",
		"billing: Token pass · One-time · Expiring (expires " + future + ")",
		"billing: Token pass (expired " + past + ")",
	} {
		if !strings.Contains(pretty, want) {
			t.Errorf("plans --pretty missing %q:\n%s", want, pretty)
		}
	}

	var buf bytes.Buffer
	if err := gatewayPlanShow(cfg, []string{"pass", "--pretty"}, &buf); err != nil {
		t.Fatalf("gatewayPlanShow: %v", err)
	}
	if !strings.Contains(buf.String(), "One-month coding pass") || strings.Contains(buf.String(), "legacy") {
		t.Fatalf("unexpected show output: %s", buf.String())
	}
}

func TestGatewayPlanSetMergesAndValidates(t *testing.T) {
	var gotReq api.GatewayPlanMetadataRequest
	server, cfg := newTestServer(map[string]http.HandlerFunc{
		"/v1/gateway/plans": func(w http.ResponseWriter, r *http.Request) {
			writeStatus(w, api.GatewayPlanListResponse{Plans: []api.GatewayPlanStatus{{
				ID: "alpha",
				Billing: &api.PlanBilling{
					Kind:      api.BillingKindSubscription,
					Cycle:     api.BillingCycleMonthly,
					Allowance: api.BillingAllowanceRecurring,
				},
			}}})
		},
		"/v1/gateway/plans/alpha/metadata": func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost {
				t.Errorf("method = %s, want POST", r.Method)
			}
			gotReq = api.GatewayPlanMetadataRequest{}
			if err := json.NewDecoder(r.Body).Decode(&gotReq); err != nil {
				t.Errorf("decode body: %v", err)
			}
			writeStatus(w, api.GatewayPlanStatus{
				ID:          "alpha",
				Description: "Updated",
				Billing:     gotReq.Billing,
			})
		},
	})
	defer server.Close()

	var out bytes.Buffer
	if err := gatewayPlanSet(cfg, []string{"alpha", "--cycle", "annual", "--description", "Updated", "--pretty"}, &out); err != nil {
		t.Fatalf("gatewayPlanSet: %v", err)
	}
	if gotReq.Billing == nil || gotReq.Billing.Kind != api.BillingKindSubscription ||
		gotReq.Billing.Cycle != api.BillingCycleAnnual || gotReq.Billing.Allowance != api.BillingAllowanceRecurring {
		t.Fatalf("expected merged billing update, got %+v", gotReq.Billing)
	}
	if gotReq.Description == nil || *gotReq.Description != "Updated" {
		t.Fatalf("expected description Updated, got %+v", gotReq.Description)
	}
	if !strings.Contains(out.String(), "Subscription · Annual · Recurring") {
		t.Fatalf("unexpected pretty output: %s", out.String())
	}

	if err := gatewayPlanSet(cfg, []string{"alpha", "--kind", "bogus"}, &out); err == nil {
		t.Fatal("expected error for invalid --kind")
	}
	if err := gatewayPlanSet(cfg, []string{"alpha", "--clear-billing", "--kind", "credit"}, &out); err == nil {
		t.Fatal("expected error for conflicting --clear-billing and --kind")
	}
	if err := gatewayPlanSet(cfg, []string{"alpha", "--clear-billing"}, &out); err != nil {
		t.Fatalf("clear billing failed: %v", err)
	}
	if gotReq.Billing == nil || !gotReq.Billing.IsEmpty() {
		t.Fatalf("expected empty billing clear payload, got %+v", gotReq.Billing)
	}
}
