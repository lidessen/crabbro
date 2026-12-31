package main

import (
	"errors"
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

func plaintextGatewayTokenError() error {
	return fmt.Errorf("plaintext --gateway-token is rejected because credentials in argv are visible to other processes; use --gateway-token-file <path> or the CRABBRO_GATEWAY_TOKEN environment variable")
}

// rejectPlaintextGatewayTokenArgs scans raw arguments before flag parsing so a
// plaintext token is rejected with an actionable error and never echoed.
func rejectPlaintextGatewayTokenArgs(args []string) error {
	for _, arg := range args {
		if arg == "--" {
			break
		}
		if arg == "--gateway-token" || arg == "-gateway-token" ||
			strings.HasPrefix(arg, "--gateway-token=") || strings.HasPrefix(arg, "-gateway-token=") {
			return plaintextGatewayTokenError()
		}
	}
	return nil
}

func loadGatewayTokenFile(path string) (string, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return "", fmt.Errorf("--gateway-token-file requires a path")
	}
	tok, err := shared.ReadCredentialFile(expandDaemonPath(path), "gateway token file", 4096)
	if err != nil {
		return "", fmt.Errorf("--gateway-token-file: %w", err)
	}
	if tok == "" {
		return "", fmt.Errorf("--gateway-token-file: gateway token file %s is empty", path)
	}
	return tok, nil
}

// resolveGatewayStartup merges ~/.crabbro/gateway/server.yaml (and optional
// ~/.crabbro/gateway.token) with explicit CLI flags. Explicit flags always win.
// Plaintext --gateway-token is rejected; use --gateway-token-file or
// CRABBRO_GATEWAY_TOKEN instead.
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

	plaintextToken := false
	tokenFileExplicit := false
	tokenFileValue := ""
	if flags != nil {
		flags.Visit(func(f *flag.Flag) {
			switch f.Name {
			case "gateway-addr":
				out.Addr = strings.TrimSpace(addrFlag)
			case "gateway-token":
				plaintextToken = true
			case "gateway-token-file":
				tokenFileExplicit = true
				tokenFileValue = f.Value.String()
			case "gateway-trusted-proxies":
				out.TrustedProxies = splitGatewayList(trustedProxiesFlag)
			}
		})
	}
	if plaintextToken || strings.TrimSpace(tokenFlag) != "" {
		return gatewayStartupConfig{}, plaintextGatewayTokenError()
	}

	if tokenFileExplicit {
		tok, err := loadGatewayTokenFile(tokenFileValue)
		if err != nil {
			return gatewayStartupConfig{}, err
		}
		out.Token = tok
	} else if env := strings.TrimSpace(os.Getenv("CRABBRO_GATEWAY_TOKEN")); env != "" {
		out.Token = env
	} else {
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
	tok, err := shared.ReadCredentialFile(path, "gateway token file", 4096)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		return "", err
	}
	return tok, nil
}
