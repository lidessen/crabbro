package config

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/lidessen/crabbro/internal/gateway/protocol"
	"github.com/lidessen/crabbro/internal/gateway/provider"
)

func TestModelsCatalogMissingSucceedsCleanly(t *testing.T) {
	dir := t.TempDir()
	cat, diags, ok := LoadModelCatalog(dir)
	if !ok || len(diags) != 0 || cat != nil {
		t.Fatalf("missing models.yaml should succeed cleanly, got cat=%v diags=%+v ok=%v", cat, diags, ok)
	}

	plansDir := filepath.Join(dir, "plans")
	routesDir := filepath.Join(dir, "routes")
	if err := os.MkdirAll(plansDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(routesDir, 0o700); err != nil {
		t.Fatal(err)
	}
	planYAML := `version: 1
id: brand-new-plan
provider: zcode
credential: zcode_key
models: [future-model-2099]
`
	routeYAML := `version: 1
id: default-gen
family: generative
match:
  models: ["*"]
targets:
  - plan: brand-new-plan
    model: future-model-2099
`
	if err := os.WriteFile(filepath.Join(plansDir, "brand-new-plan.yaml"), []byte(planYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(routesDir, "default-gen.yaml"), []byte(routeYAML), 0o600); err != nil {
		t.Fatal(err)
	}

	st := Open(dir)
	snap := st.Snapshot()
	if len(snap.Diagnostics) != 0 {
		t.Fatalf("unexpected diagnostics without models.yaml: %+v", snap.Diagnostics)
	}
	if snap.ModelsCatalog != nil {
		t.Fatalf("expected nil ModelsCatalog when file absent, got %+v", snap.ModelsCatalog)
	}
	assertUniversalModelDefaults(t, "future-model-2099", snap.Plans["brand-new-plan"].Models["future-model-2099"])
	if len(snap.Routes) != 1 || snap.Routes[0].ID != "default-gen" {
		t.Fatalf("expected route loaded cleanly: %+v", snap.Routes)
	}
}

func TestModelsCatalogPrecedenceAndOverrides(t *testing.T) {
	reg := provider.NewEmptyRegistry()
	if err := reg.RegisterPluginProvider("plugin-x", provider.ProviderSpec{
		ID:                "vendor",
		DisplayName:       "Vendor",
		PluginAuthMethods: []provider.AuthMethodSpec{{Kind: provider.APIKey}},
		Endpoints: map[string]provider.EndpointDefault{
			protocol.ProtocolAnthropic:       {BaseURL: "https://vendor.example.com/anthropic"},
			protocol.ProtocolOpenAIChat:      {BaseURL: "https://vendor.example.com/v1"},
			protocol.ProtocolOpenAIResponses: {BaseURL: "https://vendor.example.com/v1"},
			protocol.ProtocolOpenAIDecisions: {BaseURL: "https://vendor.example.com/v1"},
		},
		Models: map[string]provider.ModelDefault{
			"shared-model": {
				Endpoints:       []string{protocol.ProtocolAnthropic},
				Tier:            TierFast,
				CodingScore:     testFloat64Ptr(0.5),
				ContextWindow:   64000,
				MaxOutputTokens: 8192,
				Capabilities: provider.CapabilitiesPatch{
					Tools:  testBoolPtr(true),
					Vision: testBoolPtr(false),
				},
				ExtraBody: map[string]any{
					"from_plugin":  true,
					"drop_at_def":  "bye",
					"drop_at_plan": "bye2",
				},
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	catalogYAML := `version: 1
defaults:
  shared-model:
    tier: strong
    codingScore: 0.8
    contextWindow: 500000
    maxOutputTokens: 16384
    capabilities:
      vision: true
    extraBody:
      drop_at_def: null
      from_default: true
  global-only:
    tier: frontier
    contextWindow: 1000000
    maxOutputTokens: 64000
    capabilities:
      thinking: false
providers:
  vendor:
    shared-model:
      endpoints: [openai-chat, openai-responses]
      tier: frontier
      codingScore: 0.91
      extraBody:
        from_provider: 42
    unrestricted-model:
      endpoints: []
    decision-model:
      endpoints: [openai-decisions]
      tier: fast
      codingScore: 0.75
      contextWindow: 272000
      maxOutputTokens: 16384
      capabilities:
        tools: false
        thinking: false
        promptCache: false
        structuredOutput: true
        vision: true
`
	cat, diags := ParseModelCatalogBytes(ModelsCatalogFile, []byte(catalogYAML))
	if len(diags) != 0 {
		t.Fatalf("unexpected catalog diagnostics: %+v", diags)
	}

	planYAML := `version: 1
id: vendor-plan
provider: vendor
credential: vendor_key
models:
  shared-model:
    maxOutputTokens: 32768
    extraBody:
      drop_at_plan: null
      from_plan: true
  global-only: {}
  decision-model: {}
  unrestricted-model: {}
  brand-new: {}
`
	p, diags := ValidatePlanBytesWithCatalog("vendor-plan.yaml", "vendor-plan", []byte(planYAML), reg, cat)
	if len(diags) != 0 {
		t.Fatalf("unexpected plan diagnostics: %+v", diags)
	}

	shared := p.Models["shared-model"]
	if !slices.Equal(shared.Endpoints, []string{ProtocolOpenAIChat, ProtocolOpenAIResponses}) {
		t.Fatalf("expected provider catalog endpoints override, got %v", shared.Endpoints)
	}
	if shared.Tier != TierFrontier || shared.EffectiveCodingScore() != 0.91 || shared.ContextWindow != 500000 || shared.MaxOutputTokens != 32768 {
		t.Fatalf("unexpected scalar precedence on shared-model: %+v", shared)
	}
	if !shared.Capabilities.Tools || !shared.Capabilities.Vision || !shared.Capabilities.Thinking ||
		!shared.Capabilities.StructuredOutput || !shared.AllowsPromptCache() {
		t.Fatalf("unexpected capabilities merge on shared-model: %+v", shared.Capabilities)
	}
	wantExtra := map[string]any{
		"from_plugin":   true,
		"from_default":  true,
		"from_provider": 42,
		"from_plan":     true,
	}
	if !reflect.DeepEqual(shared.ExtraBody, wantExtra) {
		t.Fatalf("extraBody = %+v, want %+v", shared.ExtraBody, wantExtra)
	}

	globalOnly := p.Models["global-only"]
	if globalOnly.Tier != TierFrontier || globalOnly.ContextWindow != 1000000 || globalOnly.MaxOutputTokens != 64000 ||
		globalOnly.Capabilities.Thinking || !globalOnly.Capabilities.Tools {
		t.Fatalf("unexpected global-only model: %+v", globalOnly)
	}

	dec := p.Models["decision-model"]
	if !slices.Equal(dec.Endpoints, []string{ProtocolOpenAIDecisions}) || dec.Tier != TierFast ||
		dec.EffectiveCodingScore() != 0.75 || dec.ContextWindow != 272000 || dec.MaxOutputTokens != 16384 ||
		dec.Capabilities.Tools || dec.Capabilities.Thinking || dec.AllowsPromptCache() ||
		!dec.Capabilities.StructuredOutput || !dec.Capabilities.Vision {
		t.Fatalf("unexpected decision-model: %+v", dec)
	}

	if len(p.Models["unrestricted-model"].Endpoints) != 0 {
		t.Fatalf("expected unrestricted-model endpoints nil, got %v", p.Models["unrestricted-model"].Endpoints)
	}
	assertUniversalModelDefaults(t, "brand-new", p.Models["brand-new"])
}

func TestModelsCatalogClearEndpointsAndHotReload(t *testing.T) {
	dir := t.TempDir()
	plansDir := filepath.Join(dir, "plans")
	routesDir := filepath.Join(dir, "routes")
	if err := os.MkdirAll(plansDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(routesDir, 0o700); err != nil {
		t.Fatal(err)
	}

	planYAML := `version: 1
id: cc
provider: commandcode
credential: cc_key
models: [claude-sonnet-5-5, custom-model]
`
	routeYAML := `version: 1
id: anth
family: generative
match:
  models: ["*"]
targets:
  - plan: cc
    model: claude-sonnet-5-5
    endpointProtocol: anthropic
`
	if err := os.WriteFile(filepath.Join(plansDir, "cc.yaml"), []byte(planYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(routesDir, "anth.yaml"), []byte(routeYAML), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. Initial load without models.yaml uses universal defaults.
	st := Open(dir)
	gen1 := st.Snapshot().Generation
	assertUniversalModelDefaults(t, "claude-sonnet-5-5", st.Snapshot().Plans["cc"].Models["claude-sonnet-5-5"])

	// 2. Add models.yaml restricting claude-sonnet-5-5 to anthropic + 1M context + 64k output.
	catPath := filepath.Join(dir, ModelsCatalogFile)
	catV1 := `version: 1
defaults:
  claude-sonnet-5-5:
    endpoints: [openai-chat]
providers:
  commandcode:
    claude-sonnet-5-5:
      endpoints: [anthropic]
      tier: frontier
      codingScore: 0.93
      contextWindow: 1000000
      maxOutputTokens: 64000
`
	if err := os.WriteFile(catPath, []byte(catV1), 0o600); err != nil {
		t.Fatal(err)
	}
	diags, complete := st.Reload()
	if !complete || len(diags) != 0 {
		t.Fatalf("reload with valid models.yaml failed: complete=%v diags=%+v", complete, diags)
	}
	snap2 := st.Snapshot()
	if snap2.Generation <= gen1 {
		t.Fatalf("expected generation increment after reload: %d -> %d", gen1, snap2.Generation)
	}
	sonnet := snap2.Plans["cc"].Models["claude-sonnet-5-5"]
	if !slices.Equal(sonnet.Endpoints, []string{ProtocolAnthropic}) || sonnet.Tier != TierFrontier ||
		sonnet.ContextWindow != 1000000 || sonnet.MaxOutputTokens != 64000 {
		t.Fatalf("expected reloaded catalog overrides on claude-sonnet-5-5, got %+v", sonnet)
	}
	assertUniversalModelDefaults(t, "custom-model", snap2.Plans["cc"].Models["custom-model"])

	// 3. Store.Status and Store.ValidateFile must validate against live models.yaml.
	statuses, statusOK, err := st.Status()
	if err != nil || !statusOK || len(statuses) != 2 {
		t.Fatalf("unexpected status with models.yaml: ok=%v err=%v statuses=%+v", statusOK, err, statuses)
	}

	// 4. Corrupt models.yaml preserves last-known-good catalog and reports diagnostic.
	if err := os.WriteFile(catPath, []byte("version: 1\nbogusKey: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	diags, complete = st.Reload()
	if complete || len(diags) == 0 || diags[0].File != ModelsCatalogFile {
		t.Fatalf("expected models.yaml diagnostic on corrupt edit: complete=%v diags=%+v", complete, diags)
	}
	if got := st.Snapshot().Plans["cc"].Models["claude-sonnet-5-5"]; got.ContextWindow != 1000000 || got.MaxOutputTokens != 64000 {
		t.Fatalf("last-known-good catalog must be preserved on corrupt models.yaml: %+v", got)
	}

	// 5. Valid models.yaml that breaks cross-file route constraint keeps previous active snapshot.
	conflictCat := `version: 1
providers:
  commandcode:
    claude-sonnet-5-5:
      endpoints: [openai-chat]
`
	if err := os.WriteFile(catPath, []byte(conflictCat), 0o600); err != nil {
		t.Fatal(err)
	}
	diags, complete = st.Reload()
	if complete || len(diags) == 0 || !strings.Contains(diags[0].Message, "endpoint protocol not allowed") {
		t.Fatalf("expected cross-file diagnostic on conflicting models.yaml: complete=%v diags=%+v", complete, diags)
	}
	if got := st.Snapshot().Plans["cc"].Models["claude-sonnet-5-5"]; !slices.Equal(got.Endpoints, []string{ProtocolAnthropic}) {
		t.Fatalf("active snapshot must stay on last valid endpoints on cross-file failure: %+v", got)
	}

	// 6. Removing models.yaml cleanly reverts to universal defaults.
	if err := os.Remove(catPath); err != nil {
		t.Fatal(err)
	}
	diags, complete = st.Reload()
	if !complete || len(diags) != 0 {
		t.Fatalf("reload after deleting models.yaml failed: complete=%v diags=%+v", complete, diags)
	}
	if st.Snapshot().ModelsCatalog != nil {
		t.Fatal("expected nil ModelsCatalog after file deletion")
	}
	assertUniversalModelDefaults(t, "claude-sonnet-5-5", st.Snapshot().Plans["cc"].Models["claude-sonnet-5-5"])

	// 7. Provider entry with endpoints: [] clears defaults.endpoints restriction.
	clearCat := `version: 1
defaults:
  claude-sonnet-5-5:
    endpoints: [openai-chat]
providers:
  commandcode:
    claude-sonnet-5-5:
      endpoints: []
`
	if err := os.WriteFile(catPath, []byte(clearCat), 0o600); err != nil {
		t.Fatal(err)
	}
	diags, complete = st.Reload()
	if !complete || len(diags) != 0 {
		t.Fatalf("reload clearing endpoints failed: complete=%v diags=%+v", complete, diags)
	}
	if got := st.Snapshot().Plans["cc"].Models["claude-sonnet-5-5"]; len(got.Endpoints) != 0 {
		t.Fatalf("expected endpoints: [] in provider section to clear defaults restriction, got %v", got.Endpoints)
	}
}

func TestModelsCatalogValidationRejections(t *testing.T) {
	cases := []struct {
		name     string
		yaml     string
		wantPath string
	}{
		{"empty document", "", "$"},
		{"multiple documents", "version: 1\n---\nversion: 1\n", "$"},
		{"wrong version", "version: 2\n", "$.version"},
		{"unknown top-level field", "version: 1\nmodels: {}\n", "$"},
		{"unknown model field", "version: 1\ndefaults:\n  m1:\n    contextwindow: 200000\n", "$"},
		{"invalid protocol", "version: 1\ndefaults:\n  m1:\n    endpoints: [bogus]\n", "$.defaults.m1.endpoints[0]"},
		{"invalid tier", "version: 1\nproviders:\n  openai:\n    m1:\n      tier: omega\n", "$.providers.openai.m1.tier"},
		{"codingScore too high", "version: 1\ndefaults:\n  m1:\n    codingScore: 1.5\n", "$.defaults.m1.codingScore"},
		{"codingScore negative", "version: 1\ndefaults:\n  m1:\n    codingScore: -0.1\n", "$.defaults.m1.codingScore"},
		{"contextWindow too small", "version: 1\ndefaults:\n  m1:\n    contextWindow: 512\n", "$.defaults.m1.contextWindow"},
		{"negative maxOutputTokens", "version: 1\ndefaults:\n  m1:\n    maxOutputTokens: -1\n", "$.defaults.m1.maxOutputTokens"},
		{"invalid cacheTtl", "version: 1\ndefaults:\n  m1:\n    cacheTtl: nope\n", "$.defaults.m1.cacheTtl"},
		{"empty provider id", "version: 1\nproviders:\n  \"\":\n    m1: {}\n", "$.providers"},
		{"empty model id", "version: 1\ndefaults:\n  \"\": {}\n", "$.defaults"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cat, diags := ParseModelCatalogBytes(ModelsCatalogFile, []byte(tc.yaml))
			if cat != nil || len(diags) == 0 {
				t.Fatalf("expected validation failure for %s, got cat=%v diags=%+v", tc.name, cat, diags)
			}
			if !strings.Contains(diags[0].Path, tc.wantPath) {
				t.Fatalf("expected diagnostic path containing %q, got %+v", tc.wantPath, diags)
			}
		})
	}

	// Reject symlink models.yaml.
	dir := t.TempDir()
	target := filepath.Join(dir, "real.yaml")
	if err := os.WriteFile(target, []byte("version: 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, ModelsCatalogFile)); err != nil {
		t.Fatal(err)
	}
	if _, diags, ok := LoadModelCatalog(dir); ok || len(diags) == 0 || diags[0].Message != "symlink" {
		t.Fatalf("expected symlink rejection, got ok=%v diags=%+v", ok, diags)
	}
}

func TestModelsCatalogCanonicalFamilyInheritance(t *testing.T) {
	reg := provider.NewEmptyRegistry()
	if err := reg.RegisterPluginProvider("plugin-or", provider.ProviderSpec{
		ID:                "openrouter",
		DisplayName:       "OpenRouter",
		PluginAuthMethods: []provider.AuthMethodSpec{{Kind: provider.APIKey}},
		Endpoints: map[string]provider.EndpointDefault{
			protocol.ProtocolOpenAIChat: {BaseURL: "https://or.example.com/v1"},
			protocol.ProtocolAnthropic:  {BaseURL: "https://or.example.com/anthropic"},
		},
	}); err != nil {
		t.Fatal(err)
	}

	catalogYAML := `version: 1
defaults:
  deepseek-v4.1-flash:
    tier: strong
    codingScore: 0.88
    contextWindow: 128000
    maxOutputTokens: 16384
    capabilities:
      vision: false
    extraBody:
      from_family: true
  deepseek/deepseek-v4.1-flash:
    tier: fast
    extraBody:
      from_exact_default: true
  exact-200k:
    contextWindow: 200000
  no-ctx-family:
    codingScore: 0.77
  Vendor-A/Shared-Slug:
    contextWindow: 96000
  glm-5.4:
    contextWindow: 100000
  GLM-5.4:
    contextWindow: 200000
providers:
  openrouter:
    deepseek/deepseek-v4.1-flash:
      endpoints: [openai-chat]
      codingScore: 0.91
      extraBody:
        from_provider: true
    OpenRouter/DeepSeek/DeepSeek-V4.1-Flash:
      endpoints: [openai-chat]
    other-vendor/DeepSeek-V4.1-Flash:
      endpoints: [openai-chat]
`
	cat, diags := ParseModelCatalogBytes(ModelsCatalogFile, []byte(catalogYAML))
	if len(diags) != 0 {
		t.Fatalf("unexpected catalog diagnostics: %+v", diags)
	}

	planYAML := `version: 1
id: or-plan
provider: openrouter
credential: or_key
models:
  deepseek/deepseek-v4.1-flash: {}
  OpenRouter/DeepSeek/DeepSeek-V4.1-Flash: {}
  other-vendor/DeepSeek-V4.1-Flash: {}
  exact-200k: {}
  vendor/no-ctx-family: {}
  Vendor-A/Shared-Slug: {}
  vendor-a/shared-slug: {}
  vendor-b/shared-slug: {}
  glm-5.4: {}
  GLM-5.4: {}
  zhipu/glm-5.4: {}
  completely-unknown: {}
  explicit-plan-ctx:
    contextWindow: 200000
`
	p, diags := ValidatePlanBytesWithCatalog("or-plan.yaml", "or-plan", []byte(planYAML), reg, cat)
	if len(diags) != 0 {
		t.Fatalf("unexpected plan diagnostics: %+v", diags)
	}

	// Precedence: canonical family -> exact default -> provider delta.
	prefixed := p.Models["deepseek/deepseek-v4.1-flash"]
	if prefixed.ContextWindow != 128000 || !prefixed.HasKnownContextWindow() || prefixed.MaxOutputTokens != 16384 {
		t.Fatalf("prefixed model did not inherit canonical limits: %+v", prefixed)
	}
	if prefixed.Tier != TierFast || prefixed.EffectiveCodingScore() != 0.91 || prefixed.Capabilities.Vision {
		t.Fatalf("prefixed model precedence wrong: %+v", prefixed)
	}
	if !slices.Equal(prefixed.Endpoints, []string{ProtocolOpenAIChat}) {
		t.Fatalf("prefixed model endpoints = %v, want [openai-chat]", prefixed.Endpoints)
	}
	wantExtra := map[string]any{
		"from_family":        true,
		"from_exact_default": true,
		"from_provider":      true,
	}
	if !reflect.DeepEqual(prefixed.ExtraBody, wantExtra) {
		t.Fatalf("prefixed extraBody = %+v, want %+v", prefixed.ExtraBody, wantExtra)
	}

	// Multi-segment prefix + mixed case inherits canonical family default cleanly.
	nested := p.Models["OpenRouter/DeepSeek/DeepSeek-V4.1-Flash"]
	if nested.ContextWindow != 128000 || !nested.HasKnownContextWindow() || nested.Tier != TierStrong || nested.EffectiveCodingScore() != 0.88 {
		t.Fatalf("nested prefixed model did not inherit canonical family: %+v", nested)
	}
	if !slices.Equal(nested.Endpoints, []string{ProtocolOpenAIChat}) {
		t.Fatalf("nested prefixed endpoints = %v, want [openai-chat]", nested.Endpoints)
	}

	// Different vendor prefix still inherits canonical family default.
	other := p.Models["other-vendor/DeepSeek-V4.1-Flash"]
	if other.ContextWindow != 128000 || !other.HasKnownContextWindow() || other.Tier != TierStrong {
		t.Fatalf("other-vendor model did not inherit canonical family: %+v", other)
	}

	// Explicit 200000 in defaults or plan is marked known, unlike fallback 200000.
	if got := p.Models["exact-200k"]; got.ContextWindow != provider.DefaultModelContextWindow || !got.HasKnownContextWindow() {
		t.Fatalf("explicit default 200000 must be known: %+v", got)
	}
	if got := p.Models["explicit-plan-ctx"]; got.ContextWindow != provider.DefaultModelContextWindow || !got.HasKnownContextWindow() {
		t.Fatalf("explicit plan 200000 must be known: %+v", got)
	}

	// Canonical family entry without contextWindow keeps fallback unknown.
	if got := p.Models["vendor/no-ctx-family"]; got.EffectiveCodingScore() != 0.77 || got.ContextWindow != provider.DefaultModelContextWindow || got.HasKnownContextWindow() {
		t.Fatalf("no-ctx-family should inherit codingScore but stay unknown contextWindow: %+v", got)
	}

	// Unregistered model keeps fallback 200000 and HasKnownContextWindow() == false.
	if got := p.Models["completely-unknown"]; got.ContextWindow != provider.DefaultModelContextWindow || got.HasKnownContextWindow() {
		t.Fatalf("unknown model must not claim known contextWindow: %+v", got)
	}

	// Vendor-prefixed default matches exact and case-insensitive exact, without leaking across vendors.
	if got := p.Models["Vendor-A/Shared-Slug"]; got.ContextWindow != 96000 || !got.HasKnownContextWindow() {
		t.Fatalf("exact vendor-prefixed default failed: %+v", got)
	}
	if got := p.Models["vendor-a/shared-slug"]; got.ContextWindow != 96000 || !got.HasKnownContextWindow() {
		t.Fatalf("case-insensitive vendor-prefixed default failed: %+v", got)
	}
	if got := p.Models["vendor-b/shared-slug"]; got.ContextWindow != provider.DefaultModelContextWindow || got.HasKnownContextWindow() {
		t.Fatalf("vendor-prefixed default must not leak to another vendor: %+v", got)
	}

	// Ambiguous case-variant canonical keys keep exact matches and refuse arbitrary fallback.
	if got := p.Models["glm-5.4"]; got.ContextWindow != 100000 || !got.HasKnownContextWindow() {
		t.Fatalf("exact glm-5.4 match failed: %+v", got)
	}
	if got := p.Models["GLM-5.4"]; got.ContextWindow != 200000 || !got.HasKnownContextWindow() {
		t.Fatalf("exact GLM-5.4 match failed: %+v", got)
	}
	if got := p.Models["zhipu/glm-5.4"]; got.ContextWindow != provider.DefaultModelContextWindow || got.HasKnownContextWindow() {
		t.Fatalf("ambiguous canonical family must not match arbitrarily: %+v", got)
	}
}
