package config

import (
	"regexp"
	"strings"
)

const maxModelFamilyLength = 64

var canonicalModelFamilyPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

// ValidModelFamily reports whether family is a canonical lowercase model family token.
func ValidModelFamily(family string) bool {
	return family != "" && len(family) <= maxModelFamilyLength && canonicalModelFamilyPattern.MatchString(family)
}

// CanonicalModelFamily normalizes a configured model family to its canonical lowercase form.
func CanonicalModelFamily(family string) string {
	return strings.ToLower(strings.TrimSpace(family))
}

// CanonicalModelFamily returns the canonical served model family, or empty when unknown.
func (m *ModelSpec) CanonicalModelFamily() string {
	if m == nil {
		return ""
	}
	return CanonicalModelFamily(m.ModelFamily)
}
