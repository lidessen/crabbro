package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lidessen/crabbro/internal/siwc"
	"github.com/lidessen/crabbro/pkg/api"
)

type openCodeMockRequest struct {
	Method string
	Path   string
	Query  url.Values
	Body   []byte
}

type openCodeMockDaemon struct {
	mu       sync.Mutex
	server   *httptest.Server
	requests []openCodeMockRequest

	providers          []api.OpenCodeProviderJSON
	providersStatus    int
	accounts           []api.OpenCodeAccountStatusJSON
	accountsStatus     int
	installResp        api.OpenCodeProviderJSON
	modelsResp         api.OpenCodeModelsResponse
	completeResp       api.OpenCodeAuthCompleteResponse
	completeStatus     int
	completeRawBody    string
	completeWaitCancel bool
	logoutStatus       int
	gatewayPlansJSON   string
}

func newOpenCodeMockDaemon(t *testing.T) *openCodeMockDaemon {
	t.Helper()
	m := &openCodeMockDaemon{
		providers: []api.OpenCodeProviderJSON{{
			ID:             "oc-gemini",
			PackageName:    "opencode-gemini-app",
			Version:        "1.0.0",
			Source:         "opencode-v1",
			Trusted:        true,
			Enabled:        true,
			ProviderID:     "gemini",
			DisplayName:    "Gemini App",
			BaseURL:        "https://example.invalid/v1",
			Models:         []api.OpenCodeModelSummaryJSON{{ID: "gemini-2.5-pro", Name: "Gemini 2.5 Pro", ContextWindow: 1000000, MaxOutputTokens: 65536, Reasoning: true, ToolCall: true}},
			AuthMethods:    []api.OpenCodeAuthMethodJSON{{Index: 0, Type: "auto", Label: "Browser"}, {Index: 1, Type: "code", Label: "Paste code"}},
			HasUsage:       true,
			HasModelFilter: true,
			InstalledAt:    "2026-01-01T00:00:00Z",
			TrustedAt:      "2026-01-01T00:00:00Z",
		}},
		completeResp: api.OpenCodeAuthCompleteResponse{
			ProviderID:      "gemini",
			PlanID:          "gemini-plan",
			CredentialRef:   "gemini_plan_cred",
			AccountID:       "acct-1",
			ExpiresAt:       "2026-12-31T00:00:00Z",
			EligibleModels:  []string{"gemini-2.5-pro", "gemini-2.5-flash"},
			PlanProvisioned: true,
		},
		gatewayPlansJSON: `{"plans":[]}`,
	}
	m.server = httptest.NewServer(http.HandlerFunc(m.handle))
	t.Cleanup(m.server.Close)
	return m
}

func (m *openCodeMockDaemon) update(fn func(*openCodeMockDaemon)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	fn(m)
}

func (m *openCodeMockDaemon) config() *clientConfig {
	return &clientConfig{TCP: strings.TrimPrefix(m.server.URL, "http://")}
}

func (m *openCodeMockDaemon) snapshotRequests() []openCodeMockRequest {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]openCodeMockRequest(nil), m.requests...)
}

func (m *openCodeMockDaemon) requestsMatching(method, path string) []openCodeMockRequest {
	var out []openCodeMockRequest
	for _, req := range m.snapshotRequests() {
		if req.Method == method && req.Path == path {
			out = append(out, req)
		}
	}
	return out
}

func (m *openCodeMockDaemon) handle(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	m.mu.Lock()
	m.requests = append(m.requests, openCodeMockRequest{
		Method: r.Method, Path: r.URL.Path, Query: r.URL.Query(), Body: body,
	})
	providers := append([]api.OpenCodeProviderJSON(nil), m.providers...)
	providersStatus := m.providersStatus
	accounts := append([]api.OpenCodeAccountStatusJSON(nil), m.accounts...)
	accountsStatus := m.accountsStatus
	installResp := m.installResp
	modelsResp := m.modelsResp
	completeResp := m.completeResp
	completeStatus := m.completeStatus
	completeRawBody := m.completeRawBody
	completeWaitCancel := m.completeWaitCancel
	logoutStatus := m.logoutStatus
	gatewayPlansJSON := m.gatewayPlansJSON
	m.mu.Unlock()

	writeJSON := func(status int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
	writeRaw := func(status int, raw string) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, raw)
	}
	findProvider := func(id string) *api.OpenCodeProviderJSON {
		for i := range providers {
			if providers[i].ID == id {
				return &providers[i]
			}
		}
		return nil
	}
	providerIDOf := func(p *api.OpenCodeProviderJSON, id string) string {
		if p != nil && p.ProviderID != "" {
			return p.ProviderID
		}
		return id
	}

	switch {
	case r.URL.Path == "/v1/gateway/plans":
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		writeRaw(http.StatusOK, gatewayPlansJSON)
	case r.URL.Path == "/v1/opencode-providers":
		switch r.Method {
		case http.MethodGet:
			if providersStatus != 0 {
				writeJSON(providersStatus, map[string]any{"error": map[string]any{"code": "INTERNAL_ERROR", "message": "opencode provider discovery failed"}})
				return
			}
			writeJSON(http.StatusOK, api.OpenCodeProviderListResponse{Providers: providers})
		case http.MethodPost:
			if installResp.ID != "" {
				writeJSON(http.StatusOK, installResp)
				return
			}
			var req api.OpenCodeInstallRequest
			if err := json.Unmarshal(body, &req); err != nil {
				writeJSON(http.StatusBadRequest, map[string]any{"error": map[string]any{"code": "BAD_REQUEST", "message": "invalid install"}})
				return
			}
			enabled := req.Enable == nil || *req.Enable
			writeJSON(http.StatusOK, api.OpenCodeProviderJSON{
				ID: "oc-installed", PackageName: req.Source, Source: "opencode-v1",
				Trusted: req.Trust, Enabled: enabled, ProviderID: "installed", DisplayName: "Installed",
			})
		default:
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		}
	case r.URL.Path == "/v1/opencode-providers/accounts":
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if accountsStatus != 0 {
			writeJSON(accountsStatus, map[string]any{"error": map[string]any{"code": "INTERNAL_ERROR", "message": "accounts unavailable"}})
			return
		}
		writeJSON(http.StatusOK, api.OpenCodeAccountListResponse{Accounts: accounts})
	case strings.HasPrefix(r.URL.Path, "/v1/opencode-providers/"):
		rest := strings.TrimPrefix(r.URL.Path, "/v1/opencode-providers/")
		parts := strings.Split(rest, "/")
		id := parts[0]
		found := findProvider(id)
		switch len(parts) {
		case 1:
			switch r.Method {
			case http.MethodGet:
				if found == nil {
					writeJSON(http.StatusNotFound, map[string]any{"error": map[string]any{"code": "NOT_FOUND", "message": "opencode provider not found"}})
					return
				}
				writeJSON(http.StatusOK, found)
			case http.MethodDelete:
				writeJSON(http.StatusOK, map[string]any{"removed": id})
			default:
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			}
		case 2:
			switch parts[1] {
			case "enable", "disable":
				if r.Method != http.MethodPost {
					http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
					return
				}
				writeJSON(http.StatusOK, map[string]any{"id": id, "enabled": parts[1] == "enable"})
			case "models":
				if r.Method != http.MethodGet {
					http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
					return
				}
				resp := modelsResp
				if resp.ProviderID == "" {
					resp.ProviderID = providerIDOf(found, id)
				}
				if resp.Models == nil {
					if found != nil && len(found.Models) > 0 {
						for _, model := range found.Models {
							resp.Models = append(resp.Models, model.ID)
						}
					} else {
						resp.Models = []string{"gemini-2.5-pro"}
					}
				}
				writeJSON(http.StatusOK, resp)
			default:
				http.NotFound(w, r)
			}
		case 3:
			if parts[1] != "auth" || r.Method != http.MethodPost {
				http.NotFound(w, r)
				return
			}
			switch parts[2] {
			case "start":
				var req api.OpenCodeAuthStartRequest
				_ = json.Unmarshal(body, &req)
				method := "auto"
				if found != nil {
					for _, am := range found.AuthMethods {
						if am.Index == req.MethodIndex {
							if strings.EqualFold(am.Type, "code") {
								method = "code"
							} else {
								method = "auto"
							}
							break
						}
					}
				}
				plan := req.PlanID
				if plan == "" {
					plan = "gemini-plan"
				}
				providerID := providerIDOf(found, id)
				writeJSON(http.StatusOK, api.OpenCodeAuthStartResponse{
					SessionID:    "sess-1",
					ProviderID:   providerID,
					PlanID:       plan,
					URL:          "https://auth.example.invalid/authorize?provider=" + providerID,
					Instructions: "Sign in and authorize Crabbro.",
					Method:       method,
				})
			case "complete":
				if completeWaitCancel {
					<-r.Context().Done()
					return
				}
				if completeStatus != 0 {
					writeJSON(completeStatus, map[string]any{"error": map[string]any{"code": "BAD_REQUEST", "message": "authorization pending"}})
					return
				}
				if completeRawBody != "" {
					writeRaw(http.StatusOK, completeRawBody)
					return
				}
				var req api.OpenCodeAuthCompleteRequest
				_ = json.Unmarshal(body, &req)
				resp := completeResp
				if resp.PlanID == "" {
					resp.PlanID = req.PlanID
				}
				writeJSON(http.StatusOK, resp)
			case "cancel":
				writeJSON(http.StatusOK, map[string]any{"cancelled": true})
			case "logout":
				if logoutStatus != 0 {
					writeJSON(logoutStatus, map[string]any{"error": map[string]any{"code": "INTERNAL_ERROR", "message": "logout failed"}})
					return
				}
				writeJSON(http.StatusOK, map[string]any{"loggedOut": true})
			default:
				http.NotFound(w, r)
			}
		default:
			http.NotFound(w, r)
		}
	default:
		http.NotFound(w, r)
	}
}

func captureOpenCodeStdout(t *testing.T, fn func() error) (string, error) {
	t.Helper()
	oldOut, oldErr := os.Stdout, os.Stderr
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	os.Stderr = w
	defer func() {
		os.Stdout = oldOut
		os.Stderr = oldErr
	}()
	runErr := fn()
	_ = w.Close()
	data, readErr := io.ReadAll(r)
	_ = r.Close()
	if readErr != nil {
		t.Fatal(readErr)
	}
	return string(data), runErr
}

func withOpenCodeStdin(t *testing.T, input string) {
	t.Helper()
	old := os.Stdin
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(w, input); err != nil {
		t.Fatal(err)
	}
	_ = w.Close()
	os.Stdin = r
	t.Cleanup(func() {
		os.Stdin = old
		_ = r.Close()
	})
}

func isolateOpenCodeGatewayAuth(t *testing.T) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	previousTerminal := gatewayAuthIsTerminal
	previousBrowser := gatewayAuthOpenBrowser
	gatewayAuthIsTerminal = func(io.Reader) bool { return false }
	t.Cleanup(func() {
		gatewayAuthIsTerminal = previousTerminal
		gatewayAuthOpenBrowser = previousBrowser
	})
}

func TestOpenCodeInstallRequiresTrustAndFlexibleFlags(t *testing.T) {
	m := newOpenCodeMockDaemon(t)
	cfg := m.config()

	var out bytes.Buffer
	err := cmdOpenCodeTo(cfg, []string{"install", "opencode-gemini-app"}, &out)
	if err == nil || !strings.Contains(err.Error(), "--trust") || !strings.Contains(strings.ToLower(err.Error()), "trust") {
		t.Fatalf("expected clear trust error, got %v", err)
	}
	if got := len(m.requestsMatching(http.MethodPost, "/v1/opencode-providers")); got != 0 {
		t.Fatalf("untrusted install made %d requests", got)
	}

	for _, args := range [][]string{
		{"install", "opencode-gemini-app", "--trust"},
		{"install", "--trust", "opencode-gemini-app"},
	} {
		out.Reset()
		if err := cmdOpenCodeTo(cfg, args, &out); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		var provider api.OpenCodeProviderJSON
		if err := json.Unmarshal(out.Bytes(), &provider); err != nil || provider.ID != "oc-installed" || !provider.Trusted || !provider.Enabled {
			t.Fatalf("%v output = %s (%v)", args, out.String(), err)
		}
	}
	posts := m.requestsMatching(http.MethodPost, "/v1/opencode-providers")
	if len(posts) != 2 {
		t.Fatalf("expected 2 install posts, got %d", len(posts))
	}
	for _, req := range posts {
		var body api.OpenCodeInstallRequest
		if err := json.Unmarshal(req.Body, &body); err != nil {
			t.Fatal(err)
		}
		if body.Source != "opencode-gemini-app" || !body.Trust || body.Enable == nil || !*body.Enable {
			t.Fatalf("install body = %+v", body)
		}
	}

	out.Reset()
	if err := cmdOpenCodeTo(cfg, []string{"install", "--trust", "opencode-gemini-app", "--enable=false", "--pretty"}, &out); err != nil {
		t.Fatal(err)
	}
	posts = m.requestsMatching(http.MethodPost, "/v1/opencode-providers")
	var body api.OpenCodeInstallRequest
	if err := json.Unmarshal(posts[len(posts)-1].Body, &body); err != nil || body.Enable == nil || *body.Enable {
		t.Fatalf("enable=false body = %+v err=%v", body, err)
	}
	if !strings.Contains(out.String(), "id=oc-installed") || !strings.Contains(out.String(), "trusted=true") {
		t.Fatalf("pretty install output = %q", out.String())
	}

	for _, args := range [][]string{{"install"}, {"install", "--trust"}, {"install", "--trust", "one", "two"}} {
		if err := cmdOpenCodeTo(cfg, args, &bytes.Buffer{}); err == nil {
			t.Errorf("accepted install args %v", args)
		}
	}
}

func TestOpenCodeCLIListInspectEnableUninstallModelsAccounts(t *testing.T) {
	m := newOpenCodeMockDaemon(t)
	m.update(func(d *openCodeMockDaemon) {
		d.accounts = []api.OpenCodeAccountStatusJSON{{
			PlanID: "gemini-plan", ProviderID: "gemini", CredentialRef: "gemini_plan_cred",
			SignedIn: true, AccountID: "acct-1", ExpiresAt: "2026-12-31T00:00:00Z",
			EligibleModels: []string{"gemini-2.5-pro", "gemini-2.5-flash"},
		}}
	})
	cfg := m.config()

	var out bytes.Buffer
	if err := cmdOpenCodeTo(cfg, []string{"list"}, &out); err != nil {
		t.Fatal(err)
	}
	var list api.OpenCodeProviderListResponse
	if err := json.Unmarshal(out.Bytes(), &list); err != nil || len(list.Providers) != 1 || list.Providers[0].ID != "oc-gemini" {
		t.Fatalf("list = %s err=%v", out.String(), err)
	}
	out.Reset()
	if err := cmdOpenCodeTo(cfg, []string{"list", "--pretty"}, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "id=oc-gemini") || !strings.Contains(out.String(), "trusted=true") || !strings.Contains(out.String(), "models=1") {
		t.Fatalf("pretty list = %q", out.String())
	}

	out.Reset()
	if err := cmdOpenCodeTo(cfg, []string{"inspect", "oc-gemini"}, &out); err != nil {
		t.Fatal(err)
	}
	var provider api.OpenCodeProviderJSON
	if err := json.Unmarshal(out.Bytes(), &provider); err != nil || provider.ID != "oc-gemini" || provider.ProviderID != "gemini" {
		t.Fatalf("inspect = %s err=%v", out.String(), err)
	}
	out.Reset()
	if err := cmdOpenCodeTo(cfg, []string{"inspect", "--pretty", "oc-gemini"}, &out); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"auth[0] type=auto", "auth[1] type=code", "model gemini-2.5-pro", "hasUsage=true"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("pretty inspect missing %q: %s", want, out.String())
		}
	}

	out.Reset()
	if err := cmdOpenCodeTo(cfg, []string{"enable", "oc-gemini"}, &out); err != nil {
		t.Fatal(err)
	}
	if len(m.requestsMatching(http.MethodPost, "/v1/opencode-providers/oc-gemini/enable")) != 1 {
		t.Fatal("enable request missing")
	}
	out.Reset()
	if err := cmdOpenCodeTo(cfg, []string{"disable", "oc-gemini", "--pretty"}, &out); err != nil {
		t.Fatal(err)
	}
	if len(m.requestsMatching(http.MethodPost, "/v1/opencode-providers/oc-gemini/disable")) != 1 || !strings.Contains(out.String(), "enabled=false") {
		t.Fatalf("disable output = %q", out.String())
	}
	out.Reset()
	if err := cmdOpenCodeTo(cfg, []string{"uninstall", "oc-gemini", "--yes"}, &out); err != nil {
		t.Fatal(err)
	}
	if len(m.requestsMatching(http.MethodDelete, "/v1/opencode-providers/oc-gemini")) != 1 {
		t.Fatal("uninstall request missing")
	}

	out.Reset()
	if err := cmdOpenCodeTo(cfg, []string{"models", "oc-gemini", "--plan", "gemini-plan", "--refresh"}, &out); err != nil {
		t.Fatal(err)
	}
	modelsReqs := m.requestsMatching(http.MethodGet, "/v1/opencode-providers/oc-gemini/models")
	if len(modelsReqs) != 1 || modelsReqs[0].Query.Get("plan") != "gemini-plan" || modelsReqs[0].Query.Get("refresh") != "true" {
		t.Fatalf("models request = %+v", modelsReqs)
	}
	var models api.OpenCodeModelsResponse
	if err := json.Unmarshal(out.Bytes(), &models); err != nil || len(models.Models) != 1 || models.Models[0] != "gemini-2.5-pro" {
		t.Fatalf("models output = %s err=%v", out.String(), err)
	}
	out.Reset()
	if err := cmdOpenCodeTo(cfg, []string{"models", "--plan", "p", "oc-gemini", "--pretty"}, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "providerId=gemini") || !strings.Contains(out.String(), "gemini-2.5-pro") {
		t.Fatalf("pretty models = %q", out.String())
	}

	out.Reset()
	if err := cmdOpenCodeTo(cfg, []string{"accounts"}, &out); err != nil {
		t.Fatal(err)
	}
	var accounts api.OpenCodeAccountListResponse
	if err := json.Unmarshal(out.Bytes(), &accounts); err != nil || len(accounts.Accounts) != 1 || accounts.Accounts[0].PlanID != "gemini-plan" {
		t.Fatalf("accounts = %s err=%v", out.String(), err)
	}
	if strings.Contains(out.String(), "accessToken") || strings.Contains(out.String(), "refreshToken") {
		t.Fatalf("accounts leaked tokens: %s", out.String())
	}
	out.Reset()
	if err := cmdOpenCodeTo(cfg, []string{"accounts", "--pretty"}, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "planId=gemini-plan") || !strings.Contains(out.String(), "signedIn=true") || !strings.Contains(out.String(), "accountId=acct-1") {
		t.Fatalf("pretty accounts = %q", out.String())
	}

	for _, args := range [][]string{{"unknown"}, {"inspect"}, {"enable"}, {"models"}, {"accounts", "extra"}, {"list", "extra"}} {
		if err := cmdOpenCodeTo(cfg, args, &bytes.Buffer{}); err == nil {
			t.Errorf("accepted %v", args)
		}
	}
}

func TestGatewayAuthLoginOpenCodeAutoFlow(t *testing.T) {
	isolateOpenCodeGatewayAuth(t)
	m := newOpenCodeMockDaemon(t)
	m.update(func(d *openCodeMockDaemon) {
		d.completeRawBody = `{"providerId":"gemini","planId":"gemini-plan","credentialRef":"gemini_plan_cred","accountId":"acct-1","expiresAt":"2026-12-31T00:00:00Z","eligibleModels":["gemini-2.5-pro"],"planProvisioned":true,"accessToken":"private-access-token","refreshToken":"private-refresh-token"}`
	})
	var opened []string
	gatewayAuthOpenBrowser = func(_ context.Context, rawURL string) error {
		opened = append(opened, rawURL)
		return nil
	}

	out, err := captureOpenCodeStdout(t, func() error {
		return cmdGateway(m.config(), []string{"auth", "login", "--yes", "oc-gemini", "--plan", "gemini-plan"})
	})
	if err != nil {
		t.Fatalf("login failed: %v\noutput: %s", err, out)
	}
	for _, want := range []string{
		"https://auth.example.invalid/authorize?provider=gemini",
		"Sign in and authorize Crabbro.",
		"Plan: gemini-plan",
		"Provider: gemini",
		"Account: acct-1",
		"Eligible models: gemini-2.5-pro",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("output missing %q:\n%s", want, out)
		}
	}
	for _, secret := range []string{"private-access-token", "private-refresh-token", "gemini_plan_cred"} {
		if strings.Contains(out, secret) {
			t.Fatalf("output leaked %q:\n%s", secret, out)
		}
	}
	if len(opened) != 1 || opened[0] != "https://auth.example.invalid/authorize?provider=gemini" {
		t.Fatalf("browser opens = %v", opened)
	}
	startReqs := m.requestsMatching(http.MethodPost, "/v1/opencode-providers/oc-gemini/auth/start")
	if len(startReqs) != 1 {
		t.Fatalf("start requests = %d", len(startReqs))
	}
	var startReq api.OpenCodeAuthStartRequest
	if err := json.Unmarshal(startReqs[0].Body, &startReq); err != nil || startReq.PlanID != "gemini-plan" || startReq.MethodIndex != 0 {
		t.Fatalf("start request = %+v err=%v", startReq, err)
	}
	completeReqs := m.requestsMatching(http.MethodPost, "/v1/opencode-providers/oc-gemini/auth/complete")
	if len(completeReqs) != 1 {
		t.Fatalf("complete requests = %d", len(completeReqs))
	}
	var completeReq api.OpenCodeAuthCompleteRequest
	if err := json.Unmarshal(completeReqs[0].Body, &completeReq); err != nil || completeReq.SessionID != "sess-1" || completeReq.PlanID != "gemini-plan" || completeReq.Input != "" {
		t.Fatalf("complete request = %+v err=%v", completeReq, err)
	}
	if len(m.requestsMatching(http.MethodPost, "/v1/opencode-providers/oc-gemini/auth/cancel")) != 0 {
		t.Fatal("cancel called after successful login")
	}
}

func TestGatewayAuthLoginOpenCodeNoBrowserCodeFlow(t *testing.T) {
	isolateOpenCodeGatewayAuth(t)
	m := newOpenCodeMockDaemon(t)
	gatewayAuthOpenBrowser = func(context.Context, string) error {
		t.Error("browser opened with --no-browser")
		return nil
	}
	const paste = "https://callback.example/authorize?code=private-code-value"
	withOpenCodeStdin(t, paste+"\n")

	out, err := captureOpenCodeStdout(t, func() error {
		return cmdGateway(m.config(), []string{"auth", "login", "--yes", "oc-gemini", "--no-browser", "--plan", "gemini-plan"})
	})
	if err != nil {
		t.Fatalf("login failed: %v\noutput: %s", err, out)
	}
	for _, want := range []string{
		"https://auth.example.invalid/authorize?provider=gemini",
		"Paste the redirect URL or authorization code:",
		"Plan: gemini-plan",
		"Eligible models: gemini-2.5-pro, gemini-2.5-flash",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("output missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "private-code-value") {
		t.Fatalf("output echoed pasted code:\n%s", out)
	}
	startReqs := m.requestsMatching(http.MethodPost, "/v1/opencode-providers/oc-gemini/auth/start")
	var startReq api.OpenCodeAuthStartRequest
	if err := json.Unmarshal(startReqs[len(startReqs)-1].Body, &startReq); err != nil || startReq.MethodIndex != 1 {
		t.Fatalf("no-browser should select method index 1, got %+v err=%v", startReq, err)
	}
	completeReqs := m.requestsMatching(http.MethodPost, "/v1/opencode-providers/oc-gemini/auth/complete")
	var completeReq api.OpenCodeAuthCompleteRequest
	if err := json.Unmarshal(completeReqs[len(completeReqs)-1].Body, &completeReq); err != nil || completeReq.Input != paste || completeReq.SessionID != "sess-1" {
		t.Fatalf("complete request = %+v err=%v", completeReq, err)
	}
}

func TestGatewayAuthLoginOpenCodeCancelsOnCompleteError(t *testing.T) {
	isolateOpenCodeGatewayAuth(t)
	m := newOpenCodeMockDaemon(t)
	m.update(func(d *openCodeMockDaemon) { d.completeStatus = http.StatusBadRequest })
	gatewayAuthOpenBrowser = func(context.Context, string) error { return nil }

	out, err := captureOpenCodeStdout(t, func() error {
		return cmdGateway(m.config(), []string{"auth", "login", "--yes", "oc-gemini"})
	})
	if err == nil || !strings.Contains(err.Error(), "authorization pending") {
		t.Fatalf("expected completion error, got %v (output %q)", err, out)
	}
	cancelReqs := m.requestsMatching(http.MethodPost, "/v1/opencode-providers/oc-gemini/auth/cancel")
	if len(cancelReqs) != 1 {
		t.Fatalf("cancel requests = %d", len(cancelReqs))
	}
	var cancelReq api.OpenCodeAuthCancelRequest
	if err := json.Unmarshal(cancelReqs[0].Body, &cancelReq); err != nil || cancelReq.SessionID != "sess-1" {
		t.Fatalf("cancel request = %+v err=%v", cancelReq, err)
	}
}

func TestGatewayAuthLoginOpenCodeCancelsOnContextCancel(t *testing.T) {
	isolateOpenCodeGatewayAuth(t)
	m := newOpenCodeMockDaemon(t)
	m.update(func(d *openCodeMockDaemon) { d.completeWaitCancel = true })
	gatewayAuthOpenBrowser = func(context.Context, string) error { return nil }

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	var out bytes.Buffer
	handled, err := gatewayAuthOpenCodeLogin(ctx, m.config(), "oc-gemini", "gemini-plan", "", false, false, strings.NewReader(""), &out, true)
	if !handled || err == nil || !strings.Contains(err.Error(), "canceled or timed out") {
		t.Fatalf("handled=%t err=%v output=%q", handled, err, out.String())
	}
	cancelReqs := m.requestsMatching(http.MethodPost, "/v1/opencode-providers/oc-gemini/auth/cancel")
	if len(cancelReqs) != 1 {
		t.Fatalf("cancel requests = %d", len(cancelReqs))
	}
}

func TestGatewayAuthLoginOpenCodeValidation(t *testing.T) {
	isolateOpenCodeGatewayAuth(t)
	m := newOpenCodeMockDaemon(t)
	m.update(func(d *openCodeMockDaemon) {
		d.providers = append(d.providers, api.OpenCodeProviderJSON{
			ID: "oc-untrusted", PackageName: "untrusted-pkg", ProviderID: "untrusted", DisplayName: "Untrusted",
			Trusted: false, Enabled: true,
			AuthMethods: []api.OpenCodeAuthMethodJSON{{Index: 0, Type: "auto", Label: "Browser"}},
		})
	})
	cfg := m.config()

	if err := cmdGateway(cfg, []string{"auth", "login", "oc-untrusted"}); err == nil || !strings.Contains(err.Error(), "not trusted") {
		t.Fatalf("untrusted provider error = %v", err)
	}
	if err := cmdGateway(cfg, []string{"auth", "login", "oc-gemini", "--method", "api-key"}); err == nil || !strings.Contains(err.Error(), "OAuth") {
		t.Fatalf("api-key method error = %v", err)
	}
	if got := len(m.requestsMatching(http.MethodPost, "/v1/opencode-providers/oc-gemini/auth/start")); got != 0 {
		t.Fatalf("start requests = %d", got)
	}
	if got := len(m.requestsMatching(http.MethodPost, "/v1/opencode-providers/oc-untrusted/auth/start")); got != 0 {
		t.Fatalf("untrusted start requests = %d", got)
	}
}

func TestGatewayAuthStatusIncludesOpenCodeAccounts(t *testing.T) {
	isolateOpenCodeGatewayAuth(t)
	m := newOpenCodeMockDaemon(t)
	m.update(func(d *openCodeMockDaemon) {
		d.gatewayPlansJSON = `{"plans":[{"id":"account","healthy":true,"siwc":{"sessionRef":"session","hostIdRef":"host"}},{"id":"api","siwc":null}]}`
		d.accounts = []api.OpenCodeAccountStatusJSON{{
			PlanID: "gemini-plan", ProviderID: "gemini", CredentialRef: "gemini_plan_cred",
			SignedIn: true, AccountID: "acct-1", ExpiresAt: "2026-12-31T00:00:00Z",
			EligibleModels: []string{"gemini-2.5-pro"},
		}}
	})
	cfg := m.config()

	out, err := captureOpenCodeStdout(t, func() error {
		return cmdGateway(cfg, []string{"auth", "status"})
	})
	if err != nil {
		t.Fatalf("status failed: %v", err)
	}
	var entries []json.RawMessage
	if err := json.Unmarshal([]byte(out), &entries); err != nil {
		t.Fatalf("invalid status JSON: %v\n%s", err, out)
	}
	if len(entries) != 2 {
		t.Fatalf("expected SIWC + opencode entries, got %s", out)
	}
	var siwcEntry gatewaySIWCStatusEntry
	if err := json.Unmarshal(entries[0], &siwcEntry); err != nil || siwcEntry != (gatewaySIWCStatusEntry{"account", "session", "host", true}) {
		t.Fatalf("siwc entry = %+v err=%v", siwcEntry, err)
	}
	var ocEntry struct {
		PlanID         string   `json:"planId"`
		ProviderID     string   `json:"providerId"`
		Source         string   `json:"source"`
		SignedIn       bool     `json:"signedIn"`
		AccountID      string   `json:"accountId"`
		ExpiresAt      string   `json:"expiresAt"`
		Expired        bool     `json:"expired"`
		EligibleModels []string `json:"eligibleModels"`
	}
	if err := json.Unmarshal(entries[1], &ocEntry); err != nil || ocEntry.PlanID != "gemini-plan" || ocEntry.ProviderID != "gemini" ||
		ocEntry.Source != "opencode" || !ocEntry.SignedIn || ocEntry.AccountID != "acct-1" || len(ocEntry.EligibleModels) != 1 {
		t.Fatalf("opencode entry = %+v err=%v", ocEntry, err)
	}
	for _, forbidden := range []string{"accessToken", "refreshToken", "idToken", "credentialRef"} {
		if strings.Contains(out, forbidden) {
			t.Fatalf("status leaked %q:\n%s", forbidden, out)
		}
	}

	out, err = captureOpenCodeStdout(t, func() error {
		return cmdGateway(cfg, []string{"auth", "status", "--pretty"})
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"planId=account sessionRef=session hostIdRef=host healthy=true",
		"planId=gemini-plan providerId=gemini source=opencode signedIn=true",
		"accountId=acct-1",
		"eligibleModels=gemini-2.5-pro",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("pretty status missing %q:\n%s", want, out)
		}
	}

	// Real OpenCode discovery failures (HTTP 500) must surface rather than be
	// silently omitted from status.
	m.update(func(d *openCodeMockDaemon) { d.accountsStatus = http.StatusInternalServerError })
	out, err = captureOpenCodeStdout(t, func() error {
		return cmdGateway(cfg, []string{"auth", "status"})
	})
	if err == nil || !strings.Contains(err.Error(), "accounts unavailable") {
		t.Fatalf("expected surfaced accounts error, got %v (output %q)", err, out)
	}

	// An explicitly unavailable OpenCode service (HTTP 503) still renders the
	// SIWC entries.
	m.update(func(d *openCodeMockDaemon) { d.accountsStatus = http.StatusServiceUnavailable })
	out, err = captureOpenCodeStdout(t, func() error {
		return cmdGateway(cfg, []string{"auth", "status"})
	})
	if err != nil {
		t.Fatalf("status with unavailable OpenCode service failed: %v", err)
	}
	entries = nil
	if err := json.Unmarshal([]byte(out), &entries); err != nil || len(entries) != 1 {
		t.Fatalf("expected SIWC-only status, got %s (err %v)", out, err)
	}
}

func TestGatewayAuthLogoutOpenCodeAndSIWC(t *testing.T) {
	isolateOpenCodeGatewayAuth(t)
	m := newOpenCodeMockDaemon(t)
	m.update(func(d *openCodeMockDaemon) {
		d.accounts = []api.OpenCodeAccountStatusJSON{{PlanID: "gemini-plan", ProviderID: "gemini", SignedIn: true}}
		d.gatewayPlansJSON = `{"plans":[{"id":"account","healthy":true,"siwc":{"sessionRef":"session","hostIdRef":"host"}}]}`
	})
	cfg := m.config()
	cfg.Pretty = true

	out, err := captureOpenCodeStdout(t, func() error {
		return cmdGateway(cfg, []string{"auth", "logout", "gemini-plan"})
	})
	if err != nil {
		t.Fatalf("opencode logout failed: %v", err)
	}
	if !strings.Contains(out, "OpenCode authentication session removed.") {
		t.Fatalf("logout output = %q", out)
	}
	logoutReqs := m.requestsMatching(http.MethodPost, "/v1/opencode-providers/gemini/auth/logout")
	if len(logoutReqs) != 1 {
		t.Fatalf("logout requests = %d", len(logoutReqs))
	}
	var logoutReq api.OpenCodeAuthLogoutRequest
	if err := json.Unmarshal(logoutReqs[0].Body, &logoutReq); err != nil || logoutReq.PlanID != "gemini-plan" {
		t.Fatalf("logout request = %+v err=%v", logoutReq, err)
	}

	// Existing SIWC logout still works when no OpenCode account matches.
	store := gatewayAuthStore()
	if _, err := store.HostID("host"); err != nil {
		t.Fatal(err)
	}
	if err := store.Save("session", siwc.Tokens{AccessToken: "private"}); err != nil {
		t.Fatal(err)
	}
	out, err = captureOpenCodeStdout(t, func() error {
		return cmdGateway(cfg, []string{"auth", "logout", "account"})
	})
	if err != nil {
		t.Fatalf("siwc logout failed: %v", err)
	}
	if !strings.Contains(out, "Gateway authentication session removed; host ID preserved.") {
		t.Fatalf("siwc logout output = %q", out)
	}
	if _, err := store.Load("session"); !os.IsNotExist(err) {
		t.Fatal("SIWC session still exists")
	}
	if !store.Secrets.Has("host") {
		t.Fatal("SIWC host ID removed")
	}

	// Logout errors from a matched OpenCode account are surfaced.
	m.update(func(d *openCodeMockDaemon) { d.logoutStatus = http.StatusInternalServerError })
	if err := cmdGateway(cfg, []string{"auth", "logout", "gemini-plan"}); err == nil || !strings.Contains(err.Error(), "logout failed") {
		t.Fatalf("expected logout error, got %v", err)
	}

	// Unknown plan returns not found.
	if err := cmdGateway(cfg, []string{"auth", "logout", "missing-plan"}); err == nil {
		t.Fatal("expected unknown plan error")
	}
}

func TestReorderFlagsPreservesEndOfOptions(t *testing.T) {
	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	trust := fs.Bool("trust", false, "")
	enable := fs.Bool("enable", true, "")
	plan := fs.String("plan", "", "")
	reordered := reorderFlags(fs, []string{"pkg", "--trust", "--", "--enable=false", "--plan", "x"})
	if err := fs.Parse(reordered); err != nil {
		t.Fatal(err)
	}
	if !*trust || !*enable || *plan != "" {
		t.Fatalf("parsed flags trust=%t enable=%t plan=%q from %v", *trust, *enable, *plan, reordered)
	}
	got := fs.Args()
	want := []string{"pkg", "--enable=false", "--plan", "x"}
	if len(got) != len(want) {
		t.Fatalf("args = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("args = %v, want %v", got, want)
		}
	}
}

func TestOpenCodeInstallTerminatorDoesNotSetTrust(t *testing.T) {
	m := newOpenCodeMockDaemon(t)
	for _, args := range [][]string{
		{"install", "--", "--trust", "pkg"},
		{"install", "pkg", "--", "--trust"},
		{"install", "--", "--trust=true", "pkg"},
	} {
		var out bytes.Buffer
		err := cmdOpenCodeTo(m.config(), args, &out)
		if err == nil || !strings.Contains(strings.ToLower(err.Error()), "trust") {
			t.Fatalf("%v: expected trust requirement failure, got %v", args, err)
		}
	}
	if got := len(m.requestsMatching(http.MethodPost, "/v1/opencode-providers")); got != 0 {
		t.Fatalf("end-of-options invocation made %d install requests", got)
	}
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestGatewayAuthLoginOpenCodePromptRespectsContextCancel(t *testing.T) {
	isolateOpenCodeGatewayAuth(t)
	m := newOpenCodeMockDaemon(t)
	gatewayAuthOpenBrowser = func(context.Context, string) error { return nil }
	cfg := m.config()

	pr, pw := io.Pipe()
	defer pr.Close()
	defer pw.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	out := &syncBuffer{}
	type loginResult struct {
		handled bool
		err     error
	}
	done := make(chan loginResult, 1)
	go func() {
		handled, err := gatewayAuthOpenCodeLogin(ctx, cfg, "oc-gemini", "gemini-plan", "", true, false, pr, out, true)
		done <- loginResult{handled: handled, err: err}
	}()

	deadline := time.Now().Add(2 * time.Second)
	for !strings.Contains(out.String(), "Paste the redirect URL or authorization code:") {
		if time.Now().After(deadline) {
			t.Fatalf("code prompt not displayed; output = %q", out.String())
		}
		time.Sleep(5 * time.Millisecond)
	}
	started := time.Now()
	cancel()
	select {
	case res := <-done:
		if !res.handled || res.err == nil || !strings.Contains(res.err.Error(), "canceled or timed out") {
			t.Fatalf("handled=%t err=%v output=%q", res.handled, res.err, out.String())
		}
		if elapsed := time.Since(started); elapsed > time.Second {
			t.Fatalf("prompt cancellation took %s", elapsed)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("login prompt did not return promptly after context cancellation")
	}
	cancelReqs := m.requestsMatching(http.MethodPost, "/v1/opencode-providers/oc-gemini/auth/cancel")
	if len(cancelReqs) != 1 {
		t.Fatalf("cancel requests = %d", len(cancelReqs))
	}
	var cancelReq api.OpenCodeAuthCancelRequest
	if err := json.Unmarshal(cancelReqs[0].Body, &cancelReq); err != nil || cancelReq.SessionID != "sess-1" {
		t.Fatalf("cancel request = %+v err=%v", cancelReq, err)
	}
}

func TestGatewayAuthOpenCodeDiscoveryErrors(t *testing.T) {
	isolateOpenCodeGatewayAuth(t)
	m := newOpenCodeMockDaemon(t)
	cfg := m.config()

	// HTTP 500 on provider discovery must be surfaced, not silently treated as
	// "not an OpenCode provider".
	m.update(func(d *openCodeMockDaemon) { d.providersStatus = http.StatusInternalServerError })
	handled, err := gatewayAuthOpenCodeLogin(context.Background(), cfg, "oc-gemini", "gemini-plan", "", false, false, strings.NewReader(""), &bytes.Buffer{})
	if !handled || err == nil || !strings.Contains(err.Error(), "opencode provider discovery failed") {
		t.Fatalf("500 discovery handled=%t err=%v", handled, err)
	}
	if err := cmdGateway(cfg, []string{"auth", "login", "oc-gemini"}); err == nil || !strings.Contains(err.Error(), "opencode provider discovery failed") {
		t.Fatalf("CLI login should surface discovery error, got %v", err)
	}

	// Auth failures must also surface rather than silently falling through.
	m.update(func(d *openCodeMockDaemon) { d.providersStatus = http.StatusUnauthorized })
	handled, err = gatewayAuthOpenCodeLogin(context.Background(), cfg, "oc-gemini", "gemini-plan", "", false, false, strings.NewReader(""), &bytes.Buffer{})
	if !handled || err == nil {
		t.Fatalf("401 discovery should surface: handled=%t err=%v", handled, err)
	}

	// HTTP 503 means the OpenCode service is explicitly unavailable, allowing
	// fallback to the legacy provider/plan flow.
	m.update(func(d *openCodeMockDaemon) { d.providersStatus = http.StatusServiceUnavailable })
	handled, err = gatewayAuthOpenCodeLogin(context.Background(), cfg, "oc-gemini", "gemini-plan", "", false, false, strings.NewReader(""), &bytes.Buffer{})
	if handled || err != nil {
		t.Fatalf("503 discovery should fall back: handled=%t err=%v", handled, err)
	}

	// Logout account discovery: 500 surfaces, 503 falls back to SIWC logout.
	m.update(func(d *openCodeMockDaemon) {
		d.providersStatus = 0
		d.accountsStatus = http.StatusInternalServerError
		d.accounts = []api.OpenCodeAccountStatusJSON{{PlanID: "gemini-plan", ProviderID: "gemini", SignedIn: true}}
	})
	handled, err = gatewayAuthOpenCodeLogout(cfg, "gemini-plan")
	if !handled || err == nil || !strings.Contains(err.Error(), "accounts unavailable") {
		t.Fatalf("500 logout discovery handled=%t err=%v", handled, err)
	}
	if err := cmdGateway(cfg, []string{"auth", "logout", "gemini-plan"}); err == nil || !strings.Contains(err.Error(), "accounts unavailable") {
		t.Fatalf("CLI logout should surface account discovery error, got %v", err)
	}

	m.update(func(d *openCodeMockDaemon) { d.accountsStatus = http.StatusServiceUnavailable })
	handled, err = gatewayAuthOpenCodeLogout(cfg, "gemini-plan")
	if handled || err != nil {
		t.Fatalf("503 logout discovery should fall back: handled=%t err=%v", handled, err)
	}
}
