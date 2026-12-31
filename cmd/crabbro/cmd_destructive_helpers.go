package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/lidessen/crabbro/pkg/api"
)

// httpJSONAny decodes a JSON response body into a generic value for use in
// success envelopes, falling back to the trimmed string when it is not JSON.
func httpJSONAny(raw []byte) any {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return nil
	}
	var v any
	if err := json.Unmarshal([]byte(trimmed), &v); err == nil {
		return v
	}
	return trimmed
}

func readHTTPResponse(resp *http.Response) ([]byte, error) {
	defer resp.Body.Close()
	return io.ReadAll(resp.Body)
}

func validateRuleTarget(ctx context.Context, cfg *clientConfig, id string) error {
	resp, err := doRequestContext(ctx, cfg, http.MethodGet, "/v1/rules/"+url.PathEscape(id), nil)
	if err != nil {
		return err
	}
	raw, readErr := readHTTPResponse(resp)
	if readErr != nil {
		return readErr
	}
	if resp.StatusCode == http.StatusNotFound {
		return fmt.Errorf("rule %q not found", id)
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("API error: %s", strings.TrimSpace(string(raw)))
	}
	return nil
}

func validateFixtureTarget(ctx context.Context, cfg *clientConfig, name string) error {
	resp, err := doRequestContext(ctx, cfg, http.MethodGet, "/v1/fixtures/"+url.PathEscape(name), nil)
	if err != nil {
		return err
	}
	raw, readErr := readHTTPResponse(resp)
	if readErr != nil {
		return readErr
	}
	if resp.StatusCode == http.StatusNotFound {
		return fmt.Errorf("fixture %q not found", name)
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("API error: %s", strings.TrimSpace(string(raw)))
	}
	return nil
}

func validateSecretTarget(ctx context.Context, cfg *clientConfig, name string) error {
	resp, err := doRequestContext(ctx, cfg, http.MethodGet, "/v1/secrets", nil)
	if err != nil {
		return err
	}
	raw, readErr := readHTTPResponse(resp)
	if readErr != nil {
		return readErr
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("API error: %s", strings.TrimSpace(string(raw)))
	}
	var list api.SecretListResponse
	if err := json.Unmarshal(raw, &list); err != nil {
		return fmt.Errorf("decode secrets response: %w", err)
	}
	for _, secret := range list.Secrets {
		if secret.Name == name {
			return nil
		}
	}
	return fmt.Errorf("secret %q not found", name)
}

func validateGatewayTokenTarget(ctx context.Context, cfg *clientConfig, id string) error {
	resp, err := doRequestContext(ctx, cfg, http.MethodGet, "/v1/gateway/tokens/"+url.PathEscape(id), nil)
	if err != nil {
		return err
	}
	raw, readErr := readHTTPResponse(resp)
	if readErr != nil {
		return readErr
	}
	if resp.StatusCode == http.StatusNotFound {
		return fmt.Errorf("gateway token %q not found", id)
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("API error: %s", strings.TrimSpace(string(raw)))
	}
	return nil
}

func validateHistoryTarget(ctx context.Context, cfg *clientConfig) error {
	resp, err := doRequestContext(ctx, cfg, http.MethodGet, "/v1/history", nil)
	if err != nil {
		return err
	}
	raw, readErr := readHTTPResponse(resp)
	if readErr != nil {
		return readErr
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("API error: %s", strings.TrimSpace(string(raw)))
	}
	var status struct {
		Enabled bool `json:"enabled"`
	}
	if err := json.Unmarshal(raw, &status); err != nil {
		return fmt.Errorf("decode history status: %w", err)
	}
	if !status.Enabled {
		return fmt.Errorf("history is not enabled")
	}
	return nil
}

func validatePluginInstanceTarget(ctx context.Context, cfg *clientConfig, pluginID, instance string) error {
	resp, err := doRequestContext(ctx, cfg, http.MethodGet, "/v1/plugins/"+url.PathEscape(pluginID)+"/instances", nil)
	if err != nil {
		return err
	}
	raw, readErr := readHTTPResponse(resp)
	if readErr != nil {
		return readErr
	}
	if resp.StatusCode == http.StatusNotFound {
		return fmt.Errorf("plugin %q not found", pluginID)
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("API error: %s", strings.TrimSpace(string(raw)))
	}
	var list struct {
		Instances []struct {
			Name    string `json:"name"`
			Enabled bool   `json:"enabled"`
		} `json:"instances"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		return fmt.Errorf("decode plugin instances response: %w", err)
	}
	for _, inst := range list.Instances {
		if inst.Name == instance {
			return nil
		}
	}
	return fmt.Errorf("plugin %q instance %q not found", pluginID, instance)
}
