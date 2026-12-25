package router

import (
	"strings"
	"testing"
	"time"
	"unicode"
)

const (
	testReasonAPIKey = "sk-abc123456789012345"
	testReasonBearer = "Bearer secret-token-value"
	testReasonEmail  = "user@example.com"
)

// assertNoLeakedText enforces the strict allowlist boundary: no fragment of
// unrecognized input, secret-like token, HTML, URL, or control character may
// survive sanitization.
func assertNoLeakedText(t *testing.T, reason string) {
	t.Helper()
	for _, banned := range []string{
		testReasonAPIKey, "secret-token-value", testReasonEmail,
		"private response", "credential=example-secret", "xsk-example",
		"leaked-token", "secondary-leak", "quoted-leak", "json-leak",
		"<html", "<body", "?api_key=", "https://", "\n", "\r", "\t",
	} {
		if strings.Contains(reason, banned) {
			t.Errorf("reason %q leaked %q", reason, banned)
		}
	}
	for _, r := range reason {
		if unicode.IsControl(r) {
			t.Errorf("reason %q contains control character %U", reason, r)
		}
	}
}

// unsafeReasonSamples are shaped like upstream bodies and query strings: HTML,
// a private response dump, credential parameters, odd key prefixes, a fake API
// key, a Bearer token, an email, query tokens, newlines, and a large payload.
func unsafeReasonSamples() []string {
	return []string{
		"<body>private response</body>",
		"?credential=example-secret",
		"xsk-example",
		testReasonAPIKey,
		testReasonBearer,
		testReasonEmail,
		unsafeReason(),
	}
}

func unsafeReason() string {
	return "<html><body>private response</body> " + testReasonAPIKey + " " + testReasonBearer + " " + testReasonEmail +
		" ?credential=example-secret xsk-example" +
		"\nhttps://upstream.example/v1/chat?api_key=leaked-token&key=secondary-leak" +
		` api_key="quoted-leak" {"api_key":"json-leak"}` +
		" " + strings.Repeat("<div>response dump</div>", 64) + "</html>"
}

// The allowlist is closed: every fixed classifier summary passes unchanged,
// including the parameterized status-code formats.
func TestSanitizeReasonAllowsOnlyClassifiedSummaries(t *testing.T) {
	allowed := []string{
		"rate limited (429)",
		"quota exhausted",
		"quota exhausted (429)",
		"payment or quota required (402)",
		"upstream auth error (401)",
		"upstream permission denied (403)",
		"model or endpoint not found",
		"model or endpoint not found (404)",
		"model capability or endpoint unavailable",
		"context length exceeded",
		"upstream timeout",
		"transport error",
		"mid-stream drop",
		"upstream SSE error",
		"upstream SSE error (rate_limit)",
		"upstream SSE error (quota_exhausted)",
		"upstream SSE error (auth_error)",
		"429 rate limited",
		"insufficient balance",
		"upstream invalid request (400)",
		"upstream invalid request (422)",
		"upstream rejected request (418)",
		"upstream server error (502)",
		"upstream server error (503)",
	}
	for _, reason := range allowed {
		if got := SanitizeReason(reason); got != reason {
			t.Errorf("SanitizeReason(%q) = %q, want the classified summary unchanged", reason, got)
		}
	}
}

// Unrecognized text may never pass, and no part of it may be echoed: the only
// output is the fixed unclassified marker.
func TestSanitizeReasonRejectsUnrecognizedText(t *testing.T) {
	cases := append(unsafeReasonSamples(),
		"rate limited (429) please retry",
		"prefix rate limited (429)",
		"upstream invalid request (40)",
		"upstream invalid request (4000)",
		"upstream server error (50x)",
	)
	for _, reason := range cases {
		got := SanitizeReason(reason)
		if got != unclassifiedReason {
			t.Errorf("SanitizeReason(%q) = %q, want %q", reason, got, unclassifiedReason)
		}
		assertNoLeakedText(t, got)
	}
}

// Normalization collapses whitespace and control characters before the exact
// allowlist check; empty input stays empty.
func TestSanitizeReasonNormalizesBeforeMatching(t *testing.T) {
	if got := SanitizeReason("\n rate  limited\t(429) "); got != "rate limited (429)" {
		t.Errorf("normalized classified reason = %q, want %q", got, "rate limited (429)")
	}
	for _, reason := range []string{"", " \n\t\x00 "} {
		if got := SanitizeReason(reason); got != "" {
			t.Errorf("SanitizeReason(%q) = %q, want empty", reason, got)
		}
	}
}

// The store itself must not retain raw free text even when an internal caller
// bypasses the classifier.
func TestHealthStoreCooldownsStoreClassifiedOrOmittedReasons(t *testing.T) {
	now := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	h := NewHealthStore()

	var callbackReason string
	h.OnChange = func(planID, state, reason string) {
		callbackReason = reason
	}
	h.EnterPlanCooldown("plan-a", "plan", unsafeReason(), time.Minute, now)
	if callbackReason != unclassifiedReason {
		t.Errorf("callback reason = %q, want %q", callbackReason, unclassifiedReason)
	}
	assertNoLeakedText(t, callbackReason)

	h.mu.Lock()
	storedPlan := h.plans["plan-a"].lastError
	h.mu.Unlock()
	if storedPlan != unclassifiedReason {
		t.Errorf("stored plan reason = %q, want %q", storedPlan, unclassifiedReason)
	}
	assertNoLeakedText(t, storedPlan)
	if got := h.Snapshot("plan-a", now).LastError; got != unclassifiedReason {
		t.Errorf("plan snapshot reason = %q, want %q", got, unclassifiedReason)
	}

	h.EnterModelCooldown("plan-b", "model-x", unsafeReason(), time.Minute, now)
	h.mu.Lock()
	storedModel := h.plans["plan-b"].lastError
	h.mu.Unlock()
	if storedModel != unclassifiedReason {
		t.Errorf("stored model reason = %q, want %q", storedModel, unclassifiedReason)
	}
	if got := h.Snapshot("plan-b", now).LastError; got != unclassifiedReason {
		t.Errorf("model snapshot reason = %q, want %q", got, unclassifiedReason)
	}

	// A classified summary is what the classifier emits, so it survives.
	h.EnterPlanCooldown("plan-c", "plan", "quota exhausted", time.Minute, now)
	if got := h.Snapshot("plan-c", now).LastError; got != "quota exhausted" {
		t.Errorf("classified snapshot reason = %q, want %q", got, "quota exhausted")
	}
}

// Snapshot is the API boundary: even state written directly must come out as
// either an allowlisted summary or the fixed unclassified marker.
func TestSnapshotWithCredentialCooling(t *testing.T) {
	h := NewHealthStore()
	now := time.Now()
	h.EnterKeyCooldown("p", "a", time.Minute, now)
	if snap := h.SnapshotWithCredential("p", "a", true, now); snap.Healthy || snap.CooldownUntil == nil || !snap.CooldownUntil.Equal(now.Add(time.Minute)) {
		t.Fatalf("cooling key snapshot = %+v", snap)
	}
	if snap := h.SnapshotWithCredential("p", "b", true, now); !snap.Healthy {
		t.Fatalf("replacement credential snapshot = %+v", snap)
	}
	if snap := h.SnapshotWithCredential("p", "a", true, now.Add(time.Minute)); !snap.Healthy {
		t.Fatalf("expired cooldown snapshot = %+v", snap)
	}
}

func TestHealthStoreSnapshotOmitsUnrecognizedDirectState(t *testing.T) {
	for _, reason := range unsafeReasonSamples() {
		h := NewHealthStore()
		h.mu.Lock()
		h.ensureLocked("plan-direct").lastError = reason
		h.mu.Unlock()

		got := h.Snapshot("plan-direct", time.Now().UTC()).LastError
		if got != unclassifiedReason {
			t.Errorf("snapshot reason for %q = %q, want %q", reason, got, unclassifiedReason)
		}
		assertNoLeakedText(t, got)
	}
}

func TestKeyHealthSnapshotsAndScopedReset(t *testing.T) {
	now := time.Now()
	var nilStore *HealthStore
	if got := nilStore.SnapshotWithCredential("p", "b", true, now); got.KeyState == nil || got.KeyState.Ref != "b" || !got.KeyState.Healthy {
		t.Fatalf("defaults: %+v", got)
	}
	h := NewHealthStore()
	h.EnterKeyCooldownWithReason("p", "a", "payment or quota required (402)", time.Minute, now)
	h.EnterKeyModelCooldown("p", "b", "z", "rate limited (429)", time.Minute, now)
	h.EnterKeyModelCooldown("p", "b", "a", "secret text", time.Minute, now)
	got := h.SnapshotWithCredential("p", "b", true, now)
	if !got.Healthy || len(got.KeyState.CoolingModels) != 2 || got.KeyState.CoolingModels[0].Model != "a" || got.KeyState.CoolingModels[0].Reason != unclassifiedReason {
		t.Fatalf("snapshot: %+v", got)
	}
	h.SetKeyDisabled("p", "b", true)
	got = h.SnapshotWithCredential("p", "b", true, now)
	if got.Healthy || got.CooldownScope != "key" || got.CooldownUntil != nil {
		t.Fatalf("unavailable: %+v", got)
	}
	h.ResetKeyCooldown("p", "b", "a")
	if h.IsKeyModelCooling("p", "b", "a", now) || !h.IsKeyModelCooling("p", "b", "z", now) || !h.IsKeyCooling("p", "a", now) {
		t.Fatal("model reset not isolated")
	}
	h.ResetKeyCooldown("p", "b", "")
	if h.IsKeyModelCooling("p", "b", "z", now) || !h.IsKeyDisabled("p", "b") || !h.IsKeyCooling("p", "a", now) {
		t.Fatal("key reset not isolated")
	}
}

func TestQuotaBlockRequiresLoginReset(t *testing.T) {
	h := NewHealthStore()
	now := time.Now()
	if !h.BlockExhaustedQuota("p", "a", "quota exhausted") || h.BlockExhaustedQuota("p", "a", "quota exhausted") {
		t.Fatal("only the first exhaustion should raise a recovery signal")
	}
	h.RecordAttempt("p", "sibling", AttemptMetrics{}, now)
	h.ResetKeyCooldown("p", "a", "sibling")
	if got := h.SnapshotWithCredential("p", "a", true, now.Add(24*time.Hour)); got.Healthy || got.KeyState.Healthy || got.KeyState.LastError != "quota exhausted" {
		t.Fatalf("login block must survive success, elapsed time and model-only reset: %+v", got)
	}
	if got := h.SnapshotWithCredential("p", "b", true, now); !got.Healthy {
		t.Fatalf("replacement credential must not inherit the block: %+v", got)
	}
	h.ResetKeyCooldown("p", "a", "")
	if h.IsQuotaBlocked("p", "a") || !h.BlockExhaustedQuota("p", "a", "quota exhausted") {
		t.Fatal("login reset should reopen the login and allow a new exhaustion signal")
	}
	h.ResetCooldown("p")
	if h.IsQuotaBlocked("p", "a") {
		t.Fatal("plan reset should reopen the login")
	}
}

func TestSuccessClearsVendorRejectionCooldownWithEpoch(t *testing.T) {
	h := NewHealthStore()
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)

	reject := h.RecordAttemptWithEpoch("plan", "model", AttemptMetrics{Failed: true, VendorRejected: true}, now)
	if !h.ModelSnapshot("plan", "model", now).demoted {
		t.Fatal("vendor rejection soft demotion not active")
	}
	if !h.EnterVendorRejectionCooldown("plan", "model", "upstream rejected request (400)", time.Minute, now, reject) {
		t.Fatal("fresh rejection cooldown was not committed")
	}
	if !h.IsModelCooling("plan", "model", now) {
		t.Fatal("vendor rejection cooldown not active")
	}
	if h.IsModelCooling("plan", "model", now.Add(time.Minute)) {
		t.Fatal("vendor rejection cooldown did not expire")
	}

	// A success clears demotion and the vendor-rejection cooldown in the same
	// critical section that advances the epoch.
	h.RecordAttemptWithEpoch("plan", "model", AttemptMetrics{}, now.Add(time.Second))
	if h.ModelSnapshot("plan", "model", now.Add(time.Second)).demoted {
		t.Fatal("success did not clear soft demotion")
	}
	if h.IsModelCooling("plan", "model", now.Add(time.Second)) {
		t.Fatal("success did not clear vendor rejection cooldown")
	}

	// Reverse ordering: a rejection recorded after that success observes the
	// advanced epoch, so its committed cooldown survives because the earlier
	// success has no later clear step.
	laterReject := h.RecordAttemptWithEpoch("plan", "model", AttemptMetrics{Failed: true, VendorRejected: true}, now.Add(2*time.Second))
	if !h.EnterVendorRejectionCooldown("plan", "model", "upstream rejected request (400)", time.Minute, now.Add(3*time.Second), laterReject) {
		t.Fatal("later rejection should commit its cooldown")
	}
	if !h.IsModelCooling("plan", "model", now.Add(3*time.Second)) {
		t.Fatal("earlier success cleared a newer rejection cooldown")
	}
}

func TestVendorRejectionCooldownRequiresUnchangedSuccessEpoch(t *testing.T) {
	h := NewHealthStore()
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	rejected := h.RecordAttemptWithEpoch("p", "m", AttemptMetrics{Failed: true, VendorRejected: true}, now)
	succeeded := h.RecordAttemptWithEpoch("p", "m", AttemptMetrics{}, now.Add(time.Second))
	if rejected.Success == succeeded.Success {
		t.Fatalf("success did not advance the pair epoch: %d == %d", rejected.Success, succeeded.Success)
	}
	if h.EnterVendorRejectionCooldown("p", "m", "upstream rejected request (400)", time.Minute, now.Add(2*time.Second), rejected) {
		t.Fatal("stale rejection epoch must not commit a cooldown after a success")
	}
	if h.IsModelCooling("p", "m", now.Add(2*time.Second)) {
		t.Fatal("cooldown unexpectedly active")
	}
	if !h.EnterVendorRejectionCooldown("p", "m", "upstream rejected request (400)", time.Minute, now.Add(2*time.Second), succeeded) {
		t.Fatal("current epoch should commit a cooldown")
	}
	if !h.IsModelCooling("p", "m", now.Add(2*time.Second)) {
		t.Fatal("cooldown not active")
	}
}

func TestVendorRejectionEpochSurvivesReset(t *testing.T) {
	h := NewHealthStore()
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	for i := range 4 {
		h.RecordAttemptWithEpoch("plan", "model", AttemptMetrics{Failed: true}, now.Add(time.Duration(i)*time.Millisecond))
	}
	reject := h.RecordAttemptWithEpoch("plan", "model", AttemptMetrics{Failed: true, VendorRejected: true}, now.Add(10*time.Millisecond))
	h.ResetCooldown("plan")
	if h.EnterVendorRejectionCooldown("plan", "model", "upstream rejected request (400)", time.Minute, now.Add(time.Second), reject) {
		t.Fatal("stale rejection cooldown committed after reset")
	}
	fresh := h.RecordAttemptWithEpoch("plan", "model", AttemptMetrics{Failed: true, VendorRejected: true}, now.Add(2*time.Second))
	if !h.EnterVendorRejectionCooldown("plan", "model", "upstream rejected request (400)", time.Minute, now.Add(3*time.Second), fresh) {
		t.Fatal("fresh rejection after reset was not committed")
	}
	if !h.IsModelCooling("plan", "model", now.Add(3*time.Second)) {
		t.Fatal("fresh rejection cooldown not active")
	}
}

func TestStaleTimestampSuccessClearsVendorRejectionCooldown(t *testing.T) {
	h := NewHealthStore()
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	revision := h.RecordAttemptWithEpoch("p", "m", AttemptMetrics{Failed: true, VendorRejected: true}, now)
	if !h.EnterVendorRejectionCooldown("p", "m", "upstream rejected request (400)", time.Minute, now.Add(time.Second), revision) {
		t.Fatal("vendor rejection cooldown not committed")
	}
	// The success captured its timestamp before the cooldown committed but is
	// serialized after it; recovery follows lock order, not wall clock.
	h.RecordAttemptWithEpoch("p", "m", AttemptMetrics{}, now)
	if h.IsModelCooling("p", "m", now.Add(2*time.Second)) {
		t.Fatal("success serialized after the commit kept the vendor rejection cooldown")
	}
}

// TestVendorRejectionCooldownRecoveryFollowsSerializedOrder replays the
// interleaving where request B captures its success timestamp T1, is preempted
// before acquiring the health lock, request A commits the vendor-rejection
// cooldown at T2 > T1, and B then records success. The success is serialized
// after the rejection commit and must clear the hard cooldown even though its
// captured timestamp precedes the commit timestamp.
func TestVendorRejectionCooldownRecoveryFollowsSerializedOrder(t *testing.T) {
	h := NewHealthStore()
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	rejected := h.RecordAttemptWithEpoch("p", "m", AttemptMetrics{Failed: true, VendorRejected: true}, now)
	successCapturedAt := now.Add(time.Second)
	commitAt := now.Add(2 * time.Second)
	if !h.EnterVendorRejectionCooldown("p", "m", "upstream rejected request (400)", time.Minute, commitAt, rejected) {
		t.Fatal("vendor rejection cooldown not committed")
	}
	if !h.IsModelCooling("p", "m", commitAt) {
		t.Fatal("precondition: model should be cooling after rejected commit")
	}
	h.RecordAttemptWithEpoch("p", "m", AttemptMetrics{}, successCapturedAt)
	if h.IsModelCooling("p", "m", commitAt) {
		t.Fatal("serialized-after success left the model hard-cooled")
	}
	// A stale rejection still carrying the pre-success epoch cannot re-cool the
	// recovered model after the success.
	if h.EnterVendorRejectionCooldown("p", "m", "upstream rejected request (400)", time.Minute, commitAt, rejected) {
		t.Fatal("stale rejection epoch re-committed a cooldown after success")
	}
	if h.IsModelCooling("p", "m", commitAt) {
		t.Fatal("stale rejection re-cooled the recovered model")
	}
}

func TestSuccessDoesNotClearHardModelCooldown(t *testing.T) {
	h := NewHealthStore()
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	h.EnterModelCooldown("p", "m", "model or endpoint not found (404)", 10*time.Minute, now)
	h.RecordAttemptWithEpoch("p", "m", AttemptMetrics{}, now.Add(time.Second))
	if !h.IsModelCooling("p", "m", now.Add(time.Second)) {
		t.Fatal("success cleared a model_unavailable hard cooldown")
	}
}
