package sim

import (
	"container/heap"
	"context"
	"fmt"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/gateway/executor"
	"github.com/lidessen/crabbro/internal/gateway/ledger"
	"github.com/lidessen/crabbro/internal/gateway/router"
	"github.com/lidessen/crabbro/internal/shared"
)

const defaultLaneConcurrency = 8

type virtualClock struct {
	unixNano atomic.Int64
}

func newVirtualClock(t time.Time) *virtualClock {
	c := &virtualClock{}
	c.Set(t)
	return c
}

func (c *virtualClock) Set(t time.Time) {
	c.unixNano.Store(t.UTC().UnixNano())
}

func (c *virtualClock) Now() time.Time {
	return time.Unix(0, c.unixNano.Load()).UTC()
}

type completionEvent struct {
	doneAt            time.Time
	planID            string
	model             string
	credRef           string
	protocol          string
	cacheKey          string
	allowsCache       bool
	warmPrefixTokens  int64
	realInputTokens   int64
	estInputTokens    int64
	outputTokens      int64
	reasoningTokens   int64
	reasoningStreamed bool
	ttftMs            int64
	genMs             int64
	totalMs           int64
	failed            bool
}

type completionHeap []completionEvent

func (h completionHeap) Len() int           { return len(h) }
func (h completionHeap) Less(i, j int) bool { return h[i].doneAt.Before(h[j].doneAt) }
func (h completionHeap) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }
func (h *completionHeap) Push(x any)        { *h = append(*h, x.(completionEvent)) }
func (h *completionHeap) Pop() any {
	old := *h
	n := len(old)
	item := old[n-1]
	*h = old[:n-1]
	return item
}

type latencyAccum struct {
	ttfts     []float64
	latencies []float64
	ttftSum   float64
	latSum    float64
	genTokens int64
	genMs     int64
	requests  int
}

func (a *latencyAccum) add(ttftMs, latMs float64, genTokens, genMs int64) {
	a.requests++
	a.ttfts = append(a.ttfts, ttftMs)
	a.latencies = append(a.latencies, latMs)
	a.ttftSum += ttftMs
	a.latSum += latMs
	a.genTokens += genTokens
	a.genMs += genMs
}

func (a *latencyAccum) summary() LatencySummary {
	if a.requests == 0 {
		return LatencySummary{}
	}
	s := LatencySummary{
		Requests:     a.requests,
		TTFTAvgMs:    round2(a.ttftSum / float64(a.requests)),
		TTFTP50Ms:    round2(percentile(a.ttfts, 0.50)),
		TTFTP90Ms:    round2(percentile(a.ttfts, 0.90)),
		LatencyAvgMs: round2(a.latSum / float64(a.requests)),
		LatencyP50Ms: round2(percentile(a.latencies, 0.50)),
		LatencyP90Ms: round2(percentile(a.latencies, 0.90)),
		GenTokens:    a.genTokens,
		GenMs:        a.genMs,
	}
	if a.genMs > 0 {
		s.EffectiveTokPerSec = round2(float64(a.genTokens) * 1000.0 / float64(a.genMs))
	}
	return s
}

func percentile(vals []float64, p float64) float64 {
	if len(vals) == 0 {
		return 0
	}
	cp := append([]float64(nil), vals...)
	sort.Float64s(cp)
	if len(cp) == 1 {
		return cp[0]
	}
	idx := p * float64(len(cp)-1)
	lo := int(math.Floor(idx))
	hi := int(math.Ceil(idx))
	if lo == hi {
		return cp[lo]
	}
	frac := idx - float64(lo)
	return cp[lo]*(1-frac) + cp[hi]*frac
}

// LoadConfig opens dir as a read-only gateway config directory and returns its
// validated Snapshot plus any non-fatal warnings.
func LoadConfig(dir string) (*config.Snapshot, []string, error) {
	if dir == "" {
		dir = shared.HomePath("gateway")
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, nil, err
	}
	fi, err := os.Stat(abs)
	if err != nil {
		return nil, nil, fmt.Errorf("gateway config dir %q: %w", abs, err)
	}
	if !fi.IsDir() {
		return nil, nil, fmt.Errorf("gateway config path %q is not a directory", abs)
	}
	store := config.Open(abs)
	diags, ok := store.Reload()
	snap := store.Snapshot()
	var notes []string
	if !ok && len(diags) > 0 {
		for _, d := range diags {
			notes = append(notes, fmt.Sprintf("config diagnostic %s %s: %s", d.File, d.Path, d.Message))
		}
	}
	if len(snap.AllPlans) == 0 && len(snap.AllRoutes) == 0 {
		if len(notes) > 0 {
			return nil, notes, fmt.Errorf("no valid gateway plans or routes found in %q (%s)", abs, notes[0])
		}
		return nil, notes, fmt.Errorf("no gateway plans or routes found in %q", abs)
	}
	return snap, notes, nil
}

// Run executes a single offline policy simulation.
func Run(ctx context.Context, opts Options) (*Scorecard, error) {
	if opts.ConfigDir == "" {
		opts.ConfigDir = shared.HomePath("gateway")
	}
	snap, cfgNotes, err := LoadConfig(opts.ConfigDir)
	if err != nil {
		return nil, err
	}
	trace, cal, sc, injectedWindows, boundNotes, source, winLabel, notes, err := prepareTrace(ctx, snap, opts)
	if err != nil {
		return nil, err
	}
	allNotes := append(cfgNotes, notes...)
	card, err := simulateWithBounds(ctx, snap, opts.ConfigDir, source, winLabel, trace, cal, sc, injectedWindows, boundNotes, opts.PeakSlowdown, allNotes)
	if err != nil {
		return nil, err
	}
	return card, nil
}

// RunCompare executes baseline and candidate configs against the exact same
// trace, calibrated speed profiles, and scenario faults.
func RunCompare(ctx context.Context, opts Options) (*CompareReport, error) {
	if opts.ConfigDir == "" {
		opts.ConfigDir = shared.HomePath("gateway")
	}
	if opts.CandidateDir == "" {
		return nil, fmt.Errorf("candidate config directory is required for compare")
	}
	baseSnap, baseNotes, err := LoadConfig(opts.ConfigDir)
	if err != nil {
		return nil, fmt.Errorf("baseline config: %w", err)
	}
	candSnap, candNotes, err := LoadConfig(opts.CandidateDir)
	if err != nil {
		return nil, fmt.Errorf("candidate config: %w", err)
	}
	trace, cal, sc, injectedWindows, boundNotes, source, winLabel, traceNotes, err := prepareTrace(ctx, baseSnap, opts)
	if err != nil {
		return nil, err
	}
	baseCard, err := simulateWithBounds(ctx, baseSnap, opts.ConfigDir, source, winLabel, trace, cal, sc, injectedWindows, boundNotes, opts.PeakSlowdown, append(baseNotes, traceNotes...))
	if err != nil {
		return nil, fmt.Errorf("baseline sim: %w", err)
	}
	candCard, err := simulateWithBounds(ctx, candSnap, opts.CandidateDir, source, winLabel, trace, cal, sc, injectedWindows, boundNotes, opts.PeakSlowdown, append(candNotes, traceNotes...))
	if err != nil {
		return nil, fmt.Errorf("candidate sim: %w", err)
	}
	return &CompareReport{
		Baseline:  *baseCard,
		Candidate: *candCard,
		Delta:     computeCompareDelta(*baseCard, *candCard),
	}, nil
}

type simLedgerTotalsRow struct {
	tsMs      int64
	cumReqs   int64
	cumTokens int64
}

type simLedgerModelRow struct {
	tsMs          int64
	cumInput      int64
	cumOutput     int64
	cumCacheRead  int64
	cumCacheWrite int64
	cumReasoning  int64
}

// simLedger is an O(1) append / O(log N) query in-memory replacement for the
// per-simulation SQLite usage ledger, avoiding O(N^2) WindowTotals scans during
// large multi-window replays.
type simLedger struct {
	mu         sync.Mutex
	totals     map[string][]simLedgerTotalsRow
	trackModel map[string]bool
	byModel    map[string]map[string][]simLedgerModelRow
}

func newSimLedger(snap *config.Snapshot) *simLedger {
	trackModel := make(map[string]bool)
	if snap != nil {
		for id, p := range snap.Plans {
			if p == nil {
				continue
			}
			for _, w := range p.Limits.Windows {
				if w.MaxUSD > 0 {
					trackModel[id] = true
					break
				}
			}
		}
	}
	return &simLedger{
		totals:     make(map[string][]simLedgerTotalsRow),
		trackModel: trackModel,
		byModel:    make(map[string]map[string][]simLedgerModelRow),
	}
}

func (s *simLedger) Record(e ledger.UsageEntry) error {
	if e.Timestamp.IsZero() {
		e.Timestamp = time.Now().UTC()
	}
	tsMs := e.Timestamp.UTC().UnixMilli()
	toks := ledger.TotalTokensForProtocol(e)

	s.mu.Lock()
	defer s.mu.Unlock()
	rows := s.totals[e.PlanID]
	if n := len(rows); n == 0 {
		s.totals[e.PlanID] = append(rows, simLedgerTotalsRow{tsMs: tsMs, cumReqs: 1, cumTokens: toks})
	} else if tsMs >= rows[n-1].tsMs {
		prev := rows[n-1]
		s.totals[e.PlanID] = append(rows, simLedgerTotalsRow{tsMs: tsMs, cumReqs: prev.cumReqs + 1, cumTokens: prev.cumTokens + toks})
	} else {
		idx := sort.Search(n, func(i int) bool { return rows[i].tsMs > tsMs })
		var prevReqs, prevToks int64
		if idx > 0 {
			prevReqs = rows[idx-1].cumReqs
			prevToks = rows[idx-1].cumTokens
		}
		rows = append(rows, simLedgerTotalsRow{})
		copy(rows[idx+1:], rows[idx:])
		rows[idx] = simLedgerTotalsRow{tsMs: tsMs, cumReqs: prevReqs + 1, cumTokens: prevToks + toks}
		for i := idx + 1; i < len(rows); i++ {
			rows[i].cumReqs++
			rows[i].cumTokens += toks
		}
		s.totals[e.PlanID] = rows
	}

	if s.trackModel[e.PlanID] {
		pm := s.byModel[e.PlanID]
		if pm == nil {
			pm = make(map[string][]simLedgerModelRow)
			s.byModel[e.PlanID] = pm
		}
		mrows := pm[e.Model]
		if n := len(mrows); n == 0 {
			pm[e.Model] = append(mrows, simLedgerModelRow{
				tsMs:          tsMs,
				cumInput:      e.InputTokens,
				cumOutput:     e.OutputTokens,
				cumCacheRead:  e.CacheReadTokens,
				cumCacheWrite: e.CacheWriteTokens,
				cumReasoning:  e.ReasoningTokens,
			})
		} else if tsMs >= mrows[n-1].tsMs {
			prev := mrows[n-1]
			pm[e.Model] = append(mrows, simLedgerModelRow{
				tsMs:          tsMs,
				cumInput:      prev.cumInput + e.InputTokens,
				cumOutput:     prev.cumOutput + e.OutputTokens,
				cumCacheRead:  prev.cumCacheRead + e.CacheReadTokens,
				cumCacheWrite: prev.cumCacheWrite + e.CacheWriteTokens,
				cumReasoning:  prev.cumReasoning + e.ReasoningTokens,
			})
		} else {
			idx := sort.Search(n, func(i int) bool { return mrows[i].tsMs > tsMs })
			var prev simLedgerModelRow
			if idx > 0 {
				prev = mrows[idx-1]
			}
			mrows = append(mrows, simLedgerModelRow{})
			copy(mrows[idx+1:], mrows[idx:])
			mrows[idx] = simLedgerModelRow{
				tsMs:          tsMs,
				cumInput:      prev.cumInput + e.InputTokens,
				cumOutput:     prev.cumOutput + e.OutputTokens,
				cumCacheRead:  prev.cumCacheRead + e.CacheReadTokens,
				cumCacheWrite: prev.cumCacheWrite + e.CacheWriteTokens,
				cumReasoning:  prev.cumReasoning + e.ReasoningTokens,
			}
			for i := idx + 1; i < len(mrows); i++ {
				mrows[i].cumInput += e.InputTokens
				mrows[i].cumOutput += e.OutputTokens
				mrows[i].cumCacheRead += e.CacheReadTokens
				mrows[i].cumCacheWrite += e.CacheWriteTokens
				mrows[i].cumReasoning += e.ReasoningTokens
			}
			pm[e.Model] = mrows
		}
	}
	return nil
}

func (s *simLedger) WindowTotals(planID string, since time.Time) (int64, int64, error) {
	sinceMs := since.UTC().UnixMilli()
	s.mu.Lock()
	rows := s.totals[planID]
	n := len(rows)
	if n == 0 {
		s.mu.Unlock()
		return 0, 0, nil
	}
	idx := sort.Search(n, func(i int) bool { return rows[i].tsMs >= sinceMs })
	if idx >= n {
		s.mu.Unlock()
		return 0, 0, nil
	}
	last := rows[n-1]
	var prevReqs, prevToks int64
	if idx > 0 {
		prevReqs = rows[idx-1].cumReqs
		prevToks = rows[idx-1].cumTokens
	}
	s.mu.Unlock()
	return last.cumReqs - prevReqs, last.cumTokens - prevToks, nil
}

func (s *simLedger) WindowTokenUsageByModel(planID string, since time.Time) (map[string]shared.TokenUsage, error) {
	sinceMs := since.UTC().UnixMilli()
	s.mu.Lock()
	defer s.mu.Unlock()
	pm := s.byModel[planID]
	if len(pm) == 0 {
		return nil, nil
	}
	out := make(map[string]shared.TokenUsage, len(pm))
	for model, rows := range pm {
		n := len(rows)
		if n == 0 {
			continue
		}
		idx := sort.Search(n, func(i int) bool { return rows[i].tsMs >= sinceMs })
		if idx >= n {
			continue
		}
		last := rows[n-1]
		var prev simLedgerModelRow
		if idx > 0 {
			prev = rows[idx-1]
		}
		out[model] = shared.TokenUsage{
			InputTokens:      last.cumInput - prev.cumInput,
			OutputTokens:     last.cumOutput - prev.cumOutput,
			CacheReadTokens:  last.cumCacheRead - prev.cumCacheRead,
			CacheWriteTokens: last.cumCacheWrite - prev.cumCacheWrite,
			ReasoningTokens:  last.cumReasoning - prev.cumReasoning,
		}
	}
	return out, nil
}

func prepareTrace(ctx context.Context, snap *config.Snapshot, opts Options) (
	events []Event,
	cal *Calibrator,
	sc *Scenario,
	injectedWindows map[string][]InitialWindowState,
	boundNotes map[string]string,
	source, winLabel string,
	notes []string,
	err error,
) {
	notes = append(notes, opts.Notes...)
	usagePath := opts.UsageDBPath
	if usagePath == "" {
		usagePath = filepath.Join(opts.ConfigDir, "usage.db")
	}
	var rawUsage []ledger.UsageEntry
	if opts.ScenarioName == "" || usageFileExists(usagePath) {
		if usageFileExists(usagePath) {
			ro, openErr := ledger.OpenReadOnly(usagePath)
			if openErr != nil {
				if opts.ScenarioName == "" {
					return nil, nil, nil, nil, nil, "", "", nil, fmt.Errorf("open usage.db %q: %w", usagePath, openErr)
				}
				notes = append(notes, fmt.Sprintf("usage.db unreadable for calibration (%v); using tier defaults", openErr))
			} else {
				defer ro.Close()
				earliest, latest, count, bErr := ro.TimestampBounds(ctx)
				if bErr != nil {
					if opts.ScenarioName == "" {
						return nil, nil, nil, nil, nil, "", "", nil, fmt.Errorf("read usage.db bounds: %w", bErr)
					}
					notes = append(notes, fmt.Sprintf("usage.db bounds failed (%v); using tier defaults", bErr))
				} else if count > 0 {
					until := opts.Until.UTC()
					if until.IsZero() {
						until = latest
					}
					win := opts.Window
					if win <= 0 {
						win = 7 * 24 * time.Hour
					}
					since := until.Add(-win)
					if since.Before(earliest) {
						since = earliest
					}
					rows, qErr := ro.QueryAttempts(ctx, since, until)
					if qErr != nil {
						if opts.ScenarioName == "" {
							return nil, nil, nil, nil, nil, "", "", nil, fmt.Errorf("query usage.db: %w", qErr)
						}
						notes = append(notes, fmt.Sprintf("usage.db query failed (%v); using tier defaults", qErr))
					} else {
						rawUsage = rows
					}
				}
			}
		} else if opts.ScenarioName == "" {
			return nil, nil, nil, nil, nil, "", "", nil, fmt.Errorf("usage.db not found at %q (pass --usage-db or --scenario)", usagePath)
		}
	}

	cal = CalibrateSpeeds(rawUsage, opts.SpeedOverrides)
	winLabel = opts.WindowLabel
	if winLabel == "" && opts.Window > 0 {
		winLabel = opts.Window.String()
	}

	var quotaProfile *QuotaProfile
	if opts.QuotaProfilePath != "" && opts.QuotaProfilePath != "none" && opts.QuotaProfilePath != "off" {
		quotaProfile, err = LoadQuotaProfile(opts.QuotaProfilePath)
		if err != nil {
			return nil, nil, nil, nil, nil, "", "", nil, err
		}
		notes = append(notes, fmt.Sprintf("loaded quota profile %q", opts.QuotaProfilePath))
	}

	if opts.ScenarioName != "" {
		anchor := opts.Until.UTC()
		sc, err = BuildScenario(opts.ScenarioName, snap, opts.Seed, anchor)
		if err != nil {
			return nil, nil, nil, nil, nil, "", "", nil, err
		}
		events = sc.Events
		if len(rawUsage) > 0 {
			source = "usage-db+scenario:" + sc.Name
			notes = append(notes, fmt.Sprintf("calibrated speeds from %d historical usage.db rows", len(rawUsage)))
		} else {
			source = "scenario:" + sc.Name
			notes = append(notes, "no usage.db calibration rows; using tier-default channel speeds")
		}
		if quotaProfile != nil {
			var qNotes []string
			injectedWindows, boundNotes, qNotes = BuildQuotaWindows(snap, rawUsage, quotaProfile, nil, sc.StartTime, sc.StartTime.Add(sc.Duration))
			notes = append(notes, qNotes...)
		}
		notes = append(notes, sc.Notes...)
		winLabel = sc.Duration.String()
		return events, cal, sc, injectedWindows, boundNotes, source, winLabel, notes, nil
	}

	events = EventsFromUsage(rawUsage, snap)
	if len(events) == 0 {
		return nil, nil, nil, nil, nil, "", "", nil, fmt.Errorf("no replayable requests found in %q for window %s", usagePath, winLabel)
	}
	traceStart, traceEnd := events[0].Timestamp.UTC(), events[0].Timestamp.UTC()
	for _, ev := range events[1:] {
		ts := ev.Timestamp.UTC()
		if ts.Before(traceStart) {
			traceStart = ts
		}
		if ts.After(traceEnd) {
			traceEnd = ts
		}
	}
	var qNotes []string
	injectedWindows, boundNotes, qNotes = BuildQuotaWindows(snap, rawUsage, quotaProfile, opts.LiveQuotas, traceStart, traceEnd)
	notes = append(notes, qNotes...)
	source = "usage-db"
	replayable := 0
	for _, ev := range events {
		if !ev.HistoricalUnmatched {
			replayable++
		}
	}
	notes = append(notes, fmt.Sprintf("calibrated speeds from %d historical rows (%d replayable primary requests)", len(rawUsage), replayable))
	return events, cal, nil, injectedWindows, boundNotes, source, winLabel, notes, nil
}

func usageFileExists(path string) bool {
	if path == "" {
		return false
	}
	fi, err := os.Stat(path)
	return err == nil && !fi.IsDir()
}

// Simulate replays events against snap using production router.Select,
// HealthStore, SessionCacheStore, and an isolated in-memory ledger.Store.
func Simulate(
	ctx context.Context,
	snap *config.Snapshot,
	configDir, source, windowLabel string,
	events []Event,
	cal *Calibrator,
	sc *Scenario,
	peakSlowdown float64,
	notes []string,
) (*Scorecard, error) {
	return simulateWithBounds(ctx, snap, configDir, source, windowLabel, events, cal, sc, nil, nil, peakSlowdown, notes)
}

func simulateWithBounds(
	ctx context.Context,
	snap *config.Snapshot,
	configDir, source, windowLabel string,
	events []Event,
	cal *Calibrator,
	sc *Scenario,
	injectedWindows map[string][]InitialWindowState,
	boundNotes map[string]string,
	peakSlowdown float64,
	notes []string,
) (*Scorecard, error) {
	if snap == nil {
		return nil, fmt.Errorf("config snapshot is nil")
	}
	if len(events) == 0 {
		return nil, fmt.Errorf("simulation trace is empty")
	}

	// Ensure deterministic chronological ordering without mutating caller slice.
	trace := append([]Event(nil), events...)
	sort.SliceStable(trace, func(i, j int) bool {
		if !trace[i].Timestamp.Equal(trace[j].Timestamp) {
			return trace[i].Timestamp.Before(trace[j].Timestamp)
		}
		return trace[i].ID < trace[j].ID
	})

	start := trace[0].Timestamp.UTC()
	end := trace[len(trace)-1].Timestamp.UTC()
	if sc != nil && !sc.StartTime.IsZero() && sc.StartTime.Before(start) {
		start = sc.StartTime.UTC()
	}
	if sc != nil && !sc.StartTime.IsZero() && sc.StartTime.Add(sc.Duration).After(end) {
		end = sc.StartTime.Add(sc.Duration).UTC()
	}

	quotaScenario := sc
	if len(injectedWindows) > 0 {
		merged := &Scenario{
			InitialWindows: make(map[string][]InitialWindowState),
		}
		if sc != nil {
			*merged = *sc
			merged.InitialWindows = make(map[string][]InitialWindowState, len(sc.InitialWindows)+len(injectedWindows))
			for k, v := range sc.InitialWindows {
				merged.InitialWindows[k] = append([]InitialWindowState(nil), v...)
			}
		}
		for k, v := range injectedWindows {
			merged.InitialWindows[k] = append([]InitialWindowState(nil), v...)
		}
		quotaScenario = merged
	}

	// Build peak slowdown fault window if requested via --peak-slowdown.
	var faults []FaultRule
	if sc != nil {
		faults = append(faults, sc.Faults...)
	}
	if peakSlowdown > 1.0 {
		peakStart, peakEnd := findPeakHour(trace, start, end)
		faults = append(faults, FaultRule{
			Plan:           "*",
			Model:          "*",
			Start:          peakStart,
			End:            peakEnd,
			SlowdownFactor: peakSlowdown,
		})
		notes = append(notes, fmt.Sprintf("applied peak slowdown factor %.2fx during [%s, %s)",
			peakSlowdown, peakStart.Format(time.RFC3339), peakEnd.Format(time.RFC3339)))
	}

	vLedger := &ledger.Store{Calibrator: ledger.NewCalibrator()}
	vWinLedger := newSimLedger(snap)

	clock := newVirtualClock(start)
	sessions := router.NewSessionCacheStore(0)
	health := router.NewHealthStore()
	quotas := newSimQuotaTracker(snap, start, quotaScenario)

	// Production router with virtual clock & nil Secrets so credentials are never read.
	rtr := router.New(nil, sessions, health, vLedger)
	rtr.WindowUsage = vWinLedger
	rtr.Now = clock.Now
	rtr.Quotas = quotas

	inFlightPQ := &completionHeap{}
	heap.Init(inFlightPQ)

	drainCompletions := func(upTo time.Time) {
		for inFlightPQ.Len() > 0 && !(*inFlightPQ)[0].doneAt.After(upTo) {
			comp := heap.Pop(inFlightPQ).(completionEvent)
			clock.Set(comp.doneAt)
			quotas.Advance(comp.doneAt)
			health.ReleaseInFlight(comp.planID)
			health.RecordAttemptWithEpoch(comp.planID, comp.model, router.AttemptMetrics{
				Failed:            comp.failed,
				LatencyMs:         comp.totalMs,
				TTFTMs:            comp.ttftMs,
				GenMs:             comp.genMs,
				OutputTokens:      comp.outputTokens,
				ReasoningTokens:   comp.reasoningTokens,
				ReasoningStreamed: comp.reasoningStreamed,
				Protocol:          comp.protocol,
			}, comp.doneAt)
			if !comp.failed {
				health.ResetKeyBackoff(comp.planID, comp.credRef)
				if vLedger.Calibrator != nil {
					vLedger.Calibrator.NoteSuccess(comp.planID)
				}
				if comp.cacheKey != "" {
					var warm int64
					if comp.allowsCache {
						warm = comp.warmPrefixTokens
					}
					sessions.Update(router.SessionCacheEntry{
						SessionKey:          comp.cacheKey,
						LastPlan:            comp.planID,
						LastModel:           comp.model,
						LastProtocol:        comp.protocol,
						LastCredentialRef:   comp.credRef,
						WarmPrefixTokens:    warm,
						LastInputTokens:     comp.realInputTokens,
						LastEstimatedTokens: comp.estInputTokens,
						LastSuccessAt:       comp.doneAt,
					})
				}
			}
		}
	}

	type rpKey struct{ route, plan string }
	rpStats := make(map[rpKey]*RoutePlanCell)
	rtStats := make(map[string]*RouteAvailabilityMetric)
	faultCounters := make(map[int]int)
	var fgLat, bgLat, allLat latencyAccum

	ensureRoute := func(rt *config.Route) *RouteAvailabilityMetric {
		id := "_unmatched"
		pri := 0
		if rt != nil {
			id = rt.ID
			pri = rt.Priority
		}
		m := rtStats[id]
		if m == nil {
			m = &RouteAvailabilityMetric{RouteID: id, Priority: pri}
			rtStats[id] = m
		}
		return m
	}

	var (
		totalReqs, succeededReqs, sim502s, rate429s, otherErrs, retries int
		historicalUnmatched                                             int
		emergencyReqs                                                   int
		meteredReqs                                                     int
		meteredUSD, totalUSD                                            float64
		floorBreaches                                                   int
		hotCacheEligible, hotCacheBreaks                                int
		unpricedPlans                                                   = make(map[string]bool)
	)

	for _, ev := range trace {
		if ev.HistoricalUnmatched {
			historicalUnmatched++
			hm := rtStats[historicalUnmatchedRoute]
			if hm == nil {
				hm = &RouteAvailabilityMetric{RouteID: historicalUnmatchedRoute, Priority: 0}
				rtStats[historicalUnmatchedRoute] = hm
			}
			hm.Requests++
			hm.OtherErrors++
			continue
		}
		drainCompletions(ev.Timestamp)
		clock.Set(ev.Timestamp)
		quotas.Advance(ev.Timestamp)
		totalReqs++

		sig := router.Signals{
			Profile:              ev.Profile,
			Protocol:             ev.Protocol,
			Family:               ev.Family,
			RequestedModel:       ev.RequestedModel,
			Urgency:              ev.Urgency,
			SessionKey:           ev.SessionKey,
			TurnPhase:            ev.TurnPhase,
			MessageCount:         ev.MessageCount,
			EstimatedInputTokens: ev.EstimatedInputTokens,
			NeedTools:            ev.NeedTools,
			NeedVision:           ev.NeedVision,
			NeedThinking:         ev.NeedThinking,
			NeedStructuredOutput: ev.NeedStructuredOutput,
			NeedWebSearch:        ev.NeedWebSearch,
		}
		if sig.Urgency == "" {
			sig.Urgency = router.UrgencyForeground
		}
		if sig.Family == "" {
			sig.Family = config.ProtocolFamily(sig.Protocol)
		}
		if sig.MessageCount <= 0 {
			if sig.TurnPhase == router.PhaseColdStart {
				sig.MessageCount = 1
			} else {
				sig.MessageCount = 2
			}
		}

		// Snapshot warm cache eligibility before Select mutates/reads nothing.
		cacheKey := sig.CacheSessionKey()
		warm, hasWarm := sessions.Get(cacheKey)
		warmEligible := false
		if hasWarm && warm.WarmPrefixTokens > 0 {
			ttl := config.DefaultCacheTTL
			if wp := snap.Plans[warm.LastPlan]; wp != nil {
				if wms := wp.Models[warm.LastModel]; wms != nil {
					ttl = wms.EffectiveCacheTTL(wp)
				} else {
					ttl = wp.Cache.TTLDuration()
				}
			}
			if ev.Timestamp.Sub(warm.LastSuccessAt) < ttl {
				warmEligible = true
			}
		}

		sel, selErr := rtr.Select(ctx, snap, sig)
		var rt *config.Route
		if sel != nil {
			rt = sel.Route
		}
		rm := ensureRoute(rt)
		rm.Requests++

		if selErr != nil || sel == nil || len(sel.Candidates) == 0 {
			if _, isRL := selErr.(*router.RateLimitError); isRL {
				rate429s++
				rm.Failed429++
			} else if _, isCtx := selErr.(*router.ContextWindowError); isCtx {
				otherErrs++
				rm.OtherErrors++
			} else {
				sim502s++
				rm.Failed502++
			}
			continue
		}

		maxAttempts := rt.Policy.EffectiveMaxAttempts()
		if maxAttempts <= 0 || maxAttempts > len(sel.Candidates) {
			maxAttempts = len(sel.Candidates)
		}

		dispatched := false
		all429 := true
		attemptIdx := 0

		for i := 0; i < maxAttempts; i++ {
			cand := sel.Candidates[i]
			if i > 0 {
				retries++
			}
			attemptIdx = i

			if status, body, hit := matchFault(faults, faultCounters, cand.Plan.ID, cand.Target.Model, ev.Timestamp); hit {
				fc := executor.ClassifyHTTPFailure(status, []byte(body), http.Header{}, cand.Plan.ID, health, cand.CredentialRef)
				applySimCooldown(health, vLedger, cand, fc, ev.Timestamp)
				health.RecordAttemptWithEpoch(cand.Plan.ID, cand.Target.Model, router.AttemptMetrics{
					Failed: true, LatencyMs: 120,
				}, ev.Timestamp)
				_ = vWinLedger.Record(ledger.UsageEntry{
					Timestamp:  ev.Timestamp,
					PlanID:     cand.Plan.ID,
					Model:      cand.Target.Model,
					Protocol:   cand.EndpointProto,
					RouteID:    rt.ID,
					SessionKey: ev.SessionKey,
					Status:     status,
					ErrorKind:  fc.Kind,
					DurationMs: 120,
					IsRetry:    i > 0,
				})
				if status != http.StatusTooManyRequests {
					all429 = false
				}
				continue
			}

			// Attempt succeeded on cand.
			dispatched = true
			if warmEligible {
				hotCacheEligible++
				if cand.Plan.ID != warm.LastPlan || cand.Target.Model != warm.LastModel {
					hotCacheBreaks++
				}
			}
			if cand.Nav != nil && cand.Nav.ReservedOverflow {
				floorBreaches++
				rm.FloorBreaches++
			}
			if cand.Target.IsFallback() || (cand.Plan.Billing != nil && cand.Plan.Billing.IsMetered()) {
				emergencyReqs++
			}

			prof := cal.Resolve(cand.Plan.ID, cand.Target.Model, cand.ModelSpec)
			slowdown := slowdownFactor(faults, cand.Plan.ID, cand.Target.Model, ev.Timestamp)
			baseTokS := prof.TokPerSec / slowdown
			baseTTFTMs := prof.TTFTMs * slowdown
			if baseTokS < 1 {
				baseTokS = 1
			}

			// Queueing and concurrency degradation derived from live InFlight.
			inFlight := health.InFlight(cand.Plan.ID)
			lane := cand.Plan.Limits.Concurrency
			if lane <= 0 {
				lane = defaultLaneConcurrency
			}
			load := float64(inFlight) / float64(lane)
			effTTFTMs := baseTTFTMs * (1.0 + 0.4*load*load)
			excessLoad := math.Max(0, load-0.5)
			effTokS := baseTokS / (1.0 + 0.15*excessLoad)
			if effTokS < 1 {
				effTokS = 1
			}

			genTokens := ledger.GenSpeedTokens(cand.EndpointProto, ev.OutputTokens, ev.ReasoningTokens, ev.ReasoningStreamed)
			var genMs float64
			if genTokens > 0 {
				genMs = float64(genTokens) * 1000.0 / effTokS
			}
			activeMs := effTTFTMs + genMs
			activeDur := time.Duration(math.Round(activeMs)) * time.Millisecond
			if activeDur < time.Millisecond {
				activeDur = time.Millisecond
			}
			doneAt := ev.Timestamp.Add(activeDur)

			health.AcquireInFlight(cand.Plan.ID)

			usage := shared.TokenUsage{
				InputTokens:      ev.InputTokens,
				OutputTokens:     ev.OutputTokens,
				CacheReadTokens:  ev.CacheReadTokens,
				CacheWriteTokens: ev.CacheWriteTokens,
				ReasoningTokens:  ev.ReasoningTokens,
			}
			if usage.InputTokens <= 0 && usage.CacheReadTokens <= 0 {
				usage.InputTokens = int64(ev.EstimatedInputTokens)
			}
			totalToks := usage.Total()
			if config.ConfiguredModelPricing(cand.ModelSpec, cand.Plan) == nil {
				unpricedPlans[cand.Plan.ID] = true
			}
			usd := config.ResolveModelPricing(cand.ModelSpec, cand.Plan).Cost(usage)
			totalUSD += usd
			if cand.Plan.Billing != nil && cand.Plan.Billing.IsMetered() {
				meteredReqs++
				meteredUSD += usd
			}

			_ = vWinLedger.Record(ledger.UsageEntry{
				Timestamp:         ev.Timestamp,
				PlanID:            cand.Plan.ID,
				Model:             cand.Target.Model,
				Protocol:          cand.EndpointProto,
				RouteID:           rt.ID,
				SessionKey:        ev.SessionKey,
				Status:            http.StatusOK,
				InputTokens:       usage.InputTokens,
				OutputTokens:      usage.OutputTokens,
				CacheReadTokens:   usage.CacheReadTokens,
				CacheWriteTokens:  usage.CacheWriteTokens,
				ReasoningTokens:   usage.ReasoningTokens,
				TotalTokens:       totalToks,
				TTFTMs:            int64(math.Round(effTTFTMs)),
				DurationMs:        int64(math.Round(activeMs)),
				GenMs:             int64(math.Round(genMs)),
				IsRetry:           attemptIdx > 0,
				ReasoningStreamed: ev.ReasoningStreamed,
			})
			quotas.Deduct(cand.Plan.ID, totalToks, usd)

			// Schedule completion so ReleaseInFlight and EWMA updates occur at doneAt.
			warmPrefix := usage.CacheReadTokens + usage.CacheWriteTokens
			if warmPrefix == 0 && cand.ModelSpec.AllowsPromptCache() && usage.InputTokens > 0 {
				warmPrefix = usage.InputTokens / 2
			}
			heap.Push(inFlightPQ, completionEvent{
				doneAt:            doneAt,
				planID:            cand.Plan.ID,
				model:             cand.Target.Model,
				credRef:           cand.CredentialRef,
				protocol:          cand.EndpointProto,
				cacheKey:          cacheKey,
				allowsCache:       cand.ModelSpec.AllowsPromptCache(),
				warmPrefixTokens:  warmPrefix,
				realInputTokens:   usage.InputTokens + usage.CacheReadTokens + usage.CacheWriteTokens,
				estInputTokens:    int64(sig.EstimateInputTokens(cand.Target.Model)),
				outputTokens:      usage.OutputTokens,
				reasoningTokens:   usage.ReasoningTokens,
				reasoningStreamed: ev.ReasoningStreamed,
				ttftMs:            int64(math.Round(effTTFTMs)),
				genMs:             int64(math.Round(genMs)),
				totalMs:           int64(math.Round(activeMs)),
			})

			key := rpKey{route: rt.ID, plan: cand.Plan.ID}
			cell := rpStats[key]
			if cell == nil {
				cell = &RoutePlanCell{Route: rt.ID, Plan: cand.Plan.ID}
				rpStats[key] = cell
			}
			cell.Requests++
			cell.Tokens += totalToks
			cell.USD += usd

			allLat.add(effTTFTMs, activeMs, genTokens, int64(math.Round(genMs)))
			if sig.Urgency == router.UrgencyBackground {
				bgLat.add(effTTFTMs, activeMs, genTokens, int64(math.Round(genMs)))
			} else {
				fgLat.add(effTTFTMs, activeMs, genTokens, int64(math.Round(genMs)))
			}

			succeededReqs++
			rm.Succeeded++
			break
		}

		if !dispatched {
			if all429 {
				rate429s++
				rm.Failed429++
			} else {
				sim502s++
				rm.Failed502++
			}
		}
	}

	// Drain remaining in-flight completions so end time captures tail work.
	drainEnd := end
	for inFlightPQ.Len() > 0 {
		comp := heap.Pop(inFlightPQ).(completionEvent)
		if comp.doneAt.After(drainEnd) {
			drainEnd = comp.doneAt
		}
		clock.Set(comp.doneAt)
		quotas.Advance(comp.doneAt)
		health.ReleaseInFlight(comp.planID)
		health.RecordAttemptWithEpoch(comp.planID, comp.model, router.AttemptMetrics{
			Failed:            comp.failed,
			LatencyMs:         comp.totalMs,
			TTFTMs:            comp.ttftMs,
			GenMs:             comp.genMs,
			OutputTokens:      comp.outputTokens,
			ReasoningTokens:   comp.reasoningTokens,
			ReasoningStreamed: comp.reasoningStreamed,
			Protocol:          comp.protocol,
		}, comp.doneAt)
	}
	wastePct, expOutcomes := quotas.Finalize(drainEnd)

	// Build route x plan matrix sorted by route, then descending requests.
	matrix := make([]RoutePlanCell, 0, len(rpStats))
	for _, c := range rpStats {
		c.USD = round2(c.USD)
		if rm := rtStats[c.Route]; rm != nil && rm.Requests > 0 {
			c.SharePct = round2(float64(c.Requests) * 100.0 / float64(rm.Requests))
		}
		matrix = append(matrix, *c)
	}
	sort.Slice(matrix, func(i, j int) bool {
		if matrix[i].Route != matrix[j].Route {
			return matrix[i].Route < matrix[j].Route
		}
		if matrix[i].Requests != matrix[j].Requests {
			return matrix[i].Requests > matrix[j].Requests
		}
		return matrix[i].Plan < matrix[j].Plan
	})

	avail := make([]RouteAvailabilityMetric, 0, len(rtStats))
	for _, m := range rtStats {
		if m.Requests > 0 {
			m.AvailabilityPct = round2(float64(m.Succeeded) * 100.0 / float64(m.Requests))
		}
		avail = append(avail, *m)
	}
	sort.Slice(avail, func(i, j int) bool {
		if avail[i].Priority != avail[j].Priority {
			return avail[i].Priority < avail[j].Priority
		}
		return avail[i].RouteID < avail[j].RouteID
	})

	var hotBreakPct float64
	if hotCacheEligible > 0 {
		hotBreakPct = round2(float64(hotCacheBreaks) * 100.0 / float64(hotCacheEligible))
	}
	var meteredSharePct float64
	if succeededReqs > 0 {
		meteredSharePct = round2(float64(meteredReqs) * 100.0 / float64(succeededReqs))
	}

	if len(unpricedPlans) > 0 {
		ids := make([]string, 0, len(unpricedPlans))
		for id := range unpricedPlans {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		notes = append(notes, fmt.Sprintf("plans without explicit pricing used tier reference rates: %v", ids))
	}
	if historicalUnmatched > 0 {
		notes = append(notes, fmt.Sprintf("separated %d historical unmatched 403 rows into %s bucket", historicalUnmatched, historicalUnmatchedRoute))
	}
	quotaBounds := computePlanQuotaBounds(snap, quotas, boundNotes)

	return &Scorecard{
		ConfigDir:                 configDir,
		Source:                    source,
		Window:                    windowLabel,
		Since:                     start,
		Until:                     end,
		TotalRequests:             totalReqs,
		SucceededRequests:         succeededReqs,
		Simulated502s:             sim502s,
		RateLimited429s:           rate429s,
		OtherErrors:               otherErrs,
		HistoricalUnmatched:       historicalUnmatched,
		Retries:                   retries,
		EmergencyFallbackRequests: emergencyReqs,
		RoutePlanMatrix:           matrix,
		SpeedLatency: SpeedLatencyReport{
			Foreground: fgLat.summary(),
			Background: bgLat.summary(),
			Overall:    allLat.summary(),
		},
		PayPerTokenLeakageUSD:     round2(meteredUSD),
		PayPerTokenRequests:       meteredReqs,
		PayPerTokenSharePct:       meteredSharePct,
		TotalEstimatedUSD:         round2(totalUSD),
		RouteAvailability:         avail,
		FloorBreaches:             floorBreaches,
		HotCacheEligible:          hotCacheEligible,
		HotCacheBreaks:            hotCacheBreaks,
		HotCacheBreakRatePct:      hotBreakPct,
		ExpiringQuotaWasteRatePct: wastePct,
		ExpiringWindows:           expOutcomes,
		PlanQuotaBounds:           quotaBounds,
		SpeedProfiles:             cal.Entries(snap),
		Notes:                     notes,
	}, nil
}

func matchFault(faults []FaultRule, counters map[int]int, planID, model string, now time.Time) (status int, body string, hit bool) {
	for i, f := range faults {
		if f.Status == 0 {
			continue
		}
		if f.Plan != "*" && f.Plan != planID {
			continue
		}
		if f.Model != "" && f.Model != "*" && f.Model != model {
			continue
		}
		if now.Before(f.Start) || !now.Before(f.End) {
			continue
		}
		counters[i]++
		if f.EveryN > 1 && counters[i]%f.EveryN != 0 {
			continue
		}
		return f.Status, f.Body, true
	}
	return 0, "", false
}

func slowdownFactor(faults []FaultRule, planID, model string, now time.Time) float64 {
	factor := 1.0
	for _, f := range faults {
		if f.SlowdownFactor <= 1.0 {
			continue
		}
		if f.Plan != "*" && f.Plan != planID {
			continue
		}
		if f.Model != "" && f.Model != "*" && f.Model != model {
			continue
		}
		if now.Before(f.Start) || !now.Before(f.End) {
			continue
		}
		if f.SlowdownFactor > factor {
			factor = f.SlowdownFactor
		}
	}
	return factor
}

func applySimCooldown(health *router.HealthStore, ldg *ledger.Store, cand router.Candidate, fc executor.FailureClass, now time.Time) {
	if health != nil {
		switch fc.CooldownScope {
		case "quota":
			health.BlockExhaustedQuota(cand.Plan.ID, cand.CredentialRef, fc.Summary)
		case "key":
			health.EnterKeyCooldownWithReason(cand.Plan.ID, cand.CredentialRef, fc.Summary, fc.CooldownDur, now)
		case "key_model":
			health.EnterKeyModelCooldown(cand.Plan.ID, cand.CredentialRef, cand.Target.Model, fc.Summary, fc.CooldownDur, now)
		case "plan":
			health.EnterPlanCooldown(cand.Plan.ID, "plan", fc.Summary, fc.CooldownDur, now)
		case "model":
			health.EnterModelCooldown(cand.Plan.ID, cand.Target.Model, fc.Summary, fc.CooldownDur, now)
		}
	}
	if ldg != nil && ldg.Calibrator != nil && fc.Kind == executor.ErrKindRateLimit {
		ldg.Calibrator.NoteRateLimit(cand.Plan.ID, now)
	}
}

func findPeakHour(events []Event, start, end time.Time) (time.Time, time.Time) {
	if end.Sub(start) <= time.Hour {
		return start, end
	}
	buckets := make(map[int64]int)
	var bestBucket int64
	bestCount := -1
	for _, e := range events {
		b := e.Timestamp.UTC().Truncate(time.Hour).Unix()
		buckets[b]++
		if buckets[b] > bestCount || (buckets[b] == bestCount && b < bestBucket) {
			bestCount = buckets[b]
			bestBucket = b
		}
	}
	ps := time.Unix(bestBucket, 0).UTC()
	return ps, ps.Add(time.Hour)
}

func computeCompareDelta(base, cand Scorecard) CompareDelta {
	type rpKey struct{ route, plan string }
	bMap := make(map[rpKey]RoutePlanCell)
	cMap := make(map[rpKey]RoutePlanCell)
	keys := make(map[rpKey]bool)
	for _, cell := range base.RoutePlanMatrix {
		k := rpKey{cell.Route, cell.Plan}
		bMap[k] = cell
		keys[k] = true
	}
	for _, cell := range cand.RoutePlanMatrix {
		k := rpKey{cell.Route, cell.Plan}
		cMap[k] = cell
		keys[k] = true
	}
	deltas := make([]RoutePlanDelta, 0, len(keys))
	for k := range keys {
		b := bMap[k]
		c := cMap[k]
		deltas = append(deltas, RoutePlanDelta{
			Route:             k.route,
			Plan:              k.plan,
			BaselineRequests:  b.Requests,
			CandidateRequests: c.Requests,
			DeltaRequests:     c.Requests - b.Requests,
			BaselineSharePct:  b.SharePct,
			CandidateSharePct: c.SharePct,
			DeltaSharePct:     round2(c.SharePct - b.SharePct),
		})
	}
	sort.Slice(deltas, func(i, j int) bool {
		if deltas[i].Route != deltas[j].Route {
			return deltas[i].Route < deltas[j].Route
		}
		return deltas[i].Plan < deltas[j].Plan
	})
	return CompareDelta{
		FGTokPerSecDelta:          round2(cand.SpeedLatency.Foreground.EffectiveTokPerSec - base.SpeedLatency.Foreground.EffectiveTokPerSec),
		FGLatencyP50DeltaMs:       round2(cand.SpeedLatency.Foreground.LatencyP50Ms - base.SpeedLatency.Foreground.LatencyP50Ms),
		FGLatencyP90DeltaMs:       round2(cand.SpeedLatency.Foreground.LatencyP90Ms - base.SpeedLatency.Foreground.LatencyP90Ms),
		FGTTFTP50DeltaMs:          round2(cand.SpeedLatency.Foreground.TTFTP50Ms - base.SpeedLatency.Foreground.TTFTP50Ms),
		BGTokPerSecDelta:          round2(cand.SpeedLatency.Background.EffectiveTokPerSec - base.SpeedLatency.Background.EffectiveTokPerSec),
		BGLatencyP50DeltaMs:       round2(cand.SpeedLatency.Background.LatencyP50Ms - base.SpeedLatency.Background.LatencyP50Ms),
		PayPerTokenLeakageUSD:     round2(cand.PayPerTokenLeakageUSD - base.PayPerTokenLeakageUSD),
		PayPerTokenSharePctDelta:  round2(cand.PayPerTokenSharePct - base.PayPerTokenSharePct),
		Simulated502Delta:         cand.Simulated502s - base.Simulated502s,
		RateLimited429Delta:       cand.RateLimited429s - base.RateLimited429s,
		FloorBreachesDelta:        cand.FloorBreaches - base.FloorBreaches,
		HotCacheBreakRatePctDelta: round2(cand.HotCacheBreakRatePct - base.HotCacheBreakRatePct),
		ExpiringWastePctDelta:     round2(cand.ExpiringQuotaWasteRatePct - base.ExpiringQuotaWasteRatePct),
		RoutePlanDeltas:           deltas,
	}
}
