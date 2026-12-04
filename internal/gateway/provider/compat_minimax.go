package provider

import (
	"bytes"
	"encoding/json"
	"net/url"
	"strings"

	"github.com/lidessen/crabbro/internal/gateway/protocol"
)

type minimaxAnthropicToolsAdapter struct{}

func init() { RegisterCompat(minimaxAnthropicToolsAdapter{}) }

func (minimaxAnthropicToolsAdapter) Name() string { return "minimax-anthropic-tools" }

func (minimaxAnthropicToolsAdapter) Match(ctx CompatContext) bool {
	if ctx.Protocol != protocol.ProtocolAnthropic {
		return false
	}
	provider := strings.ToLower(strings.TrimSpace(ctx.ProviderID))
	plan := strings.ToLower(strings.TrimSpace(ctx.PlanID))
	if provider == "minimax-cn" || provider == "minimax" || plan == "minimax-cn" || plan == "minimax" || strings.HasPrefix(plan, "minimax-") {
		return true
	}
	u, err := url.Parse(strings.TrimSpace(ctx.BaseURL))
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return host == "api.minimaxi.com" || host == "api.minimax.io"
}

func isEmptySchema(raw json.RawMessage) bool {
	if len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return true
	}
	var obj map[string]json.RawMessage
	return json.Unmarshal(raw, &obj) == nil && obj != nil && len(obj) == 0
}

func (minimaxAnthropicToolsAdapter) AdaptRequest(_ CompatContext, body []byte) ([]byte, error) {
	if len(body) == 0 || !bytes.Contains(body, []byte(`"tools"`)) {
		return body, nil
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(body, &top); err != nil {
		return nil, err
	}
	if top == nil {
		return body, nil
	}
	raw, ok := top["tools"]
	if !ok || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return body, nil
	}
	var tools []map[string]json.RawMessage
	if err := json.Unmarshal(raw, &tools); err != nil {
		return nil, err
	}
	if len(tools) == 0 {
		return body, nil
	}
	kept := make([]map[string]json.RawMessage, 0, len(tools))
	removed := make(map[string]bool)
	changed := false
	for _, tool := range tools {
		var typ, name string
		if rawType, ok := tool["type"]; ok {
			if err := json.Unmarshal(rawType, &typ); err != nil {
				return nil, err
			}
		}
		if rawName, ok := tool["name"]; ok {
			if err := json.Unmarshal(rawName, &name); err != nil {
				return nil, err
			}
		}
		if typ != "" && typ != "custom" {
			if isEmptySchema(tool["input_schema"]) {
				if name != "" {
					removed[name] = true
				}
				changed = true
				continue
			}
		} else if isEmptySchema(tool["input_schema"]) {
			if tool == nil {
				tool = make(map[string]json.RawMessage)
			}
			tool["input_schema"] = json.RawMessage(`{"type":"object","properties":{}}`)
			changed = true
		}
		kept = append(kept, tool)
	}
	if !changed {
		return body, nil
	}
	if len(kept) == 0 {
		delete(top, "tools")
		delete(top, "tool_choice")
	} else {
		encoded, err := json.Marshal(kept)
		if err != nil {
			return nil, err
		}
		top["tools"] = encoded
		if rawChoice, ok := top["tool_choice"]; ok {
			var choice struct {
				Type string `json:"type"`
				Name string `json:"name"`
			}
			if err := json.Unmarshal(rawChoice, &choice); err != nil {
				return nil, err
			}
			if choice.Type == "tool" && removed[choice.Name] {
				delete(top, "tool_choice")
			}
		}
	}
	return json.Marshal(top)
}
