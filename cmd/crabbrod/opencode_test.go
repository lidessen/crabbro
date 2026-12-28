package main

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lidessen/crabbro/internal/api"
	"github.com/lidessen/crabbro/internal/gateway/provider"
	"github.com/lidessen/crabbro/internal/opencodeprovider"
	"github.com/lidessen/crabbro/internal/secret"
	wire "github.com/lidessen/crabbro/pkg/api"
)

func TestOpenCodeServiceAdapterProvisionAndErrorMapping(t *testing.T) {
	root := t.TempDir()
	secrets := secret.New(filepath.Join(root, "secrets"))
	gwRoot := filepath.Join(root, "gateway")
	reg := provider.NewRegistry()
	mgr, err := opencodeprovider.NewManager(filepath.Join(root, "opencode-providers"), secrets)
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Close()

	reloads := 0
	adapter := newOpenCodeServiceAdapter(mgr, secrets, gwRoot, reg, func() { reloads++ })

	// Install without trust returns ErrOpenCodeTrustRequired.
	if _, err := adapter.Install(context.Background(), wire.OpenCodeInstallRequest{
		Source: "/tmp/nope",
		Trust:  false,
	}); !errors.Is(err, api.ErrOpenCodeTrustRequired) {
		t.Fatalf("Install(trust=false) err = %v, want ErrOpenCodeTrustRequired", err)
	}

	// Cancel unknown session returns ErrOpenCodeSessionNotFound.
	if err := adapter.CancelLogin(context.Background(), "nonexistent-session"); !errors.Is(err, api.ErrOpenCodeSessionNotFound) {
		t.Fatalf("CancelLogin(unknown) err = %v, want ErrOpenCodeSessionNotFound", err)
	}

	// Conflict maps to HTTP 409 SafePublicError.
	mappedConflict := mapOpenCodeError(opencodeprovider.ErrConflict)
	var safe api.SafePublicError
	if !errors.As(mappedConflict, &safe) || safe.PublicStatus() != http.StatusConflict {
		t.Fatalf("ErrConflict mapped to %v, want 409 SafePublicError", mappedConflict)
	}

	// Register a test provider module so Draft 2020-12 + provider validation accepts gemini-app.
	if err := reg.ReplacePluginModules("opencode:test", []provider.Module{
		provider.SpecModule{ProviderSpec: provider.ProviderSpec{
			ID:               "gemini-app",
			DisplayName:      "Gemini App",
			DefaultBaseURL:   "https://gemini-app.local/v1",
			DefaultEndpoints: []string{"openai-chat"},
			DefaultModels:     []string{"gemini-neon", "gemini-shared"},
			PluginAuthMethods: []provider.AuthMethodSpec{{Kind: provider.OAuthSIWC}},
			Endpoints:         map[string]provider.EndpointDefault{"openai-chat": {BaseURL: "https://gemini-app.local/v1"}},
		}},
	}); err != nil {
		t.Fatal(err)
	}

	// provisionPlan writes a schema-valid plan YAML atomically and preserves existing fields.
	credRef := opencodeprovider.SecretRefForPlan("gemini-app", "plan-ultra")
	if err := adapter.provisionPlan("gemini-app", "plan-ultra", credRef, []string{"gemini-neon", "gemini-shared"}); err != nil {
		t.Fatalf("provisionPlan: %v", err)
	}
	planPath := filepath.Join(gwRoot, "plans", "plan-ultra.yaml")
	raw, err := os.ReadFile(planPath)
	if err != nil {
		t.Fatalf("read provisioned plan: %v", err)
	}
	content := string(raw)
	for _, want := range []string{"version: 1", "id: plan-ultra", "provider: gemini-app", "credential: " + credRef, "gemini-neon"} {
		if !strings.Contains(content, want) {
			t.Fatalf("plan YAML missing %q:\n%s", want, content)
		}
	}

	// Store a credential and verify Logout removes it and triggers gateway reload.
	if err := secrets.Set(credRef, `{"type":"oauth","access":"tok-secret","refresh":"ref-secret"}`); err != nil {
		t.Fatal(err)
	}
	if err := adapter.Logout(context.Background(), "gemini-app", "plan-ultra"); err != nil {
		t.Fatalf("Logout: %v", err)
	}
	if secrets.Has(credRef) {
		t.Fatal("Logout left credential in secret.Store")
	}
	if reloads != 1 {
		t.Fatalf("reloads = %d, want 1", reloads)
	}
}

func TestOpenCodeServiceAdapterLogoutRejectsForeignPlanSecrets(t *testing.T) {
	root := t.TempDir()
	secrets := secret.New(filepath.Join(root, "secrets"))
	gwRoot := filepath.Join(root, "gateway")
	plansDir := filepath.Join(gwRoot, "plans")
	if err := os.MkdirAll(plansDir, 0o700); err != nil {
		t.Fatal(err)
	}
	reg := provider.NewRegistry()
	mgr, err := opencodeprovider.NewManager(filepath.Join(root, "opencode-providers"), secrets)
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Close()

	reloads := 0
	adapter := newOpenCodeServiceAdapter(mgr, secrets, gwRoot, reg, func() { reloads++ })

	apiKeyRef := "openai-api-key"
	if err := secrets.Set(apiKeyRef, "sk-must-not-be-deleted"); err != nil {
		t.Fatal(err)
	}
	otherOpencodeRef := opencodeprovider.SecretRefForPlan("other-provider", "plan-mismatch")
	if err := secrets.Set(otherOpencodeRef, `{"type":"oauth","access":"tok","refresh":"ref"}`); err != nil {
		t.Fatal(err)
	}

	writePlan := func(id, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(plansDir, id+".yaml"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// 1. Plan with empty provider must be refused.
	writePlan("plan-empty-prov", "version: 1\nid: plan-empty-prov\ncredential: "+apiKeyRef+"\nmodels:\n  - m1\n")
	if err := adapter.Logout(context.Background(), "gemini-app", "plan-empty-prov"); err == nil {
		t.Fatal("expected Logout to refuse plan with empty provider")
	}

	// 2. Plan belonging to a different provider must be refused.
	writePlan("plan-mismatch", "version: 1\nid: plan-mismatch\nprovider: other-provider\ncredential: "+otherOpencodeRef+"\nmodels:\n  - m1\n")
	if err := adapter.Logout(context.Background(), "gemini-app", "plan-mismatch"); err == nil {
		t.Fatal("expected Logout to refuse plan belonging to a different provider")
	}

	// 3. Plan matching providerID but referencing a non-opencode secret must be refused.
	writePlan("plan-foreign-ref", "version: 1\nid: plan-foreign-ref\nprovider: gemini-app\ncredential: "+apiKeyRef+"\nmodels:\n  - m1\n")
	if err := adapter.Logout(context.Background(), "gemini-app", "plan-foreign-ref"); !errors.Is(err, api.ErrOpenCodeInvalidInput) {
		t.Fatalf("Logout(non-opencode ref) err = %v, want ErrOpenCodeInvalidInput", err)
	}

	if !secrets.Has(apiKeyRef) {
		t.Fatal("Logout deleted unrelated API key secret")
	}
	if !secrets.Has(otherOpencodeRef) {
		t.Fatal("Logout deleted another provider's opencode secret")
	}
	if reloads != 0 {
		t.Fatalf("reloads = %d, want 0", reloads)
	}
}

func TestOpenCodeServiceAdapterEligibleModelsRejectsForeignPlanWithoutModelFilter(t *testing.T) {
	root := t.TempDir()
	secrets := secret.New(filepath.Join(root, "secrets"))
	gwRoot := filepath.Join(root, "gateway")
	plansDir := filepath.Join(gwRoot, "plans")
	if err := os.MkdirAll(plansDir, 0o700); err != nil {
		t.Fatal(err)
	}
	providersDir := filepath.Join(root, "opencode-providers")
	if err := os.MkdirAll(providersDir, 0o700); err != nil {
		t.Fatal(err)
	}
	trusted := `{"packages":[{"id":"pkg-gemini","path":"` + providersDir + `","entry":"index.mjs","trusted":true,"enabled":true,"providerId":"gemini-app","models":[{"id":"gemini-neon"}]}]}`
	if err := os.WriteFile(filepath.Join(providersDir, "trusted.json"), []byte(trusted), 0o600); err != nil {
		t.Fatal(err)
	}
	reg := provider.NewRegistry()
	mgr, err := opencodeprovider.NewManager(providersDir, secrets)
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Close()
	adapter := newOpenCodeServiceAdapter(mgr, secrets, gwRoot, reg, nil)

	writePlan := func(id, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(plansDir, id+".yaml"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writePlan("plan-empty-prov", "version: 1\nid: plan-empty-prov\ncredential: opencode-x\nmodels:\n  - m1\n")
	writePlan("plan-mismatch", "version: 1\nid: plan-mismatch\nprovider: other-provider\ncredential: opencode-x\nmodels:\n  - m1\n")

	for _, planID := range []string{"plan-empty-prov", "plan-mismatch"} {
		_, err := adapter.EligibleModels(context.Background(), "gemini-app", planID, false)
		if !errors.Is(err, opencodeprovider.ErrConflict) {
			t.Fatalf("EligibleModels(%s) err = %v, want ErrConflict", planID, err)
		}
		var safe api.SafePublicError
		if !errors.As(err, &safe) || safe.PublicStatus() != http.StatusConflict {
			t.Fatalf("EligibleModels(%s) err = %v, want 409 SafePublicError", planID, err)
		}
	}

	res, err := adapter.EligibleModels(context.Background(), "gemini-app", "", false)
	if err != nil {
		t.Fatalf("EligibleModels(no plan) err = %v", err)
	}
	if len(res.Models) != 1 || res.Models[0] != "gemini-neon" {
		t.Fatalf("EligibleModels(no plan) models = %v, want [gemini-neon]", res.Models)
	}
}
