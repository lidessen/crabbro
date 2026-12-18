// Package codec implements wire-protocol parsing, same-protocol Fast Path
// patching, streaming UsageTap/error detection, and cross-protocol IR bridges
// across openai-chat, openai-responses, anthropic, gemini, typesafe-jev, and openai-decisions.
package codec

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/lidessen/crabbro/internal/gateway/protocol"
	"github.com/lidessen/crabbro/internal/scrub"
	"github.com/lidessen/crabbro/internal/shared"
)

var profilePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)

var agentSessionHeaders = []string{
	"CommandCode-Session-Id",
	"X-Claude-Code-Session-Id",
	"session-id",
	"session_id",
	"x-session-affinity",
	"x-deepseek-harness-session-id",
	"agent-session-id",
	"x-session-id",
}

// ValidSessionID checks the wire value before trimming any whitespace.
func ValidSessionID(id string) bool {
	if len(id) == 0 || len(id) > 256 {
		return false
	}
	for i := 0; i < len(id); i++ {
		if id[i] < 0x20 || id[i] > 0x7e {
			return false
		}
	}
	return strings.TrimSpace(id) != ""
}

func sessionHeader(h http.Header, name string) string {
	for key, values := range h {
		if strings.EqualFold(key, name) {
			for _, value := range values {
				if ValidSessionID(value) {
					return strings.TrimSpace(value)
				}
			}
		}
	}
	return ""
}

// AgentSessionID returns the first valid ID in Command Code priority order.
func AgentSessionID(h http.Header) string {
	for _, name := range agentSessionHeaders {
		if id := sessionHeader(h, name); id != "" {
			return id
		}
	}
	return ""
}

// DropInvalidAgentSessions prevents malformed values from masking valid fallbacks upstream.
func DropInvalidAgentSessions(h http.Header) {
	for key, values := range h {
		if slices.ContainsFunc(agentSessionHeaders, func(name string) bool { return strings.EqualFold(key, name) }) {
			values = slices.DeleteFunc(values, func(value string) bool { return !ValidSessionID(value) })
			if len(values) == 0 {
				delete(h, key)
			} else {
				h[key] = values
			}
		}
	}
}

// IngressInfo describes the normalized wire metadata of an incoming gateway call.
type IngressInfo struct {
	Profile        string
	Protocol       string // openai-chat | openai-responses | anthropic | gemini | typesafe-jev | openai-decisions | models
	Family         string // generative | decision
	Action         string // chat | responses | messages | count_tokens | generateContent | streamGenerateContent | systemone | decisions | models
	RequestedModel string
	Stream         bool
	SessionHint    string
	CleanPath      string
	CleanQuery     string
	// RouteOverride is assigned by internal gateway callers only.
	RouteOverride string
	// AdvisorMaxTokens marks a local Advisor subcall. Zero uses the selected model's limit.
	AdvisorMaxTokens *int
}

// ParseIngress parses the HTTP path (including optional /p/{profile} prefix),
// query parameters, headers, and top-level JSON metadata into IngressInfo.
func ParseIngress(r *http.Request, body []byte) (IngressInfo, error) {
	if r == nil || r.URL == nil {
		return IngressInfo{}, fmt.Errorf("missing request URL")
	}
	rawPath := r.URL.Path
	var profile string
	cleanPath := rawPath
	if strings.HasPrefix(rawPath, "/p/") {
		rest := strings.TrimPrefix(rawPath, "/p/")
		idx := strings.IndexByte(rest, '/')
		if idx <= 0 {
			return IngressInfo{}, fmt.Errorf("invalid profile path %q", rawPath)
		}
		profile = rest[:idx]
		if !profilePattern.MatchString(profile) {
			return IngressInfo{}, fmt.Errorf("invalid profile name %q", profile)
		}
		cleanPath = rest[idx:]
	}

	// Scrub sensitive query parameters (e.g. Gemini ?key=...).
	cleanQuery := scrubRawQuery(r.URL.RawQuery)

	info := IngressInfo{
		Profile:     profile,
		CleanPath:   cleanPath,
		CleanQuery:  cleanQuery,
		SessionHint: sessionHeader(r.Header, "X-Crabbro-Session"),
	}

	if info.SessionHint == "" {
		info.SessionHint = AgentSessionID(r.Header)
	}

	if r.Method == http.MethodGet && cleanPath == "/v1/models" {
		info.Protocol = "models"
		info.Action = "models"
		return info, nil
	}
	if r.Method != http.MethodPost {
		return IngressInfo{}, fmt.Errorf("unsupported method %s for %s", r.Method, cleanPath)
	}

	switch {
	case cleanPath == "/v1/chat/completions":
		info.Protocol = protocol.ProtocolOpenAIChat
		info.Family = protocol.FamilyGenerative
		info.Action = "chat"
	case cleanPath == "/v1/responses":
		info.Protocol = protocol.ProtocolOpenAIResponses
		info.Family = protocol.FamilyGenerative
		info.Action = "responses"
	case cleanPath == "/v1/messages":
		info.Protocol = protocol.ProtocolAnthropic
		info.Family = protocol.FamilyGenerative
		info.Action = "messages"
	case cleanPath == "/v1/messages/count_tokens":
		info.Protocol = protocol.ProtocolAnthropic
		info.Family = protocol.FamilyGenerative
		info.Action = "count_tokens"
	case cleanPath == "/v1/decisions":
		info.Protocol = protocol.ProtocolOpenAIDecisions
		info.Family = protocol.FamilyDecision
		info.Action = "decisions"
	case cleanPath == "/v1beta/decisions":
		info.Protocol = protocol.ProtocolGeminiDecisions
		info.Family = protocol.FamilyDecision
		info.Action = protocol.OperationGeminiDecisions
	case cleanPath == "/v1/systemone":
		info.Protocol = protocol.ProtocolTypeSafeJev
		info.Family = protocol.FamilyDecision
		info.Action = "systemone"
	case strings.HasPrefix(cleanPath, "/v1beta/models/"):
		tail := strings.TrimPrefix(cleanPath, "/v1beta/models/")
		colon := strings.LastIndexByte(tail, ':')
		if colon <= 0 || colon >= len(tail)-1 {
			return IngressInfo{}, fmt.Errorf("invalid gemini endpoint %q", cleanPath)
		}
		info.Protocol = protocol.ProtocolGemini
		info.Family = protocol.FamilyGenerative
		info.RequestedModel = tail[:colon]
		info.Action = tail[colon+1:]
		switch info.Action {
		case "generateContent":
			if q, _ := url.ParseQuery(cleanQuery); q.Get("alt") == "sse" {
				info.Stream = true
			}
		case "streamGenerateContent":
			info.Stream = true
		default:
			return IngressInfo{}, fmt.Errorf("unsupported gemini action %q", info.Action)
		}
	default:
		return IngressInfo{}, fmt.Errorf("unknown gateway endpoint %q", cleanPath)
	}

	if len(body) > 0 {
		var meta struct {
			Model              string `json:"model"`
			Stream             bool   `json:"stream"`
			PromptCacheKey     string `json:"prompt_cache_key"`
			PreviousResponseID string `json:"previous_response_id"`
			Metadata           struct {
				UserID string `json:"user_id"`
			} `json:"metadata"`
		}
		if err := json.Unmarshal(body, &meta); err != nil {
			return IngressInfo{}, fmt.Errorf("invalid JSON request body: %w", err)
		}
		if info.RequestedModel == "" {
			info.RequestedModel = strings.TrimSpace(meta.Model)
		}
		if meta.Stream {
			info.Stream = true
		}
		if info.SessionHint == "" {
			switch {
			case strings.TrimSpace(meta.Metadata.UserID) != "":
				info.SessionHint = strings.TrimSpace(meta.Metadata.UserID)
			case strings.TrimSpace(meta.PromptCacheKey) != "":
				info.SessionHint = strings.TrimSpace(meta.PromptCacheKey)
			case strings.TrimSpace(meta.PreviousResponseID) != "":
				info.SessionHint = strings.TrimSpace(meta.PreviousResponseID)
			}
		}
	}
	if info.SessionHint == "" {
		info.SessionHint = shared.OffloadSessionHint(r.Context())
	}
	return info, nil
}

// ScrubbedDisplayURL returns a safe URL string with sensitive query params removed.
func ScrubbedDisplayURL(r *http.Request) string {
	if r == nil || r.URL == nil {
		return ""
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	host := r.Host
	if host == "" {
		host = "127.0.0.1"
	}
	raw := scheme + "://" + host + r.URL.RequestURI()
	return scrub.ScrubURL(raw)
}

func scrubRawQuery(rawQuery string) string {
	if rawQuery == "" {
		return ""
	}
	q, err := url.ParseQuery(rawQuery)
	if err != nil {
		return ""
	}
	for k := range q {
		if scrub.IsSensitiveQueryParam(k) {
			q.Del(k)
		}
	}
	return q.Encode()
}

// CleanQuery removes credential query parameters before forwarding.
func CleanQuery(raw string) string { return scrubRawQuery(raw) }
