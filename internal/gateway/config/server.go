package config

import (
	"bytes"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v4"

	"github.com/lidessen/crabbro/internal/gateway/reqattr"
)

// ServerConfigFile is the optional declarative gateway listener configuration
// located under the gateway root directory (e.g. ~/.crabbro/gateway/server.yaml).
// It intentionally contains no secrets; authentication credentials live in
// usage.db (hashed named tokens) or ~/.crabbro/gateway.token (mode 0600).
const ServerConfigFile = "server.yaml"

// ServerConfig persists gateway listener settings across daemon restarts.
type ServerConfig struct {
	Version        int      `yaml:"version" json:"version"`
	ListenAddr     string   `yaml:"listenAddr,omitempty" json:"listenAddr,omitempty"`
	TrustedProxies []string `yaml:"trustedProxies,omitempty" json:"trustedProxies,omitempty"`
}

// ValidateServerConfig validates listener address and trusted proxy CIDRs.
func ValidateServerConfig(cfg ServerConfig) error {
	if cfg.Version != 0 && cfg.Version != 1 {
		return fmt.Errorf("unsupported %s version %d (expected 1)", ServerConfigFile, cfg.Version)
	}
	addr := strings.TrimSpace(cfg.ListenAddr)
	if addr != "" && !strings.EqualFold(addr, "off") && !strings.EqualFold(addr, "disabled") {
		_, port, err := net.SplitHostPort(addr)
		if err != nil {
			return fmt.Errorf("invalid listenAddr %q: %w", addr, err)
		}
		n, err := strconv.Atoi(port)
		if err != nil || n < 0 || n > 65535 {
			return fmt.Errorf("invalid listenAddr port %q", port)
		}
	}
	if _, err := reqattr.ParseTrustedProxies(cfg.TrustedProxies); err != nil {
		return fmt.Errorf("invalid trustedProxies: %w", err)
	}
	return nil
}

// LoadServerConfig reads ~/.crabbro/gateway/server.yaml when present.
// A missing file returns (ServerConfig{Version: 1}, false, nil).
func LoadServerConfig(gatewayRoot string) (ServerConfig, bool, error) {
	if strings.TrimSpace(gatewayRoot) == "" {
		return ServerConfig{Version: 1}, false, nil
	}
	path := filepath.Join(gatewayRoot, ServerConfigFile)
	info, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return ServerConfig{Version: 1}, false, nil
		}
		return ServerConfig{}, false, fmt.Errorf("stat %s: %w", ServerConfigFile, err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return ServerConfig{}, false, fmt.Errorf("%s must be a regular file", ServerConfigFile)
	}
	if info.Size() > 64*1024 {
		return ServerConfig{}, false, fmt.Errorf("%s exceeds 64 KiB", ServerConfigFile)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return ServerConfig{}, false, fmt.Errorf("read %s: %w", ServerConfigFile, err)
	}
	var cfg ServerConfig
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&cfg); err != nil {
		return ServerConfig{}, false, fmt.Errorf("parse %s: %w", ServerConfigFile, err)
	}
	if cfg.Version == 0 {
		cfg.Version = 1
	}
	cfg.ListenAddr = strings.TrimSpace(cfg.ListenAddr)
	if err := ValidateServerConfig(cfg); err != nil {
		return ServerConfig{}, false, err
	}
	return cfg, true, nil
}

// SaveServerConfig atomically writes ~/.crabbro/gateway/server.yaml with mode 0600.
func SaveServerConfig(gatewayRoot string, cfg ServerConfig) error {
	if strings.TrimSpace(gatewayRoot) == "" {
		return fmt.Errorf("gateway root directory is required")
	}
	cfg.Version = 1
	cfg.ListenAddr = strings.TrimSpace(cfg.ListenAddr)
	if err := ValidateServerConfig(cfg); err != nil {
		return err
	}
	if err := os.MkdirAll(gatewayRoot, 0o700); err != nil {
		return err
	}
	data, err := yaml.Marshal(&cfg)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(gatewayRoot, ".server.yaml.tmp-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, filepath.Join(gatewayRoot, ServerConfigFile)); err != nil {
		return err
	}
	cleanup = false
	return nil
}
