package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lidessen/crabbro/internal/gateway/protocol"
	"github.com/lidessen/crabbro/internal/gateway/provider"
	"github.com/lidessen/crabbro/pkg/api"
)

func TestPlanBillingSchemaAndLegacyCompatibility(t *testing.T) {
	legacy := `version: 1
id: legacy
credential: legacy_key
endpoints:
  anthropic:
    baseUrl: https://example.com
models: [model-a]
`
	p, diags := ValidatePlanBytes("legacy.yaml", "legacy", []byte(legacy))
	if len(diags) != 0 {
		t.Fatalf("legacy plan failed validation: %+v", diags)
	}
	if p.Billing != nil {
		t.Fatalf("legacy plan should keep nil Billing, got %+v", p.Billing)
	}

	annotated := `version: 1
id: pass
description: Limited coding pass
billing:
  kind: token-pass
  cycle: one-time
  allowance: expiring
  expiresAt: "2027-06-01T12:00:00Z"
credential: pass_key
endpoints:
  openai-chat:
    baseUrl: https://example.com/v1
models: [model-b]
`
	p, diags = ValidatePlanBytes("pass.yaml", "pass", []byte(annotated))
	if len(diags) != 0 {
		t.Fatalf("annotated plan failed validation: %+v", diags)
	}
	if p.Description != "Limited coding pass" || p.Billing == nil ||
		p.Billing.Kind != api.BillingKindTokenPass ||
		p.Billing.Cycle != api.BillingCycleOneTime ||
		p.Billing.Allowance != api.BillingAllowanceExpiring ||
		p.Billing.ExpiresAt != "2027-06-01T12:00:00Z" {
		t.Fatalf("unexpected materialized billing: %+v", p.Billing)
	}

	for name, bad := range map[string]string{
		"bad-kind": `version: 1
id: bad
billing: { kind: invalid }
credential: k
endpoints: { anthropic: { baseUrl: https://example.com } }
models: [m]
`,
		"extra-field": `version: 1
id: bad
billing: { kind: subscription, extra: true }
credential: k
endpoints: { anthropic: { baseUrl: https://example.com } }
models: [m]
`,
		"bad-expiry": `version: 1
id: bad
billing: { kind: token-pass, expiresAt: "tomorrow" }
credential: k
endpoints: { anthropic: { baseUrl: https://example.com } }
models: [m]
`,
	} {
		if _, diags := ValidatePlanBytes("bad.yaml", "bad", []byte(bad)); len(diags) == 0 {
			t.Errorf("%s: expected validation diagnostic", name)
		}
	}
}

func TestProviderBillingMaterializationAndBuiltinsStayHonest(t *testing.T) {
	for _, spec := range provider.DefaultRegistry.List() {
		if spec.Billing != nil {
			t.Errorf("built-in provider %q should not invent default billing metadata: %+v", spec.ID, spec.Billing)
		}
	}

	reg := provider.NewEmptyRegistry()
	if err := reg.RegisterModule(provider.SpecModule{ProviderSpec: provider.ProviderSpec{
		ID:          "acme",
		DisplayName: "Acme",
		Billing: &api.PlanBilling{
			Kind:      api.BillingKindSubscription,
			Cycle:     api.BillingCycleMonthly,
			Allowance: api.BillingAllowanceRecurring,
		},
		Endpoints: map[string]provider.EndpointDefault{
			protocol.ProtocolAnthropic: {BaseURL: "https://acme.example.com"},
		},
	}}); err != nil {
		t.Fatal(err)
	}

	minimal := `version: 1
id: acme-min
provider: acme
credential: acme_key
models: [m1]
`
	p, diags := ValidatePlanBytesWithRegistry("acme-min.yaml", "acme-min", []byte(minimal), reg)
	if len(diags) != 0 {
		t.Fatalf("unexpected diags: %+v", diags)
	}
	if p.Billing == nil || p.Billing.Kind != api.BillingKindSubscription || p.Billing.Cycle != api.BillingCycleMonthly || p.Billing.Allowance != api.BillingAllowanceRecurring {
		t.Fatalf("expected inherited billing, got %+v", p.Billing)
	}

	override := `version: 1
id: acme-pass
provider: acme
credential: acme_key
billing:
  kind: token-pass
  allowance: expiring
  expiresAt: "2027-01-01T00:00:00Z"
models: [m1]
`
	op, diags := ValidatePlanBytesWithRegistry("acme-pass.yaml", "acme-pass", []byte(override), reg)
	if len(diags) != 0 {
		t.Fatalf("unexpected diags: %+v", diags)
	}
	if op.Billing == nil || op.Billing.Kind != api.BillingKindTokenPass || op.Billing.Cycle != api.BillingCycleMonthly || op.Billing.Allowance != api.BillingAllowanceExpiring {
		t.Fatalf("expected merged billing override, got %+v", op.Billing)
	}
}

func TestStoreUpdatePlanMetadataPreservesYAMLAndAtomicReload(t *testing.T) {
	dir := t.TempDir()
	plansDir := filepath.Join(dir, "plans")
	if err := os.MkdirAll(plansDir, 0o700); err != nil {
		t.Fatal(err)
	}
	original := `# keep this comment
version: 1
id: alpha
credential: alpha_key
endpoints:
  anthropic:
    baseUrl: https://example.com
models:
  - model-a
`
	livePath := filepath.Join(plansDir, "alpha.yaml")
	if err := os.WriteFile(livePath, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	st := Open(dir)

	desc := "Monthly coding subscription"
	err := st.UpdatePlanMetadata("alpha", api.GatewayPlanMetadataRequest{
		Description: &desc,
		Billing: &api.PlanBilling{
			Kind:      api.BillingKindSubscription,
			Cycle:     api.BillingCycleMonthly,
			Allowance: api.BillingAllowanceRecurring,
		},
	})
	if err != nil {
		t.Fatalf("UpdatePlanMetadata: %v", err)
	}
	got := st.Snapshot().AllPlans["alpha"]
	if got == nil || got.Description != desc || got.Billing == nil || got.Billing.Kind != api.BillingKindSubscription {
		t.Fatalf("unexpected reloaded plan: %+v", got)
	}
	rawBytes, err := os.ReadFile(livePath)
	if err != nil {
		t.Fatal(err)
	}
	raw := string(rawBytes)
	for _, keep := range []string{"# keep this comment", "credential: alpha_key", "- model-a", "kind: subscription"} {
		if !strings.Contains(raw, keep) {
			t.Errorf("updated YAML missing %q:\n%s", keep, raw)
		}
	}

	// Partial update leaves description untouched while clearing billing.
	if err := st.UpdatePlanMetadata("alpha", api.GatewayPlanMetadataRequest{
		Billing: &api.PlanBilling{},
	}); err != nil {
		t.Fatalf("clear billing: %v", err)
	}
	got = st.Snapshot().AllPlans["alpha"]
	if got.Description != desc || got.Billing != nil {
		t.Fatalf("expected description preserved and billing cleared, got desc=%q billing=%+v", got.Description, got.Billing)
	}

	// Missing plan returns os.ErrNotExist.
	if err := st.UpdatePlanMetadata("missing", api.GatewayPlanMetadataRequest{Description: &desc}); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected ErrNotExist, got %v", err)
	}

	// Invalid billing leaves live file untouched.
	if err := st.UpdatePlanMetadata("alpha", api.GatewayPlanMetadataRequest{Billing: &api.PlanBilling{Kind: "bogus"}}); err == nil {
		t.Fatal("expected error for invalid billing kind")
	}
	if st.Snapshot().AllPlans["alpha"].Description != desc {
		t.Fatal("failed update mutated live plan")
	}
}
