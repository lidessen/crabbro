package api

import "time"

// GatewaySection identifies a section of the gateway workbench.
type GatewaySection string

const (
	GatewayOverview    GatewaySection = "overview"
	GatewayPlans       GatewaySection = "plans"
	GatewayRoutes      GatewaySection = "routes"
	GatewayUsage       GatewaySection = "usage"
	GatewayCredentials GatewaySection = "credentials"
)

// Freshness describes the last successful read of an endpoint.
type Freshness uint8

const (
	FreshnessUnknown Freshness = iota
	FreshnessFresh
	FreshnessStale
)

func (f Freshness) MarshalText() ([]byte, error) {
	switch f {
	case FreshnessFresh:
		return []byte("fresh"), nil
	case FreshnessStale:
		return []byte("stale"), nil
	default:
		return []byte("unknown"), nil
	}
}

func (f Freshness) AfterFetch(ok bool) Freshness {
	if ok {
		return FreshnessFresh
	}
	if f == FreshnessUnknown {
		return f
	}
	return FreshnessStale
}

type PlanState string

const (
	PlanDisabled          PlanState = "disabled"
	PlanMissingCredential PlanState = "missingCredential"
	PlanReady             PlanState = "ready"
	PlanUnhealthy         PlanState = "unhealthy"
	PlanCooling           PlanState = "cooling"
	PlanCooldownEnded     PlanState = "cooldownEnded"
)

func (p GatewayPlanStatus) StateAt(now time.Time) PlanState {
	switch {
	case !p.Enabled:
		return PlanDisabled
	case !p.HasSecret:
		return PlanMissingCredential
	case p.Healthy:
		return PlanReady
	case p.CooldownUntil == nil || p.CooldownUntil.IsZero():
		return PlanUnhealthy
	case p.CooldownUntil.After(now):
		return PlanCooling
	default:
		return PlanCooldownEnded
	}
}

type KeyState string

const (
	KeyDisabled     KeyState = "disabled"
	KeyMissing      KeyState = "missing"
	KeyUnhealthy    KeyState = "unhealthy"
	KeyCooling      KeyState = "cooling"
	KeyModelCooling KeyState = "modelCooling"
	KeyReady        KeyState = "ready"
)

func (k GatewayKeyHealth) StateAt(now time.Time) KeyState {
	switch {
	case k.Disabled:
		return KeyDisabled
	case !k.Present:
		return KeyMissing
	case !k.Healthy && k.CooldownUntil != nil && k.CooldownUntil.After(now):
		return KeyCooling
	case !k.Healthy:
		return KeyUnhealthy
	case len(k.CoolingModels) > 0:
		return KeyModelCooling
	default:
		return KeyReady
	}
}

type QuotaWindowState string

const (
	QuotaCritical QuotaWindowState = "critical"
	QuotaWarn     QuotaWindowState = "warn"
	QuotaOK       QuotaWindowState = "ok"
)

func QuotaState(remainingRatio float64) QuotaWindowState {
	switch {
	case remainingRatio < 0.15:
		return QuotaCritical
	case remainingRatio < 0.35:
		return QuotaWarn
	default:
		return QuotaOK
	}
}

// HasFallback reports whether the configured route offers multiple enabled
// candidates. Runtime eligibility and routing scores determine their order.
func (r GatewayRouteStatus) HasFallback() bool {
	enabled := 0
	for _, target := range r.Targets {
		if target.Enabled {
			enabled++
		}
	}
	return r.Enabled && enabled > 1
}
