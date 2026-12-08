// Package claudecfg configures Claude Code from a local Crabbro client.
package claudecfg

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/lidessen/crabbro/internal/mitm"
	"github.com/lidessen/crabbro/pkg/client"
	"go.yaml.in/yaml/v4"
)

const workerModel = "crabbro-worker"

// Setup applies Claude Code settings and enables interception for Anthropic.
func Setup(ctx context.Context, c *client.Client) error {
	const host = "api.anthropic.com"
	status, err := c.Status(ctx)
	if err != nil {
		return err
	}
	policy, err := c.CAStatus(ctx)
	if err != nil {
		return err
	}
	for _, pattern := range policy.DenyPatterns {
		if mitm.HostMatches(host, pattern) {
			return errors.New("MITM denylist blocks api.anthropic.com")
		}
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	stateDir := filepath.Join(home, ".crabbro")
	saved, err := mitm.LoadStartupPolicy(stateDir)
	if err != nil {
		return err
	}
	for _, pattern := range saved.Deny {
		if mitm.HostMatches(host, pattern) {
			return errors.New("saved MITM denylist blocks api.anthropic.com")
		}
	}
	saved.Version = 1
	saved.Enabled = true
	if !allowsHost(saved.Allow, host) {
		saved.Allow = append(saved.Allow, host)
	}
	data, err := yaml.Marshal(saved)
	if err != nil {
		return err
	}
	advisor, err := configuredAdvisor(ctx, c)
	if err != nil {
		return err
	}
	if err := apply(home, status.ProxyAddr, advisor); err != nil {
		return err
	}
	if err := writeConfig(filepath.Join(stateDir, "mitm.yaml"), data); err != nil {
		return fmt.Errorf("Claude Code files saved; save MITM policy: %w", err)
	}
	if !allowsHost(policy.AllowPatterns, host) {
		if err := c.AddMITMAllowedHost(ctx, host); err != nil {
			return fmt.Errorf("Claude Code files saved; add MITM host: %w", err)
		}
	}
	if !policy.Enabled {
		if err := c.SetMITMEnabled(ctx, true); err != nil {
			return fmt.Errorf("Claude Code files saved; enable MITM: %w", err)
		}
	}
	return nil
}

// Uninstall removes Claude Code integration without changing daemon MITM settings.
func Uninstall(ctx context.Context, c *client.Client) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	var proxyAddr string
	if c != nil {
		if status, err := c.Status(ctx); err == nil {
			proxyAddr = status.ProxyAddr
		}
	}
	return uninstall(home, proxyAddr)
}

func uninstall(home, proxyAddr string) error {
	bundlePath := filepath.Join(home, ".crabbro", "claude-offload-ca.pem")
	if err := os.Remove(bundlePath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	configPath := filepath.Join(home, ".claude", "settings.json")
	data, err := os.ReadFile(configPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var settings map[string]json.RawMessage
	if json.Unmarshal(data, &settings) != nil || settings == nil {
		return errors.New("Claude Code settings must be a JSON object")
	}
	if raw, ok := settings["env"]; ok {
		var env map[string]json.RawMessage
		if json.Unmarshal(raw, &env) != nil || env == nil {
			return errors.New("Claude Code settings env must be a JSON object")
		}
		var bundle string
		_ = json.Unmarshal(env["NODE_EXTRA_CA_CERTS"], &bundle)
		if strings.HasPrefix(bundle, "~/") {
			bundle = filepath.Join(home, bundle[2:])
		}
		bundleMatches := bundle == bundlePath
		if bundleMatches {
			delete(env, "NODE_EXTRA_CA_CERTS")
		}
		expected, _ := loopbackProxyURL(proxyAddr)
		removedProxy := false
		for _, key := range []string{"HTTPS_PROXY", "https_proxy"} {
			var value string
			if json.Unmarshal(env[key], &value) != nil {
				continue
			}
			parsed, err := url.Parse(value)
			loopback := false
			if err == nil && parsed.Scheme == "http" && parsed.User == nil && parsed.Path == "" && parsed.RawQuery == "" && parsed.Fragment == "" {
				_, err = loopbackProxyURL(parsed.Host)
				loopback = err == nil
			}
			if (expected != "" && value == expected) || (bundleMatches && loopback) {
				delete(env, key)
				removedProxy = true
			}
		}
		var auto string
		if json.Unmarshal(env["CLAUDE_CODE_AUTO_MODE_SERVER"], &auto) == nil && auto == "0" && (bundleMatches || removedProxy) {
			delete(env, "CLAUDE_CODE_AUTO_MODE_SERVER")
		}
		if len(env) == 0 {
			delete(settings, "env")
		} else {
			settings["env"], _ = json.Marshal(env)
		}
	}
	var model string
	if json.Unmarshal(settings["model"], &model) == nil && model == workerModel {
		delete(settings, "model")
	}
	if raw, ok := settings["modelPicker"]; ok {
		var picker map[string]json.RawMessage
		if json.Unmarshal(raw, &picker) != nil || picker == nil {
			return errors.New("Claude Code modelPicker must be a JSON object")
		}
		if raw, ok := picker["options"]; ok {
			var options []json.RawMessage
			if err := json.Unmarshal(raw, &options); err != nil {
				return fmt.Errorf("read Claude Code modelPicker options: %w", err)
			}
			filtered := make([]json.RawMessage, 0, len(options))
			for _, option := range options {
				var entry struct {
					Model string `json:"model"`
				}
				if json.Unmarshal(option, &entry) == nil && entry.Model == workerModel {
					continue
				}
				filtered = append(filtered, option)
			}
			if len(filtered) == 0 {
				delete(picker, "options")
			} else {
				picker["options"], _ = json.Marshal(filtered)
			}
		}
		if len(picker) == 0 {
			delete(settings, "modelPicker")
		} else {
			settings["modelPicker"], _ = json.Marshal(picker)
		}
	}
	data, err = json.MarshalIndent(settings, "", "  ")
	if err != nil {
		return err
	}
	return writeConfig(configPath, append(data, '\n'))
}

func allowsHost(patterns []string, host string) bool {
	for _, pattern := range patterns {
		if mitm.HostMatches(host, pattern) {
			return true
		}
	}
	return false
}

// apply sets Claude Code's local proxy and extends its existing CA bundle.
func apply(home, proxyAddr, advisor string) error {
	proxyURL, err := loopbackProxyURL(proxyAddr)
	if err != nil {
		return err
	}
	configPath := filepath.Join(home, ".claude", "settings.json")
	rootPath := filepath.Join(home, ".crabbro", "certs", "rootCA.pem")
	bundlePath := filepath.Join(home, ".crabbro", "claude-offload-ca.pem")

	settings := make(map[string]json.RawMessage)
	if data, err := os.ReadFile(configPath); err == nil {
		if err := json.Unmarshal(data, &settings); err != nil || settings == nil {
			return errors.New("Claude Code settings must be a JSON object")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	env := make(map[string]json.RawMessage)
	if raw, ok := settings["env"]; ok {
		if err := json.Unmarshal(raw, &env); err != nil || env == nil {
			return errors.New("Claude Code settings env must be a JSON object")
		}
	}
	if err := addModelPickerOption(settings); err != nil {
		return err
	}
	var existingPath string
	if raw, ok := env["NODE_EXTRA_CA_CERTS"]; ok {
		if err := json.Unmarshal(raw, &existingPath); err != nil {
			return errors.New("NODE_EXTRA_CA_CERTS must be a path")
		}
	}
	root, err := os.ReadFile(rootPath)
	if err != nil {
		return fmt.Errorf("read local Crabbro root certificate: %w", err)
	}
	rootBlock, _ := pem.Decode(root)
	if rootBlock == nil || rootBlock.Type != "CERTIFICATE" {
		return errors.New("invalid Crabbro root certificate PEM")
	}
	if cert, err := x509.ParseCertificate(rootBlock.Bytes); err != nil || !cert.IsCA {
		return errors.New("invalid Crabbro CA certificate")
	}

	var bundle []byte
	useDefaultBundle := existingPath == ""
	if useDefaultBundle {
		existingPath = bundlePath
	}
	if strings.HasPrefix(existingPath, "~/") {
		existingPath = filepath.Join(home, existingPath[2:])
	}
	if !filepath.IsAbs(existingPath) {
		return errors.New("NODE_EXTRA_CA_CERTS must use an absolute path")
	}
	bundle, err = os.ReadFile(existingPath)
	if err != nil && !(errors.Is(err, os.ErrNotExist) && useDefaultBundle) {
		return fmt.Errorf("read existing Claude Code CA bundle: %w", err)
	}
	present := false
	for rest := bundle; len(rest) > 0; {
		block, next := pem.Decode(rest)
		if block == nil {
			break
		}
		if block.Type != "CERTIFICATE" {
			return errors.New("existing Claude Code CA bundle contains a non-certificate PEM block")
		}
		present = present || bytes.Equal(block.Bytes, rootBlock.Bytes)
		rest = next
	}
	if !present {
		bundle = append(bytes.TrimRight(bundle, "\r\n"), '\n')
		bundle = append(bundle, pem.EncodeToMemory(rootBlock)...)
	}

	// The Worker endpoint serves inference. Claude Code requests permission
	// verdicts separately using its configured classifier model.
	if advisor != "" {
		if _, exists := settings["advisorModel"]; !exists {
			settings["advisorModel"], _ = json.Marshal(advisor)
		}
		if _, exists := env["CLAUDE_CODE_ENABLE_EXPERIMENTAL_ADVISOR_TOOL"]; !exists {
			env["CLAUDE_CODE_ENABLE_EXPERIMENTAL_ADVISOR_TOOL"], _ = json.Marshal("1")
		}
	}
	env["CLAUDE_CODE_AUTO_MODE_SERVER"], _ = json.Marshal("0")
	env["HTTPS_PROXY"], _ = json.Marshal(proxyURL)
	env["https_proxy"] = env["HTTPS_PROXY"]
	env["NODE_EXTRA_CA_CERTS"], _ = json.Marshal(bundlePath)
	settings["env"], _ = json.Marshal(env)
	settings["model"], _ = json.Marshal(workerModel)
	data, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		return err
	}
	if err := writeConfig(bundlePath, bundle); err != nil {
		return err
	}
	return writeConfig(configPath, append(data, '\n'))
}

func addModelPickerOption(settings map[string]json.RawMessage) error {
	picker := make(map[string]json.RawMessage)
	if raw, ok := settings["modelPicker"]; ok {
		if err := json.Unmarshal(raw, &picker); err != nil || picker == nil {
			return errors.New("Claude Code modelPicker must be a JSON object")
		}
	}
	var options []map[string]json.RawMessage
	if raw, ok := picker["options"]; ok {
		if err := json.Unmarshal(raw, &options); err != nil {
			return fmt.Errorf("read Claude Code modelPicker options: %w", err)
		}
	}
	for _, option := range options {
		var id string
		if json.Unmarshal(option["model"], &id) == nil && id == workerModel {
			return nil
		}
	}
	option := make(map[string]json.RawMessage)
	for key, value := range map[string]string{
		"model":       workerModel,
		"label":       "Crabbro Worker",
		"description": "Offloaded through the local Crabbro gateway",
		"behavesAs":   "sonnet",
	} {
		option[key], _ = json.Marshal(value)
	}
	picker["options"], _ = json.Marshal(append(options, option))
	settings["modelPicker"], _ = json.Marshal(picker)
	return nil
}

func loopbackProxyURL(proxyAddr string) (string, error) {
	host, port, err := net.SplitHostPort(proxyAddr)
	if err != nil {
		return "", fmt.Errorf("invalid Crabbro proxy address: %w", err)
	}
	switch host {
	case "", "0.0.0.0":
		host = "127.0.0.1"
	case "::":
		host = "::1"
	}
	if ip := net.ParseIP(host); (ip == nil || !ip.IsLoopback()) && host != "localhost" {
		return "", errors.New("Claude Code setup requires a loopback proxy")
	}
	return "http://" + net.JoinHostPort(host, port), nil
}

func writeConfig(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	// Resolve a settings symlink so a dotfiles-managed path keeps its link.
	if target, err := filepath.EvalSymlinks(path); err == nil {
		path = target
	} else if info, statErr := os.Lstat(path); statErr == nil && info.Mode()&os.ModeSymlink != 0 {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".crabbro-config-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, writeErr := file.Write(data)
	if err := errors.Join(writeErr, file.Close()); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}
