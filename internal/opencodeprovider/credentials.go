package opencodeprovider

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
)

// OAuthCredential mirrors the OpenCode v1 auth object persisted for a provider
// account. It is stored as JSON in internal/secret and never echoed in logs or
// non-secret summaries.
type OAuthCredential struct {
	Type      string `json:"type"`
	Refresh   string `json:"refresh,omitempty"`
	Access    string `json:"access,omitempty"`
	Expires   int64  `json:"expires,omitempty"`
	AccountID string `json:"accountId,omitempty"`
	Key       string `json:"key,omitempty"`
	Provider  string `json:"provider,omitempty"`
	UpdatedAt string `json:"updatedAt,omitempty"`
}

// SecretRefForPlan returns a deterministic secret.Store reference for one
// (provider, plan) login. It always includes a short SHA-256 suffix over the
// NUL-delimited pair so hyphenated names like ("a-b","c") and ("a","b-c") can
// never collide. The result always matches secret.ValidRef.
func SecretRefForPlan(providerID, planID string) string {
	const maxRefLen = 64
	provider := sanitizeRefPart(providerID)
	plan := sanitizeRefPart(planID)
	sum := sha256.Sum256([]byte(providerID + "\x00" + planID))
	suffix := hex.EncodeToString(sum[:4]) // 8 hex chars
	maxBase := maxRefLen - len(suffix) - 1
	base := "opencode-" + provider + "-" + plan
	if len(base) > maxBase {
		base = base[:maxBase]
	}
	base = strings.TrimRight(base, "-.")
	if base == "" {
		base = "opencode"
	}
	// Remove any accidental ".." so the ref always passes secret.ValidRef.
	for strings.Contains(base, "..") {
		base = strings.ReplaceAll(base, "..", "-")
	}
	if base == "" || base[0] == '-' || base[0] == '.' {
		base = "opencode-" + strings.TrimLeft(base, "-.")
		if len(base) > maxBase {
			base = base[:maxBase]
		}
		base = strings.TrimRight(base, "-.")
	}
	return base + "-" + suffix
}

func sanitizeRefPart(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '.', r == '_', r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	out := b.String()
	if out == "" {
		return "default"
	}
	for strings.Contains(out, "..") {
		out = strings.ReplaceAll(out, "..", "-")
	}
	return out
}

// ParseOAuthCredential decodes the JSON auth object stored in the secret store.
func ParseOAuthCredential(raw string) (OAuthCredential, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return OAuthCredential{}, fmt.Errorf("empty credential")
	}
	var c OAuthCredential
	if err := json.Unmarshal([]byte(raw), &c); err != nil {
		return OAuthCredential{}, fmt.Errorf("invalid credential json")
	}
	if err := ValidateOAuthCredential(c); err != nil {
		return OAuthCredential{}, err
	}
	return c, nil
}

// ValidateOAuthCredential rejects malformed auth objects before persistence.
func ValidateOAuthCredential(c OAuthCredential) error {
	switch strings.TrimSpace(c.Type) {
	case "oauth":
		if c.Refresh == "" && c.Access == "" && c.Key == "" {
			return fmt.Errorf("oauth credential has no token")
		}
	case "api":
		if c.Key == "" && c.Access == "" {
			return fmt.Errorf("api credential has no key")
		}
	default:
		return fmt.Errorf("invalid credential type")
	}
	return nil
}

// MarshalOAuthCredential encodes a validated auth object for secret storage.
func MarshalOAuthCredential(c OAuthCredential) (string, error) {
	if err := ValidateOAuthCredential(c); err != nil {
		return "", err
	}
	b, err := json.Marshal(c)
	if err != nil {
		return "", fmt.Errorf("encode credential")
	}
	return string(b), nil
}

// ScrubValues returns every non-empty secret token found in a stored
// credential plus the raw JSON itself, deduplicated, for Executor scrubbing.
func ScrubValues(raw string) []string {
	raw = strings.TrimSpace(raw)
	seen := make(map[string]struct{}, 4)
	out := make([]string, 0, 4)
	add := func(v string) {
		if v == "" {
			return
		}
		if _, ok := seen[v]; ok {
			return
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	add(raw)
	var c OAuthCredential
	if json.Unmarshal([]byte(raw), &c) == nil {
		add(c.Access)
		add(c.Refresh)
		add(c.Key)
	}
	return out
}

// SafeSummary extracts non-secret metadata from a stored credential. It never
// returns tokens and reports false when the credential cannot be parsed.
func SafeSummary(raw string) (AccountSummary, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return AccountSummary{}, false
	}
	var c OAuthCredential
	if err := json.Unmarshal([]byte(raw), &c); err != nil || strings.TrimSpace(c.Type) == "" {
		return AccountSummary{}, false
	}
	return AccountSummary{
		Type:       c.Type,
		AccountID:  c.AccountID,
		Provider:   c.Provider,
		ExpiresAt:  c.Expires,
		HasRefresh: c.Refresh != "",
		UpdatedAt:  c.UpdatedAt,
	}, true
}
