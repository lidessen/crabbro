package api

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"

	"github.com/lidessen/crabbro/internal/gateway/ledger"
	"github.com/lidessen/crabbro/internal/gateway/provider"
	"github.com/lidessen/crabbro/internal/gateway/quota"
	"github.com/lidessen/crabbro/internal/shared"
	wire "github.com/lidessen/crabbro/pkg/api"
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

func (s *Server) handleGatewayProviders(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, shared.ErrCodeBadRequest, "method not allowed")
		return
	}
	reg := s.Providers
	if gw := s.currentGateway(); gw != nil && gw.Providers != nil {
		reg = gw.Providers
	}
	if reg == nil {
		reg = provider.DefaultRegistry
	}
	specs := reg.List()
	out := make([]shared.GatewayProviderStatus, 0, len(specs))
	for _, p := range specs {
		methods := make([]string, 0, len(p.PluginAuthMethods))
		for _, m := range p.PluginAuthMethods {
			methods = append(methods, string(m.Kind))
		}
		if len(methods) == 0 {
			methods = append(methods, string(provider.APIKey))
		}
		defEndpoints := append([]string{}, p.DefaultEndpoints...)
		if defEndpoints == nil {
			defEndpoints = []string{}
		}
		item := shared.GatewayProviderStatus{
			ID:               p.ID,
			DisplayName:      p.DisplayName,
			Source:           "builtin",
			AuthMethods:      methods,
			DefaultBaseURL:   p.DefaultBaseURL,
			DefaultEndpoints: defEndpoints,
			DefaultModels:    append([]string(nil), p.DefaultModels...),
			Billing:          p.Billing.Clone(),
			NativeAnthropic:  p.Quirks.NativeAnthropic,
		}
		if owner, isPlugin := reg.Owner(p.ID); isPlugin {
			item.Source = "plugin"
			item.PluginID = owner
			if s.Plugins != nil {
				if rt, ok := s.Plugins.ProviderRuntimeInfo(p.ID); ok {
					item.HasAttemptHook = rt.HasAttemptHook
					item.HasQuotaProbe = rt.HasQuotaProbe || rt.QuotaProbe != nil
				}
			}
		}
		if len(p.Endpoints) > 0 {
			eps := make(map[string]shared.GatewayProviderEndpoint, len(p.Endpoints))
			for proto, ep := range p.Endpoints {
				eps[proto] = shared.GatewayProviderEndpoint{
					BaseURL:    ep.BaseURL,
					AuthHeader: ep.AuthHeader,
					AuthPrefix: ep.AuthPrefix,
					APIVersion: ep.APIVersion,
				}
			}
			item.Endpoints = eps
		}
		if len(p.Models) > 0 {
			mods := make(map[string]shared.GatewayProviderModel, len(p.Models))
			for modelID, mod := range p.Models {
				mods[modelID] = shared.GatewayProviderModel{
					Endpoints:       append([]string(nil), mod.Endpoints...),
					ModelFamily:     mod.ModelFamily,
					Tier:            mod.Tier,
					CodingScore:     mod.CodingScore,
					ContextWindow:   mod.ContextWindow,
					MaxOutputTokens: mod.MaxOutputTokens,
					CacheTTL:        mod.CacheTTL,
				}
			}
			item.Models = mods
		}
		out = append(out, item)
	}
	writeJSON(w, http.StatusOK, shared.GatewayProviderListResponse{Providers: out})
}

func (s *Server) handleGatewayPlanAction(w http.ResponseWriter, r *http.Request) {
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/v1/gateway/plans/"), "/")
	reset := len(parts) == 2 && parts[1] == "reset-cooldown"
	metadata := len(parts) == 2 && parts[1] == "metadata"
	keyAction := len(parts) == 3 && parts[1] == "keys" && (parts[2] == "disable" || parts[2] == "enable")
	if len(parts) == 0 || parts[0] == "" || (!reset && !metadata && !keyAction) {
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
	if metadata {
		var req shared.GatewayPlanMetadataRequest
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "invalid JSON body")
			return
		}
		var extra any
		if decoder.Decode(&extra) != io.EOF {
			writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "invalid JSON body")
			return
		}
		status, err := gw.UpdatePlanMetadata(parts[0], req)
		if err != nil {
			code := http.StatusBadRequest
			if errors.Is(err, os.ErrNotExist) || strings.Contains(err.Error(), "not found") {
				code = http.StatusNotFound
				writeError(w, code, shared.ErrCodeNotFound, err.Error())
				return
			}
			writeError(w, code, shared.ErrCodeBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, status)
		return
	}
	var body struct {
		CredentialRef string `json:"credentialRef"`
		Model         string `json:"model"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	err := decoder.Decode(&body)
	if err == nil {
		var extra any
		if decoder.Decode(&extra) != io.EOF {
			err = errors.New("trailing JSON")
		}
	} else if err == io.EOF && reset {
		err = nil
	}
	if err != nil || (keyAction && strings.TrimSpace(body.CredentialRef) == "") {
		writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "invalid JSON body or credentialRef")
		return
	}
	if keyAction {
		disabled := parts[2] == "disable"
		if err := gw.SetKeyDisabled(parts[0], body.CredentialRef, disabled); err != nil {
			writeError(w, http.StatusNotFound, shared.ErrCodeNotFound, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"plan": parts[0], "credentialRef": body.CredentialRef, "disabled": disabled})
		return
	}
	if strings.TrimSpace(body.CredentialRef) != "" {
		if err := gw.ResetKeyCooldown(parts[0], body.CredentialRef, body.Model); err != nil {
			writeError(w, http.StatusNotFound, shared.ErrCodeNotFound, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"plan": parts[0], "credentialRef": body.CredentialRef, "model": body.Model, "reset": true})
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

func (s *Server) handleGatewaySessionFamilies(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, shared.ErrCodeBadRequest, "method not allowed")
		return
	}
	key := strings.TrimSpace(r.PathValue("key"))
	gw := s.currentGateway()
	if key == "" || gw == nil {
		writeError(w, http.StatusNotFound, shared.ErrCodeNotFound, "unknown gateway session")
		return
	}
	resp, ok := gw.SessionFamilies(key)
	if !ok {
		writeError(w, http.StatusNotFound, shared.ErrCodeNotFound, "unknown gateway session")
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func hasQueryInclude(raw, target string) bool {
	for _, part := range strings.Split(raw, ",") {
		if strings.TrimSpace(part) == target {
			return true
		}
	}
	return false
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
	client := r.URL.Query().Get("client")
	includeTrend := hasQueryInclude(r.URL.Query().Get("include"), "trend")
	gw := s.currentGateway()
	if gw == nil {
		writeJSON(w, http.StatusOK, shared.GatewayUsageResponse{
			Window:  window,
			Buckets: []shared.GatewayUsageBucket{},
		})
		return
	}
	var (
		resp shared.GatewayUsageResponse
		err  error
	)
	if includeTrend {
		resp, err = gw.UsageWithTrendFiltered(window, plan, client)
	} else {
		resp, err = gw.UsageFiltered(window, plan, client)
	}
	writeGatewayUsage(w, window, includeTrend, resp, err)
}

func writeGatewayUsage(w http.ResponseWriter, window string, includeTrend bool, resp shared.GatewayUsageResponse, err error) {
	if err != nil {
		if includeTrend && errors.Is(err, ledger.ErrTrendUnavailable) {
			log.Printf("api: gateway usage trend unavailable for window=%s: %v", window, err)
			writeJSON(w, http.StatusOK, resp)
			return
		}
		writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleGatewayPoliciesUsage(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, shared.ErrCodeBadRequest, "method not allowed")
		return
	}
	gw := s.currentGateway()
	if gw == nil {
		writeJSON(w, http.StatusOK, shared.GatewayPolicyUsageResponse{Buckets: []shared.GatewayPolicyUsageBucket{}})
		return
	}
	writeJSON(w, http.StatusOK, gw.PolicyUsage())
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

func (s *Server) handleGatewayResetHistory(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, shared.ErrCodeBadRequest, "method not allowed")
		return
	}
	gw := s.currentGateway()
	if gw == nil {
		writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "gateway is not enabled")
		return
	}
	query := r.URL.Query()
	limit := 100
	if raw := query.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 500 {
			writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "limit must be between 1 and 500")
			return
		}
		limit = n
	}
	var before int64
	if raw := query.Get("before"); raw != "" {
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || id <= 0 {
			writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "before must be a positive history ID")
			return
		}
		before = id
	}
	attempts, err := gw.Ledger.ResetHistory(r.Context(), query.Get("plan"), before, limit)
	if err != nil {
		writeError(w, http.StatusInternalServerError, shared.ErrCodeInternal, "reset history unavailable")
		return
	}
	writeJSON(w, http.StatusOK, wire.GatewayResetHistoryResponse{Attempts: attempts})
}

func (s *Server) handleGatewayResetGuards(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, shared.ErrCodeBadRequest, "method not allowed")
		return
	}
	gw := s.currentGateway()
	if gw == nil {
		writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "gateway is not enabled")
		return
	}
	guards, err := gw.Quotas.ResetGuards()
	if err != nil {
		writeError(w, http.StatusInternalServerError, shared.ErrCodeInternal, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, wire.GatewayResetGuardsResponse{Guards: guards})
}

func (s *Server) handleGatewayResetGuardClear(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodDelete {
		writeError(w, http.StatusMethodNotAllowed, shared.ErrCodeBadRequest, "method not allowed")
		return
	}
	gw := s.currentGateway()
	if gw == nil {
		writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "gateway is not enabled")
		return
	}
	err := gw.Quotas.ClearResetGuard(r.PathValue("id"))
	switch {
	case err == nil:
		w.WriteHeader(http.StatusNoContent)
	case errors.Is(err, quota.ErrResetGuardID):
		writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, err.Error())
	case errors.Is(err, quota.ErrResetGuardNotFound):
		writeError(w, http.StatusNotFound, shared.ErrCodeNotFound, err.Error())
	case errors.Is(err, quota.ErrResetInFlight):
		writeError(w, http.StatusConflict, shared.ErrCodeBadRequest, err.Error())
	default:
		writeError(w, http.StatusInternalServerError, shared.ErrCodeInternal, err.Error())
	}
}

// ErrGatewayRunning indicates a conflicting start request.
var ErrGatewayRunning = errors.New("gateway already running")

// ErrInvalidGatewayAddress identifies a malformed listen address.
var ErrInvalidGatewayAddress = errors.New("invalid gateway listen address")

// GatewayStartRequest is the /v1/gateway/start payload. The gateway bearer
// token is always inherited from the daemon's configured gateway token
// (or ~/.crabbro/gateway.token) and is never supplied over the control API.
type GatewayStartRequest struct {
	ListenAddr     string   `json:"listenAddr"`
	TrustedProxies []string `json:"trustedProxies,omitempty"`
	Restart        bool     `json:"restart,omitempty"`
	Persist        bool     `json:"persist,omitempty"`
}

func (s *Server) handleGatewayStart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, 405, shared.ErrCodeBadRequest, "method not allowed")
		return
	}
	if s.StartGateway == nil {
		writeError(w, 501, shared.ErrCodeInternal, "gateway start unavailable")
		return
	}
	var req GatewayStartRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		writeError(w, 400, shared.ErrCodeBadRequest, "invalid JSON body")
		return
	}
	status, err := s.StartGateway(r.Context(), req)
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
