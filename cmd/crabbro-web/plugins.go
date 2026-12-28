package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"

	"github.com/lidessen/crabbro/pkg/api"
)

const (
	openCodeProvidersPath    = "/v1/opencode-providers"
	openCodeAccountsPath     = "/v1/opencode-providers/accounts"
	openCodeStatusAvailable  = "available"
	openCodeStatusUnavail    = "unavailable"
	openCodeStatusError      = "error"
	maxOpenCodeResponseBytes = 8 << 20
)

// Bridge-local DTOs matching the daemon's /v1/opencode-providers HTTP contract
// from commit 19a08e76 without importing or duplicating pkg/api/opencode.go.

type OpenCodeAuthMethod struct {
	Index int    `json:"index"`
	Type  string `json:"type"`
	Label string `json:"label"`
}

type OpenCodeModelSummary struct {
	ID              string `json:"id"`
	Name            string `json:"name"`
	ContextWindow   int    `json:"contextWindow"`
	MaxOutputTokens int    `json:"maxOutputTokens"`
	Reasoning       bool   `json:"reasoning"`
	ToolCall        bool   `json:"toolCall"`
}

type OpenCodeProvider struct {
	ID             string                 `json:"id"`
	PackageName    string                 `json:"packageName"`
	Version        string                 `json:"version"`
	Source         string                 `json:"source"`
	Trusted        bool                   `json:"trusted"`
	Enabled        bool                   `json:"enabled"`
	ProviderID     string                 `json:"providerId"`
	DisplayName    string                 `json:"displayName"`
	BaseURL        string                 `json:"baseUrl"`
	Models         []OpenCodeModelSummary `json:"models"`
	AuthMethods    []OpenCodeAuthMethod   `json:"authMethods"`
	HasUsage       bool                   `json:"hasUsage"`
	HasModelFilter bool                   `json:"hasModelFilter"`
	InstalledAt    string                 `json:"installedAt"`
	TrustedAt      string                 `json:"trustedAt"`
}

type OpenCodeAccountStatus struct {
	PlanID         string   `json:"planId"`
	ProviderID     string   `json:"providerId"`
	CredentialRef  string   `json:"credentialRef"`
	SignedIn       bool     `json:"signedIn"`
	AccountID      string   `json:"accountId,omitempty"`
	ExpiresAt      string   `json:"expiresAt,omitempty"`
	Expired        bool     `json:"expired"`
	EligibleModels []string `json:"eligibleModels"`
}

type OpenCodeInstallRequest struct {
	Source  string         `json:"source"`
	Trust   bool           `json:"trust"`
	Enable  *bool          `json:"enable,omitempty"`
	Options map[string]any `json:"options,omitempty"`
}

type OpenCodeAuthStartRequest struct {
	PlanID      string `json:"planId,omitempty"`
	MethodIndex int    `json:"methodIndex"`
}

type OpenCodeAuthStartResponse struct {
	SessionID    string `json:"sessionId"`
	ProviderID   string `json:"providerId"`
	PlanID       string `json:"planId,omitempty"`
	URL          string `json:"url"`
	Instructions string `json:"instructions,omitempty"`
	Method       string `json:"method"`
}

type OpenCodeAuthCompleteRequest struct {
	SessionID string `json:"sessionId"`
	PlanID    string `json:"planId,omitempty"`
	Input     string `json:"input,omitempty"`
}

type OpenCodeAuthCompleteResponse struct {
	ProviderID      string   `json:"providerId"`
	PlanID          string   `json:"planId,omitempty"`
	CredentialRef   string   `json:"credentialRef"`
	AccountID       string   `json:"accountId,omitempty"`
	ExpiresAt       string   `json:"expiresAt,omitempty"`
	EligibleModels  []string `json:"eligibleModels"`
	PlanProvisioned bool     `json:"planProvisioned"`
}

type OpenCodeModelsResponse struct {
	ProviderID string   `json:"providerId"`
	PlanID     string   `json:"planId,omitempty"`
	Models     []string `json:"models"`
}

type PluginsPayload struct {
	NativeAvailable   bool                    `json:"nativeAvailable"`
	NativeError       string                  `json:"nativeError,omitempty"`
	NativePlugins     []api.Plugin            `json:"nativePlugins"`
	OpenCodeAvailable bool                    `json:"openCodeAvailable"`
	OpenCodeStatus    string                  `json:"openCodeStatus"`
	OpenCodeError     string                  `json:"openCodeError,omitempty"`
	OpenCodeProviders []OpenCodeProvider      `json:"openCodeProviders"`
	AccountsAvailable bool                    `json:"accountsAvailable"`
	AccountsError     string                  `json:"accountsError,omitempty"`
	OpenCodeAccounts  []OpenCodeAccountStatus `json:"openCodeAccounts"`
}

type openCodeHTTPError struct {
	StatusCode int
	Code       string
	Message    string
}

func (e *openCodeHTTPError) Error() string {
	if e.Message != "" {
		return e.Message
	}
	return fmt.Sprintf("control API status %d", e.StatusCode)
}

func isOpenCodeUnavailable(err error) (status int, ok bool) {
	var httpErr *openCodeHTTPError
	if errors.As(err, &httpErr) && (httpErr.StatusCode == http.StatusNotFound || httpErr.StatusCode == http.StatusServiceUnavailable) {
		return httpErr.StatusCode, true
	}
	return 0, false
}

func openCodeUnavailableMessage(status int) string {
	if status == http.StatusNotFound {
		return "OpenCode compatibility is not supported by this daemon."
	}
	return "OpenCode compatibility is not configured on this daemon."
}

func openCodeProviderPath(id string) (string, error) {
	trimmed := strings.TrimSpace(id)
	if trimmed == "" {
		return "", errors.New("opencode provider id is required")
	}
	return openCodeProvidersPath + "/" + url.PathEscape(trimmed), nil
}

func normalizeOpenCodeProvider(p OpenCodeProvider) OpenCodeProvider {
	if p.Models == nil {
		p.Models = []OpenCodeModelSummary{}
	}
	if p.AuthMethods == nil {
		p.AuthMethods = []OpenCodeAuthMethod{}
	}
	return p
}

func normalizeOpenCodeAccount(a OpenCodeAccountStatus) OpenCodeAccountStatus {
	if a.EligibleModels == nil {
		a.EligibleModels = []string{}
	}
	return a
}

func (b *Bridge) baseContext() context.Context {
	if b.ctx != nil {
		return b.ctx
	}
	return context.Background()
}

func (b *Bridge) doOpenCodeJSON(ctx context.Context, method, path string, payload, out any, noTimeout bool) error {
	var body io.Reader
	if payload != nil {
		data, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		body = bytes.NewReader(data)
	}
	var (
		resp *http.Response
		err  error
	)
	if noTimeout {
		resp, err = b.client.DoWithoutTimeout(ctx, method, path, body)
	} else {
		resp, err = b.client.Do(ctx, method, path, body)
	}
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxOpenCodeResponseBytes))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var er api.ErrorResponse
		_ = json.Unmarshal(raw, &er)
		return &openCodeHTTPError{
			StatusCode: resp.StatusCode,
			Code:       er.Error.Code,
			Message:    strings.TrimSpace(er.Error.Message),
		}
	}
	if out == nil || len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	return json.Unmarshal(raw, out)
}

func (b *Bridge) registerAuthCancel(sessionID string, cancel context.CancelFunc) {
	b.authMu.Lock()
	defer b.authMu.Unlock()
	if b.authCancels == nil {
		b.authCancels = make(map[string]context.CancelFunc)
	}
	b.authCancels[sessionID] = cancel
}

func (b *Bridge) removeAuthCancel(sessionID string) {
	b.authMu.Lock()
	defer b.authMu.Unlock()
	delete(b.authCancels, sessionID)
}

func (b *Bridge) triggerAuthCancel(sessionID string) {
	b.authMu.Lock()
	cancel := b.authCancels[sessionID]
	delete(b.authCancels, sessionID)
	b.authMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (b *Bridge) ListPluginsSnapshot() (PluginsPayload, error) {
	ctx := b.baseContext()
	p := PluginsPayload{
		NativePlugins:     []api.Plugin{},
		OpenCodeStatus:    openCodeStatusError,
		OpenCodeProviders: []OpenCodeProvider{},
		OpenCodeAccounts:  []OpenCodeAccountStatus{},
	}

	var wg sync.WaitGroup
	wg.Go(func() {
		plugins, err := b.client.ListPlugins(ctx)
		if err != nil {
			p.NativeError = "Could not load native plugins."
			return
		}
		p.NativeAvailable = true
		if plugins != nil {
			p.NativePlugins = plugins
		}
	})
	wg.Go(func() {
		var out struct {
			Providers []OpenCodeProvider `json:"providers"`
		}
		if err := b.doOpenCodeJSON(ctx, http.MethodGet, openCodeProvidersPath, nil, &out, false); err != nil {
			if status, ok := isOpenCodeUnavailable(err); ok {
				p.OpenCodeStatus = openCodeStatusUnavail
				p.OpenCodeError = openCodeUnavailableMessage(status)
				return
			}
			p.OpenCodeStatus = openCodeStatusError
			p.OpenCodeError = "Could not load OpenCode-compatible plugins."
			return
		}
		p.OpenCodeAvailable = true
		p.OpenCodeStatus = openCodeStatusAvailable
		items := make([]OpenCodeProvider, len(out.Providers))
		for i, item := range out.Providers {
			items[i] = normalizeOpenCodeProvider(item)
		}
		p.OpenCodeProviders = items
	})
	wg.Go(func() {
		var out struct {
			Accounts []OpenCodeAccountStatus `json:"accounts"`
		}
		if err := b.doOpenCodeJSON(ctx, http.MethodGet, openCodeAccountsPath, nil, &out, false); err != nil {
			if _, ok := isOpenCodeUnavailable(err); ok {
				return
			}
			p.AccountsError = "Could not load OpenCode account status."
			return
		}
		p.AccountsAvailable = true
		items := make([]OpenCodeAccountStatus, len(out.Accounts))
		for i, item := range out.Accounts {
			items[i] = normalizeOpenCodeAccount(item)
		}
		p.OpenCodeAccounts = items
	})
	wg.Wait()
	return p, nil
}

func (b *Bridge) GetOpenCodeProvider(id string) (OpenCodeProvider, error) {
	path, err := openCodeProviderPath(id)
	if err != nil {
		return OpenCodeProvider{}, err
	}
	var out OpenCodeProvider
	if err := b.doOpenCodeJSON(b.baseContext(), http.MethodGet, path, nil, &out, false); err != nil {
		return OpenCodeProvider{}, err
	}
	return normalizeOpenCodeProvider(out), nil
}

func (b *Bridge) InstallOpenCodeProvider(req OpenCodeInstallRequest) (OpenCodeProvider, error) {
	req.Source = strings.TrimSpace(req.Source)
	if req.Source == "" {
		return OpenCodeProvider{}, errors.New("opencode provider source is required")
	}
	if !req.Trust {
		return OpenCodeProvider{}, errors.New("installing an OpenCode-compatible plugin requires explicit trust confirmation")
	}
	var out OpenCodeProvider
	if err := b.doOpenCodeJSON(b.baseContext(), http.MethodPost, openCodeProvidersPath, req, &out, false); err != nil {
		return OpenCodeProvider{}, err
	}
	return normalizeOpenCodeProvider(out), nil
}

func (b *Bridge) SetOpenCodeProviderEnabled(id string, enabled bool) error {
	path, err := openCodeProviderPath(id)
	if err != nil {
		return err
	}
	if enabled {
		path += "/enable"
	} else {
		path += "/disable"
	}
	return b.doOpenCodeJSON(b.baseContext(), http.MethodPost, path, nil, nil, false)
}

func (b *Bridge) UninstallOpenCodeProvider(id string) error {
	path, err := openCodeProviderPath(id)
	if err != nil {
		return err
	}
	return b.doOpenCodeJSON(b.baseContext(), http.MethodDelete, path, nil, nil, false)
}

func (b *Bridge) StartOpenCodeAuth(id string, req OpenCodeAuthStartRequest) (OpenCodeAuthStartResponse, error) {
	path, err := openCodeProviderPath(id)
	if err != nil {
		return OpenCodeAuthStartResponse{}, err
	}
	if req.MethodIndex < 0 {
		return OpenCodeAuthStartResponse{}, errors.New("methodIndex must not be negative")
	}
	var out OpenCodeAuthStartResponse
	if err := b.doOpenCodeJSON(b.baseContext(), http.MethodPost, path+"/auth/start", req, &out, false); err != nil {
		return OpenCodeAuthStartResponse{}, err
	}
	return out, nil
}

// CompleteOpenCodeAuth calls POST /v1/opencode-providers/{id}/auth/complete
// without the default client timeout because browser callback flows may wait
// minutes for the user to finish signing in.
func (b *Bridge) CompleteOpenCodeAuth(id string, req OpenCodeAuthCompleteRequest) (OpenCodeAuthCompleteResponse, error) {
	path, err := openCodeProviderPath(id)
	if err != nil {
		return OpenCodeAuthCompleteResponse{}, err
	}
	req.SessionID = strings.TrimSpace(req.SessionID)
	if req.SessionID == "" {
		return OpenCodeAuthCompleteResponse{}, errors.New("sessionId is required")
	}
	ctx, cancel := context.WithCancel(b.baseContext())
	b.registerAuthCancel(req.SessionID, cancel)
	defer func() {
		b.removeAuthCancel(req.SessionID)
		cancel()
	}()
	var out OpenCodeAuthCompleteResponse
	if err := b.doOpenCodeJSON(ctx, http.MethodPost, path+"/auth/complete", req, &out, true); err != nil {
		return OpenCodeAuthCompleteResponse{}, err
	}
	if out.EligibleModels == nil {
		out.EligibleModels = []string{}
	}
	return out, nil
}

func (b *Bridge) CancelOpenCodeAuth(id, sessionID string) error {
	path, err := openCodeProviderPath(id)
	if err != nil {
		return err
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return errors.New("sessionId is required")
	}
	b.triggerAuthCancel(sessionID)
	payload := struct {
		SessionID string `json:"sessionId"`
	}{SessionID: sessionID}
	return b.doOpenCodeJSON(b.baseContext(), http.MethodPost, path+"/auth/cancel", payload, nil, false)
}

func (b *Bridge) LogoutOpenCodeAuth(id, planID string) error {
	path, err := openCodeProviderPath(id)
	if err != nil {
		return err
	}
	payload := struct {
		PlanID string `json:"planId"`
	}{PlanID: strings.TrimSpace(planID)}
	return b.doOpenCodeJSON(b.baseContext(), http.MethodPost, path+"/auth/logout", payload, nil, false)
}

func (b *Bridge) GetOpenCodeModels(id, planID string, refresh bool) (OpenCodeModelsResponse, error) {
	path, err := openCodeProviderPath(id)
	if err != nil {
		return OpenCodeModelsResponse{}, err
	}
	q := url.Values{}
	if trimmed := strings.TrimSpace(planID); trimmed != "" {
		q.Set("plan", trimmed)
	}
	if refresh {
		q.Set("refresh", "true")
	}
	path += "/models"
	if enc := q.Encode(); enc != "" {
		path += "?" + enc
	}
	var out OpenCodeModelsResponse
	if err := b.doOpenCodeJSON(b.baseContext(), http.MethodGet, path, nil, &out, false); err != nil {
		return OpenCodeModelsResponse{}, err
	}
	if out.Models == nil {
		out.Models = []string{}
	}
	return out, nil
}

func (b *Bridge) ListOpenCodeAccounts() ([]OpenCodeAccountStatus, error) {
	var out struct {
		Accounts []OpenCodeAccountStatus `json:"accounts"`
	}
	if err := b.doOpenCodeJSON(b.baseContext(), http.MethodGet, openCodeAccountsPath, nil, &out, false); err != nil {
		return nil, err
	}
	items := make([]OpenCodeAccountStatus, len(out.Accounts))
	for i, item := range out.Accounts {
		items[i] = normalizeOpenCodeAccount(item)
	}
	return items, nil
}
