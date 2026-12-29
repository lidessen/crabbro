package ledger

import (
	"time"
)

const policyUsageSchema = `
CREATE TABLE IF NOT EXISTS policy_usage (
  id          INTEGER PRIMARY KEY AUTOINCREMENT,
  ts_ns       INTEGER NOT NULL,
  policy_id   TEXT NOT NULL,
  bucket_key  TEXT NOT NULL,
  fingerprint TEXT NOT NULL,
  requests    REAL NOT NULL DEFAULT 0,
  tokens      REAL NOT NULL DEFAULT 0,
  cost_usd    REAL NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_policy_usage_lookup ON policy_usage(policy_id, fingerprint, ts_ns);
CREATE INDEX IF NOT EXISTS idx_policy_usage_ts ON policy_usage(ts_ns);
`

// PolicyUsageRow is one persisted policy meter entry in usage.db.
type PolicyUsageRow struct {
	At          time.Time
	PolicyID    string
	BucketKey   string
	Fingerprint string
	Requests    float64
	Tokens      float64
	CostUSD     float64
}

// RecordPolicyUsage inserts one policy metering event into policy_usage.
func (s *Store) RecordPolicyUsage(row PolicyUsageRow) error {
	if s == nil || s.db == nil {
		return nil
	}
	ts := row.At
	if ts.IsZero() {
		ts = time.Now().UTC()
	}
	_, err := s.db.Exec(
		`INSERT INTO policy_usage (ts_ns, policy_id, bucket_key, fingerprint, requests, tokens, cost_usd)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		ts.UTC().UnixNano(), row.PolicyID, row.BucketKey, row.Fingerprint, row.Requests, row.Tokens, row.CostUSD,
	)
	return err
}

// LoadPolicyUsage loads all persisted entries for one (policy_id, fingerprint)
// with timestamp >= since, ordered chronologically.
func (s *Store) LoadPolicyUsage(policyID, fingerprint string, since time.Time) ([]PolicyUsageRow, error) {
	if s == nil || s.db == nil {
		return nil, nil
	}
	rows, err := s.db.Query(
		`SELECT ts_ns, policy_id, bucket_key, fingerprint, requests, tokens, cost_usd
		 FROM policy_usage
		 WHERE policy_id = ? AND fingerprint = ? AND ts_ns >= ?
		 ORDER BY ts_ns ASC, id ASC`,
		policyID, fingerprint, since.UTC().UnixNano(),
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []PolicyUsageRow
	for rows.Next() {
		var r PolicyUsageRow
		var tsNs int64
		if err := rows.Scan(&tsNs, &r.PolicyID, &r.BucketKey, &r.Fingerprint, &r.Requests, &r.Tokens, &r.CostUSD); err != nil {
			return nil, err
		}
		r.At = time.Unix(0, tsNs).UTC()
		out = append(out, r)
	}
	return out, rows.Err()
}

// ReconcilePolicyUsage removes rows for deleted policies or changed window fingerprints.
func (s *Store) ReconcilePolicyUsage(keep map[string]string) error {
	if s == nil || s.db == nil {
		return nil
	}
	if len(keep) == 0 {
		_, err := s.db.Exec(`DELETE FROM policy_usage`)
		return err
	}
	rows, err := s.db.Query(`SELECT DISTINCT policy_id, fingerprint FROM policy_usage`)
	if err != nil {
		return err
	}
	type pair struct{ policyID, fp string }
	var stale []pair
	for rows.Next() {
		var p pair
		if err := rows.Scan(&p.policyID, &p.fp); err != nil {
			rows.Close()
			return err
		}
		if wantFP, ok := keep[p.policyID]; !ok || wantFP != p.fp {
			stale = append(stale, p)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	for _, p := range stale {
		if _, err := s.db.Exec(`DELETE FROM policy_usage WHERE policy_id = ? AND fingerprint = ?`, p.policyID, p.fp); err != nil {
			return err
		}
	}
	return nil
}

// PrunePolicyUsage deletes persisted policy meter entries older than before.
func (s *Store) PrunePolicyUsage(before time.Time) error {
	if s == nil || s.db == nil {
		return nil
	}
	_, err := s.db.Exec(`DELETE FROM policy_usage WHERE ts_ns < ?`, before.UTC().UnixNano())
	return err
}
