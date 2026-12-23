package config

import (
	"fmt"
	"math"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"go.yaml.in/yaml/v4"

	"github.com/lidessen/crabbro/internal/shared"
)

// Declarative gateway policy configuration located at ~/.crabbro/gateway/policies.yaml.
const (
	KindPolicy   = "gateway-policies"
	PoliciesFile = "policies.yaml"
	PoliciesID   = "policies"

	PolicyMetricRequests = "requests"
	PolicyMetricTokens   = "tokens"
	PolicyMetricCostUSD  = "cost_usd"

	PolicyOpExact  = "exact"
	PolicyOpString = "string"
	PolicyOpList   = "list"
	PolicyOpBool   = "bool"
	PolicyOpCIDR   = "cidr"

	PolicyActionReject   = "reject"
	PolicyActionThrottle = "throttle"
	PolicyActionWarn     = "warn"

	PolicyWindowSliding = "sliding"
	PolicyWindowFixed   = "fixed"

	PolicyDynamicStatic    = "static"
	PolicyDynamicFairShare = "fair_share"
	PolicyDynamicElastic   = "elastic"

	DefaultPolicyStatus          = 429
	DefaultPolicyThrottleMaxWait = 5 * time.Second
	DefaultPolicyWarnHeader      = "X-Crabbro-Policy-Warning"

	MaxPolicies = 64
)

var fieldNamePattern = regexp.MustCompile(`^[A-Za-z0-9_.*-]{1,128}$`)

// PolicySet is an immutable, validated set of declarative gateway policies.
type PolicySet struct {
	Policies []*Policy
	byID     map[string]*Policy
	enabled  []*Policy
}

// Policy is one generic field dynamic policy rule.
type Policy struct {
	ID          string         `yaml:"id" json:"id"`
	Enabled     *bool          `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	Description string         `yaml:"description,omitempty" json:"description,omitempty"`
	Match       []PolicyMatch  `yaml:"match,omitempty" json:"match,omitempty"`
	GroupBy     []string       `yaml:"group_by,omitempty" json:"group_by,omitempty"`
	Limit       PolicyLimit    `yaml:"limit" json:"limit"`
	Pricing     *PolicyPricing `yaml:"pricing,omitempty" json:"pricing,omitempty"`
}

// PolicyMatch matches one arbitrary request attribute against a generic operator.
type PolicyMatch struct {
	Field  string `yaml:"field" json:"field"`
	Op     string `yaml:"op" json:"op"`
	Value  any    `yaml:"value,omitempty" json:"value,omitempty"`
	Values []any  `yaml:"values,omitempty" json:"values,omitempty"`

	prefixes []netip.Prefix
}

// PolicyLimit configures a windowed metric budget and the action taken at the limit.
type PolicyLimit struct {
	Metric     string        `yaml:"metric" json:"metric"`
	Amount     float64       `yaml:"amount" json:"amount"`
	Window     string        `yaml:"window" json:"window"`
	WindowMode string        `yaml:"window_mode,omitempty" json:"window_mode,omitempty"`
	Dynamic    PolicyDynamic `yaml:"dynamic,omitempty" json:"dynamic,omitempty"`
	Action     string        `yaml:"action" json:"action"`
	Status     int           `yaml:"status,omitempty" json:"status,omitempty"`
	MaxWait    string        `yaml:"max_wait,omitempty" json:"max_wait,omitempty"`
	WarnHeader string        `yaml:"warn_header,omitempty" json:"warn_header,omitempty"`
}

// PolicyDynamic selects static or dynamically redistributed per-bucket limits.
type PolicyDynamic struct {
	Mode string `yaml:"mode,omitempty" json:"mode,omitempty"`
}

// PolicyPricing converts token usage into USD for cost_usd policy metrics.
type PolicyPricing struct {
	InputPerMillion      float64 `yaml:"input_per_million,omitempty" json:"input_per_million,omitempty"`
	OutputPerMillion     float64 `yaml:"output_per_million,omitempty" json:"output_per_million,omitempty"`
	CacheReadPerMillion  float64 `yaml:"cache_read_per_million,omitempty" json:"cache_read_per_million,omitempty"`
	CacheWritePerMillion float64 `yaml:"cache_write_per_million,omitempty" json:"cache_write_per_million,omitempty"`
	ReasoningPerMillion  float64 `yaml:"reasoning_per_million,omitempty" json:"reasoning_per_million,omitempty"`
}

// IsEnabled reports whether the policy is active (defaults to true when omitted).
func (p *Policy) IsEnabled() bool {
	return p != nil && (p.Enabled == nil || *p.Enabled)
}

// WindowDuration returns the parsed limit window duration.
func (p *Policy) WindowDuration() time.Duration {
	if p == nil {
		return 0
	}
	d, _ := ParseDuration(p.Limit.Window)
	return d
}

// EffectiveWindowMode returns "sliding" or "fixed", defaulting to sliding.
func (p *Policy) EffectiveWindowMode() string {
	if p != nil && p.Limit.WindowMode == PolicyWindowFixed {
		return PolicyWindowFixed
	}
	return PolicyWindowSliding
}

// EffectiveDynamicMode returns "static", "fair_share", or "elastic".
func (p *Policy) EffectiveDynamicMode() string {
	if p != nil && p.Limit.Dynamic.Mode != "" {
		return p.Limit.Dynamic.Mode
	}
	return PolicyDynamicStatic
}

// EffectiveStatus returns the rejection status, defaulting to 429.
func (p *Policy) EffectiveStatus() int {
	if p != nil && p.Limit.Status != 0 {
		return p.Limit.Status
	}
	return DefaultPolicyStatus
}

// ThrottleMaxWait returns the maximum delay for throttle action, defaulting to 5s.
func (p *Policy) ThrottleMaxWait() time.Duration {
	if p != nil && p.Limit.MaxWait != "" {
		if d, err := ParseDuration(p.Limit.MaxWait); err == nil && d > 0 {
			return d
		}
	}
	return DefaultPolicyThrottleMaxWait
}

// EffectiveWarnHeader returns the response header used for warn actions.
func (p *Policy) EffectiveWarnHeader() string {
	if p != nil && p.Limit.WarnHeader != "" {
		return p.Limit.WarnHeader
	}
	return DefaultPolicyWarnHeader
}

// WindowFingerprint identifies the metering state compatible with this policy's
// metric and window definition. Changing only limits, actions, or dynamic mode
// keeps existing bucket counters intact across hot reloads.
func (p *Policy) WindowFingerprint() string {
	if p == nil {
		return ""
	}
	return fmt.Sprintf("%s|%d|%s", p.Limit.Metric, p.WindowDuration().Nanoseconds(), p.EffectiveWindowMode())
}

// CIDRPrefixes returns the compiled CIDR match prefixes for a cidr operator.
func (m PolicyMatch) CIDRPrefixes() []netip.Prefix {
	return m.prefixes
}

// Cost computes the USD cost of usage under this pricing table.
func (p *PolicyPricing) Cost(usage shared.TokenUsage) float64 {
	if p == nil {
		return 0
	}
	const million = 1_000_000.0
	return (float64(usage.InputTokens)*p.InputPerMillion +
		float64(usage.OutputTokens)*p.OutputPerMillion +
		float64(usage.CacheReadTokens)*p.CacheReadPerMillion +
		float64(usage.CacheWriteTokens)*p.CacheWritePerMillion +
		float64(usage.ReasoningTokens)*p.ReasoningPerMillion) / million
}

// Empty reports whether the set contains no policies.
func (s *PolicySet) Empty() bool {
	return s == nil || len(s.Policies) == 0
}

// All returns every configured policy in declaration order.
func (s *PolicySet) All() []*Policy {
	if s == nil {
		return nil
	}
	return s.Policies
}

// Enabled returns enabled policies in declaration order.
func (s *PolicySet) Enabled() []*Policy {
	if s == nil {
		return nil
	}
	return s.enabled
}

// Lookup returns the policy with the given id, or nil.
func (s *PolicySet) Lookup(id string) *Policy {
	if s == nil {
		return nil
	}
	return s.byID[id]
}

type rawPoliciesFile struct {
	Version  int       `yaml:"version"`
	Policies []*Policy `yaml:"policies"`
}

// ValidatePoliciesBytes parses, schema-validates, and semantically validates one
// policies.yaml document.
func ValidatePoliciesBytes(filename string, data []byte) (*PolicySet, []shared.Diagnostic) {
	if int64(len(data)) > MaxFileBytes {
		return nil, []shared.Diagnostic{{File: filename, Path: "$", Message: "file exceeds 256 KiB"}}
	}
	norm, err := yamlToJSONAny(data)
	if err != nil {
		return nil, []shared.Diagnostic{{File: filename, Path: "$", Message: "invalid YAML"}}
	}
	_, _, ps, err := loadSchemas()
	if err != nil || ps == nil {
		return nil, []shared.Diagnostic{{File: filename, Path: "$", Message: "schema unavailable"}}
	}
	if err := ps.Validate(norm); err != nil {
		return nil, schemaDiags(filename, err)
	}
	var raw rawPoliciesFile
	if err := yaml.Unmarshal(data, &raw); err != nil {
		return nil, []shared.Diagnostic{{File: filename, Path: "$", Message: "invalid YAML"}}
	}

	var diags []shared.Diagnostic
	if raw.Version != 1 {
		diags = append(diags, shared.Diagnostic{File: filename, Path: "$.version", Message: fmt.Sprintf("unsupported policies version %d (expected 1)", raw.Version)})
	}
	if len(raw.Policies) > MaxPolicies {
		diags = append(diags, shared.Diagnostic{File: filename, Path: "$.policies", Message: "too many policies"})
	}
	seen := map[string]bool{}
	set := &PolicySet{byID: map[string]*Policy{}}
	for i, p := range raw.Policies {
		prefix := fmt.Sprintf("$.policies[%d]", i)
		if p == nil {
			diags = append(diags, shared.Diagnostic{File: filename, Path: prefix, Message: "policy is empty"})
			continue
		}
		if !idPattern.MatchString(p.ID) {
			diags = append(diags, shared.Diagnostic{File: filename, Path: prefix + ".id", Message: "invalid id"})
		} else if seen[p.ID] {
			diags = append(diags, shared.Diagnostic{File: filename, Path: prefix + ".id", Message: fmt.Sprintf("duplicate policy id %q", p.ID)})
		}
		seen[p.ID] = true
		pDiags := validatePolicy(filename, prefix, p)
		diags = append(diags, pDiags...)
		if len(pDiags) == 0 {
			set.Policies = append(set.Policies, p)
		}
	}
	if len(diags) > 0 {
		return nil, diags
	}
	for _, p := range set.Policies {
		set.byID[p.ID] = p
		if p.IsEnabled() {
			set.enabled = append(set.enabled, p)
		}
	}
	return set, nil
}

func validatePolicy(filename, prefix string, p *Policy) []shared.Diagnostic {
	var diags []shared.Diagnostic
	if len(p.Description) > 1024 {
		diags = append(diags, shared.Diagnostic{File: filename, Path: prefix + ".description", Message: "description exceeds 1024 bytes"})
	}
	for i := range p.Match {
		diags = append(diags, validatePolicyMatch(filename, fmt.Sprintf("%s.match[%d]", prefix, i), &p.Match[i])...)
	}
	seenGroup := map[string]bool{}
	for i, field := range p.GroupBy {
		path := fmt.Sprintf("%s.group_by[%d]", prefix, i)
		if !fieldNamePattern.MatchString(field) {
			diags = append(diags, shared.Diagnostic{File: filename, Path: path, Message: "invalid group_by field"})
		}
		if seenGroup[field] {
			diags = append(diags, shared.Diagnostic{File: filename, Path: path, Message: "duplicate group_by field"})
		}
		seenGroup[field] = true
	}
	if len(p.GroupBy) > 16 {
		diags = append(diags, shared.Diagnostic{File: filename, Path: prefix + ".group_by", Message: "too many group_by fields"})
	}
	diags = append(diags, validatePolicyLimit(filename, prefix+".limit", p)...)
	return diags
}

func validatePolicyMatch(filename, prefix string, m *PolicyMatch) []shared.Diagnostic {
	var diags []shared.Diagnostic
	if !fieldNamePattern.MatchString(m.Field) {
		diags = append(diags, shared.Diagnostic{File: filename, Path: prefix + ".field", Message: "invalid field name"})
	}
	switch m.Op {
	case PolicyOpExact:
		if len(m.Values) > 0 {
			diags = append(diags, shared.Diagnostic{File: filename, Path: prefix + ".values", Message: "exact match uses value, not values"})
		}
		if !isScalar(m.Value) {
			diags = append(diags, shared.Diagnostic{File: filename, Path: prefix + ".value", Message: "exact match requires a scalar value"})
		}
	case PolicyOpString:
		if len(m.Values) > 0 {
			diags = append(diags, shared.Diagnostic{File: filename, Path: prefix + ".values", Message: "string match uses value, not values"})
		}
		if _, ok := m.Value.(string); !ok {
			diags = append(diags, shared.Diagnostic{File: filename, Path: prefix + ".value", Message: "string match requires a string value"})
		}
	case PolicyOpBool:
		if len(m.Values) > 0 {
			diags = append(diags, shared.Diagnostic{File: filename, Path: prefix + ".values", Message: "bool match uses value, not values"})
		}
		if _, ok := m.Value.(bool); !ok {
			diags = append(diags, shared.Diagnostic{File: filename, Path: prefix + ".value", Message: "bool match requires a boolean value"})
		}
	case PolicyOpList:
		if m.Value != nil {
			diags = append(diags, shared.Diagnostic{File: filename, Path: prefix + ".value", Message: "list match uses values, not value"})
		}
		if len(m.Values) == 0 {
			diags = append(diags, shared.Diagnostic{File: filename, Path: prefix + ".values", Message: "list match requires values"})
		}
		for i, v := range m.Values {
			if !isScalar(v) {
				diags = append(diags, shared.Diagnostic{File: filename, Path: fmt.Sprintf("%s.values[%d]", prefix, i), Message: "list match values must be scalars"})
			}
		}
	case PolicyOpCIDR:
		if m.Value != nil && len(m.Values) > 0 {
			diags = append(diags, shared.Diagnostic{File: filename, Path: prefix + ".value", Message: "cidr match uses value or values, not both"})
		}
		var raw []string
		if m.Value != nil {
			s, ok := m.Value.(string)
			if !ok {
				diags = append(diags, shared.Diagnostic{File: filename, Path: prefix + ".value", Message: "cidr match requires a CIDR string"})
			} else {
				raw = append(raw, s)
			}
		}
		for i, v := range m.Values {
			s, ok := v.(string)
			if !ok {
				diags = append(diags, shared.Diagnostic{File: filename, Path: fmt.Sprintf("%s.values[%d]", prefix, i), Message: "cidr match values must be CIDR strings"})
				continue
			}
			raw = append(raw, s)
		}
		if len(raw) == 0 && m.Value == nil {
			diags = append(diags, shared.Diagnostic{File: filename, Path: prefix + ".value", Message: "cidr match requires a CIDR"})
		}
		for _, item := range raw {
			prefixAddr, err := netip.ParsePrefix(strings.TrimSpace(item))
			if err != nil {
				diags = append(diags, shared.Diagnostic{File: filename, Path: prefix + ".value", Message: fmt.Sprintf("invalid CIDR %q", item)})
				continue
			}
			m.prefixes = append(m.prefixes, prefixAddr.Masked())
		}
	default:
		diags = append(diags, shared.Diagnostic{File: filename, Path: prefix + ".op", Message: fmt.Sprintf("unknown match operator %q", m.Op)})
	}
	return diags
}

func validatePolicyLimit(filename, prefix string, p *Policy) []shared.Diagnostic {
	var diags []shared.Diagnostic
	l := &p.Limit
	switch l.Metric {
	case PolicyMetricRequests, PolicyMetricTokens, PolicyMetricCostUSD:
	default:
		diags = append(diags, shared.Diagnostic{File: filename, Path: prefix + ".metric", Message: fmt.Sprintf("unknown limit metric %q", l.Metric)})
	}
	if l.Amount <= 0 || math.IsNaN(l.Amount) || math.IsInf(l.Amount, 0) {
		diags = append(diags, shared.Diagnostic{File: filename, Path: prefix + ".amount", Message: "limit amount must be positive"})
	}
	if l.Metric == PolicyMetricRequests && l.Amount != math.Trunc(l.Amount) {
		diags = append(diags, shared.Diagnostic{File: filename, Path: prefix + ".amount", Message: "requests limit amount must be an integer"})
	}
	if d, err := ParseDuration(l.Window); err != nil || d <= 0 {
		diags = append(diags, shared.Diagnostic{File: filename, Path: prefix + ".window", Message: "invalid window duration"})
	}
	if l.WindowMode != "" && l.WindowMode != PolicyWindowSliding && l.WindowMode != PolicyWindowFixed {
		diags = append(diags, shared.Diagnostic{File: filename, Path: prefix + ".window_mode", Message: fmt.Sprintf("unknown window mode %q", l.WindowMode)})
	}
	if l.Dynamic.Mode != "" && l.Dynamic.Mode != PolicyDynamicStatic && l.Dynamic.Mode != PolicyDynamicFairShare && l.Dynamic.Mode != PolicyDynamicElastic {
		diags = append(diags, shared.Diagnostic{File: filename, Path: prefix + ".dynamic.mode", Message: fmt.Sprintf("unknown dynamic mode %q", l.Dynamic.Mode)})
	}
	switch l.Action {
	case PolicyActionReject, PolicyActionThrottle, PolicyActionWarn:
	default:
		diags = append(diags, shared.Diagnostic{File: filename, Path: prefix + ".action", Message: fmt.Sprintf("unknown action %q", l.Action)})
	}
	if l.Status != 0 && (l.Status < 400 || l.Status > 599) {
		diags = append(diags, shared.Diagnostic{File: filename, Path: prefix + ".status", Message: "status must be between 400 and 599"})
	}
	if l.MaxWait != "" {
		if d, err := ParseDuration(l.MaxWait); err != nil || d <= 0 {
			diags = append(diags, shared.Diagnostic{File: filename, Path: prefix + ".max_wait", Message: "invalid max_wait duration"})
		}
	}
	if l.WarnHeader != "" && strings.TrimSpace(l.WarnHeader) == "" {
		diags = append(diags, shared.Diagnostic{File: filename, Path: prefix + ".warn_header", Message: "warn_header cannot be blank"})
	}
	pricingPath := prefix[:strings.LastIndex(prefix, ".")] + ".pricing"
	if l.Metric == PolicyMetricCostUSD && p.Pricing == nil {
		diags = append(diags, shared.Diagnostic{File: filename, Path: pricingPath, Message: "cost_usd limit requires pricing"})
	}
	if p.Pricing != nil {
		rates := []float64{
			p.Pricing.InputPerMillion, p.Pricing.OutputPerMillion,
			p.Pricing.CacheReadPerMillion, p.Pricing.CacheWritePerMillion,
			p.Pricing.ReasoningPerMillion,
		}
		valid, positive := true, false
		for _, r := range rates {
			if r < 0 || math.IsNaN(r) || math.IsInf(r, 0) {
				valid = false
				break
			}
			if r > 0 {
				positive = true
			}
		}
		if !valid {
			diags = append(diags, shared.Diagnostic{File: filename, Path: pricingPath, Message: "pricing rates must be non-negative"})
		} else if l.Metric == PolicyMetricCostUSD && !positive {
			diags = append(diags, shared.Diagnostic{File: filename, Path: pricingPath, Message: "cost_usd limit requires at least one positive pricing rate"})
		}
	}
	return diags
}

func isScalar(v any) bool {
	switch v.(type) {
	case string, bool, int, int64, uint64, float64, float32:
		return true
	}
	return false
}

// SortedGroupBy returns a sorted copy of fields for canonical bucket keys.
func SortedGroupBy(fields []string) []string {
	out := append([]string(nil), fields...)
	sort.Strings(out)
	return out
}

// LoadPoliciesFile reads and validates policies.yaml inside rootDir. A missing
// file is valid and returns an empty policy set.
func LoadPoliciesFile(rootDir string) (*PolicySet, []shared.Diagnostic, bool) {
	if strings.TrimSpace(rootDir) == "" {
		return emptyPolicySet(), nil, true
	}
	path := filepath.Join(rootDir, PoliciesFile)
	fi, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return emptyPolicySet(), nil, true
		}
		return nil, []shared.Diagnostic{{File: PoliciesFile, Path: "$", Message: "unreadable"}}, false
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return nil, []shared.Diagnostic{{File: PoliciesFile, Path: "$", Message: "symlink"}}, false
	}
	if fi.IsDir() {
		return nil, []shared.Diagnostic{{File: PoliciesFile, Path: "$", Message: "policies.yaml must be a regular file"}}, false
	}
	if fi.Size() > MaxFileBytes {
		return nil, []shared.Diagnostic{{File: PoliciesFile, Path: "$", Message: "file exceeds 256 KiB"}}, false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, []shared.Diagnostic{{File: PoliciesFile, Path: "$", Message: "unreadable"}}, false
	}
	set, diags := ValidatePoliciesBytes(PoliciesFile, data)
	if len(diags) > 0 {
		return nil, diags, false
	}
	return set, nil, true
}

func emptyPolicySet() *PolicySet {
	return &PolicySet{byID: map[string]*Policy{}}
}
