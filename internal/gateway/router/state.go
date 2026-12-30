// Package router implements Crabbro's 4-stage multi-objective gateway router
// balancing prompt cache gravity, rolling quota urgency, and model quality.
package router

import (
	"container/list"
	"context"
	"math"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/lidessen/crabbro/internal/gateway/ledger"
)

const (
	defaultSessionCacheCap = 4096
	// unclassifiedReason is the only text stored or shown when a reason is
	// not one of the classifier's fixed summaries. No part of the input is
	// echoed: it may hold upstream bodies, credentials, or prompts.
	unclassifiedReason = "unclassified failure (details omitted)"
)

var (
	// classifiedReasons is the closed set of fixed summaries emitted by
	// internal/gateway/executor/classify.go. Anything not in this set and
	// not matching classifiedReasonPatterns is unclassified.
	classifiedReasons = map[string]struct{}{
		"rate limited (429)":                       {},
		"quota exhausted":                          {},
		"quota exhausted (429)":                    {},
		"payment or quota required (402)":          {},
		"upstream auth error (401)":                {},
		"upstream permission denied (403)":         {},
		"model or endpoint not found":              {},
		"model or endpoint not found (404)":        {},
		"model capability or endpoint unavailable": {},
		"context length exceeded":                  {},
		"upstream timeout":                         {},
		"transport error":                          {},
		"mid-stream drop":                          {},
		"upstream SSE error":                       {},
		"upstream SSE error (rate_limit)":          {},
		"upstream SSE error (quota_exhausted)":     {},
		"upstream SSE error (auth_error)":          {},
		"429 rate limited":                         {},
		"insufficient balance":                     {},
	}
	// classifiedReasonPatterns allows only the classifier's parameterized
	// status-code summaries; the digits are the sole variable part.
	classifiedReasonPatterns = []*regexp.Regexp{
		regexp.MustCompile(`^upstream invalid request \(\d{3}\)$`),
		regexp.MustCompile(`^upstream rejected request \(\d{3}\)$`),
		regexp.MustCompile(`^upstream server error \(\d{3}\)$`),
	}
)

// SanitizeReason restricts an arbitrary failure reason to the fixed summaries
// the gateway classifier emits, so it is safe to store in health state and
// render in the UI. Whitespace and control characters are normalized first;
// an empty result stays empty. Any non-empty input outside the allowlist
// becomes unclassifiedReason, and no substring of the input is copied into
// the result, so upstream bodies, credentials, URLs, prompts, and emails
// cannot pass through.
func SanitizeReason(reason string) string {
	reason = normalizeReason(reason)
	if reason == "" {
		return ""
	}
	if _, ok := classifiedReasons[reason]; ok {
		return reason
	}
	for _, pattern := range classifiedReasonPatterns {
		if pattern.MatchString(reason) {
			return reason
		}
	}
	return unclassifiedReason
}

// normalizeReason collapses whitespace and control characters into single
// spaces and trims both ends.
func normalizeReason(reason string) string {
	return strings.Join(strings.Fields(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			return ' '
		}
		return r
	}, reason)), " ")
}

// SessionCacheEntry tracks the last warm upstream target and recent real
// input token telemetry for a session.
type SessionCacheEntry struct {
	SessionKey          string
	LastPlan            string
	LastModel           string
	LastProtocol        string
	LastCredentialRef   string
	WarmPrefixTokens    int64
	LastInputTokens     int64
	LastEstimatedTokens int64
	LastSuccessAt       time.Time
}

// SessionCacheStore is a concurrency-safe LRU of recent session placements.
type SessionCacheStore struct {
	cap     int
	mu      sync.Mutex
	ll      *list.List
	entries map[string]*list.Element
}

// NewSessionCacheStore creates a SessionCacheStore bounded to cap entries.
func NewSessionCacheStore(cap int) *SessionCacheStore {
	if cap <= 0 {
		cap = defaultSessionCacheCap
	}
	return &SessionCacheStore{
		cap:     cap,
		ll:      list.New(),
		entries: make(map[string]*list.Element, 128),
	}
}

// Get returns the warm entry for sessionKey if present.
func (s *SessionCacheStore) Get(sessionKey string) (SessionCacheEntry, bool) {
	if s == nil || sessionKey == "" {
		return SessionCacheEntry{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	elem, ok := s.entries[sessionKey]
	if !ok {
		return SessionCacheEntry{}, false
	}
	s.ll.MoveToFront(elem)
	return *elem.Value.(*SessionCacheEntry), true
}

// Update records a successful exchange for sessionKey.
func (s *SessionCacheStore) Update(entry SessionCacheEntry) {
	if s == nil || entry.SessionKey == "" {
		return
	}
	if entry.LastSuccessAt.IsZero() {
		entry.LastSuccessAt = time.Now().UTC()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if elem, ok := s.entries[entry.SessionKey]; ok {
		cur := elem.Value.(*SessionCacheEntry)
		*cur = entry
		s.ll.MoveToFront(elem)
		return
	}
	if s.ll.Len() >= s.cap {
		if back := s.ll.Back(); back != nil {
			old := back.Value.(*SessionCacheEntry)
			delete(s.entries, old.SessionKey)
			s.ll.Remove(back)
		}
	}
	cp := entry
	elem := s.ll.PushFront(&cp)
	s.entries[entry.SessionKey] = elem
}

type ModelCooldownSnapshot struct {
	Model  string
	Until  time.Time
	Reason string
}

type KeyHealthSnapshot struct {
	Ref           string
	Disabled      bool
	Healthy       bool
	CooldownUntil *time.Time
	LastError     string
	CoolingModels []ModelCooldownSnapshot
}

// PlanHealthSnapshot summarizes live cooldown and EWMA health for one plan.
type PlanHealthSnapshot struct {
	KeyState      *KeyHealthSnapshot
	Healthy       bool
	CooldownUntil *time.Time
	CooldownScope string
	LastError     string
	InFlight      int
	ErrorEWMA     float64
	LatencyEWMAMs float64
}

// ModelHealthSnapshot holds independent estimates for one plan and model.
// Zero speed or TTFT denotes an unobserved metric.
type ModelHealthSnapshot struct {
	OutputTokPerSecEWMA             float64
	TTFTEWMA                        float64 // milliseconds
	ErrorEWMA                       float64
	speedConfidence, ttftConfidence float64
	demoted                         bool
}

type modelState struct {
	speed, ttft, errors metricEWMA
	demotedUntil        time.Time
	successSeq          uint64
}

// ModelEpoch identifies the success/reset generation for a (plan, model)
// pair. Deferred vendor-rejection cooldowns are committed only while the epoch
// captured at rejection time still matches, so a newer success or reset wins.
type ModelEpoch struct {
	Success uint64
	Reset   uint64
}

// precedes reports whether e was recorded before other in serialized epoch
// order. Resets dominate for the same pair; within one reset generation the
// success sequence orders events.
func (e ModelEpoch) precedes(other ModelEpoch) bool {
	if e.Reset != other.Reset {
		return e.Reset < other.Reset
	}
	return e.Success < other.Success
}

// vendorRejectionCooldown is a short hard cooldown committed after a vendor
// rejection is proven vendor-specific by another candidate succeeding in the
// same request. Unlike other hard model cooldowns, a later serialized success
// clears it. Recovery depends only on serialized event order: the stored
// rejection epoch is older than every success recorded after the commit, so
// the success clears the cooldown regardless of the timestamps captured
// before taking the health lock.
type vendorRejectionCooldown struct {
	until          time.Time
	rejectionEpoch ModelEpoch
}

type metricEWMA struct {
	value float64
	at    time.Time
}

const (
	speedHalfLife    = 30 * time.Minute
	errorHalfLife    = 5 * time.Minute
	healthAlpha      = 0.2
	neutralTokPerSec = 40
	neutralTTFTMs    = 1000
)

func (m metricEWMA) estimate(now time.Time, neutral float64, halfLife time.Duration) (float64, float64) {
	if m.at.IsZero() {
		return 0, 0
	}
	confidence := math.Exp2(-float64(max(0, now.Sub(m.at))) / float64(halfLife))
	return neutral + (m.value-neutral)*confidence, confidence
}

func (m *metricEWMA) observe(now time.Time, sample float64, halfLife time.Duration, isError bool) {
	// After a long gap a fresh sample should replace stale history.
	_, confidence := m.estimate(now, 0, halfLife)
	historyWeight := (1 - healthAlpha) * confidence
	if isError {
		m.value = historyWeight*m.value + healthAlpha*sample
	} else {
		m.value = historyWeight*m.value + (1-historyWeight)*sample
	}
	if now.After(m.at) {
		m.at = now
	}
}

// ModelSnapshot decays idle measurements without mutating state on preview.
func (h *HealthStore) ModelSnapshot(planID, model string, now time.Time) ModelHealthSnapshot {
	if h == nil {
		return ModelHealthSnapshot{}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	st := h.plans[planID]
	if st == nil {
		return ModelHealthSnapshot{}
	}
	m := st.models[model]
	var snap ModelHealthSnapshot
	snap.demoted = now.Before(m.demotedUntil)
	snap.OutputTokPerSecEWMA, snap.speedConfidence = m.speed.estimate(now, neutralTokPerSec, speedHalfLife)
	snap.TTFTEWMA, snap.ttftConfidence = m.ttft.estimate(now, neutralTTFTMs, speedHalfLife)
	snap.ErrorEWMA, _ = m.errors.estimate(now, 0, errorHalfLife)
	return snap
}

type planState struct {
	models         map[string]modelState
	cooldownUntil  time.Time
	cooldownScope  string
	cooldownReason string
	lastError      string
	cooldownStep   int
	inFlight       int
	errorEWMA      float64
	latencyEWMA    float64
	modelCool      map[string]time.Time
	modelReason    map[string]string
	vendorCool     map[string]vendorRejectionCooldown
	resetEpoch     uint64
	keyCool        map[string]time.Time
	keyStep        map[string]int
	keyReason      map[string]string
	quotaBlocked   map[string]string // credential ref -> sanitized exhaustion reason
	keyModelCool   map[string]time.Time
	keyModelReason map[string]string
	keyDisabled    map[string]bool
}

// HealthStore tracks active plan/model cooldowns, concurrency, and EWMA health.
type HealthStore struct {
	OnChange func(planID, state, reason string)

	mu    sync.Mutex
	plans map[string]*planState
}

// NewHealthStore creates an empty HealthStore.
func NewHealthStore() *HealthStore {
	return &HealthStore{plans: map[string]*planState{}}
}

// NewWarmHealthStore replays completed attempts before the gateway accepts
// traffic. A missing, busy or unreadable ledger leaves an empty health store.
func NewWarmHealthStore(db *ledger.Store, now time.Time) *HealthStore {
	h := NewHealthStore()
	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Millisecond)
	defer cancel()
	entries, err := db.RecentAttempts(ctx, now.Add(-30*time.Minute), now, 512)
	if err != nil {
		return h
	}
	for _, e := range entries {
		if e.PlanID == ledger.RouterPlanID || e.Model == "" || e.Status == 499 || e.ErrorKind == "client_canceled" || e.ErrorKind == "downstream_stream" || e.ErrorKind == "decision_refusal" || (e.Status == 0 && e.ErrorKind == "") {
			continue
		}
		a := AttemptMetrics{
			Failed:            e.ErrorKind != "" || e.Status < 200 || e.Status >= 300,
			VendorRejected:    e.Status == 400 && e.ErrorKind == "vendor_rejection",
			LatencyMs:         e.DurationMs,
			TTFTMs:            e.TTFTMs,
			GenMs:             e.GenMs,
			OutputTokens:      e.OutputTokens,
			ReasoningTokens:   e.ReasoningTokens,
			ReasoningStreamed: e.ReasoningStreamed,
			Protocol:          e.Protocol,
		}
		// The ledger has no credential identity. Preserve only a soft model
		// penalty for the remainder of a forbidden key's ten-minute cooldown.
		if e.Status == 403 && e.ErrorKind == "auth_error" {
			a.authUntil = e.Timestamp.Add(10 * time.Minute)
		}
		h.RecordAttempt(e.PlanID, e.Model, a, e.Timestamp)
	}
	return h
}

func (h *HealthStore) ensureLocked(planID string) *planState {
	st, ok := h.plans[planID]
	if !ok {
		st = &planState{modelCool: map[string]time.Time{}, modelReason: map[string]string{}, vendorCool: map[string]vendorRejectionCooldown{}, keyCool: map[string]time.Time{}, keyStep: map[string]int{}, keyReason: map[string]string{}, keyModelCool: map[string]time.Time{}, keyModelReason: map[string]string{}, keyDisabled: map[string]bool{}}
		h.plans[planID] = st
	}
	return st
}

// NextRateLimitBackoff returns the exponential backoff duration (15s, 30s, 60s, max 5m)
// for a plan's consecutive rate-limit failures.
func (h *HealthStore) NextRateLimitBackoff(planID string) time.Duration {
	h.mu.Lock()
	defer h.mu.Unlock()
	st := h.ensureLocked(planID)
	d := 15 * time.Second << st.cooldownStep
	if d > 5*time.Minute {
		d = 5 * time.Minute
	}
	if st.cooldownStep < 5 {
		st.cooldownStep++
	}
	return d
}

// NextKeyBackoff advances the independent rate-limit backoff for a key.
func (h *HealthStore) NextKeyBackoff(planID, ref string) time.Duration {
	h.mu.Lock()
	defer h.mu.Unlock()
	st := h.ensureLocked(planID)
	d := 15 * time.Second << st.keyStep[ref]
	if d > 5*time.Minute {
		d = 5 * time.Minute
	}
	if st.keyStep[ref] < 5 {
		st.keyStep[ref]++
	}
	return d
}
func (h *HealthStore) ResetKeyBackoff(planID, ref string) {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	st := h.ensureLocked(planID)
	delete(st.keyStep, ref)
}
func (h *HealthStore) EnterKeyCooldown(planID, ref string, dur time.Duration, now time.Time) {
	h.EnterKeyCooldownWithReason(planID, ref, "", dur, now)
}

func (h *HealthStore) EnterKeyCooldownWithReason(planID, ref, reason string, dur time.Duration, now time.Time) {
	if h == nil || ref == "" || dur <= 0 {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	st := h.ensureLocked(planID)
	until := now.Add(dur)
	if until.After(st.keyCool[ref]) {
		st.keyCool[ref] = until
	}
	st.keyReason[ref] = SanitizeReason(reason)
	st.lastError = st.keyReason[ref]
}
func (h *HealthStore) IsKeyCooling(planID, ref string, now time.Time) bool {
	cooling, _, _ := h.KeyCoolingReason(planID, ref, now)
	return cooling
}

// KeyCoolingReason returns whether ref is cooling at now along with its expiry
// and sanitized reason.
func (h *HealthStore) KeyCoolingReason(planID, ref string, now time.Time) (bool, time.Time, string) {
	if h == nil {
		return false, time.Time{}, ""
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	st := h.plans[planID]
	if st == nil {
		return false, time.Time{}, ""
	}
	if until := st.keyCool[ref]; now.Before(until) {
		return true, until, st.keyReason[ref]
	}
	return false, time.Time{}, ""
}
func (h *HealthStore) EnterKeyModelCooldown(planID, ref, model, reason string, dur time.Duration, now time.Time) {
	if h == nil || ref == "" || model == "" || dur <= 0 {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	st := h.ensureLocked(planID)
	key := ref + "\x00" + model
	if until := now.Add(dur); until.After(st.keyModelCool[key]) {
		st.keyModelCool[key] = until
	}
	st.keyModelReason[key] = SanitizeReason(reason)
	st.lastError = st.keyModelReason[key]
}

func (h *HealthStore) IsKeyModelCooling(planID, ref, model string, now time.Time) bool {
	cooling, _, _ := h.KeyModelCoolingReason(planID, ref, model, now)
	return cooling
}

// KeyModelCoolingReason returns whether (ref, model) is cooling at now along
// with its expiry and sanitized reason.
func (h *HealthStore) KeyModelCoolingReason(planID, ref, model string, now time.Time) (bool, time.Time, string) {
	if h == nil {
		return false, time.Time{}, ""
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	st := h.plans[planID]
	if st == nil {
		return false, time.Time{}, ""
	}
	key := ref + "\x00" + model
	if until := st.keyModelCool[key]; now.Before(until) {
		return true, until, st.keyModelReason[key]
	}
	return false, time.Time{}, ""
}

func (h *HealthStore) IsKeyDisabled(planID, ref string) bool {
	if h == nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	st := h.plans[planID]
	return st != nil && st.keyDisabled[ref]
}

func (h *HealthStore) SetKeyDisabled(planID, ref string, disabled bool) {
	if h == nil || planID == "" || ref == "" {
		return
	}
	h.mu.Lock()
	st := h.ensureLocked(planID)
	st.keyDisabled[ref] = disabled
	cb := h.OnChange
	h.mu.Unlock()
	if cb != nil {
		state := "key_enabled"
		if disabled {
			state = "key_disabled"
		}
		cb(planID, state, "")
	}
}

// BlockExhaustedQuota isolates one configured login until a scoped reset and
// reports whether this is a new block. Neither a quota refresh nor success
// from an already in-flight request can undo explicit exhaustion.
func (h *HealthStore) BlockExhaustedQuota(planID, ref, reason string) bool {
	if h == nil || planID == "" || ref == "" {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	st := h.ensureLocked(planID)
	if _, blocked := st.quotaBlocked[ref]; blocked {
		return false
	}
	if st.quotaBlocked == nil {
		st.quotaBlocked = make(map[string]string)
	}
	st.quotaBlocked[ref] = SanitizeReason(reason)
	return true
}

func (h *HealthStore) IsQuotaBlocked(planID, ref string) bool {
	if h == nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	st := h.plans[planID]
	if st == nil {
		return false
	}
	_, blocked := st.quotaBlocked[ref]
	return blocked
}

func (h *HealthStore) ResetKeyCooldown(planID, ref, model string) {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	st := h.plans[planID]
	if st == nil {
		return
	}
	prefix := ref + "\x00"
	if model != "" {
		delete(st.keyModelCool, prefix+model)
		delete(st.keyModelReason, prefix+model)
		return
	}
	delete(st.keyCool, ref)
	delete(st.keyReason, ref)
	delete(st.quotaBlocked, ref)
	delete(st.keyStep, ref)
	for key := range st.keyModelCool {
		if strings.HasPrefix(key, prefix) {
			delete(st.keyModelCool, key)
		}
	}
	for key := range st.keyModelReason {
		if strings.HasPrefix(key, prefix) {
			delete(st.keyModelReason, key)
		}
	}
}

// EnterPlanCooldown marks an entire plan unavailable until now+dur.
func (h *HealthStore) EnterPlanCooldown(planID, scope, reason string, dur time.Duration, now time.Time) {
	if h == nil || planID == "" || dur <= 0 {
		return
	}
	cleanReason := SanitizeReason(reason)
	h.mu.Lock()
	st := h.ensureLocked(planID)
	until := now.Add(dur)
	if until.After(st.cooldownUntil) {
		st.cooldownUntil = until
		st.cooldownScope = scope
		st.cooldownReason = cleanReason
	} else if st.cooldownReason == "" {
		st.cooldownReason = cleanReason
	}
	st.lastError = cleanReason
	cb := h.OnChange
	h.mu.Unlock()

	if cb != nil {
		cb(planID, "cooling", cleanReason)
	}
}

// EnterModelCooldown marks only a specific (plan, model) pair unavailable.
func (h *HealthStore) EnterModelCooldown(planID, model, reason string, dur time.Duration, now time.Time) {
	if h == nil || planID == "" || model == "" || dur <= 0 {
		return
	}
	cleanReason := SanitizeReason(reason)
	h.mu.Lock()
	st := h.ensureLocked(planID)
	until := now.Add(dur)
	if until.After(st.modelCool[model]) {
		st.modelCool[model] = until
		st.modelReason[model] = cleanReason
	} else if st.modelReason[model] == "" {
		st.modelReason[model] = cleanReason
	}
	st.lastError = cleanReason
	h.mu.Unlock()
}

// EnterVendorRejectionCooldown applies a hard (plan, model) cooldown only if
// no successful attempt or cooldown reset for that pair occurred after the
// rejection epoch was captured. The epoch check and cooldown write share one
// lock, so a concurrent success can never be followed by a stale cooldown.
func (h *HealthStore) EnterVendorRejectionCooldown(planID, model, reason string, dur time.Duration, now time.Time, rejectionEpoch ModelEpoch) bool {
	if h == nil || planID == "" || model == "" || dur <= 0 {
		return false
	}
	cleanReason := SanitizeReason(reason)
	h.mu.Lock()
	defer h.mu.Unlock()
	st := h.ensureLocked(planID)
	current := ModelEpoch{Reset: st.resetEpoch}
	if st.models != nil {
		current.Success = st.models[model].successSeq
	}
	if current != rejectionEpoch {
		return false
	}
	until := now.Add(dur)
	if cur := st.vendorCool[model]; until.After(cur.until) {
		st.vendorCool[model] = vendorRejectionCooldown{until: until, rejectionEpoch: rejectionEpoch}
	}
	st.lastError = cleanReason
	return true
}

// IsPlanCooling reports whether planID is in active cooldown at now.
func (h *HealthStore) IsPlanCooling(planID string, now time.Time) (bool, time.Time, string) {
	cooling, until, scope, _ := h.PlanCoolingReason(planID, now)
	return cooling, until, scope
}

// PlanCoolingReason reports whether planID is in active cooldown at now along
// with its expiry, scope, and sanitized reason.
func (h *HealthStore) PlanCoolingReason(planID string, now time.Time) (bool, time.Time, string, string) {
	if h == nil {
		return false, time.Time{}, "", ""
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	st, ok := h.plans[planID]
	if !ok || st.cooldownUntil.IsZero() {
		return false, time.Time{}, "", ""
	}
	if now.Before(st.cooldownUntil) {
		return true, st.cooldownUntil, st.cooldownScope, st.cooldownReason
	}
	return false, time.Time{}, "", ""
}

// IsModelCooling reports whether (planID, model) is in active model-level cooldown.
func (h *HealthStore) IsModelCooling(planID, model string, now time.Time) bool {
	cooling, _, _ := h.ModelCoolingReason(planID, model, now)
	return cooling
}

// ModelCoolingReason reports whether (planID, model) is in active model-level
// cooldown along with its expiry and sanitized reason.
func (h *HealthStore) ModelCoolingReason(planID, model string, now time.Time) (bool, time.Time, string) {
	if h == nil {
		return false, time.Time{}, ""
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	st, ok := h.plans[planID]
	if !ok {
		return false, time.Time{}, ""
	}
	var until time.Time
	var reason string
	if u, ok := st.modelCool[model]; ok && now.Before(u) {
		until, reason = u, st.modelReason[model]
	}
	if entry, ok := st.vendorCool[model]; ok && now.Before(entry.until) && entry.until.After(until) {
		until, reason = entry.until, "upstream rejected request (400)"
	}
	if !until.IsZero() {
		return true, until, reason
	}
	return false, time.Time{}, ""
}

// ResetCooldown clears plan-level and model-level cooldowns for planID immediately.
func (h *HealthStore) ResetCooldown(planID string) {
	if h == nil || planID == "" {
		return
	}
	h.mu.Lock()
	st, ok := h.plans[planID]
	if ok {
		st.cooldownUntil = time.Time{}
		st.cooldownScope = ""
		st.cooldownReason = ""
		st.cooldownStep = 0
		st.errorEWMA = 0
		st.latencyEWMA = 0
		st.resetEpoch++
		st.models = nil
		st.modelCool = map[string]time.Time{}
		st.modelReason = map[string]string{}
		st.vendorCool = map[string]vendorRejectionCooldown{}
		st.keyCool = map[string]time.Time{}
		st.keyStep = map[string]int{}
		st.keyReason = map[string]string{}
		st.keyModelCool = map[string]time.Time{}
		st.keyModelReason = map[string]string{}
		clear(st.quotaBlocked)
	}
	cb := h.OnChange
	h.mu.Unlock()

	if cb != nil {
		cb(planID, "healthy", "manual reset")
	}
}

// AcquireInFlight increments and returns the active concurrency count for planID.
func (h *HealthStore) AcquireInFlight(planID string) int {
	if h == nil {
		return 0
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	st := h.ensureLocked(planID)
	st.inFlight++
	return st.inFlight
}

// ReleaseInFlight decrements the active concurrency count for planID.
func (h *HealthStore) ReleaseInFlight(planID string) {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if st, ok := h.plans[planID]; ok && st.inFlight > 0 {
		st.inFlight--
	}
}

// InFlight returns the current concurrency count for planID.
func (h *HealthStore) InFlight(planID string) int {
	if h == nil {
		return 0
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if st, ok := h.plans[planID]; ok {
		return st.inFlight
	}
	return 0
}

// RecordOutcome updates EWMA error rate and latency for planID.
func (h *HealthStore) RecordOutcome(planID string, failed bool, latencyMs int64) {
	h.RecordAttempt(planID, "", AttemptMetrics{Failed: failed, LatencyMs: latencyMs}, time.Now())
}

type AttemptMetrics struct {
	Failed, VendorRejected                 bool
	authUntil                              time.Time
	LatencyMs, TTFTMs, GenMs, OutputTokens int64
	// Protocol, ReasoningTokens and ReasoningStreamed feed the shared
	// ledger.GenSpeedTokens numerator so live routing and usage stats agree.
	Protocol          string
	ReasoningTokens   int64
	ReasoningStreamed bool
}

// RecordAttempt updates aggregate plan health and model telemetry atomically.
func (h *HealthStore) RecordAttempt(planID, model string, a AttemptMetrics, now time.Time) {
	_ = h.RecordAttemptWithEpoch(planID, model, a, now)
}

// RecordAttemptWithEpoch updates aggregate plan health and model telemetry
// atomically and returns the (plan, model) success/reset epoch observed with
// the attempt. A successful attempt clears the soft demotion and any
// vendor-rejection cooldown whose rejection epoch precedes this success, and
// advances the model's success epoch, all inside the same critical section.
// Non-vendor hard model cooldowns are left untouched. Vendor rejections
// return the current epoch so a delayed cooldown commit can detect a newer
// success or reset.
func (h *HealthStore) RecordAttemptWithEpoch(planID, model string, a AttemptMetrics, now time.Time) ModelEpoch {
	if h == nil || planID == "" {
		return ModelEpoch{}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	st := h.ensureLocked(planID)
	errSample := 0.0
	if a.Failed {
		errSample = 1.0
	} else {
		st.cooldownStep = 0
	}
	var epoch ModelEpoch
	if model != "" {
		if st.models == nil {
			st.models = make(map[string]modelState)
		}
		m := st.models[model]
		m.errors.observe(now, errSample, errorHalfLife, true)
		if !a.Failed {
			m.demotedUntil = time.Time{}
			m.successSeq++
			current := ModelEpoch{Success: m.successSeq, Reset: st.resetEpoch}
			if entry, ok := st.vendorCool[model]; ok && entry.rejectionEpoch.precedes(current) {
				delete(st.vendorCool, model)
			}
		} else if a.authUntil.After(m.demotedUntil) {
			m.demotedUntil = a.authUntil
		}
		// A single vendor rejection should move traffic away immediately,
		// while leaving the plan/model available as a last resort.
		if a.VendorRejected && now.Add(time.Minute).After(m.demotedUntil) {
			m.demotedUntil = now.Add(time.Minute)
		}
		if !a.Failed && a.TTFTMs > 0 {
			m.ttft.observe(now, float64(a.TTFTMs), speedHalfLife, false)
		}
		if !a.Failed {
			genTokens := ledger.GenSpeedTokens(a.Protocol, a.OutputTokens, a.ReasoningTokens, a.ReasoningStreamed)
			if ledger.SpeedEligible(genTokens, a.GenMs) {
				m.speed.observe(now, float64(genTokens)*1000/float64(a.GenMs), speedHalfLife, false)
			}
		}
		st.models[model] = m
		epoch.Success = m.successSeq
	}
	epoch.Reset = st.resetEpoch
	st.errorEWMA = healthAlpha*errSample + (1-healthAlpha)*st.errorEWMA
	if latencyMs := a.LatencyMs; latencyMs > 0 {
		if st.latencyEWMA == 0 {
			st.latencyEWMA = float64(latencyMs)
		} else {
			st.latencyEWMA = healthAlpha*float64(latencyMs) + (1-healthAlpha)*st.latencyEWMA
		}
	}
	return epoch
}

// Snapshot returns a redacted health view for planID at now.
func (h *HealthStore) Snapshot(planID string, now time.Time) PlanHealthSnapshot {
	return h.SnapshotWithCredential(planID, "", false, now)
}

// SnapshotWithCredential includes the login's state and its impact on plan health.
func (h *HealthStore) SnapshotWithCredential(planID, ref string, present bool, now time.Time) PlanHealthSnapshot {
	snap := PlanHealthSnapshot{Healthy: true}
	if ref != "" {
		snap.KeyState = &KeyHealthSnapshot{Ref: ref, Healthy: true}
	}
	if h == nil {
		return snap
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	st := h.plans[planID]
	if st == nil {
		return snap
	}
	snap.InFlight = st.inFlight
	snap.ErrorEWMA = st.errorEWMA
	snap.LatencyEWMAMs = st.latencyEWMA
	snap.LastError = SanitizeReason(st.lastError)
	if now.Before(st.cooldownUntil) {
		t := st.cooldownUntil
		snap.Healthy = false
		snap.CooldownUntil = &t
		snap.CooldownScope = st.cooldownScope
	}
	if ks := snap.KeyState; ks != nil {
		ks.Disabled = st.keyDisabled[ref]
		if until := st.keyCool[ref]; now.Before(until) {
			ks.CooldownUntil = &until
			ks.LastError = SanitizeReason(st.keyReason[ref])
		}
		ks.Healthy = !ks.Disabled && ks.CooldownUntil == nil
		if reason, blocked := st.quotaBlocked[ref]; blocked {
			ks.Healthy = false
			ks.LastError = SanitizeReason(reason)
			if present {
				snap.LastError = ks.LastError
			}
		}
		prefix := ref + "\x00"
		for key, until := range st.keyModelCool {
			if strings.HasPrefix(key, prefix) && now.Before(until) {
				ks.CoolingModels = append(ks.CoolingModels, ModelCooldownSnapshot{Model: strings.TrimPrefix(key, prefix), Until: until, Reason: SanitizeReason(st.keyModelReason[key])})
			}
		}
		sort.Slice(ks.CoolingModels, func(i, j int) bool { return ks.CoolingModels[i].Model < ks.CoolingModels[j].Model })
		if present && !ks.Healthy {
			snap.Healthy = false
			if snap.CooldownUntil == nil {
				snap.CooldownScope = "key"
				snap.CooldownUntil = ks.CooldownUntil
			}
		}
	}
	return snap
}
