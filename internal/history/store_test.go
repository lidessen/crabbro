package history

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lidessen/crabbro/internal/shared"
)

func TestOpenSQLitePragmas(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "history.db"), time.Hour, 100)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	var journalMode string
	if err := s.db.QueryRow(`PRAGMA journal_mode`).Scan(&journalMode); err != nil {
		t.Fatal(err)
	}
	if journalMode != "wal" {
		t.Errorf("journal_mode = %q, want wal", journalMode)
	}
	var busyTimeout int
	if err := s.db.QueryRow(`PRAGMA busy_timeout`).Scan(&busyTimeout); err != nil {
		t.Fatal(err)
	}
	if busyTimeout < 5000 {
		t.Errorf("busy_timeout = %d, want at least 5000", busyTimeout)
	}
}

func TestSaveReopenAndPrune(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "history.db")
	s, err := Open(path, time.Hour, 100)
	if err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * time.Hour)
	reqOld := &shared.Request{ID: "req_old", StartedAt: old, Method: "GET", URL: "http://old.test/"}
	if err := s.Save(reqOld, nil, nil); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	for _, id := range []shared.RequestID{"req_a", "req_b", "req_c"} {
		req := &shared.Request{ID: id, StartedAt: now, Method: "POST", URL: "http://example.test/" + string(id), Status: 200}
		if err := s.Save(req, []byte("req-"+string(id)), []byte("resp-"+string(id))); err != nil {
			t.Fatal(err)
		}
		now = now.Add(time.Millisecond)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	s, err = Open(path, time.Hour, 100)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	got, rb, sb, err := s.Get("req_c")
	if err != nil || got == nil {
		t.Fatalf("get req_c: %v %#v", err, got)
	}
	if string(rb) != "req-req_c" || string(sb) != "resp-req_c" {
		t.Fatalf("bodies %q %q", rb, sb)
	}
	missing, _, _, err := s.Get("req_old")
	if err != nil {
		t.Fatal(err)
	}
	if missing != nil {
		t.Fatal("expired row should have been pruned on open")
	}
	rows, err := s.List(0)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 3 {
		t.Fatalf("rows = %d, want 3", len(rows))
	}

	s.MaxRows = 1
	if _, err := s.Prune(); err != nil {
		t.Fatal(err)
	}
	if s.Count() != 1 {
		t.Fatalf("count after max-rows prune = %d", s.Count())
	}
}

func TestListMetadata(t *testing.T) {
	path := filepath.Join(t.TempDir(), "history.db")
	s, err := Open(path, time.Hour, 2)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	r := &shared.Request{ID: "req_a", StartedAt: now, Method: "GET", URL: "http://example.test/", SessionID: "recording",
		RequestHeaders: shared.Headers{"X-Test": strings.Repeat("x", 65536)}, Tags: []string{"first"},
		Gateway: &shared.GatewayTrace{ChosenModel: "model", Profile: "detail"}}
	body := make([]byte, 1<<20)
	if err := s.Save(r, body, body); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(path, time.Hour, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var id, parent, unused int
	var plan string
	if err := s.db.QueryRow("EXPLAIN QUERY PLAN "+listIDs).Scan(&id, &parent, &unused, &plan); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(plan, "COVERING INDEX idx_requests_started_id") {
		t.Fatalf("list reads table data: %s", plan)
	}
	rows, err := s.ListMetadata()
	if err != nil || len(rows) != 1 {
		t.Fatalf("list: %v %d", err, len(rows))
	}
	m := rows[0]
	if m.RequestHeaders != nil || m.Gateway.Profile != "" || m.Gateway.ChosenModel != "model" || m.SessionID != "recording" {
		t.Fatal("wrong projection")
	}
	rows[0] = nil
	r.Status = 201
	if err := s.Save(r, nil, nil); err != nil {
		t.Fatal(err)
	}
	r.Tags[0] = "changed"
	rows, err = s.ListMetadata()
	if err != nil || len(rows) != 1 || rows[0].Status != 201 || rows[0].Tags[0] != "first" || m.Status != 0 {
		t.Fatal("stale or aliased snapshot")
	}
	for _, id := range []shared.RequestID{"req_c", "req_b"} {
		if err := s.Save(&shared.Request{ID: id, StartedAt: now.Add(time.Second)}, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	rows, err = s.ListMetadata()
	if err != nil || len(rows) != 2 || rows[0].ID != "req_b" || rows[1].ID != "req_c" || len(s.metadata) != 2 {
		t.Fatal("incorrect order or retention")
	}
}
