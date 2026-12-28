package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"

	"github.com/lidessen/crabbro/internal/shared"
	wire "github.com/lidessen/crabbro/pkg/api"
)

// Safe sentinel errors for OpenCode service operations. Unknown service errors
// are collapsed to a generic message so raw internal details (including any
// OAuth tokens that might appear in upstream errors) never reach HTTP clients.
var (
	ErrOpenCodeNotFound        = errors.New("opencode provider not found")
	ErrOpenCodeSessionNotFound = errors.New("opencode authentication session not found")
	ErrOpenCodeTrustRequired   = errors.New("opencode provider requires explicit trust")
	ErrOpenCodeInvalidInput    = errors.New("invalid opencode request")
	ErrOpenCodeAuthCancelled   = errors.New("opencode authentication canceled")
	ErrOpenCodeAuthFailed      = errors.New("opencode authentication failed")
	ErrOpenCodeUnavailable     = errors.New("opencode service unavailable")
)

// Shorter aliases for providers that prefer terse sentinel names.
var (
	ErrNotFound      = ErrOpenCodeNotFound
	ErrInvalidInput  = ErrOpenCodeInvalidInput
	ErrTrustRequired = ErrOpenCodeTrustRequired
	ErrAuthCancelled = ErrOpenCodeAuthCancelled
	ErrAuthFailed    = ErrOpenCodeAuthFailed
	ErrUnavailable   = ErrOpenCodeUnavailable
)

// SafePublicError is implemented by OpenCode service errors whose status and
// message are explicitly safe to return to control API clients. Messages are
// still scrubbed for token-like values before being written.
type SafePublicError interface {
	error
	PublicStatus() int
	PublicMessage() string
}

// OpenCodePublicError implements SafePublicError with an optional wrapped cause.
type OpenCodePublicError struct {
	Status  int
	Message string
	Err     error
}

func (e *OpenCodePublicError) Error() string {
	if e.Err != nil {
		return e.Err.Error()
	}
	return e.Message
}

func (e *OpenCodePublicError) Unwrap() error { return e.Err }

func (e *OpenCodePublicError) PublicStatus() int {
	if e.Status < 400 || e.Status > 599 {
		return http.StatusBadRequest
	}
	return e.Status
}

func (e *OpenCodePublicError) PublicMessage() string { return e.Message }

const openCodeGenericErrorMessage = "opencode provider operation failed"

var openCodeSecretPattern = regexp.MustCompile(`(?i)(?:bearer\s+\S+|\b(?:access[_-]?token|refresh[_-]?token|id[_-]?token|session[_-]?token|oauth[_-]?token|api[_-]?key|client[_-]?secret|secret|password|token|refresh|authorization)\s*[:=]\s*["']?[^\s"',;]+|\bya29\.[A-Za-z0-9._-]+|\b1//[A-Za-z0-9._-]+|\beyJ[A-Za-z0-9._-]{8,})`)

func scrubOpenCodePublicMessage(message string) string {
	message = strings.TrimSpace(message)
	if message == "" {
		return ""
	}
	message = openCodeSecretPattern.ReplaceAllString(message, "[redacted]")
	if len(message) > 512 {
		message = strings.TrimSpace(message[:512])
	}
	return message
}

func openCodeErrorCode(status int) string {
	switch {
	case status == http.StatusNotFound:
		return shared.ErrCodeNotFound
	case status == http.StatusUnauthorized:
		return shared.ErrCodeUnauthorized
	case status >= 500:
		return shared.ErrCodeInternal
	default:
		return shared.ErrCodeBadRequest
	}
}

func classifyOpenCodeError(err error) (status int, code, message string) {
	if err == nil {
		return http.StatusInternalServerError, shared.ErrCodeInternal, openCodeGenericErrorMessage
	}
	text := strings.ToLower(err.Error())
	switch {
	case errors.Is(err, ErrOpenCodeSessionNotFound), strings.Contains(text, "session not found"), strings.Contains(text, "unknown session"):
		return http.StatusNotFound, shared.ErrCodeNotFound, "opencode authentication session not found"
	case errors.Is(err, os.ErrNotExist), errors.Is(err, ErrOpenCodeNotFound):
		return http.StatusNotFound, shared.ErrCodeNotFound, "opencode provider not found"
	case errors.Is(err, ErrOpenCodeTrustRequired):
		return http.StatusBadRequest, shared.ErrCodeBadRequest, "opencode provider requires explicit trust"
	case errors.Is(err, ErrOpenCodeInvalidInput):
		return http.StatusBadRequest, shared.ErrCodeBadRequest, "invalid opencode request"
	case errors.Is(err, ErrOpenCodeAuthCancelled):
		return http.StatusBadRequest, shared.ErrCodeBadRequest, "opencode authentication canceled"
	case errors.Is(err, ErrOpenCodeAuthFailed):
		return http.StatusBadRequest, shared.ErrCodeBadRequest, "opencode authentication failed"
	case errors.Is(err, ErrOpenCodeUnavailable):
		return http.StatusServiceUnavailable, shared.ErrCodeInternal, "opencode service unavailable"
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return http.StatusBadRequest, shared.ErrCodeBadRequest, "opencode operation canceled"
	}
	var safe SafePublicError
	if errors.As(err, &safe) {
		status = safe.PublicStatus()
		if status < 400 || status > 599 {
			status = http.StatusBadRequest
		}
		message = scrubOpenCodePublicMessage(safe.PublicMessage())
		if message == "" {
			message = openCodeGenericErrorMessage
		}
		return status, openCodeErrorCode(status), message
	}
	return http.StatusInternalServerError, shared.ErrCodeInternal, openCodeGenericErrorMessage
}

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
	status, code, message := classifyOpenCodeError(err)
	writeError(w, status, code, message)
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
				text := strings.ToLower(err.Error())
				if errors.Is(err, ErrOpenCodeSessionNotFound) || errors.Is(err, ErrOpenCodeNotFound) || errors.Is(err, os.ErrNotExist) ||
					strings.Contains(text, "session not found") || strings.Contains(text, "unknown session") {
					writeError(w, http.StatusNotFound, shared.ErrCodeNotFound, "opencode authentication session not found")
					return
				}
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
