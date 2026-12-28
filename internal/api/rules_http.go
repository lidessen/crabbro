package api

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/lidessen/crabbro/internal/fixture"
	"github.com/lidessen/crabbro/internal/rule"
	"github.com/lidessen/crabbro/internal/shared"
	"net/http"
	"strings"
)

// ---------------------------------------------------------------------------
// Rule handlers
// ---------------------------------------------------------------------------

// handleRules dispatches to list or create based on HTTP method.
//   - GET  /v1/rules  returns all rules.
//   - POST /v1/rules  creates a new rule.
func (s *Server) handleRules(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		s.handleRulesList(w, r)
	case http.MethodPost:
		s.handleRulesCreate(w, r)
	default:
		writeError(w, http.StatusMethodNotAllowed, shared.ErrCodeBadRequest, "method not allowed")
	}
}

// handleRulesList responds to GET /v1/rules.
func (s *Server) handleRulesList(w http.ResponseWriter, r *http.Request) {
	rules := s.RuleStore.List()
	resp := shared.ListRulesResponse{Rules: rules}
	writeJSON(w, http.StatusOK, resp)
}

// handleRulesCreate responds to POST /v1/rules.
func (s *Server) handleRulesCreate(w http.ResponseWriter, r *http.Request) {
	var req shared.CreateRuleRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "invalid JSON body",
			shared.ErrorDetail{Field: "body", Message: "expected JSON with script field"})
		return
	}

	if req.Script == "" {
		writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "script is required",
			shared.ErrorDetail{Field: "script", Message: "must be a non-empty string"})
		return
	}

	rule, err := s.RuleStore.Create(req.Name, req.Priority, req.Script)
	if err != nil {
		// A script the store refuses is the caller's mistake — a rule
		// must be a YAML document — so it answers 400, not 500.
		writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, err.Error(),
			shared.ErrorDetail{Field: "script", Message: "must be a YAML rule v1 document"})
		return
	}
	if req.FailureMode != "" {
		if updated, err := s.RuleStore.SetFailureMode(rule.ID, req.FailureMode); err == nil {
			rule = updated
		} else {
			writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, err.Error(),
				shared.ErrorDetail{Field: "failureMode", Message: "must be fail-open or fail-closed"})
			return
		}
	}
	if s.Sessions != nil {
		s.Sessions.Note("rule_created", "", "", string(rule.ID), rule.Name)
	}

	writeJSON(w, http.StatusCreated, rule)
}

// handleRulesByID dispatches based on path and method for /v1/rules/:id
// and /v1/rules/:id/toggle.
func (s *Server) handleRulesByID(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path

	// Check for toggle subpath.
	if strings.HasSuffix(path, "/toggle") {
		s.handleRulesToggle(w, r)
		return
	}

	// Extract rule ID from path: /v1/rules/:id
	idStr := strings.TrimPrefix(path, "/v1/rules/")
	if idStr == "" {
		writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "rule ID is required")
		return
	}

	id := shared.RuleID(idStr)

	switch r.Method {
	case http.MethodGet:
		s.handleRulesGet(w, r, id)
	case http.MethodPut:
		s.handleRulesUpdate(w, r, id)
	case http.MethodDelete:
		s.handleRulesDelete(w, r, id)
	default:
		writeError(w, http.StatusMethodNotAllowed, shared.ErrCodeBadRequest, "method not allowed")
	}
}

// handleRulesGet responds to GET /v1/rules/:id.
func (s *Server) handleRulesGet(w http.ResponseWriter, r *http.Request, id shared.RuleID) {
	rule, err := s.RuleStore.Get(id)
	if err != nil {
		writeError(w, http.StatusNotFound, shared.ErrCodeNotFound, fmt.Sprintf("rule %q not found", id),
			shared.ErrorDetail{Field: "id", Message: err.Error()})
		return
	}
	resp := shared.GetRuleResponse{Rule: *rule}
	writeJSON(w, http.StatusOK, resp)
}

// handleRulesUpdate responds to PUT /v1/rules/:id.
func (s *Server) handleRulesUpdate(w http.ResponseWriter, r *http.Request, id shared.RuleID) {
	var req shared.UpdateRuleRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "invalid JSON body",
			shared.ErrorDetail{Field: "body", Message: "expected valid JSON"})
		return
	}

	updated, err := s.RuleStore.Update(id, req.Name, req.Priority, req.Script)
	if err != nil {
		if errors.Is(err, rule.ErrManagedRuleReadOnly) {
			writeError(w, http.StatusConflict, shared.ErrCodeBadRequest, err.Error())
		} else if strings.Contains(err.Error(), "not found") {
			writeError(w, http.StatusNotFound, shared.ErrCodeNotFound, fmt.Sprintf("rule %q not found", id),
				shared.ErrorDetail{Field: "id", Message: err.Error()})
		} else {
			writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, err.Error())
		}
		return
	}

	writeJSON(w, http.StatusOK, updated)
}

// handleRulesDelete responds to DELETE /v1/rules/:id.
func (s *Server) handleRulesDelete(w http.ResponseWriter, r *http.Request, id shared.RuleID) {
	if err := s.RuleStore.Delete(id); err != nil {
		if errors.Is(err, rule.ErrManagedRuleReadOnly) {
			writeError(w, http.StatusConflict, shared.ErrCodeBadRequest, err.Error())
		} else if strings.Contains(err.Error(), "not found") {
			writeError(w, http.StatusNotFound, shared.ErrCodeNotFound, fmt.Sprintf("rule %q not found", id),
				shared.ErrorDetail{Field: "id", Message: err.Error()})
		} else {
			writeError(w, http.StatusInternalServerError, shared.ErrCodeInternal, fmt.Sprintf("failed to delete rule: %v", err))
		}
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleRulesToggle responds to POST /v1/rules/:id/toggle.
func (s *Server) handleRulesToggle(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, shared.ErrCodeBadRequest, "method not allowed")
		return
	}

	var req shared.ToggleRuleRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "invalid JSON body",
			shared.ErrorDetail{Field: "body", Message: "expected JSON with enabled field"})
		return
	}

	// Extract rule ID from path: /v1/rules/:id/toggle
	path := strings.TrimSuffix(r.URL.Path, "/toggle")
	idStr := strings.TrimPrefix(path, "/v1/rules/")
	if idStr == "" {
		writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "rule ID is required")
		return
	}

	updated, err := s.RuleStore.SetEnabled(shared.RuleID(idStr), req.Enabled)
	if err != nil {
		if errors.Is(err, rule.ErrManagedRuleReadOnly) {
			writeError(w, http.StatusConflict, shared.ErrCodeBadRequest, err.Error())
			return
		}
		writeError(w, http.StatusNotFound, shared.ErrCodeNotFound, fmt.Sprintf("rule %q not found", idStr),
			shared.ErrorDetail{Field: "id", Message: err.Error()})
		return
	}

	writeJSON(w, http.StatusOK, updated)
}

// ---------------------------------------------------------------------------
// Rule test handler
// ---------------------------------------------------------------------------

// handleRulesTest responds to POST /v1/rules/test.
func (s *Server) handleRulesTest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, shared.ErrCodeBadRequest, "method not allowed")
		return
	}

	var req shared.TestRuleRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "invalid JSON body",
			shared.ErrorDetail{Field: "body", Message: "expected JSON with ruleScript and fixture reference"})
		return
	}

	if req.RuleScript == "" {
		writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "ruleScript is required",
			shared.ErrorDetail{Field: "ruleScript", Message: "must be a non-empty string"})
		return
	}

	// Resolve fixture into a shared.Request for the rule engine.
	reqData, body, err := s.resolveFixtureForTest(req)
	if err != nil {
		writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, err.Error())
		return
	}

	// Evaluate the rule.
	timeout := shared.DefaultRuleTimeout
	result := s.RuleEngine.Evaluate(req.RuleScript, reqData, body, timeout)

	// Build response.
	resp := shared.TestRuleResponse{
		Matched:     result.Matched,
		Actions:     result.Actions,
		DurationMs:  result.DurationMs,
		SchemaValid: result.SchemaValid,
		SchemaErrs:  result.SchemaErrs,
		Error:       result.Error,
		Trace: shared.RuleTrace{
			Matched:    result.Matched,
			Actions:    result.Actions,
			DurationMs: result.DurationMs,
			Error:      result.Error,
		},
	}

	writeJSON(w, http.StatusOK, resp)
}

// resolveFixtureForTest resolves a fixture reference from the request into a
// shared.Request plus its request body string.
func (s *Server) resolveFixtureForTest(req shared.TestRuleRequest) (*shared.Request, string, error) {
	var fData fixture.FixtureData
	var err error

	switch {
	case req.Fixture != "":
		fData, err = s.FixtureStore.Get(req.Fixture)
	case req.FixtureID != "":
		// Resolve from ring buffer.
		rec := s.RingBuffer.GetByID(shared.RequestID(req.FixtureID))
		if rec == nil {
			return nil, "", fmt.Errorf("request %q not found", req.FixtureID)
		}
		// Convert ring buffer record to fixture format for body resolution.
		body := ""
		if rec.RequestBodyRef != "" {
			if bc := s.BodyCache.Get(rec.RequestBodyRef); bc != nil {
				body = string(bc)
			}
		}
		return rec, body, nil
	default:
		return nil, "", fmt.Errorf("one of fixture, fixtureId, or fixtureFile is required")
	}
	if err != nil {
		return nil, "", fmt.Errorf("fixture %q not found: %v", req.Fixture, err)
	}

	// Convert fixture data to a shared.Request.
	rec := &shared.Request{
		Method:         fData.Request.Method,
		Scheme:         fData.Request.Scheme,
		Host:           fData.Request.Host,
		Path:           fData.Request.Path,
		Query:          fData.Request.Query,
		URL:            fData.Request.URL,
		ClientAddr:     fData.Request.ClientAddr,
		RequestHeaders: fData.Request.RequestHeaders,
	}
	if rec.RequestHeaders == nil {
		rec.RequestHeaders = make(shared.Headers)
	}

	return rec, fData.Request.RequestBody, nil
}
