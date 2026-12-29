package mitm

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"go.yaml.in/yaml/v4"
	"golang.org/x/net/idna"
)

const startupPolicyFile = "mitm.yaml"
const maxStartupPolicyBytes = 16 << 10

var dnsLabel = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)

// StartupPolicy is the opt-in HTTPS interception policy loaded by crabbrod.
type StartupPolicy struct {
	Version int      `yaml:"version"`
	Enabled bool     `yaml:"enabled"`
	Allow   []string `yaml:"allow"`
	Deny    []string `yaml:"deny"`
}

// LoadStartupPolicy reads the policy beside the daemon's control socket.
// Older installations without the file use the existing disabled default.
func LoadStartupPolicy(stateDir string) (StartupPolicy, error) {
	path := filepath.Join(stateDir, startupPolicyFile)
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return StartupPolicy{}, nil
	}
	if err != nil {
		return StartupPolicy{}, fmt.Errorf("read %s: %w", startupPolicyFile, err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o022 != 0 {
		return StartupPolicy{}, fmt.Errorf("%s must be a regular file that only its owner can write", startupPolicyFile)
	}
	file, err := os.Open(path)
	if err != nil {
		return StartupPolicy{}, fmt.Errorf("open %s: %w", startupPolicyFile, err)
	}
	defer file.Close()
	if opened, err := file.Stat(); err != nil || !os.SameFile(info, opened) || opened.Mode().Perm()&0o022 != 0 {
		return StartupPolicy{}, fmt.Errorf("%s changed while opening", startupPolicyFile)
	}
	data, err := io.ReadAll(io.LimitReader(file, maxStartupPolicyBytes+1))
	if err != nil {
		return StartupPolicy{}, fmt.Errorf("read %s: %w", startupPolicyFile, err)
	}
	if len(data) > maxStartupPolicyBytes {
		return StartupPolicy{}, fmt.Errorf("%s exceeds 16 KiB", startupPolicyFile)
	}
	var policy StartupPolicy
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	if err := decoder.Decode(&policy); err != nil || decoder.Decode(new(any)) != io.EOF {
		return StartupPolicy{}, fmt.Errorf("%s must contain one valid MITM policy", startupPolicyFile)
	}
	if policy.Version != 1 {
		return StartupPolicy{}, fmt.Errorf("%s requires version: 1", startupPolicyFile)
	}
	for _, list := range []struct {
		name     string
		patterns []string
	}{{"allow", policy.Allow}, {"deny", policy.Deny}} {
		if len(list.patterns) > 128 {
			return StartupPolicy{}, fmt.Errorf("%s %s accepts at most 128 host patterns", startupPolicyFile, list.name)
		}
		for i, pattern := range list.patterns {
			normalized, ok := NormalizeHostPattern(pattern)
			if !ok {
				return StartupPolicy{}, fmt.Errorf("%s %s[%d] is not a valid host pattern", startupPolicyFile, list.name, i)
			}
			list.patterns[i] = normalized
		}
	}
	return policy, nil
}

// NormalizeHostPattern validates and canonicalizes a MITM host/wildcard pattern
// or IP literal.
func NormalizeHostPattern(pattern string) (string, bool) {
	if pattern == "" || strings.TrimSpace(pattern) != pattern || len(pattern) > 253 {
		return "", false
	}
	if ip := net.ParseIP(pattern); ip != nil {
		return ip.String(), true
	}
	labels := strings.Split(pattern, ".")
	for i, label := range labels {
		if label == "*" {
			continue
		}
		ascii, err := idna.Lookup.ToASCII(label)
		if err != nil || !dnsLabel.MatchString(strings.ToLower(ascii)) {
			return "", false
		}
		labels[i] = strings.ToLower(ascii)
	}
	host := strings.Join(labels, ".")
	return host, len(host) <= 253
}
