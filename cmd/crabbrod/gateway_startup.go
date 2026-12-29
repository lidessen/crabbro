package main

import (
	"flag"
	"fmt"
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
		tok, err := loadOptionalGatewayToken(filepath.Join(homeDir, gatewayTokenFile))
		if err != nil {
			return gatewayStartupConfig{}, err
		}
		out.Token = tok
	}
	return out, nil
}

func loadOptionalGatewayToken(path string) (string, error) {
	if strings.TrimSpace(path) == "" {
		return "", nil
	}
	info, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", fmt.Errorf("stat %s: %w", gatewayTokenFile, err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return "", fmt.Errorf("%s must be a regular file", gatewayTokenFile)
	}
	if info.Size() > 4096 {
		return "", fmt.Errorf("%s exceeds 4096 bytes", gatewayTokenFile)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read %s: %w", gatewayTokenFile, err)
	}
	return strings.TrimSpace(string(raw)), nil
}
