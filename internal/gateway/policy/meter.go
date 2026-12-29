package policy

import (
	"context"
	"fmt"
	"math"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/shared"
)

// Warning records a warn-action limit breach that allowed the request.
type Warning struct {
	PolicyID string
	Metric   string
	Used     float64
	Limit    float64
	Header   string
	Value    string
}

// Settlement identifies one abstract bucket that must receive post-settle usage.
type Settlement struct {
	policyID    string
	bucketKey   string
	metric      string
	fingerprint string
	window      time.Duration
	windowMode  string
	pricing     *config.PolicyPricing
}

// Admission is the request-scoped outcome of pre-check. It carries warnings
// and abstract settlement references later consumed by post-settle.
type Admission struct {
	Allowed    bool
	Status     int
	PolicyID   string
	Metric     string
	Message    string
	RetryAfter time.Duration
	Warnings   []Warning

	settlements []Settlement
	settled     atomic.Bool
}

type bucketStateKey struct {
	policyID  string
	bucketKey string
}

type usageEntry struct {
	at       time.Time
	requests float64
	tokens   float64
	cost     float64
}

type bucketState struct {
	fingerprint string
	entries     []usageEntry
}

// Engine owns atomic bucket metering for declarative policies, optionally
// backed by a persistent Store so counters survive daemon restarts. All state
// is keyed only by abstract (policy_id, bucket_key) dimensions.
type Engine struct {
	mu      sync.Mutex
	buckets map[bucketStateKey]*bucketState
	loaded  map[string]string // policyID -> hydrated fingerprint
	store   Store

	now   func() time.Time
	sleep func(context.Context, time.Duration) error
}

// NewEngine constructs an in-memory Engine using the wall clock.
func NewEngine() *Engine {
	return newEngineWithStore(nil, time.Now, sleepContext)
}

// NewEngineWithStore constructs an Engine backed by store for restart durability.
func NewEngineWithStore(store Store) *Engine {
	return newEngineWithStore(store, time.Now, sleepContext)
}

func newEngine(now func() time.Time, sleep func(context.Context, time.Duration) error) *Engine {
	return newEngineWithStore(nil, now, sleep)
}

func newEngineWithStore(store Store, now func() time.Time, sleep func(context.Context, time.Duration) error) *Engine {
	return &Engine{
		buckets: map[bucketStateKey]*bucketState{},
		loaded:  map[string]string{},
		store:   store,
		now:     now,
		sleep:   sleep,
	}
}

func sleepContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	if ctx == nil {
		<-t.C
		return nil
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

type admissionKey struct{}

// WithAdmission attaches a pre-check admission to ctx for post-settle.
func WithAdmission(ctx context.Context, adm *Admission) context.Context {
	if adm == nil {
		return ctx
	}
	return context.WithValue(ctx, admissionKey{}, adm)
}

// AdmissionFromContext returns the admission attached by WithAdmission.
func AdmissionFromContext(ctx context.Context) *Admission {
	if ctx == nil {
		return nil
	}
	adm, _ := ctx.Value(admissionKey{}).(*Admission)
	return adm
}

// PreCheck evaluates all enabled policies against attrs, applies reject/warn
// decisions, reserves request counts, and returns settlement references for
// token/cost metrics. Throttle actions wait and re-evaluate while within each
// policy's max_wait budget.
func (e *Engine) PreCheck(ctx context.Context, set *config.PolicySet, attrs AttrLookup) *Admission {
	if e == nil || set == nil || len(set.Enabled()) == 0 {
		return &Admission{Allowed: true}
	}
	for {
		if ctx != nil && ctx.Err() != nil {
			return &Admission{Allowed: false, Status: 499, Message: "request canceled"}
		}
		adm, wait := e.tryPreCheck(set, attrs)
		if wait <= 0 {
			return adm
		}
		if err := e.sleep(ctx, wait); err != nil {
			return &Admission{Allowed: false, Status: 499, Message: "request canceled while throttled"}
		}
	}
}

func (e *Engine) tryPreCheck(set *config.PolicySet, attrs AttrLookup) (*Admission, time.Duration) {
	now := e.now().UTC()
	var toPersist []UsageRecord

	e.mu.Lock()
	type pendingBucket struct {
		policy *config.Policy
		key    string
		fp     string
	}
	var pending []pendingBucket
	var warnings []Warning
	var settlements []Settlement
	var maxWait time.Duration

	for _, p := range set.Enabled() {
		if !Matches(p, attrs) {
			continue
		}
		key := BucketKey(p.GroupBy, attrs)
		fp := p.WindowFingerprint()
		used := e.bucketUsedLocked(p.ID, key, fp, p, now)
		effective, active := e.effectiveLimitLocked(p, key, fp, used, now)
		if exceedsLimit(p.Limit.Metric, used, effective) {
			switch p.Limit.Action {
			case config.PolicyActionReject:
				w := e.throttleWaitLocked(p, key, fp, now)
				e.mu.Unlock()
				return rejectAdmission(p, used, effective, active, w), 0
			case config.PolicyActionThrottle:
				w := e.throttleWaitLocked(p, key, fp, now)
				if w <= 0 {
					w = time.Millisecond
				}
				if w > p.ThrottleMaxWait() {
					e.mu.Unlock()
					return rejectAdmission(p, used, effective, active, w), 0
				}
				if w > maxWait {
					maxWait = w
				}
				continue
			case config.PolicyActionWarn:
				warnings = append(warnings, Warning{
					PolicyID: p.ID,
					Metric:   p.Limit.Metric,
					Used:     used,
					Limit:    effective,
					Header:   p.EffectiveWarnHeader(),
					Value: fmt.Sprintf("policy=%q; metric=%s; used=%.6g; limit=%.6g; action=warn",
						p.ID, p.Limit.Metric, used, effective),
				})
			}
		}
		pending = append(pending, pendingBucket{policy: p, key: key, fp: fp})
		if p.Limit.Metric != config.PolicyMetricRequests {
			settlements = append(settlements, Settlement{
				policyID:    p.ID,
				bucketKey:   key,
				metric:      p.Limit.Metric,
				fingerprint: fp,
				window:      p.WindowDuration(),
				windowMode:  p.EffectiveWindowMode(),
				pricing:     p.Pricing,
			})
		}
	}
	if maxWait > 0 {
		e.mu.Unlock()
		return nil, maxWait
	}
	for _, pd := range pending {
		if pd.policy.Limit.Metric != config.PolicyMetricRequests {
			continue
		}
		st := e.stateForWriteLocked(pd.policy.ID, pd.key, pd.fp, pd.policy.WindowDuration(), pd.policy.EffectiveWindowMode(), now)
		st.entries = append(st.entries, usageEntry{at: now, requests: 1})
		if e.store != nil {
			toPersist = append(toPersist, UsageRecord{
				At:          now,
				PolicyID:    pd.policy.ID,
				BucketKey:   pd.key,
				Fingerprint: pd.fp,
				Requests:    1,
			})
		}
	}
	e.mu.Unlock()

	for _, rec := range toPersist {
		_ = e.store.RecordPolicyUsage(rec)
	}
	return &Admission{Allowed: true, Warnings: warnings, settlements: settlements}, 0
}

func rejectAdmission(p *config.Policy, used, effective float64, active int, retryAfter time.Duration) *Admission {
	msg := fmt.Sprintf("policy %q exceeded %s limit (%.6g/%.6g, %d active buckets)",
		p.ID, p.Limit.Metric, used, effective, active)
	return &Admission{
		Allowed:    false,
		Status:     p.EffectiveStatus(),
		PolicyID:   p.ID,
		Metric:     p.Limit.Metric,
		Message:    msg,
		RetryAfter: retryAfter,
	}
}

// Settle applies real token and computed cost_usd usage for the buckets
// recorded at pre-check. Duplicate settle calls for one admission are no-ops.
func (e *Engine) Settle(ctx context.Context, usage shared.TokenUsage) {
	e.SettleWithPricing(ctx, usage, nil)
}

// SettleWithPricing applies real token and computed cost_usd usage using the
// policy's explicit pricing override when set, otherwise falling back to
// modelPricing and finally built-in tier reference pricing.
func (e *Engine) SettleWithPricing(ctx context.Context, usage shared.TokenUsage, modelPricing *config.TokenPricing) {
	adm := AdmissionFromContext(ctx)
	if e == nil || adm == nil || len(adm.settlements) == 0 {
		return
	}
	if !adm.settled.CompareAndSwap(false, true) {
		return
	}
	now := e.now().UTC()
	tokens := usage.Total()
	var toPersist []UsageRecord

	e.mu.Lock()
	for _, ref := range adm.settlements {
		var tokenDelta int64
		var costDelta float64
		switch ref.metric {
		case config.PolicyMetricTokens:
			tokenDelta = tokens
		case config.PolicyMetricCostUSD:
			switch {
			case ref.pricing != nil:
				costDelta = ref.pricing.Cost(usage)
			case modelPricing != nil && modelPricing.HasPositiveRate():
				costDelta = modelPricing.Cost(usage)
			default:
				costDelta = config.DefaultTierPricing(config.TierStrong).Cost(usage)
			}
		default:
			continue
		}
		if tokenDelta == 0 && costDelta == 0 {
			continue
		}
		st := e.stateForWriteLocked(ref.policyID, ref.bucketKey, ref.fingerprint, ref.window, ref.windowMode, now)
		st.entries = append(st.entries, usageEntry{at: now, tokens: float64(tokenDelta), cost: costDelta})
		if e.store != nil {
			toPersist = append(toPersist, UsageRecord{
				At:          now,
				PolicyID:    ref.policyID,
				BucketKey:   ref.bucketKey,
				Fingerprint: ref.fingerprint,
				Tokens:      float64(tokenDelta),
				CostUSD:     costDelta,
			})
		}
	}
	e.mu.Unlock()

	for _, rec := range toPersist {
		_ = e.store.RecordPolicyUsage(rec)
	}
}

// Sync reconciles meter state with a new policy snapshot. Counts for unchanged
// (policy_id, window) pairs are preserved; removed policies or changed window
// definitions are dropped. When backed by a persistent Store, active windows
// for newly synced policies are hydrated from disk.
func (e *Engine) Sync(set *config.PolicySet) {
	if e == nil {
		return
	}
	now := e.now().UTC()
	e.mu.Lock()
	defer e.mu.Unlock()
	keep := map[string]string{}
	if set != nil {
		for _, p := range set.All() {
			keep[p.ID] = p.WindowFingerprint()
		}
	}
	for key, st := range e.buckets {
		fp, ok := keep[key.policyID]
		if !ok || st.fingerprint != fp {
			delete(e.buckets, key)
		}
	}
	for id, fp := range e.loaded {
		if wantFP, ok := keep[id]; !ok || wantFP != fp {
			delete(e.loaded, id)
		}
	}
	if e.store == nil {
		return
	}
	_ = e.store.ReconcilePolicyUsage(keep)
	if set == nil {
		return
	}
	for _, p := range set.All() {
		fp := keep[p.ID]
		if e.loaded[p.ID] == fp {
			continue
		}
		window := p.WindowDuration()
		mode := p.EffectiveWindowMode()
		since := now.Add(-window)
		if mode == config.PolicyWindowFixed && window > 0 {
			since = now.Truncate(window)
		}
		records, err := e.store.LoadPolicyUsage(p.ID, fp, since)
		if err != nil {
			continue
		}
		for _, rec := range records {
			st := e.stateForWriteLocked(p.ID, rec.BucketKey, fp, window, mode, now)
			st.entries = append(st.entries, usageEntry{
				at:       rec.At,
				requests: rec.Requests,
				tokens:   rec.Tokens,
				cost:     rec.CostUSD,
			})
		}
		e.loaded[p.ID] = fp
	}
}

// UsageSnapshot reports current abstract bucket usage and effective limits.
type UsageSnapshot struct {
	PolicyID       string
	BucketKey      string
	Metric         string
	Action         string
	Window         time.Duration
	WindowSpec     string
	WindowMode     string
	Used           float64
	Limit          float64
	EffectiveLimit float64
	Remaining      float64
	ActiveBuckets  int
	Status         string
}

// Usage returns the live abstract (policy_id, bucket_key) usage view.
func (e *Engine) Usage(set *config.PolicySet, now time.Time) []UsageSnapshot {
	if e == nil || set == nil {
		return nil
	}
	now = now.UTC()
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []UsageSnapshot
	for _, p := range set.All() {
		fp := p.WindowFingerprint()
		var keys []string
		for key, st := range e.buckets {
			if key.policyID != p.ID || st.fingerprint != fp {
				continue
			}
			keys = append(keys, key.bucketKey)
		}
		sort.Strings(keys)
		for _, key := range keys {
			used := e.bucketUsedLocked(p.ID, key, fp, p, now)
			if used <= 0 {
				continue
			}
			effective, active := e.effectiveLimitLocked(p, key, fp, used, now)
			remaining := effective - used
			if remaining < 0 {
				remaining = 0
			}
			status := "ok"
			if exceedsLimit(p.Limit.Metric, used, effective) {
				if p.Limit.Action == config.PolicyActionWarn {
					status = "warning"
				} else {
					status = "limited"
				}
			}
			out = append(out, UsageSnapshot{
				PolicyID:       p.ID,
				BucketKey:      key,
				Metric:         p.Limit.Metric,
				Action:         p.Limit.Action,
				Window:         p.WindowDuration(),
				WindowSpec:     p.Limit.Window,
				WindowMode:     p.EffectiveWindowMode(),
				Used:           used,
				Limit:          p.Limit.Amount,
				EffectiveLimit: effective,
				Remaining:      remaining,
				ActiveBuckets:  active,
				Status:         status,
			})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].PolicyID != out[j].PolicyID {
			return out[i].PolicyID < out[j].PolicyID
		}
		return out[i].BucketKey < out[j].BucketKey
	})
	return out
}

func (e *Engine) stateForWriteLocked(policyID, bucketKey, fingerprint string, window time.Duration, mode string, now time.Time) *bucketState {
	key := bucketStateKey{policyID: policyID, bucketKey: bucketKey}
	st := e.buckets[key]
	if st == nil {
		st = &bucketState{fingerprint: fingerprint}
		e.buckets[key] = st
	} else if st.fingerprint != fingerprint {
		st.fingerprint = fingerprint
		st.entries = nil
	}
	st.entries = pruneEntries(st.entries, now, window, mode)
	return st
}

func pruneEntries(entries []usageEntry, now time.Time, window time.Duration, mode string) []usageEntry {
	if len(entries) == 0 || window <= 0 {
		return entries
	}
	if mode == config.PolicyWindowFixed {
		start := now.Truncate(window)
		keep := entries[:0]
		for _, entry := range entries {
			if !entry.at.Before(start) && entry.at.Before(start.Add(window)) {
				keep = append(keep, entry)
			}
		}
		return keep
	}
	cutoff := now.Add(-window)
	keep := entries[:0]
	for _, entry := range entries {
		if entry.at.After(cutoff) {
			keep = append(keep, entry)
		}
	}
	return keep
}

func (e *Engine) bucketUsedLocked(policyID, bucketKey, fingerprint string, p *config.Policy, now time.Time) float64 {
	st := e.buckets[bucketStateKey{policyID: policyID, bucketKey: bucketKey}]
	if st == nil || st.fingerprint != fingerprint {
		return 0
	}
	return stateUsage(st, now, p.WindowDuration(), p.EffectiveWindowMode(), p.Limit.Metric)
}

func stateUsage(st *bucketState, now time.Time, window time.Duration, mode, metric string) float64 {
	if st == nil || window <= 0 {
		return 0
	}
	var total float64
	if mode == config.PolicyWindowFixed {
		start := now.Truncate(window)
		end := start.Add(window)
		for _, entry := range st.entries {
			if entry.at.Before(start) || !entry.at.Before(end) {
				continue
			}
			total += metricAmount(entry, metric)
		}
		return total
	}
	cutoff := now.Add(-window)
	for _, entry := range st.entries {
		if entry.at.After(cutoff) {
			total += metricAmount(entry, metric)
		}
	}
	return total
}

func metricAmount(entry usageEntry, metric string) float64 {
	switch metric {
	case config.PolicyMetricRequests:
		return entry.requests
	case config.PolicyMetricTokens:
		return entry.tokens
	case config.PolicyMetricCostUSD:
		return entry.cost
	}
	return 0
}

func (e *Engine) effectiveLimitLocked(p *config.Policy, currentKey, fingerprint string, currentUsed float64, now time.Time) (float64, int) {
	amount := p.Limit.Amount
	active := 1
	total := currentUsed
	for key, st := range e.buckets {
		if key.policyID != p.ID || key.bucketKey == currentKey || st.fingerprint != fingerprint {
			continue
		}
		used := stateUsage(st, now, p.WindowDuration(), p.EffectiveWindowMode(), p.Limit.Metric)
		if used > 0 {
			active++
			total += used
		}
	}
	switch p.EffectiveDynamicMode() {
	case config.PolicyDynamicFairShare:
		return amount / float64(active), active
	case config.PolicyDynamicElastic:
		fair := amount / float64(active)
		spare := amount - total
		if spare < 0 {
			spare = 0
		}
		effective := fair + spare
		if effective > amount {
			effective = amount
		}
		return effective, active
	default:
		return amount, active
	}
}

func exceedsLimit(metric string, used, effective float64) bool {
	if metric == config.PolicyMetricRequests {
		return used+1 > effective+1e-9
	}
	return used+1e-12 >= effective
}

// throttleWaitLocked computes how long until the bucket would be admitted
// under the current window. Fixed windows wait for the next boundary; sliding
// windows simulate expirations across active buckets of the same policy.
func (e *Engine) throttleWaitLocked(p *config.Policy, currentKey, fingerprint string, now time.Time) time.Duration {
	window := p.WindowDuration()
	if window <= 0 {
		return 0
	}
	if p.EffectiveWindowMode() == config.PolicyWindowFixed {
		start := now.Truncate(window)
		wait := start.Add(window).Sub(now)
		if wait <= 0 {
			wait = window
		}
		return wait
	}
	type expiry struct {
		at     time.Time
		key    string
		amount float64
	}
	usage := map[string]float64{}
	var expiries []expiry
	for key, st := range e.buckets {
		if key.policyID != p.ID || st.fingerprint != fingerprint {
			continue
		}
		used := stateUsage(st, now, window, config.PolicyWindowSliding, p.Limit.Metric)
		if used > 0 {
			usage[key.bucketKey] = used
		}
		for _, entry := range st.entries {
			expiresAt := entry.at.Add(window)
			if !expiresAt.After(now) {
				continue
			}
			amount := metricAmount(entry, p.Limit.Metric)
			if amount <= 0 {
				continue
			}
			expiries = append(expiries, expiry{at: expiresAt, key: key.bucketKey, amount: amount})
		}
	}
	sort.Slice(expiries, func(i, j int) bool { return expiries[i].at.Before(expiries[j].at) })
	canAdmit := func() bool {
		active := 1
		total := usage[currentKey]
		for key, used := range usage {
			if key == currentKey || used <= 0 {
				continue
			}
			active++
			total += used
		}
		effective := limitFromStats(p, active, total)
		return !exceedsLimit(p.Limit.Metric, usage[currentKey], effective)
	}
	for i := 0; i < len(expiries); {
		at := expiries[i].at
		for i < len(expiries) && expiries[i].at.Equal(at) {
			ev := expiries[i]
			usage[ev.key] -= ev.amount
			if usage[ev.key] <= 1e-12 {
				delete(usage, ev.key)
			}
			i++
		}
		if canAdmit() {
			return at.Sub(now)
		}
	}
	return window
}

func limitFromStats(p *config.Policy, active int, total float64) float64 {
	amount := p.Limit.Amount
	if active < 1 {
		active = 1
	}
	switch p.EffectiveDynamicMode() {
	case config.PolicyDynamicFairShare:
		return amount / float64(active)
	case config.PolicyDynamicElastic:
		fair := amount / float64(active)
		spare := amount - total
		if spare < 0 {
			spare = 0
		}
		effective := fair + spare
		if effective > amount {
			effective = amount
		}
		return effective
	default:
		return amount
	}
}

// EffectiveLimit is exported for tests and status derivation helpers.
func EffectiveLimit(p *config.Policy, active int, total float64) float64 {
	if active < 1 {
		active = 1
	}
	if math.IsNaN(total) {
		total = 0
	}
	return limitFromStats(p, active, total)
}
