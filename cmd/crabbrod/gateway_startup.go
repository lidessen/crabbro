package main

import (
	"errors"
	"flag"
	"os"
	"path/filepath"
	"strings"

	"github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/shared"
)

const gatewayTokenFile = "gateway.token"

type gatewayStartupConfig struct {
	Addr           string
	Token          string
	TrustedProxies []string
	FromFile       bool
}

// resolveGatewayStartup merges ~/.crabbro/gateway/server.yaml (and optional
// ~/.crabbro/gateway.token) with explicit CLI flags. Explicit flags always win.
func resolveGatewayStartup(flags *flag.FlagSet, homeDir, gatewayRoot, addrFlag, tokenFlag, trustedProxiesFlag string) (gatewayStartupConfig, error) {
	saved, exists, err := config.LoadServerConfig(gatewayRoot)
	if err != nil {
		return gatewayStartupConfig{}, err
	}

	out := gatewayStartupConfig{
		Addr:           saved.ListenAddr,
		TrustedProxies: append([]string(nil), saved.TrustedProxies...),
		FromFile:       exists,
	}
	if out.Addr == "" {
		out.Addr = shared.DefaultGatewayAddr
	}

	tokenExplicit := false
	if flags != nil {
		flags.Visit(func(f *flag.Flag) {
			switch f.Name {
			case "gateway-addr":
				out.Addr = strings.TrimSpace(addrFlag)
			case "gateway-token":
				out.Token = strings.TrimSpace(tokenFlag)
				tokenExplicit = true
			case "gateway-trusted-proxies":
				out.TrustedProxies = splitGatewayList(trustedProxiesFlag)
			}
		})
	}

	if !tokenExplicit {
		if env := strings.TrimSpace(os.Getenv("CRABBRO_GATEWAY_TOKEN")); env != "" {
			out.Token = env
		} else {
			tok, err := loadOptionalGatewayToken(filepath.Join(homeDir, gatewayTokenFile))
			if err != nil {
				return gatewayStartupConfig{}, err
			}
			out.Token = tok
		}
	}
	return out, nil
}

func loadOptionalGatewayToken(path string) (string, error) {
	if strings.TrimSpace(path) == "" {
		return "", nil
	}
	tok, err := shared.ReadCredentialFile(path, "gateway token file", 4096)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		return "", err
	}
	return tok, nil
}
