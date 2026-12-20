package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/lidessen/crabbro/internal/gateway"
	gwconfig "github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/gateway/protocol"
	"github.com/lidessen/crabbro/internal/gateway/provider"
	"github.com/lidessen/crabbro/internal/shared"
	pkgapi "github.com/lidessen/crabbro/pkg/api"
)

func TestGatewayPlanMetadataEndpoint(t *testing.T) {
	gw, err := gateway.New(gateway.Options{RootDir: t.TempDir()}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer gw.Stop()
	planYAML := `version: 1
id: alpha
credential: alpha_key
endpoints:
  anthropic:
    baseUrl: https://example.com
models: [model-a]
`
	if err := gw.Config.Draft(gwconfig.KindPlan, "alpha", []byte(planYAML)); err != nil {
		t.Fatal(err)
	}
	if err := gw.Config.Commit(gwconfig.KindPlan, "alpha"); err != nil {
		t.Fatal(err)
	}
	s := &Server{mux: http.NewServeMux(), Gateway: gw}
	s.registerRoutes()

	desc := "Annual seat"
	body, _ := json.Marshal(shared.GatewayPlanMetadataRequest{
		Description: &desc,
		Billing: &shared.PlanBilling{
			Kind:      pkgapi.BillingKindSubscription,
			Cycle:     pkgapi.BillingCycleAnnual,
			Allowance: pkgapi.BillingAllowanceRecurring,
		},
	})
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/gateway/plans/alpha/metadata", bytes.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var updated shared.GatewayPlanStatus
	if err := json.Unmarshal(rec.Body.Bytes(), &updated); err != nil {
		t.Fatal(err)
	}
	if updated.Description != desc || updated.Billing == nil || updated.Billing.Cycle != pkgapi.BillingCycleAnnual {
		t.Fatalf("unexpected updated plan: %+v", updated)
	}

	// Reject unknown JSON field.
	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/gateway/plans/alpha/metadata", bytes.NewBufferString(`{"unknown":true}`)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for unknown field, got %d", rec.Code)
	}

	// Reject missing plan with 404.
	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/gateway/plans/missing/metadata", bytes.NewReader(body)))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for missing plan, got %d", rec.Code)
	}

	// Verify /v1/gateway/providers projects optional billing without inventing it for built-ins.
	reg := provider.NewEmptyRegistry()
	if err := reg.RegisterModule(provider.SpecModule{ProviderSpec: provider.ProviderSpec{
		ID:          "custom-pass",
		DisplayName: "Custom Pass",
		Billing:     &shared.PlanBilling{Kind: pkgapi.BillingKindTokenPass, Allowance: pkgapi.BillingAllowanceExpiring},
		Endpoints:   map[string]provider.EndpointDefault{protocol.ProtocolAnthropic: {BaseURL: "https://example.com"}},
	}}); err != nil {
		t.Fatal(err)
	}
	s.Providers = reg
	gw.Providers = reg
	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/gateway/providers", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("providers status = %d", rec.Code)
	}
	var plist shared.GatewayProviderListResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &plist); err != nil {
		t.Fatal(err)
	}
	if len(plist.Providers) != 1 || plist.Providers[0].Billing == nil || plist.Providers[0].Billing.Kind != pkgapi.BillingKindTokenPass {
		t.Fatalf("unexpected providers response: %+v", plist)
	}
}
