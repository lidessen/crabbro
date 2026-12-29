package ledger

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/lidessen/crabbro/internal/gateway/config"
)

const (
	// GatewayTokenPrefix marks secrets minted by Crabbro's token manager.
	GatewayTokenPrefix = "cb_gw_"
	tokenSecretBytes   = 24 // 192 bits -> 48 hex chars
	tokenPrefixVisible = len(GatewayTokenPrefix) + 8
)

var (
	// ErrTokenExists indicates a token with the given ID already exists.
	ErrTokenExists = errors.New("gateway token already exists")
	// ErrTokenNotFound indicates no gateway token exists with the given ID.
	ErrTokenNotFound = errors.New("gateway token not found")
)

const gatewayTokensSchema = `
CREATE TABLE IF NOT EXISTS gateway_tokens (
  id                TEXT PRIMARY KEY,
  description       TEXT NOT NULL DEFAULT '',
  token_prefix      TEXT NOT NULL,
  token_hash        TEXT NOT NULL UNIQUE,
  enabled           INTEGER NOT NULL DEFAULT 1,
  allow_all         INTEGER NOT NULL DEFAULT 0,
  allow_plans_json  TEXT NOT NULL DEFAULT '[]',
  allow_routes_json TEXT NOT NULL DEFAULT '[]',
  limits_json       TEXT NOT NULL DEFAULT '[]',
  expires_at        INTEGER,
  created_at        INTEGER NOT NULL,
  updated_at        INTEGER NOT NULL,
  last_used_at      INTEGER,
  last_used_ip      TEXT NOT NULL DEFAULT ''
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_gateway_tokens_hash ON gateway_tokens(token_hash);
`

// TokenRecord is the persisted operational record for one named gateway access
// token in usage.db. Plaintext secrets are never stored on disk; only the
// visible prefix and SHA-256 hash are persisted.
type TokenRecord struct {
	ID          string
	Description string
	TokenPrefix string
	TokenHash   string
	Enabled     bool
	AllowAll    bool
	AllowPlans  []string
	AllowRoutes []string
	Limits      []config.TokenLimitSpec
	ExpiresAt   *time.Time
	CreatedAt   time.Time
	UpdatedAt   time.Time
	LastUsedAt  *time.Time
	LastUsedIP  string
}

// IsExpired reports whether the token has an expiration timestamp in the past.
func (t TokenRecord) IsExpired(now time.Time) bool {
	return t.ExpiresAt != nil && !now.Before(*t.ExpiresAt)
}

// IsActive reports whether the token is enabled and not expired at now.
func (t TokenRecord) IsActive(now time.Time) bool {
	return t.Enabled && !t.IsExpired(now)
}

// AccessScope compiles the token's least-privilege access rules.
func (t TokenRecord) AccessScope() *config.AccessScope {
	return config.NewAccessScope(t.AllowAll, t.AllowPlans, t.AllowRoutes)
}

// GenerateGatewaySecret mints a new high-entropy gateway access token secret
// and returns (plaintext, visiblePrefix, sha256HexHash).
func GenerateGatewaySecret() (string, string, string, error) {
	buf := make([]byte, tokenSecretBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", "", "", fmt.Errorf("generate token secret: %w", err)
	}
	plaintext := GatewayTokenPrefix + hex.EncodeToString(buf)
	prefix := plaintext
	if len(prefix) > tokenPrefixVisible {
		prefix = prefix[:tokenPrefixVisible]
	}
	return plaintext, prefix, HashGatewaySecret(plaintext), nil
}

// HashGatewaySecret returns the lowercase hex SHA-256 digest of a plaintext secret.
func HashGatewaySecret(plaintext string) string {
	sum := sha256.Sum256([]byte(plaintext))
	return hex.EncodeToString(sum[:])
}

func validateTokenRecord(rec *TokenRecord) error {
	rec.ID = strings.TrimSpace(rec.ID)
	if !config.ValidTokenID(rec.ID) {
		return fmt.Errorf("invalid token id %q (must match ^[a-z0-9][a-z0-9-]{0,63}$)", rec.ID)
	}
	rec.Description = strings.TrimSpace(rec.Description)
	if len(rec.Description) > 1024 {
		return fmt.Errorf("description exceeds 1024 bytes")
	}
	if rec.TokenPrefix == "" || len(rec.TokenHash) != 64 {
		return fmt.Errorf("token credential hash is missing or invalid")
	}
	plans, err := config.NormalizeScopeIDs(rec.AllowPlans)
	if err != nil {
		return fmt.Errorf("allowPlans: %w", err)
	}
	routes, err := config.NormalizeScopeIDs(rec.AllowRoutes)
	if err != nil {
		return fmt.Errorf("allowRoutes: %w", err)
	}
	if rec.AllowAll {
		rec.AllowPlans = nil
		rec.AllowRoutes = nil
	} else {
		rec.AllowPlans = plans
		rec.AllowRoutes = routes
		if len(rec.AllowPlans) == 0 && len(rec.AllowRoutes) == 0 {
			return fmt.Errorf("token scope is empty: specify allowPlans, allowRoutes, or allowAll")
		}
	}
	if err := config.ValidateTokenLimits(rec.Limits); err != nil {
		return err
	}
	return nil
}

func marshalStringSlice(items []string) (string, error) {
	if len(items) == 0 {
		return "[]", nil
	}
	b, err := json.Marshal(items)
	return string(b), err
}

func marshalTokenLimits(limits []config.TokenLimitSpec) (string, error) {
	if len(limits) == 0 {
		return "[]", nil
	}
	b, err := json.Marshal(limits)
	return string(b), err
}

func scanTokenRow(scan func(dest ...any) error) (TokenRecord, error) {
	var rec TokenRecord
	var enabledInt, allowAllInt int
	var plansJSON, routesJSON, limitsJSON string
	var createdNs, updatedNs int64
	var expiresNs, lastUsedNs sql.NullInt64

	if err := scan(
		&rec.ID,
		&rec.Description,
		&rec.TokenPrefix,
		&rec.TokenHash,
		&enabledInt,
		&allowAllInt,
		&plansJSON,
		&routesJSON,
		&limitsJSON,
		&expiresNs,
		&createdNs,
		&updatedNs,
		&lastUsedNs,
		&rec.LastUsedIP,
	); err != nil {
		return TokenRecord{}, err
	}
	rec.Enabled = enabledInt != 0
	rec.AllowAll = allowAllInt != 0
	rec.CreatedAt = time.Unix(0, createdNs).UTC()
	rec.UpdatedAt = time.Unix(0, updatedNs).UTC()
	if expiresNs.Valid {
		t := time.Unix(0, expiresNs.Int64).UTC()
		rec.ExpiresAt = &t
	}
	if lastUsedNs.Valid {
		t := time.Unix(0, lastUsedNs.Int64).UTC()
		rec.LastUsedAt = &t
	}
	if plansJSON != "" && plansJSON != "[]" {
		_ = json.Unmarshal([]byte(plansJSON), &rec.AllowPlans)
	}
	if routesJSON != "" && routesJSON != "[]" {
		_ = json.Unmarshal([]byte(routesJSON), &rec.AllowRoutes)
	}
	if limitsJSON != "" && limitsJSON != "[]" {
		_ = json.Unmarshal([]byte(limitsJSON), &rec.Limits)
	}
	return rec, nil
}

func nullableUnixNano(t *time.Time) any {
	if t == nil || t.IsZero() {
		return nil
	}
	return t.UTC().UnixNano()
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// CreateToken inserts a new gateway token record into usage.db.
func (s *Store) CreateToken(rec TokenRecord) (TokenRecord, error) {
	if s == nil || s.db == nil {
		return TokenRecord{}, fmt.Errorf("ledger store is unavailable")
	}
	if err := validateTokenRecord(&rec); err != nil {
		return TokenRecord{}, err
	}
	now := time.Now().UTC()
	if rec.CreatedAt.IsZero() {
		rec.CreatedAt = now
	}
	rec.UpdatedAt = rec.CreatedAt

	var count int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM gateway_tokens`).Scan(&count); err != nil {
		return TokenRecord{}, err
	}
	if count >= config.MaxGatewayTokens {
		return TokenRecord{}, fmt.Errorf("maximum number of gateway tokens (%d) reached", config.MaxGatewayTokens)
	}

	plansJSON, err := marshalStringSlice(rec.AllowPlans)
	if err != nil {
		return TokenRecord{}, err
	}
	routesJSON, err := marshalStringSlice(rec.AllowRoutes)
	if err != nil {
		return TokenRecord{}, err
	}
	limitsJSON, err := marshalTokenLimits(rec.Limits)
	if err != nil {
		return TokenRecord{}, err
	}

	_, err = s.db.Exec(
		`INSERT INTO gateway_tokens (
			id, description, token_prefix, token_hash, enabled, allow_all,
			allow_plans_json, allow_routes_json, limits_json,
			expires_at, created_at, updated_at, last_used_at, last_used_ip
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		rec.ID, rec.Description, rec.TokenPrefix, rec.TokenHash,
		boolToInt(rec.Enabled), boolToInt(rec.AllowAll),
		plansJSON, routesJSON, limitsJSON,
		nullableUnixNano(rec.ExpiresAt),
		rec.CreatedAt.UTC().UnixNano(), rec.UpdatedAt.UTC().UnixNano(),
		nullableUnixNano(rec.LastUsedAt), rec.LastUsedIP,
	)
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique") {
			return TokenRecord{}, fmt.Errorf("%w: %s", ErrTokenExists, rec.ID)
		}
		return TokenRecord{}, err
	}
	return rec, nil
}

// ListTokens returns all persisted gateway tokens ordered by ID.
func (s *Store) ListTokens() ([]TokenRecord, error) {
	if s == nil || s.db == nil {
		return nil, nil
	}
	rows, err := s.db.Query(
		`SELECT id, description, token_prefix, token_hash, enabled, allow_all,
		        allow_plans_json, allow_routes_json, limits_json,
		        expires_at, created_at, updated_at, last_used_at, last_used_ip
		 FROM gateway_tokens
		 ORDER BY id ASC`,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []TokenRecord
	for rows.Next() {
		rec, err := scanTokenRow(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

// GetToken returns a single gateway token by ID.
func (s *Store) GetToken(id string) (TokenRecord, error) {
	if s == nil || s.db == nil {
		return TokenRecord{}, fmt.Errorf("ledger store is unavailable")
	}
	row := s.db.QueryRow(
		`SELECT id, description, token_prefix, token_hash, enabled, allow_all,
		        allow_plans_json, allow_routes_json, limits_json,
		        expires_at, created_at, updated_at, last_used_at, last_used_ip
		 FROM gateway_tokens
		 WHERE id = ?`,
		strings.TrimSpace(id),
	)
	rec, err := scanTokenRow(row.Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return TokenRecord{}, fmt.Errorf("%w: %s", ErrTokenNotFound, id)
	}
	return rec, err
}

// UpdateToken loads token id, applies mut inside a transaction, validates the
// modified record, and persists it atomically.
func (s *Store) UpdateToken(id string, mut func(*TokenRecord) error) (TokenRecord, error) {
	if s == nil || s.db == nil {
		return TokenRecord{}, fmt.Errorf("ledger store is unavailable")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return TokenRecord{}, err
	}
	defer func() { _ = tx.Rollback() }()

	row := tx.QueryRow(
		`SELECT id, description, token_prefix, token_hash, enabled, allow_all,
		        allow_plans_json, allow_routes_json, limits_json,
		        expires_at, created_at, updated_at, last_used_at, last_used_ip
		 FROM gateway_tokens
		 WHERE id = ?`,
		strings.TrimSpace(id),
	)
	rec, err := scanTokenRow(row.Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return TokenRecord{}, fmt.Errorf("%w: %s", ErrTokenNotFound, id)
	}
	if err != nil {
		return TokenRecord{}, err
	}
	origID := rec.ID
	if err := mut(&rec); err != nil {
		return TokenRecord{}, err
	}
	rec.ID = origID
	if err := validateTokenRecord(&rec); err != nil {
		return TokenRecord{}, err
	}
	rec.UpdatedAt = time.Now().UTC()

	plansJSON, err := marshalStringSlice(rec.AllowPlans)
	if err != nil {
		return TokenRecord{}, err
	}
	routesJSON, err := marshalStringSlice(rec.AllowRoutes)
	if err != nil {
		return TokenRecord{}, err
	}
	limitsJSON, err := marshalTokenLimits(rec.Limits)
	if err != nil {
		return TokenRecord{}, err
	}

	if _, err := tx.Exec(
		`UPDATE gateway_tokens
		 SET description = ?, token_prefix = ?, token_hash = ?, enabled = ?, allow_all = ?,
		     allow_plans_json = ?, allow_routes_json = ?, limits_json = ?,
		     expires_at = ?, updated_at = ?
		 WHERE id = ?`,
		rec.Description, rec.TokenPrefix, rec.TokenHash,
		boolToInt(rec.Enabled), boolToInt(rec.AllowAll),
		plansJSON, routesJSON, limitsJSON,
		nullableUnixNano(rec.ExpiresAt), rec.UpdatedAt.UTC().UnixNano(),
		rec.ID,
	); err != nil {
		return TokenRecord{}, err
	}
	if err := tx.Commit(); err != nil {
		return TokenRecord{}, err
	}
	return rec, nil
}

// DeleteToken permanently revokes a gateway token by ID.
func (s *Store) DeleteToken(id string) error {
	if s == nil || s.db == nil {
		return fmt.Errorf("ledger store is unavailable")
	}
	res, err := s.db.Exec(`DELETE FROM gateway_tokens WHERE id = ?`, strings.TrimSpace(id))
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return fmt.Errorf("%w: %s", ErrTokenNotFound, id)
	}
	return nil
}

// TouchTokenUsage updates last_used_at and last_used_ip for token id.
func (s *Store) TouchTokenUsage(id, clientIP string, at time.Time) error {
	if s == nil || s.db == nil {
		return nil
	}
	if at.IsZero() {
		at = time.Now().UTC()
	}
	_, err := s.db.Exec(
		`UPDATE gateway_tokens SET last_used_at = ?, last_used_ip = ? WHERE id = ?`,
		at.UTC().UnixNano(), clientIP, id,
	)
	return err
}
