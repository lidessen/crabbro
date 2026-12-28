package bunruntime

import (
	"fmt"
	"net/url"
	"strings"
)

// pinnedChecksums are the official oven-sh/bun bun-v1.5.0 SHASUMS256.txt
// archive digests. Pinned downloads never consult an external checksum file.
var pinnedChecksums = map[string]string{
	"bun-darwin-aarch64.zip":          "f194c2c97c18cf3b1e55b5be86bcc6f31d8fb614e196da266986df44027e6e67",
	"bun-darwin-x64.zip":              "02fc11bf84ae4fc0ff8b63e744f4e25599a277109e144f65b0e2f491bc9e29d5",
	"bun-darwin-x64-baseline.zip":     "4a680c67c2534ead464546ef32f541a74de6559790ff9876e029e937d0dfc4ec",
	"bun-linux-aarch64.zip":           "24f0230bcb70747cf48920197a22ba4e057d67636381a3a764b6a77f7062f159",
	"bun-linux-aarch64-musl.zip":      "b5f0ded586b0df8b01e6ed6747c7e34fe3deed2f3e2a5600c5c43172b2af2d43",
	"bun-linux-x64-baseline.zip":      "95e57eecbe15d4570b0353bad0e9eee33656c8a4e533aee867781adbe2da701d",
	"bun-linux-x64.zip":               "a88270d43012c3dd0bf41f1977af753851c383b179c889ae1dba822c43533b8e",
	"bun-linux-x64-musl-baseline.zip": "a68553da0160d45be95d8eca6d4a34320877edf6e5b81286d69080cd956bfa74",
	"bun-linux-x64-musl.zip":          "f8fbc2b0bdb495733e70306a627e4ea86d82ae6d4193b7f0a1c941a7c33f7d71",
	"bun-windows-x64-baseline.zip":    "b6f2774ac46a886adfc51882b1246fb2bc7ea54eda23de045877c09c65990238",
	"bun-windows-x64.zip":             "a0d14cdac6a3b97cb232fa0786fd371f2634241067e3e6b7f0ed73dcb3054511",
	"bun-windows-aarch64.zip":         "57487677cf4310a3770b6eab8758611cb267a40b50df5f13eefd0bcdff2e42c5",
}

type candidateSpec struct {
	Version    string
	SHA256     string
	URL        string
	Archive    string
	Target     string
	BinaryName string
}

func (m *Manager) specFor(version, sha256, explicitURL string) (candidateSpec, error) {
	version = strings.TrimSpace(version)
	if version == "" {
		version = PinnedVersion
	}
	if err := validateVersion(version); err != nil {
		return candidateSpec{}, err
	}
	target, err := currentPlatformTarget()
	if err != nil {
		return candidateSpec{}, err
	}
	digest, err := resolveChecksum(version, target.Archive, sha256)
	if err != nil {
		return candidateSpec{}, err
	}
	archiveURL := strings.TrimSpace(explicitURL)
	if archiveURL == "" {
		archiveURL = m.baseURL() + "/bun-v" + version + "/" + target.Archive
	}
	if err := validateDownloadURL(archiveURL); err != nil {
		return candidateSpec{}, err
	}
	return candidateSpec{
		Version:    version,
		SHA256:     digest,
		URL:        archiveURL,
		Archive:    target.Archive,
		Target:     target.Target,
		BinaryName: target.BinaryName,
	}, nil
}

func resolveChecksum(version, archive, provided string) (string, error) {
	provided = strings.TrimSpace(provided)
	if version == PinnedVersion {
		want, ok := pinnedChecksums[archive]
		if !ok {
			return "", fmt.Errorf("no embedded SHA-256 for pinned Bun %s archive %s", version, archive)
		}
		if provided != "" {
			if !validSHA256(provided) {
				return "", fmt.Errorf("invalid SHA-256 %q for Bun %s", provided, version)
			}
			if !equalDigest(provided, want) {
				return "", fmt.Errorf("refusing custom SHA-256 for pinned Bun %s (%s): embedded checksum is authoritative", version, archive)
			}
		}
		return want, nil
	}
	if provided == "" {
		return "", fmt.Errorf("Bun version %s is not the pinned release; an explicit SHA-256 is required", version)
	}
	if !validSHA256(provided) {
		return "", fmt.Errorf("invalid SHA-256 %q for Bun %s", provided, version)
	}
	return strings.ToLower(provided), nil
}

func validateVersion(version string) error {
	if version == "" {
		return fmt.Errorf("Bun version cannot be empty")
	}
	if len(version) > 64 {
		return fmt.Errorf("invalid Bun version %q: too long", version)
	}
	if strings.Contains(version, "..") {
		return fmt.Errorf("invalid Bun version %q", version)
	}
	for i := 0; i < len(version); i++ {
		c := version[i]
		alnum := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
		if alnum || c == '.' || c == '_' || c == '+' || c == '-' {
			continue
		}
		return fmt.Errorf("invalid Bun version %q: contains unsupported character %q", version, c)
	}
	first := version[0]
	if first == '.' || first == '-' || first == '_' || first == '+' {
		return fmt.Errorf("invalid Bun version %q", version)
	}
	return nil
}

func validateDownloadURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("invalid Bun download URL %q: %w", raw, err)
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("invalid Bun download URL %q: expected http or https URL", raw)
	}
	return nil
}

func validSHA256(value string) bool {
	if len(value) != 64 {
		return false
	}
	for i := 0; i < len(value); i++ {
		c := value[i]
		if (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F') {
			continue
		}
		return false
	}
	return true
}

func equalDigest(a, b string) bool {
	return strings.EqualFold(strings.TrimSpace(a), strings.TrimSpace(b))
}
