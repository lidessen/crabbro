package api

import (
	"testing"
	"time"
)

func TestPlanAndKeyCooldownStates(t *testing.T) {
	now := time.Unix(100, 0)
	later := now.Add(time.Second)
	plan := GatewayPlanStatus{Enabled: true, HasSecret: true, CooldownUntil: &later}
	key := GatewayKeyHealth{Present: true, CooldownUntil: &later}
	if plan.StateAt(now) != PlanCooling || key.StateAt(now) != KeyCooling {
		t.Fatal("an active cooldown should report cooling")
	}
	if plan.StateAt(later) != PlanCooldownEnded || key.StateAt(later) != KeyUnhealthy {
		t.Fatal("an expired cooldown should not assert health")
	}
	plan.Healthy = true
	key.Healthy = true
	key.CoolingModels = []GatewayModelCooldown{{Model: "test"}}
	if plan.StateAt(now) != PlanReady || key.StateAt(now) != KeyModelCooling {
		t.Fatal("model cooldown should not mark the whole plan unhealthy")
	}
}

func TestRouteFallbackRequiresTwoEnabledTargets(t *testing.T) {
	route := GatewayRouteStatus{Enabled: true, Targets: []GatewayRouteTargetStatus{{Enabled: true}, {Enabled: false}}}
	if route.HasFallback() {
		t.Fatal("disabled target counted as fallback")
	}
	route.Targets[1].Enabled = true
	if !route.HasFallback() {
		t.Fatal("second enabled target should provide a fallback candidate")
	}
	route.Enabled = false
	if route.HasFallback() {
		t.Fatal("disabled route reported a fallback")
	}
}
