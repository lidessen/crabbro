// Package config loads, validates, stages, and atomically publishes
// gateway plans and routes as immutable snapshots.
package config

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/lidessen/crabbro/internal/gateway/clientid"
	"github.com/lidessen/crabbro/internal/gateway/protocol"
	"github.com/lidessen/crabbro/internal/shared"
	"github.com/lidessen/crabbro/internal/transform"
	"github.com/lidessen/crabbro/pkg/api"
)

const (
	KindPlan  = "gateway-plan"
	KindRoute = "gateway-route"

	ProtocolOpenAIChat      = protocol.ProtocolOpenAIChat
	ProtocolOpenAIResponses = protocol.ProtocolOpenAIResponses
	ProtocolAnthropic       = protocol.ProtocolAnthropic
	ProtocolGemini          = protocol.ProtocolGemini
	ProtocolTypeSafeJev     = protocol.ProtocolTypeSafeJev
	ProtocolOpenAIDecisions = protocol.ProtocolOpenAIDecisions
	ProtocolGeminiDecisions = protocol.ProtocolGeminiDecisions

	FamilyGenerative = protocol.FamilyGenerative
	FamilyDecision   = protocol.FamilyDecision

	TierFast     = "fast"
	TierStrong   = "strong"
	TierFrontier = "frontier"

	PresetBalanced       = "balanced"
	PresetQualityFirst   = "quality-first"
	PresetBurnExpiring   = "burn-expiring"
	PresetStrictFailover = "strict-failover"

	MaxFileBytes = 256 * 1024
	MaxPlans     = 64
	MaxRoutes    = 64

	DefaultTTFTTimeout = 5 * time.Minute
	DefaultIdleTimeout = 2 * time.Minute
	DefaultCacheTTL    = 5 * time.Minute
	DefaultTierTimeout = 800 * time.Millisecond
)

// AllProtocols lists the six supported wire protocols.
var AllProtocols = []string{
	ProtocolOpenAIChat,
	ProtocolOpenAIResponses,
	ProtocolAnthropic,
	ProtocolGemini,
	ProtocolTypeSafeJev,
	ProtocolOpenAIDecisions,
	ProtocolGeminiDecisions,
}

// ProtocolFamily returns the semantic family ("generative" or "decision") for proto.
func ProtocolFamily(proto string) string {
	if proto == ProtocolTypeSafeJev || proto == ProtocolOpenAIDecisions || proto == ProtocolGeminiDecisions {
		return FamilyDecision
	}
	for _, p := range AllProtocols {
		if p == proto {
			return FamilyGenerative
		}
	}
	return ""
}

// TierRank maps model tiers onto a comparable ordinal [1..3].
func TierRank(tier string) int {
	switch tier {
	case TierFast:
		return 1
	case TierStrong:
		return 2
	case TierFrontier:
		return 3
	default:
		return 2
	}
}

// ParseDuration parses Crabbro duration strings supporting ms, s, m, h, and d (24h).
func ParseDuration(raw string) (time.Duration, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, fmt.Errorf("empty duration")
	}
	if strings.HasSuffix(s, "d") {
		nStr := strings.TrimSuffix(s, "d")
		n, err := strconv.ParseInt(nStr, 10, 64)
		if err != nil || n < 0 {
			return 0, fmt.Errorf("invalid day duration %q", raw)
		}
		return time.Duration(n) * 24 * time.Hour, nil
	}
	return time.ParseDuration(s)
}

// Plan configures one coding plan or decision backend.
type Plan struct {
	Version           int                      `yaml:"version" json:"version"`
	ID                string                   `yaml:"id" json:"id"`
	Enabled           *bool                    `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	Direct            *DirectSpec              `yaml:"direct,omitempty" json:"direct,omitempty"`
	Description       string                   `yaml:"description,omitempty" json:"description,omitempty"`
	Billing           *api.PlanBilling         `yaml:"billing,omitempty" json:"billing,omitempty"`
	Provider          string                   `yaml:"provider,omitempty" json:"provider,omitempty"`
	Credential        string                   `yaml:"credential,omitempty" json:"credential,omitempty"`
	QuotaCredential   string                   `yaml:"quotaCredential,omitempty" json:"quotaCredential,omitempty"`
	SIWC              *SIWCSpec                `yaml:"siwc,omitempty" json:"siwc,omitempty"`
	ProxyURL          string                   `yaml:"proxyUrl,omitempty" json:"proxyUrl,omitempty"`
	Timeout           TimeoutSpec              `yaml:"timeout,omitempty" json:"timeout,omitempty"`
	Cache             CacheSpec                `yaml:"cache,omitempty" json:"cache,omitempty"`
	Limits            LimitsSpec               `yaml:"limits,omitempty" json:"limits,omitempty"`
	AutoReset         AutoResetSpec            `yaml:"autoReset,omitempty" json:"autoReset,omitempty"`
	QuotaReminder     QuotaReminderSpec        `yaml:"quotaReminder,omitempty" json:"quotaReminder,omitempty"`
	RequestTransform  transform.Spec           `yaml:"requestTransform,omitempty" json:"requestTransform,omitempty"`
	ResponseTransform transform.ResponseSpec   `yaml:"responseTransform,omitempty" json:"responseTransform,omitempty"`
	Offload           []PlanOffloadSpec        `yaml:"offload,omitempty" json:"offload,omitempty"`
	Endpoints         map[string]*EndpointSpec `yaml:"endpoints" json:"endpoints"`
	Models            map[string]*ModelSpec    `yaml:"models" json:"models"`
}

// SIWCSpec contains references to the stored session and persistent host ID.
type SIWCSpec struct {
	SessionRef string `yaml:"sessionRef" json:"sessionRef"`
	HostIDRef  string `yaml:"hostIdRef" json:"hostIdRef"`
}

// CredentialRef returns the secret reference used for the plan's login.
func (p *Plan) CredentialRef() string {
	if p == nil {
		return ""
	}
	if p.SIWC != nil {
		return p.SIWC.SessionRef
	}
	return p.Credential
}

// QuotaCredentialRef returns the secret reference used for provider quota and
// balance polling, preferring QuotaCredential when configured and falling back
// to CredentialRef.
func (p *Plan) QuotaCredentialRef() string {
	if p == nil {
		return ""
	}
	if p.QuotaCredential != "" {
		return p.QuotaCredential
	}
	return p.CredentialRef()
}

// IsEnabled reports whether the plan is active (defaults to true when omitted).
func (p *Plan) IsEnabled() bool {
	return p != nil && (p.Enabled == nil || *p.Enabled)
}

// DirectSpec controls direct plan addressing.
type DirectSpec struct {
	Enabled  *bool    `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	Profiles []string `yaml:"profiles,omitempty" json:"profiles,omitempty"`
	// FallbackRoute opts direct <plan>/<model> addressing into failover.
	// When empty (the default) direct addressing remains single-target with
	// maxAttempts 1. When set, the named enabled same-family route's targets
	// are appended after the direct target.
	FallbackRoute string `yaml:"fallbackRoute,omitempty" json:"fallbackRoute,omitempty"`
}

// DirectEnabled reports whether direct addressing is available.
func (p *Plan) DirectEnabled() bool {
	return p.IsEnabled() && (p.Direct == nil || p.Direct.Enabled == nil || *p.Direct.Enabled)
}

// DirectFallbackRoute returns the explicit opt-in fallback route for direct
// addressing, or "" when direct addressing stays single-target.
func (p *Plan) DirectFallbackRoute() string {
	if p == nil || p.Direct == nil {
		return ""
	}
	return p.Direct.FallbackRoute
}

// AllowsDirectProfile reports whether profile may directly address this plan.
func (p *Plan) AllowsDirectProfile(profile string) bool {
	if p == nil {
		return false
	}
	if p.Direct == nil || len(p.Direct.Profiles) == 0 {
		return true
	}
	for _, v := range p.Direct.Profiles {
		if v == profile {
			return true
		}
	}
	return false
}

// TimeoutSpec configures upstream time budgets for a plan.
type TimeoutSpec struct {
	TTFT string `yaml:"ttft,omitempty" json:"ttft,omitempty"`
	Idle string `yaml:"idle,omitempty" json:"idle,omitempty"`
}

// TTFTDuration returns the configured time-to-first-token timeout or the default.
func (t TimeoutSpec) TTFTDuration() time.Duration {
	if t.TTFT == "" {
		return DefaultTTFTTimeout
	}
	if d, err := ParseDuration(t.TTFT); err == nil && d > 0 {
		return d
	}
	return DefaultTTFTTimeout
}

// IdleDuration returns the configured idle stream timeout or the default.
func (t TimeoutSpec) IdleDuration() time.Duration {
	if t.Idle == "" {
		return DefaultIdleTimeout
	}
	if d, err := ParseDuration(t.Idle); err == nil && d > 0 {
		return d
	}
	return DefaultIdleTimeout
}

// CacheSpec declares prompt-cache TTL defaults for a plan.
type CacheSpec struct {
	TTL string `yaml:"ttl,omitempty" json:"ttl,omitempty"`
}

// TTLDuration returns the configured prompt-cache TTL or DefaultCacheTTL.
func (c CacheSpec) TTLDuration() time.Duration {
	if c.TTL == "" {
		return DefaultCacheTTL
	}
	if d, err := ParseDuration(c.TTL); err == nil && d > 0 {
		return d
	}
	return DefaultCacheTTL
}

// AutoResetSpec opts a plan into automatic provider reset-coupon redemption.
// It is strictly opt-in: without enabled=true the gateway never redeems
// coupons on its own. Reset coupons are provider-private; no coupon
// identifier ever leaves the quota package.
type AutoResetSpec struct {
	Enabled        bool          `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	Scopes         []string      `yaml:"scopes,omitempty" json:"scopes,omitempty"`
	ExpiringWithin string        `yaml:"expiringWithin,omitempty" json:"expiringWithin,omitempty"`
	MinInterval    string        `yaml:"minInterval,omitempty" json:"minInterval,omitempty"`
	Safeguard      SafeguardSpec `yaml:"safeguard,omitempty" json:"safeguard,omitempty"`
}

// Defaults for the opt-in pre-expiry auto-reset safeguard.
const (
	DefaultSafeguardLeadTime       = 30 * time.Minute
	DefaultSafeguardMinUsedPercent = 80.0
	DefaultQuotaReminderLeadTime   = 24 * time.Hour
)

// SafeguardSpec opts into proactive redemption before a reset coupon expires.
// It is disabled by default and only applies when autoReset is also enabled.
// The usage threshold is evaluated against the window the coupon resets, so a
// weekly coupon is never spent merely to recover a five-hour window while the
// weekly window still has plenty of quota left.
type SafeguardSpec struct {
	Enabled        bool    `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	LeadTime       string  `yaml:"leadTime,omitempty" json:"leadTime,omitempty"`
	MinUsedPercent float64 `yaml:"minUsedPercent,omitempty" json:"minUsedPercent,omitempty"`
}

// LeadTimeDuration returns the pre-expiry trigger horizon, defaulting to 30m.
func (s SafeguardSpec) LeadTimeDuration() time.Duration {
	if s.LeadTime == "" {
		return DefaultSafeguardLeadTime
	}
	if d, err := ParseDuration(s.LeadTime); err == nil && d > 0 {
		return d
	}
	return DefaultSafeguardLeadTime
}

// EffectiveMinUsedPercent returns the usage percentage required to spend an
// expiring coupon, defaulting to 80%. Values outside (0,100) fall back to the
// default (config validation rejects them before they reach a live snapshot).
func (s SafeguardSpec) EffectiveMinUsedPercent() float64 {
	if s.MinUsedPercent <= 0 {
		return DefaultSafeguardMinUsedPercent
	}
	if s.MinUsedPercent >= 100 {
		return 99
	}
	return s.MinUsedPercent
}

// QuotaReminderSpec configures proactive expiry notifications for a plan.
// Events are emitted once per coupon (or underutilized window) when its
// expiry enters the lead time.
type QuotaReminderSpec struct {
	LeadTime string `yaml:"leadTime,omitempty" json:"leadTime,omitempty"`
}

// LeadTimeDuration returns the reminder horizon, defaulting to 24h.
func (r QuotaReminderSpec) LeadTimeDuration() time.Duration {
	if r.LeadTime == "" {
		return DefaultQuotaReminderLeadTime
	}
	if d, err := ParseDuration(r.LeadTime); err == nil && d > 0 {
		return d
	}
	return DefaultQuotaReminderLeadTime
}

// Built-in reset scopes. Providers can also define their own scope names.
const (
	AutoResetScopeFiveHour = "fiveHour"
	AutoResetScopeWeekly   = "weekly"
	AutoResetScopeDaily    = "daily"
	AutoResetScopeMonthly  = "monthly"
)

// ValidResetScope reports whether scope names a window rather than selecting any window.
func ValidResetScope(scope string) bool {
	return strings.TrimSpace(scope) != "" && !strings.ContainsRune(scope, 0)
}

// EffectiveAutoResetScopes returns the configured scopes (deduplicated),
// defaulting to both supported windows when omitted.
func (a AutoResetSpec) EffectiveAutoResetScopes() []string {
	var out []string
	for _, s := range a.Scopes {
		if !ValidResetScope(s) {
			continue
		}
		dup := false
		for _, existing := range out {
			if existing == s {
				dup = true
				break
			}
		}
		if !dup {
			out = append(out, s)
		}
	}
	if len(out) == 0 {
		return []string{AutoResetScopeFiveHour, AutoResetScopeWeekly}
	}
	return out
}

// AllowsAutoResetScope reports whether scope may be auto-redeemed.
func (a AutoResetSpec) AllowsAutoResetScope(scope string) bool {
	for _, s := range a.EffectiveAutoResetScopes() {
		if s == scope {
			return true
		}
	}
	return false
}

// ExpiringWithinDuration returns the coupon expiry horizon. Zero means any
// available coupon qualifies regardless of when it expires.
func (a AutoResetSpec) ExpiringWithinDuration() time.Duration {
	if a.ExpiringWithin == "" {
		return 0
	}
	if d, err := ParseDuration(a.ExpiringWithin); err == nil && d > 0 {
		return d
	}
	return 0
}

// MinIntervalDuration returns the anti-double-spend cooldown between automatic
// redemptions, defaulting to 5m.
func (a AutoResetSpec) MinIntervalDuration() time.Duration {
	if a.MinInterval == "" {
		return 5 * time.Minute
	}
	if d, err := ParseDuration(a.MinInterval); err == nil && d > 0 {
		return d
	}
	return 5 * time.Minute
}

// LimitsSpec configures rate, trunk-reservation, and rolling-window budgets for a plan.
type LimitsSpec struct {
	RPM         int          `yaml:"rpm,omitempty" json:"rpm,omitempty"`
	TPM         int          `yaml:"tpm,omitempty" json:"tpm,omitempty"`
	Concurrency int          `yaml:"concurrency,omitempty" json:"concurrency,omitempty"`
	ReservePct  *float64     `yaml:"reservePct,omitempty" json:"reservePct,omitempty"`
	Windows     []WindowSpec `yaml:"windows,omitempty" json:"windows,omitempty"`
}

// TokenPricing converts token usage into USD for local maxUsd quota windows.
type TokenPricing struct {
	InputPerMillion      float64 `yaml:"inputPerMillion,omitempty" json:"inputPerMillion,omitempty"`
	OutputPerMillion     float64 `yaml:"outputPerMillion,omitempty" json:"outputPerMillion,omitempty"`
	CacheReadPerMillion  float64 `yaml:"cacheReadPerMillion,omitempty" json:"cacheReadPerMillion,omitempty"`
	CacheWritePerMillion float64 `yaml:"cacheWritePerMillion,omitempty" json:"cacheWritePerMillion,omitempty"`
	ReasoningPerMillion  float64 `yaml:"reasoningPerMillion,omitempty" json:"reasoningPerMillion,omitempty"`
}

// Cost computes the USD cost of usage under this pricing table.
func (p *TokenPricing) Cost(usage shared.TokenUsage) float64 {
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

// HasPositiveRate reports whether at least one token pricing rate is strictly positive.
func (p *TokenPricing) HasPositiveRate() bool {
	if p == nil {
		return false
	}
	return p.InputPerMillion > 0 ||
		p.OutputPerMillion > 0 ||
		p.CacheReadPerMillion > 0 ||
		p.CacheWritePerMillion > 0 ||
		p.ReasoningPerMillion > 0
}

// DefaultTierPricing returns conservative built-in USD reference rates per
// million tokens when a model has no explicit pricing metadata configured.
func DefaultTierPricing(tier string) *TokenPricing {
	switch strings.ToLower(strings.TrimSpace(tier)) {
	case TierFrontier:
		return &TokenPricing{
			InputPerMillion:      3.0,
			OutputPerMillion:     15.0,
			CacheReadPerMillion:  0.3,
			CacheWritePerMillion: 3.75,
			ReasoningPerMillion:  15.0,
		}
	case TierFast:
		return &TokenPricing{
			InputPerMillion:      0.25,
			OutputPerMillion:     1.0,
			CacheReadPerMillion:  0.025,
			CacheWritePerMillion: 0.3,
			ReasoningPerMillion:  1.0,
		}
	default:
		return &TokenPricing{
			InputPerMillion:      1.0,
			OutputPerMillion:     4.0,
			CacheReadPerMillion:  0.1,
			CacheWritePerMillion: 1.25,
			ReasoningPerMillion:  4.0,
		}
	}
}

// ConfiguredModelPricing returns explicitly configured USD pricing for a
// model/plan pair (from model overrides, models.yaml, or plan window pricing),
// or nil when no explicit rate is configured.
func ConfiguredModelPricing(model *ModelSpec, plan *Plan) *TokenPricing {
	if model != nil && model.Pricing != nil && model.Pricing.HasPositiveRate() {
		return model.Pricing
	}
	if plan != nil {
		for _, w := range plan.Limits.Windows {
			if w.Pricing != nil && w.Pricing.HasPositiveRate() {
				return w.Pricing
			}
		}
	}
	return nil
}

// ResolveModelPricing returns the effective USD pricing table for one served
// model/plan pair: explicit model pricing, then plan window pricing, then
// built-in tier reference pricing.
func ResolveModelPricing(model *ModelSpec, plan *Plan) *TokenPricing {
	if p := ConfiguredModelPricing(model, plan); p != nil {
		return p
	}
	tier := TierStrong
	if model != nil {
		tier = model.EffectiveTier()
	}
	return DefaultTierPricing(tier)
}

// Clone returns a shallow copy of p, or nil when p is nil.
func (p *TokenPricing) Clone() *TokenPricing {
	if p == nil {
		return nil
	}
	cp := *p
	return &cp
}

// WindowSpec configures one rolling or fixed quota window.
type WindowSpec struct {
	Name          string        `yaml:"name,omitempty" json:"name,omitempty"`
	Duration      string        `yaml:"duration" json:"duration"`
	MaxTokens     int64         `yaml:"maxTokens,omitempty" json:"maxTokens,omitempty"`
	MaxRequests   int64         `yaml:"maxRequests,omitempty" json:"maxRequests,omitempty"`
	MaxUSD        float64       `yaml:"maxUsd,omitempty" json:"maxUsd,omitempty"`
	Pricing       *TokenPricing `yaml:"pricing,omitempty" json:"pricing,omitempty"`
	ResetSchedule string        `yaml:"resetSchedule,omitempty" json:"resetSchedule,omitempty"`
	Mode          string        `yaml:"mode,omitempty" json:"mode,omitempty"`
}

// DurationVal parses Duration or returns 0 on error.
func (w WindowSpec) DurationVal() time.Duration {
	d, _ := ParseDuration(w.Duration)
	return d
}

// EffectiveMode returns "soft" or "hard".
func (w WindowSpec) EffectiveMode() string {
	if w.Mode == "hard" {
		return "hard"
	}
	return "soft"
}

// EndpointSpec configures one wire-protocol endpoint for a plan.
type EndpointSpec struct {
	ResponseTransform transform.ResponseSpec `yaml:"responseTransform,omitempty" json:"responseTransform,omitempty"`
	RequestTransform  transform.Spec         `yaml:"requestTransform,omitempty" json:"requestTransform,omitempty"`
	BaseURL           string                 `yaml:"baseUrl" json:"baseUrl"`
	AuthHeader        string                 `yaml:"authHeader,omitempty" json:"authHeader,omitempty"`
	AuthPrefix        string                 `yaml:"authPrefix,omitempty" json:"authPrefix,omitempty"`
	Headers           map[string]string      `yaml:"headers,omitempty" json:"headers,omitempty"`
	APIVersion        string                 `yaml:"apiVersion,omitempty" json:"apiVersion,omitempty"`
}

// CodecAuth exposes endpoint authentication settings to transport codecs.
func (e *EndpointSpec) CodecAuth() (string, string, string, map[string]string) {
	if e == nil {
		return "", "", "", nil
	}
	return e.AuthHeader, e.AuthPrefix, e.APIVersion, e.Headers
}

// ModelSpec describes a model offered on a plan.
type ModelSpec struct {
	ResponseTransform transform.ResponseSpec `yaml:"responseTransform,omitempty" json:"responseTransform,omitempty"`
	RequestTransform  transform.Spec         `yaml:"requestTransform,omitempty" json:"requestTransform,omitempty"`
	Endpoints         []string               `yaml:"endpoints,omitempty" json:"endpoints,omitempty"`
	ModelFamily       string                 `yaml:"modelFamily,omitempty" json:"modelFamily,omitempty"`
	Tier              string                 `yaml:"tier,omitempty" json:"tier,omitempty"`
	CodingScore       *float64               `yaml:"codingScore,omitempty" json:"codingScore,omitempty"`
	ContextWindow     int                    `yaml:"contextWindow,omitempty" json:"contextWindow,omitempty"`
	MaxOutputTokens   int                    `yaml:"maxOutputTokens,omitempty" json:"maxOutputTokens,omitempty"`
	CacheTTL          string                 `yaml:"cacheTtl,omitempty" json:"cacheTtl,omitempty"`
	Pricing           *TokenPricing          `yaml:"pricing,omitempty" json:"pricing,omitempty"`
	Capabilities      Capabilities           `yaml:"capabilities,omitempty" json:"capabilities,omitempty"`
	ExtraBody         map[string]any         `yaml:"extraBody,omitempty" json:"extraBody,omitempty"`

	contextWindowFallback bool
}

// HasKnownContextWindow reports whether ContextWindow came from explicit
// metadata (provider catalog, models.yaml, or plan config) rather than the
// guessed universal fallback limit.
func (m *ModelSpec) HasKnownContextWindow() bool {
	return m != nil && m.ContextWindow > 0 && !m.contextWindowFallback
}

// EffectiveTier returns the model tier, defaulting to strong.
func (m *ModelSpec) EffectiveTier() string {
	if m == nil || m.Tier == "" {
		return TierStrong
	}
	return m.Tier
}

// EffectiveCodingScore returns the coding score [0,1], defaulting to 0.7.
func (m *ModelSpec) EffectiveCodingScore() float64 {
	if m == nil || m.CodingScore == nil {
		return 0.7
	}
	return *m.CodingScore
}

// EffectiveCacheTTL resolves model TTL -> plan TTL -> default TTL.
func (m *ModelSpec) EffectiveCacheTTL(plan *Plan) time.Duration {
	if m != nil && m.CacheTTL != "" {
		if d, err := ParseDuration(m.CacheTTL); err == nil && d > 0 {
			return d
		}
	}
	if plan != nil {
		return plan.Cache.TTLDuration()
	}
	return DefaultCacheTTL
}

// Capabilities declares feature support for a model.
type Capabilities struct {
	Tools            bool  `yaml:"tools,omitempty" json:"tools,omitempty"`
	CountTokens      *bool `yaml:"countTokens,omitempty" json:"countTokens,omitempty"`
	WebSearch        bool  `yaml:"webSearch,omitempty" json:"webSearch,omitempty"`
	Vision           bool  `yaml:"vision,omitempty" json:"vision,omitempty"`
	Thinking         bool  `yaml:"thinking,omitempty" json:"thinking,omitempty"`
	StructuredOutput bool  `yaml:"structuredOutput,omitempty" json:"structuredOutput,omitempty"`
	PromptCache      *bool `yaml:"promptCache,omitempty" json:"promptCache,omitempty"`
}

// AllowsPromptCache permits cache affinity unless the model explicitly disables it.
func (m *ModelSpec) AllowsPromptCache() bool {
	return m != nil && (m.Capabilities.PromptCache == nil || *m.Capabilities.PromptCache)
}

// AllowsCountTokens preserves native counting for existing Anthropic models.
func (m *ModelSpec) AllowsCountTokens() bool {
	return m != nil && (m.Capabilities.CountTokens == nil || *m.Capabilities.CountTokens)
}

// Route maps incoming client requests onto an ordered pool of plan/model targets.
type Route struct {
	Version     int         `yaml:"version" json:"version"`
	ID          string      `yaml:"id" json:"id"`
	Enabled     *bool       `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	Description string      `yaml:"description,omitempty" json:"description,omitempty"`
	Priority    int         `yaml:"priority,omitempty" json:"priority,omitempty"`
	Family      string      `yaml:"family,omitempty" json:"family,omitempty"`
	Match       RouteMatch  `yaml:"match" json:"match"`
	Policy      RoutePolicy `yaml:"policy,omitempty" json:"policy,omitempty"`
	Targets     []Target    `yaml:"targets" json:"targets"`
}

// IsEnabled reports whether the route is active (defaults to true when omitted).
func (r *Route) IsEnabled() bool {
	return r != nil && (r.Enabled == nil || *r.Enabled)
}

// EffectiveFamily returns "generative" or "decision".
func (r *Route) EffectiveFamily() string {
	if r != nil && r.Family == FamilyDecision {
		return FamilyDecision
	}
	return FamilyGenerative
}

// RouteMatch selects requests by profile, protocol, and requested model glob.
type RouteMatch struct {
	Operations []string `yaml:"operations,omitempty" json:"operations,omitempty"`
	Profiles   []string `yaml:"profiles,omitempty" json:"profiles,omitempty"`
	Protocols  []string `yaml:"protocols,omitempty" json:"protocols,omitempty"`
	Models     []string `yaml:"models,omitempty" json:"models,omitempty"`
}

// RoutePolicy configures scheduling weights, translation, failover, and tiering.
type RoutePolicy struct {
	RequestedTier        string       `yaml:"requestedTier,omitempty" json:"requestedTier,omitempty"`
	Preset               string       `yaml:"preset,omitempty" json:"preset,omitempty"`
	Weights              WeightsSpec  `yaml:"weights,omitempty" json:"weights,omitempty"`
	PreferNativeProtocol *bool        `yaml:"preferNativeProtocol,omitempty" json:"preferNativeProtocol,omitempty"`
	AllowCrossProtocol   *bool        `yaml:"allowCrossProtocol,omitempty" json:"allowCrossProtocol,omitempty"`
	AllowEmulation       bool         `yaml:"allowEmulation,omitempty" json:"allowEmulation,omitempty"`
	MaxAttempts          int          `yaml:"maxAttempts,omitempty" json:"maxAttempts,omitempty"`
	CacheTTLOverride     string       `yaml:"cacheTtlOverride,omitempty" json:"cacheTtlOverride,omitempty"`
	Advisor              *AdvisorSpec `yaml:"advisor,omitempty" json:"advisor,omitempty"`
	// AdvisorRoute is the legacy single-route spelling.
	AdvisorRoute    string              `yaml:"advisorRoute,omitempty" json:"advisorRoute,omitempty"`
	SemanticTiering SemanticTieringSpec `yaml:"semanticTiering,omitempty" json:"semanticTiering,omitempty"`
}

const (
	AdvisorContextConversation = "conversation"
	AdvisorContextTranscript   = "transcript"
)

// AdvisorSpec authorizes the client model IDs and context used for local advice.
type AdvisorSpec struct {
	Enabled     bool              `yaml:"enabled" json:"enabled"`
	ContextMode string            `yaml:"contextMode,omitempty" json:"contextMode,omitempty"`
	Models      map[string]string `yaml:"models,omitempty" json:"models,omitempty"`
}

// EffectivePreset returns the route's preset name, defaulting to balanced.
func (p RoutePolicy) EffectivePreset() string {
	if p.Preset == "" {
		return PresetBalanced
	}
	return p.Preset
}

// PreferNative reports whether same-protocol endpoints are preferred.
func (p RoutePolicy) PreferNative() bool {
	return p.PreferNativeProtocol == nil || *p.PreferNativeProtocol
}

// CrossProtocolAllowed reports whether cross-protocol GenIR translation is allowed.
func (p RoutePolicy) CrossProtocolAllowed() bool {
	return p.AllowCrossProtocol == nil || *p.AllowCrossProtocol
}

// EffectiveMaxAttempts returns MaxAttempts or default 3.
func (p RoutePolicy) EffectiveMaxAttempts() int {
	if p.MaxAttempts <= 0 {
		return 3
	}
	return p.MaxAttempts
}

// WeightsSpec overrides individual preset objective weights.
type WeightsSpec struct {
	Quality  *float64 `yaml:"quality,omitempty" json:"quality,omitempty"`
	Cache    *float64 `yaml:"cache,omitempty" json:"cache,omitempty"`
	Quota    *float64 `yaml:"quota,omitempty" json:"quota,omitempty"`
	Protocol *float64 `yaml:"protocol,omitempty" json:"protocol,omitempty"`
}

// SemanticTieringSpec configures optional cold-boundary demand classification.
type SemanticTieringSpec struct {
	Enabled         bool     `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	DecisionRoute   string   `yaml:"decisionRoute,omitempty" json:"decisionRoute,omitempty"`
	Timeout         string   `yaml:"timeout,omitempty" json:"timeout,omitempty"`
	MinConfidence   *float64 `yaml:"minConfidence,omitempty" json:"minConfidence,omitempty"`
	MaxCacheGravity *float64 `yaml:"maxCacheGravity,omitempty" json:"maxCacheGravity,omitempty"`
}

// EffectiveDecisionRoute returns the route ID for tiering, defaulting to "decision".
func (s SemanticTieringSpec) EffectiveDecisionRoute() string {
	if s.DecisionRoute == "" {
		return "decision"
	}
	return s.DecisionRoute
}

// TimeoutDuration returns the configured tiering deadline or DefaultTierTimeout.
func (s SemanticTieringSpec) TimeoutDuration() time.Duration {
	if s.Timeout == "" {
		return DefaultTierTimeout
	}
	if d, err := ParseDuration(s.Timeout); err == nil && d > 0 {
		return d
	}
	return DefaultTierTimeout
}

// EffectiveMinConfidence returns MinConfidence or 0.7.
func (s SemanticTieringSpec) EffectiveMinConfidence() float64 {
	if s.MinConfidence == nil {
		return 0.7
	}
	return *s.MinConfidence
}

// EffectiveMaxCacheGravity returns MaxCacheGravity or 0.35.
func (s SemanticTieringSpec) EffectiveMaxCacheGravity() float64 {
	if s.MaxCacheGravity == nil {
		return 0.35
	}
	return *s.MaxCacheGravity
}

// DeprecatedFallbackPriority is the legacy target.priority threshold that is
// temporarily treated as an alias for target.fallback: true when fallback is
// false, keeping unmigrated balanced routes out of Band 0 during transition.
const DeprecatedFallbackPriority = 150

// Target names one (plan, model) destination in a Route.
type Target struct {
	Plan             string   `yaml:"plan" json:"plan"`
	Model            string   `yaml:"model" json:"model"`
	EndpointProtocol string   `yaml:"endpointProtocol,omitempty" json:"endpointProtocol,omitempty"`
	Priority         int      `yaml:"priority,omitempty" json:"priority,omitempty"`
	Weight           float64  `yaml:"weight,omitempty" json:"weight,omitempty"`
	Fallback         bool     `yaml:"fallback,omitempty" json:"fallback,omitempty"`
	Enabled          *bool    `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	MinRemainingPct  *float64 `yaml:"minRemainingPct,omitempty" json:"minRemainingPct,omitempty"`
	MinContextTokens int      `yaml:"minContextTokens,omitempty" json:"minContextTokens,omitempty"`
	MaxContextTokens int      `yaml:"maxContextTokens,omitempty" json:"maxContextTokens,omitempty"`
	WhenTier         []string `yaml:"whenTier,omitempty" json:"whenTier,omitempty"`
}

// IsEnabled reports whether this target is active (defaults to true).
func (t Target) IsEnabled() bool {
	return t.Enabled == nil || *t.Enabled
}

// IsFallback reports whether this target is marked as an off-contract or
// cross-family fallback. During transition, deprecated Priority >= 150 is
// treated as an alias for Fallback when Fallback is false.
func (t Target) IsFallback() bool {
	return t.Fallback || t.Priority >= DeprecatedFallbackPriority
}

// Snapshot is an immutable, validated view of all loaded gateway plans and routes.
type Snapshot struct {
	Generation    uint64
	Plans         map[string]*Plan   // enabled plans
	AllPlans      map[string]*Plan   // all parsed plans (enabled and disabled)
	Routes        []*Route           // enabled routes sorted ascending by Priority, ID
	AllRoutes     []*Route           // all parsed routes
	ModelsCatalog *ModelCatalog      // optional declarative models.yaml catalog
	Policies      *PolicySet         // optional declarative policies.yaml policies
	Clients       *clientid.Resolver // optional declarative clients.yaml + built-ins
	Diagnostics   []shared.Diagnostic
}

// EffectiveClients returns the snapshot's client resolver or the built-in default.
func (s *Snapshot) EffectiveClients() *clientid.Resolver {
	if s != nil && s.Clients != nil {
		return s.Clients
	}
	return clientid.DefaultResolver()
}

// FileStatus reports live/draft status and diagnostics for one gateway config file.
type FileStatus struct {
	Kind        string              `json:"kind"`
	ID          string              `json:"id"`
	Live        bool                `json:"live"`
	Draft       bool                `json:"draft"`
	Enabled     bool                `json:"enabled"`
	Diagnostics []shared.Diagnostic `json:"diagnostics,omitempty"`
}
