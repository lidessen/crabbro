package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/gateway/provider"
	"github.com/lidessen/crabbro/internal/secret"
	"github.com/lidessen/crabbro/internal/shared"
	"github.com/lidessen/crabbro/internal/siwc"
)

type authTransport func(*http.Request) (*http.Response, error)

func (f authTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type memoryAuthListener struct {
	conns  chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func (l *memoryAuthListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}
func (l *memoryAuthListener) Close() error { l.once.Do(func() { close(l.closed) }); return nil }
func (l *memoryAuthListener) Addr() net.Addr {
	return &net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 32123}
}
func (l *memoryAuthListener) dial(context.Context, string, string) (net.Conn, error) {
	client, server := net.Pipe()
	select {
	case l.conns <- server:
		return client, nil
	case <-l.closed:
		client.Close()
		server.Close()
		return nil, net.ErrClosed
	}
}

func TestGatewayAuthProviders(t *testing.T) {
	for _, args := range [][]string{nil, {"--pretty"}} {
		var out bytes.Buffer
		if err := gatewayAuthProviders(args, &out); err != nil {
			t.Fatal(err)
		}
		var entries []struct {
			ID               string   `json:"id"`
			DisplayName      string   `json:"displayName"`
			AuthMethods      []string `json:"authMethods"`
			DefaultBaseURL   string   `json:"defaultBaseUrl"`
			DefaultEndpoints []string `json:"defaultEndpoints"`
		}
		if err := json.Unmarshal(out.Bytes(), &entries); err != nil {
			t.Fatal(err)
		}
		if len(entries) != len(provider.List()) {
			t.Fatal("missing providers")
		}
		if entries[0].ID != "openai" || entries[0].DisplayName != "OpenAI" || !slices.Equal(entries[0].AuthMethods, []string{"api-key", "oauth"}) || entries[0].DefaultBaseURL == "" || len(entries[0].DefaultEndpoints) != 2 {
			t.Fatal("incorrect provider details")
		}
	}
}

func TestGatewayAuthAPIKeyProvision(t *testing.T) {
	isolateGatewayAuthProvision(t)
	if err := gatewayAuthProvision(context.Background(), &clientConfig{}, "openai", "openai", provider.OAuthSIWC, false, nil, io.Discard, fakeGatewayOAuthLogin); err != nil {
		t.Fatal(err)
	}
	const key = "private-api-key-value"
	oldIn, oldOut, oldErr := os.Stdin, os.Stdout, os.Stderr
	inR, inW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		os.Stdin, os.Stdout, os.Stderr = oldIn, oldOut, oldErr
		inR.Close()
		outR.Close()
		errR.Close()
	})
	if _, err := inW.WriteString(key + "\n"); err != nil {
		t.Fatal(err)
	}
	inW.Close()
	os.Stdin, os.Stdout, os.Stderr = inR, outW, errW
	err = cmdGateway(&clientConfig{}, []string{"auth", "login", "openai", "--method", "api-key", "--plan", "my-plan", "--stdin"})
	outW.Close()
	errW.Close()
	os.Stdin, os.Stdout, os.Stderr = oldIn, oldOut, oldErr
	stdout, _ := io.ReadAll(outR)
	stderr, _ := io.ReadAll(errR)
	if err != nil {
		t.Fatalf("login failed: %v", err)
	}
	if strings.Contains(string(stdout), key) || strings.Contains(string(stderr), key) {
		t.Fatal("output leaked API key")
	}
	path := filepath.Join(expandPath("~/.crabbro"), "gateway", "plans", "my-plan.yaml")
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	p, diags := config.ValidatePlanBytes("my-plan.yaml", "my-plan", body)
	if len(diags) != 0 || p.Provider != "openai" || p.SIWC != nil || p.Credential != "my-plan_api_key" {
		t.Fatal("invalid provisioned plan")
	}
	secretPath := filepath.Join(gatewayAuthStore().Secrets.Dir, "my-plan_api_key")
	fi, err := os.Stat(secretPath)
	if err != nil || fi.Mode().Perm() != 0600 {
		t.Fatal("secret permissions incorrect")
	}
	stored, err := gatewayAuthStore().Secrets.Get("my-plan_api_key")
	if err != nil || stored != key {
		t.Fatal("key not saved")
	}
	if strings.Contains(string(body), key) {
		t.Fatal("plan leaked API key")
	}
	assertGatewayAuthPlan(t, "openai", provider.OAuthSIWC)
}

func TestGatewayAuthProvisionPreservesOtherPlans(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	var out bytes.Buffer
	login := func(siwc.Store, gatewaySIWCStatusEntry) error { t.Fatal("unexpected login"); return nil }
	if err := gatewayAuthProvision(context.Background(), &clientConfig{}, "anthropic", "shared", provider.APIKey, true, strings.NewReader("first"), &out, login); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(expandPath("~/.crabbro"), "gateway", "plans", "shared.yaml")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := gatewayAuthProvision(context.Background(), &clientConfig{}, "openai", "shared", provider.APIKey, true, strings.NewReader("second"), &out, login); err == nil {
		t.Fatal("accepted unrelated plan")
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("changed unrelated plan")
	}
	key, err := gatewayAuthStore().Secrets.Get("shared_api_key")
	if err != nil || key != "first" {
		t.Fatal("changed unrelated secret")
	}
}

func TestGatewayAuthProvisionPreservesExistingSecret(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	store := gatewayAuthStore()
	for _, test := range []struct {
		method provider.AuthKind
		ref    string
	}{
		{method: provider.APIKey, ref: "openai_api_key"},
		{method: provider.OAuthSIWC, ref: "openai_siwc_session"},
	} {
		t.Run(string(test.method), func(t *testing.T) {
			if err := store.Secrets.Set(test.ref, "existing-value"); err != nil {
				t.Fatal(err)
			}
			err := gatewayAuthProvision(context.Background(), &clientConfig{}, "openai", "openai", test.method, test.method == provider.APIKey, strings.NewReader("replacement"), io.Discard, func(siwc.Store, gatewaySIWCStatusEntry) error {
				t.Fatal("unexpected OAuth login")
				return nil
			})
			if err == nil || err.Error() != "generated secret reference already exists; choose a different --plan" {
				t.Fatalf("expected a secret reference conflict, got %v", err)
			}
			got, err := store.Secrets.Get(test.ref)
			if err != nil || got != "existing-value" {
				t.Fatal("overwrote existing secret")
			}
		})
	}
}

func TestGatewayAuthLoginRoundTrip(t *testing.T) {
	// Each attempt uses the same home and plan ID, including the final retry.
	t.Setenv("HOME", t.TempDir())
	store := gatewayAuthStore()
	for _, test := range []struct {
		name         string
		badNonce     bool
		cancelLogin  bool
		planConflict bool
		wantErr      string
	}{
		{name: "failed exchange", badNonce: true, wantErr: "gateway authentication exchange or verification failed"},
		{name: "canceled login", cancelLogin: true, wantErr: "gateway authentication canceled or timed out"},
		{name: "failed plan creation", planConflict: true, wantErr: "gateway plan already exists or could not be created"},
		{name: "same plan retry"},
	} {
		t.Run(test.name, func(t *testing.T) {
			pub, priv, err := ed25519.GenerateKey(rand.Reader)
			if err != nil {
				t.Fatal(err)
			}
			const issuer = "http://127.0.0.1:12345"
			const access, refresh, code = "private-access-value", "private-refresh-value", "private-code-value"
			var nonce, challenge, redirect, idToken string
			encode := base64.RawURLEncoding.EncodeToString
			client := siwc.Client{Issuer: issuer, HTTPClient: &http.Client{Transport: authTransport(func(r *http.Request) (*http.Response, error) {
				w := httptest.NewRecorder()
				switch r.URL.Path {
				case "/.well-known/openid-configuration":
					json.NewEncoder(w).Encode(siwc.Discovery{Issuer: issuer, AuthorizationEndpoint: issuer + "/authorize", TokenEndpoint: issuer + "/token", JWKSURI: issuer + "/jwks"})
				case "/jwks":
					json.NewEncoder(w).Encode(map[string]any{"keys": []any{map[string]string{"kty": "OKP", "crv": "Ed25519", "kid": "test", "alg": "EdDSA", "x": encode(pub)}}})
				case "/token":
					if err := r.ParseForm(); err != nil {
						t.Error(err)
					}
					sum := sha256.Sum256([]byte(r.Form.Get("code_verifier")))
					if encode(sum[:]) != challenge || r.Form.Get("code") != code || r.Form.Get("client_id") != "issued-client" || r.Form.Get("redirect_uri") != redirect {
						t.Error("invalid exchange parameters")
					}
					if test.badNonce {
						nonce = "incorrect"
					}
					header, _ := json.Marshal(map[string]string{"alg": "EdDSA", "kid": "test"})
					claims, _ := json.Marshal(map[string]any{"iss": issuer, "sub": "test-subject", "aud": "issued-client", "nonce": nonce, "exp": time.Now().Add(time.Hour).Unix()})
					message := encode(header) + "." + encode(claims)
					idToken = message + "." + encode(ed25519.Sign(priv, []byte(message)))
					json.NewEncoder(w).Encode(map[string]any{"access_token": access, "refresh_token": refresh, "id_token": idToken, "token_type": "Bearer", "scope": siwc.DirectScope, "expires_in": 3600})
				default:
					t.Errorf("unexpected request path: %s", r.URL.Path)
				}
				return w.Result(), nil
			})}}
			listener := &memoryAuthListener{conns: make(chan net.Conn), closed: make(chan struct{})}
			var output bytes.Buffer
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			planPath := filepath.Join(expandPath("~/.crabbro"), "gateway", "plans", "account.yaml")
			err = gatewayAuthProvision(ctx, &clientConfig{}, "openai", "account", provider.OAuthSIWC, false, nil, &output, func(pending siwc.Store, refs gatewaySIWCStatusEntry) error {
				if test.planConflict {
					// Obstruct publication after the existence check and before the final plan link.
					if err := os.MkdirAll(planPath, 0700); err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() {
						if err := os.Remove(planPath); err != nil {
							t.Error(err)
						}
					})
				}
				return gatewayAuthLogin(ctx, client, pending, refs, &output, false, true, func(ctx context.Context, raw string) error {
					if test.cancelLogin {
						cancel()
						return nil
					}
					u, err := url.Parse(raw)
					if err != nil {
						return err
					}
					q := u.Query()
					nonce, challenge, redirect = q.Get("nonce"), q.Get("code_challenge"), q.Get("redirect_uri")
					if q.Get("client_id") != siwc.DynamicClientID || q.Get("code_challenge_method") != "S256" || q.Get("state") == "" || nonce == "" || q.Get("ext_agent_host_id") == "" {
						t.Error("invalid authorization parameters")
					}
					callback, _ := url.Parse(redirect)
					callback.RawQuery = url.Values{"state": {q.Get("state")}, "code": {code}, "client_id": {"issued-client"}}.Encode()
					hc := &http.Client{Transport: &http.Transport{DialContext: listener.dial}}
					bad := *callback
					bad.RawQuery = url.Values{"state": {"incorrect"}, "code": {code}, "client_id": {"issued-client"}}.Encode()
					badResp, err := hc.Get(bad.String())
					if err != nil {
						return err
					}
					io.Copy(io.Discard, badResp.Body)
					badResp.Body.Close()
					if badResp.StatusCode != http.StatusBadRequest {
						t.Error("accepted invalid callback state")
					}
					resp, err := hc.Get(callback.String())
					if err != nil {
						return err
					}
					io.Copy(io.Discard, resp.Body)
					resp.Body.Close()
					if resp.StatusCode != http.StatusOK {
						t.Errorf("callback status %d", resp.StatusCode)
					}
					return nil
				}, func(string, string) (net.Listener, error) { return listener, nil })
			})
			if test.wantErr == "" && err != nil {
				t.Fatalf("login failed: %v", err)
			}
			if test.wantErr != "" && (err == nil || err.Error() != test.wantErr) {
				t.Fatalf("expected %q, got %v", test.wantErr, err)
			}
			if test.cancelLogin && !errors.Is(err, context.Canceled) {
				t.Fatalf("canceled login must preserve context.Canceled, got %v", err)
			}
			if err != nil && strings.Contains(err.Error(), code) {
				t.Fatal("error leaked code")
			}
			for _, sensitive := range []string{access, refresh, code, idToken} {
				if sensitive != "" && strings.Contains(output.String(), sensitive) {
					t.Error("output leaked credential")
				}
			}
			if strings.Contains(output.String(), gatewayAuthSessionSaved) != (test.wantErr == "") {
				t.Fatal("login reported an incorrect session status")
			}
			if test.wantErr == "" {
				got, loadErr := store.Load("account_siwc_session")
				if loadErr != nil || got.AccessToken != access || got.RefreshToken != refresh || got.IDToken != idToken {
					t.Fatal("session not saved")
				}
				fi, err := os.Stat(filepath.Join(store.Secrets.Dir, "account_siwc_session"))
				if err != nil || fi.Mode().Perm() != 0600 {
					t.Fatal("session permissions incorrect")
				}
				p, exists, err := readGatewayAuthPlan("account")
				if err != nil || !exists || p.Provider != "openai" || p.SIWC == nil || p.SIWC.HostIDRef != "account_siwc_host" {
					t.Fatal("valid SIWC plan not created")
				}
				if !store.Secrets.Has(p.SIWC.HostIDRef) {
					t.Fatal("host ID not saved")
				}
				return
			}
			entries, err := os.ReadDir(store.Secrets.Dir)
			if err != nil || len(entries) != 0 {
				t.Fatal("failed login left credentials or staging files behind")
			}
			fi, err := os.Lstat(planPath)
			if test.planConflict {
				if err != nil || !fi.IsDir() {
					t.Fatal("plan conflict was overwritten")
				}
			} else if !os.IsNotExist(err) {
				t.Fatal("plan created for invalid token")
			}
		})
	}
}

func TestGatewayAuthLogoutPreservesHost(t *testing.T) {
	store := siwc.Store{Secrets: secret.New(t.TempDir())}
	refs := gatewaySIWCStatusEntry{SessionRef: "session", HostIDRef: "host"}
	host, err := store.HostID("host")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Save("session", siwc.Tokens{AccessToken: "private"}); err != nil {
		t.Fatal(err)
	}
	if err := gatewayAuthLogout(store, refs); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Load("session"); !os.IsNotExist(err) {
		t.Fatal("session still exists")
	}
	if next, err := store.HostID("host"); err != nil || next != host {
		t.Fatal("host ID changed")
	}
	if err := gatewayAuthLogout(store, gatewaySIWCStatusEntry{SessionRef: "host", HostIDRef: "host"}); err == nil {
		t.Fatal("accepted identical refs")
	}
}

func TestGatewayAuthUsage(t *testing.T) {
	for _, args := range [][]string{{"auth"}, {"auth", "status", "extra"}, {"auth", "login"}, {"auth", "login", "one", "two"}, {"auth", "login", "openai", "--plan="}, {"auth", "logout"}, {"auth", "logout", "one", "two"}, {"siwc-status"}, {"auth", "unknown"}} {
		if err := cmdGateway(&clientConfig{}, args); err == nil {
			t.Errorf("accepted %v", args)
		}
	}
	for _, args := range [][]string{{"auth", "--help"}, {"auth", "login", "--help"}, {"auth", "status", "--help"}, {"auth", "logout", "--help"}} {
		if err := cmdGateway(&clientConfig{}, args); err != nil {
			t.Fatal(err)
		}
	}
}

func TestGatewayAuthCommands(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	previous := gatewayAuthRequest
	t.Cleanup(func() { gatewayAuthRequest = previous })
	gatewayAuthRequest = func(_ *clientConfig, method, path string, _ io.Reader) (*http.Response, error) {
		if method != http.MethodGet || path != "/v1/gateway/plans" {
			t.Error("unexpected plan request")
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"plans":[{"id":"account","healthy":true,"siwc":{"sessionRef":"session","hostIdRef":"host","accessToken":"private-token"}},{"id":"api","siwc":null}]}`))}, nil
	}
	for _, pretty := range [][]string{{"auth", "status"}, {"auth", "status", "--pretty"}} {
		if err := cmdGateway(&clientConfig{}, pretty); err != nil {
			t.Fatal(err)
		}
	}
	store := gatewayAuthStore()
	if _, err := store.HostID("host"); err != nil {
		t.Fatal(err)
	}
	if err := store.Save("session", siwc.Tokens{AccessToken: "private"}); err != nil {
		t.Fatal(err)
	}
	if err := cmdGateway(&clientConfig{}, []string{"auth", "logout", "account"}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Load("session"); !os.IsNotExist(err) {
		t.Fatal("session still exists")
	}
	if !store.Secrets.Has("host") {
		t.Fatal("host ID removed")
	}
	for _, id := range []string{"api", "unknown"} {
		if err := cmdGateway(&clientConfig{}, []string{"auth", "logout", id}); err == nil {
			t.Errorf("accepted plan %s", id)
		}
	}
}

func TestGatewayAuthLoginNoBrowser(t *testing.T) {
	const issuer = "http://127.0.0.1:12345"
	client := siwc.Client{Issuer: issuer, HTTPClient: &http.Client{Transport: authTransport(func(r *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		json.NewEncoder(w).Encode(siwc.Discovery{Issuer: issuer, AuthorizationEndpoint: issuer + "/authorize", TokenEndpoint: issuer + "/token", JWKSURI: issuer + "/jwks"})
		return w.Result(), nil
	})}}
	listener := &memoryAuthListener{conns: make(chan net.Conn), closed: make(chan struct{})}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var out bytes.Buffer
	err := gatewayAuthLogin(ctx, client, siwc.Store{Secrets: secret.New(t.TempDir())}, gatewaySIWCStatusEntry{SessionRef: "session", HostIDRef: "host"}, &out, false, false, func(context.Context, string) error {
		t.Error("browser launched with --no-browser")
		return nil
	}, func(string, string) (net.Listener, error) { return listener, nil })
	if err == nil || !strings.Contains(out.String(), issuer+"/authorize?") ||
		strings.Count(out.String(), "Waiting for browser authorization...") != 2 || strings.Contains(out.String(), "\x1b") {
		t.Fatalf("expected URL and canceled login, got %q", out.String())
	}
}

func TestGatewayAuthMethodSelection(t *testing.T) {
	for _, tc := range []struct {
		name, providerID, input, wantPlan, wantError string
		method, wantMethod                           provider.AuthKind
		terminal, stdin, selectionOnly               bool
	}{
		{name: "interactive OAuth by name", providerID: "openai", input: "oauth\n", terminal: true, wantPlan: "openai-oauth", wantMethod: provider.OAuthSIWC},
		{name: "interactive OAuth by number", providerID: "openai", input: "1\n", terminal: true, selectionOnly: true, wantMethod: provider.OAuthSIWC},
		{name: "invalid explicit method", providerID: "openai", method: "bogus", selectionOnly: true, wantError: `invalid --method "bogus"; valid options are oauth, api-key`},
		{name: "interactive API key", providerID: "openai", input: "2\n", terminal: true, selectionOnly: true, wantMethod: provider.APIKey},
		{name: "invalid choice", providerID: "openai", input: "3\n", terminal: true, wantError: "invalid authentication method choice"},
		{name: "noninteractive ambiguity", providerID: "openai", wantError: "choose an authentication method with --method: oauth, api-key"},
		{name: "stdin selects API key", providerID: "openai", stdin: true, input: "test-value", wantPlan: "openai", wantMethod: provider.APIKey},
		{name: "single method stdin", providerID: "anthropic", stdin: true, input: "test-value", wantPlan: "anthropic", wantMethod: provider.APIKey},
		{name: "explicit OAuth noninteractive", providerID: "openai", method: provider.OAuthSIWC, wantPlan: "openai-oauth", wantMethod: provider.OAuthSIWC},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolateGatewayAuthProvision(t)
			gatewayAuthIsTerminal = func(io.Reader) bool { return tc.terminal }
			var out bytes.Buffer
			input := strings.NewReader(tc.input)
			var err error
			if tc.selectionOnly {
				spec, _ := provider.Lookup(tc.providerID)
				var selected provider.AuthKind
				selected, err = selectGatewayAuthMethod(spec, tc.method, tc.stdin, input, &out, nil)
				if tc.wantError == "" && (err != nil || selected != tc.wantMethod) {
					t.Fatalf("expected %s, got %s (%v)", tc.wantMethod, selected, err)
				}
			} else {
				err = gatewayAuthProvision(context.Background(), &clientConfig{}, tc.providerID, "", tc.method, tc.stdin, input, &out, fakeGatewayOAuthLogin)
			}
			if tc.terminal && (!strings.Contains(out.String(), "OAuth (Sign in with ChatGPT)") || !strings.Contains(out.String(), "API Key (api-key)") || strings.Contains(out.String(), "key-pool")) {
				t.Fatal("expected a prompt offering only OAuth and API key")
			}
			if tc.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantError) {
					t.Fatalf("expected %q, got %v", tc.wantError, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !tc.selectionOnly {
				assertGatewayAuthPlan(t, tc.wantPlan, tc.wantMethod)
			}
		})
	}
}

func TestGatewayAuthInteractiveProviderSelection(t *testing.T) {
	for _, tc := range []struct {
		name, input, wantError string
		method                 provider.AuthKind
	}{
		{name: "provider ID then method", input: "openai\noauth\n"},
		{name: "number with OAuth filter", input: "1\n", method: provider.OAuthSIWC},
		{name: "unknown provider ID", input: "unknown-provider\n", wantError: "invalid provider choice"},
		{name: "out of range number", input: "0\n", wantError: "invalid provider choice"},
		{name: "provider excluded by OAuth filter", input: "anthropic\n", method: provider.OAuthSIWC, wantError: "invalid provider choice"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolateGatewayAuthProvision(t)
			gatewayAuthIsTerminal = func(io.Reader) bool { return true }
			var out bytes.Buffer
			err := gatewayAuthProvision(context.Background(), &clientConfig{}, "", "", tc.method, false, strings.NewReader(tc.input), &out, fakeGatewayOAuthLogin)
			if !strings.Contains(out.String(), "OpenAI (openai) [api-key, oauth]") ||
				!strings.Contains(out.String(), "Choice [number or provider ID]:") {
				t.Fatalf("missing provider prompt: %q", out.String())
			}
			if tc.method == provider.OAuthSIWC && (!strings.Contains(out.String(), "1. OpenAI") ||
				strings.Contains(out.String(), "(anthropic)") || strings.Contains(out.String(), "Select an authentication method:")) {
				t.Fatalf("unexpected OAuth prompt: %q", out.String())
			}
			if tc.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantError) {
					t.Fatalf("expected %q, got %v", tc.wantError, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			assertGatewayAuthPlan(t, "openai-oauth", provider.OAuthSIWC)
		})
	}
}

func TestGatewayAuthInteractiveMethodSelectionWithExistingBasePlan(t *testing.T) {
	isolateGatewayAuthProvision(t)
	gatewayAuthIsTerminal = func(io.Reader) bool { return true }
	if err := gatewayAuthProvision(context.Background(), &clientConfig{}, "openai", "", provider.APIKey, true, strings.NewReader("existing-key"), io.Discard, fakeGatewayOAuthLogin); err != nil {
		t.Fatal(err)
	}
	assertGatewayAuthPlan(t, "openai", provider.APIKey)

	var out bytes.Buffer
	err := gatewayAuthProvision(context.Background(), &clientConfig{}, "", "", "", false, strings.NewReader("openai\noauth\n"), &out, fakeGatewayOAuthLogin)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Select an authentication method:") {
		t.Fatalf("expected auth method prompt even when base plan exists, got %q", out.String())
	}
	assertGatewayAuthPlan(t, "openai", provider.APIKey)
	assertGatewayAuthPlan(t, "openai-oauth", provider.OAuthSIWC)
}

func TestGatewayAuthLoginRequiresTargetWithoutInteractiveInput(t *testing.T) {
	isolateGatewayAuthProvision(t)
	if err := gatewayAuth(&clientConfig{}, []string{"login"}); err == nil || err.Error() != gatewayAuthLoginFullUsage {
		t.Fatalf("expected login usage, got %v", err)
	}
	gatewayAuthIsTerminal = func(io.Reader) bool { return true }
	for _, args := range [][]string{{"login", "--stdin"}, {"login", "openai", "anthropic"}} {
		if err := gatewayAuth(&clientConfig{}, args); err == nil || err.Error() != gatewayAuthLoginFullUsage {
			t.Fatalf("expected login usage for %v, got %v", args, err)
		}
	}
}

func TestGatewayAuthSameProviderPlans(t *testing.T) {
	isolateGatewayAuthProvision(t)
	login := func(target, planID string, method provider.AuthKind, key string) error {
		return gatewayAuthProvision(context.Background(), &clientConfig{}, target, planID, method, key != "", strings.NewReader(key), io.Discard, fakeGatewayOAuthLogin)
	}

	// Additive provider logins generate sequential non-conflicting plan IDs.
	for _, call := range []struct {
		target, planID string
		method         provider.AuthKind
		key            string
	}{
		{"openai", "", provider.APIKey, "openai-key-1"},
		{"openai", "", provider.APIKey, "openai-key-2"},
		{"openai", "", provider.OAuthSIWC, ""},
		{"openai", "", provider.OAuthSIWC, ""},
		{"google", "", provider.APIKey, "google-key-1"},
		{"google", "", provider.APIKey, "google-key-2"},
		{"google", "", provider.APIKey, "google-key-3"},
		{"openai", "independent", provider.OAuthSIWC, ""},
	} {
		if err := login(call.target, call.planID, call.method, call.key); err != nil {
			t.Fatalf("login %s --plan %s --method %s: %v", call.target, call.planID, call.method, err)
		}
	}

	assertGatewayAuthPlan(t, "openai", provider.APIKey)
	assertGatewayAuthPlan(t, "openai-2", provider.APIKey)
	assertGatewayAuthPlan(t, "openai-oauth", provider.OAuthSIWC)
	assertGatewayAuthPlan(t, "openai-oauth-2", provider.OAuthSIWC)
	assertGatewayAuthPlan(t, "google", provider.APIKey)
	assertGatewayAuthPlan(t, "google-2", provider.APIKey)
	assertGatewayAuthPlan(t, "google-3", provider.APIKey)
	assertGatewayAuthPlan(t, "independent", provider.OAuthSIWC)

	if got, err := gatewayAuthStore().Secrets.Get("openai_api_key"); err != nil || got != "openai-key-1" {
		t.Fatalf("expected original openai key preserved, got %q (%v)", got, err)
	}

	// Explicit plan targets or --plan refresh the matching existing plan.
	if err := login("openai", "openai", provider.APIKey, "openai-key-1-rotated"); err != nil {
		t.Fatal(err)
	}
	if err := login("openai-oauth", "", "", ""); err != nil {
		t.Fatal(err)
	}
	if err := login("independent", "", "", ""); err != nil {
		t.Fatal(err)
	}
	if got, err := gatewayAuthStore().Secrets.Get("openai_api_key"); err != nil || got != "openai-key-1-rotated" {
		t.Fatalf("expected rotated openai key, got %q (%v)", got, err)
	}

	// Explicit --plan rejects conflicting provider or authentication method.
	for _, tc := range []struct {
		target, planID string
		method         provider.AuthKind
		key            string
	}{
		{"openai", "openai", provider.OAuthSIWC, ""},
		{"openai", "independent", provider.APIKey, "conflict"},
	} {
		if err := login(tc.target, tc.planID, tc.method, tc.key); err == nil || !strings.Contains(err.Error(), "different provider or authentication") {
			t.Fatalf("expected explicit conflict for %s, got %v", tc.planID, err)
		}
	}
}

func TestGatewayAuthDerivedPlanConflict(t *testing.T) {
	isolateGatewayAuthProvision(t)
	login := func(target, planID string, method provider.AuthKind, key string) error {
		return gatewayAuthProvision(context.Background(), &clientConfig{}, target, planID, method, key != "", strings.NewReader(key), io.Discard, fakeGatewayOAuthLogin)
	}
	if err := login("openai", "openai", provider.OAuthSIWC, ""); err != nil {
		t.Fatal(err)
	}
	if err := login("anthropic", "openai-2", provider.APIKey, "original"); err != nil {
		t.Fatal(err)
	}
	// Additive login skips occupied openai and openai-2 without modifying them.
	if err := login("openai", "", provider.APIKey, "new-openai-key"); err != nil {
		t.Fatal(err)
	}
	assertGatewayAuthPlan(t, "openai-3", provider.APIKey)
	plan := assertGatewayAuthPlan(t, "openai-2", provider.APIKey)
	key, err := gatewayAuthStore().Secrets.Get(plan.Credential)
	if plan.Provider != "anthropic" || err != nil || key != "original" {
		t.Fatal("additive login changed existing plan or credential")
	}
	if err := login("openai", "openai-2", provider.APIKey, "replacement"); err == nil || !strings.Contains(err.Error(), "different provider or authentication") {
		t.Fatalf("expected explicit plan conflict, got %v", err)
	}
}

func isolateGatewayAuthProvision(t *testing.T) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	previousRequest, previousTerminal := gatewayAuthRequest, gatewayAuthIsTerminal
	previousStdinTTY, previousStderrTTY := gateStdinTTY, gateStderrTTY
	t.Cleanup(func() {
		gatewayAuthRequest, gatewayAuthIsTerminal = previousRequest, previousTerminal
		gateStdinTTY, gateStderrTTY = previousStdinTTY, previousStderrTTY
	})
	gatewayAuthRequest = func(*clientConfig, string, string, io.Reader) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"plans":[]}`))}, nil
	}
	gatewayAuthIsTerminal = func(io.Reader) bool { return false }
	gateStdinTTY = func() bool { return true }
	gateStderrTTY = func() bool { return true }
}

func fakeGatewayOAuthLogin(store siwc.Store, refs gatewaySIWCStatusEntry) error {
	if _, err := store.HostID(refs.HostIDRef); err != nil {
		return err
	}
	return store.Save(refs.SessionRef, siwc.Tokens{AccessToken: "test-token"})
}

func assertGatewayAuthPlan(t *testing.T, id string, method provider.AuthKind) *config.Plan {
	t.Helper()
	plan, found, err := readGatewayAuthPlan(id)
	if err != nil || !found || gatewayPlanLoginMethod(plan) != method {
		t.Fatalf("expected plan %s with %s, found %t, error %v", id, method, found, err)
	}
	return plan
}

func TestGatewayAuthRemoteLegacyPlan(t *testing.T) {
	isolateGatewayAuthProvision(t)
	gatewayAuthRequest = func(*clientConfig, string, string, io.Reader) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"plans":[{"id":"openai","siwc":null},{"id":"account","siwc":{"sessionRef":"custom_session","hostIdRef":"custom_host"}}]}`))}, nil
	}
	ctx := context.Background()
	cfg := &clientConfig{}
	if err := gatewayAuthProvision(ctx, cfg, "account", "", "", false, nil, io.Discard, fakeGatewayOAuthLogin); err != nil {
		t.Fatal(err)
	}
	if !gatewayAuthStore().Secrets.Has("custom_session") {
		t.Fatal("legacy login did not use the daemon plan's session reference")
	}
	if err := gatewayAuthProvision(ctx, cfg, "openai", "", provider.OAuthSIWC, false, nil, io.Discard, fakeGatewayOAuthLogin); err != nil {
		t.Fatal(err)
	}
	assertGatewayAuthPlan(t, "openai-oauth", provider.OAuthSIWC)
	if _, found, err := readGatewayAuthPlan("openai"); found || err != nil {
		t.Fatalf("unexpected local plan with daemon plan ID, found %t, error %v", found, err)
	}
}

func TestGatewayAuthPublicMethod(t *testing.T) {
	for _, tc := range []struct {
		target, method, wantError string
	}{
		{"openai", "oauth", "--stdin requires api-key authentication"},
		{"anthropic", "oauth", "no matching login method is supported by provider"},
		{"openai", "bogus", `invalid --method "bogus"; valid options are oauth, api-key`},
		{"openai", "oauth-siwc", `invalid --method "oauth-siwc"; valid options are oauth, api-key`},
	} {
		t.Run(tc.target+"/"+tc.method, func(t *testing.T) {
			isolateGatewayAuthProvision(t)
			err := cmdGateway(&clientConfig{}, []string{"auth", "login", tc.target, "--method", tc.method, "--stdin"})
			if err == nil || err.Error() != tc.wantError {
				t.Fatalf("expected %q, got %v", tc.wantError, err)
			}
		})
	}
}

func TestGatewayAuthDefaultOAuthPlanConflict(t *testing.T) {
	isolateGatewayAuthProvision(t)
	ctx := context.Background()
	cfg := &clientConfig{}
	oauthRan := false
	login := func(store siwc.Store, refs gatewaySIWCStatusEntry) error {
		oauthRan = true
		return fakeGatewayOAuthLogin(store, refs)
	}
	const id = "openai-oauth"
	if err := gatewayAuthProvision(ctx, cfg, "openai", id, provider.APIKey, true, strings.NewReader("original"), io.Discard, login); err != nil {
		t.Fatal(err)
	}
	// Additive OAuth login skips the occupied openai-oauth plan and creates openai-oauth-2.
	if err := gatewayAuthProvision(ctx, cfg, "openai", "", provider.OAuthSIWC, false, nil, io.Discard, login); err != nil || !oauthRan {
		t.Fatalf("expected additive OAuth plan openai-oauth-2, got %v", err)
	}
	assertGatewayAuthPlan(t, "openai-oauth-2", provider.OAuthSIWC)
	// Explicit --plan openai-oauth still rejects conflicting auth method without altering the secret.
	if err := gatewayAuthProvision(ctx, cfg, "openai", id, provider.OAuthSIWC, false, nil, io.Discard, login); err == nil || !strings.Contains(err.Error(), "different provider or authentication") {
		t.Fatalf("expected explicit OAuth plan conflict, got %v", err)
	}
	plan := assertGatewayAuthPlan(t, id, provider.APIKey)
	key, err := gatewayAuthStore().Secrets.Get(plan.Credential)
	if err != nil || key != "original" {
		t.Fatal("default OAuth plan conflict changed the credential")
	}
}

func TestGatewayAuthLegacyLocalOAuthPlan(t *testing.T) {
	isolateGatewayAuthProvision(t)
	dir := filepath.Join(expandPath("~/.crabbro"), "gateway", "plans")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	const id = "openai-siwc"
	path := filepath.Join(dir, id+".yaml")
	body := []byte(`version: 1
id: openai-siwc
provider: openai
siwc: {sessionRef: legacy_session, hostIdRef: legacy_host}
endpoints:
  openai-responses: {baseUrl: https://api.openai.com/v1}
models:
  example: {}
`)
	if err := os.WriteFile(path, body, 0600); err != nil {
		t.Fatal(err)
	}
	legacy := assertGatewayAuthPlan(t, id, provider.OAuthSIWC).SIWC
	store := gatewayAuthStore()
	if err := store.Save(legacy.SessionRef, siwc.Tokens{AccessToken: "legacy-test-token"}); err != nil {
		t.Fatal(err)
	}
	hostID, err := store.HostID(legacy.HostIDRef)
	if err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	cfg := &clientConfig{}
	for _, target := range []struct{ name, plan string }{{id, ""}, {"openai", id}} {
		called := false
		err := gatewayAuthProvision(ctx, cfg, target.name, target.plan, provider.OAuthSIWC, false, nil, io.Discard, func(loginStore siwc.Store, refs gatewaySIWCStatusEntry) error {
			called = true
			if loginStore.Secrets.Dir != store.Secrets.Dir || refs.PlanID != id || refs.SessionRef != legacy.SessionRef || refs.HostIDRef != legacy.HostIDRef {
				t.Fatal("legacy login did not reuse existing credential references")
			}
			return nil
		})
		if err != nil || !called {
			t.Fatalf("legacy OAuth login did not run: %v", err)
		}
	}
	if err := gatewayAuthProvision(ctx, cfg, "openai", "", provider.OAuthSIWC, false, nil, io.Discard, fakeGatewayOAuthLogin); err != nil {
		t.Fatal(err)
	}
	assertGatewayAuthPlan(t, "openai-oauth", provider.OAuthSIWC)
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(after, body) {
		t.Fatal("legacy plan changed")
	}
	tokens, err := store.Load(legacy.SessionRef)
	if err != nil || tokens.AccessToken != "legacy-test-token" {
		t.Fatal("legacy session changed")
	}
	afterHostID, err := store.HostID(legacy.HostIDRef)
	if err != nil || afterHostID != hostID {
		t.Fatal("legacy host ID changed")
	}
}

func TestGatewayProvidersOnlineAndOfflinePluginParity(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	// 1. Offline fallback reads enabled plugin declarations from ~/.crabbro/plugins/installed.json.
	plugDir := filepath.Join(home, ".crabbro", "plugins")
	if err := os.MkdirAll(plugDir, 0o700); err != nil {
		t.Fatal(err)
	}
	installedJSON := `{
		"packages": [
			{"id": "p-enabled", "enabled": true},
			{"id": "p-disabled", "enabled": false}
		],
		"providers": {
			"p-enabled": [{
				"id": "offline-partner",
				"displayName": "Offline Partner",
				"authMethods": [{"kind": "api-key"}],
				"endpoints": {"openai-chat": {"baseUrl": "https://offline.example/v1"}},
				"models": {"off-1": {"tier": "fast", "contextWindow": 65536}}
			}],
			"p-disabled": [{
				"id": "hidden-partner",
				"displayName": "Hidden Partner",
				"authMethods": [{"kind": "api-key"}]
			}]
		}
	}`
	if err := os.WriteFile(filepath.Join(plugDir, "installed.json"), []byte(installedJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	offlineCfg := &clientConfig{UDS: filepath.Join(home, "missing.sock")}
	var offOut bytes.Buffer
	if err := gatewayProvidersCmd(offlineCfg, nil, &offOut); err != nil {
		t.Fatalf("offline gatewayProvidersCmd failed: %v", err)
	}
	var offResp shared.GatewayProviderListResponse
	if err := json.Unmarshal(offOut.Bytes(), &offResp); err != nil {
		t.Fatal(err)
	}
	var foundOffline, foundHidden bool
	for _, p := range offResp.Providers {
		if p.ID == "offline-partner" && p.Source == "plugin" && p.PluginID == "p-enabled" {
			foundOffline = true
		}
		if p.ID == "hidden-partner" {
			foundHidden = true
		}
	}
	if !foundOffline || foundHidden {
		t.Fatalf("unexpected offline providers: foundOffline=%v foundHidden=%v", foundOffline, foundHidden)
	}

	// Offline `gateway auth login` provisions a plan for the plugin provider cleanly.
	if err := gatewayAuthProvision(context.Background(), offlineCfg, "offline-partner", "offline-plan", provider.APIKey, true, strings.NewReader("sk-offline-key\n"), io.Discard, fakeGatewayOAuthLogin); err != nil {
		t.Fatalf("offline plugin auth provision failed: %v", err)
	}
	planBytes, err := os.ReadFile(filepath.Join(home, ".crabbro", "gateway", "plans", "offline-plan.yaml"))
	if err != nil || !strings.Contains(string(planBytes), "provider: offline-partner") {
		t.Fatalf("unexpected provisioned plan: err=%v body=%s", err, planBytes)
	}

	// 2. Online mode queries GET /v1/gateway/providers.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/gateway/providers" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(shared.GatewayProviderListResponse{
			Providers: []shared.GatewayProviderStatus{
				{
					ID:               "live-partner",
					DisplayName:      "Live Partner",
					Source:           "plugin",
					PluginID:         "p-live",
					AuthMethods:      []string{"plugin-token"},
					DefaultBaseURL:   "https://live.example/v1",
					DefaultEndpoints: []string{"openai-chat"},
					HasAttemptHook:   true,
					HasQuotaProbe:    true,
				},
			},
		})
	}))
	defer srv.Close()

	liveCfg := &clientConfig{TCP: strings.TrimPrefix(srv.URL, "http://")}
	var liveAuthOut bytes.Buffer
	if err := gatewayAuthProvidersFor(liveCfg, []string{"--pretty"}, &liveAuthOut); err != nil {
		t.Fatalf("live gatewayAuthProvidersFor failed: %v", err)
	}
	if !strings.Contains(liveAuthOut.String(), `"live-partner"`) || !strings.Contains(liveAuthOut.String(), `"plugin-token"`) {
		t.Fatalf("unexpected live auth providers output: %s", liveAuthOut.String())
	}

	var livePrettyOut bytes.Buffer
	if err := gatewayProvidersCmd(liveCfg, []string{"--pretty"}, &livePrettyOut); err != nil {
		t.Fatalf("live gatewayProvidersCmd --pretty failed: %v", err)
	}
	if !strings.Contains(livePrettyOut.String(), "live-partner") || !strings.Contains(livePrettyOut.String(), "plugin(p-live)") {
		t.Fatalf("unexpected live pretty providers output: %s", livePrettyOut.String())
	}
}

func TestGatewayAuthProvisionAllUpdatedBuiltins(t *testing.T) {
	isolateGatewayAuthProvision(t)
	providers := []string{"commandcode", "deepseek", "google", "kimi-code-cn", "minimax-cn", "openai", "opencode-go", "typesafe", "vercel", "xiaomi", "zcode", "zenmux"}
	for _, pid := range providers {
		planID := "prov-" + pid
		if err := gatewayAuthProvision(context.Background(), &clientConfig{}, pid, planID, provider.APIKey, true, strings.NewReader("sk-test-value\n"), io.Discard, fakeGatewayOAuthLogin); err != nil {
			t.Fatalf("provision %s failed: %v", pid, err)
		}
		plan, found, err := readGatewayAuthPlan(planID)
		if err != nil || !found {
			t.Fatalf("read provisioned plan %s failed: found=%v err=%v", planID, found, err)
		}
		if _, ok := plan.Models["replace-with-model-id"]; !ok || len(plan.Models) != 1 {
			t.Fatalf("%s provisioned plan should use placeholder model when provider has no hardcoded models: %+v", pid, plan.Models)
		}
		if pid == "openai" {
			if plan.Endpoints[config.ProtocolOpenAIChat] == nil || plan.Endpoints[config.ProtocolOpenAIResponses] == nil {
				t.Fatalf("openai api-key provision missing default endpoints: %+v", plan.Endpoints)
			}
		}
		if pid == "vercel" || pid == "opencode-go" || pid == "zenmux" {
			if plan.Endpoints[config.ProtocolAnthropic] == nil || plan.Endpoints[config.ProtocolAnthropic].Headers["User-Agent"] == "" {
				t.Fatalf("%s provisioned plan missing inherited User-Agent header: %+v", pid, plan.Endpoints)
			}
		}
		if pid == "commandcode" {
			if plan.Endpoints[config.ProtocolAnthropic] == nil || plan.Endpoints[config.ProtocolAnthropic].BaseURL != "https://api.commandcode.ai" ||
				plan.Endpoints[config.ProtocolAnthropic].Headers["User-Agent"] != "crabbro-gateway/1.0" {
				t.Fatalf("commandcode default endpoint compat broken: %+v", plan.Endpoints[config.ProtocolAnthropic])
			}
		}
	}
}
