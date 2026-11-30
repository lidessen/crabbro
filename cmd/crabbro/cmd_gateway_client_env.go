package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"

	"github.com/lidessen/crabbro/internal/shared"
)

func gatewayClientEnv(cfg *clientConfig, args []string) error {
	fs := flag.NewFlagSet("gateway client-env", flag.ContinueOnError)
	model := fs.String("model", "", "Gateway model target")
	base := fs.String("base-url", "", "Gateway base URL")
	token := fs.String("token", "", "Gateway token")
	asJSON := fs.Bool("json", false, "JSON output")
	if err := fs.Parse(reorderFlags(fs, args)); err != nil {
		return err
	}
	if fs.NArg() != 1 || (fs.Arg(0) != "claude" && fs.Arg(0) != "codex") {
		return fmt.Errorf("usage: crabbro gateway client-env <claude|codex> [--model target] [--base-url url] [--token token] [--json]")
	}
	if *base == "" {
		addr := shared.DefaultGatewayAddr
		if raw, err := gatewayFetch(cfg, http.MethodGet, "/v1/gateway/status", nil); err == nil {
			var status shared.GatewayStatusResponse
			if json.Unmarshal(raw, &status) == nil && status.ListenAddr != "" {
				addr = status.ListenAddr
			}
		}
		if host, port, err := net.SplitHostPort(addr); err == nil && (host == "" || host == "0.0.0.0" || host == "::") {
			addr = net.JoinHostPort("127.0.0.1", port)
		}
		*base = "http://" + addr
	}
	u, err := url.Parse(*base)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("invalid gateway base URL")
	}
	*base = strings.TrimRight(*base, "/")
	placeholder := *token == ""
	if placeholder {
		*token = "$CRABBRO_GATEWAY_TOKEN"
	}
	baseKey, tokenKey, modelKey := "ANTHROPIC_BASE_URL", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_MODEL"
	if fs.Arg(0) == "codex" {
		baseKey, tokenKey, modelKey = "OPENAI_BASE_URL", "OPENAI_API_KEY", "OPENAI_MODEL"
		if !strings.HasSuffix(u.Path, "/v1") && !strings.HasSuffix(strings.TrimRight(u.Path, "/"), "/v1") {
			*base += "/v1"
		}
	}
	values := map[string]string{baseKey: *base, tokenKey: *token}
	if *model != "" {
		values[modelKey] = *model
	}
	if *asJSON {
		return json.NewEncoder(os.Stdout).Encode(values)
	}
	fmt.Printf("export %s=%s\n", baseKey, gatewayShellQuote(*base))
	if placeholder {
		fmt.Printf("export %s=\"$CRABBRO_GATEWAY_TOKEN\"\n", tokenKey)
	} else {
		fmt.Printf("export %s=%s\n", tokenKey, gatewayShellQuote(*token))
	}
	if *model != "" {
		fmt.Printf("export %s=%s\n", modelKey, gatewayShellQuote(*model))
	}
	return nil
}

func gatewayShellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'"
}
