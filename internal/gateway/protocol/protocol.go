// Package protocol defines the gateway's stateless wire protocol identifiers.
package protocol

import (
	"regexp"
	"strings"
)

var clientSuffix = regexp.MustCompile(`(?i)(\[[0-9]+[km]\]|:(minimal|low|medium|high|xhigh|max|off))$`)

// NormalizeModelName removes recognized client annotations from a model name.
func NormalizeModelName(raw string) string {
	name := strings.TrimSpace(raw)
	for {
		normalized := clientSuffix.ReplaceAllString(name, "")
		if normalized == name {
			return name
		}
		name = normalized
	}
}

const (
	ProtocolOpenAIChat      = "openai-chat"
	ProtocolOpenAIResponses = "openai-responses"
	ProtocolAnthropic       = "anthropic"
	ProtocolGemini          = "gemini"
	ProtocolTypeSafeJev     = "typesafe-jev"
	ProtocolOpenAIDecisions = "openai-decisions"
	ProtocolGeminiDecisions = "gemini-decisions"
	FamilyGenerative        = "generative"
	FamilyDecision          = "decision"
)

const OperationGeminiDecisions = "gemini_decisions"

// IsAnthropicWebSearchTool identifies versioned Anthropic server tool types.
func IsAnthropicWebSearchTool(toolType string) bool {
	return strings.HasPrefix(toolType, "web_search_")
}

// IngressProtocolForOperation returns the protocol owning an ingress operation.
func IngressProtocolForOperation(operation string) string {
	switch operation {
	case "messages", "count_tokens":
		return ProtocolAnthropic
	case "chat":
		return ProtocolOpenAIChat
	case "responses":
		return ProtocolOpenAIResponses
	case "systemone":
		return ProtocolTypeSafeJev
	case "decisions":
		return ProtocolOpenAIDecisions
	case OperationGeminiDecisions:
		return ProtocolGeminiDecisions
	case "generateContent", "streamGenerateContent":
		return ProtocolGemini
	default:
		return ""
	}
}

// ProtocolFamily returns the family of a recognized protocol.
func ProtocolFamily(p string) string {
	switch p {
	case ProtocolTypeSafeJev, ProtocolOpenAIDecisions, ProtocolGeminiDecisions:
		return FamilyDecision
	case ProtocolOpenAIChat, ProtocolOpenAIResponses, ProtocolAnthropic, ProtocolGemini:
		return FamilyGenerative
	default:
		return ""
	}
}
