package client

import (
	"context"
	"net/url"

	"github.com/lidessen/crabbro/pkg/api"
)

// ListUnifiedPlugins is GET /v1/plugins, optionally filtered by interface
// ("all", "native", or "opencode"). It returns both the backward-compatible
// native plugins array and the canonical unified items list.
func (c *Client) ListUnifiedPlugins(ctx context.Context, interfaceFilter string) (api.UnifiedPluginsResponse, error) {
	path := "/v1/plugins"
	if interfaceFilter != "" {
		q := url.Values{}
		q.Set("interface", interfaceFilter)
		path += "?" + q.Encode()
	}
	var out api.UnifiedPluginsResponse
	err := c.getJSON(ctx, path, &out)
	if out.Plugins == nil {
		out.Plugins = []api.Plugin{}
	}
	if out.Items == nil {
		out.Items = []api.UnifiedPluginJSON{}
	}
	return out, err
}
