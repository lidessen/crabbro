package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strconv"
	"strings"

	"github.com/lidessen/crabbro/internal/shared"
	wire "github.com/lidessen/crabbro/pkg/api"
)

// OpenCodeService is the control-plane boundary for trusted OpenCode v1
// providers. The daemon wires the concrete provider manager to Server.OpenCode;
// nil disables every OpenCode route with 503 Service Unavailable.
type OpenCodeService interface {
	List() []wire.OpenCodeProviderJSON
	Get(id string) (wire.OpenCodeProviderJSON, bool)
	Install(ctx context.Context, req wire.OpenCodeInstallRequest) (wire.OpenCodeProviderJSON, error)
	SetEnabled(id string, enabled bool) error
	Uninstall(id string) error
	StartLogin(ctx context.Context, idOrProvider string, req wire.OpenCodeAuthStartRequest) (wire.OpenCodeAuthStartResponse, error)
	CompleteLogin(ctx context.Context, idOrProvider string, req wire.OpenCodeAuthCompleteRequest) (wire.OpenCodeAuthCompleteResponse, error)
	CancelLogin(ctx context.Context, sessionID string) error
	Logout(ctx context.Context, idOrProvider string, planID string) error
	EligibleModels(ctx context.Context, idOrProvider string, planID string, refresh bool) (wire.OpenCodeModelsResponse, error)
	ListAccounts(ctx context.Context) ([]wire.OpenCodeAccountStatusJSON, error)
}

func (s *Server) openCodeUnavailable(w http.ResponseWriter) bool {
	if s.OpenCode == nil {
		writeError(w, http.StatusServiceUnavailable, shared.ErrCodeInternal, "opencode providers are not configured")
		return true
	}
	return false
}

func writeOpenCodeError(w http.ResponseWriter, err error) {
	message := "opencode provider operation failed"
	if err != nil && err.Error() != "" {
		message = err.Error()
	}
	if errors.Is(err, os.ErrNotExist) {
		writeError(w, http.StatusNotFound, shared.ErrCodeNotFound, message)
		return
	}
	writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, message)
}

func normalizeOpenCodeProvider(p wire.OpenCodeProviderJSON) wire.OpenCodeProviderJSON {
	if p.Models == nil {
		p.Models = []wire.OpenCodeModelSummaryJSON{}
	}
	if p.AuthMethods == nil {
		p.AuthMethods = []wire.OpenCodeAuthMethodJSON{}
	}
	return p
}

func normalizeOpenCodeAccount(a wire.OpenCodeAccountStatusJSON) wire.OpenCodeAccountStatusJSON {
	if a.EligibleModels == nil {
		a.EligibleModels = []string{}
	}
	return a
}

func (s *Server) handleOpenCodeProviders(w http.ResponseWriter, r *http.Request) {
	if s.openCodeUnavailable(w) {
		return
	}
	switch r.Method {
	case http.MethodGet:
		items := s.OpenCode.List()
		if items == nil {
			items = []wire.OpenCodeProviderJSON{}
		}
		for i := range items {
			items[i] = normalizeOpenCodeProvider(items[i])
		}
		writeJSON(w, http.StatusOK, wire.OpenCodeProviderListResponse{Providers: items})
	case http.MethodPost:
		var req wire.OpenCodeInstallRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "invalid opencode provider install request")
			return
		}
		if !req.Trust {
			writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest,
				"installing an OpenCode provider requires explicit trust: set trust=true to confirm you trust this provider package and its access to credentials")
			return
		}
		if strings.TrimSpace(req.Source) == "" {
			writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "opencode provider source is required")
			return
		}
		provider, err := s.OpenCode.Install(r.Context(), req)
		if err != nil {
			writeOpenCodeError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, normalizeOpenCodeProvider(provider))
	default:
		writeError(w, http.StatusMethodNotAllowed, shared.ErrCodeBadRequest, "method not allowed")
	}
}

func (s *Server) handleOpenCodeAccounts(w http.ResponseWriter, r *http.Request) {
	if s.openCodeUnavailable(w) {
		return
	}
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, shared.ErrCodeBadRequest, "method not allowed")
		return
	}
	accounts, err := s.OpenCode.ListAccounts(r.Context())
	if err != nil {
		writeOpenCodeError(w, err)
		return
	}
	if accounts == nil {
		accounts = []wire.OpenCodeAccountStatusJSON{}
	}
	for i := range accounts {
		accounts[i] = normalizeOpenCodeAccount(accounts[i])
	}
	writeJSON(w, http.StatusOK, wire.OpenCodeAccountListResponse{Accounts: accounts})
}

func (s *Server) handleOpenCodeProviderByID(w http.ResponseWriter, r *http.Request) {
	if s.openCodeUnavailable(w) {
		return
	}
	rest := strings.TrimPrefix(r.URL.Path, "/v1/opencode-providers/")
	parts := strings.Split(rest, "/")
	id := parts[0]
	if id == "" {
		writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "opencode provider id is required")
		return
	}
	switch len(parts) {
	case 1:
		switch r.Method {
		case http.MethodGet:
			provider, ok := s.OpenCode.Get(id)
			if !ok {
				writeError(w, http.StatusNotFound, shared.ErrCodeNotFound, "opencode provider not found")
				return
			}
			writeJSON(w, http.StatusOK, normalizeOpenCodeProvider(provider))
		case http.MethodDelete:
			if err := s.OpenCode.Uninstall(id); err != nil {
				writeOpenCodeError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"removed": id})
		default:
			writeError(w, http.StatusMethodNotAllowed, shared.ErrCodeBadRequest, "method not allowed")
		}
	case 2:
		switch parts[1] {
		case "enable", "disable":
			if r.Method != http.MethodPost {
				writeError(w, http.StatusMethodNotAllowed, shared.ErrCodeBadRequest, "method not allowed")
				return
			}
			enabled := parts[1] == "enable"
			if err := s.OpenCode.SetEnabled(id, enabled); err != nil {
				writeOpenCodeError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"id": id, "enabled": enabled})
		case "models":
			if r.Method != http.MethodGet {
				writeError(w, http.StatusMethodNotAllowed, shared.ErrCodeBadRequest, "method not allowed")
				return
			}
			planID := r.URL.Query().Get("plan")
			refresh := false
			if raw := r.URL.Query().Get("refresh"); raw != "" {
				parsed, err := strconv.ParseBool(raw)
				if err != nil {
					writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "invalid refresh query parameter")
					return
				}
				refresh = parsed
			}
			resp, err := s.OpenCode.EligibleModels(r.Context(), id, planID, refresh)
			if err != nil {
				writeOpenCodeError(w, err)
				return
			}
			if resp.Models == nil {
				resp.Models = []string{}
			}
			writeJSON(w, http.StatusOK, resp)
		default:
			writeError(w, http.StatusNotFound, shared.ErrCodeNotFound, "unknown opencode provider route")
		}
	case 3:
		if parts[1] != "auth" {
			writeError(w, http.StatusNotFound, shared.ErrCodeNotFound, "unknown opencode provider route")
			return
		}
		if r.Method != http.MethodPost {
			writeError(w, http.StatusMethodNotAllowed, shared.ErrCodeBadRequest, "method not allowed")
			return
		}
		switch parts[2] {
		case "start":
			var req wire.OpenCodeAuthStartRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "invalid opencode auth start request")
				return
			}
			if req.MethodIndex < 0 {
				writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "methodIndex must not be negative")
				return
			}
			resp, err := s.OpenCode.StartLogin(r.Context(), id, req)
			if err != nil {
				writeOpenCodeError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, resp)
		case "complete":
			var req wire.OpenCodeAuthCompleteRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "invalid opencode auth complete request")
				return
			}
			if strings.TrimSpace(req.SessionID) == "" {
				writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "sessionId is required")
				return
			}
			resp, err := s.OpenCode.CompleteLogin(r.Context(), id, req)
			if err != nil {
				writeOpenCodeError(w, err)
				return
			}
			if resp.EligibleModels == nil {
				resp.EligibleModels = []string{}
			}
			writeJSON(w, http.StatusOK, resp)
		case "cancel":
			var req wire.OpenCodeAuthCancelRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "invalid opencode auth cancel request")
				return
			}
			if strings.TrimSpace(req.SessionID) == "" {
				writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "sessionId is required")
				return
			}
			if err := s.OpenCode.CancelLogin(r.Context(), req.SessionID); err != nil {
				writeOpenCodeError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"cancelled": true})
		case "logout":
			var req wire.OpenCodeAuthLogoutRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "invalid opencode auth logout request")
				return
			}
			if err := s.OpenCode.Logout(r.Context(), id, req.PlanID); err != nil {
				writeOpenCodeError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"loggedOut": true, "planId": req.PlanID})
		default:
			writeError(w, http.StatusNotFound, shared.ErrCodeNotFound, "unknown opencode auth route")
		}
	default:
		writeError(w, http.StatusNotFound, shared.ErrCodeNotFound, "unknown opencode provider route")
	}
}
