// Package ledger persists gateway accounting rows in ~/.crabbro/gateway/usage.db
// and calibrates plan quota visibility from upstream rate-limit headers and AIMD feedback.
package ledger

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"github.com/lidessen/crabbro/internal/gateway/protocol"
	"github.com/lidessen/crabbro/internal/shared"
)

// RouterPlanID is the sentinel plan_id recorded in gateway_usage for
// router-stage rejections that never dispatched to an upstream plan.
// WindowTotals queries by real plan ID so these rows never inflate plan quotas.
const RouterPlanID = "_router"

// UsageEntry records one completed or attempted gateway exchange in usage.db.
type UsageEntry struct {
	Timestamp        time.Time
	PlanID           string
	Model            string
	Protocol         string
	RouteID          string
	SessionKey       string
	ClientID         string
	Status           int
	ErrorKind        string
	InputTokens      int64
	OutputTokens     int64
	CacheReadTokens  int64
	CacheWriteTokens int64
	ReasoningTokens  int64
	TotalTokens      int64
	TTFTMs           int64
	DurationMs       int64
	GenMs            int64
	IsRetry          bool
	// ReasoningStreamed records whether a thinking/reasoning delta was
	// observed in the downstream stream (see GenSpeedTokens). Legacy rows
	// predating the column default to true, preserving their prior full-token
	// speed numerator.
	ReasoningStreamed bool
}

// Store is the dedicated SQLite quota & usage ledger (~/.crabbro/gateway/usage.db).
type Store struct {
	db         *sql.DB
	Path       string
	Retention  time.Duration
	Calibrator *Calibrator
}

// Open opens or initializes usage.db at path.
func Open(path string, retention time.Duration) (*Store, error) {
	if path == "" {
		return nil, fmt.Errorf("usage ledger path is required")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	if retention <= 0 {
		retention = shared.DefaultGatewayUsageRetention
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`PRAGMA journal_mode=WAL; PRAGMA busy_timeout=5000;`); err != nil {
		db.Close()
		return nil, err
	}
	s := &Store{
		db:         db,
		Path:       path,
		Retention:  retention,
		Calibrator: NewCalibrator(),
	}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, err
	}
	_, _ = s.Prune()
	return s, nil
}

// OpenInMemory initializes an isolated in-memory usage ledger with the full
// schema and no filesystem side effects or automatic pruning.
func OpenInMemory() (*Store, error) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	db.SetConnMaxLifetime(0)
	db.SetConnMaxIdleTime(0)
	s := &Store{
		db:         db,
		Path:       ":memory:",
		Calibrator: NewCalibrator(),
	}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

// OpenReadOnly opens an existing usage.db without creating directories,
// migrating schema, or pruning historical rows.
func OpenReadOnly(path string) (*Store, error) {
	if strings.TrimSpace(path) == "" {
		return nil, fmt.Errorf("usage ledger path is required")
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(abs); err != nil {
		return nil, err
	}
	u := url.URL{Scheme: "file", Path: filepath.ToSlash(abs)}
	q := u.Query()
	q.Set("mode", "ro")
	u.RawQuery = q.Encode()
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`PRAGMA query_only=ON; PRAGMA busy_timeout=5000;`); err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db: db, Path: abs}, nil
}

func (s *Store) migrate() error {
	_, err := s.db.Exec(`
CREATE TABLE IF NOT EXISTS gateway_usage (
  id                 INTEGER PRIMARY KEY AUTOINCREMENT,
  ts                 INTEGER NOT NULL,
  plan_id            TEXT NOT NULL,
  model              TEXT NOT NULL,
  protocol           TEXT NOT NULL,
  route_id           TEXT NOT NULL,
  session_key        TEXT NOT NULL,
  client_id          TEXT NOT NULL DEFAULT '',
  status             INTEGER NOT NULL,
  error_kind         TEXT NOT NULL DEFAULT '',
  input_tokens       INTEGER NOT NULL DEFAULT 0,
  output_tokens      INTEGER NOT NULL DEFAULT 0,
  cache_read_tokens  INTEGER NOT NULL DEFAULT 0,
  cache_write_tokens INTEGER NOT NULL DEFAULT 0,
  reasoning_tokens   INTEGER NOT NULL DEFAULT 0,
  total_tokens       INTEGER NOT NULL DEFAULT 0,
  ttft_ms            INTEGER NOT NULL DEFAULT 0,
  duration_ms        INTEGER NOT NULL DEFAULT 0,
  gen_ms             INTEGER NOT NULL DEFAULT 0,
  is_retry           INTEGER NOT NULL DEFAULT 0,
  reasoning_streamed INTEGER NOT NULL DEFAULT 1
);
CREATE INDEX IF NOT EXISTS idx_gw_usage_plan_ts ON gateway_usage(plan_id, ts);
CREATE INDEX IF NOT EXISTS idx_gw_usage_ts ON gateway_usage(ts);
` + resetHistorySchema + policyUsageSchema + gatewayTokensSchema)
	if err != nil {
		return err
	}
	rows, err := s.db.Query(`PRAGMA table_info(gateway_usage)`)
	if err != nil {
		return err
	}
	hasRetry, hasGen, hasClient, hasReasoningStreamed := false, false, false, false
	for rows.Next() {
		var cid, notNull, primaryKey int
		var name, columnType string
		var defaultValue any
		if err := rows.Scan(&cid, &name, &columnType, &notNull, &defaultValue, &primaryKey); err != nil {
			rows.Close()
			return err
		}
		hasRetry = hasRetry || name == "is_retry"
		hasGen = hasGen || name == "gen_ms"
		hasClient = hasClient || name == "client_id"
		hasReasoningStreamed = hasReasoningStreamed || name == "reasoning_streamed"
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	if !hasRetry {
		if _, err = s.db.Exec(`ALTER TABLE gateway_usage ADD COLUMN is_retry INTEGER NOT NULL DEFAULT 0`); err != nil {
			return err
		}
	}
	if !hasGen {
		if _, err = s.db.Exec(`ALTER TABLE gateway_usage ADD COLUMN gen_ms INTEGER NOT NULL DEFAULT 0`); err != nil {
			return err
		}
	}
	if !hasClient {
		if _, err = s.db.Exec(`ALTER TABLE gateway_usage ADD COLUMN client_id TEXT NOT NULL DEFAULT ''`); err != nil {
			return err
		}
	}
	if !hasReasoningStreamed {
		// Legacy rows keep their pre-column accounting, where throughput used
		// the full generated token count.
		if _, err = s.db.Exec(`ALTER TABLE gateway_usage ADD COLUMN reasoning_streamed INTEGER NOT NULL DEFAULT 1`); err != nil {
			return err
		}
	}
	_, err = s.db.Exec(`CREATE INDEX IF NOT EXISTS idx_gw_usage_client_ts ON gateway_usage(client_id, ts)`)
	return err
}

// Close closes the SQLite database.
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

// Record inserts one accounting row into gateway_usage.
func (s *Store) Record(e UsageEntry) error {
	if s == nil || s.db == nil {
		return nil
	}
	if e.Timestamp.IsZero() {
		e.Timestamp = time.Now().UTC()
	}
	e.TotalTokens = TotalTokensForProtocol(e)
	ts := e.Timestamp.UTC().UnixMilli()
	_, err := s.db.Exec(`
INSERT INTO gateway_usage (
  ts, plan_id, model, protocol, route_id, session_key, client_id, status, error_kind,
  input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, reasoning_tokens, total_tokens,
  ttft_ms, duration_ms, gen_ms, is_retry, reasoning_streamed
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		ts, e.PlanID, e.Model, e.Protocol, e.RouteID, e.SessionKey, e.ClientID, e.Status, e.ErrorKind,
		e.InputTokens, e.OutputTokens, e.CacheReadTokens, e.CacheWriteTokens, e.ReasoningTokens, e.TotalTokens,
		e.TTFTMs, e.DurationMs, e.GenMs, e.IsRetry, e.ReasoningStreamed,
	)
	return err
}

// TotalTokensForProtocol returns the protocol-normalized total token count for e.
func TotalTokensForProtocol(e UsageEntry) int64 {
	base := e.InputTokens + e.OutputTokens + e.CacheReadTokens + e.CacheWriteTokens
	switch e.Protocol {
	case protocol.ProtocolOpenAIChat, protocol.ProtocolOpenAIResponses:
		// OpenAI reports reasoning_tokens as a subset of output_tokens; avoid double counting.
		if base > 0 || e.ReasoningTokens > 0 {
			return base
		}
		return e.TotalTokens
	case protocol.ProtocolGemini:
		// Gemini reports thoughtsTokenCount separately from candidatesTokenCount.
		if base > 0 || e.ReasoningTokens > 0 {
			return base + e.ReasoningTokens
		}
		return e.TotalTokens
	default:
		if e.TotalTokens == 0 {
			return base + e.ReasoningTokens
		}
		return e.TotalTokens
	}
}

// WindowTotals returns upstream attempts and tokens for planID since the given timestamp.
func (s *Store) WindowTotals(planID string, since time.Time) (requests int64, tokens int64, err error) {
	if s == nil || s.db == nil {
		return 0, 0, nil
	}
	err = s.db.QueryRow(`
SELECT COUNT(*), COALESCE(SUM(total_tokens), 0)
FROM gateway_usage
WHERE plan_id = ? AND ts >= ?`,
		planID, since.UTC().UnixMilli(),
	).Scan(&requests, &tokens)
	return requests, tokens, err
}

// WindowTokenUsageByModel returns per-model summed token breakdowns for planID
// since the given timestamp so local USD budget windows can price each model.
func (s *Store) WindowTokenUsageByModel(planID string, since time.Time) (map[string]shared.TokenUsage, error) {
	if s == nil || s.db == nil {
		return nil, nil
	}
	rows, err := s.db.Query(`
SELECT model,
       COALESCE(SUM(input_tokens), 0),
       COALESCE(SUM(output_tokens), 0),
       COALESCE(SUM(cache_read_tokens), 0),
       COALESCE(SUM(cache_write_tokens), 0),
       COALESCE(SUM(reasoning_tokens), 0)
FROM gateway_usage
WHERE plan_id = ? AND ts >= ?
GROUP BY model`,
		planID, since.UTC().UnixMilli(),
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	byModel := make(map[string]shared.TokenUsage)
	for rows.Next() {
		var model string
		var u shared.TokenUsage
		if err := rows.Scan(&model, &u.InputTokens, &u.OutputTokens, &u.CacheReadTokens, &u.CacheWriteTokens, &u.ReasoningTokens); err != nil {
			return nil, err
		}
		byModel[model] = u
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return byModel, nil
}

// ErrTrendUnavailable indicates that usage totals succeeded while the optional
// trend bucket query failed.
var ErrTrendUnavailable = errors.New("usage trend unavailable")

// TrendWindow defines the bucket count and width for a supported usage trend window.
type TrendWindow struct {
	Buckets int
	Step    time.Duration
}

// LookupTrendWindow returns the bucket layout for supported usage trend windows.
func LookupTrendWindow(window string) (TrendWindow, bool) {
	switch window {
	case "1h":
		return TrendWindow{Buckets: 60, Step: time.Minute}, true
	case "24h":
		return TrendWindow{Buckets: 48, Step: 30 * time.Minute}, true
	case "7d":
		return TrendWindow{Buckets: 56, Step: 3 * time.Hour}, true
	default:
		return TrendWindow{}, false
	}
}

type rowQueryer interface {
	Query(query string, args ...any) (*sql.Rows, error)
}

type trendQueryFunc func(rowQueryer, TrendWindow, int64, int64, string, string) (*shared.GatewayUsageTrend, error)

// Aggregate summarizes gateway accounting over [since, until] optionally filtered by plan.
func (s *Store) Aggregate(window string, since, until time.Time, planFilter string) (shared.GatewayUsageResponse, error) {
	return s.AggregateFiltered(window, since, until, planFilter, "")
}

// AggregateFiltered summarizes gateway accounting over [since, until] optionally
// filtered by plan and/or client_id.
func (s *Store) AggregateFiltered(window string, since, until time.Time, planFilter, clientFilter string) (shared.GatewayUsageResponse, error) {
	if s == nil || s.db == nil {
		return shared.GatewayUsageResponse{
			Window:  window,
			Since:   since.UTC(),
			Until:   until.UTC(),
			Buckets: []shared.GatewayUsageBucket{},
		}, nil
	}
	return aggregateRows(s.db, window, since, until, false, planFilter, clientFilter)
}

// AggregateWithTrend summarizes gateway accounting over [until-window, until)
// and populates equal-width current and optional previous trend buckets from a
// single SQLite snapshot. If totals succeed but the trend query fails, the
// populated summary is returned with Trend nil and an error wrapping
// ErrTrendUnavailable.
func (s *Store) AggregateWithTrend(window string, until time.Time, planFilter string) (shared.GatewayUsageResponse, error) {
	return s.AggregateWithTrendFiltered(window, until, planFilter, "")
}

// AggregateWithTrendFiltered summarizes gateway accounting with trend buckets
// optionally filtered by plan and/or client_id.
func (s *Store) AggregateWithTrendFiltered(window string, until time.Time, planFilter, clientFilter string) (shared.GatewayUsageResponse, error) {
	spec, ok := LookupTrendWindow(window)
	if !ok {
		return shared.GatewayUsageResponse{}, fmt.Errorf("trend is not supported for window %q", window)
	}
	stepMs := spec.Step.Milliseconds()
	windowMs := int64(spec.Buckets) * stepMs
	endMs := until.UTC().UnixMilli()
	startMs := endMs - windowMs
	since := time.UnixMilli(startMs).UTC()
	end := time.UnixMilli(endMs).UTC()

	resp := shared.GatewayUsageResponse{
		Window:  window,
		Since:   since,
		Until:   end,
		Buckets: []shared.GatewayUsageBucket{},
	}
	if s == nil || s.db == nil {
		return resp, nil
	}

	tx, err := s.db.Begin()
	if err != nil {
		return resp, err
	}
	defer tx.Rollback()

	return aggregateWithTrend(tx, spec, window, since, end, planFilter, clientFilter, queryTrend)
}

func aggregateWithTrend(q rowQueryer, spec TrendWindow, window string, since, end time.Time, planFilter, clientFilter string, trendFn trendQueryFunc) (shared.GatewayUsageResponse, error) {
	resp, err := aggregateRows(q, window, since, end, true, planFilter, clientFilter)
	if err != nil {
		return resp, err
	}
	trend, err := trendFn(q, spec, since.UTC().UnixMilli(), end.UTC().UnixMilli(), planFilter, clientFilter)
	if err != nil {
		resp.Trend = nil
		return resp, fmt.Errorf("%w: %w", ErrTrendUnavailable, err)
	}
	resp.Trend = trend
	return resp, nil
}

func queryTrend(q rowQueryer, spec TrendWindow, startMs, endMs int64, planFilter, clientFilter string) (*shared.GatewayUsageTrend, error) {
	stepMs := spec.Step.Milliseconds()
	windowMs := int64(spec.Buckets) * stepMs
	prevStartMs := startMs - windowMs
	totalBuckets := spec.Buckets * 2

	query := `
SELECT
  CAST((ts - ?) / ? AS INTEGER) AS bucket_idx,
  SUM(CASE WHEN is_retry = 0 THEN 1 ELSE 0 END),
  SUM(CASE WHEN is_retry != 0 THEN 1 ELSE 0 END),
  SUM(CASE WHEN status >= 400 OR error_kind != '' THEN 1 ELSE 0 END),
  COALESCE(SUM(total_tokens), 0)
FROM gateway_usage
WHERE ts >= ? AND ts < ?`
	args := []any{prevStartMs, stepMs, prevStartMs, endMs}
	if planFilter != "" {
		query += ` AND plan_id = ?`
		args = append(args, planFilter)
	}
	if clientFilter != "" {
		if clientFilter == "unknown" {
			query += ` AND (client_id = '' OR client_id = 'unknown')`
		} else {
			query += ` AND client_id = ?`
			args = append(args, clientFilter)
		}
	}
	query += ` GROUP BY bucket_idx`

	rows, err := q.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	current := make([]shared.GatewayUsagePoint, spec.Buckets)
	previous := make([]shared.GatewayUsagePoint, spec.Buckets)
	hasPrevious := false

	for rows.Next() {
		var idx int
		var pt shared.GatewayUsagePoint
		if err := rows.Scan(&idx, &pt.Requests, &pt.Retries, &pt.Errors, &pt.TotalTokens); err != nil {
			return nil, err
		}
		if idx < 0 || idx >= totalBuckets {
			continue
		}
		if idx < spec.Buckets {
			previous[idx] = pt
			hasPrevious = true
		} else {
			current[idx-spec.Buckets] = pt
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	trend := &shared.GatewayUsageTrend{
		StartMs: startMs,
		StepMs:  stepMs,
		Current: current,
	}
	if hasPrevious {
		trend.Previous = previous
	}
	return trend, nil
}

func aggregateRows(queryer rowQueryer, window string, since, until time.Time, exclusiveUntil bool, planFilter, clientFilter string) (shared.GatewayUsageResponse, error) {
	resp := shared.GatewayUsageResponse{
		Window:  window,
		Since:   since.UTC(),
		Until:   until.UTC(),
		Buckets: []shared.GatewayUsageBucket{},
	}
	if queryer == nil {
		return resp, nil
	}
	upperOp := "<="
	if exclusiveUntil {
		upperOp = "<"
	}
	whereClause := `WHERE ts >= ? AND ts ` + upperOp + ` ?`
	baseArgs := []any{since.UTC().UnixMilli(), until.UTC().UnixMilli()}
	if planFilter != "" {
		whereClause += ` AND plan_id = ?`
		baseArgs = append(baseArgs, planFilter)
	}
	if clientFilter != "" {
		if clientFilter == "unknown" {
			whereClause += ` AND (client_id = '' OR client_id = 'unknown')`
		} else {
			whereClause += ` AND client_id = ?`
			baseArgs = append(baseArgs, clientFilter)
		}
	}
	speedTokens := speedTokensSQL()
	speedEligible := speedEligibleSQL()
	q := `
SELECT
  plan_id,
  model,
	SUM(CASE WHEN is_retry = 0 THEN 1 ELSE 0 END),
	SUM(CASE WHEN is_retry != 0 THEN 1 ELSE 0 END),
  SUM(CASE WHEN status >= 400 OR error_kind != '' THEN 1 ELSE 0 END),
  COALESCE(SUM(input_tokens), 0),
  COALESCE(SUM(output_tokens), 0),
  COALESCE(SUM(cache_read_tokens), 0),
  COALESCE(SUM(cache_write_tokens), 0),
  COALESCE(SUM(reasoning_tokens), 0),
  COALESCE(SUM(total_tokens), 0),
  COALESCE(AVG(NULLIF(ttft_ms, 0)), 0),
  COALESCE(AVG(NULLIF(duration_ms, 0)), 0),
  COUNT(NULLIF(ttft_ms, 0)),
  COUNT(NULLIF(duration_ms, 0)),
  -- Speed numerator follows GenSpeedTokens / SpeedEligible (shared with router).
  COALESCE(SUM(CASE WHEN ` + speedEligible + ` AND status >= 200 AND status < 300 AND error_kind = ''
    THEN ` + speedTokens + ` ELSE 0 END), 0),
  COALESCE(SUM(CASE WHEN ` + speedEligible + ` AND status >= 200 AND status < 300 AND error_kind = ''
    THEN gen_ms ELSE 0 END), 0)
FROM gateway_usage
` + whereClause + ` GROUP BY plan_id, model`

	rows, err := queryer.Query(q, baseArgs...)
	if err != nil {
		return resp, err
	}
	defer rows.Close()

	var sumTTFTWeight, sumDurWeight float64
	var ttftSamples, durationSamples, genTokens, genMillis int64
	for rows.Next() {
		var b shared.GatewayUsageBucket
		var bucketTTFTSamples, bucketDurationSamples, bucketGenTokens, bucketGenMillis int64
		if err := rows.Scan(
			&b.Plan, &b.Model, &b.Requests, &b.Retries, &b.Errors,
			&b.InputTokens, &b.OutputTokens, &b.CacheReadTokens, &b.CacheWriteTokens,
			&b.ReasoningTokens, &b.TotalTokens, &b.AvgTTFTMs, &b.AvgDurationMs, &bucketTTFTSamples, &bucketDurationSamples, &bucketGenTokens, &bucketGenMillis,
		); err != nil {
			return resp, err
		}
		if bucketGenMillis > 0 {
			b.AvgTokensPerSec = float64(bucketGenTokens) * 1000 / float64(bucketGenMillis)
		}
		b.TTFTSamples = bucketTTFTSamples
		b.DurationSamples = bucketDurationSamples
		b.GenTokens = bucketGenTokens
		b.GenMs = bucketGenMillis
		genTokens += bucketGenTokens
		genMillis += bucketGenMillis
		if denom := b.InputTokens + b.CacheReadTokens; denom > 0 {
			b.CacheHitRatio = float64(b.CacheReadTokens) / float64(denom)
		}
		resp.Buckets = append(resp.Buckets, b)
		resp.Totals.Requests += b.Requests
		resp.Totals.Retries += b.Retries
		resp.Totals.Errors += b.Errors
		resp.Totals.InputTokens += b.InputTokens
		resp.Totals.OutputTokens += b.OutputTokens
		resp.Totals.CacheReadTokens += b.CacheReadTokens
		resp.Totals.CacheWriteTokens += b.CacheWriteTokens
		resp.Totals.ReasoningTokens += b.ReasoningTokens
		resp.Totals.TotalTokens += b.TotalTokens
		sumTTFTWeight += b.AvgTTFTMs * float64(bucketTTFTSamples)
		sumDurWeight += b.AvgDurationMs * float64(bucketDurationSamples)
		ttftSamples += bucketTTFTSamples
		durationSamples += bucketDurationSamples
	}
	if err := rows.Err(); err != nil {
		return resp, err
	}
	sort.Slice(resp.Buckets, func(i, j int) bool {
		if resp.Buckets[i].TotalTokens != resp.Buckets[j].TotalTokens {
			return resp.Buckets[i].TotalTokens > resp.Buckets[j].TotalTokens
		}
		if resp.Buckets[i].Plan != resp.Buckets[j].Plan {
			return resp.Buckets[i].Plan < resp.Buckets[j].Plan
		}
		return resp.Buckets[i].Model < resp.Buckets[j].Model
	})
	if genMillis > 0 {
		resp.Totals.AvgTokensPerSec = float64(genTokens) * 1000 / float64(genMillis)
	}
	resp.Totals.TTFTSamples = ttftSamples
	resp.Totals.DurationSamples = durationSamples
	resp.Totals.GenTokens = genTokens
	resp.Totals.GenMs = genMillis
	if ttftSamples > 0 {
		resp.Totals.AvgTTFTMs = sumTTFTWeight / float64(ttftSamples)
	}
	if durationSamples > 0 {
		resp.Totals.AvgDurationMs = sumDurWeight / float64(durationSamples)
	}
	if denom := resp.Totals.InputTokens + resp.Totals.CacheReadTokens; denom > 0 {
		resp.Totals.CacheHitRatio = float64(resp.Totals.CacheReadTokens) / float64(denom)
	}
	clientBuckets, err := aggregateClientRows(queryer, whereClause, baseArgs)
	if err != nil {
		return resp, err
	}
	if len(clientBuckets) > 0 {
		resp.ClientBuckets = clientBuckets
	}
	return resp, nil
}

func aggregateClientRows(queryer rowQueryer, whereClause string, baseArgs []any) ([]shared.GatewayUsageBucket, error) {
	speedTokens := speedTokensSQL()
	speedEligible := speedEligibleSQL()
	q := `
SELECT
  CASE WHEN client_id = '' THEN 'unknown' ELSE client_id END AS client_key,
  plan_id,
  model,
  SUM(CASE WHEN is_retry = 0 THEN 1 ELSE 0 END),
  SUM(CASE WHEN is_retry != 0 THEN 1 ELSE 0 END),
  SUM(CASE WHEN status >= 400 OR error_kind != '' THEN 1 ELSE 0 END),
  COALESCE(SUM(input_tokens), 0),
  COALESCE(SUM(output_tokens), 0),
  COALESCE(SUM(cache_read_tokens), 0),
  COALESCE(SUM(cache_write_tokens), 0),
  COALESCE(SUM(reasoning_tokens), 0),
  COALESCE(SUM(total_tokens), 0),
  COALESCE(AVG(NULLIF(ttft_ms, 0)), 0),
  COALESCE(AVG(NULLIF(duration_ms, 0)), 0),
  COUNT(NULLIF(ttft_ms, 0)),
  COUNT(NULLIF(duration_ms, 0)),
  COALESCE(SUM(CASE WHEN ` + speedEligible + ` AND status >= 200 AND status < 300 AND error_kind = ''
    THEN ` + speedTokens + ` ELSE 0 END), 0),
  COALESCE(SUM(CASE WHEN ` + speedEligible + ` AND status >= 200 AND status < 300 AND error_kind = ''
    THEN gen_ms ELSE 0 END), 0)
FROM gateway_usage
` + whereClause + ` GROUP BY client_key, plan_id, model`

	rows, err := queryer.Query(q, baseArgs...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var buckets []shared.GatewayUsageBucket
	for rows.Next() {
		var b shared.GatewayUsageBucket
		var bucketTTFTSamples, bucketDurationSamples, bucketGenTokens, bucketGenMillis int64
		if err := rows.Scan(
			&b.Client, &b.Plan, &b.Model, &b.Requests, &b.Retries, &b.Errors,
			&b.InputTokens, &b.OutputTokens, &b.CacheReadTokens, &b.CacheWriteTokens,
			&b.ReasoningTokens, &b.TotalTokens, &b.AvgTTFTMs, &b.AvgDurationMs, &bucketTTFTSamples, &bucketDurationSamples, &bucketGenTokens, &bucketGenMillis,
		); err != nil {
			return nil, err
		}
		if bucketGenMillis > 0 {
			b.AvgTokensPerSec = float64(bucketGenTokens) * 1000 / float64(bucketGenMillis)
		}
		b.TTFTSamples = bucketTTFTSamples
		b.DurationSamples = bucketDurationSamples
		b.GenTokens = bucketGenTokens
		b.GenMs = bucketGenMillis
		if denom := b.InputTokens + b.CacheReadTokens; denom > 0 {
			b.CacheHitRatio = float64(b.CacheReadTokens) / float64(denom)
		}
		buckets = append(buckets, b)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sort.Slice(buckets, func(i, j int) bool {
		if buckets[i].TotalTokens != buckets[j].TotalTokens {
			return buckets[i].TotalTokens > buckets[j].TotalTokens
		}
		if buckets[i].Client != buckets[j].Client {
			return buckets[i].Client < buckets[j].Client
		}
		if buckets[i].Plan != buckets[j].Plan {
			return buckets[i].Plan < buckets[j].Plan
		}
		return buckets[i].Model < buckets[j].Model
	})
	return buckets, nil
}

// Prune removes accounting rows older than Retention.
func (s *Store) Prune() (int64, error) {
	if s == nil || s.db == nil {
		return 0, nil
	}
	cutoffTime := time.Now().UTC().Add(-s.Retention)
	cutoff := cutoffTime.UnixMilli()
	res, err := s.db.Exec(`DELETE FROM gateway_usage WHERE ts < ?`, cutoff)
	if err != nil {
		return 0, err
	}
	_, _ = s.db.Exec(`DELETE FROM policy_usage WHERE ts_ns < ?`, cutoffTime.UnixNano())
	n, _ := res.RowsAffected()
	return n, nil
}

// RecentAttempts returns the newest bounded slice in completion order. The
// timestamp index includes the row id, which breaks millisecond ties.
func (s *Store) RecentAttempts(ctx context.Context, since, until time.Time, limit int) ([]UsageEntry, error) {
	if s == nil || s.db == nil || limit <= 0 {
		return nil, nil
	}
	rows, err := s.db.QueryContext(ctx, `
 SELECT ts,plan_id,model,protocol,status,error_kind,output_tokens,reasoning_tokens,reasoning_streamed,ttft_ms,duration_ms,gen_ms
 FROM gateway_usage WHERE ts BETWEEN ? AND ? ORDER BY ts DESC,id DESC LIMIT ?`,
		since.UnixMilli(), until.UnixMilli(), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var entries []UsageEntry
	for rows.Next() {
		var e UsageEntry
		var ts, reasoningStreamed int64
		if err := rows.Scan(&ts, &e.PlanID, &e.Model, &e.Protocol, &e.Status, &e.ErrorKind, &e.OutputTokens, &e.ReasoningTokens, &reasoningStreamed, &e.TTFTMs, &e.DurationMs, &e.GenMs); err != nil {
			return nil, err
		}
		e.ReasoningStreamed = reasoningStreamed != 0
		e.Timestamp = time.UnixMilli(ts).UTC()
		entries = append(entries, e)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	slices.Reverse(entries)
	return entries, nil
}

// TimestampBounds returns the earliest and latest gateway_usage timestamps and total row count.
func (s *Store) TimestampBounds(ctx context.Context) (earliest, latest time.Time, count int64, err error) {
	if s == nil || s.db == nil {
		return time.Time{}, time.Time{}, 0, nil
	}
	var minMs, maxMs sql.NullInt64
	err = s.db.QueryRowContext(ctx, `SELECT MIN(ts), MAX(ts), COUNT(*) FROM gateway_usage`).Scan(&minMs, &maxMs, &count)
	if err != nil {
		return time.Time{}, time.Time{}, 0, err
	}
	if minMs.Valid {
		earliest = time.UnixMilli(minMs.Int64).UTC()
	}
	if maxMs.Valid {
		latest = time.UnixMilli(maxMs.Int64).UTC()
	}
	return earliest, latest, count, nil
}

// QueryAttempts returns all gateway_usage rows in [since, until] ordered
// chronologically (ts ASC, id ASC). Optional columns added after the initial
// schema fall back to defaults so older read-only ledgers remain replayable.
func (s *Store) QueryAttempts(ctx context.Context, since, until time.Time) ([]UsageEntry, error) {
	if s == nil || s.db == nil {
		return nil, nil
	}
	cols, err := s.usageColumns(ctx)
	if err != nil {
		return nil, err
	}
	colOr := func(name, fallback string) string {
		if cols[name] {
			return name
		}
		return fallback
	}
	query := fmt.Sprintf(`
SELECT ts, plan_id, model, protocol, route_id, session_key, %s,
       status, error_kind, input_tokens, output_tokens, cache_read_tokens,
       cache_write_tokens, reasoning_tokens, total_tokens, ttft_ms,
       duration_ms, %s, %s, %s
FROM gateway_usage
WHERE ts >= ? AND ts <= ?
ORDER BY ts ASC, id ASC`,
		colOr("client_id", "''"),
		colOr("gen_ms", "0"),
		colOr("is_retry", "0"),
		colOr("reasoning_streamed", "1"),
	)
	rows, err := s.db.QueryContext(ctx, query, since.UTC().UnixMilli(), until.UTC().UnixMilli())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var entries []UsageEntry
	for rows.Next() {
		var e UsageEntry
		var ts, isRetry, reasoningStreamed int64
		if err := rows.Scan(
			&ts, &e.PlanID, &e.Model, &e.Protocol, &e.RouteID, &e.SessionKey, &e.ClientID,
			&e.Status, &e.ErrorKind, &e.InputTokens, &e.OutputTokens, &e.CacheReadTokens,
			&e.CacheWriteTokens, &e.ReasoningTokens, &e.TotalTokens, &e.TTFTMs,
			&e.DurationMs, &e.GenMs, &isRetry, &reasoningStreamed,
		); err != nil {
			return nil, err
		}
		e.Timestamp = time.UnixMilli(ts).UTC()
		e.IsRetry = isRetry != 0
		e.ReasoningStreamed = reasoningStreamed != 0
		entries = append(entries, e)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return entries, nil
}

func (s *Store) usageColumns(ctx context.Context) (map[string]bool, error) {
	rows, err := s.db.QueryContext(ctx, `PRAGMA table_info(gateway_usage)`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cols := make(map[string]bool)
	for rows.Next() {
		var cid, notNull, primaryKey int
		var name, columnType string
		var defaultValue any
		if err := rows.Scan(&cid, &name, &columnType, &notNull, &defaultValue, &primaryKey); err != nil {
			return nil, err
		}
		cols[name] = true
	}
	return cols, rows.Err()
}
