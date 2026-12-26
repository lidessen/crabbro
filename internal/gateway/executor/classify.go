package executor

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/lidessen/crabbro/internal/gateway/codec"
	"github.com/lidessen/crabbro/internal/gateway/router"
)

const (
	ErrKindRateLimit           = "rate_limit"
	ErrKindQuotaExhausted      = "quota_exhausted"
	ErrKindAuthError           = "auth_error"
	ErrKindModelUnavailable    = "model_unavailable"
	ErrKindContextOverflow     = "context_overflow"
	ErrKindVendorRejection     = "vendor_rejection"
	ErrKindClientBadRequest    = "client_bad_request"
	ErrKindDecisionRefusal     = "decision_refusal"
	ErrKindUpstreamUnavailable = "upstream_unavailable"
)

// FailureClass describes how the executor should react to a failed attempt.
type FailureClass struct {
	Kind          string
	Retryable     bool
	ContextOnly   bool
	CooldownScope string // "" | "plan" | "model" | "key" | "key_model" | "quota"
	CooldownDur   time.Duration
	CooldownLabel string
	Summary       string
}

// classifiedFailure builds a FailureClass whose Summary is a bounded,
// client-safe classification. Upstream free text never enters Summary: the
// classifier may inspect bodies and messages to choose a class, but only
// deterministic summaries are stored in health state and shown in the UI.
func classifiedFailure(kind string, retryable, contextOnly bool, scope string, dur time.Duration, label, summary string) FailureClass {
	return FailureClass{
		Kind:          kind,
		Retryable:     retryable,
		ContextOnly:   contextOnly,
		CooldownScope: scope,
		CooldownDur:   dur,
		CooldownLabel: label,
		Summary:       router.SanitizeReason(summary),
	}
}

// ClassifyHTTPFailure implements the failure & cooldown matrix from docs/design/gateway.md §7.3.
func ClassifyHTTPFailure(status int, body []byte, h http.Header, planID string, health *router.HealthStore, refs ...string) FailureClass {
	// The body is inspected only to choose a class. No slice of it is ever
	// copied into FailureClass.Summary.
	lower := strings.ToLower(string(body))

	switch status {
	case http.StatusTooManyRequests:
		if isQuotaExhaustion(lower) {
			return quotaFailure("quota exhausted (429)")
		}
		return rateLimitFailure("rate limited (429)", h, planID, health, refs...)
	case http.StatusPaymentRequired:
		return quotaFailure("payment or quota required (402)")
	case http.StatusUnauthorized:
		return classifiedFailure(ErrKindAuthError, true, false, "key", 10*time.Minute, "key:10m", "upstream auth error (401)")
	case http.StatusForbidden:
		return classifiedFailure(ErrKindAuthError, true, false, "key", 10*time.Minute, "key:10m", "upstream permission denied (403)")
	case http.StatusNotFound:
		return classifiedFailure(ErrKindModelUnavailable, true, false, "model", 10*time.Minute, "model:10m", "model or endpoint not found (404)")
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		if isContextOverflow(lower) {
			return classifiedFailure(ErrKindContextOverflow, true, true, "", 0, "", "context length exceeded")
		}
		if strings.Contains(lower, "model_not_found") || strings.Contains(lower, "does not exist") ||
			(strings.Contains(lower, "response_format") && (strings.Contains(lower, "unavailable") || strings.Contains(lower, "unsupported") || strings.Contains(lower, "not support"))) {
			return classifiedFailure(ErrKindModelUnavailable, true, false, "model", 10*time.Minute, "model:10m", "model capability or endpoint unavailable")
		}
		if isQuotaExhaustion(lower) {
			return quotaFailure("quota exhausted")
		}
		// Only a real, pre-commit HTTP 400 can indicate vendor-specific
		// validation. Generic invalid_request_error also covers incompatible
		// thinking signatures. Explicit syntax/schema failures, 422 and local
		// validation errors remain terminal. The loop permits one vendor switch.
		if status == http.StatusBadRequest && !isMalformedPayload(lower) {
			return classifiedFailure(ErrKindVendorRejection, true, false, "", 0, "", "upstream rejected request (400)")
		}
		return classifiedFailure(ErrKindClientBadRequest, false, false, "", 0, "", "upstream invalid request ("+strconv.Itoa(status)+")")
	case http.StatusBadGateway, http.StatusServiceUnavailable:
		// Scope 502/503 to the failing (plan, model) pair so healthy sibling
		// models on multi-model plans remain eligible.
		return classifiedFailure(ErrKindUpstreamUnavailable, true, false, "model", 15*time.Second, "model:15s", "upstream server error ("+strconv.Itoa(status)+")")
	default:
		if status >= 500 || status == 0 {
			summary := "transport error"
			if status >= 500 {
				summary = "upstream server error (" + strconv.Itoa(status) + ")"
			} else if strings.Contains(lower, "timeout") || strings.Contains(lower, "deadline exceeded") {
				summary = "upstream timeout"
			}
			return classifiedFailure(ErrKindUpstreamUnavailable, true, false, "plan", 15*time.Second, "plan:15s", summary)
		}
		return classifiedFailure(ErrKindClientBadRequest, false, false, "", 0, "", "upstream rejected request ("+strconv.Itoa(status)+")")
	}
}

// planUnavailableFailure returns a plan-scoped upstream unavailability class
// for non-HTTP-502/503 failures (local response transform failures or empty 200
// generation payloads) that reflect the whole endpoint rather than one model.
func planUnavailableFailure(summary string) FailureClass {
	return classifiedFailure(ErrKindUpstreamUnavailable, true, false, "plan", 15*time.Second, "plan:15s", summary)
}

// classifyGenerationResponse validates a buffered generative success before commit.
func classifyGenerationResponse(proto string, body []byte) (FailureClass, bool) {
	hasOutput, err := codec.HasGenerationOutput(proto, body)
	if err == nil && hasOutput {
		return FailureClass{}, false
	}
	return planUnavailableFailure("upstream server error (502)"), true
}

// ClassifySSEFailure maps a fake-200 SSE error code/message onto FailureClass.
// The code and message are inspected only to choose a class. Upstream free
// text is never copied into FailureClass.Summary: a malicious or buggy
// upstream can put API keys, prompts, or response dumps in either field.
func ClassifySSEFailure(code, msg, planID string, health *router.HealthStore, refs ...string) FailureClass {
	return classifySSEFailure(code, msg, nil, planID, health, refs...)
}

func classifySSEFailure(code, msg string, h http.Header, planID string, health *router.HealthStore, refs ...string) FailureClass {
	combined := strings.ToLower(code + " " + msg)
	switch {
	case isQuotaExhaustion(combined) || strings.TrimSpace(code) == "402":
		return quotaFailure("upstream SSE error (quota_exhausted)")
	case isRateLimitSignal(combined) || isTransientQuotaLimit(combined, code):
		return rateLimitFailure("upstream SSE error (rate_limit)", h, planID, health, refs...)
	case strings.Contains(combined, "auth") || strings.Contains(combined, "invalid_api_key") || strings.Contains(combined, "permission"):
		return classifiedFailure(ErrKindAuthError, true, false, "key", 10*time.Minute, "key:10m", "upstream SSE error (auth_error)")
	case isContextOverflow(combined):
		return classifiedFailure(ErrKindContextOverflow, true, true, "", 0, "", "context length exceeded")
	case strings.Contains(combined, "model_not_found"):
		return classifiedFailure(ErrKindModelUnavailable, true, false, "model", 10*time.Minute, "model:10m", "model or endpoint not found")
	default:
		return classifiedFailure(ErrKindUpstreamUnavailable, true, false, "plan", 15*time.Second, "plan:15s", "upstream SSE error")
	}
}

func isContextOverflow(lower string) bool {
	return strings.Contains(lower, "context_length_exceeded") ||
		strings.Contains(lower, "maximum context length") ||
		strings.Contains(lower, "prompt is too long") ||
		strings.Contains(lower, "too many tokens")
}

func parseRetryAfter(h http.Header) time.Duration {
	if len(h) == 0 {
		return 0
	}
	for _, name := range []string{"Retry-After", "retry-after-ms"} {
		raw := strings.TrimSpace(h.Get(name))
		if raw == "" {
			continue
		}
		if name == "retry-after-ms" {
			if ms, err := strconv.ParseInt(raw, 10, 64); err == nil && ms > 0 {
				return time.Duration(ms) * time.Millisecond
			}
		}
		if sec, err := strconv.ParseInt(raw, 10, 64); err == nil && sec > 0 {
			return time.Duration(sec) * time.Second
		}
		if t, err := http.ParseTime(raw); err == nil {
			if d := time.Until(t); d > 0 {
				return d
			}
		}
	}
	return 0
}

func quotaFailure(summary string) FailureClass {
	return classifiedFailure(ErrKindQuotaExhausted, true, false, "quota", 0, "key:quota_exhausted", summary)
}

func rateLimitFailure(summary string, h http.Header, planID string, health *router.HealthStore, refs ...string) FailureClass {
	dur := parseRetryAfter(h)
	if dur <= 0 && health != nil {
		if len(refs) > 0 {
			dur = health.NextKeyBackoff(planID, refs[0])
		} else {
			dur = health.NextRateLimitBackoff(planID)
		}
	}
	if dur <= 0 {
		dur = 15 * time.Second
	}
	return classifiedFailure(ErrKindRateLimit, true, false, "key_model", dur, "key_model:"+dur.String(), summary)
}

var errorWordSeparators = strings.NewReplacer("_", " ", "-", " ")

func normalizedErrorText(lower string) string {
	return strings.Join(strings.Fields(errorWordSeparators.Replace(lower)), " ")
}

// Require deterministic billing or balance depletion evidence. Ordinary
// quota windows such as "quota exceeded" or "daily quota exhausted" are
// transient limits and must not indefinitely isolate a login.
func isQuotaExhaustion(lower string) bool {
	text := normalizedErrorText(lower)
	return strings.Contains(text, "insufficient quota") ||
		strings.Contains(text, "insufficient credit") || strings.Contains(text, "insufficient balance") ||
		strings.Contains(text, "credit balance is too low")
}

func isRateLimitSignal(lower string) bool {
	return strings.Contains(lower, "rate_limit") || strings.Contains(lower, "too many requests") || strings.Contains(lower, "429")
}

func isTransientQuotaLimit(lower, code string) bool {
	if strings.EqualFold(strings.TrimSpace(code), "quota") {
		return true
	}
	text := normalizedErrorText(lower)
	return strings.Contains(text, "quota exceeded") || strings.Contains(text, "quota exhausted") ||
		strings.Contains(text, "daily quota")
}

func isMalformedPayload(lower string) bool {
	for _, marker := range []string{
		"invalid json", "invalid_json", "malformed json", "json parse error", "could not parse the json",
		"missing required", "field required", "required field", "messages is required", "messages must be a non-empty array",
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}
