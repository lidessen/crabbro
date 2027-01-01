package config

import (
	"strings"
	"testing"
)

func TestModelFamilyCatalogAndPlanMaterialization(t *testing.T) {
	cat, diags := ParseModelCatalogBytes(ModelsCatalogFile, []byte(`version: 1
defaults:
  shared-model:
    modelFamily: google
providers:
  openai:
    gpt-x:
      modelFamily: openai
`))
	if len(diags) != 0 || cat == nil {
		t.Fatalf("catalog diags = %+v", diags)
	}
	if got := cat.Defaults["shared-model"].ModelFamily; got != "google" {
		t.Fatalf("default modelFamily = %q, want google", got)
	}
	if got := cat.Providers["openai"]["gpt-x"].ModelFamily; got != "openai" {
		t.Fatalf("provider modelFamily = %q, want openai", got)
	}

	planYAML := `version: 1
id: family-plan
provider: openai
credential: k
models:
  shared-model:
    tier: strong
    contextWindow: 200000
  gpt-x:
    tier: strong
    contextWindow: 200000
  override-model:
    modelFamily: anthropic
    tier: strong
    contextWindow: 200000
`
	plan, diags := ValidatePlanBytesWithCatalog("family-plan.yaml", "family-plan", []byte(planYAML), nil, cat)
	if len(diags) != 0 || plan == nil {
		t.Fatalf("plan diags = %+v", diags)
	}
	if got := plan.Models["shared-model"].ModelFamily; got != "google" {
		t.Fatalf("inherited modelFamily = %q, want google", got)
	}
	if got := plan.Models["gpt-x"].ModelFamily; got != "openai" {
		t.Fatalf("provider modelFamily = %q, want openai", got)
	}
	if got := plan.Models["override-model"].ModelFamily; got != "anthropic" {
		t.Fatalf("override modelFamily = %q, want anthropic", got)
	}

	for _, bad := range []string{
		"version: 1\ndefaults:\n  m:\n    modelFamily: OpenAI\n",
		"version: 1\ndefaults:\n  m:\n    modelFamily: bad_family\n",
		"version: 1\ndefaults:\n  m:\n    modelFamily: " + strings.Repeat("a", 65) + "\n",
	} {
		if _, diags := ParseModelCatalogBytes(ModelsCatalogFile, []byte(bad)); len(diags) == 0 {
			t.Fatalf("expected invalid modelFamily diagnostic for %q", bad)
		}
	}

	badPlan := `version: 1
id: bad-family-plan
credential: k
endpoints:
  anthropic:
    baseUrl: https://example.com
models:
  m1:
    modelFamily: OpenAI
    tier: strong
    contextWindow: 200000
`
	if _, diags := ValidatePlanBytes("bad-family-plan.yaml", "bad-family-plan", []byte(badPlan)); len(diags) == 0 {
		t.Fatal("expected schema rejection for non-canonical modelFamily")
	}
}

func TestValidModelFamilyHelper(t *testing.T) {
	for _, ok := range []string{"openai", "google", "anthropic", "glm", "moonshot", "minimax", "deepseek", strings.Repeat("a", 64)} {
		if !ValidModelFamily(ok) {
			t.Fatalf("ValidModelFamily(%q) = false", ok)
		}
	}
	for _, bad := range []string{"", "OpenAI", "open_ai", "-openai", "open ai", strings.Repeat("a", 65)} {
		if ValidModelFamily(bad) {
			t.Fatalf("ValidModelFamily(%q) = true", bad)
		}
	}
}
