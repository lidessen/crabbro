package api

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/lidessen/crabbro/internal/mitm"
	"github.com/lidessen/crabbro/internal/shared"
)

func (s *Server) persistMITMState() error {
	if s == nil || s.PersistMITM == nil || s.MITMHandler == nil {
		return nil
	}
	return s.PersistMITM(
		s.MITMHandler.Enabled(),
		s.MITMHandler.Matcher.AllowPatterns(),
		s.MITMHandler.Matcher.DenyPatterns(),
	)
}

// ---------------------------------------------------------------------------
// MITM handlers (Milestone 3)
// ---------------------------------------------------------------------------

// handleMITMEnable responds to POST /v1/mitm/enable.
func (s *Server) handleMITMEnable(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, shared.ErrCodeBadRequest, "method not allowed")
		return
	}
	if s.MITMHandler == nil {
		writeError(w, http.StatusNotFound, shared.ErrCodeNotFound, "MITM not configured")
		return
	}
	s.MITMHandler.SetEnabled(true)
	s.publishMITM()
	if err := s.persistMITMState(); err != nil {
		writeError(w, http.StatusInternalServerError, shared.ErrCodeInternal, err.Error())
		return
	}
	s.EventHub.Emit(&shared.Event{
		Type:      shared.EventMITMEnabled,
		Timestamp: time.Now(),
	})
	writeJSON(w, http.StatusOK, map[string]bool{"enabled": true})
}

// handleMITMDisable responds to POST /v1/mitm/disable.
func (s *Server) handleMITMDisable(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, shared.ErrCodeBadRequest, "method not allowed")
		return
	}
	if s.MITMHandler == nil {
		writeError(w, http.StatusNotFound, shared.ErrCodeNotFound, "MITM not configured")
		return
	}
	s.MITMHandler.SetEnabled(false)
	s.publishMITM()
	if err := s.persistMITMState(); err != nil {
		writeError(w, http.StatusInternalServerError, shared.ErrCodeInternal, err.Error())
		return
	}
	s.EventHub.Emit(&shared.Event{
		Type:      shared.EventMITMDisabled,
		Timestamp: time.Now(),
	})
	writeJSON(w, http.StatusOK, map[string]bool{"enabled": false})
}

// handleMITMStatus responds to GET /v1/mitm/status.
func (s *Server) handleMITMStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, shared.ErrCodeBadRequest, "method not allowed")
		return
	}
	if s.MITMHandler == nil {
		writeError(w, http.StatusNotFound, shared.ErrCodeNotFound, "MITM not configured")
		return
	}
	resp := shared.MITMStatusResponse{
		Enabled:          s.MITMHandler.Enabled(),
		CertInstalled:    s.MITMHandler.CertInstalled(),
		AllowPatterns:    s.MITMHandler.Matcher.AllowPatterns(),
		DenyPatterns:     s.MITMHandler.Matcher.DenyPatterns(),
		EmptyAllowDenies: true,
	}
	writeJSON(w, http.StatusOK, resp)
}

// handleMITMCert responds to GET /v1/mitm/cert.
func (s *Server) handleMITMCert(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, shared.ErrCodeBadRequest, "method not allowed")
		return
	}
	if s.MITMHandler == nil {
		writeError(w, http.StatusNotFound, shared.ErrCodeNotFound, "MITM not configured")
		return
	}
	w.Header().Set("Content-Type", "application/x-pem-file")
	w.Header().Set("Content-Disposition", "attachment; filename=rootCA.pem")
	w.Write(s.MITMHandler.GetCertPEM())
}

// handleMITMAllow responds to POST/GET/DELETE /v1/mitm/allow.
func (s *Server) handleMITMAllow(w http.ResponseWriter, r *http.Request) {
	if s.MITMHandler == nil {
		writeError(w, http.StatusNotFound, shared.ErrCodeNotFound, "MITM not configured")
		return
	}

	switch r.Method {
	case http.MethodGet:
		patterns := s.MITMHandler.Matcher.AllowPatterns()
		if patterns == nil {
			patterns = []string{}
		}
		writeJSON(w, http.StatusOK, map[string][]string{"patterns": patterns})

	case http.MethodPost:
		var req shared.MITMDomainRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "invalid JSON body",
				shared.ErrorDetail{Field: "body", Message: "expected JSON with pattern field"})
			return
		}
		if req.Pattern == "" {
			writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "pattern is required",
				shared.ErrorDetail{Field: "pattern", Message: "must be a non-empty string"})
			return
		}
		normalized, ok := mitm.NormalizeHostPattern(req.Pattern)
		if !ok {
			writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "invalid host pattern",
				shared.ErrorDetail{Field: "pattern", Message: "must be a valid hostname, wildcard pattern, or IP address"})
			return
		}
		prev := s.MITMHandler.Matcher.AllowPatterns()
		s.MITMHandler.Matcher.AddAllow(normalized)
		if err := s.persistMITMState(); err != nil {
			s.MITMHandler.Matcher.SetAllow(prev)
			writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, err.Error())
			return
		}
		s.publishMITM()
		writeJSON(w, http.StatusOK, map[string]string{"pattern": normalized, "action": "added"})

	case http.MethodDelete:
		pattern := r.URL.Query().Get("pattern")
		if pattern == "" {
			writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "pattern query parameter is required")
			return
		}
		prev := s.MITMHandler.Matcher.AllowPatterns()
		s.MITMHandler.Matcher.RemoveAllow(pattern)
		if err := s.persistMITMState(); err != nil {
			s.MITMHandler.Matcher.SetAllow(prev)
			writeError(w, http.StatusInternalServerError, shared.ErrCodeInternal, err.Error())
			return
		}
		s.publishMITM()
		writeJSON(w, http.StatusOK, map[string]string{"pattern": pattern, "action": "removed"})

	default:
		writeError(w, http.StatusMethodNotAllowed, shared.ErrCodeBadRequest, "method not allowed")
	}
}

// handleMITMCertInstalled responds to POST /v1/mitm/cert-installed.
// Body: { "installed": bool }
// Notifies the daemon that the CA certificate was installed or uninstalled
// in the system trust store.
func (s *Server) handleMITMCertInstalled(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, shared.ErrCodeBadRequest, "method not allowed")
		return
	}
	if s.MITMHandler == nil {
		writeError(w, http.StatusNotFound, shared.ErrCodeNotFound, "MITM not configured")
		return
	}

	var req struct {
		Installed bool `json:"installed"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "invalid JSON body",
			shared.ErrorDetail{Field: "body", Message: "expected JSON with installed field"})
		return
	}

	s.MITMHandler.SetCertInstalled(req.Installed)
	writeJSON(w, http.StatusOK, map[string]bool{"certInstalled": req.Installed})
}

// handleMITMDeny responds to POST/GET/DELETE /v1/mitm/deny.
func (s *Server) handleMITMDeny(w http.ResponseWriter, r *http.Request) {
	if s.MITMHandler == nil {
		writeError(w, http.StatusNotFound, shared.ErrCodeNotFound, "MITM not configured")
		return
	}

	switch r.Method {
	case http.MethodGet:
		patterns := s.MITMHandler.Matcher.DenyPatterns()
		if patterns == nil {
			patterns = []string{}
		}
		writeJSON(w, http.StatusOK, map[string][]string{"patterns": patterns})

	case http.MethodPost:
		var req shared.MITMDomainRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "invalid JSON body",
				shared.ErrorDetail{Field: "body", Message: "expected JSON with pattern field"})
			return
		}
		if req.Pattern == "" {
			writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "pattern is required",
				shared.ErrorDetail{Field: "pattern", Message: "must be a non-empty string"})
			return
		}
		normalized, ok := mitm.NormalizeHostPattern(req.Pattern)
		if !ok {
			writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "invalid host pattern",
				shared.ErrorDetail{Field: "pattern", Message: "must be a valid hostname, wildcard pattern, or IP address"})
			return
		}
		prev := s.MITMHandler.Matcher.DenyPatterns()
		s.MITMHandler.Matcher.AddDeny(normalized)
		if err := s.persistMITMState(); err != nil {
			s.MITMHandler.Matcher.SetDeny(prev)
			writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, err.Error())
			return
		}
		s.publishMITM()
		writeJSON(w, http.StatusOK, map[string]string{"pattern": normalized, "action": "added"})

	case http.MethodDelete:
		pattern := r.URL.Query().Get("pattern")
		if pattern == "" {
			writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "pattern query parameter is required")
			return
		}
		prev := s.MITMHandler.Matcher.DenyPatterns()
		s.MITMHandler.Matcher.RemoveDeny(pattern)
		if err := s.persistMITMState(); err != nil {
			s.MITMHandler.Matcher.SetDeny(prev)
			writeError(w, http.StatusInternalServerError, shared.ErrCodeInternal, err.Error())
			return
		}
		s.publishMITM()
		writeJSON(w, http.StatusOK, map[string]string{"pattern": pattern, "action": "removed"})

	default:
		writeError(w, http.StatusMethodNotAllowed, shared.ErrCodeBadRequest, "method not allowed")
	}
}
