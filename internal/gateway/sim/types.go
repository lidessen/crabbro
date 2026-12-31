// Package sim implements an offline closed-loop policy simulator that replays
// historical usage.db traces or synthetic stress scenarios directly through the
// production gateway router (Select, HealthStore, SessionCacheStore).
package sim

import (
	"time"

	"github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/gateway/quota"
	"github.com/lidessen/crabbro/pkg/api"
)

// ChannelKey uniquely identifies one (plan, model) serving lane.
type ChannelKey struct {
	Plan  string
	Model string
}

// Event represents one simulated incoming gateway request.
type Event struct {
	ID                   int
	Timestamp            time.Time
	RouteIDHint          string
	Profile              string
	Protocol             string
	Family               string
	RequestedModel       string
	Urgency              string // foreground | background
	SessionKey           string
	TurnPhase            string
	MessageCount         int
	EstimatedInputTokens int
	InputTokens          int64
	OutputTokens         int64
	CacheReadTokens      int64
	CacheWriteTokens     int64
	ReasoningTokens      int64
	ReasoningStreamed    bool
	NeedTools            bool
	NeedVision           bool
	NeedThinking         bool
	NeedStructuredOutput bool
	NeedWebSearch        bool
	HistoricalUnmatched  bool
	ObservedPlan         string
	ObservedModel        string
	ObservedStatus       int
	ObservedErrorKind    string
	ObservedTTFTMs       int64
	ObservedGenMs        int64
}

// SpeedProfile describes the calibrated post-TTFT throughput and latency of a
// (plan, model) channel.
type SpeedProfile struct {
	TokPerSec   float64 `json:"tokPerSec"`
	TTFTMs      float64 `json:"ttftMs"`
	SampleCount int     `json:"sampleCount"`
	GenTokens   int64   `json:"genTokens"`
	GenMs       int64   `json:"genMs"`
	Source      string  `json:"source"` // calibrated | model-calibrated | default | override
}

// SpeedOverride configures an explicit throughput/TTFT override for a channel
// or wildcard ("*").
type SpeedOverride struct {
	Plan       string  `json:"plan,omitempty"`
	Model      string  `json:"model,omitempty"`
	TokPerSec  float64 `json:"tokPerSec,omitempty"`
	TTFTMs     float64 `json:"ttftMs,omitempty"`
	Multiplier float64 `json:"multiplier,omitempty"` // < 1 slows tok/s and raises TTFT (or use slowdown factor in FaultRule)
}

// FaultRule injects deterministic upstream failures or speed degradation on a
// plan or (plan, model) pair over [Start, End).
type FaultRule struct {
	Plan           string
	Model          string // empty or "*" matches all models on Plan
	Start          time.Time
	End            time.Time
	Status         int     // e.g. 429, 502, 503; 0 means slowdown-only
	Body           string  // optional synthetic upstream error body for executor.ClassifyHTTPFailure
	SlowdownFactor float64 // > 1 divides tok/s and multiplies TTFT
	EveryN         int     // 0 or 1 means always fail during window; N>1 fails every Nth matching attempt
}

// InitialWindowState initializes one virtual remote quota window at simulation start.
type InitialWindowState struct {
	Name          string
	Source        string // empty defaults to "scenario"
	Duration      time.Duration
	ResetSchedule string // rolling | hourly | daily | weekly | monthly | fixed | none
	MaxTokens     int64
	MaxRequests   int64
	MaxUSD        float64
	UsedTokens    int64
	UsedUSD       float64
	ResetAt       time.Time
	Expiring      bool
}

// QuotaWindowBound describes one active config or virtual quota limit applied
// during simulation.
type QuotaWindowBound struct {
	Name          string  `json:"name"`
	ResetSchedule string  `json:"resetSchedule,omitempty"`
	MaxTokens     int64   `json:"maxTokens,omitempty"`
	MaxRequests   int64   `json:"maxRequests,omitempty"`
	MaxUSD        float64 `json:"maxUsd,omitempty"`
	Source        string  `json:"source"`
}

// PlanQuotaBound reports whether an enabled plan had finite capacity bounds
// during simulation.
type PlanQuotaBound struct {
	Plan    string             `json:"plan"`
	Bounded bool               `json:"bounded"`
	Source  string             `json:"source"` // config | scenario | profile | remote-usd | remote-balance | remote-inferred | remote-observed-peak | unbounded
	Windows []QuotaWindowBound `json:"windows,omitempty"`
	Note    string             `json:"note,omitempty"`
}

// QuotaProfile configures explicit or snapshot-derived capacity bounds for
// remoteQuota-backed plans during replay.
type QuotaProfile struct {
	Plans map[string]QuotaPlanProfile `json:"plans"`
}

// QuotaPlanProfile defines virtual quota limits or a remote quota snapshot for
// one plan ID.
type QuotaPlanProfile struct {
	BalanceUSD  float64              `json:"balanceUsd,omitempty"`
	Balance     string               `json:"balance,omitempty"`
	Windows     []QuotaProfileWindow `json:"windows,omitempty"`
	RemoteQuota *api.RemoteQuotaJSON `json:"remoteQuota,omitempty"`
}

// QuotaProfileWindow defines one virtual quota window in a QuotaProfile file.
type QuotaProfileWindow struct {
	Name          string     `json:"name"`
	Duration      string     `json:"duration,omitempty"`
	ResetSchedule string     `json:"resetSchedule,omitempty"`
	MaxTokens     int64      `json:"maxTokens,omitempty"`
	MaxRequests   int64      `json:"maxRequests,omitempty"`
	MaxUSD        float64    `json:"maxUsd,omitempty"`
	UsedTokens    int64      `json:"usedTokens,omitempty"`
	UsedUSD       float64    `json:"usedUsd,omitempty"`
	UsedPct       *float64   `json:"usedPct,omitempty"`
	ResetAt       *time.Time `json:"resetAt,omitempty"`
	Expiring      *bool      `json:"expiring,omitempty"`
}

// Scenario defines a synthetic stress test workload and fault injection plan.
type Scenario struct {
	Name                string
	Description         string
	Duration            time.Duration
	StartTime           time.Time
	Events              []Event
	Faults              []FaultRule
	InitialWindows      map[string][]InitialWindowState // planID -> remote quota windows
	InitialRemoteQuotas map[string]*quota.RemoteQuota   // planID -> optional static seed (coupons, etc.)
	PlanWindowOverrides map[string][]config.WindowSpec  // planID -> fallback config windows when plan declares none
	Notes               []string
}

// RoutePlanCell reports traffic allocated to one (route, plan) pair.
type RoutePlanCell struct {
	Route    string  `json:"route"`
	Plan     string  `json:"plan"`
	Requests int     `json:"requests"`
	SharePct float64 `json:"sharePct"`
	Tokens   int64   `json:"tokens"`
	USD      float64 `json:"usd"`
}

// LatencySummary aggregates effective post-TTFT throughput and latency percentiles.
type LatencySummary struct {
	Requests           int     `json:"requests"`
	EffectiveTokPerSec float64 `json:"effectiveTokPerSec"`
	TTFTAvgMs          float64 `json:"ttftAvgMs"`
	TTFTP50Ms          float64 `json:"ttftP50Ms"`
	TTFTP90Ms          float64 `json:"ttftP90Ms"`
	LatencyAvgMs       float64 `json:"latencyAvgMs"`
	LatencyP50Ms       float64 `json:"latencyP50Ms"`
	LatencyP90Ms       float64 `json:"latencyP90Ms"`
	GenTokens          int64   `json:"genTokens"`
	GenMs              int64   `json:"genMs"`
}

// SpeedLatencyReport splits speed and latency metrics by foreground vs :background.
type SpeedLatencyReport struct {
	Foreground LatencySummary `json:"foreground"`
	Background LatencySummary `json:"background"`
	Overall    LatencySummary `json:"overall"`
}

// RouteAvailabilityMetric reports reliability and floor breaches for one route.
type RouteAvailabilityMetric struct {
	RouteID         string  `json:"routeId"`
	Priority        int     `json:"priority"`
	Requests        int     `json:"requests"`
	Succeeded       int     `json:"succeeded"`
	Failed502       int     `json:"failed502"`
	Failed429       int     `json:"failed429"`
	OtherErrors     int     `json:"otherErrors"`
	AvailabilityPct float64 `json:"availabilityPct"`
	FloorBreaches   int     `json:"floorBreaches"`
}

// ExpiringWindowOutcome records realized waste for one expiring quota window.
type ExpiringWindowOutcome struct {
	Plan      string    `json:"plan"`
	Window    string    `json:"window"`
	Source    string    `json:"source"` // config | scenario
	ResetAt   time.Time `json:"resetAt"`
	Completed bool      `json:"completed"` // true when the reset boundary occurred inside the sim window
	UsedRatio float64   `json:"usedRatio"`
	WastePct  float64   `json:"wastePct"`
	Used      float64   `json:"used"`
	Limit     float64   `json:"limit"`
	Unit      string    `json:"unit"` // tokens | requests | usd
}

// SpeedProfileEntry renders one calibrated channel speed profile in the scorecard.
type SpeedProfileEntry struct {
	Plan        string  `json:"plan"`
	Model       string  `json:"model"`
	TokPerSec   float64 `json:"tokPerSec"`
	TTFTMs      float64 `json:"ttftMs"`
	SampleCount int     `json:"sampleCount"`
	Source      string  `json:"source"`
}

// Scorecard is the structured policy simulation result for one config snapshot.
type Scorecard struct {
	ConfigDir                 string                    `json:"configDir"`
	Source                    string                    `json:"source"`
	Window                    string                    `json:"window,omitempty"`
	Since                     time.Time                 `json:"since"`
	Until                     time.Time                 `json:"until"`
	TotalRequests             int                       `json:"totalRequests"`
	SucceededRequests         int                       `json:"succeededRequests"`
	Simulated502s             int                       `json:"simulated502s"`
	RateLimited429s           int                       `json:"rateLimited429s"`
	OtherErrors               int                       `json:"otherErrors"`
	HistoricalUnmatched       int                       `json:"historicalUnmatched"`
	Retries                   int                       `json:"retries"`
	EmergencyFallbackRequests int                       `json:"emergencyFallbackRequests"`
	RoutePlanMatrix           []RoutePlanCell           `json:"routePlanMatrix"`
	SpeedLatency              SpeedLatencyReport        `json:"speedLatency"`
	PayPerTokenLeakageUSD     float64                   `json:"payPerTokenLeakageUsd"`
	PayPerTokenRequests       int                       `json:"payPerTokenRequests"`
	PayPerTokenSharePct       float64                   `json:"payPerTokenSharePct"`
	TotalEstimatedUSD         float64                   `json:"totalEstimatedUsd"`
	RouteAvailability         []RouteAvailabilityMetric `json:"routeAvailability"`
	FloorBreaches             int                       `json:"floorBreaches"`
	HotCacheEligible          int                       `json:"hotCacheEligible"`
	HotCacheBreaks            int                       `json:"hotCacheBreaks"`
	HotCacheBreakRatePct      float64                   `json:"hotCacheBreakRatePct"`
	ExpiringQuotaWasteRatePct float64                   `json:"expiringQuotaWasteRatePct"`
	ExpiringWindows           []ExpiringWindowOutcome   `json:"expiringWindows,omitempty"`
	PlanQuotaBounds           []PlanQuotaBound          `json:"planQuotaBounds,omitempty"`
	SpeedProfiles             []SpeedProfileEntry       `json:"speedProfiles,omitempty"`
	Notes                     []string                  `json:"notes,omitempty"`
}

// RoutePlanDelta compares request share between baseline and candidate for a (route, plan) cell.
type RoutePlanDelta struct {
	Route             string  `json:"route"`
	Plan              string  `json:"plan"`
	BaselineRequests  int     `json:"baselineRequests"`
	CandidateRequests int     `json:"candidateRequests"`
	DeltaRequests     int     `json:"deltaRequests"`
	BaselineSharePct  float64 `json:"baselineSharePct"`
	CandidateSharePct float64 `json:"candidateSharePct"`
	DeltaSharePct     float64 `json:"deltaSharePct"`
}

// CompareDelta captures candidate - baseline changes across headline metrics.
type CompareDelta struct {
	FGTokPerSecDelta          float64          `json:"fgTokPerSecDelta"`
	FGLatencyP50DeltaMs       float64          `json:"fgLatencyP50DeltaMs"`
	FGLatencyP90DeltaMs       float64          `json:"fgLatencyP90DeltaMs"`
	FGTTFTP50DeltaMs          float64          `json:"fgTtftP50DeltaMs"`
	BGTokPerSecDelta          float64          `json:"bgTokPerSecDelta"`
	BGLatencyP50DeltaMs       float64          `json:"bgLatencyP50DeltaMs"`
	PayPerTokenLeakageUSD     float64          `json:"payPerTokenLeakageUsdDelta"`
	PayPerTokenSharePctDelta  float64          `json:"payPerTokenSharePctDelta"`
	Simulated502Delta         int              `json:"simulated502Delta"`
	RateLimited429Delta       int              `json:"rateLimited429Delta"`
	FloorBreachesDelta        int              `json:"floorBreachesDelta"`
	HotCacheBreakRatePctDelta float64          `json:"hotCacheBreakRatePctDelta"`
	ExpiringWastePctDelta     float64          `json:"expiringQuotaWasteRatePctDelta"`
	RoutePlanDeltas           []RoutePlanDelta `json:"routePlanDeltas"`
}

// CompareReport holds side-by-side same-trace baseline and candidate scorecards.
type CompareReport struct {
	Baseline  Scorecard    `json:"baseline"`
	Candidate Scorecard    `json:"candidate"`
	Delta     CompareDelta `json:"delta"`
}

// Options configures one simulation or A/B comparison run.
type Options struct {
	ConfigDir      string
	CandidateDir   string
	UsageDBPath    string
	Window         time.Duration
	WindowLabel    string
	Until          time.Time
	ScenarioName   string
	PeakSlowdown   float64
	SpeedOverrides   []SpeedOverride
	QuotaProfilePath string
	LiveQuotas       []api.GatewayPlanStatus
	Notes            []string
	Seed             int64
}
