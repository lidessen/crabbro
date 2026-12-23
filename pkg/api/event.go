package api

import "time"

// EventType enumerates the structured events emitted by the daemon during the
// lifecycle of an HTTP exchange.
type EventType string

const (
	// EventRequestStarted is emitted when a new request arrives.
	EventRequestStarted EventType = "request_started"
	// EventRequestHeaders is emitted when request headers have been received.
	EventRequestHeaders EventType = "request_headers"
	// EventRequestBodyAvailable is emitted when the request body is fully received.
	EventRequestBodyAvailable EventType = "request_body_available"
	// EventRuleEvaluated is emitted after a rule is evaluated (match or not).
	EventRuleEvaluated EventType = "rule_evaluated"
	// EventRuleApplied is emitted when a matched rule produces at least one action.
	EventRuleApplied EventType = "rule_applied"
	// EventResponseHeaders is emitted when response headers have been received.
	EventResponseHeaders EventType = "response_headers"
	// EventResponseBodyAvailable is emitted when the response body is fully received.
	EventResponseBodyAvailable EventType = "response_body_available"
	// EventResponseCompleted is emitted when the exchange is complete.
	EventResponseCompleted EventType = "response_completed"
	// EventWebSocketMessage carries a redacted logical message observation.
	EventWebSocketMessage EventType = "websocket_message"
	// EventRequestFailed is emitted when the exchange ends with an error.
	EventRequestFailed EventType = "request_failed"

	// EventMITMEnabled is emitted when MITM is enabled on the daemon.
	EventMITMEnabled EventType = "mitm_enabled"
	// EventMITMDisabled is emitted when MITM is disabled on the daemon.
	EventMITMDisabled EventType = "mitm_disabled"

	// EventScopeChanged is emitted after a scope pick, omit, bypass, reset, or commit.
	// Payload is a ScopeState.
	EventScopeChanged EventType = "scope_changed"
	// EventActivity is emitted when a trajectory step is appended.
	// Payload is an Activity.
	EventActivity EventType = "activity"

	// EventGatewayConfigChanged is emitted when gateway plans or routes reload.
	EventGatewayConfigChanged EventType = "gateway_config_changed"
	// EventGatewayPlanHealthChanged is emitted when a plan enters or exits cooldown.
	EventGatewayPlanHealthChanged EventType = "gateway_plan_health_changed"
	// EventGatewayQuotaReset is emitted after a verified reset-coupon
	// redemption. Payload carries the plan and window scope only.
	EventGatewayQuotaReset EventType = "gateway_quota_reset"
	// EventGatewayQuotaExpiring is emitted once per coupon (or underutilized
	// window) when its expiry enters the configured reminder lead time.
	EventGatewayQuotaExpiring EventType = "gateway_quota_expiring"
	// EventGatewayPolicyWarning is emitted when a warn-action policy limit is reached.
	EventGatewayPolicyWarning EventType = "gateway_policy_warning"
)

// Event is a structured observation emitted by the daemon. Events are
// append-only and delivered via SSE on the control API.
type Event struct {
	// ID is a monotonic cursor. Clients resume a stream with the last ID they saw.
	ID        int64     `json:"id"`
	Type      EventType `json:"type"`
	RequestID RequestID `json:"requestId"`
	Timestamp time.Time `json:"timestamp"`

	// Payload is an optional event-specific data object.
	Payload any `json:"payload,omitempty"`
}
