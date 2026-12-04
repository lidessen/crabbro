package proxy

import (
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/lidessen/crabbro/internal/scrub"
)

var errOffloadCredentialInStructuredField = errors.New("gateway offload found a credential in a structured field")

type offloadCredentials map[string]struct{}

func (c offloadCredentials) add(value string) {
	value = strings.TrimSpace(value)
	// Short literals are too ambiguous for substring matching in user content.
	if len(value) >= 6 {
		c[value] = struct{}{}
	}
}

func offloadCredentialsFromRequest(src *http.Request) offloadCredentials {
	credentials := make(offloadCredentials)
	for name, values := range src.Header {
		lowerName := strings.ToLower(name)
		if strings.HasPrefix(lowerName, "oauth-") || strings.HasPrefix(lowerName, "x-oauth-") {
			for _, value := range values {
				credentials.add(value)
			}
		}
		switch lowerName {
		case "authorization", "proxy-authorization":
			for _, value := range values {
				value = strings.TrimSpace(value)
				credentials.add(value)
				if i := strings.IndexAny(value, " \t"); i >= 0 {
					credentials.add(value[i+1:])
				}
			}
		case "x-api-key", "x-goog-api-key", "api-key", "x-auth-token", "x-subscription", "x-account-id":
			for _, value := range values {
				credentials.add(value)
			}
		}
	}
	for _, cookie := range src.Cookies() {
		name := strings.TrimPrefix(strings.TrimPrefix(strings.ToLower(cookie.Name), "__host-"), "__secure-")
		if offloadCredentialField(name) {
			credentials.add(cookie.Value)
		}
	}
	if src.URL != nil {
		for name, values := range src.URL.Query() {
			if !strings.EqualFold(name, "key") && !offloadCredentialField(name) {
				continue
			}
			for _, value := range values {
				credentials.add(value)
			}
		}
	}
	return credentials
}

func offloadCredentialField(name string) bool {
	switch strings.ToLower(name) {
	case "authorization", "api_key", "api-key", "apikey",
		"access_token", "accesstoken", "refresh_token", "refreshtoken", "auth_token", "authorization_token", "token",
		"session", "session_id", "sessionid", "session_token", "password", "cookie":
		return true
	default:
		return false
	}
}

// Only the request and message envelopes carry subscription metadata.
// Tool schemas, arguments, and content can legitimately use the same names.
func (c offloadCredentials) collectBody(source map[string]any, strip bool) {
	c.collectEnvelope(source, strip)
	for _, key := range []string{"messages", "input"} {
		items, _ := source[key].([]any)
		for _, item := range items {
			if envelope, ok := item.(map[string]any); ok {
				c.collectEnvelope(envelope, strip)
			}
		}
	}
}

func (c offloadCredentials) collectEnvelope(envelope map[string]any, strip bool) {
	for key, item := range envelope {
		switch {
		case key == "mcp_servers":
			c.collectNestedCredentials(item)
		case offloadCredentialField(key):
			if value, ok := item.(string); ok {
				c.add(value)
			}
		case key == "metadata":
			if metadata, ok := item.(map[string]any); ok {
				for name, value := range metadata {
					if text, ok := value.(string); ok && offloadCredentialField(name) {
						c.add(text)
					}
					if strip && (offloadCredentialField(name) || strings.EqualFold(name, "account") || strings.EqualFold(name, "account_id")) {
						delete(metadata, name)
					}
				}
				if strip && len(metadata) == 0 {
					delete(envelope, key)
				}
			}
			continue
		case key == "account" || key == "account_id":
			// Strip the subscription account identifier from the envelope.
		default:
			continue
		}
		if strip {
			delete(envelope, key)
		}
	}
}

func (c offloadCredentials) collectNestedCredentials(value any) {
	switch v := value.(type) {
	case map[string]any:
		for name, item := range v {
			if text, ok := item.(string); ok && offloadCredentialField(name) {
				c.add(text)
			}
			c.collectNestedCredentials(item)
		}
	case []any:
		for _, item := range v {
			c.collectNestedCredentials(item)
		}
	}
}

func (c offloadCredentials) replacer() *strings.Replacer {
	if len(c) == 0 {
		return nil
	}
	values := make([]string, 0, len(c))
	for value := range c {
		values = append(values, value)
	}
	slices.SortFunc(values, func(a, b string) int {
		if len(a) != len(b) {
			return len(b) - len(a)
		}
		return strings.Compare(a, b)
	})
	pairs := make([]string, 0, 2*len(values))
	for _, value := range values {
		pairs = append(pairs, value, scrub.RedactedPlaceholder)
	}
	return strings.NewReplacer(pairs...)
}

// Keep schema keys, serialized arguments, and attachments intact. A confirmed
// credential in one of those fields cannot be removed without changing it.
func redactOffloadContent(value *any, redact *strings.Replacer, opaque bool) error {
	if redact == nil {
		return nil
	}
	switch v := (*value).(type) {
	case string:
		clean := redact.Replace(v)
		if opaque && clean != v {
			return errOffloadCredentialInStructuredField
		}
		*value = clean
	case []any:
		for i := range v {
			if err := redactOffloadContent(&v[i], redact, opaque); err != nil {
				return err
			}
		}
	case map[string]any:
		switch v["type"] {
		case "image", "image_url", "input_image", "document", "input_file", "input_audio":
			opaque = true
		}
		for key, item := range v {
			if redact.Replace(key) != key {
				return errOffloadCredentialInStructuredField
			}
			structured := opaque
			switch key {
			case "arguments", "role", "type", "name", "model", "id", "tool_use_id", "call_id":
				structured = true
			}
			if err := redactOffloadContent(&item, redact, structured); err != nil {
				return err
			}
			v[key] = item
		}
	}
	return nil
}
