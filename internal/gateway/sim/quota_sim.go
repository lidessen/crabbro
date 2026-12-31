package sim

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/gateway/ledger"
	"github.com/lidessen/crabbro/internal/gateway/quota"
	"github.com/lidessen/crabbro/internal/shared"
	"github.com/lidessen/crabbro/pkg/api"
)

type simWindow struct {
	planID        string
	name          string
	source        string // "scenario" | "config"
	duration      time.Duration
	resetSchedule string
	maxTokens     int64
	maxRequests   int64
	maxUSD        float64
	usedTokens    int64
	usedRequests  int64
	usedUSD       float64
	windowStart   time.Time
	resetAt       time.Time
	expiring      bool
}

func (w *simWindow) usagePct() float64 {
	pct := 0.0
	if w.maxTokens > 0 {
		pct = max(pct, float64(w.usedTokens)*100.0/float64(w.maxTokens))
	}
	if w.maxRequests > 0 {
		pct = max(pct, float64(w.usedRequests)*100.0/float64(w.maxRequests))
	}
	if w.maxUSD > 0 {
		pct = max(pct, w.usedUSD*100.0/w.maxUSD)
	}
	if pct > 100 {
		return 100
	}
	if pct < 0 {
		return 0
	}
	return pct
}

func (w *simWindow) outcome(completed bool) ExpiringWindowOutcome {
	usedRatio := w.usagePct() / 100.0
	used, limit, unit := float64(w.usedTokens), float64(w.maxTokens), "tokens"
	if w.maxUSD > 0 && (w.maxTokens <= 0 || w.usedUSD/w.maxUSD >= usedRatio-1e-9) {
		used, limit, unit = round2(w.usedUSD), round2(w.maxUSD), "usd"
	} else if w.maxRequests > 0 && w.maxTokens <= 0 {
		used, limit, unit = float64(w.usedRequests), float64(w.maxRequests), "requests"
	}
	wastePct := (1.0 - usedRatio) * 100.0
	if wastePct < 0 {
		wastePct = 0
	}
	return ExpiringWindowOutcome{
		Plan:      w.planID,
		Window:    w.name,
		Source:    w.source,
		ResetAt:   w.resetAt.UTC(),
		Completed: completed,
		UsedRatio: round2(usedRatio),
		WastePct:  round2(wastePct),
		Used:      used,
		Limit:     limit,
		Unit:      unit,
	}
}

type cachedSimQuota struct {
	now time.Time
	ver uint64
	rq  *quota.RemoteQuota
}

// simQuotaTracker implements router.Router.Quotas for virtual remote quota
// windows and tracks expiring-window waste across both scenario windows and
// config-declared scheduled windows.
type simQuotaTracker struct {
	mu             sync.Mutex
	now            time.Time
	remote         map[string][]*simWindow // planID -> scenario remote windows
	configTrack    map[string][]*simWindow // planID -> expiring config windows (for waste accounting only; router reads ledger)
	credByPlan     map[string]string
	seeds          map[string]*quota.RemoteQuota
	outcomes       []ExpiringWindowOutcome
	plans          map[string]*config.Plan
	planVer        map[string]uint64
	cache          map[string]cachedSimQuota
	earliestReset  time.Time
	hasResetWindow bool
}

func newSimQuotaTracker(snap *config.Snapshot, start time.Time, sc *Scenario) *simQuotaTracker {
	t := &simQuotaTracker{
		now:         start.UTC(),
		remote:      make(map[string][]*simWindow),
		configTrack: make(map[string][]*simWindow),
		credByPlan:  make(map[string]string),
		seeds:       make(map[string]*quota.RemoteQuota),
		plans:       make(map[string]*config.Plan),
		planVer:     make(map[string]uint64),
		cache:       make(map[string]cachedSimQuota),
	}
	if snap != nil {
		for id, p := range snap.Plans {
			if p == nil {
				continue
			}
			t.plans[id] = p
			if ref := p.CredentialRef(); ref != "" {
				t.credByPlan[id] = ref
			}
			for _, ws := range p.Limits.Windows {
				dur := ws.DurationVal()
				if dur <= 0 || (ws.MaxTokens <= 0 && ws.MaxRequests <= 0 && ws.MaxUSD <= 0) {
					continue
				}
				sched := strings.ToLower(strings.TrimSpace(ws.ResetSchedule))
				if sched == "" || sched == "rolling" {
					continue
				}
				winStart, resetAt := simWindowBounds(sched, dur, start.UTC())
				name := ws.Name
				if name == "" {
					name = ws.Duration
				}
				t.configTrack[id] = append(t.configTrack[id], &simWindow{
					planID:        id,
					name:          name,
					source:        "config",
					duration:      dur,
					resetSchedule: sched,
					maxTokens:     ws.MaxTokens,
					maxRequests:   ws.MaxRequests,
					maxUSD:        ws.MaxUSD,
					windowStart:   winStart,
					resetAt:       resetAt,
					expiring:      p.Billing == nil || (!p.Billing.IsRollover() && !p.Billing.IsMetered()),
				})
			}
		}
	}
	if sc != nil {
		for planID, wsList := range sc.InitialWindows {
			for _, iw := range wsList {
				src := iw.Source
				if src == "" {
					src = "scenario"
				}
				dur := iw.Duration
				if dur <= 0 && iw.ResetSchedule != "none" {
					dur = 5 * time.Hour
				}
				resetAt := iw.ResetAt.UTC()
				winStart := start.UTC()
				if iw.ResetSchedule == "none" {
					resetAt = time.Time{}
				} else if resetAt.IsZero() {
					winStart, resetAt = simWindowBounds(iw.ResetSchedule, dur, start.UTC())
					if resetAt.IsZero() {
						winStart = start.UTC()
						resetAt = start.UTC().Add(dur)
					}
				} else if dur > 0 {
					winStart = stepBackWindow(resetAt, iw.ResetSchedule, dur)
				}
				t.remote[planID] = append(t.remote[planID], &simWindow{
					planID:        planID,
					name:          iw.Name,
					source:        src,
					duration:      dur,
					resetSchedule: iw.ResetSchedule,
					maxTokens:     iw.MaxTokens,
					maxRequests:   iw.MaxRequests,
					maxUSD:        iw.MaxUSD,
					usedTokens:    iw.UsedTokens,
					usedUSD:       iw.UsedUSD,
					windowStart:   winStart,
					resetAt:       resetAt,
					expiring:      iw.Expiring,
				})
			}
		}
		for planID, rq := range sc.InitialRemoteQuotas {
			if rq != nil {
				cp := *rq
				t.seeds[planID] = &cp
			}
		}
	}
	t.recomputeEarliestResetLocked()
	return t
}

func (t *simQuotaTracker) recomputeEarliestResetLocked() {
	var earliest time.Time
	has := false
	for _, group := range []map[string][]*simWindow{t.remote, t.configTrack} {
		for _, list := range group {
			for _, w := range list {
				if w.resetAt.IsZero() {
					continue
				}
				if !has || w.resetAt.Before(earliest) {
					earliest = w.resetAt
					has = true
				}
			}
		}
	}
	t.earliestReset = earliest
	t.hasResetWindow = has
}

func stepBackWindow(resetAt time.Time, sched string, dur time.Duration) time.Time {
	switch strings.ToLower(strings.TrimSpace(sched)) {
	case "monthly":
		return resetAt.AddDate(0, -1, 0)
	case "weekly":
		return resetAt.Add(-7 * 24 * time.Hour)
	case "daily":
		return resetAt.Add(-24 * time.Hour)
	case "hourly":
		return resetAt.Add(-time.Hour)
	default:
		if dur > 0 {
			return resetAt.Add(-dur)
		}
		return resetAt.Add(-5 * time.Hour)
	}
}

func simWindowBounds(sched string, dur time.Duration, now time.Time) (start, resetAt time.Time) {
	now = now.UTC()
	switch strings.ToLower(strings.TrimSpace(sched)) {
	case "hourly":
		start = now.Truncate(time.Hour)
		return start, start.Add(time.Hour)
	case "daily":
		y, m, d := now.Date()
		start = time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
		return start, start.Add(24 * time.Hour)
	case "weekly":
		y, m, d := now.Date()
		today := time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
		offset := (int(now.Weekday()) + 6) % 7
		start = today.AddDate(0, 0, -offset)
		return start, start.Add(7 * 24 * time.Hour)
	case "monthly":
		y, m, _ := now.Date()
		start = time.Date(y, m, 1, 0, 0, 0, 0, time.UTC)
		return start, start.AddDate(0, 1, 0)
	case "fixed":
		if dur <= 0 {
			return now, now.Add(time.Hour)
		}
		unix := now.UnixNano()
		rem := unix % int64(dur)
		start = now.Add(-time.Duration(rem))
		return start, start.Add(dur)
	default:
		return now, now.Add(dur)
	}
}

func (t *simQuotaTracker) nextBounds(w *simWindow) (start, resetAt time.Time) {
	start = w.resetAt
	switch strings.ToLower(strings.TrimSpace(w.resetSchedule)) {
	case "monthly":
		return start, start.AddDate(0, 1, 0)
	case "weekly":
		return start, start.Add(7 * 24 * time.Hour)
	case "daily":
		return start, start.Add(24 * time.Hour)
	case "hourly":
		return start, start.Add(time.Hour)
	default:
		if w.duration > 0 {
			return start, start.Add(w.duration)
		}
		return start, start.Add(5 * time.Hour)
	}
}

// Advance rolls over any windows whose resetAt <= now, recording realized waste
// for expiring windows.
func (t *simQuotaTracker) Advance(now time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	now = now.UTC()
	if now.After(t.now) {
		t.now = now
	}
	if !t.hasResetWindow || now.Before(t.earliestReset) {
		return
	}
	var earliest time.Time
	has := false
	advanceGroup := func(group map[string][]*simWindow) {
		for planID, list := range group {
			rolled := false
			for _, w := range list {
				for !w.resetAt.IsZero() && !now.Before(w.resetAt) {
					if w.expiring {
						t.outcomes = append(t.outcomes, w.outcome(true))
					}
					w.usedTokens = 0
					w.usedRequests = 0
					w.usedUSD = 0
					w.windowStart, w.resetAt = t.nextBounds(w)
					rolled = true
				}
				if !w.resetAt.IsZero() && (!has || w.resetAt.Before(earliest)) {
					earliest = w.resetAt
					has = true
				}
			}
			if rolled {
				t.planVer[planID]++
			}
		}
	}
	advanceGroup(t.remote)
	advanceGroup(t.configTrack)
	t.earliestReset = earliest
	t.hasResetWindow = has
}

// Deduct records consumption from one routed request across both remote and
// config-tracking windows.
func (t *simQuotaTracker) Deduct(planID string, tokens int64, usd float64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	deductGroup := func(group map[string][]*simWindow) {
		for _, w := range group[planID] {
			w.usedTokens += tokens
			w.usedRequests++
			w.usedUSD += usd
		}
	}
	deductGroup(t.remote)
	deductGroup(t.configTrack)
	t.planVer[planID]++
}

// Get satisfies router.Router.Quotas. It returns nil for plans without scenario
// remote quota windows so config-declared windows are evaluated solely from
// the in-memory ledger.Store (zero double counting).
func (t *simQuotaTracker) Get(key string) (*quota.RemoteQuota, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	planID := key
	if p, _, ok := strings.Cut(key, "/"); ok {
		planID = p
	}
	ws := t.remote[planID]
	seed := t.seeds[planID]
	if len(ws) == 0 && seed == nil {
		return nil, false
	}
	now := t.now
	ver := t.planVer[planID]
	if c, ok := t.cache[planID]; ok && c.ver == ver && c.now.Equal(now) {
		return c.rq, true
	}
	syncedAt := now
	rq := &quota.RemoteQuota{
		SyncSource: "sim",
		SyncedAt:   &syncedAt,
	}
	if seed != nil {
		*rq = *seed
		rq.SyncSource = "sim"
		rq.SyncedAt = &syncedAt
		rq.Windows = nil
	}
	var trends []api.WindowTrend
	var scalars []float64
	var resets []time.Time
	if len(ws) > 0 {
		rq.Windows = make([]quota.QuotaWindow, 0, len(ws))
		trends = make([]api.WindowTrend, len(ws))
		scalars = make([]float64, len(ws)*3)
		resets = make([]time.Time, len(ws))
	}
	maxPct := 0.0
	var earliestReset *time.Time
	for i, w := range ws {
		pct := w.usagePct()
		if pct > maxPct {
			maxPct = pct
		}
		remPct := 100.0 - pct
		base := i * 3
		scalars[base] = round2(pct)
		scalars[base+1] = round2(remPct)
		qw := quota.QuotaWindow{
			Name:     w.name,
			UsagePct: &scalars[base],
		}
		if !w.resetAt.IsZero() {
			winDur := w.resetAt.Sub(w.windowStart)
			if winDur <= 0 {
				winDur = w.duration
			}
			elapsedPct := 50.0
			if winDur > 0 {
				elapsedPct = clamp(float64(now.Sub(w.windowStart))*100.0/float64(winDur), 1, 99.9)
			}
			projected := pct
			if elapsedPct > 0 {
				projected = pct * 100.0 / elapsedPct
			}
			status := "on_track"
			switch {
			case pct >= 100:
				status = "exhausted"
			case projected >= 95:
				status = "hot"
			case projected < 60:
				status = "underutilized"
			}
			resets[i] = w.resetAt
			if earliestReset == nil || resets[i].Before(*earliestReset) {
				earliestReset = &resets[i]
			}
			scalars[base+2] = round2(min(999.0, projected))
			trends[i] = api.WindowTrend{
				Status:          status,
				WindowHours:     winDur.Hours(),
				ElapsedPct:      round2(elapsedPct),
				RemainingPct:    &scalars[base+1],
				ProjectedEndPct: &scalars[base+2],
			}
			qw.ResetAt = &resets[i]
			qw.Trend = &trends[i]
		}
		rq.Windows = append(rq.Windows, qw)
	}
	if len(ws) > 0 {
		mp := round2(maxPct)
		rq.UsagePct = &mp
		rq.ResetAt = earliestReset
	}
	t.cache[planID] = cachedSimQuota{now: now, ver: ver, rq: rq}
	return rq, true
}

// Finalize returns all realized expiring-window outcomes plus the overall waste
// percentage. Open windows at simulation end are included only when no reset
// boundary occurred inside the simulation and the window is scenario-tracked
// or expiring within 24h of simEnd.
func (t *simQuotaTracker) Finalize(simEnd time.Time) (wastePct float64, outcomes []ExpiringWindowOutcome) {
	t.Advance(simEnd)
	t.mu.Lock()
	defer t.mu.Unlock()
	outcomes = append([]ExpiringWindowOutcome(nil), t.outcomes...)
	if len(outcomes) == 0 {
		for _, group := range []map[string][]*simWindow{t.remote, t.configTrack} {
			for _, list := range group {
				for _, w := range list {
					if !w.expiring {
						continue
					}
					if w.source == "scenario" || (!w.resetAt.IsZero() && w.resetAt.Sub(simEnd) <= 24*time.Hour) {
						outcomes = append(outcomes, w.outcome(false))
					}
				}
			}
		}
	}
	sort.Slice(outcomes, func(i, j int) bool {
		if outcomes[i].Plan != outcomes[j].Plan {
			return outcomes[i].Plan < outcomes[j].Plan
		}
		if outcomes[i].Window != outcomes[j].Window {
			return outcomes[i].Window < outcomes[j].Window
		}
		return outcomes[i].ResetAt.Before(outcomes[j].ResetAt)
	})
	if len(outcomes) == 0 {
		return 0, nil
	}
	// Weight waste equally across expiring window cycles unless all are zero.
	var sum float64
	for _, o := range outcomes {
		sum += o.WastePct
	}
	return round2(sum / float64(len(outcomes))), outcomes
}

func round2(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return math.Round(v*100) / 100
}

func clamp(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// ComputeWindowUsageRemaining returns the tightest remaining ratio across a
// plan's remote windows (used for floor-breach auditing).
func (t *simQuotaTracker) minRemainingRemote(planID string) (float64, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	ws := t.remote[planID]
	if len(ws) == 0 {
		return 1, false
	}
	minRem := 1.0
	for _, w := range ws {
		rem := clamp(1.0-w.usagePct()/100.0, 0, 1)
		if rem < minRem {
			minRem = rem
		}
	}
	return minRem, true
}

// Unused helper guard for shared.TokenUsage imports when pricing in engine.
var _ = shared.TokenUsage{}

var (
	tokenPassOfRE  = regexp.MustCompile(`(?i)\$\s*([0-9][0-9,]*(?:\.[0-9]+)?)\s+of\s+\$\s*([0-9][0-9,]*(?:\.[0-9]+)?)\s+remaining`)
	tokenPassRemRE = regexp.MustCompile(`(?i)\$\s*([0-9][0-9,]*(?:\.[0-9]+)?)\s+remaining`)
	balanceUSDRE   = regexp.MustCompile(`(?i)^(?:\$|USD\s+)([0-9][0-9,]*(?:\.[0-9]+)?)$`)
)

// DecodeGatewayPlanStatuses decodes either the live daemon envelope
// {"plans": [...]} (api.GatewayPlanListResponse) or a bare
// []api.GatewayPlanStatus array.
func DecodeGatewayPlanStatuses(raw []byte) ([]api.GatewayPlanStatus, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, fmt.Errorf("empty /v1/gateway/plans response")
	}
	if trimmed[0] == '[' {
		var statuses []api.GatewayPlanStatus
		if err := json.Unmarshal(trimmed, &statuses); err != nil {
			return nil, fmt.Errorf("parse plan status array: %w", err)
		}
		return statuses, nil
	}
	if trimmed[0] == '{' {
		var env struct {
			Plans *[]api.GatewayPlanStatus `json:"plans"`
		}
		if err := json.Unmarshal(trimmed, &env); err != nil {
			return nil, fmt.Errorf("parse plan status envelope: %w", err)
		}
		if env.Plans == nil {
			return nil, fmt.Errorf("plan status envelope missing \"plans\" array")
		}
		return *env.Plans, nil
	}
	return nil, fmt.Errorf("unexpected /v1/gateway/plans JSON value (expected object with \"plans\" array or array)")
}

// LoadQuotaProfile reads a QuotaProfile JSON object (where "plans" is a map),
// a live daemon {"plans": [...]} envelope, or a bare []api.GatewayPlanStatus
// snapshot array (as returned by GET /v1/gateway/plans).
func LoadQuotaProfile(path string) (*QuotaProfile, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read quota profile %q: %w", path, err)
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, fmt.Errorf("quota profile %q is empty", path)
	}
	if trimmed[0] == '[' {
		statuses, err := DecodeGatewayPlanStatuses(trimmed)
		if err != nil {
			return nil, fmt.Errorf("parse quota profile snapshot array %q: %w", path, err)
		}
		return QuotaProfileFromStatuses(statuses), nil
	}
	if trimmed[0] == '{' {
		var env struct {
			Plans json.RawMessage `json:"plans"`
		}
		if err := json.Unmarshal(trimmed, &env); err != nil {
			return nil, fmt.Errorf("parse quota profile %q: %w", path, err)
		}
		if plansTrimmed := bytes.TrimSpace(env.Plans); len(plansTrimmed) > 0 && plansTrimmed[0] == '[' {
			statuses, err := DecodeGatewayPlanStatuses(trimmed)
			if err != nil {
				return nil, fmt.Errorf("parse quota profile snapshot envelope %q: %w", path, err)
			}
			return QuotaProfileFromStatuses(statuses), nil
		}
	}
	var prof QuotaProfile
	if err := json.Unmarshal(trimmed, &prof); err != nil {
		return nil, fmt.Errorf("parse quota profile %q: %w", path, err)
	}
	for planID, pp := range prof.Plans {
		if pp.BalanceUSD < 0 {
			return nil, fmt.Errorf("quota profile plan %q has negative balanceUsd %.2f", planID, pp.BalanceUSD)
		}
		for _, w := range pp.Windows {
			if w.Duration != "" {
				if d, err := config.ParseDuration(w.Duration); err != nil || d <= 0 {
					return nil, fmt.Errorf("quota profile plan %q window %q has invalid duration %q", planID, w.Name, w.Duration)
				}
			}
			if w.MaxTokens < 0 || w.MaxRequests < 0 || w.MaxUSD < 0 {
				return nil, fmt.Errorf("quota profile plan %q window %q has negative limit", planID, w.Name)
			}
		}
	}
	return &prof, nil
}

// QuotaProfileFromStatuses converts GET /v1/gateway/plans output into a QuotaProfile.
func QuotaProfileFromStatuses(statuses []api.GatewayPlanStatus) *QuotaProfile {
	prof := &QuotaProfile{Plans: make(map[string]QuotaPlanProfile, len(statuses))}
	for _, st := range statuses {
		if st.ID == "" || st.RemoteQuota == nil {
			continue
		}
		cp := *st.RemoteQuota
		prof.Plans[st.ID] = QuotaPlanProfile{RemoteQuota: &cp}
	}
	return prof
}

// BuildQuotaWindows translates an explicit QuotaProfile and/or live daemon
// /v1/gateway/plans snapshots into virtual InitialWindowState slices for
// replay mode, anchored to the real window reset phases across [start, end].
func BuildQuotaWindows(
	snap *config.Snapshot,
	rawUsage []ledger.UsageEntry,
	profile *QuotaProfile,
	live []api.GatewayPlanStatus,
	start, end time.Time,
) (map[string][]InitialWindowState, map[string]string, []string) {
	if snap == nil {
		return nil, nil, nil
	}
	start = start.UTC()
	end = end.UTC()

	// Merge live snapshots first, then let explicit profile override per plan.
	liveByPlan := make(map[string]QuotaPlanProfile, len(live))
	for _, st := range live {
		if st.ID == "" || st.RemoteQuota == nil {
			continue
		}
		cp := *st.RemoteQuota
		liveByPlan[st.ID] = QuotaPlanProfile{RemoteQuota: &cp}
	}

	planIDs := make([]string, 0, len(snap.Plans))
	for id, p := range snap.Plans {
		if p != nil {
			planIDs = append(planIDs, id)
		}
	}
	sort.Strings(planIDs)

	usageByPlan := make(map[string][]ledger.UsageEntry)
	for _, e := range rawUsage {
		usageByPlan[e.PlanID] = append(usageByPlan[e.PlanID], e)
	}

	injected := make(map[string][]InitialWindowState)
	boundNotes := make(map[string]string)
	var notes []string
	var injectedPlans []string

	for _, id := range planIDs {
		p := snap.Plans[id]
		hasConfigLimit := planHasConfigWindowLimits(p)
		pp, fromProfile := QuotaPlanProfile{}, false
		if profile != nil && profile.Plans != nil {
			pp, fromProfile = profile.Plans[id]
		}
		if !fromProfile {
			if hasConfigLimit {
				continue
			}
			lp, ok := liveByPlan[id]
			if !ok {
				continue
			}
			pp = lp
		}

		ws, note := buildPlanVirtualWindows(p, pp, fromProfile, usageByPlan[id], start, end)
		if note != "" {
			boundNotes[id] = note
		}
		if len(ws) > 0 {
			injected[id] = ws
			injectedPlans = append(injectedPlans, id)
		}
	}

	if len(injectedPlans) > 0 {
		notes = append(notes, fmt.Sprintf("injected virtual quota windows for %d remote-quota plan(s): %s",
			len(injectedPlans), strings.Join(injectedPlans, ", ")))
	}
	return injected, boundNotes, notes
}

func planHasConfigWindowLimits(p *config.Plan) bool {
	if p == nil {
		return false
	}
	for _, ws := range p.Limits.Windows {
		if ws.DurationVal() > 0 && (ws.MaxTokens > 0 || ws.MaxRequests > 0 || ws.MaxUSD > 0) {
			return true
		}
	}
	return false
}

func buildPlanVirtualWindows(
	p *config.Plan,
	pp QuotaPlanProfile,
	explicitProfile bool,
	rawUsage []ledger.UsageEntry,
	start, end time.Time,
) ([]InitialWindowState, string) {
	expiringDefault := p.Billing == nil || (!p.Billing.IsRollover() && !p.Billing.IsMetered())
	var out []InitialWindowState
	observedPeaks := make(map[int]int64)
	var noteParts []string

	// 1. Explicit profile windows.
	for _, pw := range pp.Windows {
		name := strings.TrimSpace(pw.Name)
		if name == "" {
			name = pw.Duration
		}
		dur, sched := resolveProfileWindowSpec(pw, end)
		expiring := expiringDefault
		if pw.Expiring != nil {
			expiring = *pw.Expiring
		}
		if sched == "none" {
			expiring = false
		}
		var resetAt time.Time
		if sched != "none" {
			if pw.ResetAt != nil && !pw.ResetAt.IsZero() {
				resetAt = alignResetAfterStart(pw.ResetAt.UTC(), sched, dur, start)
			} else {
				_, resetAt = simWindowBounds(sched, dur, start)
			}
		}
		iw := InitialWindowState{
			Name:          name,
			Source:        "profile",
			Duration:      dur,
			ResetSchedule: sched,
			MaxTokens:     pw.MaxTokens,
			MaxRequests:   pw.MaxRequests,
			MaxUSD:        pw.MaxUSD,
			UsedTokens:    pw.UsedTokens,
			UsedUSD:       pw.UsedUSD,
			ResetAt:       resetAt,
			Expiring:      expiring,
		}
		if iw.MaxTokens <= 0 && iw.MaxRequests <= 0 && iw.MaxUSD <= 0 && pw.UsedPct != nil {
			snapNow := end
			if pw.ResetAt != nil && !pw.ResetAt.IsZero() && pw.ResetAt.After(end) {
				snapNow = end
			}
			curTok, _, peakTok := observedWindowUsage(p, rawUsage, dur, sched, pw.ResetAt, snapNow)
			if *pw.UsedPct >= 5.0 && curTok > 0 {
				iw.MaxTokens = int64(math.Round(float64(curTok) * 100.0 / *pw.UsedPct))
				iw.Source = "remote-inferred"
			} else if peakTok > 0 {
				iw.MaxTokens = peakTok
				iw.Source = "remote-observed-peak"
			}
			if peakTok > 0 {
				observedPeaks[len(out)] = peakTok
			}
		}
		if iw.MaxTokens > 0 || iw.MaxRequests > 0 || iw.MaxUSD > 0 {
			out = append(out, iw)
		}
	}

	// 2. Explicit profile balance.
	if pp.BalanceUSD > 0 {
		out = append(out, InitialWindowState{
			Name:          "Balance",
			Source:        "profile",
			ResetSchedule: "none",
			MaxUSD:        round2(pp.BalanceUSD),
			Expiring:      false,
		})
	} else if pp.Balance != "" && len(out) == 0 && pp.RemoteQuota == nil {
		if bal, ok := parseBalanceUSD(pp.Balance); ok {
			out = append(out, InitialWindowState{
				Name:          "Balance",
				Source:        "profile",
				ResetSchedule: "none",
				MaxUSD:        round2(bal),
				Expiring:      false,
			})
		} else {
			noteParts = append(noteParts, fmt.Sprintf("unsupported balance format %q", pp.Balance))
		}
	}

	// 3. RemoteQuota snapshot (from live /v1/gateway/plans or profile.remoteQuota).
	if len(out) == 0 && pp.RemoteQuota != nil {
		rq := pp.RemoteQuota
		snapNow := end
		if rq.SyncedAt != nil && !rq.SyncedAt.IsZero() && rq.SyncedAt.After(start) {
			snapNow = rq.SyncedAt.UTC()
		}
		if len(rq.Windows) > 0 {
			for _, rw := range rq.Windows {
				dur, sched := inferRemoteWindowSpec(rw, snapNow)
				var resetAt time.Time
				if sched != "none" {
					if rw.ResetAt != nil && !rw.ResetAt.IsZero() {
						resetAt = alignResetAfterStart(rw.ResetAt.UTC(), sched, dur, start)
					} else {
						_, resetAt = simWindowBounds(sched, dur, start)
					}
				}
				curTok, curUSD, peakTok := observedWindowUsage(p, rawUsage, dur, sched, rw.ResetAt, snapNow)
				iw := InitialWindowState{
					Name:          rw.Name,
					Duration:      dur,
					ResetSchedule: sched,
					ResetAt:       resetAt,
					Expiring:      expiringDefault,
				}
				remUSD, capUSD, hasRem, hasCap := parseTokenPassNote(rw.Note)
				switch {
				case hasCap && capUSD > 0:
					iw.MaxUSD = round2(capUSD)
					iw.Source = "remote-usd"
				case hasRem && remUSD > 0:
					if explicitProfile {
						iw.MaxUSD = round2(remUSD)
					} else {
						iw.MaxUSD = round2(remUSD + curUSD)
					}
					iw.Source = "remote-usd"
				case rw.UsagePct != nil && *rw.UsagePct >= 5.0 && curTok > 0:
					iw.MaxTokens = int64(math.Round(float64(curTok) * 100.0 / *rw.UsagePct))
					iw.Source = "remote-inferred"
				case peakTok > 0:
					iw.MaxTokens = peakTok
					iw.Source = "remote-observed-peak"
				default:
					noteParts = append(noteParts, fmt.Sprintf("window %q has no numeric limit or observed usage", rw.Name))
					continue
				}
				if peakTok > 0 {
					observedPeaks[len(out)] = peakTok
				}
				out = append(out, iw)
			}
		}
		// Only fall back to cash Balance when no remote windows produced a bound.
		if len(out) == 0 && strings.TrimSpace(rq.Balance) != "" {
			if bal, ok := parseBalanceUSD(rq.Balance); ok {
				capUSD := bal
				if !explicitProfile {
					_, totalUSD := totalObservedUsage(p, rawUsage)
					capUSD += totalUSD
				}
				out = append(out, InitialWindowState{
					Name:          "Balance",
					Source:        "remote-balance",
					ResetSchedule: "none",
					MaxUSD:        round2(capUSD),
					Expiring:      false,
				})
			} else {
				noteParts = append(noteParts, fmt.Sprintf("balance %q cannot bound USD replay", rq.Balance))
			}
		}
	}

	enforceWindowMonotonicity(out, observedPeaks)
	return out, strings.Join(noteParts, "; ")
}

// enforceWindowMonotonicity ensures inferred/remote enclosing longer windows
// for a plan are never smaller than observed peak usage in that duration or
// strictly shorter nested windows (e.g., Weekly >= max(5h, Daily, observedPeak)).
func enforceWindowMonotonicity(windows []InitialWindowState, observedPeaks map[int]int64) {
	if len(windows) == 0 {
		return
	}
	idxs := make([]int, 0, len(windows))
	for i := range windows {
		w := &windows[i]
		if w.Source == "remote-inferred" || w.Source == "remote-observed-peak" {
			if peak := observedPeaks[i]; peak > 0 && w.MaxTokens > 0 && w.MaxTokens < peak {
				w.MaxTokens = peak
			}
		}
		if w.Duration > 0 && w.ResetSchedule != "none" {
			idxs = append(idxs, i)
		}
	}
	if len(idxs) <= 1 {
		return
	}
	sort.SliceStable(idxs, func(i, j int) bool {
		return windows[idxs[i]].Duration < windows[idxs[j]].Duration
	})
	var prevMaxTok, prevMaxReq int64
	var prevMaxUSD float64
	for g := 0; g < len(idxs); {
		dur := windows[idxs[g]].Duration
		endG := g + 1
		for endG < len(idxs) && windows[idxs[endG]].Duration == dur {
			endG++
		}
		for _, idx := range idxs[g:endG] {
			w := &windows[idx]
			if w.Source == "profile" {
				continue
			}
			if w.MaxTokens > 0 && w.MaxTokens < prevMaxTok {
				w.MaxTokens = prevMaxTok
			}
			if w.MaxRequests > 0 && w.MaxRequests < prevMaxReq {
				w.MaxRequests = prevMaxReq
			}
			if w.MaxUSD > 0 && w.MaxUSD < prevMaxUSD {
				w.MaxUSD = prevMaxUSD
			}
		}
		for _, idx := range idxs[g:endG] {
			w := &windows[idx]
			if w.MaxTokens > prevMaxTok {
				prevMaxTok = w.MaxTokens
			}
			if w.MaxRequests > prevMaxReq {
				prevMaxReq = w.MaxRequests
			}
			if w.MaxUSD > prevMaxUSD {
				prevMaxUSD = w.MaxUSD
			}
		}
		g = endG
	}
}

func resolveProfileWindowSpec(pw QuotaProfileWindow, now time.Time) (time.Duration, string) {
	sched := strings.ToLower(strings.TrimSpace(pw.ResetSchedule))
	var dur time.Duration
	if pw.Duration != "" {
		dur, _ = config.ParseDuration(pw.Duration)
	}
	if dur <= 0 && sched != "none" {
		dur, inferredSched := inferRemoteWindowSpec(api.RemoteQuotaWindow{Name: pw.Name, ResetAt: pw.ResetAt}, now)
		if sched == "" {
			sched = inferredSched
		}
		return dur, sched
	}
	if sched == "" {
		switch {
		case dur <= 0:
			return 0, "none"
		case dur <= time.Hour:
			sched = "hourly"
		case dur <= 6*time.Hour:
			sched = "fixed"
		case dur <= 24*time.Hour:
			sched = "daily"
		case dur <= 7*24*time.Hour:
			sched = "weekly"
		default:
			sched = "monthly"
		}
	}
	return dur, sched
}

func inferRemoteWindowSpec(w api.RemoteQuotaWindow, now time.Time) (time.Duration, string) {
	low := strings.ToLower(strings.TrimSpace(w.Name))
	switch {
	case strings.Contains(low, "5 hour") || strings.Contains(low, "5h") || strings.Contains(low, "five hour") || strings.Contains(low, "rolling"):
		return 5 * time.Hour, "fixed"
	case strings.Contains(low, "week") || strings.Contains(low, "7d") || strings.Contains(low, "7 day") || strings.Contains(low, "7-day"):
		return 7 * 24 * time.Hour, "weekly"
	case strings.Contains(low, "month") || strings.Contains(low, "30d") || strings.Contains(low, "30 day") || strings.Contains(low, "30-day") || strings.Contains(low, "token pass"):
		return 30 * 24 * time.Hour, "monthly"
	case strings.Contains(low, "24h") || strings.Contains(low, "24 hour") || strings.Contains(low, "daily") || strings.Contains(low, "day"):
		return 24 * time.Hour, "daily"
	case strings.Contains(low, "hour"):
		return time.Hour, "hourly"
	}
	if w.Trend != nil && w.Trend.WindowHours > 0 {
		h := w.Trend.WindowHours
		switch {
		case h <= 6:
			return time.Duration(math.Round(h)) * time.Hour, "fixed"
		case h <= 24:
			return 24 * time.Hour, "daily"
		case h <= 168:
			return 7 * 24 * time.Hour, "weekly"
		default:
			return 30 * 24 * time.Hour, "monthly"
		}
	}
	if w.ResetAt != nil && w.ResetAt.After(now) {
		rem := w.ResetAt.Sub(now)
		switch {
		case rem <= 6*time.Hour:
			return 5 * time.Hour, "fixed"
		case rem <= 24*time.Hour:
			return 24 * time.Hour, "daily"
		case rem <= 8*24*time.Hour:
			return 7 * 24 * time.Hour, "weekly"
		default:
			return 30 * 24 * time.Hour, "monthly"
		}
	}
	return 30 * 24 * time.Hour, "monthly"
}

func alignResetAfterStart(resetAt time.Time, sched string, dur time.Duration, start time.Time) time.Time {
	r := resetAt.UTC()
	for i := 0; i < 4096; i++ {
		prev := stepBackWindow(r, sched, dur)
		if !prev.After(start) {
			break
		}
		r = prev
	}
	for i := 0; i < 4096 && !r.After(start); i++ {
		switch strings.ToLower(strings.TrimSpace(sched)) {
		case "monthly":
			r = r.AddDate(0, 1, 0)
		case "weekly":
			r = r.Add(7 * 24 * time.Hour)
		case "daily":
			r = r.Add(24 * time.Hour)
		case "hourly":
			r = r.Add(time.Hour)
		default:
			if dur <= 0 {
				return r
			}
			r = r.Add(dur)
		}
	}
	return r
}

func parseTokenPassNote(note string) (remUSD, capUSD float64, hasRem, hasCap bool) {
	note = strings.TrimSpace(note)
	if note == "" {
		return 0, 0, false, false
	}
	if m := tokenPassOfRE.FindStringSubmatch(note); len(m) == 3 {
		r, err1 := parseNumberWithCommas(m[1])
		c, err2 := parseNumberWithCommas(m[2])
		if err1 == nil && err2 == nil && r >= 0 && c > 0 {
			return r, c, true, true
		}
	}
	if m := tokenPassRemRE.FindStringSubmatch(note); len(m) == 2 {
		r, err := parseNumberWithCommas(m[1])
		if err == nil && r >= 0 {
			return r, 0, true, false
		}
	}
	return 0, 0, false, false
}

func parseBalanceUSD(bal string) (float64, bool) {
	m := balanceUSDRE.FindStringSubmatch(strings.TrimSpace(bal))
	if len(m) != 2 {
		return 0, false
	}
	v, err := parseNumberWithCommas(m[1])
	if err != nil || v <= 0 {
		return 0, false
	}
	return v, true
}

func parseNumberWithCommas(s string) (float64, error) {
	return strconv.ParseFloat(strings.ReplaceAll(s, ",", ""), 64)
}

func entryTokensAndUSD(p *config.Plan, e ledger.UsageEntry) (int64, float64) {
	u := shared.TokenUsage{
		InputTokens:      e.InputTokens,
		OutputTokens:     e.OutputTokens,
		CacheReadTokens:  e.CacheReadTokens,
		CacheWriteTokens: e.CacheWriteTokens,
		ReasoningTokens:  e.ReasoningTokens,
	}
	toks := e.TotalTokens
	if toks <= 0 {
		toks = u.Total()
	}
	var ms *config.ModelSpec
	if p != nil {
		ms = p.Models[e.Model]
	}
	usd := config.ResolveModelPricing(ms, p).Cost(u)
	return toks, usd
}

func totalObservedUsage(p *config.Plan, rawUsage []ledger.UsageEntry) (int64, float64) {
	if p == nil {
		return 0, 0
	}
	var totalTok int64
	var totalUSD float64
	for _, e := range rawUsage {
		if e.PlanID != p.ID || e.Status < 200 || e.Status >= 300 {
			continue
		}
		tok, usd := entryTokensAndUSD(p, e)
		totalTok += tok
		totalUSD += usd
	}
	return totalTok, totalUSD
}

func observedWindowUsage(p *config.Plan, rawUsage []ledger.UsageEntry, dur time.Duration, sched string, resetAt *time.Time, snapNow time.Time) (curTokens int64, curUSD float64, peakTokens int64) {
	if p == nil || len(rawUsage) == 0 {
		return 0, 0, 0
	}
	var winStart time.Time
	winEnd := snapNow.UTC()
	if resetAt != nil && !resetAt.IsZero() {
		winStart = stepBackWindow(resetAt.UTC(), sched, dur)
		if resetAt.UTC().After(winEnd) {
			winEnd = resetAt.UTC()
		}
	} else if dur > 0 {
		winStart = winEnd.Add(-dur)
	}

	buckets := make(map[int64]int64)
	anchorUnix := int64(0)
	if resetAt != nil && !resetAt.IsZero() {
		anchorUnix = resetAt.UTC().Unix()
	}
	durSec := int64(dur.Seconds())
	for _, e := range rawUsage {
		if e.PlanID != p.ID || e.Status < 200 || e.Status >= 300 {
			continue
		}
		ts := e.Timestamp.UTC()
		tok, usd := entryTokensAndUSD(p, e)
		if !winStart.IsZero() && !ts.Before(winStart) && !ts.After(winEnd) {
			curTokens += tok
			curUSD += usd
		}
		var bKey int64
		if sched == "monthly" {
			y, m, _ := ts.Date()
			bKey = time.Date(y, m, 1, 0, 0, 0, 0, time.UTC).Unix()
		} else if durSec > 0 {
			offset := (ts.Unix() - anchorUnix) % durSec
			if offset < 0 {
				offset += durSec
			}
			bKey = ts.Unix() - offset
		}
		buckets[bKey] += tok
		if buckets[bKey] > peakTokens {
			peakTokens = buckets[bKey]
		}
	}
	return curTokens, curUSD, peakTokens
}

func computePlanQuotaBounds(snap *config.Snapshot, tracker *simQuotaTracker, boundNotes map[string]string) []PlanQuotaBound {
	if snap == nil {
		return nil
	}
	planIDs := make([]string, 0, len(snap.Plans))
	for id, p := range snap.Plans {
		if p != nil {
			planIDs = append(planIDs, id)
		}
	}
	sort.Strings(planIDs)

	out := make([]PlanQuotaBound, 0, len(planIDs))
	for _, id := range planIDs {
		p := snap.Plans[id]
		var ws []QuotaWindowBound
		for _, cw := range p.Limits.Windows {
			if cw.DurationVal() <= 0 || (cw.MaxTokens <= 0 && cw.MaxRequests <= 0 && cw.MaxUSD <= 0) {
				continue
			}
			name := cw.Name
			if name == "" {
				name = cw.Duration
			}
			ws = append(ws, QuotaWindowBound{
				Name:          name,
				ResetSchedule: cw.ResetSchedule,
				MaxTokens:     cw.MaxTokens,
				MaxRequests:   cw.MaxRequests,
				MaxUSD:        cw.MaxUSD,
				Source:        "config",
			})
		}
		if tracker != nil {
			tracker.mu.Lock()
			for _, rw := range tracker.remote[id] {
				if rw.maxTokens <= 0 && rw.maxRequests <= 0 && rw.maxUSD <= 0 {
					continue
				}
				ws = append(ws, QuotaWindowBound{
					Name:          rw.name,
					ResetSchedule: rw.resetSchedule,
					MaxTokens:     rw.maxTokens,
					MaxRequests:   rw.maxRequests,
					MaxUSD:        rw.maxUSD,
					Source:        rw.source,
				})
			}
			tracker.mu.Unlock()
		}

		pb := PlanQuotaBound{
			Plan:    id,
			Bounded: len(ws) > 0,
			Windows: ws,
			Note:    boundNotes[id],
		}
		if len(ws) > 0 {
			sources := make([]string, 0, len(ws))
			seen := make(map[string]bool, len(ws))
			for _, w := range ws {
				if !seen[w.Source] {
					seen[w.Source] = true
					sources = append(sources, w.Source)
				}
			}
			pb.Source = strings.Join(sources, "+")
		} else {
			pb.Source = "unbounded"
			if pb.Note == "" {
				pb.Note = "no config limits.windows or remote quota limit"
			}
		}
		out = append(out, pb)
	}
	return out
}
