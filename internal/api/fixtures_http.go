package api

import (
	"encoding/json"
	"fmt"

	"github.com/lidessen/crabbro/internal/fixture"
	"github.com/lidessen/crabbro/internal/shared"
	"net/http"
	"strings"
	"time"
)

// ---------------------------------------------------------------------------
// Fixture handlers
// ---------------------------------------------------------------------------

// saveFixtureRequest is the JSON body for POST /v1/fixtures.
type saveFixtureRequest struct {
	RequestID string `json:"requestId"`
	Name      string `json:"name"`
}

// handleFixturesListOrSave dispatches to list or save based on HTTP method.
//   - GET  /v1/fixtures  returns a list of saved fixture summaries.
//   - POST /v1/fixtures  captures a request as a new fixture.
func (s *Server) handleFixturesListOrSave(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		s.handleFixturesList(w, r)
	case http.MethodPost:
		s.handleFixtureSave(w, r)
	default:
		writeError(w, http.StatusMethodNotAllowed, shared.ErrCodeBadRequest, "method not allowed")
	}
}

// handleFixturesList responds to GET /v1/fixtures.
func (s *Server) handleFixturesList(w http.ResponseWriter, r *http.Request) {
	summaries, err := s.FixtureStore.List()
	if err != nil {
		writeError(w, http.StatusInternalServerError, shared.ErrCodeInternal, fmt.Sprintf("failed to list fixtures: %v", err))
		return
	}
	writeJSON(w, http.StatusOK, summaries)
}

// handleFixtureSave responds to POST /v1/fixtures.
func (s *Server) handleFixtureSave(w http.ResponseWriter, r *http.Request) {
	var req saveFixtureRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "invalid JSON body",
			shared.ErrorDetail{Field: "body", Message: "expected JSON with requestId and name fields"})
		return
	}

	if req.RequestID == "" {
		writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "requestId is required",
			shared.ErrorDetail{Field: "requestId", Message: "must be a non-empty string"})
		return
	}
	if req.Name == "" {
		writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "name is required",
			shared.ErrorDetail{Field: "name", Message: "must be a non-empty string"})
		return
	}

	// Look up the request from the ring buffer.
	rec := s.RingBuffer.GetByID(shared.RequestID(req.RequestID))
	if rec == nil {
		writeError(w, http.StatusNotFound, shared.ErrCodeNotFound, "request not found",
			shared.ErrorDetail{Field: "requestId", Message: fmt.Sprintf("no request with ID %s", req.RequestID)})
		return
	}

	// Build the fixture from the request record, resolving body references.
	f := fixture.FixtureData{
		Name:      req.Name,
		CreatedAt: time.Now().UTC(),
		Request: fixture.FixtureRequest{
			Method:          rec.Method,
			Scheme:          rec.Scheme,
			Host:            rec.Host,
			Path:            rec.Path,
			Query:           rec.Query,
			URL:             rec.URL,
			RequestHeaders:  rec.RequestHeaders,
			ResponseHeaders: rec.ResponseHeaders,
			Status:          rec.Status,
			ClientAddr:      rec.ClientAddr,
		},
	}

	// Resolve request body from the body cache.
	if rec.RequestBodyRef != "" {
		if bc := s.BodyCache.Get(rec.RequestBodyRef); bc != nil {
			f.Request.RequestBody = string(bc)
		}
	}

	// Resolve response body from the body cache.
	if rec.ResponseBodyRef != "" && f.Request.RequestBody == "" {
		if bc := s.BodyCache.Get(rec.ResponseBodyRef); bc != nil {
			f.Request.ResponseBody = string(bc)
		}
	} else if rec.ResponseBodyRef != "" {
		if bc := s.BodyCache.Get(rec.ResponseBodyRef); bc != nil {
			f.Request.ResponseBody = string(bc)
		}
	}

	if err := s.FixtureStore.Save(req.Name, f); err != nil {
		writeError(w, http.StatusInternalServerError, shared.ErrCodeInternal, fmt.Sprintf("failed to save fixture: %v", err))
		return
	}

	writeJSON(w, http.StatusCreated, f)
}

// handleFixtureByName dispatches to get or delete based on HTTP method.
//   - GET    /v1/fixtures/:name  returns fixture detail.
//   - DELETE /v1/fixtures/:name  deletes a fixture.
func (s *Server) handleFixtureByName(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimPrefix(r.URL.Path, "/v1/fixtures/")
	name = strings.TrimPrefix(name, "/")
	if name == "" {
		writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "fixture name is required")
		return
	}

	switch r.Method {
	case http.MethodGet:
		s.handleFixtureGet(w, r, name)
	case http.MethodDelete:
		s.handleFixtureDelete(w, r, name)
	default:
		writeError(w, http.StatusMethodNotAllowed, shared.ErrCodeBadRequest, "method not allowed")
	}
}

// handleFixtureGet responds to GET /v1/fixtures/:name.
func (s *Server) handleFixtureGet(w http.ResponseWriter, r *http.Request, name string) {
	f, err := s.FixtureStore.Get(name)
	if err != nil {
		if strings.Contains(err.Error(), "not found") {
			writeError(w, http.StatusNotFound, shared.ErrCodeNotFound, fmt.Sprintf("fixture %q not found", name),
				shared.ErrorDetail{Field: "name", Message: err.Error()})
		} else {
			writeError(w, http.StatusInternalServerError, shared.ErrCodeInternal, fmt.Sprintf("failed to get fixture: %v", err))
		}
		return
	}
	writeJSON(w, http.StatusOK, f)
}

// handleFixtureDelete responds to DELETE /v1/fixtures/:name.
func (s *Server) handleFixtureDelete(w http.ResponseWriter, r *http.Request, name string) {
	if err := s.FixtureStore.Delete(name); err != nil {
		if strings.Contains(err.Error(), "not found") {
			writeError(w, http.StatusNotFound, shared.ErrCodeNotFound, fmt.Sprintf("fixture %q not found", name),
				shared.ErrorDetail{Field: "name", Message: err.Error()})
		} else {
			writeError(w, http.StatusInternalServerError, shared.ErrCodeInternal, fmt.Sprintf("failed to delete fixture: %v", err))
		}
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
