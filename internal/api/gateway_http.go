package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/lidessen/crabbro/internal/gateway/quota"
	"github.com/lidessen/crabbro/internal/shared"
)

func (s *Server) handleGatewayStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, shared.ErrCodeBadRequest, "method not allowed")
		return
	}
	gw := s.currentGateway()
	if gw == nil {
		writeJSON(w, http.StatusOK, shared.GatewayStatusResponse{Enabled: false})
		return
	}
	writeJSON(w, http.StatusOK, gw.Status())
}

func (s *Server) handleGatewayPlans(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, shared.ErrCodeBadRequest, "method not allowed")
		return
	}
	gw := s.currentGateway()
	if gw == nil {
		writeJSON(w, http.StatusOK, shared.GatewayPlanListResponse{Plans: []shared.GatewayPlanStatus{}})
		return
	}
	writeJSON(w, http.StatusOK, gw.Plans())
}

func (s *Server) handleGatewayPlanAction(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/v1/gateway/plans/")
	parts := strings.Split(rest, "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] != "reset-cooldown" {
		writeError(w, http.StatusNotFound, shared.ErrCodeNotFound, "unknown gateway plan action")
		return
	}
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, shared.ErrCodeBadRequest, "method not allowed")
		return
	}
	gw := s.currentGateway()
	if gw == nil {
		writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "gateway is not enabled")
		return
	}
	if err := gw.ResetCooldown(parts[0]); err != nil {
		writeError(w, http.StatusNotFound, shared.ErrCodeNotFound, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"plan": parts[0], "reset": true})
}

func (s *Server) handleGatewayRoutes(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, shared.ErrCodeBadRequest, "method not allowed")
		return
	}
	gw := s.currentGateway()
	if gw == nil {
		writeJSON(w, http.StatusOK, shared.GatewayRouteListResponse{Routes: []shared.GatewayRouteStatus{}})
		return
	}
	writeJSON(w, http.StatusOK, gw.Routes())
}

func (s *Server) handleGatewayUsage(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, shared.ErrCodeBadRequest, "method not allowed")
		return
	}
	window := r.URL.Query().Get("window")
	if window == "" {
		window = "24h"
	}
	plan := r.URL.Query().Get("plan")
	gw := s.currentGateway()
	if gw == nil {
		writeJSON(w, http.StatusOK, shared.GatewayUsageResponse{
			Window:  window,
			Buckets: []shared.GatewayUsageBucket{},
		})
		return
	}
	resp, err := gw.Usage(window, plan)
	if err != nil {
		writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleGatewayPreview(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, shared.ErrCodeBadRequest, "method not allowed")
		return
	}
	gw := s.currentGateway()
	if gw == nil {
		writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "gateway is not enabled")
		return
	}
	var req shared.GatewayPreviewRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "invalid JSON body")
		return
	}
	writeJSON(w, http.StatusOK, gw.Preview(r.Context(), req))
}

func (s *Server) handleGatewayReload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, shared.ErrCodeBadRequest, "method not allowed")
		return
	}
	gw := s.currentGateway()
	if gw == nil {
		writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "gateway is not enabled")
		return
	}
	diags, complete := gw.Reload()
	writeJSON(w, http.StatusOK, map[string]any{"complete": complete, "diagnostics": diags})
}

func (s *Server) handleGatewayQuotaRefresh(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, shared.ErrCodeBadRequest, "method not allowed")
		return
	}
	gw := s.currentGateway()
	if gw == nil {
		writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "gateway is not enabled")
		return
	}
	gw.Quotas.Refresh(r.Context(), gw.Config.Snapshot().AllPlans)
	writeJSON(w, http.StatusOK, gw.Plans())
}

// handleGatewayQuotaReset redeems at most one reset coupon for one plan via
// POST /v1/gateway/quotas/reset. The response never contains provider coupon
// identifiers, only the selected window scope and its sanitized expiry.
func (s *Server) handleGatewayQuotaReset(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, shared.ErrCodeBadRequest, "method not allowed")
		return
	}
	gw := s.currentGateway()
	if gw == nil {
		writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "gateway is not enabled")
		return
	}
	var req shared.GatewayQuotaResetRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil || strings.TrimSpace(req.Plan) == "" {
		writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "invalid JSON body: plan is required")
		return
	}
	if err := quota.NormalizeResetScope(req.Scope); err != nil {
		writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, err.Error())
		return
	}
	out := gw.ResetQuota(r.Context(), req)
	if out.Error != "" && isResetPlanError(out.Error) {
		writeError(w, http.StatusNotFound, shared.ErrCodeNotFound, out.Error)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// isResetPlanError reports whether a redemption error is a missing-plan error.
func isResetPlanError(msg string) bool {
	return strings.Contains(msg, "not found")
}

// ErrGatewayRunning indicates a conflicting start request.
var ErrGatewayRunning = errors.New("gateway already running")

// ErrInvalidGatewayAddress identifies a malformed listen address.
var ErrInvalidGatewayAddress = errors.New("invalid gateway listen address")

func (s *Server) handleGatewayStart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, 405, shared.ErrCodeBadRequest, "method not allowed")
		return
	}
	if s.StartGateway == nil {
		writeError(w, 501, shared.ErrCodeInternal, "gateway start unavailable")
		return
	}
	var req struct {
		ListenAddr string `json:"listenAddr"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		writeError(w, 400, shared.ErrCodeBadRequest, "invalid JSON body")
		return
	}
	status, err := s.StartGateway(r.Context(), req.ListenAddr)
	if err != nil {
		code := 500
		if errors.Is(err, ErrGatewayRunning) {
			code = 409
		}
		if errors.Is(err, ErrInvalidGatewayAddress) {
			code = 400
		}
		writeError(w, code, shared.ErrCodeBadRequest, err.Error())
		return
	}
	writeJSON(w, 200, status)
}
func (s *Server) handleGatewayStop(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, 405, shared.ErrCodeBadRequest, "method not allowed")
		return
	}
	if s.StopGateway == nil {
		writeError(w, 501, shared.ErrCodeInternal, "gateway stop unavailable")
		return
	}
	status, err := s.StopGateway(r.Context())
	if err != nil {
		writeError(w, 500, shared.ErrCodeInternal, err.Error())
		return
	}
	writeJSON(w, 200, status)
}
