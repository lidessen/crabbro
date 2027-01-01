package router

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/gateway/media"
	"github.com/lidessen/crabbro/internal/gateway/protocol"
)

const (
	UrgencyForeground = "foreground"
	UrgencyBackground = "background"
	UrgencyHeader     = "X-Crabbro-Urgency"

	PhaseDecisionCall = "DecisionCall"
	PhaseAuxSubcall   = "AuxSubcall"
	PhaseToolLoop     = "ToolLoop"
	PhaseColdStart    = "ColdStart"
	PhaseNewUserTurn  = "NewUserTurn"
)

// Signals contains zero-latency deterministic attributes extracted from an incoming request.
type Signals struct {
	Urgency              string
	Operation            string
	Profile              string
	RouteOverride        string
	Protocol             string
	Family               string
	RequestedModel       string
	SessionKey           string
	SessionHeaderKey     string
	OnlyFamilies         []string
	ExcludeFamilies      []string
	FamilyConstraintErr  error
	TurnPhase            string
	MessageCount         int
	RequestedTier        string
	EstimatedInputTokens int
	NeedTools            bool
	NeedWebSearch        bool
	NeedVision           bool
	NeedThinking         bool
	NeedStructuredOutput bool
	SummaryText          string
	textInputTokens      int
	images               media.RequestImages
	toolPrefix           [sha256.Size]byte
	mayBeAuxiliary       bool
	hasAuxiliaryPrompt   bool

	// A local Advisor without a caller budget needs a model limit for Anthropic.
	NeedAdvisorOutputLimit bool

	// Access restricts direct plans and routes when authenticated with a scoped
	// gateway token. Nil means unrestricted access.
	Access *config.AccessScope
}

// withUrgency preserves literal plan/model addresses and reserves the suffix
// only for virtual models.
func (sig Signals) withUrgency() Signals {
	if sig.Urgency != UrgencyBackground {
		sig.Urgency = UrgencyForeground
	}
	if base, ok := strings.CutSuffix(sig.RequestedModel, ":background"); ok && base != "" && !strings.Contains(base, "/") {
		sig.RequestedModel = base
		sig.Urgency = UrgencyBackground
	}
	return sig
}

// ExtractSignals inspects headers and JSON payload bytes without calling any external model.
func ExtractSignals(profile, proto, family, requestedModel, sessionHint string, body []byte) Signals {
	sig := Signals{
		Profile:              profile,
		Protocol:             proto,
		Family:               family,
		RequestedModel:       requestedModel,
		RequestedTier:        inferTierFromModel(requestedModel),
		EstimatedInputTokens: max(1, int(float64(len(body))/3.5)),
	}
	sig = sig.withUrgency()
	var doc map[string]any
	if len(body) > 0 {
		_ = json.Unmarshal(body, &doc)
	}

	images := media.ExtractRequestImages(proto, doc)
	if len(images.Images) > 0 {
		sig.textInputTokens = int(float64(max(0, len(body)-images.TransportBytes)) / 3.5)
		sig.images = images
		sig.EstimatedInputTokens = sig.inputTokensForModel("")
	}

	if family == config.FamilyDecision || proto == config.ProtocolTypeSafeJev {
		sig.TurnPhase = PhaseDecisionCall
		sig.NeedStructuredOutput = true
		if sessionHint != "" {
			sig.SessionKey = sessionHint
		}
		return sig
	}

	var sysPrefix, firstUser, lastUser string
	var isToolLoop bool

	switch proto {
	case config.ProtocolAnthropic:
		sig.MessageCount, sysPrefix, firstUser, lastUser, isToolLoop = inspectAnthropic(doc, &sig)
	case config.ProtocolOpenAIChat:
		sig.MessageCount, sysPrefix, firstUser, lastUser, isToolLoop = inspectOpenAIChat(doc, &sig)
	case config.ProtocolOpenAIResponses:
		sig.MessageCount, sysPrefix, firstUser, lastUser, isToolLoop = inspectOpenAIResponses(doc, &sig)
	case config.ProtocolGemini:
		sig.MessageCount, sysPrefix, firstUser, lastUser, isToolLoop = inspectGemini(doc, &sig)
	}
	sig.SessionKey = deriveSessionKey(profile, proto, sessionHint, sysPrefix, firstUser)

	sig.mayBeAuxiliary = !sig.NeedTools && !sig.NeedWebSearch && sig.EstimatedInputTokens < 4000
	sig.hasAuxiliaryPrompt = sig.mayBeAuxiliary && looksAuxPrompt(lastUser)
	if isToolLoop {
		sig.TurnPhase = PhaseToolLoop
	} else {
		sig.classifyUserTurn()
	}

	sig.SummaryText = buildSummary(sysPrefix, lastUser, sig.NeedTools, sig.EstimatedInputTokens)
	return sig
}

func (sig *Signals) classifyUserTurn() {
	switch {
	case sig.mayBeAuxiliary && (sig.RequestedTier == config.TierFast || sig.hasAuxiliaryPrompt):
		sig.TurnPhase = PhaseAuxSubcall
	case sig.MessageCount <= 1:
		sig.TurnPhase = PhaseColdStart
	default:
		sig.TurnPhase = PhaseNewUserTurn
	}
}

func deriveSessionKey(profile, proto, hint, sysPrefix, firstUser string) string {
	if h := strings.TrimSpace(hint); h != "" {
		if len(h) <= 48 && !strings.ContainsAny(h, " \t\n") {
			return h
		}
		sum := sha256.Sum256([]byte(profile + "|" + proto + "|" + h))
		return "ses_" + hex.EncodeToString(sum[:8])
	}
	if sysPrefix == "" && firstUser == "" {
		return ""
	}
	if len(sysPrefix) > 1024 {
		sysPrefix = sysPrefix[:1024]
	}
	if len(firstUser) > 512 {
		firstUser = firstUser[:512]
	}
	sum := sha256.Sum256([]byte(profile + "|" + proto + "|" + sysPrefix + "|" + firstUser))
	return "ses_" + hex.EncodeToString(sum[:8])
}

// EstimateInputTokens returns the raw byte/image heuristic input token estimate
// for model before session-level telemetry calibration.
func (sig Signals) EstimateInputTokens(model string) int {
	return sig.inputTokensForModel(model)
}

// CacheSessionKey scopes prompt affinity to the Anthropic tool prefix while
// keeping the conversation identifier used by traces and accounting stable.
func (s Signals) CacheSessionKey() string {
	if s.SessionKey == "" || s.toolPrefix == ([sha256.Size]byte{}) {
		return s.SessionKey
	}
	sum := sha256.Sum256([]byte(s.Profile + "\x00" + s.Protocol + "\x00" + s.SessionKey + "\x00" + string(s.toolPrefix[:])))
	return "cache_" + hex.EncodeToString(sum[:])
}

func inferTierFromModel(model string) string {
	// Strip "gemini" before checking for "mini" so "gemini-*-pro" does not match as mini.
	m := strings.ReplaceAll(strings.ToLower(NormalizeModelName(model)), "gemini", "")
	switch {
	case strings.Contains(m, "haiku"), strings.Contains(m, "mini"), strings.Contains(m, "flash"), strings.Contains(m, "lite"), strings.Contains(m, "nano"):
		return config.TierFast
	case strings.Contains(m, "opus"), strings.Contains(m, "frontier"), strings.Contains(m, "max"), strings.Contains(m, "pro-high"):
		return config.TierFrontier
	default:
		return config.TierStrong
	}
}

func looksAuxPrompt(text string) bool {
	l := strings.ToLower(text)
	return strings.Contains(l, "summarize") ||
		strings.Contains(l, "write a concise title") ||
		strings.Contains(l, "generate a title") ||
		strings.Contains(l, "conversation title")
}

func buildSummary(sysPrefix, lastUser string, needTools bool, estTokens int) string {
	if len(sysPrefix) > 512 {
		sysPrefix = sysPrefix[:512]
	}
	if len(lastUser) > 1200 {
		lastUser = lastUser[:1200]
	}
	s := fmt.Sprintf("tools=%t estTokens=%d\nsystem: %s\nuser: %s", needTools, estTokens, sysPrefix, lastUser)
	if len(s) > 2048 {
		s = s[:2048]
	}
	return s
}

func inspectAnthropic(doc map[string]any, sig *Signals) (msgCount int, sysPrefix, firstUser, lastUser string, toolLoop bool) {
	if doc == nil {
		return
	}
	tools, _ := doc["tools"].([]any)
	for _, raw := range tools {
		tool, _ := raw.(map[string]any)
		typ, _ := tool["type"].(string)
		if protocol.IsAnthropicWebSearchTool(typ) {
			sig.NeedWebSearch = true
		} else {
			sig.NeedTools = true
		}
	}
	if _, ok := doc["thinking"]; ok {
		sig.NeedThinking = true
	}
	if sys := doc["system"]; sys != nil {
		sysPrefix = extractTextFromAny(sys)
	}
	msgs, _ := doc["messages"].([]any)
	msgCount = len(msgs)
	for i, raw := range msgs {
		m, _ := raw.(map[string]any)
		role, _ := m["role"].(string)
		content := m["content"]
		if hasImageBlock(content) {
			sig.NeedVision = true
		}
		txt := extractTextFromAny(content)
		if role == "user" {
			if firstUser == "" {
				firstUser = txt
			}
			lastUser = txt
		}
		if i == len(msgs)-1 && hasAnthropicToolResult(content) {
			toolLoop = true
		}
		if role == "assistant" && hasAnthropicWebSearch(content) {
			sig.NeedWebSearch = true
			toolLoop = toolLoop || i == len(msgs)-1
		}
	}
	if len(tools) > 0 || sig.NeedWebSearch || doc["tool_choice"] != nil {
		// Maps are serialized with sorted keys. Preserve tool array order,
		// definitions and options, all of which can affect the cached prefix.
		if prefix, err := json.Marshal([]any{tools, doc["tool_choice"], sig.NeedWebSearch}); err == nil {
			sig.toolPrefix = sha256.Sum256(prefix)
		}
	}
	return
}

func hasAnthropicWebSearch(content any) bool {
	blocks, _ := content.([]any)
	for _, raw := range blocks {
		block, _ := raw.(map[string]any)
		if block["type"] == "web_search_tool_result" ||
			(block["type"] == "server_tool_use" && block["name"] == "web_search") {
			return true
		}
	}
	return false
}

func inspectOpenAIChat(doc map[string]any, sig *Signals) (msgCount int, sysPrefix, firstUser, lastUser string, toolLoop bool) {
	if doc == nil {
		return
	}
	if tools, ok := doc["tools"].([]any); ok && len(tools) > 0 {
		sig.NeedTools = true
	}
	if _, ok := doc["reasoning_effort"]; ok {
		sig.NeedThinking = true
	}
	if _, ok := doc["response_format"]; ok {
		sig.NeedStructuredOutput = true
	}
	msgs, _ := doc["messages"].([]any)
	msgCount = len(msgs)
	for i, raw := range msgs {
		m, _ := raw.(map[string]any)
		role, _ := m["role"].(string)
		content := m["content"]
		if hasImageBlock(content) {
			sig.NeedVision = true
		}
		txt := extractTextFromAny(content)
		switch role {
		case "system", "developer":
			if sysPrefix == "" {
				sysPrefix = txt
			}
		case "user":
			if firstUser == "" {
				firstUser = txt
			}
			lastUser = txt
		}
		if i == len(msgs)-1 && role == "tool" {
			toolLoop = true
		}
	}
	return
}

func inspectOpenAIResponses(doc map[string]any, sig *Signals) (msgCount int, sysPrefix, firstUser, lastUser string, toolLoop bool) {
	if doc == nil {
		return
	}
	if tools, ok := doc["tools"].([]any); ok && len(tools) > 0 {
		sig.NeedTools = true
	}
	if _, ok := doc["reasoning"]; ok {
		sig.NeedThinking = true
	}
	if textCfg, ok := doc["text"].(map[string]any); ok {
		if _, ok := textCfg["format"]; ok {
			sig.NeedStructuredOutput = true
		}
	}
	if inst, ok := doc["instructions"].(string); ok {
		sysPrefix = inst
	}
	switch inp := doc["input"].(type) {
	case string:
		msgCount = 1
		firstUser, lastUser = inp, inp
	case []any:
		msgCount = len(inp)
		for i, raw := range inp {
			m, _ := raw.(map[string]any)
			typ, _ := m["type"].(string)
			role, _ := m["role"].(string)
			content := m["content"]
			if hasImageBlock(content) || typ == "input_image" {
				sig.NeedVision = true
			}
			txt := extractTextFromAny(content)
			if role == "user" || (typ == "message" && role == "user") {
				if firstUser == "" {
					firstUser = txt
				}
				lastUser = txt
			}
			if i == len(inp)-1 && typ == "function_call_output" {
				toolLoop = true
			}
		}
	}
	return
}

func inspectGemini(doc map[string]any, sig *Signals) (msgCount int, sysPrefix, firstUser, lastUser string, toolLoop bool) {
	if doc == nil {
		return
	}
	if tools, ok := doc["tools"].([]any); ok && len(tools) > 0 {
		sig.NeedTools = true
	}
	if si, ok := doc["systemInstruction"]; ok {
		sysPrefix = extractTextFromAny(si)
	}
	if gc, ok := doc["generationConfig"].(map[string]any); ok {
		if _, ok := gc["thinkingConfig"]; ok {
			sig.NeedThinking = true
		}
		if _, ok := gc["responseSchema"]; ok {
			sig.NeedStructuredOutput = true
		}
	}
	contents, _ := doc["contents"].([]any)
	msgCount = len(contents)
	for i, raw := range contents {
		m, _ := raw.(map[string]any)
		role, _ := m["role"].(string)
		parts, _ := m["parts"].([]any)
		if hasImageBlock(parts) {
			sig.NeedVision = true
		}
		txt := extractTextFromAny(parts)
		if role == "user" || role == "" {
			if firstUser == "" {
				firstUser = txt
			}
			lastUser = txt
		}
		if i == len(contents)-1 {
			for _, pr := range parts {
				if pm, ok := pr.(map[string]any); ok {
					if _, ok := pm["functionResponse"]; ok {
						toolLoop = true
					}
				}
			}
		}
	}
	return
}

func hasAnthropicToolResult(content any) bool {
	blocks, ok := content.([]any)
	if !ok {
		return false
	}
	for _, raw := range blocks {
		if m, ok := raw.(map[string]any); ok {
			if m["type"] == "tool_result" {
				return true
			}
		}
	}
	return false
}

func hasImageBlock(v any) bool {
	switch t := v.(type) {
	case []any:
		for _, item := range t {
			if hasImageBlock(item) {
				return true
			}
		}
	case map[string]any:
		typ, _ := t["type"].(string)
		if typ == "image" || typ == "image_url" || typ == "input_image" {
			return true
		}
		if _, ok := t["inlineData"]; ok {
			return true
		}
		if _, ok := t["parts"]; ok {
			return hasImageBlock(t["parts"])
		}
	}
	return false
}

func extractTextFromAny(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case []any:
		var b strings.Builder
		for _, item := range t {
			s := extractTextFromAny(item)
			if s != "" {
				if b.Len() > 0 {
					b.WriteByte(' ')
				}
				b.WriteString(s)
				if b.Len() > 1500 {
					break
				}
			}
		}
		return b.String()
	case map[string]any:
		if s, ok := t["text"].(string); ok {
			return s
		}
		if parts, ok := t["parts"]; ok {
			return extractTextFromAny(parts)
		}
	}
	return ""
}
