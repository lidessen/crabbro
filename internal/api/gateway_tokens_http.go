package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/lidessen/crabbro/internal/gateway/ledger"
	"github.com/lidessen/crabbro/internal/shared"
)

func decodeStrictJSON(w http.ResponseWriter, r *http.Request, dst any) bool {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dst); err != nil {
		writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "invalid JSON body")
		return false
	}
	var extra any
	if decoder.Decode(&extra) != io.EOF {
		writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "invalid JSON body")
		return false
	}
	return true
}

func writeGatewayTokenError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ledger.ErrTokenNotFound):
		writeError(w, http.StatusNotFound, shared.ErrCodeNotFound, err.Error())
	case errors.Is(err, ledger.ErrTokenExists):
		writeError(w, http.StatusConflict, shared.ErrCodeBadRequest, err.Error())
	default:
		writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, err.Error())
	}
}

func (s *Server) handleGatewayTokens(w http.ResponseWriter, r *http.Request) {
	gw := s.currentGateway()
	if gw == nil {
		if r.Method == http.MethodGet {
			writeJSON(w, http.StatusOK, shared.GatewayTokenListResponse{Tokens: []shared.GatewayTokenSummary{}})
			return
		}
		writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "gateway is not enabled")
		return
	}

	switch r.Method {
	case http.MethodGet:
		resp, err := gw.ListTokens()
		if err != nil {
			writeError(w, http.StatusInternalServerError, shared.ErrCodeInternal, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, resp)
	case http.MethodPost:
		var req shared.GatewayTokenCreateRequest
		if !decodeStrictJSON(w, r, &req) {
			return
		}
		resp, err := gw.CreateToken(req)
		if err != nil {
			writeGatewayTokenError(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, resp)
	default:
		writeError(w, http.StatusMethodNotAllowed, shared.ErrCodeBadRequest, "method not allowed")
	}
}

func (s *Server) handleGatewayTokenByID(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/v1/gateway/tokens/")
	parts := strings.Split(rest, "/")
	if len(parts) == 0 || parts[0] == "" || len(parts) > 2 {
		writeError(w, http.StatusNotFound, shared.ErrCodeNotFound, "unknown gateway token endpoint")
		return
	}
	id := parts[0]
	action := ""
	if len(parts) == 2 {
		action = parts[1]
	}

	gw := s.currentGateway()
	if gw == nil {
		writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "gateway is not enabled")
		return
	}

	switch action {
	case "":
		switch r.Method {
		case http.MethodGet:
			tok, err := gw.GetToken(id)
			if err != nil {
				writeGatewayTokenError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, tok)
		case http.MethodPatch:
			var req shared.GatewayTokenUpdateRequest
			if !decodeStrictJSON(w, r, &req) {
				return
			}
			tok, err := gw.UpdateToken(id, req)
			if err != nil {
				writeGatewayTokenError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, tok)
		case http.MethodDelete:
			if err := gw.DeleteToken(id); err != nil {
				writeGatewayTokenError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": id})
		default:
			writeError(w, http.StatusMethodNotAllowed, shared.ErrCodeBadRequest, "method not allowed")
		}
	case "toggle":
		if r.Method != http.MethodPost {
			writeError(w, http.StatusMethodNotAllowed, shared.ErrCodeBadRequest, "method not allowed")
			return
		}
		var req shared.GatewayTokenToggleRequest
		if !decodeStrictJSON(w, r, &req) {
			return
		}
		tok, err := gw.ToggleToken(id, req.Enabled)
		if err != nil {
			writeGatewayTokenError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, tok)
	case "rotate":
		if r.Method != http.MethodPost {
			writeError(w, http.StatusMethodNotAllowed, shared.ErrCodeBadRequest, "method not allowed")
			return
		}
		resp, err := gw.RotateToken(id)
		if err != nil {
			writeGatewayTokenError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, resp)
	default:
		writeError(w, http.StatusNotFound, shared.ErrCodeNotFound, "unknown gateway token action")
	}
}
