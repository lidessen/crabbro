package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/lidessen/crabbro/internal/gateway/protocol"
	"github.com/lidessen/crabbro/pkg/api"
)

type minimaxModule struct{}

func (minimaxModule) Spec() ProviderSpec {
	return ProviderSpec{
		ID:                "minimax-cn",
		DisplayName:       "MiniMax China",
		PluginAuthMethods: []AuthMethodSpec{{Kind: APIKey}},
		Endpoints: map[string]EndpointDefault{
			protocol.ProtocolAnthropic:  {BaseURL: "https://api.minimaxi.com/anthropic"},
			protocol.ProtocolOpenAIChat: {BaseURL: "https://api.minimaxi.com/v1"},
		},
		Models: map[string]ModelDefault{
			"MiniMax-M4": {
				Tier:            "frontier",
				CodingScore:     float64Ptr(0.91),
				ContextWindow:   1000000,
				MaxOutputTokens: 32768,
				Capabilities:    fullCapabilities(),
			},
			"DeepSeek-Flash": {
				Tier:          "strong",
				CodingScore:   float64Ptr(0.89),
				ContextWindow: 1000000,
				Capabilities:  fullCapabilities(),
			},
		},
	}
}
func (minimaxModule) Match(t TargetContext) bool {
	s := strings.ToLower(t.ProviderID + " " + t.PlanID + " " + t.CredentialRef)
	if strings.Contains(s, "minimax") {
		return true
	}
	urls := []string{t.BaseURL}
	for _, u := range t.Endpoints {
		urls = append(urls, u)
	}
	for _, u := range urls {
		u = strings.ToLower(u)
		if strings.Contains(u, "api.minimaxi.com") || strings.Contains(u, "api.minimax.io") {
			return true
		}
	}
	return false
}
func (minimaxModule) AdaptRequest(t TargetContext, b []byte) ([]byte, error) {
	if t.Protocol != protocol.ProtocolAnthropic {
		return b, nil
	}
	return adaptMiniMaxAnthropicTools(b)
}
func isEmptySchema(raw json.RawMessage) bool {
	if len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return true
	}
	var obj map[string]json.RawMessage
	return json.Unmarshal(raw, &obj) == nil && obj != nil && len(obj) == 0
}

func adaptMiniMaxAnthropicTools(body []byte) ([]byte, error) {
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

func (minimaxModule) ProbeQuota(c context.Context, h *http.Client, t TargetContext, k string) (api.RemoteQuotaJSON, error) {
	if h == nil {
		h = DefaultQuotaHTTPClient()
	}
	base, err := ValidateQuotaBaseURL(t.BaseURL)
	if err != nil {
		return api.RemoteQuotaJSON{}, err
	}
	return fetchMiniMax(c, h, k, base)
}

// fetchMiniMax tries the remains_percent document first and the legacy
// coding_plan counts document second. Both stages retain their own sanitized
// diagnostic (stage, kind, HTTP status) so a stale minimax-cn snapshot says
// exactly which endpoint rejected the sync and whether it was transport,
// HTTP, or parse-level.
func fetchMiniMax(ctx context.Context, c *http.Client, key, base string) (RemoteQuota, error) {
	var q RemoteQuota
	primary, primaryErr := fetchJSON(ctx, c, overrideOrigin(minimaxRemainsPercent, base), key, true)
	if primaryErr == nil && parseMiniMaxQuota(&q, primary) > 0 {
		finalizeMiniMaxQuota(&q)
		return q, nil
	}
	legacy, legacyErr := fetchJSON(ctx, c, overrideOrigin(minimaxLegacyRemains, base), key, true)
	if legacyErr == nil && parseMiniMaxQuota(&q, legacy) > 0 {
		finalizeMiniMaxQuota(&q)
		return q, nil
	}
	primaryFailure := parseFetchError("primary")
	if primaryErr != nil {
		primaryFailure = stageFetchError("primary", primaryErr)
	}
	fallbackFailure := parseFetchError("fallback")
	if legacyErr != nil {
		fallbackFailure = stageFetchError("fallback", legacyErr)
	}
	return q, &SyncFetchError{Primary: primaryFailure, Fallback: fallbackFailure}
}

func finalizeMiniMaxQuota(q *RemoteQuota) {
	if q == nil || len(q.Windows) == 0 {
		return
	}
	q.UsagePct = q.Windows[0].UsagePct
	if q.ResetAt == nil {
		q.ResetAt = q.Windows[0].ResetAt
	}
}

func miniMaxPercent(v any) (float64, bool) {
	if s, ok := v.(string); ok {
		v = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(s), "%"))
	}
	return number(v)
}

// parseMiniMaxQuota reads one MiniMax token-plan document into quota windows
// and reports how many windows were parsed. Both endpoint shapes carry a
// model_remains[] row for the "general" plan; the remains_percent document
// reports current_interval_/current_weekly_ {used,total,remaining}_percent
// plus end_time/weekly_end_time reset stamps, while the legacy coding_plan
// document reports the same windows as total_count/usage_count pairs
// (usage_count being the still-remaining count). Each window prefers the
// percentage triple and falls back to the legacy counts.
func parseMiniMaxQuota(q *RemoteQuota, m map[string]any) int {
	rows, _ := m["model_remains"].([]any)
	parsed := 0
	for _, row := range rows {
		x := object(row)
		if x["model_name"] != "general" {
			continue
		}
		for _, entry := range []struct{ prefix, resetKey, name string }{
			{"current_interval", "end_time", "5 hours"},
			{"current_weekly", "weekly_end_time", "Weekly"},
		} {
			var pct *float64
			if v, ok := miniMaxPercent(x[entry.prefix+"_used_percent"]); ok && v >= 0 && v <= 100 {
				pct = &v
			}
			if pct == nil {
				total, okT := miniMaxPercent(x[entry.prefix+"_total_percent"])
				rem, okR := miniMaxPercent(x[entry.prefix+"_remaining_percent"])
				if okT && okR && total > 0 && rem >= 0 {
					if p := percent(total-rem, total); p != nil {
						pct = p
					}
				}
			}
			if pct == nil {
				if rem, ok := miniMaxPercent(x[entry.prefix+"_remaining_percent"]); ok && rem >= 0 && rem <= 100 {
					used := 100 - rem
					pct = &used
				}
			}
			if pct == nil {
				total, okT := number(x[entry.prefix+"_total_count"])
				remaining, okR := number(x[entry.prefix+"_usage_count"])
				if okT && okR && total > 0 && remaining >= 0 && remaining <= total {
					pct = percent(total-remaining, total)
				}
			}
			if pct == nil {
				continue
			}
			q.Windows = append(q.Windows, QuotaWindow{Name: entry.name, UsagePct: pct, ResetAt: flexStamp(x[entry.resetKey])})
			parsed++
		}
		break
	}
	return parsed
}
