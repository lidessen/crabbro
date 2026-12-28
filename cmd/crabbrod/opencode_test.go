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
