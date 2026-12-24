package ledger

import (
	"context"
	"database/sql"
	"time"

	"github.com/lidessen/crabbro/pkg/api"
)

const resetHistorySchema = `
CREATE TABLE IF NOT EXISTS gateway_reset_history (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  started_at INTEGER NOT NULL,
  completed_at INTEGER,
  plan_id TEXT NOT NULL,
  scope TEXT NOT NULL,
  automatic INTEGER NOT NULL,
  coupon_expires_at INTEGER,
  outcome TEXT NOT NULL CHECK (outcome IN ('pending', 'redeemed', 'unverified'))
);
CREATE INDEX IF NOT EXISTS idx_gw_reset_plan ON gateway_reset_history(plan_id, id);
`

// StartReset records the attempt before sending the upstream redemption request.
func (s *Store) StartReset(ctx context.Context, e api.GatewayResetHistoryEntry) (int64, error) {
	var expiry any
	if e.CouponExpiresAt != nil {
		expiry = e.CouponExpiresAt.UnixMilli()
	}
	res, err := s.db.ExecContext(ctx, `
INSERT INTO gateway_reset_history (started_at, plan_id, scope, automatic, coupon_expires_at, outcome)
VALUES (?, ?, ?, ?, ?, 'pending')`, e.StartedAt.UnixMilli(), e.Plan, e.Scope, e.Automatic, expiry)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// FinishReset marks the verified outcome of one upstream request.
func (s *Store) FinishReset(id int64, at time.Time, redeemed bool) error {
	outcome := "unverified"
	if redeemed {
		outcome = "redeemed"
	}
	_, err := s.db.Exec(`
UPDATE gateway_reset_history SET completed_at = ?, outcome = ? WHERE id = ? AND outcome = 'pending'`,
		at.UnixMilli(), outcome, id)
	return err
}

// ResetHistory returns the latest attempts, optionally filtered by plan and
// restricted to IDs strictly older than before.
func (s *Store) ResetHistory(ctx context.Context, plan string, before int64, limit int) ([]api.GatewayResetHistoryEntry, error) {
	query := `SELECT id, started_at, completed_at, plan_id, scope, automatic, coupon_expires_at, outcome
FROM gateway_reset_history WHERE 1 = 1`
	var args []any
	if plan != "" {
		query += ` AND plan_id = ?`
		args = append(args, plan)
	}
	if before > 0 {
		query += ` AND id < ?`
		args = append(args, before)
	}
	query += ` ORDER BY id DESC LIMIT ?`
	rows, err := s.db.QueryContext(ctx, query, append(args, limit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []api.GatewayResetHistoryEntry{}
	for rows.Next() {
		var e api.GatewayResetHistoryEntry
		var started int64
		var completed, expiry sql.NullInt64
		if err := rows.Scan(&e.ID, &started, &completed, &e.Plan, &e.Scope, &e.Automatic, &expiry, &e.Outcome); err != nil {
			return nil, err
		}
		e.StartedAt = time.UnixMilli(started).UTC()
		if completed.Valid {
			t := time.UnixMilli(completed.Int64).UTC()
			e.CompletedAt = &t
		}
		if expiry.Valid {
			t := time.UnixMilli(expiry.Int64).UTC()
			e.CouponExpiresAt = &t
		}
		out = append(out, e)
	}
	return out, rows.Err()
}
