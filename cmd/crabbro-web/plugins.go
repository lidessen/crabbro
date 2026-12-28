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

// Canonical DTO aliases backed by pkg/api/opencode.go so daemon, CLI, and
// desktop share one wire contract without duplicating structs.

type OpenCodeAuthMethod = api.OpenCodeAuthMethodJSON
type OpenCodeModelSummary = api.OpenCodeModelSummaryJSON
type OpenCodeProvider = api.OpenCodeProviderJSON
type OpenCodeAccountStatus = api.OpenCodeAccountStatusJSON
type OpenCodeInstallRequest = api.OpenCodeInstallRequest
type OpenCodeAuthStartRequest = api.OpenCodeAuthStartRequest
type OpenCodeAuthStartResponse = api.OpenCodeAuthStartResponse
type OpenCodeAuthCompleteRequest = api.OpenCodeAuthCompleteRequest
type OpenCodeAuthCompleteResponse = api.OpenCodeAuthCompleteResponse
type OpenCodeModelsResponse = api.OpenCodeModelsResponse

// UnifiedPluginSourceDTO decodes the optional unified source descriptor
// returned by GET /v1/plugins items[].source.
type UnifiedPluginSourceDTO struct {
	Kind  string `json:"kind"`
	Label string `json:"label"`
	Raw   string `json:"raw"`
}

// UnifiedPluginTrustDTO decodes the optional unified trust descriptor
// returned by GET /v1/plugins items[].trust.
type UnifiedPluginTrustDTO struct {
	Status                string `json:"status"`
	Label                 string `json:"label"`
	Detail                string `json:"detail"`
	ExplicitTrustRequired bool   `json:"explicitTrustRequired"`
	Trusted               bool   `json:"trusted"`
	TrustedAt             string `json:"trustedAt,omitempty"`
}

// UnifiedPluginAccessDTO decodes the optional unified access descriptor
// returned by GET /v1/plugins items[].access.
type UnifiedPluginAccessDTO struct {
	Summary              string   `json:"summary"`
	Permissions          []string `json:"permissions"`
	AccountAccess        string   `json:"accountAccess"`
	RequestContentAccess string   `json:"requestContentAccess"`
	NetworkAccess        string   `json:"networkAccess"`
}

// UnifiedPluginItemDTO decodes one entry from GET /v1/plugins items[] when
// talking to a daemon with unified plugin reporting enabled.
type UnifiedPluginItemDTO struct {
	Key            string                 `json:"key"`
	ID             string                 `json:"id"`
	Name           string                 `json:"name"`
	Subtitle       string                 `json:"subtitle"`
	Version        string                 `json:"version"`
	Enabled        bool                   `json:"enabled"`
	Interface      string                 `json:"interface"`
	InterfaceLabel string                 `json:"interfaceLabel"`
	Source         UnifiedPluginSourceDTO `json:"source"`
	Trust          UnifiedPluginTrustDTO  `json:"trust"`
	Access         UnifiedPluginAccessDTO `json:"access"`
	Native         *api.Plugin            `json:"native,omitempty"`
	OpenCode       *OpenCodeProvider      `json:"opencode,omitempty"`
}

type PluginsPayload struct {
	NativeAvailable   bool                    `json:"nativeAvailable"`
	NativeError       string                  `json:"nativeError,omitempty"`
	NativePlugins     []api.Plugin            `json:"nativePlugins"`
	UnifiedItems      []UnifiedPluginItemDTO  `json:"unifiedItems,omitempty"`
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

func normalizeUnifiedPluginItem(item UnifiedPluginItemDTO) UnifiedPluginItemDTO {
	if item.Access.Permissions == nil {
		item.Access.Permissions = []string{}
	}
	if item.OpenCode != nil {
		oc := normalizeOpenCodeProvider(*item.OpenCode)
		item.OpenCode = &oc
	}
	return item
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
		var out struct {
			Plugins []api.Plugin           `json:"plugins"`
			Items   []UnifiedPluginItemDTO `json:"items"`
		}
		if err := b.doOpenCodeJSON(ctx, http.MethodGet, "/v1/plugins", nil, &out, false); err != nil {
			p.NativeError = "Could not load native plugins."
			return
		}
		p.NativeAvailable = true
		if out.Plugins != nil {
			p.NativePlugins = out.Plugins
		}
		if out.Items != nil {
			items := make([]UnifiedPluginItemDTO, len(out.Items))
			for i, item := range out.Items {
				items[i] = normalizeUnifiedPluginItem(item)
			}
			p.UnifiedItems = items
			if out.Plugins == nil {
				for _, item := range items {
					if item.Native != nil {
						p.NativePlugins = append(p.NativePlugins, *item.Native)
					}
				}
			}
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
			p.OpenCodeError = "Could not load OpenCode compatible plugins."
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
		return OpenCodeProvider{}, errors.New("installing an OpenCode compatible plugin requires explicit trust confirmation")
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
	payload := api.OpenCodeAuthCancelRequest{SessionID: sessionID}
	return b.doOpenCodeJSON(b.baseContext(), http.MethodPost, path+"/auth/cancel", payload, nil, false)
}

func (b *Bridge) LogoutOpenCodeAuth(id, planID string) error {
	path, err := openCodeProviderPath(id)
	if err != nil {
		return err
	}
	payload := api.OpenCodeAuthLogoutRequest{PlanID: strings.TrimSpace(planID)}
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
