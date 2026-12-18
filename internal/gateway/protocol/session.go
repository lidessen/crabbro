package protocol

import (
	"net/http"
	"slices"
	"strings"
)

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

// SessionHeader returns the first valid session ID for the named header.
func SessionHeader(h http.Header, name string) string {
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
		if id := SessionHeader(h, name); id != "" {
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
