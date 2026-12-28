package client

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/url"

	"github.com/lidessen/crabbro/pkg/api"
)

func openCodeProviderPath(id string) string {
	return "/v1/opencode-providers/" + url.PathEscape(id)
}

// ListOpenCodeProviders is GET /v1/opencode-providers.
func (c *Client) ListOpenCodeProviders(ctx context.Context) ([]api.OpenCodeProviderJSON, error) {
	var out api.OpenCodeProviderListResponse
	err := c.getJSON(ctx, "/v1/opencode-providers", &out)
	if out.Providers == nil {
		out.Providers = []api.OpenCodeProviderJSON{}
	}
	return out.Providers, err
}

// GetOpenCodeProvider is GET /v1/opencode-providers/{id}.
func (c *Client) GetOpenCodeProvider(ctx context.Context, id string) (api.OpenCodeProviderJSON, error) {
	var out api.OpenCodeProviderJSON
	err := c.getJSON(ctx, openCodeProviderPath(id), &out)
	return out, err
}

// InstallOpenCodeProvider is POST /v1/opencode-providers.
func (c *Client) InstallOpenCodeProvider(ctx context.Context, req api.OpenCodeInstallRequest) (api.OpenCodeProviderJSON, error) {
	var out api.OpenCodeProviderJSON
	err := c.postJSON(ctx, "/v1/opencode-providers", req, &out)
	return out, err
}

// EnableOpenCodeProvider is POST /v1/opencode-providers/{id}/enable.
func (c *Client) EnableOpenCodeProvider(ctx context.Context, id string) error {
	return c.postJSON(ctx, openCodeProviderPath(id)+"/enable", nil, nil)
}

// DisableOpenCodeProvider is POST /v1/opencode-providers/{id}/disable.
func (c *Client) DisableOpenCodeProvider(ctx context.Context, id string) error {
	return c.postJSON(ctx, openCodeProviderPath(id)+"/disable", nil, nil)
}

// UninstallOpenCodeProvider is DELETE /v1/opencode-providers/{id}.
func (c *Client) UninstallOpenCodeProvider(ctx context.Context, id string) error {
	return c.methodJSON(ctx, http.MethodDelete, openCodeProviderPath(id), nil, nil)
}

// StartOpenCodeAuth is POST /v1/opencode-providers/{id}/auth/start.
func (c *Client) StartOpenCodeAuth(ctx context.Context, id string, req api.OpenCodeAuthStartRequest) (api.OpenCodeAuthStartResponse, error) {
	var out api.OpenCodeAuthStartResponse
	err := c.postJSON(ctx, openCodeProviderPath(id)+"/auth/start", req, &out)
	return out, err
}

// CompleteOpenCodeAuth is POST /v1/opencode-providers/{id}/auth/complete.
// Browser-based logins may wait minutes for the user, so this call respects the
// caller's context without imposing the client's default request timeout.
func (c *Client) CompleteOpenCodeAuth(ctx context.Context, id string, req api.OpenCodeAuthCompleteRequest) (api.OpenCodeAuthCompleteResponse, error) {
	var out api.OpenCodeAuthCompleteResponse
	payload, err := json.Marshal(req)
	if err != nil {
		return out, err
	}
	resp, err := c.DoWithoutTimeout(ctx, http.MethodPost, openCodeProviderPath(id)+"/auth/complete", bytes.NewReader(payload))
	if err != nil {
		return out, err
	}
	defer resp.Body.Close()
	err = decode(resp, &out)
	if out.EligibleModels == nil {
		out.EligibleModels = []string{}
	}
	return out, err
}

// CancelOpenCodeAuth is POST /v1/opencode-providers/{id}/auth/cancel.
func (c *Client) CancelOpenCodeAuth(ctx context.Context, id string, req api.OpenCodeAuthCancelRequest) error {
	return c.postJSON(ctx, openCodeProviderPath(id)+"/auth/cancel", req, nil)
}

// LogoutOpenCodeAuth is POST /v1/opencode-providers/{id}/auth/logout.
func (c *Client) LogoutOpenCodeAuth(ctx context.Context, id string, req api.OpenCodeAuthLogoutRequest) error {
	return c.postJSON(ctx, openCodeProviderPath(id)+"/auth/logout", req, nil)
}

// GetOpenCodeModels is GET /v1/opencode-providers/{id}/models.
func (c *Client) GetOpenCodeModels(ctx context.Context, id, planID string, refresh bool) (api.OpenCodeModelsResponse, error) {
	q := url.Values{}
	if planID != "" {
		q.Set("plan", planID)
	}
	if refresh {
		q.Set("refresh", "true")
	}
	path := openCodeProviderPath(id) + "/models"
	if enc := q.Encode(); enc != "" {
		path += "?" + enc
	}
	var out api.OpenCodeModelsResponse
	err := c.getJSON(ctx, path, &out)
	if out.Models == nil {
		out.Models = []string{}
	}
	return out, err
}

// ListOpenCodeAccounts is GET /v1/opencode-providers/accounts.
func (c *Client) ListOpenCodeAccounts(ctx context.Context) ([]api.OpenCodeAccountStatusJSON, error) {
	var out api.OpenCodeAccountListResponse
	err := c.getJSON(ctx, "/v1/opencode-providers/accounts", &out)
	if out.Accounts == nil {
		out.Accounts = []api.OpenCodeAccountStatusJSON{}
	}
	return out.Accounts, err
}
