// Package history persists completed exchanges in SQLite so a restart does
// not drop the traffic an agent already recorded.
package history

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/lidessen/crabbro/internal/gateway/clientid"
	"github.com/lidessen/crabbro/internal/shared"
	_ "modernc.org/sqlite"
)

// Store is a SQLite history of captured exchanges.
type Store struct {
	db *sql.DB
	// The daemon is the sole history writer. Serialize mutations with list
	// snapshots so readers never see an ID without its metadata.
	mu        sync.Mutex
	metadata  map[shared.RequestID]*shared.Request
	ordered   []*shared.Request
	Path      string
	Retention time.Duration
	MaxRows   int
}

// Open creates or opens the database at path.
func Open(path string, retention time.Duration, maxRows int) (*Store, error) {
	if path == "" {
		return nil, fmt.Errorf("history path is required")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, err
	}
	if retention <= 0 {
		retention = shared.DefaultHistoryRetention
	}
	if maxRows <= 0 {
		maxRows = shared.DefaultHistoryMaxRows
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`PRAGMA journal_mode=WAL; PRAGMA busy_timeout=5000; PRAGMA synchronous=NORMAL;`); err != nil {
		db.Close()
		return nil, err
	}
	s := &Store{db: db, Path: path, Retention: retention, MaxRows: maxRows}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, err
	}
	if _, err := s.Prune(); err != nil {
		db.Close()
		return nil, err
	}
	s.metadata = make(map[shared.RequestID]*shared.Request)
	if err := s.loadMetadata(); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) migrate() error {
	_, err := s.db.Exec(`
CREATE TABLE IF NOT EXISTS requests (
  id TEXT PRIMARY KEY,
  started_at TEXT NOT NULL,
  payload TEXT NOT NULL,
  request_body BLOB,
  response_body BLOB
);
CREATE INDEX IF NOT EXISTS idx_requests_started_id ON requests(started_at, id);
DROP INDEX IF EXISTS idx_requests_started;
`)
	return err
}

// Close closes the database.
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

type storedRequest struct {
	Request shared.Request `json:"request"`
}

// Save upserts a completed exchange. Bodies are copies.
func (s *Store) Save(req *shared.Request, reqBody, respBody []byte) error {
	if s == nil || req == nil || req.ID == "" {
		return nil
	}
	blob, err := json.Marshal(storedRequest{Request: *req})
	if err != nil {
		return err
	}
	// Keep a snapshot independent of the mutable ring buffer. WebSocket
	// traces may contain nested maps, so clone those via the saved payload.
	metadata := listMetadata(req)
	metadata.Tags = slices.Clone(req.Tags)
	metadata.HiddenReason = slices.Clone(req.HiddenReason)
	metadata.OffloadAttempts = slices.Clone(req.OffloadAttempts)
	if len(req.WebSocketMessages) > 0 {
		var saved storedRequest
		if err := json.Unmarshal(blob, &saved); err != nil {
			return err
		}
		metadata.WebSocketMessages = saved.Request.WebSocketMessages
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	started := req.StartedAt.UTC().Format(time.RFC3339Nano)
	_, err = s.db.Exec(`
INSERT INTO requests (id, started_at, payload, request_body, response_body)
VALUES (?, ?, ?, ?, ?)
ON CONFLICT(id) DO UPDATE SET
  started_at = excluded.started_at,
  payload = excluded.payload,
  request_body = excluded.request_body,
  response_body = excluded.response_body
`, string(req.ID), started, string(blob), reqBody, respBody)
	if err != nil {
		return err
	}
	s.metadata[req.ID] = metadata
	s.ordered = nil
	_, err = s.prune()
	return err
}

// Get loads one exchange and its bodies.
func (s *Store) Get(id shared.RequestID) (*shared.Request, []byte, []byte, error) {
	var payload string
	var reqBody, respBody []byte
	err := s.db.QueryRow(`SELECT payload, request_body, response_body FROM requests WHERE id = ?`, string(id)).
		Scan(&payload, &reqBody, &respBody)
	if err == sql.ErrNoRows {
		return nil, nil, nil, nil
	}
	if err != nil {
		return nil, nil, nil, err
	}
	var stored storedRequest
	if err := json.Unmarshal([]byte(payload), &stored); err != nil {
		return nil, nil, nil, err
	}
	return &stored.Request, reqBody, respBody, nil
}

// Bodies returns stored bodies for an id.
func (s *Store) Bodies(id shared.RequestID) ([]byte, []byte, error) {
	_, rb, sb, err := s.Get(id)
	return rb, sb, err
}

// List returns up to limit exchanges, oldest first. limit <= 0 means all.
func (s *Store) List(limit int) ([]*shared.Request, error) {
	var out []*shared.Request
	err := s.walk(limit, func(r *shared.Request) { out = append(out, r) })
	return out, err
}

func (s *Store) loadMetadata() error {
	return s.walk(0, func(r *shared.Request) { s.metadata[r.ID] = listMetadata(r) })
}

// Retain only filter and summary fields, including the bounded WebSocket
// previews required by RequestSummary. Never retain headers or gateway traces.
func listMetadata(r *shared.Request) *shared.Request {
	m := &shared.Request{
		ID: r.ID, StartedAt: r.StartedAt, Method: r.Method, URL: r.URL, Host: r.Host, Path: r.Path,
		Status: r.Status, DurationMs: r.DurationMs, Kind: r.Kind, SessionID: r.SessionID,
		Tags: r.Tags, Hidden: r.Hidden, HiddenReason: r.HiddenReason, OffloadAttempts: r.OffloadAttempts,
		WebSocketMessages: r.WebSocketMessages, WebSocketMessagesTruncated: r.WebSocketMessagesTruncated,
	}
	if a := r.Attribution; a != nil {
		m.Attribution = &shared.Attribution{
			ResourceType:  a.ResourceType,
			InitiatorURL:  a.InitiatorURL,
			SourceID:      a.SourceID,
			App:           a.App,
			Kind:          a.Kind,
			Confidence:    a.Confidence,
			ClientID:      a.ClientID,
			ClientName:    a.ClientName,
			ClientVersion: a.ClientVersion,
		}
	} else if r.Kind == "gateway" && len(r.RequestHeaders) > 0 {
		// Read-only fallback for legacy gateway rows recorded before client
		// attribution was persisted: derive client display metadata on load
		// without rewriting history.db.
		h := make(http.Header, len(r.RequestHeaders))
		for k, v := range r.RequestHeaders {
			h.Set(k, v)
		}
		if id := clientid.DefaultResolver().Resolve(clientid.Input{Headers: h}); id.ID != "" && id.ID != clientid.UnknownID {
			m.Attribution = &shared.Attribution{
				SourceID:      id.ID,
				App:           id.Name,
				Kind:          id.Category,
				Confidence:    id.Source,
				ClientID:      id.ID,
				ClientName:    id.Name,
				ClientVersion: id.Version,
			}
		}
	}
	if g := r.Gateway; g != nil {
		m.Gateway = &shared.GatewayTrace{ChosenPlan: g.ChosenPlan, ChosenModel: g.ChosenModel, RouteID: g.RouteID}
	}
	return m
}

func (s *Store) walk(limit int, visit func(*shared.Request)) error {
	q := `SELECT payload FROM requests ORDER BY started_at ASC`
	var rows *sql.Rows
	var err error
	if limit > 0 {
		rows, err = s.db.Query(q+` LIMIT ?`, limit)
	} else {
		rows, err = s.db.Query(q)
	}
	if err != nil {
		return err
	}
	defer rows.Close()

	for rows.Next() {
		var payload string
		if err := rows.Scan(&payload); err != nil {
			return err
		}
		var stored storedRequest
		if err := json.Unmarshal([]byte(payload), &stored); err != nil {
			continue
		}
		visit(&stored.Request)
	}
	return rows.Err()
}

const listIDs = `SELECT id FROM requests ORDER BY started_at, id`

// ListMetadata returns a caller-owned slice of read-only records. The covering
// index supplies ordering after a mutation. Repeated polls need no SQLite I/O.
func (s *Store) ListMetadata() ([]*shared.Request, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ordered == nil {
		rows, err := s.db.Query(listIDs)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		ordered := make([]*shared.Request, 0, len(s.metadata))
		for rows.Next() {
			var id shared.RequestID
			if err := rows.Scan(&id); err != nil {
				return nil, err
			}
			if r := s.metadata[id]; r != nil {
				ordered = append(ordered, r)
			}
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
		s.ordered = ordered
	}
	return slices.Clone(s.ordered), nil
}

// Count returns the number of stored exchanges.
func (s *Store) Count() int {
	var n int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM requests`).Scan(&n)
	return n
}

// Prune drops rows older than the retention window and rows beyond MaxRows.
func (s *Store) Prune() (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.prune()
}

func (s *Store) prune() (int, error) {
	cutoff := time.Now().Add(-s.Retention).UTC().Format(time.RFC3339Nano)
	n, err := s.remove(`DELETE FROM requests WHERE started_at < ? RETURNING id`, cutoff)
	if err != nil {
		return n, err
	}
	extra, err := s.remove(`DELETE FROM requests WHERE id IN (
        SELECT id FROM requests ORDER BY started_at DESC, id DESC LIMIT -1 OFFSET ?
    ) RETURNING id`, s.MaxRows)
	return n + extra, err
}

func (s *Store) remove(query string, arg any) (int, error) {
	rows, err := s.db.Query(query, arg)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var id shared.RequestID
		if err := rows.Scan(&id); err != nil {
			return n, err
		}
		delete(s.metadata, id)
		s.ordered = nil
		n++
	}
	return n, rows.Err()
}

// Status reports configuration and the current row count.
func (s *Store) Status() Status {
	if s == nil {
		return Status{}
	}
	return Status{
		Enabled:   true,
		Path:      s.Path,
		Requests:  s.Count(),
		Retention: s.Retention.String(),
		MaxRows:   s.MaxRows,
	}
}
