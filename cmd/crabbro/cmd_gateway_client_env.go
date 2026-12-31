package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/lidessen/crabbro/internal/shared"
)

func gatewayClientEnv(cfg *clientConfig, args []string) error {
	if err := rejectPlaintextFlag(args, "token", "the CRABBRO_GATEWAY_TOKEN environment variable; client-env emits a placeholder"); err != nil {
		return err
	}
	fs := flag.NewFlagSet("gateway client-env", flag.ContinueOnError)
	model := fs.String("model", "", "Gateway model target")
	base := fs.String("base-url", "", "Gateway base URL")
	asJSON := fs.Bool("json", false, "JSON output")
	if err := parseFlags(fs, reorderFlags(fs, args)); err != nil {
		return err
	}
	if fs.NArg() != 1 || (fs.Arg(0) != "claude" && fs.Arg(0) != "codex") {
		return usageError("usage.invalid_arguments", "usage: crabbro gateway client-env <claude|codex> [--model target] [--base-url url] [--json]", "The gateway token is never accepted on argv; set CRABBRO_GATEWAY_TOKEN in the environment and reference the emitted placeholder.")
	}
	if *base == "" {
		addr, err := discoverGatewayAddr(cfg)
		if err != nil {
			return err
		}
		*base = "http://" + addr
	}
	u, err := url.Parse(*base)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return usageErrorf("usage.invalid_value", "invalid gateway base URL")
	}
	*base = strings.TrimRight(*base, "/")
	const tokenPlaceholder = "$CRABBRO_GATEWAY_TOKEN"
	baseKey, tokenKey, modelKey := "ANTHROPIC_BASE_URL", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_MODEL"
	if fs.Arg(0) == "codex" {
		baseKey, tokenKey, modelKey = "OPENAI_BASE_URL", "OPENAI_API_KEY", "OPENAI_MODEL"
		if !strings.HasSuffix(u.Path, "/v1") && !strings.HasSuffix(strings.TrimRight(u.Path, "/"), "/v1") {
			*base += "/v1"
		}
	}
	values := map[string]string{baseKey: *base, tokenKey: tokenPlaceholder}
	if *model != "" {
		values[modelKey] = *model
	}
	if cfg.isJSON(*asJSON) {
		return json.NewEncoder(cmdStdout()).Encode(values)
	}
	fmt.Fprintf(cmdStdout(), "export %s=%s\n", baseKey, gatewayShellQuote(*base))
	fmt.Fprintf(cmdStdout(), "export %s=\"$CRABBRO_GATEWAY_TOKEN\"\n", tokenKey)
	if *model != "" {
		fmt.Fprintf(cmdStdout(), "export %s=%s\n", modelKey, gatewayShellQuote(*model))
	}
	return nil
}

func gatewayShellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'"
}

// discoverGatewayAddr pins legacy follow-up requests to the transport that
// answered the status request, so they cannot discover a different daemon.
func discoverGatewayAddr(cfg *clientConfig) (string, error) {
	selected := *cfg
	selected.UDSExplicit = true
	resp, err := doRequest(&selected, http.MethodGet, "/v1/status", nil)
	if err != nil && !cfg.UDSExplicit && cfg.TCP != "" {
		selected.UDS = ""
		selected.UDSExplicit = false
		resp, err = doRequest(&selected, http.MethodGet, "/v1/status", nil)
	}
	if err != nil {
		if cfg.UDSExplicit {
			return "", fmt.Errorf("gateway discovery: %w", err)
		}
		return shared.DefaultGatewayAddr, nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("gateway discovery: status returned %s", resp.Status)
	}
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", fmt.Errorf("gateway discovery: %w", err)
	}
	var status struct {
		GatewayEnabled *bool  `json:"gatewayEnabled"`
		GatewayAddr    string `json:"gatewayAddr"`
	}
	if err := json.Unmarshal(raw, &status); err != nil {
		return "", fmt.Errorf("gateway discovery: %w", err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return "", fmt.Errorf("gateway discovery: invalid status response")
	}
	_, present := fields["gatewayEnabled"]
	if present && status.GatewayEnabled == nil {
		return "", fmt.Errorf("gateway discovery: invalid gatewayEnabled")
	}
	addr := status.GatewayAddr
	if !present {
		raw, err := gatewayFetch(&selected, http.MethodGet, "/v1/gateway/status", nil)
		if err != nil {
			return "", fmt.Errorf("gateway discovery: %w", err)
		}
		var legacy shared.GatewayStatusResponse
		if err := json.Unmarshal(raw, &legacy); err != nil {
			return "", fmt.Errorf("gateway discovery: %w", err)
		}
		if !legacy.Enabled {
			return "", fmt.Errorf("gateway is disabled")
		}
		addr = legacy.ListenAddr
	} else if !*status.GatewayEnabled {
		return "", fmt.Errorf("gateway is disabled")
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return "", fmt.Errorf("gateway discovery: invalid gateway address %q", addr)
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 {
		return "", fmt.Errorf("gateway discovery: invalid gateway address %q", addr)
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	return net.JoinHostPort(host, port), nil
}
