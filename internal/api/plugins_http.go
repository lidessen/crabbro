package api

import (
	"encoding/json"
	"net/http"
	"sort"
	"strings"

	"github.com/lidessen/crabbro/internal/rule"
	"github.com/lidessen/crabbro/internal/shared"
	wire "github.com/lidessen/crabbro/pkg/api"
)

func (s *Server) handlePluginHost(w http.ResponseWriter, r *http.Request) {
	if s.Plugins == nil {
		writeJSON(w, http.StatusOK, map[string]any{"running": false, "workers": 0})
		return
	}
	writeJSON(w, http.StatusOK, s.Plugins.Status())
}

func (s *Server) handleUnifiedPlugins(w http.ResponseWriter, r *http.Request) {
	filter, err := wire.NormalizeInterfaceFilter(r.URL.Query().Get("interface"))
	if err != nil {
		writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, err.Error())
		return
	}
	nativeAvailable := s.Plugins != nil
	openCodeAvailable := s.OpenCode != nil
	openCodeStatus := "unavailable"
	if openCodeAvailable {
		openCodeStatus = "available"
	}
	nativePlugins := []wire.Plugin{}
	if nativeAvailable {
		if listed := s.Plugins.List(); listed != nil {
			nativePlugins = listed
		}
	}
	resp := wire.UnifiedPluginsResponse{
		Plugins:           []wire.Plugin{},
		Items:             []wire.UnifiedPluginJSON{},
		InterfaceFilter:   filter,
		NativeAvailable:   nativeAvailable,
		OpenCodeAvailable: openCodeAvailable,
		OpenCodeStatus:    openCodeStatus,
	}
	if filter != wire.PluginInterfaceOpenCode {
		resp.Plugins = nativePlugins
	}
	items := make([]wire.UnifiedPluginJSON, 0, len(nativePlugins))
	if filter != wire.PluginInterfaceOpenCode && nativeAvailable {
		for _, p := range nativePlugins {
			items = append(items, wire.BuildNativeUnifiedPlugin(p))
		}
	}
	if filter != wire.PluginInterfaceNative && openCodeAvailable {
		for _, p := range s.OpenCode.List() {
			items = append(items, wire.BuildOpenCodeUnifiedPlugin(normalizeOpenCodeProvider(p)))
		}
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].Name != items[j].Name {
			return items[i].Name < items[j].Name
		}
		return items[i].Key < items[j].Key
	})
	if len(items) > 0 {
		resp.Items = items
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handlePlugins(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		if s.Plugins == nil && s.OpenCode == nil {
			writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "plugins are not configured")
			return
		}
		s.handleUnifiedPlugins(w, r)
		return
	}
	if s.Plugins == nil {
		writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "plugins are not configured")
		return
	}
	switch r.Method {
	case http.MethodPost:
		var body struct {
			Path   string `json:"path"`
			Enable bool   `json:"enable"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Path == "" {
			writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "path is required")
			return
		}
		rec, err := s.Plugins.Install(body.Path, body.Enable)
		if err != nil {
			writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "install failed")
			return
		}
		writeJSON(w, http.StatusOK, rec)
	default:
		writeError(w, http.StatusMethodNotAllowed, shared.ErrCodeBadRequest, "method not allowed")
	}
}

func (s *Server) handlePluginByID(w http.ResponseWriter, r *http.Request) {
	if s.Plugins == nil {
		writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "plugins are not configured")
		return
	}
	rest := strings.TrimPrefix(r.URL.Path, "/v1/plugins/")
	parts := strings.Split(rest, "/")
	id := parts[0]
	if id == "" {
		writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "plugin id is required")
		return
	}
	if len(parts) == 1 && r.Method == http.MethodGet {
		desc, err := s.Plugins.Describe(id)
		if err != nil {
			writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "inspect failed")
			return
		}
		writeJSON(w, http.StatusOK, desc)
		return
	}
	if len(parts) == 1 && r.Method == http.MethodDelete {
		if err := s.Plugins.Uninstall(id); err != nil {
			writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "uninstall failed")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"removed": id})
		return
	}
	if len(parts) == 2 && (parts[1] == "enable" || parts[1] == "disable") && r.Method == http.MethodPost {
		enabled := parts[1] == "enable"
		if err := s.Plugins.SetEnabled(id, enabled); err != nil {
			writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"id": id, "enabled": enabled})
		return
	}
	if len(parts) >= 2 && parts[1] == "tools" && r.Method == http.MethodGet {
		desc, err := s.Plugins.Describe(id)
		if err != nil {
			writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "tools failed")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"tools": desc["tools"]})
		return
	}
	if len(parts) >= 2 && parts[1] == "instances" {
		s.handlePluginInstances(w, r, id, parts[2:])
		return
	}
	if len(parts) >= 4 && parts[1] == "instances" {
		return
	}
	writeError(w, http.StatusNotFound, shared.ErrCodeNotFound, "unknown plugin route")
}

func (s *Server) handlePluginInstances(w http.ResponseWriter, r *http.Request, id string, rest []string) {
	if len(rest) == 0 && r.Method == http.MethodGet {
		writeJSON(w, http.StatusOK, map[string]any{"instances": s.Plugins.Instances(id)})
		return
	}
	if len(rest) == 0 && r.Method == http.MethodPost {
		var body struct {
			Name        string            `json:"name"`
			Config      map[string]any    `json:"config"`
			Credentials map[string]string `json:"credentials"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Name == "" {
			writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "instance name is required")
			return
		}
		if err := s.Plugins.AddInstance(id, body.Name, body.Config, body.Credentials); err != nil {
			writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "instance rejected")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"plugin": id, "instance": body.Name})
		return
	}
	if len(rest) >= 3 && rest[1] == "tools" && r.Method == http.MethodPost {
		var body struct {
			Arguments map[string]any `json:"arguments"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		res, err := s.Plugins.Invoke(r.Context(), rule.InvokeRequest{
			Plugin: id, Instance: rest[0], Capability: rest[2], Kind: "tool", With: body.Arguments,
		})
		if err != nil {
			writeError(w, http.StatusBadGateway, shared.ErrCodeInternal, "invoke failed")
			return
		}
		writeJSON(w, http.StatusOK, res)
		return
	}
	if len(rest) == 2 && (rest[1] == "enable" || rest[1] == "disable") && r.Method == http.MethodPost {
		if err := s.Plugins.SetInstanceEnabled(id, rest[0], rest[1] == "enable"); err != nil {
			writeError(w, http.StatusNotFound, shared.ErrCodeNotFound, "instance not found")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"instance": rest[0], "enabled": rest[1] == "enable"})
		return
	}
	if len(rest) == 1 && r.Method == http.MethodDelete {
		if err := s.Plugins.RemoveInstance(id, rest[0]); err != nil {
			writeError(w, http.StatusNotFound, shared.ErrCodeNotFound, "instance not found")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"removed": rest[0]})
		return
	}
	writeError(w, http.StatusNotFound, shared.ErrCodeNotFound, "unknown instance route")
}
