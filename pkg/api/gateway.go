package api

import "time"

// TokenUsage records token counters reported by or tapped from an LLM backend.
type TokenUsage struct {
	InputTokens      int64 `json:"inputTokens"`
	OutputTokens     int64 `json:"outputTokens"`
	CacheReadTokens  int64 `json:"cacheReadTokens,omitempty"`
	CacheWriteTokens int64 `json:"cacheWriteTokens,omitempty"`
	ReasoningTokens  int64 `json:"reasoningTokens,omitempty"`
}

// Total returns InputTokens + OutputTokens + CacheReadTokens + CacheWriteTokens + ReasoningTokens.
func (u TokenUsage) Total() int64 {
	return u.InputTokens + u.OutputTokens + u.CacheReadTokens + u.CacheWriteTokens + u.ReasoningTokens
}

// Congestion levels reported by the navigation cost model. `blocked` marks a
// lane that is cooling, demoted, or otherwise rejected; the other three
// describe live load on routable lanes.
const (
	NavCongestionClear     = "clear"
	NavCongestionModerate  = "moderate"
	NavCongestionCongested = "congested"
	NavCongestionBlocked   = "blocked"
)

// Navigation profiles. `fastest` serves interactive foreground traffic;
// `economy` serves `:background` work and soaks slower, underutilized, or
// expiring-quota lanes while keeping fast lanes clear.
const (
	NavProfileFastest = "fastest"
	NavProfileEconomy = "economy"
)

// Navigation band names for strict economic/fallback ordering on balanced routes.
const (
	NavBandPrimary       = "primary"
	NavBandReserved      = "reserved"
	NavBandSoftExhausted = "soft_exhausted"
	NavBandFallback      = "fallback"
	NavBandMetered       = "metered"
)

// NavCostBreakdown expresses one candidate's routing cost as equivalent
// travel time in seconds (lower is better), the way a GPS router prices a
// road: free-flow ETA plus queueing, tolls, incidents, and lane-change
// savings. Negative components are savings (quota rebate, warm-cache lane
// keeping). TotalCostSec is the sum of all components.
type NavCostBreakdown struct {
	Profile          string  `json:"profile"`
	Congestion       string  `json:"congestion"`
	Band             string  `json:"band,omitempty"`
	BaseETASec       float64 `json:"baseEtaSec"`
	QueueSec         float64 `json:"queueSec"`
	QuotaTollSec     float64 `json:"quotaTollSec"`
	IncidentSec      float64 `json:"incidentSec"`
	CrossProtocolSec float64 `json:"crossProtocolSec"`
	PriorityBiasSec  float64 `json:"priorityBiasSec"`
	CacheSavingSec   float64 `json:"cacheSavingSec"`
	TierGuardSec     float64 `json:"tierGuardSec"`
	ReservationSec   float64 `json:"reservationSec"`
	TotalCostSec     float64 `json:"totalCostSec"`
	PaceRatio        float64 `json:"paceRatio,omitempty"`
	ReservePct       float64 `json:"reservePct,omitempty"`
	ReservedOverflow bool    `json:"reservedOverflow,omitempty"`
	ReserveUnknown   bool    `json:"reserveUnknown,omitempty"`
	SoftExhausted    bool    `json:"softExhausted,omitempty"`
}

// CandidateScores records the multi-objective utility breakdown for one target.
type CandidateScores struct {
	Quality    float64 `json:"quality"`
	Cache      float64 `json:"cache"`
	Continuity float64 `json:"continuity,omitempty"`
	Quota      float64 `json:"quota"`
	Protocol   float64 `json:"protocol"`
	Priority   float64 `json:"priority,omitempty"`
	Weight     float64 `json:"weight,omitempty"`
	Health     float64 `json:"health"`
	Total      float64 `json:"total"`
}

// CandidateDecision describes one candidate evaluated by the gateway router.
type CandidateDecision struct {
	Plan           string            `json:"plan"`
	Model          string            `json:"model"`
	Protocol       string            `json:"protocol"`
	NativeProtocol bool              `json:"nativeProtocol"`
	Eligible       bool              `json:"eligible"`
	RejectReason   string            `json:"rejectReason,omitempty"`
	Scores         CandidateScores   `json:"scores"`
	Nav            *NavCostBreakdown `json:"navCost,omitempty"`
}

// RouteDecision captures the explainable routing outcome for a gateway exchange.
type RouteDecision struct {
	Resolution       string              `json:"resolution,omitempty"`
	RouteID          string              `json:"routeId"`
	TurnPhase        string              `json:"turnPhase"`
	SessionKey       string              `json:"sessionKey,omitempty"`
	DemandTier       string              `json:"demandTier"`
	SemanticTierUsed bool                `json:"semanticTierUsed"`
	CacheWarmAgeSec  int64               `json:"cacheWarmAgeSec,omitempty"`
	CacheGravityMax  float64             `json:"cacheGravityMax,omitempty"`
	Candidates       []CandidateDecision `json:"candidates,omitempty"`
}

// GatewayAttempt records a single upstream dispatch attempt during failover.
type GatewayAttempt struct {
	CredentialRef   string `json:"credentialRef,omitempty"`
	Plan            string `json:"plan"`
	Model           string `json:"model"`
	Protocol        string `json:"protocol"`
	Status          int    `json:"status,omitempty"`
	ErrorKind       string `json:"errorKind,omitempty"`
	ErrorMessage    string `json:"errorMessage,omitempty"`
	LatencyMs       int64  `json:"latencyMs,omitempty"`
	TTFTMs          int64  `json:"ttftMs,omitempty"`
	CooldownApplied string `json:"cooldownApplied,omitempty"`
}

// GatewayTrace is attached to captured gateway exchanges.
type GatewayTrace struct {
	Profile          string           `json:"profile,omitempty"`
	RouteID          string           `json:"routeId,omitempty"`
	Family           string           `json:"family,omitempty"`
	IngressProtocol  string           `json:"ingressProtocol,omitempty"`
	RequestedModel   string           `json:"requestedModel,omitempty"`
	ChosenPlan       string           `json:"chosenPlan,omitempty"`
	ChosenModel      string           `json:"chosenModel,omitempty"`
	UpstreamProtocol string           `json:"upstreamProtocol,omitempty"`
	Translated       bool             `json:"translated,omitempty"`
	DecisionMode     string           `json:"decisionMode,omitempty"`
	Calibrated       *bool            `json:"calibrated,omitempty"`
	TurnPhase        string           `json:"turnPhase,omitempty"`
	SessionKey       string           `json:"sessionKey,omitempty"`
	CacheGravity     float64          `json:"cacheGravity,omitempty"`
	RouteDecision    *RouteDecision   `json:"routeDecision,omitempty"`
	Attempts         []GatewayAttempt `json:"attempts,omitempty"`
	Usage            *TokenUsage      `json:"usage,omitempty"`
}

// SecretSummary describes a stored secret without revealing its value.
type SecretSummary struct {
	Name      string    `json:"name"`
	UpdatedAt time.Time `json:"updatedAt"`
	SizeBytes int64     `json:"sizeBytes"`
}

// SecretListResponse is returned by GET /v1/secrets.
type SecretListResponse struct {
	Secrets []SecretSummary `json:"secrets"`
}

// GatewayStatusResponse is returned by GET /v1/gateway/status.
type GatewayStatusResponse struct {
	Enabled            bool         `json:"enabled"`
	ListenAddr         string       `json:"listenAddr,omitempty"`
	SnapshotGeneration uint64       `json:"snapshotGeneration"`
	PlanCount          int          `json:"planCount"`
	RouteCount         int          `json:"routeCount"`
	HealthyPlans       int          `json:"healthyPlans"`
	CoolingPlans       int          `json:"coolingPlans"`
	Diagnostics        []Diagnostic `json:"diagnostics,omitempty"`
}

// GatewayWindowUsage reports rolling consumption against a declared plan window.
type GatewayWindowUsage struct {
	Name           string  `json:"name,omitempty"`
	Duration       string  `json:"duration"`
	Mode           string  `json:"mode,omitempty"`
	UsedTokens     int64   `json:"usedTokens"`
	MaxTokens      int64   `json:"maxTokens,omitempty"`
	UsedRequests   int64   `json:"usedRequests"`
	MaxRequests    int64   `json:"maxRequests,omitempty"`
	UsedUSD        float64 `json:"usedUsd,omitempty"`
	MaxUSD         float64 `json:"maxUsd,omitempty"`
	RemainingRatio float64 `json:"remainingRatio"`
	TimeLeftRatio  float64 `json:"timeLeftRatio"`
	Surplus        float64 `json:"surplus"`
	ResetAt        string  `json:"resetAt,omitempty"`
	Source         string  `json:"source"`
}

// WindowTrend describes consumption pace within a provider window.
type WindowTrend struct {
	WindowHours     float64  `json:"windowHours"`
	ElapsedPct      float64  `json:"elapsedPct"`
	ProjectedEndPct *float64 `json:"projectedEndPct,omitempty"`
	PaceDeltaPct    *float64 `json:"paceDeltaPct,omitempty"`
	RemainingPct    *float64 `json:"remainingPct,omitempty"`
	Status          string   `json:"status"`
}

// RemoteQuotaWindow describes a provider-reported usage window. Note carries
// a sanitized provider remark for windows whose usage cannot be reduced to a
// percentage (e.g. a Vercel token pass reporting only remaining credit).
type RemoteQuotaWindow struct {
	Trend    *WindowTrend `json:"trend,omitempty"`
	Name     string       `json:"name"`
	Scope    string       `json:"scope,omitempty"`
	Models   []string     `json:"models,omitempty"`
	UsagePct *float64     `json:"usagePct,omitempty"`
	Note     string       `json:"note,omitempty"`
	ResetAt  *time.Time   `json:"resetAt,omitempty"`
}

// RemoteResetCoupon describes an available reset coupon. Provider coupon
// identifiers (recordId, grantType) are intentionally never part of this view.
type RemoteResetCoupon struct {
	Scope     string     `json:"scope"`
	ExpiresAt *time.Time `json:"expiresAt,omitempty"`
}

// QuotaReminder describes quota that is approaching expiry.
type QuotaReminder struct {
	PlanID       string    `json:"planId"`
	Kind         string    `json:"kind"`
	Scope        string    `json:"scope,omitempty"`
	Message      string    `json:"message"`
	ExpiresAt    time.Time `json:"expiresAt"`
	RemainingPct *float64  `json:"remainingPct,omitempty"`
}

// RemoteQuotaJSON is a sanitized provider-reported snapshot.
type RemoteQuotaJSON struct {
	Reminders          []QuotaReminder     `json:"reminders,omitempty"`
	PlanTier           string              `json:"planTier,omitempty"`
	Balance            string              `json:"balance,omitempty"`
	ExtraUsageEnabled  *bool               `json:"extraUsageEnabled,omitempty"`
	UsagePct           *float64            `json:"usagePct,omitempty"`
	ResetAt            *time.Time          `json:"resetAt,omitempty"`
	ExpiresAt          *time.Time          `json:"expiresAt,omitempty"`
	Windows            []RemoteQuotaWindow `json:"windows,omitempty"`
	Resets             []RemoteResetCoupon `json:"resets,omitempty"`
	ResetListError     string              `json:"resetListError,omitempty"`
	ResetsRemaining    int                 `json:"resetsRemaining"`
	SoonestResetExpiry *time.Time          `json:"soonestResetExpiry,omitempty"`
	SyncSource         string              `json:"syncSource"`
	SyncedAt           *time.Time          `json:"syncedAt,omitempty"`
	Stale              bool                `json:"stale"`
	LastError          string              `json:"lastError,omitempty"`
}

// GatewayQuotaResetRequest is accepted by POST /v1/gateway/quotas/reset.
type GatewayQuotaResetRequest struct {
	Plan   string `json:"plan"`
	Scope  string `json:"scope,omitempty"`
	DryRun bool   `json:"dryRun,omitempty"`
}

// GatewayQuotaResetResponse reports one reset-coupon redemption attempt.
// Provider coupon identifiers are never included; only the selected window
// scope and its sanitized expiry are reported back.
type GatewayQuotaResetResponse struct {
	Plan             string             `json:"plan"`
	Scope            string             `json:"scope,omitempty"`
	DryRun           bool               `json:"dryRun"`
	Redeemed         bool               `json:"redeemed"`
	CouponsAvailable int                `json:"couponsAvailable"`
	CouponExpiresAt  *time.Time         `json:"couponExpiresAt,omitempty"`
	Error            string             `json:"error,omitempty"`
	Status           *GatewayPlanStatus `json:"status,omitempty"`
}

// GatewaySIWCRefs contains non-secret SIWC configuration references.
type GatewaySIWCRefs struct {
	SessionRef string `json:"sessionRef"`
	HostIDRef  string `json:"hostIdRef"`
}

// GatewayModelCooldown describes an active model-level rate-limit cooldown on one key.
type GatewayModelCooldown struct {
	Model  string    `json:"model"`
	Until  time.Time `json:"until"`
	Reason string    `json:"reason,omitempty"`
}

// GatewayKeyHealth describes live availability and cooldowns for one credential in a plan.
type GatewayKeyHealth struct {
	Ref           string                 `json:"ref"`
	Present       bool                   `json:"present"`
	Disabled      bool                   `json:"disabled,omitempty"`
	Healthy       bool                   `json:"healthy"`
	CooldownUntil *time.Time             `json:"cooldownUntil,omitempty"`
	LastError     string                 `json:"lastError,omitempty"`
	CoolingModels []GatewayModelCooldown `json:"coolingModels,omitempty"`
}

// GatewayPlanStatus is a redacted view of one configured plan and its live state.
type GatewayPlanStatus struct {
	SIWC                 *GatewaySIWCRefs      `json:"siwc"`
	RemoteQuota          *RemoteQuotaJSON      `json:"remoteQuota,omitempty"`
	SupportsReset        bool                  `json:"supportsReset"`
	SupportedResetScopes []string              `json:"supportedResetScopes"`
	QuotaReminder        PlanQuotaReminderSpec `json:"quotaReminder"`
	AutoReset            *PlanAutoResetSpec    `json:"autoReset,omitempty"`
	DirectEnabled        bool                  `json:"directEnabled"`
	DirectProfiles       []string              `json:"directProfiles,omitempty"`
	ID                   string                `json:"id"`
	Provider             *string               `json:"provider,omitempty"`
	Enabled              bool                  `json:"enabled"`
	Description          string                `json:"description,omitempty"`
	Billing              *PlanBilling          `json:"billing,omitempty"`
	TransformSummary     string                `json:"transformSummary,omitempty"`
	OffloadCount         int                   `json:"offloadCount,omitempty"`
	Credential           string                `json:"credential"`
	QuotaCredential      string                `json:"quotaCredential,omitempty"`
	KeyState             *GatewayKeyHealth     `json:"keyState,omitempty"`
	HasSecret            bool                  `json:"hasSecret"`
	Endpoints            []string              `json:"endpoints"`
	Models               []string              `json:"models"`
	ModelFamilies        []string              `json:"modelFamilies"`
	ModelFamilyByModel   map[string]string     `json:"modelFamilyByModel,omitempty"`
	Healthy              bool                  `json:"healthy"`
	CooldownUntil        *time.Time            `json:"cooldownUntil,omitempty"`
	CooldownScope        string                `json:"cooldownScope,omitempty"`
	LastError            string                `json:"lastError,omitempty"`
	HistoricalLastError  string                `json:"historicalLastError,omitempty"`
	InFlight             int                   `json:"inFlight"`
	ErrorEWMA            float64               `json:"errorEwma,omitempty"`
	LatencyEWMAMs        float64               `json:"latencyEwmaMs,omitempty"`
	Windows              []GatewayWindowUsage  `json:"windows,omitempty"`
	Nav                  []GatewayPlanNavLane  `json:"nav,omitempty"`
}

// GatewayPlanNavLane is the live navigation-cost estimate of one model lane on
// a plan, expressed in equivalent seconds under the fastest profile. It is
// session- and route-independent: a lane's free-flow ETA plus its current
// queue, quota toll, and incident cost.
type GatewayPlanNavLane struct {
	Model           string  `json:"model"`
	Congestion      string  `json:"congestion"`
	InFlight        int     `json:"inFlight,omitempty"`
	LaneConcurrency int     `json:"laneConcurrency,omitempty"`
	BaseETASec      float64 `json:"baseEtaSec"`
	QueueSec        float64 `json:"queueSec,omitempty"`
	QuotaTollSec    float64 `json:"quotaTollSec,omitempty"`
	PaceRatio       float64 `json:"paceRatio,omitempty"`
	IncidentSec     float64 `json:"incidentSec,omitempty"`
	TotalCostSec    float64 `json:"totalCostSec"`
}

// GatewayPlanListResponse is returned by GET /v1/gateway/plans.
type GatewayPlanListResponse struct {
	Plans []GatewayPlanStatus `json:"plans"`
}

// PlanAutoResetSpec is the sanitized opt-in auto-redeem policy of one plan.
type PlanAutoResetSpec struct {
	Enabled        bool                   `json:"enabled"`
	Scopes         []string               `json:"scopes,omitempty"`
	ExpiringWithin string                 `json:"expiringWithin,omitempty"`
	MinInterval    string                 `json:"minInterval,omitempty"`
	Safeguard      PlanResetSafeguardSpec `json:"safeguard"`
}

type PlanResetSafeguardSpec struct {
	Enabled        bool    `json:"enabled"`
	LeadTime       string  `json:"leadTime,omitempty"`
	MinUsedPercent float64 `json:"minUsedPercent,omitempty"`
}

type PlanQuotaReminderSpec struct {
	LeadTime string `json:"leadTime,omitempty"`
}

// GatewayRouteTargetStatus summarizes one target inside a route.
type GatewayRouteTargetStatus struct {
	Plan             string   `json:"plan"`
	Model            string   `json:"model"`
	ModelFamily      string   `json:"modelFamily,omitempty"`
	EndpointProtocol string   `json:"endpointProtocol,omitempty"`
	Priority         int      `json:"priority"`
	Enabled          bool     `json:"enabled"`
	WhenTier         []string `json:"whenTier,omitempty"`
}

// GatewayRouteStatus describes a configured route and its match/policy summary.
type GatewayRouteStatus struct {
	AdvisorModels []string                   `json:"advisorModels,omitempty"`
	Operations    []string                   `json:"operations,omitempty"`
	RequestedTier string                     `json:"requestedTier,omitempty"`
	ID            string                     `json:"id"`
	Enabled       bool                       `json:"enabled"`
	Description   string                     `json:"description,omitempty"`
	Priority      int                        `json:"priority"`
	Family        string                     `json:"family"`
	Profiles      []string                   `json:"profiles,omitempty"`
	Protocols     []string                   `json:"protocols,omitempty"`
	Models        []string                   `json:"models,omitempty"`
	ModelFamilies []string                   `json:"modelFamilies"`
	Preset        string                     `json:"preset,omitempty"`
	Targets       []GatewayRouteTargetStatus `json:"targets"`
}

// GatewayRouteListResponse is returned by GET /v1/gateway/routes.
type GatewayRouteListResponse struct {
	Routes []GatewayRouteStatus `json:"routes"`
}

// GatewaySessionFamiliesResponse is returned by GET /v1/gateway/sessions/{key}/families.
type GatewaySessionFamiliesResponse struct {
	ServedFamilies []string `json:"served_families"`
	ServedModels   []string `json:"served_models"`
	RequestCount   int64    `json:"request_count"`
}

// GatewayUsageBucket aggregates gateway accounting for one (plan, model) pair.
// Requests counts first recorded attempts; Retries counts subsequent recorded
// attempts. Errors, tokens and latency averages include all recorded attempts.
// AvgTokensPerSec is the generation-time-weighted rate of successful streaming
// attempts with at least 32 generated tokens, at least 250ms of generation
// time, and at most 1000 tok/s. The numerator counts only visible output when
// reasoning was hidden and the full generated output when reasoning deltas
// were streamed (mirroring the router's EWMA sample).
type GatewayUsageBucket struct {
	Plan             string   `json:"plan"`
	Model            string   `json:"model"`
	Client           string   `json:"client,omitempty"`
	ClientName       string   `json:"clientName,omitempty"`
	Requests         int64    `json:"requests"`
	Retries          int64   `json:"retries,omitempty"`
	Errors           int64   `json:"errors"`
	InputTokens      int64   `json:"inputTokens"`
	OutputTokens     int64   `json:"outputTokens"`
	CacheReadTokens  int64   `json:"cacheReadTokens"`
	CacheWriteTokens int64   `json:"cacheWriteTokens"`
	ReasoningTokens  int64   `json:"reasoningTokens"`
	TotalTokens      int64   `json:"totalTokens"`
	CacheHitRatio    float64 `json:"cacheHitRatio,omitempty"`
	AvgTTFTMs        float64 `json:"avgTtftMs,omitempty"`
	AvgDurationMs    float64 `json:"avgDurationMs,omitempty"`
	AvgTokensPerSec  float64 `json:"avgTokensPerSec,omitempty"`
	TTFTSamples      int64    `json:"ttftSamples,omitempty"`
	DurationSamples  int64    `json:"durationSamples,omitempty"`
	GenTokens        int64    `json:"genTokens,omitempty"`
	GenMs            int64    `json:"genMs,omitempty"`
	EstCostUSD       *float64 `json:"estCostUsd,omitempty"`
	CostBasis        string   `json:"costBasis,omitempty"`
}

// GatewayUsagePoint summarizes gateway accounting for one time bucket in a usage trend.
type GatewayUsagePoint struct {
	Requests    int64 `json:"requests"`
	Errors      int64 `json:"errors"`
	TotalTokens int64 `json:"totalTokens"`
	Retries     int64 `json:"retries"`
}

// GatewayUsageTrend holds equal-width ascending time buckets for the current
// usage window and, when records exist, the immediately preceding window.
type GatewayUsageTrend struct {
	StartMs  int64               `json:"startMs"`
	StepMs   int64               `json:"stepMs"`
	Current  []GatewayUsagePoint `json:"current"`
	Previous []GatewayUsagePoint `json:"previous,omitempty"`
}

// GatewayUsageResponse is returned by GET /v1/gateway/usage.
type GatewayUsageResponse struct {
	Window        string               `json:"window"`
	Since         time.Time            `json:"since"`
	Until         time.Time            `json:"until"`
	Totals        GatewayUsageBucket   `json:"totals"`
	Buckets       []GatewayUsageBucket `json:"buckets"`
	ClientBuckets []GatewayUsageBucket `json:"clientBuckets,omitempty"`
	Trend         *GatewayUsageTrend   `json:"trend,omitempty"`
}

// GatewayPolicyUsageBucket reports one abstract (policy_id, bucket_key) bucket
// in GET /v1/gateway/policies/usage.
type GatewayPolicyUsageBucket struct {
	PolicyID       string  `json:"policy_id"`
	BucketKey      string  `json:"bucket_key"`
	Metric         string  `json:"metric"`
	Action         string  `json:"action"`
	Window         string  `json:"window"`
	WindowMode     string  `json:"window_mode"`
	Used           float64 `json:"used"`
	Limit          float64 `json:"limit"`
	EffectiveLimit float64 `json:"effective_limit"`
	Remaining      float64 `json:"remaining"`
	ActiveBuckets  int     `json:"active_buckets"`
	Status         string  `json:"status"`
}

// GatewayPolicyUsageResponse is returned by GET /v1/gateway/policies/usage.
type GatewayPolicyUsageResponse struct {
	Buckets []GatewayPolicyUsageBucket `json:"buckets"`
}

// GatewayPreviewRequest is the body for POST /v1/gateway/preview.
type GatewayPreviewRequest struct {
	Operation            string `json:"operation,omitempty"`
	Profile              string `json:"profile,omitempty"`
	Protocol             string `json:"protocol"`
	Model                string `json:"model"`
	EstimatedInputTokens int    `json:"estimatedInputTokens,omitempty"`
	TurnPhase            string `json:"turnPhase,omitempty"`
	SessionKey           string `json:"sessionKey,omitempty"`
	Tools                bool   `json:"tools,omitempty"`
	WebSearch            bool   `json:"webSearch,omitempty"`
	Vision               bool   `json:"vision,omitempty"`
	Thinking             bool   `json:"thinking,omitempty"`
}

// GatewayPreviewResponse is returned by POST /v1/gateway/preview.
type GatewayPreviewResponse struct {
	Matched  bool           `json:"matched"`
	RouteID  string         `json:"routeId,omitempty"`
	Family   string         `json:"family,omitempty"`
	Chosen   string         `json:"chosen,omitempty"`
	Decision *RouteDecision `json:"decision,omitempty"`
	Error    string         `json:"error,omitempty"`
}

// GatewayProviderEndpoint describes a sanitized catalog endpoint on a provider.
type GatewayProviderEndpoint struct {
	BaseURL    string `json:"baseUrl"`
	AuthHeader string `json:"authHeader,omitempty"`
	AuthPrefix string `json:"authPrefix,omitempty"`
	APIVersion string `json:"apiVersion,omitempty"`
}

// GatewayProviderModel describes a sanitized catalog model default on a provider.
type GatewayProviderModel struct {
	Endpoints       []string `json:"endpoints,omitempty"`
	ModelFamily     string   `json:"modelFamily,omitempty"`
	Tier            string   `json:"tier,omitempty"`
	CodingScore     *float64 `json:"codingScore,omitempty"`
	ContextWindow   int      `json:"contextWindow,omitempty"`
	MaxOutputTokens int      `json:"maxOutputTokens,omitempty"`
	CacheTTL        string   `json:"cacheTtl,omitempty"`
}

// GatewayProviderStatus describes one registered built-in or plugin gateway provider.
type GatewayProviderStatus struct {
	ID               string                             `json:"id"`
	DisplayName      string                             `json:"displayName"`
	Source           string                             `json:"source,omitempty"`
	PluginID         string                             `json:"pluginId,omitempty"`
	AuthMethods      []string                           `json:"authMethods"`
	DefaultBaseURL   string                             `json:"defaultBaseUrl"`
	DefaultEndpoints []string                           `json:"defaultEndpoints"`
	DefaultModels    []string                           `json:"defaultModels,omitempty"`
	Endpoints        map[string]GatewayProviderEndpoint `json:"endpoints,omitempty"`
	Models           map[string]GatewayProviderModel    `json:"models,omitempty"`
	Billing          *PlanBilling                       `json:"billing,omitempty"`
	NativeAnthropic  bool                               `json:"nativeAnthropic,omitempty"`
	HasAttemptHook   bool                               `json:"hasAttemptHook,omitempty"`
	HasQuotaProbe    bool                               `json:"hasQuotaProbe,omitempty"`
}

// GatewayProviderListResponse is returned by GET /v1/gateway/providers.
type GatewayProviderListResponse struct {
	Providers []GatewayProviderStatus `json:"providers"`
}

// GatewayResetHistoryEntry records an upstream redemption without provider identifiers.
type GatewayResetHistoryEntry struct {
	ID              int64      `json:"id"`
	StartedAt       time.Time  `json:"startedAt"`
	CompletedAt     *time.Time `json:"completedAt,omitempty"`
	Plan            string     `json:"plan"`
	Scope           string     `json:"scope"`
	Automatic       bool       `json:"automatic"`
	CouponExpiresAt *time.Time `json:"couponExpiresAt,omitempty"`
	Outcome         string     `json:"outcome"` // pending, redeemed, or unverified
}

type GatewayResetHistoryResponse struct {
	Attempts []GatewayResetHistoryEntry `json:"attempts"`
}

// GatewayResetGuard identifies a persisted single-shot redemption guard.
type GatewayResetGuard struct {
	ID     string `json:"id"`
	Plan   string `json:"plan,omitempty"`
	Scope  string `json:"scope,omitempty"`
	Active bool   `json:"active"`
}

type GatewayResetGuardsResponse struct {
	Guards []GatewayResetGuard `json:"guards"`
}

// GatewayTokenLimit defines one inline quota or budget limit attached to a
// named gateway access token.
type GatewayTokenLimit struct {
	Metric     string  `json:"metric"`
	Amount     float64 `json:"amount"`
	Window     string  `json:"window"`
	WindowMode string  `json:"windowMode,omitempty"`
	Action     string  `json:"action,omitempty"`
}

// GatewayTokenLimitUsage reports live metered consumption for one inline limit
// on a named gateway access token.
type GatewayTokenLimitUsage struct {
	Metric     string  `json:"metric"`
	Window     string  `json:"window"`
	WindowMode string  `json:"windowMode"`
	Action     string  `json:"action"`
	Used       float64 `json:"used"`
	Limit      float64 `json:"limit"`
	Remaining  float64 `json:"remaining"`
	Status     string  `json:"status"`
}

// GatewayTokenSummary is the sanitized Control API representation of one named
// gateway access token. Plaintext secrets and hashes are never returned here.
type GatewayTokenSummary struct {
	ID          string                   `json:"id"`
	Description string                   `json:"description,omitempty"`
	Prefix      string                   `json:"prefix"`
	Enabled     bool                     `json:"enabled"`
	Expired     bool                     `json:"expired"`
	AllowAll    bool                     `json:"allowAll"`
	AllowPlans  []string                 `json:"allowPlans,omitempty"`
	AllowRoutes []string                 `json:"allowRoutes,omitempty"`
	Limits      []GatewayTokenLimit      `json:"limits,omitempty"`
	Usage       []GatewayTokenLimitUsage `json:"usage,omitempty"`
	ExpiresAt   *time.Time               `json:"expiresAt,omitempty"`
	CreatedAt   time.Time                `json:"createdAt"`
	UpdatedAt   time.Time                `json:"updatedAt"`
	LastUsedAt  *time.Time               `json:"lastUsedAt,omitempty"`
	LastUsedIP  string                   `json:"lastUsedIp,omitempty"`
}

// GatewayTokenListResponse is returned by GET /v1/gateway/tokens.
type GatewayTokenListResponse struct {
	Tokens []GatewayTokenSummary `json:"tokens"`
}

// GatewayTokenCreateRequest is the body for POST /v1/gateway/tokens.
type GatewayTokenCreateRequest struct {
	ID          string              `json:"id"`
	Description string              `json:"description,omitempty"`
	AllowAll    bool                `json:"allowAll,omitempty"`
	AllowPlans  []string            `json:"allowPlans,omitempty"`
	AllowRoutes []string            `json:"allowRoutes,omitempty"`
	Limits      []GatewayTokenLimit `json:"limits,omitempty"`
	ExpiresAt   string              `json:"expiresAt,omitempty"`
	ExpiresIn   string              `json:"expiresIn,omitempty"`
}

// GatewayTokenUpdateRequest is the body for PATCH /v1/gateway/tokens/{id}.
type GatewayTokenUpdateRequest struct {
	Description *string              `json:"description,omitempty"`
	AllowAll    *bool                `json:"allowAll,omitempty"`
	AllowPlans  *[]string            `json:"allowPlans,omitempty"`
	AllowRoutes *[]string            `json:"allowRoutes,omitempty"`
	Limits      *[]GatewayTokenLimit `json:"limits,omitempty"`
	ExpiresAt   *string              `json:"expiresAt,omitempty"`
	ExpiresIn   *string              `json:"expiresIn,omitempty"`
	ClearExpiry bool                 `json:"clearExpiry,omitempty"`
}

// GatewayTokenToggleRequest is the body for POST /v1/gateway/tokens/{id}/toggle.
type GatewayTokenToggleRequest struct {
	Enabled bool `json:"enabled"`
}

// GatewayTokenSecretResponse is returned once by token creation and rotation.
// The plaintext secret is never persisted on disk and cannot be retrieved again.
type GatewayTokenSecretResponse struct {
	Token  GatewayTokenSummary `json:"token"`
	Secret string              `json:"secret"`
}
