package api

import (
	"encoding/json"
	"io"
	"net/http"

	"github.com/lidessen/crabbro/internal/shared"
)

func (s *Server) handleSettings(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		if s.GetSettings == nil {
			writeError(w, http.StatusNotImplemented, shared.ErrCodeInternal, "settings store unavailable")
			return
		}
		resp, err := s.GetSettings()
		if err != nil {
			writeError(w, http.StatusInternalServerError, shared.ErrCodeInternal, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, resp)
	case http.MethodPatch:
		if s.PatchSettings == nil {
			writeError(w, http.StatusNotImplemented, shared.ErrCodeInternal, "settings update unavailable")
			return
		}
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16))
		decoder.UseNumber()
		decoder.DisallowUnknownFields()
		var req shared.SettingsPatchRequest
		if err := decoder.Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "invalid JSON body")
			return
		}
		var extra any
		if decoder.Decode(&extra) != io.EOF {
			writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "invalid JSON body")
			return
		}
		if len(req.Settings) == 0 {
			writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "settings patch is required")
			return
		}
		resp, err := s.PatchSettings(r.Context(), req.Settings)
		if err != nil {
			writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, resp)
	default:
		writeError(w, http.StatusMethodNotAllowed, shared.ErrCodeBadRequest, "method not allowed")
	}
}
