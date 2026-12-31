package api

import (
	"database/sql"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lidessen/crabbro/internal/history"
	"github.com/lidessen/crabbro/internal/ring"
	"github.com/lidessen/crabbro/internal/shared"
)

// BenchmarkRequestsPoll uses a temporary database near the default row cap.
// Keep the large fixture out of ordinary unit tests.
func BenchmarkRequestsPoll(b *testing.B) {
	path := filepath.Join(b.TempDir(), "history.db")
	store, err := history.Open(path, time.Hour, 10000)
	if err != nil {
		b.Fatal(err)
	}
	store.Close()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		b.Fatal(err)
	}
	now := time.Now().UTC()
	_, err = db.Exec(`WITH RECURSIVE seq(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM seq WHERE i<10000)
 INSERT INTO requests(id,started_at,payload,request_body,response_body)
 SELECT printf('req_hist_%05d',i),?1,json_object('request',json_object(
 'id',printf('req_hist_%05d',i),'startedAt',?1,'url','https://example.test/path',
 'method','GET','status',200,'requestHeaders',json_object('X-Test',hex(zeroblob(500))))),
 zeroblob(4096),zeroblob(36500) FROM seq`, now.Format(time.RFC3339Nano))
	if err != nil {
		b.Fatal(err)
	}
	if err := db.Close(); err != nil {
		b.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		b.Fatal(err)
	}
	b.Logf("history size %d bytes", info.Size())
	store, err = history.Open(path, time.Hour, 10000)
	if err != nil {
		b.Fatal(err)
	}
	defer store.Close()
	s := &Server{History: store, RingBuffer: ring.NewRequestBuffer(1024)}
	for range 1024 {
		s.RingBuffer.Add("GET", "https", "example.test", "/", "", "https://example.test/", "").StartedAt = now
	}
	req := httptest.NewRequest("GET", "/v1/requests?limit=200&kind=proxy", nil)
	for _, mode := range []string{"repeat", "after-save"} {
		b.Run(mode, func(b *testing.B) {
			for b.Loop() {
				if mode == "after-save" {
					b.StopTimer()
					if err := store.Save(&shared.Request{ID: "req_new", StartedAt: now.Add(time.Second)}, nil, nil); err != nil {
						b.Fatal(err)
					}
					b.StartTimer()
				}
				w := httptest.NewRecorder()
				s.handleRequests(w, req)
				if w.Code != 200 {
					b.Fatal(w.Code)
				}
			}
		})
	}
}

func TestRequestsHistoryPoll(t *testing.T) {
	store, err := history.Open(filepath.Join(t.TempDir(), "history.db"), time.Hour, 10)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	s := &Server{History: store, RingBuffer: ring.NewRequestBuffer(10)}
	live := s.RingBuffer.Add("GET", "https", "example.test", "/", "", "https://example.test/", "")
	live.SessionID = "active"
	live.StartedAt = time.Now()
	live.Status = 200
	for _, r := range []*shared.Request{
		{ID: "req_hidden", StartedAt: live.StartedAt.Add(-time.Minute), SessionID: "active", Hidden: true},
		live,
		{ID: "req_gateway", StartedAt: live.StartedAt.Add(time.Second), SessionID: "active", Kind: "gateway", Gateway: &shared.GatewayTrace{ChosenModel: "model"}},
	} {
		if err := store.Save(r, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	live.Status = 201
	for range 2 {
		w := httptest.NewRecorder()
		s.handleRequests(w, httptest.NewRequest("GET", "/v1/requests?session=active&limit=2", nil))
		var result shared.ListRequestsResponse
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		if result.HiddenCount != 1 || len(result.Requests) != 2 || result.Requests[0].Status != 201 || result.Requests[1].GatewayModel != "model" || result.NextCursor != "" || result.Truncated || result.NextCursorValue != nil {
			t.Fatalf("unexpected poll result: %+v", result)
		}
	}
}

func TestRequestsListExactLimitReportsNoTruncation(t *testing.T) {
	s := &Server{RingBuffer: ring.NewRequestBuffer(20)}
	now := time.Now()
	ids := make([]string, 0, 5)
	for i := 0; i < 5; i++ {
		req := s.RingBuffer.Add("GET", "https", "example.test", "/", "", "https://example.test/", "")
		req.StartedAt = now.Add(time.Duration(i) * time.Millisecond)
		ids = append(ids, string(req.ID))
	}
	query := func(raw string) shared.ListRequestsResponse {
		t.Helper()
		w := httptest.NewRecorder()
		s.handleRequests(w, httptest.NewRequest("GET", raw, nil))
		if w.Code != 200 {
			t.Fatalf("%s status = %d body=%s", raw, w.Code, w.Body.String())
		}
		var result shared.ListRequestsResponse
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		return result
	}

	exact := query("/v1/requests?limit=5")
	if len(exact.Requests) != 5 || exact.Truncated || exact.NextCursor != "" || exact.NextCursorValue != nil {
		t.Fatalf("exact-limit page must not be truncated: len=%d truncated=%v next=%q", len(exact.Requests), exact.Truncated, exact.NextCursor)
	}

	over := query("/v1/requests?limit=4")
	if len(over.Requests) != 4 || !over.Truncated || over.NextCursor == "" || over.NextCursorValue == nil {
		t.Fatalf("over-limit page must be truncated: len=%d truncated=%v next=%q", len(over.Requests), over.Truncated, over.NextCursor)
	}

	// Cursor mode: two rows remain after ids[2]; limit 2 is exact, limit 1 is not.
	exactCursor := query("/v1/requests?limit=2&since=" + ids[2])
	if len(exactCursor.Requests) != 2 || exactCursor.Truncated || exactCursor.NextCursor != "" {
		t.Fatalf("exact cursor page must not be truncated: len=%d truncated=%v next=%q", len(exactCursor.Requests), exactCursor.Truncated, exactCursor.NextCursor)
	}
	overCursor := query("/v1/requests?limit=1&since=" + ids[2])
	if len(overCursor.Requests) != 1 || !overCursor.Truncated || overCursor.NextCursor == "" {
		t.Fatalf("cursor page with remaining rows must be truncated: len=%d truncated=%v next=%q", len(overCursor.Requests), overCursor.Truncated, overCursor.NextCursor)
	}
}

func TestRequestsDefaultLimitAndStructuredPagination(t *testing.T) {
	s := &Server{RingBuffer: ring.NewRequestBuffer(200)}
	now := time.Now()
	for i := 0; i < 105; i++ {
		req := s.RingBuffer.Add("GET", "https", "example.test", "/", "", "https://example.test/", "")
		req.StartedAt = now.Add(time.Duration(i) * time.Millisecond)
	}
	w := httptest.NewRecorder()
	s.handleRequests(w, httptest.NewRequest("GET", "/v1/requests", nil))
	if w.Code != 200 {
		t.Fatalf("status = %d body=%s", w.Code, w.Body.String())
	}
	var result shared.ListRequestsResponse
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if len(result.Requests) != shared.DefaultRequestsListLimit || !result.Truncated || result.NextCursor == "" || result.NextCursorValue == nil || *result.NextCursorValue != result.NextCursor {
		t.Fatalf("pagination result len=%d truncated=%v next=%q value=%v", len(result.Requests), result.Truncated, result.NextCursor, result.NextCursorValue)
	}
	if !strings.Contains(w.Body.String(), `"next_cursor"`) || !strings.Contains(w.Body.String(), `"truncated":true`) {
		t.Fatalf("response JSON missing pagination fields: %s", w.Body.String())
	}
}
