package executor

import (
	"net/http"
	"strings"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/lidessen/crabbro/internal/gateway/router"
)

const (
	testAPIKey      = "sk-abc123456789012345"
	testBearerToken = "Bearer secret-token-value"
	testEmail       = "user@example.com"
)

// assertSafeSummary enforces the classification boundary: summaries are
// bounded, single-line, and free of the upstream free text used to pick the
// class.
func assertSafeSummary(t *testing.T, summary string) {
	t.Helper()
	if summary == "" {
		t.Fatal("classified summary must not be empty")
	}
	if n := utf8.RuneCountInString(summary); n > 120 {
		t.Errorf("summary %q is %d runes, want <= 120", summary, n)
	}
	for _, banned := range []string{testAPIKey, "secret-token-value", testEmail, "<html", "<body", "?api_key=", "\n", "\r", "\t"} {
		if strings.Contains(summary, banned) {
			t.Errorf("summary %q leaked upstream text %q", summary, banned)
		}
	}
	for _, r := range summary {
		if unicode.IsControl(r) {
			t.Errorf("summary %q contains control character %U", summary, r)
		}
	}
}

func TestClassifyUnsupportedResponseFormatIsRetryable(t *testing.T) {
	body := []byte(`{"error":{"message":"This response_format type is unavailable now","type":"invalid_request_error"}}`)
	fc := ClassifyHTTPFailure(http.StatusBadRequest, body, make(http.Header), "deepseek", nil)
	if !fc.Retryable || fc.Kind != ErrKindModelUnavailable || fc.CooldownScope != "model" {
		t.Fatalf("unexpected classification: %+v", fc)
	}
	assertSafeSummary(t, fc.Summary)
}

// An upstream response body may be an HTML dump full of credentials, emails,
// query tokens, and newlines. The classifier may inspect it, but the result
// must be a fixed, deterministic summary.
func TestClassifyHTTPFailureNeverCopiesUpstreamBody(t *testing.T) {
	body := []byte("<html><body>" + testAPIKey + " " + testBearerToken + " " + testEmail +
		"\nhttps://upstream.example/v1/chat?api_key=leaked-token</body></html>")
	cases := []struct {
		status int
		want   string
	}{
		{http.StatusTooManyRequests, "rate limited (429)"},
		{http.StatusUnauthorized, "upstream auth error (401)"},
		{http.StatusForbidden, "upstream permission denied (403)"},
		{http.StatusNotFound, "model or endpoint not found (404)"},
		{http.StatusBadRequest, "upstream rejected request (400)"},
		{http.StatusUnprocessableEntity, "upstream invalid request (422)"},
		{http.StatusBadGateway, "upstream server error (502)"},
		{http.StatusTeapot, "upstream rejected request (418)"},
	}
	for _, tc := range cases {
		fc := ClassifyHTTPFailure(tc.status, body, make(http.Header), "plan-a", nil)
		if fc.Summary != tc.want {
			t.Errorf("status %d summary = %q, want %q", tc.status, fc.Summary, tc.want)
		}
		assertSafeSummary(t, fc.Summary)
	}
}

// Quota detection may read the body, but the stored summary stays fixed.
func TestClassifyHTTPFailureQuotaSummaryIsFixed(t *testing.T) {
	body := []byte(`{"error":{"message":"insufficient_quota ` + testAPIKey + ` ` + testEmail + `"}}`)
	fc := ClassifyHTTPFailure(http.StatusTooManyRequests, body, make(http.Header), "plan-a", nil)
	if fc.Kind != ErrKindQuotaExhausted || fc.Summary != "quota exhausted (429)" {
		t.Fatalf("unexpected classification: %+v", fc)
	}
	assertSafeSummary(t, fc.Summary)
}

// Status 0 carries a transport error string; only a fixed timeout/transport
// label may be stored.
func TestClassifyHTTPFailureTransportSummaryIsFixed(t *testing.T) {
	timeout := ClassifyHTTPFailure(0, []byte("dial tcp 10.0.0.1:443: i/o timeout "+testAPIKey), nil, "plan-a", nil)
	if timeout.Kind != ErrKindUpstreamUnavailable || timeout.Summary != "upstream timeout" {
		t.Fatalf("timeout classification = %+v", timeout)
	}
	assertSafeSummary(t, timeout.Summary)

	reset := ClassifyHTTPFailure(0, []byte("connection reset by peer "+testBearerToken), nil, "plan-a", nil)
	if reset.Kind != ErrKindUpstreamUnavailable || reset.Summary != "transport error" {
		t.Fatalf("transport classification = %+v", reset)
	}
	assertSafeSummary(t, reset.Summary)
}

// A fake-200 SSE error frame is fully upstream-controlled, including its
// message. Every class must store its own deterministic summary instead.
func TestClassifySSEFailureNeverCopiesUpstreamMessage(t *testing.T) {
	msg := "<html><body>" + testAPIKey + " " + testBearerToken + " " + testEmail +
		"\nhttps://upstream.example/v1/chat?api_key=leaked-token</body></html>"
	cases := []struct {
		code string
		want string
		kind string
	}{
		{"rate_limit_error", "upstream SSE error (rate_limit)", ErrKindRateLimit},
		{"insufficient_quota", "upstream SSE error (quota_exhausted)", ErrKindQuotaExhausted},
		{"authentication_error", "upstream SSE error (auth_error)", ErrKindAuthError},
		{"context_length_exceeded", "context length exceeded", ErrKindContextOverflow},
		{"model_not_found", "model or endpoint not found", ErrKindModelUnavailable},
		{"server_error", "upstream SSE error", ErrKindUpstreamUnavailable},
	}
	for _, tc := range cases {
		fc := ClassifySSEFailure(tc.code, msg, "plan-a", nil)
		if fc.Kind != tc.kind || fc.Summary != tc.want {
			t.Errorf("code %q classification = %+v, want kind %q summary %q", tc.code, fc, tc.kind, tc.want)
		}
		assertSafeSummary(t, fc.Summary)
	}
}

// Even a multi-kilobyte SSE message yields the same bounded summary.
func TestClassifySSEFailureBoundsHugeMessage(t *testing.T) {
	msg := strings.Repeat("<html><body>upstream dump</body></html>", 4096)
	fc := ClassifySSEFailure("rate_limit_error", msg, "plan-a", nil)
	if fc.Summary != "upstream SSE error (rate_limit)" {
		t.Fatalf("summary = %q, want fixed classification", fc.Summary)
	}
	assertSafeSummary(t, fc.Summary)
}

func TestRateLimitCooldownScopes(t *testing.T) {
	httpRate := ClassifyHTTPFailure(http.StatusTooManyRequests, nil, nil, "p", nil)
	sseRate := ClassifySSEFailure("rate_limit", "", "p", nil)
	for _, fc := range []FailureClass{httpRate, sseRate} {
		if fc.CooldownScope != "key_model" || fc.CooldownLabel != "key_model:15s" {
			t.Fatalf("rate limit: %+v", fc)
		}
	}
	for _, fc := range []FailureClass{ClassifyHTTPFailure(http.StatusTooManyRequests, []byte("insufficient_quota"), nil, "p", nil), ClassifyHTTPFailure(http.StatusPaymentRequired, nil, nil, "p", nil), ClassifySSEFailure("rate_limit_error", "insufficient credits", "p", nil)} {
		if fc.Kind != ErrKindQuotaExhausted || fc.CooldownScope != "quota" || fc.CooldownDur != 0 {
			t.Fatalf("quota: %+v", fc)
		}
	}
	for _, fc := range []FailureClass{ClassifyHTTPFailure(http.StatusTooManyRequests, []byte("Daily quota exhausted"), nil, "p", nil), ClassifySSEFailure("quota", "quota exceeded", "p", nil)} {
		if fc.Kind != ErrKindRateLimit || fc.CooldownScope != "key_model" || fc.CooldownDur != 15*time.Second {
			t.Fatalf("transient quota: %+v", fc)
		}
	}
}

func TestQuotaFailureClassification(t *testing.T) {
	health := router.NewHealthStore()
	for _, body := range []string{
		`{"error":{"message":"Insufficient credits"}}`,
		`{"error":{"code":"insufficient_credits"}}`,
		`{"error":{"message":"credit balance is too low"}}`,
		`{"error":{"code":"insufficient_quota"}}`,
	} {
		fc := ClassifyHTTPFailure(http.StatusTooManyRequests, []byte(body), nil, "p", health, "login")
		if fc.Kind != ErrKindQuotaExhausted || fc.CooldownScope != "quota" || !fc.Retryable {
			t.Fatalf("%s: %+v", body, fc)
		}
	}
	fc := ClassifySSEFailure("rate_limit_error", "429: insufficient credits", "p", health, "login")
	if fc.Kind != ErrKindQuotaExhausted || fc.CooldownScope != "quota" {
		t.Fatalf("explicit depletion must beat a generic rate-limit envelope: %+v", fc)
	}
	fc = ClassifyHTTPFailure(http.StatusTooManyRequests, []byte("Requests per minute quota exceeded"), nil, "p", health, "login")
	if fc.Kind != ErrKindRateLimit || fc.CooldownDur != 15*time.Second {
		t.Fatalf("rate limits should advance backoff: %+v", fc)
	}
	fc = ClassifySSEFailure("rate_limit_error", "Requests per minute quota exceeded", "p", health, "login")
	if fc.Kind != ErrKindRateLimit || fc.CooldownDur != 30*time.Second {
		t.Fatalf("transient limits should still advance backoff: %+v", fc)
	}
}

func TestTransientQuotaLimitsHonorRetryAfter(t *testing.T) {
	retry := http.Header{"Retry-After": {"90"}}
	for _, tc := range []struct {
		name string
		fc   FailureClass
	}{
		{"HTTP 429 daily quota exhausted", ClassifyHTTPFailure(http.StatusTooManyRequests, []byte(`{"error":{"message":"Daily quota exhausted"}}`), retry, "p", nil)},
		{"HTTP 429 quota exceeded", ClassifyHTTPFailure(http.StatusTooManyRequests, []byte(`{"error":{"message":"quota exceeded"}}`), retry, "p", nil)},
		{"HTTP 429 insufficient credits still blocks", ClassifyHTTPFailure(http.StatusTooManyRequests, []byte(`{"error":{"message":"Insufficient credits"}}`), retry, "p", nil)},
		{"SSE rate limit", classifySSEFailure("rate_limit_error", "slow down", retry, "p", nil)},
		{"SSE quota code", classifySSEFailure("quota", "quota exceeded", retry, "p", nil)},
		{"SSE quota message", classifySSEFailure("rate_limit_error", "Daily quota exhausted", retry, "p", nil)},
		{"SSE insufficient credits still blocks", classifySSEFailure("rate_limit_error", "insufficient credits", retry, "p", nil)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if strings.Contains(tc.name, "insufficient credits") {
				if tc.fc.Kind != ErrKindQuotaExhausted || tc.fc.CooldownScope != "quota" {
					t.Fatalf("explicit depletion must isolate login: %+v", tc.fc)
				}
				return
			}
			if tc.fc.Kind != ErrKindRateLimit || tc.fc.CooldownScope != "key_model" || tc.fc.CooldownDur != 90*time.Second || tc.fc.CooldownLabel != "key_model:1m30s" {
				t.Fatalf("temporary quota limit must honor Retry-After: %+v", tc.fc)
			}
		})
	}
	for _, fc := range []FailureClass{
		ClassifyHTTPFailure(http.StatusTooManyRequests, []byte("Daily quota exhausted"), http.Header{"Retry-After": {"invalid"}}, "p", nil),
		classifySSEFailure("rate_limit_error", "slow down", http.Header{"Retry-After": {"invalid"}}, "p", nil),
	} {
		if fc.Kind != ErrKindRateLimit || fc.CooldownDur != 15*time.Second {
			t.Fatalf("invalid Retry-After must fall back to local backoff: %+v", fc)
		}
	}
}

func TestPrecommitVendorRejectionClassification(t *testing.T) {
	for _, tc := range []struct {
		status     int
		body, kind string
	}{
		{400, "", ErrKindVendorRejection},
		{400, `{"error":{"type":"invalid_request_error","message":"Invalid signature in thinking block"}}`, ErrKindVendorRejection},
		{400, "invalid JSON", ErrKindClientBadRequest},
		{400, "missing required field: messages", ErrKindClientBadRequest},
		{422, "unsupported input", ErrKindClientBadRequest},
		{400, "maximum context length", ErrKindContextOverflow},
		{400, "insufficient_quota", ErrKindQuotaExhausted},
	} {
		fc := ClassifyHTTPFailure(tc.status, []byte(tc.body), nil, "p", nil)
		if fc.Kind != tc.kind || fc.Retryable != (tc.kind != ErrKindClientBadRequest) {
			t.Errorf("%d %q: %+v", tc.status, tc.body, fc)
		}
		assertSafeSummary(t, fc.Summary)
	}
}

func TestClassifyGenerationResponse(t *testing.T) {
	for _, tc := range []struct {
		name, proto, body string
		fail              bool
	}{
		{"anthropic empty", "anthropic", `{"content":[]}`, true},
		{"anthropic thinking", "anthropic", `{"content":[{"type":"thinking","thinking":"working"}]}`, true},
		{"anthropic redacted", "anthropic", `{"content":[{"type":"redacted_thinking","data":"opaque"}]}`, true},
		{"anthropic whitespace", "anthropic", `{"content":[{"type":"text","text":"  "}]}`, true},
		{"anthropic text", "anthropic", anthropicOK, false},
		{"anthropic tool", "anthropic", `{"content":[{"type":"tool_use","id":"call","name":"lookup","input":{}}]}`, false},
		{"chat empty", "openai-chat", `{"choices":[]}`, true},
		{"chat thinking", "openai-chat", `{"choices":[{"message":{"reasoning_content":"working","content":null}}]}`, true},
		{"chat later choice", "openai-chat", `{"choices":[{"message":{"content":""}},{"message":{"content":"ok"}}]}`, false},
		{"chat text", "openai-chat", `{"choices":[{"message":{"content":"ok"}}]}`, false},
		{"chat tool", "openai-chat", `{"choices":[{"message":{"tool_calls":[{"id":"call","function":{"name":"lookup","arguments":"{}"}}]}}]}`, false},
		{"responses empty", "openai-responses", `{"output":[]}`, true},
		{"responses thinking", "openai-responses", `{"output":[{"type":"reasoning","summary":[{"text":"working"}]}]}`, true},
		{"responses text", "openai-responses", `{"output":[{"type":"message","content":[{"type":"output_text","text":"ok"}]}]}`, false},
		{"responses tool", "openai-responses", `{"output":[{"type":"function_call","call_id":"call","name":"lookup","arguments":"{}"}]}`, false},
		{"responses custom tool", "openai-responses", `{"output":[{"type":"custom_tool_call","call_id":"call","name":"apply_patch","input":"{}"}]}`, false},
		{"responses computer call", "openai-responses", `{"output":[{"type":"computer_call","call_id":"call","action":{"type":"click"}}]}`, false},
		{"responses web search call", "openai-responses", `{"output":[{"type":"web_search_call","status":"completed"}]}`, false},
		{"responses empty message", "openai-responses", `{"output":[{"type":"message","content":[{"type":"output_text","text":"  "}]}]}`, true},
		{"gemini empty", "gemini", `{"candidates":[]}`, true},
		{"gemini thinking", "gemini", `{"candidates":[{"content":{"parts":[{"thought":true,"text":"working"}]}}]}`, true},
		{"gemini later candidate", "gemini", `{"candidates":[{"content":{"parts":[]}},{"content":{"parts":[{"text":"ok"}]}}]}`, false},
		{"gemini text", "gemini", `{"candidates":[{"content":{"parts":[{"text":"ok"}]}}]}`, false},
		{"gemini tool", "gemini", `{"candidates":[{"content":{"parts":[{"functionCall":{"name":"lookup","args":{}}}]}}]}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fc, failed := classifyGenerationResponse(tc.proto, []byte(tc.body))
			if failed != tc.fail {
				t.Fatalf("failed=%v, classification=%+v", failed, fc)
			}
			if failed && (!fc.Retryable || fc.Kind != ErrKindUpstreamUnavailable || fc.CooldownLabel != "plan:15s") {
				t.Fatalf("unexpected classification: %+v", fc)
			}
		})
	}
}
