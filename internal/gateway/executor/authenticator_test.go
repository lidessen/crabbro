package executor

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/gateway/provider"
	"github.com/lidessen/crabbro/internal/gateway/router"
	"github.com/lidessen/crabbro/internal/secret"
)

type fakePluginAuthModule struct {
	provider.SpecModule
	rpc  provider.AuthRPC
	kind provider.AuthKind
}

func (m fakePluginAuthModule) PluginAuthenticatorFor(target provider.TargetContext) (*provider.PluginAuthenticator, bool) {
	return &provider.PluginAuthenticator{
		RPC: m.rpc,
		Request: provider.AuthRequest{
			PluginID:      "plug-auth",
			Instance:      "local",
			ProviderID:    m.Spec().ID,
			Kind:          m.kind,
			CredentialRef: target.CredentialRef,
		},
	}, true
}

type fakeAuthRPC struct {
	store      *secret.Store
	nextSecret string
	retry      bool
	failNext   bool
	prepareN   int
	refreshN   int
}

func (f *fakeAuthRPC) CallProviderAuth(_ context.Context, method string, req provider.AuthRequest) (provider.AuthResult, error) {
	if f.failNext {
		return provider.AuthResult{}, errors.New("auth rpc failed")
	}
	switch method {
	case "provider.auth.prepare":
		f.prepareN++
		return provider.AuthResult{CredentialRef: req.CredentialRef}, nil
	case "provider.auth.refresh":
		f.refreshN++
		if f.nextSecret != "" {
			if err := f.store.Set(req.CredentialRef, f.nextSecret); err != nil {
				return provider.AuthResult{}, err
			}
		}
		return provider.AuthResult{CredentialRef: req.CredentialRef, Retry: f.retry}, nil
	default:
		return provider.AuthResult{}, errors.New("unexpected method")
	}
}

func TestPluginAuthenticatorPrepareRefreshAndScrub(t *testing.T) {
	store := secret.New(t.TempDir())
	if err := store.Set("plug_key", "initial-plugin-secret"); err != nil {
		t.Fatal(err)
	}
	reg := provider.NewEmptyRegistry()
	rpc := &fakeAuthRPC{store: store, nextSecret: "rotated-plugin-secret", retry: true}
	if err := reg.RegisterPluginModule("plug-auth", fakePluginAuthModule{
		SpecModule: provider.SpecModule{ProviderSpec: provider.ProviderSpec{
			ID:                "partner-auth",
			DisplayName:       "Partner Auth",
			PluginAuthMethods: []provider.AuthMethodSpec{{Kind: "plugin-token"}},
		}},
		rpc:  rpc,
		kind: "plugin-token",
	}); err != nil {
		t.Fatal(err)
	}

	e := New(nil, store, nil, nil)
	e.Providers = reg
	c := router.Candidate{
		Plan:          &config.Plan{ID: "p1", Provider: "partner-auth", Credential: "plug_key"},
		CredentialRef: "plug_key",
		Endpoint:      &config.EndpointSpec{BaseURL: "https://example.com"},
		EndpointProto: config.ProtocolOpenAIChat,
	}
	a := e.authenticator(c)
	if !a.DecisionAllowed() {
		t.Fatal("pluginAuthenticator should allow decisions")
	}
	if err := a.Load(context.Background()); err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if rpc.prepareN != 1 {
		t.Fatalf("prepareN = %d, want 1", rpc.prepareN)
	}

	req := httptest.NewRequest(http.MethodPost, "https://example.com/v1/chat/completions", strings.NewReader(`{"model":"m"}`))
	if _, err := a.Prepare(req, []byte(`{"model":"m"}`)); err != nil {
		t.Fatalf("Prepare failed: %v", err)
	}
	if got := req.Header.Get("Authorization"); got != "Bearer initial-plugin-secret" {
		t.Fatalf("initial Authorization = %q", got)
	}

	// Simulate 401 -> Refresh -> retry once.
	retry, err := a.HandleUnauthorized(context.Background(), req, []byte(`{"model":"m"}`))
	if err != nil || !retry {
		t.Fatalf("HandleUnauthorized = (%v, %v), want (true, nil)", retry, err)
	}
	if got := req.Header.Get("Authorization"); got != "Bearer rotated-plugin-secret" {
		t.Fatalf("refreshed Authorization = %q", got)
	}
	if vals := a.ScrubValues(); len(vals) != 2 || vals[0] != "initial-plugin-secret" || vals[1] != "rotated-plugin-secret" {
		t.Fatalf("ScrubValues = %v, want both old and new secrets", vals)
	}

	// Second 401 in the same attempt must not loop.
	if retry, err := a.HandleUnauthorized(context.Background(), req, []byte(`{"model":"m"}`)); retry || err != nil {
		t.Fatalf("second HandleUnauthorized = (%v, %v), want (false, nil)", retry, err)
	}
	if rpc.refreshN != 1 {
		t.Fatalf("refreshN = %d, want 1", rpc.refreshN)
	}

	// Refresh failure fails closed.
	rpc.failNext = true
	aFail := e.authenticator(c)
	if err := aFail.Load(context.Background()); err == nil {
		t.Fatal("expected Load failure when auth RPC fails")
	}
}

func TestAuthenticators(t *testing.T) {
	store := secret.New(t.TempDir())
	if err := store.Set("key", "test-secret-value"); err != nil {
		t.Fatal(err)
	}
	e := New(nil, store, nil, nil)
	{
		c := router.Candidate{Plan: &config.Plan{Credential: "key"}, CredentialRef: "key", Endpoint: &config.EndpointSpec{}, EndpointProto: config.ProtocolOpenAIChat}
		a := e.authenticator(c)
		if err := a.Load(context.Background()); err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "https://example.com/v1/chat/completions", nil)
		if _, err := a.Prepare(req, nil); err != nil || req.Header.Get("Authorization") != "Bearer test-secret-value" {
			t.Fatalf("auth injection failed: %v", err)
		}
		if retry, err := a.HandleUnauthorized(context.Background(), req, nil); retry || err != nil {
			t.Fatal("key unexpectedly retried")
		}
	}
	c := router.Candidate{Plan: &config.Plan{SIWC: &config.SIWCSpec{SessionRef: "session"}}, Endpoint: &config.EndpointSpec{BaseURL: "https://example.com"}, EndpointProto: config.ProtocolOpenAIResponses}
	a := e.authenticator(c)
	if a.DecisionAllowed() || a.Load(context.Background()) == nil {
		t.Fatal("SIWC must reject untrusted endpoints and decisions")
	}
}
