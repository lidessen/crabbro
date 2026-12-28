package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	wire "github.com/lidessen/crabbro/pkg/api"
)

type fakeOpenCodeService struct {
	providers []wire.OpenCodeProviderJSON
	accounts  []wire.OpenCodeAccountStatusJSON

	listErr     error
	installResp wire.OpenCodeProviderJSON
	installErr  error

	lastInstall    wire.OpenCodeInstallRequest
	installCalls   int
	setEnabledID   string
	setEnabledVal  bool
	setEnabledErr  error
	uninstalledID  string
	uninstallErr   error
	startResp      wire.OpenCodeAuthStartResponse
	startErr       error
	lastStartID    string
	lastStartReq   wire.OpenCodeAuthStartRequest
	completeResp   wire.OpenCodeAuthCompleteResponse
	completeErr    error
	lastCompleteID string
	lastComplete   wire.OpenCodeAuthCompleteRequest
	cancelSession  string
	cancelErr      error
	logoutID       string
	logoutPlan     string
	logoutErr      error
	modelsResp     wire.OpenCodeModelsResponse
	modelsErr      error
	lastModelsID   string
	lastModelsPlan string
	lastRefresh    bool
	accountsErr    error
}

func (f *fakeOpenCodeService) List() []wire.OpenCodeProviderJSON {
	return f.providers
}

func (f *fakeOpenCodeService) Get(id string) (wire.OpenCodeProviderJSON, bool) {
	for _, p := range f.providers {
		if p.ID == id {
			return p, true
		}
	}
	return wire.OpenCodeProviderJSON{}, false
}

func (f *fakeOpenCodeService) Install(_ context.Context, req wire.OpenCodeInstallRequest) (wire.OpenCodeProviderJSON, error) {
	f.installCalls++
	f.lastInstall = req
	return f.installResp, f.installErr
}

func (f *fakeOpenCodeService) SetEnabled(id string, enabled bool) error {
	f.setEnabledID = id
	f.setEnabledVal = enabled
	return f.setEnabledErr
}

func (f *fakeOpenCodeService) Uninstall(id string) error {
	f.uninstalledID = id
	return f.uninstallErr
}

func (f *fakeOpenCodeService) StartLogin(_ context.Context, id string, req wire.OpenCodeAuthStartRequest) (wire.OpenCodeAuthStartResponse, error) {
	f.lastStartID = id
	f.lastStartReq = req
	return f.startResp, f.startErr
}

func (f *fakeOpenCodeService) CompleteLogin(_ context.Context, id string, req wire.OpenCodeAuthCompleteRequest) (wire.OpenCodeAuthCompleteResponse, error) {
	f.lastCompleteID = id
	f.lastComplete = req
	return f.completeResp, f.completeErr
}

func (f *fakeOpenCodeService) CancelLogin(_ context.Context, sessionID string) error {
	f.cancelSession = sessionID
	return f.cancelErr
}

func (f *fakeOpenCodeService) Logout(_ context.Context, id, planID string) error {
	f.logoutID = id
	f.logoutPlan = planID
	return f.logoutErr
}

func (f *fakeOpenCodeService) EligibleModels(_ context.Context, id, planID string, refresh bool) (wire.OpenCodeModelsResponse, error) {
	f.lastModelsID = id
	f.lastModelsPlan = planID
	f.lastRefresh = refresh
	return f.modelsResp, f.modelsErr
}

func (f *fakeOpenCodeService) ListAccounts(_ context.Context) ([]wire.OpenCodeAccountStatusJSON, error) {
	return f.accounts, f.accountsErr
}

func openCodeTestServer(t *testing.T, svc *fakeOpenCodeService) *Server {
	t.Helper()
	s := testMITMServer(t)
	if svc != nil {
		s.OpenCode = svc
	}
	return s
}

func doOpenCodeRequest(t *testing.T, s *Server, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var reader *bytes.Reader
	if body != nil {
		payload, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reader = bytes.NewReader(payload)
	} else {
		reader = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, path, reader)
	w := httptest.NewRecorder()
	s.ServeHTTP(w, req)
	return w
}

func TestOpenCodeHTTPListAndInstall(t *testing.T) {
	svc := &fakeOpenCodeService{
		providers: []wire.OpenCodeProviderJSON{{
			ID:          "oc-gemini",
			PackageName: "opencode-gemini-app",
			Version:     "1.2.3",
			Source:      "opencode-v1",
			Trusted:     true,
			Enabled:     true,
			ProviderID:  "gemini",
			DisplayName: "Gemini App",
			BaseURL:     "https://example.invalid/v1",
			Models: []wire.OpenCodeModelSummaryJSON{{
				ID: "gemini-2.5-pro", Name: "Gemini 2.5 Pro", ContextWindow: 1000000,
				MaxOutputTokens: 65536, Reasoning: true, ToolCall: true,
			}},
			AuthMethods: []wire.OpenCodeAuthMethodJSON{{Index: 0, Type: "auto", Label: "Browser"}},
			InstalledAt: "2026-01-01T00:00:00Z",
			TrustedAt:   "2026-01-01T00:00:00Z",
		}},
		installResp: wire.OpenCodeProviderJSON{
			ID: "oc-gemini", PackageName: "opencode-gemini-app", Trusted: true, Enabled: true,
		},
	}
	s := openCodeTestServer(t, svc)

	w := doOpenCodeRequest(t, s, http.MethodGet, "/v1/opencode-providers", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET list = %d: %s", w.Code, w.Body.String())
	}
	var list wire.OpenCodeProviderListResponse
	if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Providers) != 1 || list.Providers[0].ID != "oc-gemini" || len(list.Providers[0].Models) != 1 || !list.Providers[0].Models[0].ToolCall {
		t.Fatalf("unexpected list: %+v", list)
	}

	// Explicit trust is mandatory at the HTTP boundary.
	w = doOpenCodeRequest(t, s, http.MethodPost, "/v1/opencode-providers", wire.OpenCodeInstallRequest{
		Source: "opencode-gemini-app", Trust: false,
	})
	if w.Code != http.StatusBadRequest {
		t.Fatalf("untrusted install = %d: %s", w.Code, w.Body.String())
	}
	if e := decodeError(t, w.Body.Bytes()); !strings.Contains(strings.ToLower(e.Error.Message), "trust") {
		t.Fatalf("trust error message = %q", e.Error.Message)
	}
	if svc.installCalls != 0 {
		t.Fatal("service install called without trust")
	}

	w = doOpenCodeRequest(t, s, http.MethodPost, "/v1/opencode-providers", map[string]any{"source": "x"})
	if w.Code != http.StatusBadRequest || svc.installCalls != 0 {
		t.Fatalf("missing trust = %d calls=%d", w.Code, svc.installCalls)
	}

	w = doOpenCodeRequest(t, s, http.MethodPost, "/v1/opencode-providers", wire.OpenCodeInstallRequest{
		Source: "  ", Trust: true,
	})
	if w.Code != http.StatusBadRequest || svc.installCalls != 0 {
		t.Fatalf("empty source = %d calls=%d", w.Code, svc.installCalls)
	}

	req := httptest.NewRequest(http.MethodPost, "/v1/opencode-providers", strings.NewReader("{"))
	w = httptest.NewRecorder()
	s.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("invalid JSON = %d", w.Code)
	}

	enable := false
	w = doOpenCodeRequest(t, s, http.MethodPost, "/v1/opencode-providers", wire.OpenCodeInstallRequest{
		Source: "opencode-gemini-app", Trust: true, Enable: &enable,
	})
	if w.Code != http.StatusOK {
		t.Fatalf("trusted install = %d: %s", w.Code, w.Body.String())
	}
	if svc.installCalls != 1 || svc.lastInstall.Source != "opencode-gemini-app" || !svc.lastInstall.Trust ||
		svc.lastInstall.Enable == nil || *svc.lastInstall.Enable {
		t.Fatalf("install request = %+v", svc.lastInstall)
	}
	var installed wire.OpenCodeProviderJSON
	if err := json.Unmarshal(w.Body.Bytes(), &installed); err != nil {
		t.Fatal(err)
	}
	if installed.ID != "oc-gemini" || installed.Models == nil || installed.AuthMethods == nil {
		t.Fatalf("installed response = %+v", installed)
	}

	w = doOpenCodeRequest(t, s, http.MethodPut, "/v1/opencode-providers", nil)
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("PUT list = %d", w.Code)
	}
}

func TestOpenCodeHTTPAccountsProviderAndEnable(t *testing.T) {
	svc := &fakeOpenCodeService{
		providers: []wire.OpenCodeProviderJSON{{ID: "oc-one", Trusted: true, Enabled: true}},
		accounts: []wire.OpenCodeAccountStatusJSON{{
			PlanID: "gemini-plan", ProviderID: "gemini", CredentialRef: "gemini_cred",
			SignedIn: true, AccountID: "acct-1", EligibleModels: []string{"gemini-2.5-pro"},
		}},
	}
	s := openCodeTestServer(t, svc)

	w := doOpenCodeRequest(t, s, http.MethodGet, "/v1/opencode-providers/accounts", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET accounts = %d: %s", w.Code, w.Body.String())
	}
	var accounts wire.OpenCodeAccountListResponse
	if err := json.Unmarshal(w.Body.Bytes(), &accounts); err != nil {
		t.Fatal(err)
	}
	if len(accounts.Accounts) != 1 || accounts.Accounts[0].PlanID != "gemini-plan" || !accounts.Accounts[0].SignedIn {
		t.Fatalf("accounts = %+v", accounts)
	}

	w = doOpenCodeRequest(t, s, http.MethodPost, "/v1/opencode-providers/accounts", nil)
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST accounts = %d", w.Code)
	}

	w = doOpenCodeRequest(t, s, http.MethodGet, "/v1/opencode-providers/oc-one", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET provider = %d: %s", w.Code, w.Body.String())
	}
	var provider wire.OpenCodeProviderJSON
	if err := json.Unmarshal(w.Body.Bytes(), &provider); err != nil || provider.ID != "oc-one" || provider.Models == nil || provider.AuthMethods == nil {
		t.Fatalf("provider = %+v err=%v", provider, err)
	}

	w = doOpenCodeRequest(t, s, http.MethodGet, "/v1/opencode-providers/missing", nil)
	if w.Code != http.StatusNotFound {
		t.Fatalf("GET missing = %d", w.Code)
	}

	w = doOpenCodeRequest(t, s, http.MethodPost, "/v1/opencode-providers/oc-one/disable", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("disable = %d: %s", w.Code, w.Body.String())
	}
	if svc.setEnabledID != "oc-one" || svc.setEnabledVal {
		t.Fatalf("disable call = %q %t", svc.setEnabledID, svc.setEnabledVal)
	}
	w = doOpenCodeRequest(t, s, http.MethodPost, "/v1/opencode-providers/oc-one/enable", nil)
	if w.Code != http.StatusOK || !svc.setEnabledVal {
		t.Fatalf("enable = %d %t", w.Code, svc.setEnabledVal)
	}
	w = doOpenCodeRequest(t, s, http.MethodGet, "/v1/opencode-providers/oc-one/enable", nil)
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET enable = %d", w.Code)
	}

	svc.setEnabledErr = os.ErrNotExist
	w = doOpenCodeRequest(t, s, http.MethodPost, "/v1/opencode-providers/missing/enable", nil)
	if w.Code != http.StatusNotFound {
		t.Fatalf("enable missing = %d", w.Code)
	}
	svc.setEnabledErr = errors.New("broken provider")
	w = doOpenCodeRequest(t, s, http.MethodPost, "/v1/opencode-providers/oc-one/enable", nil)
	if w.Code != http.StatusInternalServerError || strings.Contains(w.Body.String(), "broken provider") || !strings.Contains(w.Body.String(), openCodeGenericErrorMessage) {
		t.Fatalf("enable error = %d: %s", w.Code, w.Body.String())
	}
	svc.setEnabledErr = nil

	w = doOpenCodeRequest(t, s, http.MethodDelete, "/v1/opencode-providers/oc-one", nil)
	if w.Code != http.StatusOK || svc.uninstalledID != "oc-one" {
		t.Fatalf("delete = %d id=%q", w.Code, svc.uninstalledID)
	}
	svc.uninstallErr = errors.New("uninstall failed")
	w = doOpenCodeRequest(t, s, http.MethodDelete, "/v1/opencode-providers/oc-one", nil)
	if w.Code != http.StatusInternalServerError || strings.Contains(w.Body.String(), "uninstall failed") {
		t.Fatalf("delete error = %d: %s", w.Code, w.Body.String())
	}
	w = doOpenCodeRequest(t, s, http.MethodPost, "/v1/opencode-providers/oc-one", nil)
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST provider = %d", w.Code)
	}
	w = doOpenCodeRequest(t, s, http.MethodGet, "/v1/opencode-providers/oc-one/unknown", nil)
	if w.Code != http.StatusNotFound {
		t.Fatalf("unknown route = %d", w.Code)
	}
	w = doOpenCodeRequest(t, s, http.MethodGet, "/v1/opencode-providers/", nil)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("empty id = %d", w.Code)
	}
}

func TestOpenCodeHTTPModels(t *testing.T) {
	svc := &fakeOpenCodeService{
		modelsResp: wire.OpenCodeModelsResponse{
			ProviderID: "gemini", PlanID: "gemini-plan", Models: []string{"gemini-2.5-pro", "gemini-2.5-flash"},
		},
	}
	s := openCodeTestServer(t, svc)

	w := doOpenCodeRequest(t, s, http.MethodGet, "/v1/opencode-providers/oc-gemini/models?plan=gemini-plan&refresh=true", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET models = %d: %s", w.Code, w.Body.String())
	}
	if svc.lastModelsID != "oc-gemini" || svc.lastModelsPlan != "gemini-plan" || !svc.lastRefresh {
		t.Fatalf("models call = %q %q %t", svc.lastModelsID, svc.lastModelsPlan, svc.lastRefresh)
	}
	var models wire.OpenCodeModelsResponse
	if err := json.Unmarshal(w.Body.Bytes(), &models); err != nil || len(models.Models) != 2 {
		t.Fatalf("models = %+v err=%v", models, err)
	}

	w = doOpenCodeRequest(t, s, http.MethodGet, "/v1/opencode-providers/oc-gemini/models?refresh=1", nil)
	if w.Code != http.StatusOK || !svc.lastRefresh || svc.lastModelsPlan != "" {
		t.Fatalf("models refresh=1 = %d refresh=%t plan=%q", w.Code, svc.lastRefresh, svc.lastModelsPlan)
	}

	w = doOpenCodeRequest(t, s, http.MethodGet, "/v1/opencode-providers/oc-gemini/models?refresh=notbool", nil)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("invalid refresh = %d", w.Code)
	}

	svc.modelsErr = errors.New("catalog unavailable")
	w = doOpenCodeRequest(t, s, http.MethodGet, "/v1/opencode-providers/oc-gemini/models", nil)
	if w.Code != http.StatusInternalServerError || strings.Contains(w.Body.String(), "catalog unavailable") || !strings.Contains(w.Body.String(), openCodeGenericErrorMessage) {
		t.Fatalf("models error = %d: %s", w.Code, w.Body.String())
	}

	w = doOpenCodeRequest(t, s, http.MethodPost, "/v1/opencode-providers/oc-gemini/models", nil)
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST models = %d", w.Code)
	}
}

func TestOpenCodeHTTPAuthFlow(t *testing.T) {
	const authCode = "private-authorization-code-value"
	svc := &fakeOpenCodeService{
		startResp: wire.OpenCodeAuthStartResponse{
			SessionID: "sess-1", ProviderID: "gemini", PlanID: "gemini-plan",
			URL: "https://auth.example.invalid/authorize", Instructions: "Sign in", Method: "auto",
		},
		completeResp: wire.OpenCodeAuthCompleteResponse{
			ProviderID: "gemini", PlanID: "gemini-plan", CredentialRef: "gemini_plan_cred",
			AccountID: "acct-9", ExpiresAt: "2026-12-31T00:00:00Z",
			EligibleModels: []string{"gemini-2.5-pro"}, PlanProvisioned: true,
		},
	}
	s := openCodeTestServer(t, svc)

	w := doOpenCodeRequest(t, s, http.MethodPost, "/v1/opencode-providers/oc-gemini/auth/start", wire.OpenCodeAuthStartRequest{
		PlanID: "gemini-plan", MethodIndex: 1,
	})
	if w.Code != http.StatusOK {
		t.Fatalf("POST start = %d: %s", w.Code, w.Body.String())
	}
	if svc.lastStartID != "oc-gemini" || svc.lastStartReq.PlanID != "gemini-plan" || svc.lastStartReq.MethodIndex != 1 {
		t.Fatalf("start call = %q %+v", svc.lastStartID, svc.lastStartReq)
	}
	var start wire.OpenCodeAuthStartResponse
	if err := json.Unmarshal(w.Body.Bytes(), &start); err != nil || start.SessionID != "sess-1" || start.Method != "auto" {
		t.Fatalf("start = %+v err=%v", start, err)
	}

	w = doOpenCodeRequest(t, s, http.MethodPost, "/v1/opencode-providers/oc-gemini/auth/start", wire.OpenCodeAuthStartRequest{MethodIndex: -1})
	if w.Code != http.StatusBadRequest {
		t.Fatalf("negative method = %d", w.Code)
	}

	w = doOpenCodeRequest(t, s, http.MethodPost, "/v1/opencode-providers/oc-gemini/auth/complete", wire.OpenCodeAuthCompleteRequest{
		PlanID: "gemini-plan",
	})
	if w.Code != http.StatusBadRequest {
		t.Fatalf("complete missing session = %d", w.Code)
	}

	svc.completeResp.EligibleModels = nil
	w = doOpenCodeRequest(t, s, http.MethodPost, "/v1/opencode-providers/oc-gemini/auth/complete", wire.OpenCodeAuthCompleteRequest{
		SessionID: "sess-1", PlanID: "gemini-plan", Input: authCode,
	})
	if w.Code != http.StatusOK {
		t.Fatalf("POST complete = %d: %s", w.Code, w.Body.String())
	}
	if svc.lastCompleteID != "oc-gemini" || svc.lastComplete.SessionID != "sess-1" || svc.lastComplete.Input != authCode {
		t.Fatalf("complete call = %q %+v", svc.lastCompleteID, svc.lastComplete)
	}
	if strings.Contains(w.Body.String(), authCode) {
		t.Fatal("complete response leaked authorization input")
	}
	var complete wire.OpenCodeAuthCompleteResponse
	if err := json.Unmarshal(w.Body.Bytes(), &complete); err != nil || complete.PlanID != "gemini-plan" || complete.AccountID != "acct-9" || complete.CredentialRef != "gemini_plan_cred" {
		t.Fatalf("complete = %+v err=%v", complete, err)
	}
	if complete.EligibleModels == nil {
		t.Fatal("eligibleModels must be normalized to []")
	}

	w = doOpenCodeRequest(t, s, http.MethodPost, "/v1/opencode-providers/oc-gemini/auth/cancel", wire.OpenCodeAuthCancelRequest{})
	if w.Code != http.StatusBadRequest {
		t.Fatalf("cancel missing session = %d", w.Code)
	}
	w = doOpenCodeRequest(t, s, http.MethodPost, "/v1/opencode-providers/oc-gemini/auth/cancel", wire.OpenCodeAuthCancelRequest{SessionID: "sess-1"})
	if w.Code != http.StatusOK || svc.cancelSession != "sess-1" {
		t.Fatalf("cancel = %d session=%q", w.Code, svc.cancelSession)
	}

	w = doOpenCodeRequest(t, s, http.MethodPost, "/v1/opencode-providers/oc-gemini/auth/logout", wire.OpenCodeAuthLogoutRequest{PlanID: "gemini-plan"})
	if w.Code != http.StatusOK || svc.logoutID != "oc-gemini" || svc.logoutPlan != "gemini-plan" {
		t.Fatalf("logout = %d id=%q plan=%q", w.Code, svc.logoutID, svc.logoutPlan)
	}

	w = doOpenCodeRequest(t, s, http.MethodPost, "/v1/opencode-providers/oc-gemini/auth/unknown", nil)
	if w.Code != http.StatusNotFound {
		t.Fatalf("unknown auth route = %d", w.Code)
	}
	w = doOpenCodeRequest(t, s, http.MethodGet, "/v1/opencode-providers/oc-gemini/auth/start", nil)
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET auth start = %d", w.Code)
	}
	w = doOpenCodeRequest(t, s, http.MethodPost, "/v1/opencode-providers/oc-gemini/other", nil)
	if w.Code != http.StatusNotFound {
		t.Fatalf("unknown two-part route = %d", w.Code)
	}

	svc.startErr = errors.New("login unavailable")
	w = doOpenCodeRequest(t, s, http.MethodPost, "/v1/opencode-providers/oc-gemini/auth/start", wire.OpenCodeAuthStartRequest{})
	if w.Code != http.StatusInternalServerError || strings.Contains(w.Body.String(), "login unavailable") || !strings.Contains(w.Body.String(), openCodeGenericErrorMessage) {
		t.Fatalf("start error = %d: %s", w.Code, w.Body.String())
	}
	req := httptest.NewRequest(http.MethodPost, "/v1/opencode-providers/oc-gemini/auth/start", strings.NewReader("not-json"))
	w = httptest.NewRecorder()
	s.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("start invalid JSON = %d", w.Code)
	}
}

func TestOpenCodeHTTPServiceUnavailable(t *testing.T) {
	s := openCodeTestServer(t, nil)
	routes := []struct {
		method, path string
	}{
		{http.MethodGet, "/v1/opencode-providers"},
		{http.MethodPost, "/v1/opencode-providers"},
		{http.MethodGet, "/v1/opencode-providers/accounts"},
		{http.MethodGet, "/v1/opencode-providers/oc-one"},
		{http.MethodPost, "/v1/opencode-providers/oc-one/enable"},
		{http.MethodPost, "/v1/opencode-providers/oc-one/disable"},
		{http.MethodDelete, "/v1/opencode-providers/oc-one"},
		{http.MethodGet, "/v1/opencode-providers/oc-one/models"},
		{http.MethodPost, "/v1/opencode-providers/oc-one/auth/start"},
		{http.MethodPost, "/v1/opencode-providers/oc-one/auth/complete"},
		{http.MethodPost, "/v1/opencode-providers/oc-one/auth/cancel"},
		{http.MethodPost, "/v1/opencode-providers/oc-one/auth/logout"},
	}
	for _, rt := range routes {
		w := doOpenCodeRequest(t, s, rt.method, rt.path, nil)
		if w.Code != http.StatusServiceUnavailable {
			t.Errorf("%s %s = %d, want 503 (%s)", rt.method, rt.path, w.Code, w.Body.String())
		}
	}
}

func TestOpenCodeHTTPResponsesNeverLeakTokens(t *testing.T) {
	const marker = "private-oauth-token-value"
	svc := &fakeOpenCodeService{
		providers: []wire.OpenCodeProviderJSON{{
			ID: "oc-one", ProviderID: "gemini", DisplayName: "Gemini", Trusted: true, Enabled: true,
			AuthMethods: []wire.OpenCodeAuthMethodJSON{{Index: 0, Type: "auto", Label: "Browser"}},
		}},
		installResp: wire.OpenCodeProviderJSON{
			ID: "oc-one", ProviderID: "gemini", Trusted: true, Enabled: true,
		},
		accounts: []wire.OpenCodeAccountStatusJSON{{
			PlanID: "gemini-plan", ProviderID: "gemini", CredentialRef: "gemini_cred",
			SignedIn: true, AccountID: "acct-1", EligibleModels: []string{"gemini-2.5-pro"},
		}},
		startResp: wire.OpenCodeAuthStartResponse{
			SessionID: "sess-1", ProviderID: "gemini", URL: "https://auth.example.invalid", Method: "code",
		},
		completeResp: wire.OpenCodeAuthCompleteResponse{
			ProviderID: "gemini", PlanID: "gemini-plan", CredentialRef: "gemini_cred",
			AccountID: "acct-1", EligibleModels: []string{"gemini-2.5-pro"}, PlanProvisioned: true,
		},
		modelsResp: wire.OpenCodeModelsResponse{ProviderID: "gemini", PlanID: "gemini-plan", Models: []string{"gemini-2.5-pro"}},
	}
	s := openCodeTestServer(t, svc)

	requests := []struct {
		method, path string
		body         any
	}{
		{http.MethodGet, "/v1/opencode-providers", nil},
		{http.MethodPost, "/v1/opencode-providers", wire.OpenCodeInstallRequest{Source: "pkg", Trust: true}},
		{http.MethodGet, "/v1/opencode-providers/accounts", nil},
		{http.MethodGet, "/v1/opencode-providers/oc-one", nil},
		{http.MethodPost, "/v1/opencode-providers/oc-one/enable", nil},
		{http.MethodPost, "/v1/opencode-providers/oc-one/disable", nil},
		{http.MethodDelete, "/v1/opencode-providers/oc-one", nil},
		{http.MethodGet, "/v1/opencode-providers/oc-one/models", nil},
		{http.MethodPost, "/v1/opencode-providers/oc-one/auth/start", wire.OpenCodeAuthStartRequest{}},
		{http.MethodPost, "/v1/opencode-providers/oc-one/auth/complete", wire.OpenCodeAuthCompleteRequest{SessionID: "sess-1", Input: marker}},
		{http.MethodPost, "/v1/opencode-providers/oc-one/auth/cancel", wire.OpenCodeAuthCancelRequest{SessionID: "sess-1"}},
		{http.MethodPost, "/v1/opencode-providers/oc-one/auth/logout", wire.OpenCodeAuthLogoutRequest{PlanID: "gemini-plan"}},
	}
	for _, rt := range requests {
		w := doOpenCodeRequest(t, s, rt.method, rt.path, rt.body)
		if w.Code != http.StatusOK {
			t.Errorf("%s %s = %d: %s", rt.method, rt.path, w.Code, w.Body.String())
			continue
		}
		if strings.Contains(w.Body.String(), marker) {
			t.Errorf("%s %s leaked auth input", rt.method, rt.path)
		}
		assertNoSensitiveJSONFields(t, rt.method+" "+rt.path, w.Body.Bytes())
	}
}

func assertNoSensitiveJSONFields(t *testing.T, label string, body []byte) {
	t.Helper()
	var v any
	if err := json.Unmarshal(body, &v); err != nil {
		t.Fatalf("%s: invalid JSON: %v", label, err)
	}
	forbidden := map[string]bool{
		"accesstoken": true, "refreshtoken": true, "idtoken": true,
		"token": true, "oauthtoken": true, "password": true,
		"secret": true, "clientsecret": true,
	}
	var walk func(any)
	walk = func(x any) {
		switch m := x.(type) {
		case map[string]any:
			for k, val := range m {
				if forbidden[strings.ToLower(k)] {
					t.Errorf("%s: response exposes sensitive field %q", label, k)
				}
				walk(val)
			}
		case []any:
			for _, item := range m {
				walk(item)
			}
		}
	}
	walk(v)
}

func TestOpenCodeHTTPErrorSanitization(t *testing.T) {
	const leaky = "upstream failed: ya29.secret-access-token refresh=1//secret-refresh"
	secrets := []string{"ya29.secret-access-token", "secret-access-token", "1//secret-refresh", "secret-refresh", "upstream failed"}
	svc := &fakeOpenCodeService{
		providers: []wire.OpenCodeProviderJSON{{ID: "oc-one", Trusted: true, Enabled: true}},
		installResp: wire.OpenCodeProviderJSON{
			ID: "oc-one", Trusted: true, Enabled: true,
		},
		startResp: wire.OpenCodeAuthStartResponse{
			SessionID: "sess-1", ProviderID: "gemini", URL: "https://auth.example.invalid", Method: "code",
		},
		completeResp: wire.OpenCodeAuthCompleteResponse{
			ProviderID: "gemini", PlanID: "gemini-plan", CredentialRef: "cred",
		},
	}
	svc.installErr = errors.New(leaky)
	svc.accountsErr = errors.New(leaky)
	svc.setEnabledErr = errors.New(leaky)
	svc.uninstallErr = errors.New(leaky)
	svc.modelsErr = errors.New(leaky)
	svc.startErr = errors.New(leaky)
	svc.completeErr = errors.New(leaky)
	svc.cancelErr = errors.New(leaky)
	svc.logoutErr = errors.New(leaky)
	s := openCodeTestServer(t, svc)

	requests := []struct {
		name, method, path string
		body               any
	}{
		{"install", http.MethodPost, "/v1/opencode-providers", wire.OpenCodeInstallRequest{Source: "pkg", Trust: true}},
		{"accounts", http.MethodGet, "/v1/opencode-providers/accounts", nil},
		{"enable", http.MethodPost, "/v1/opencode-providers/oc-one/enable", nil},
		{"uninstall", http.MethodDelete, "/v1/opencode-providers/oc-one", nil},
		{"models", http.MethodGet, "/v1/opencode-providers/oc-one/models", nil},
		{"auth start", http.MethodPost, "/v1/opencode-providers/oc-one/auth/start", wire.OpenCodeAuthStartRequest{}},
		{"auth complete", http.MethodPost, "/v1/opencode-providers/oc-one/auth/complete", wire.OpenCodeAuthCompleteRequest{SessionID: "sess-1"}},
		{"auth cancel", http.MethodPost, "/v1/opencode-providers/oc-one/auth/cancel", wire.OpenCodeAuthCancelRequest{SessionID: "sess-1"}},
		{"auth logout", http.MethodPost, "/v1/opencode-providers/oc-one/auth/logout", wire.OpenCodeAuthLogoutRequest{PlanID: "gemini-plan"}},
	}
	for _, test := range requests {
		w := doOpenCodeRequest(t, s, test.method, test.path, test.body)
		if w.Code != http.StatusInternalServerError {
			t.Errorf("%s status = %d, want 500 (%s)", test.name, w.Code, w.Body.String())
		}
		body := w.Body.String()
		for _, secret := range secrets {
			if strings.Contains(body, secret) {
				t.Errorf("%s leaked %q: %s", test.name, secret, body)
			}
		}
		if !strings.Contains(body, openCodeGenericErrorMessage) {
			t.Errorf("%s missing generic error message: %s", test.name, body)
		}
	}
}

func TestOpenCodeHTTPErrorClassification(t *testing.T) {
	svc := &fakeOpenCodeService{
		providers: []wire.OpenCodeProviderJSON{{ID: "oc-one", Trusted: true, Enabled: true}},
	}
	s := openCodeTestServer(t, svc)

	enableCases := []struct {
		name       string
		err        error
		wantStatus int
		wantText   string
	}{
		{"trust required", ErrOpenCodeTrustRequired, http.StatusBadRequest, "trust"},
		{"invalid input", ErrOpenCodeInvalidInput, http.StatusBadRequest, "invalid opencode request"},
		{"auth cancelled", ErrOpenCodeAuthCancelled, http.StatusBadRequest, "canceled"},
		{"auth failed", ErrOpenCodeAuthFailed, http.StatusBadRequest, "authentication failed"},
		{"unavailable", ErrOpenCodeUnavailable, http.StatusServiceUnavailable, "unavailable"},
		{"not found sentinel", ErrOpenCodeNotFound, http.StatusNotFound, "not found"},
		{"wrapped not found", errors.Join(ErrOpenCodeNotFound, errors.New("detail")), http.StatusNotFound, "not found"},
		{"safe public error", &OpenCodePublicError{Status: http.StatusConflict, Message: "provider is busy"}, http.StatusConflict, "provider is busy"},
		{"safe public error scrubbed", &OpenCodePublicError{Status: http.StatusBadRequest, Message: "failed access_token=ya29.secret-access-token"}, http.StatusBadRequest, "[redacted]"},
	}
	for _, test := range enableCases {
		t.Run(test.name, func(t *testing.T) {
			svc.setEnabledErr = test.err
			w := doOpenCodeRequest(t, s, http.MethodPost, "/v1/opencode-providers/oc-one/enable", nil)
			if w.Code != test.wantStatus || !strings.Contains(w.Body.String(), test.wantText) {
				t.Fatalf("status=%d body=%s, want %d containing %q", w.Code, w.Body.String(), test.wantStatus, test.wantText)
			}
			if strings.Contains(w.Body.String(), "ya29.secret-access-token") {
				t.Fatalf("error response leaked token: %s", w.Body.String())
			}
		})
	}
	svc.setEnabledErr = nil

	const leaky = "failed ya29.secret-access-token refresh=1//secret-refresh"
	cancelCases := []struct {
		name     string
		err      error
		wantText string
	}{
		{"session sentinel", ErrOpenCodeSessionNotFound, "session not found"},
		{"not found sentinel", ErrOpenCodeNotFound, "session not found"},
		{"os not exist", os.ErrNotExist, "session not found"},
		{"raw session not found", errors.New("session not found: " + leaky), "session not found"},
		{"raw unknown session", errors.New("unknown session: " + leaky), "session not found"},
	}
	for _, test := range cancelCases {
		t.Run("cancel/"+test.name, func(t *testing.T) {
			svc.cancelErr = test.err
			w := doOpenCodeRequest(t, s, http.MethodPost, "/v1/opencode-providers/oc-one/auth/cancel", wire.OpenCodeAuthCancelRequest{SessionID: "missing"})
			if w.Code != http.StatusNotFound || !strings.Contains(strings.ToLower(w.Body.String()), test.wantText) {
				t.Fatalf("status=%d body=%s, want 404 containing %q", w.Code, w.Body.String(), test.wantText)
			}
			for _, secret := range []string{"ya29.secret-access-token", "1//secret-refresh"} {
				if strings.Contains(w.Body.String(), secret) {
					t.Fatalf("cancel error leaked %q: %s", secret, w.Body.String())
				}
			}
		})
	}
	svc.cancelErr = nil

	svc.completeErr = ErrOpenCodeSessionNotFound
	w := doOpenCodeRequest(t, s, http.MethodPost, "/v1/opencode-providers/oc-one/auth/complete", wire.OpenCodeAuthCompleteRequest{SessionID: "missing"})
	if w.Code != http.StatusNotFound || !strings.Contains(strings.ToLower(w.Body.String()), "session not found") {
		t.Fatalf("complete unknown session = %d: %s", w.Code, w.Body.String())
	}
}

func TestOpenCodeHTTPEnvelopes(t *testing.T) {
	svc := &fakeOpenCodeService{
		providers: []wire.OpenCodeProviderJSON{{ID: "oc-one", ProviderID: "gemini", Trusted: true, Enabled: true}},
		accounts: []wire.OpenCodeAccountStatusJSON{{
			PlanID: "gemini-plan", ProviderID: "gemini", SignedIn: true,
		}},
		installResp: wire.OpenCodeProviderJSON{ID: "oc-one", ProviderID: "gemini", Trusted: true, Enabled: true},
	}
	s := openCodeTestServer(t, svc)

	decodeObject := func(t *testing.T, body []byte) map[string]json.RawMessage {
		t.Helper()
		var out map[string]json.RawMessage
		if err := json.Unmarshal(body, &out); err != nil {
			t.Fatalf("invalid JSON object: %v\n%s", err, body)
		}
		return out
	}

	w := doOpenCodeRequest(t, s, http.MethodGet, "/v1/opencode-providers", nil)
	obj := decodeObject(t, w.Body.Bytes())
	if _, ok := obj["providers"]; !ok || len(obj) != 1 {
		t.Fatalf("GET /v1/opencode-providers envelope = %s", w.Body.String())
	}
	var providers []wire.OpenCodeProviderJSON
	if err := json.Unmarshal(obj["providers"], &providers); err != nil || len(providers) != 1 || providers[0].ID != "oc-one" {
		t.Fatalf("providers envelope = %s err=%v", w.Body.String(), err)
	}

	w = doOpenCodeRequest(t, s, http.MethodGet, "/v1/opencode-providers/accounts", nil)
	obj = decodeObject(t, w.Body.Bytes())
	if _, ok := obj["accounts"]; !ok || len(obj) != 1 {
		t.Fatalf("GET accounts envelope = %s", w.Body.String())
	}

	w = doOpenCodeRequest(t, s, http.MethodGet, "/v1/opencode-providers/oc-one", nil)
	obj = decodeObject(t, w.Body.Bytes())
	if _, ok := obj["id"]; !ok {
		t.Fatalf("GET provider should return provider object directly: %s", w.Body.String())
	}
	if _, nested := obj["provider"]; nested {
		t.Fatalf("GET provider wrapped unexpectedly: %s", w.Body.String())
	}

	w = doOpenCodeRequest(t, s, http.MethodPost, "/v1/opencode-providers", wire.OpenCodeInstallRequest{Source: "pkg", Trust: true})
	obj = decodeObject(t, w.Body.Bytes())
	if _, ok := obj["id"]; !ok {
		t.Fatalf("POST provider should return provider object directly: %s", w.Body.String())
	}

	svc.cancelErr = ErrOpenCodeSessionNotFound
	w = doOpenCodeRequest(t, s, http.MethodPost, "/v1/opencode-providers/oc-one/auth/cancel", wire.OpenCodeAuthCancelRequest{SessionID: "unknown"})
	if w.Code != http.StatusNotFound || !strings.Contains(strings.ToLower(w.Body.String()), "session not found") {
		t.Fatalf("cancel unknown session = %d: %s", w.Code, w.Body.String())
	}
}
