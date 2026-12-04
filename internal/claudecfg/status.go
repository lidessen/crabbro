package claudecfg

import (
	"bytes"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"os"
	"path/filepath"
	"strings"
)

// Status describes whether Claude Code's local proxy and CA settings match Crabbro.
type Status struct {
	Installed        bool   `json:"installed"`
	Configured       bool   `json:"configured"`
	ProxyURL         string `json:"proxyURL,omitempty"`
	ExpectedProxyURL string `json:"expectedProxyURL,omitempty"`
	ProxyMatches     bool   `json:"proxyMatches"`
	CABundlePath     string `json:"caBundlePath,omitempty"`
	CATrusted        bool   `json:"caTrusted"`
	Detail           string `json:"detail,omitempty"`
}

// Inspect reads Claude Code settings and Crabbro's root CA under home without writing.
func Inspect(home, proxyAddr string) Status {
	var status Status
	status.ExpectedProxyURL, _ = loopbackProxyURL(proxyAddr)
	if status.ExpectedProxyURL == "" {
		status.Detail = "Crabbro proxy address is unavailable or invalid"
	}
	data, err := os.ReadFile(filepath.Join(home, ".claude", "settings.json"))
	var settings map[string]json.RawMessage
	if err != nil || json.Unmarshal(data, &settings) != nil || settings == nil {
		if status.Detail == "" {
			status.Detail = "Claude Code settings are missing or invalid"
		}
		return status
	}
	var model string
	_ = json.Unmarshal(settings["model"], &model)
	status.Installed = model == workerModel
	var picker struct {
		Options []json.RawMessage `json:"options"`
	}
	if json.Unmarshal(settings["modelPicker"], &picker) == nil {
		for _, raw := range picker.Options {
			var option struct {
				Model string `json:"model"`
			}
			if json.Unmarshal(raw, &option) == nil && option.Model == workerModel {
				status.Installed = true
			}
		}
	}
	var env map[string]json.RawMessage
	if json.Unmarshal(settings["env"], &env) != nil || env == nil {
		if status.Detail == "" {
			status.Detail = "Claude Code settings env is missing or invalid"
		}
		return status
	}
	readString := func(key string) (string, bool) {
		raw, ok := env[key]
		if !ok {
			return "", true
		}
		var value any
		if json.Unmarshal(raw, &value) != nil {
			return "", false
		}
		s, ok := value.(string)
		return s, ok
	}
	// Detect each managed artifact independently, even if another env value is malformed.
	managedBundle, _ := readString("NODE_EXTRA_CA_CERTS")
	if strings.HasPrefix(managedBundle, "~/") {
		managedBundle = filepath.Join(home, managedBundle[2:])
	}
	if filepath.Clean(managedBundle) == filepath.Join(home, ".crabbro", "claude-offload-ca.pem") {
		status.Installed = true
	}
	upperValue, _ := readString("HTTPS_PROXY")
	lowerValue, _ := readString("https_proxy")
	status.ProxyMatches = status.ExpectedProxyURL != "" && upperValue == status.ExpectedProxyURL && (lowerValue == "" || lowerValue == status.ExpectedProxyURL)
	status.Installed = status.Installed || status.ProxyMatches
	upper, okUpper := readString("HTTPS_PROXY")
	lower, okLower := readString("https_proxy")
	bundle, okBundle := readString("NODE_EXTRA_CA_CERTS")
	if !okUpper || !okLower || !okBundle {
		if status.Detail == "" {
			status.Detail = "Claude Code proxy or CA settings are invalid"
		}
		return status
	}
	status.ProxyURL = upper
	if upper == "" {
		status.ProxyURL = lower
	}
	status.ProxyMatches = status.ExpectedProxyURL != "" && upper == status.ExpectedProxyURL && (lower == "" || lower == status.ExpectedProxyURL)
	if strings.HasPrefix(bundle, "~/") {
		bundle = filepath.Join(home, bundle[2:])
	}
	status.CABundlePath = bundle
	if !status.ProxyMatches && status.Detail == "" {
		status.Detail = "Claude Code proxy does not match Crabbro"
	}
	if !filepath.IsAbs(bundle) {
		if status.Detail == "" {
			status.Detail = "Claude Code CA bundle path is missing or not absolute"
		}
		return status
	}
	root, err := os.ReadFile(filepath.Join(home, ".crabbro", "certs", "rootCA.pem"))
	if err != nil {
		if status.Detail == "" {
			status.Detail = "Crabbro root CA is missing or unreadable"
		}
		return status
	}
	rootBlock, _ := pem.Decode(root)
	if rootBlock == nil || rootBlock.Type != "CERTIFICATE" {
		if status.Detail == "" {
			status.Detail = "Crabbro root CA is invalid"
		}
		return status
	}
	if _, err := x509.ParseCertificate(rootBlock.Bytes); err != nil {
		if status.Detail == "" {
			status.Detail = "Crabbro root CA is invalid"
		}
		return status
	}
	data, err = os.ReadFile(bundle)
	if err != nil {
		if status.Detail == "" {
			status.Detail = "Claude Code CA bundle is missing or unreadable"
		}
		return status
	}
	matched, valid := false, false
	for rest := bytes.TrimSpace(data); len(rest) > 0; {
		block, next := pem.Decode(rest)
		if block == nil || block.Type != "CERTIFICATE" {
			valid = false
			break
		}
		if _, err := x509.ParseCertificate(block.Bytes); err != nil {
			valid = false
			break
		}
		valid = true
		matched = matched || bytes.Equal(block.Bytes, rootBlock.Bytes)
		rest = bytes.TrimSpace(next)
	}
	status.CATrusted = valid && matched
	status.Configured = status.ProxyMatches && status.CATrusted
	status.Installed = status.Installed || status.Configured
	if !status.CATrusted && status.Detail == "" {
		status.Detail = "Claude Code CA bundle does not contain the Crabbro root CA"
	}
	return status
}

// InspectDefault inspects Claude Code settings under the current user's home directory.
func InspectDefault(proxyAddr string) Status {
	home, err := os.UserHomeDir()
	if err != nil {
		return Status{Detail: err.Error()}
	}
	return Inspect(home, proxyAddr)
}
