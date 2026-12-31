package api

import (
	"encoding/json"
	"io"
	"net/http"
	"os"

	gwconfig "github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/rule"
	"github.com/lidessen/crabbro/internal/shared"
)

func (s *Server) handleRulesPreview(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost && r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, shared.ErrCodeBadRequest, "method not allowed")
		return
	}
	var body struct {
		Method string `json:"method"`
		Host   string `json:"host"`
		Path   string `json:"path"`
	}
	if r.Method == http.MethodPost {
		_ = json.NewDecoder(r.Body).Decode(&body)
	}
	if s.RulesDir == nil {
		writeJSON(w, http.StatusOK, rule.Preview{Complete: true, Matched: []string{}, Disabled: []string{}})
		return
	}
	writeJSON(w, http.StatusOK, s.RulesDir.Preview(body.Method, body.Host, body.Path))
}

func (s *Server) handleRulesDiagnose(w http.ResponseWriter, r *http.Request) {
	if s.RulesDir == nil {
		writeJSON(w, http.StatusOK, map[string]any{"complete": true, "diagnostics": []any{}})
		return
	}
	files, complete, err := s.RulesDir.Status()
	if err != nil {
		writeError(w, http.StatusInternalServerError, shared.ErrCodeInternal, "rules directory unreadable")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"complete": complete, "files": files})
}

func (s *Server) handleRulesReload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, shared.ErrCodeBadRequest, "method not allowed")
		return
	}
	if s.RulesDir == nil || s.RuleStore == nil {
		writeJSON(w, http.StatusOK, map[string]any{"complete": true})
		return
	}
	diags, complete := s.RulesDir.Sync(s.RuleStore)
	writeJSON(w, http.StatusOK, map[string]any{"complete": complete, "diagnostics": diags})
}

func isGatewayConfigKind(kind string) bool {
	return kind == gwconfig.KindPlan || kind == gwconfig.KindRoute || kind == gwconfig.KindPolicy
}

// resolveConfigKind validates configuration dispatch before any store is accessed.
func (s *Server) resolveConfigKind(w http.ResponseWriter, kind string) (string, bool) {
	switch kind {
	case "", "rule":
		return "rule", true
	case "scope":
		if s.Inspect == nil || s.Inspect.Durable == nil {
			writeError(w, http.StatusServiceUnavailable, shared.ErrCodeInternal, "scope store unavailable")
			return "", false
		}
		return kind, true
	case gwconfig.KindPlan, gwconfig.KindRoute, gwconfig.KindPolicy:
		return kind, true
	default:
		writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "unknown config kind")
		return "", false
	}
}

func (s *Server) gatewayConfigStore(w http.ResponseWriter) *gwconfig.Store {
	gw := s.currentGateway()
	if gw == nil || gw.Config == nil {
		writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "gateway is not configured")
		return nil
	}
	return gw.Config
}

func (s *Server) handleConfigStatus(w http.ResponseWriter, r *http.Request) {
	kind := r.URL.Query().Get("kind")
	if isGatewayConfigKind(kind) || kind == "gateway" {
		store := s.gatewayConfigStore(w)
		if store == nil {
			return
		}
		files, complete, err := store.Status()
		if err != nil {
			writeError(w, http.StatusInternalServerError, shared.ErrCodeInternal, "gateway config unreadable")
			return
		}
		if isGatewayConfigKind(kind) {
			var filtered []gwconfig.FileStatus
			for _, f := range files {
				if f.Kind == kind {
					filtered = append(filtered, f)
				}
			}
			writeJSON(w, http.StatusOK, map[string]any{"complete": complete, "files": filtered})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"complete": complete, "files": files})
		return
	}
	s.handleRulesDiagnose(w, r)
}

func (s *Server) handleConfigDraft(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	kind, ok := s.resolveConfigKind(w, r.URL.Query().Get("kind"))
	if !ok {
		return
	}
	if isGatewayConfigKind(kind) {
		store := s.gatewayConfigStore(w)
		if store == nil {
			return
		}
		body, err := io.ReadAll(io.LimitReader(r.Body, ruleMaxBody+1))
		if err != nil || id == "" {
			writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "id and body are required")
			return
		}
		if err := store.Draft(kind, id, body); err != nil {
			writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"id": id, "kind": kind, "draft": true})
		return
	}
	if kind == "scope" {
		s.handleScopeDraft(w, r, id)
		return
	}
	if s.RulesDir == nil {
		writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "no rules directory")
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, ruleMaxBody))
	if err != nil || id == "" {
		writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "id and body are required")
		return
	}
	if err := s.RulesDir.Draft(id, body); err != nil {
		writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "draft rejected")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": id, "draft": true})
}

func (s *Server) handleConfigValidate(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	kind, ok := s.resolveConfigKind(w, r.URL.Query().Get("kind"))
	if !ok {
		return
	}
	if isGatewayConfigKind(kind) {
		store := s.gatewayConfigStore(w)
		if store == nil {
			return
		}
		diags := store.ValidateFile(kind, id)
		writeJSON(w, http.StatusOK, map[string]any{"ok": !gwconfig.HasBlockingDiagnostic(diags), "diagnostics": diags})
		return
	}
	if kind == "scope" {
		diags := s.Inspect.Durable.ValidateFile(id)
		writeJSON(w, http.StatusOK, map[string]any{"ok": len(diags) == 0, "diagnostics": diags})
		return
	}
	if s.RulesDir == nil {
		writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "no rules directory")
		return
	}
	offline := r.URL.Query().Get("offline") != "false"
	diags := s.RulesDir.ValidateFile(id, offline, nil)
	writeJSON(w, http.StatusOK, map[string]any{"ok": len(diags) == 0, "diagnostics": diags})
}

func (s *Server) handleConfigCommit(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	kind, ok := s.resolveConfigKind(w, r.URL.Query().Get("kind"))
	if !ok {
		return
	}
	if isGatewayConfigKind(kind) {
		store := s.gatewayConfigStore(w)
		if store == nil {
			return
		}
		if err := store.Commit(kind, id); err != nil {
			writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"id": id, "kind": kind, "committed": true})
		return
	}
	if kind == "scope" {
		if err := s.Inspect.Durable.Commit(id); err != nil {
			writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "commit rejected")
			return
		}
		if s.Sessions != nil {
			s.Sessions.Note("scope_committed", "", "", "", "committed "+id)
		}
		if s.Inspect != nil {
			sid := ""
			if s.Sessions != nil {
				if cur := s.Sessions.Current(); cur != nil {
					sid = cur.ID
				}
			}
			s.emitScope(s.Inspect.Status(sid, false))
		}
		writeJSON(w, http.StatusOK, map[string]any{"id": id, "committed": true})
		return
	}
	if s.RulesDir == nil {
		writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "no rules directory")
		return
	}
	if err := s.RulesDir.Commit(id); err != nil {
		writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "commit rejected")
		return
	}
	if s.RuleStore != nil {
		_, _ = s.RulesDir.Sync(s.RuleStore)
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": id, "committed": true})
}

func (s *Server) handleConfigDiscard(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	kind, ok := s.resolveConfigKind(w, r.URL.Query().Get("kind"))
	if !ok {
		return
	}
	if isGatewayConfigKind(kind) {
		store := s.gatewayConfigStore(w)
		if store == nil {
			return
		}
		if err := store.Discard(kind, id); err != nil {
			if os.IsNotExist(err) {
				writeError(w, http.StatusNotFound, shared.ErrCodeNotFound, "no draft")
				return
			}
			writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"id": id, "kind": kind, "discarded": true})
		return
	}
	if kind == "scope" {
		if err := s.Inspect.Durable.Discard(id); err != nil {
			writeError(w, http.StatusNotFound, shared.ErrCodeNotFound, "no draft")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"id": id, "discarded": true})
		return
	}
	if s.RulesDir == nil {
		writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "no rules directory")
		return
	}
	if err := s.RulesDir.Discard(id); err != nil {
		writeError(w, http.StatusNotFound, shared.ErrCodeNotFound, "no draft")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": id, "discarded": true})
}

const ruleMaxBody = 256 * 1024
