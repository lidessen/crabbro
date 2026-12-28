package proxy

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/lidessen/crabbro/internal/gateway/codec"
	"github.com/lidessen/crabbro/internal/gateway/protocol"
	"github.com/lidessen/crabbro/internal/scrub"
	"github.com/lidessen/crabbro/internal/shared"
	"github.com/lidessen/crabbro/internal/transform"
)

// buildOffloadRequest constructs a gateway ingress request without inheriting
// the subscription request's URL, credentials, or transport metadata.
// Non-credential request fields and client headers are retained.
func buildOffloadRequest(src *http.Request, adapter, model string, maxBody int64, rewrites ...transform.JSONRewrite) (*http.Request, error) {
	return buildOffloadRequestWithOptions(src, adapter, model, maxBody, offloadOptions{}, rewrites...)
}

type offloadOptions struct {
	modelMap            map[string]string
	preserveClientModel bool
}

func offloadOptionsFromParams(params map[string]any) offloadOptions {
	modelMap, _ := params["modelMap"].(map[string]string)
	preserve, _ := params["preserveClientModel"].(bool)
	return offloadOptions{modelMap: modelMap, preserveClientModel: preserve}
}

func buildOffloadRequestWithOptions(src *http.Request, adapter, model string, maxBody int64, options offloadOptions, rewrites ...transform.JSONRewrite) (*http.Request, error) {
	raw, source, err := readOffloadRequestJSON(src, maxBody)
	if err != nil {
		return nil, err
	}
	req, _, err := buildOffloadRequestFromJSON(src, adapter, model, maxBody, options, raw, source, rewrites...)
	return req, err
}

func readOffloadRequestJSON(src *http.Request, maxBody int64) ([]byte, map[string]any, error) {
	if src == nil || src.Method != http.MethodPost || src.Body == nil || maxBody <= 0 {
		return nil, nil, errors.New("invalid offload request")
	}
	return readRequestJSON(src, maxBody)
}

func buildOffloadRequestFromJSON(src *http.Request, adapter, model string, maxBody int64, options offloadOptions, raw []byte, source map[string]any, rewrites ...transform.JSONRewrite) (*http.Request, []byte, error) {
	if strings.TrimSpace(model) == "" || strings.TrimSpace(model) != model {
		return nil, nil, errors.New("invalid offload model")
	}
	var path string
	switch adapter {
	case "responses":
		path = "/v1/responses"
	case "anthropic-messages":
		path = "/v1/messages"
	case "anthropic-count-tokens":
		path = "/v1/messages/count_tokens"
	default:
		return nil, nil, errors.New("unsupported offload adapter")
	}
	var origRaw map[string]json.RawMessage
	if err := json.Unmarshal(raw, &origRaw); err != nil {
		return nil, nil, errors.New("invalid offload JSON fields")
	}
	if source == nil {
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.UseNumber()
		if err := decoder.Decode(&source); err != nil {
			return nil, nil, errors.New("invalid offload JSON fields")
		}
	}
	var rawHint string
	if metadata, ok := source["metadata"].(map[string]any); ok {
		rawHint, _ = metadata["user_id"].(string)
	}
	rawHint = strings.TrimSpace(rawHint)
	for _, key := range []string{"prompt_cache_key", "previous_response_id"} {
		if rawHint == "" {
			value, _ := source[key].(string)
			rawHint = strings.TrimSpace(value)
		}
	}
	ctx := src.Context()
	if rawHint != "" {
		sum := sha256.Sum256([]byte("offload-session\x00" + adapter + "\x00" + rawHint))
		ctx = shared.WithOffloadSessionHint(ctx, "off_"+hex.EncodeToString(sum[:12]))
	}
	credentials := offloadCredentialsFromRequest(src)
	allDirty := false
	if len(rewrites) > 0 {
		credentials.collectBody(source, false)
		changed, err := transform.ApplyJSONRewrites(source, rewrites, maxBody-int64(len(raw)))
		if err != nil {
			return nil, nil, err
		}
		allDirty = changed
	}
	dirty := credentials.collectBody(source, true)
	redact := credentials.replacer()
	clean := make(map[string]any, len(source)+1)
	for name, value := range source {
		if redact != nil && redact.Replace(name) != name {
			return nil, nil, errOffloadCredentialInStructuredField
		}
		changed, err := redactOffloadContent(&value, redact, false)
		if err != nil {
			return nil, nil, err
		}
		if changed {
			if dirty == nil {
				dirty = make(map[string]bool)
			}
			dirty[name] = true
		}
		clean[name] = value
	}
	clientModel, _ := source["model"].(string)
	clientModel = strings.TrimSpace(clientModel)
	if clientModel != "" {
		if target, ok := options.modelMap[clientModel]; ok {
			model = target
		} else {
			longest := -1
			for pattern, target := range options.modelMap {
				if strings.HasSuffix(pattern, "*") {
					prefix := strings.TrimSuffix(pattern, "*")
					if len(prefix) > longest && strings.HasPrefix(clientModel, prefix) {
						model, longest = target, len(prefix)
					}
				}
			}
			if longest < 0 && options.preserveClientModel {
				if redact != nil && redact.Replace(clientModel) != clientModel {
					return nil, nil, errOffloadCredentialInStructuredField
				}
				model = clientModel
			}
		}
	}
	clean["model"] = model
	names := make([]string, 0, len(clean))
	for name := range clean {
		names = append(names, name)
	}
	slices.Sort(names)
	var encoded bytes.Buffer
	encoded.WriteByte('{')
	for i, name := range names {
		if i > 0 {
			encoded.WriteByte(',')
		}
		key, _ := json.Marshal(name)
		var value []byte
		if !allDirty && !dirty[name] && name != "model" && origRaw[name] != nil {
			value = origRaw[name]
		} else {
			var err error
			value, err = json.Marshal(clean[name])
			if err != nil {
				return nil, nil, errors.New("invalid offload JSON fields")
			}
		}
		encoded.Write(key)
		encoded.WriteByte(':')
		encoded.Write(value)
	}
	encoded.WriteByte('}')
	body := encoded.Bytes()
	if int64(len(body)) > maxBody {
		return nil, nil, errRequestBodyTooLarge
	}
	cleanQuery := ""
	if src.URL != nil && src.URL.RawQuery != "" {
		cleanQuery = codec.CleanQuery(src.URL.RawQuery)
	}
	if cleanQuery != "" {
		query, _ := url.ParseQuery(cleanQuery)
		cleaned := make(url.Values, len(query))
		for name, values := range query {
			if strings.EqualFold(name, "key") || offloadCredentialField(name) {
				continue
			}
			for _, value := range values {
				cleanName, cleanValue := name, value
				if redact != nil {
					cleanName, cleanValue = redact.Replace(name), redact.Replace(value)
				}
				cleaned.Add(cleanName, cleanValue)
			}
		}
		cleanQuery = cleaned.Encode()
	}
	target := "http://gateway.internal" + path
	if cleanQuery != "" {
		target += "?" + cleanQuery
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		return nil, nil, errors.New("failed creating offload request")
	}
	cleanHeaders := scrub.StripAuthHeaders(src.Header, "Cookie", "X-Account-ID", "X-Auth-Token", "X-Subscription", "Api-Key")
	if cleanHeaders == nil {
		cleanHeaders = make(http.Header)
	}
	stripHopByHop(cleanHeaders)
	for name, values := range cleanHeaders {
		lowerName := strings.ToLower(name)
		if strings.HasPrefix(lowerName, "x-crabbro-") || strings.HasPrefix(lowerName, "oauth-") || strings.HasPrefix(lowerName, "x-oauth-") || strings.HasPrefix(lowerName, "sec-websocket-") || offloadCredentialField(name) || strings.EqualFold(name, "Accept-Encoding") || strings.EqualFold(name, "Content-Encoding") || strings.EqualFold(name, "Content-Length") || strings.EqualFold(name, "Host") {
			delete(cleanHeaders, name)
			continue
		}
		if strings.EqualFold(name, "Anthropic-Beta") {
			var kept []string
			for _, value := range values {
				for _, token := range strings.Split(value, ",") {
					token = strings.TrimSpace(token)
					if token == "" || strings.HasPrefix(strings.ToLower(token), "oauth-") {
						continue
					}
					if redact != nil {
						token = redact.Replace(token)
					}
					kept = append(kept, token)
				}
			}
			if len(kept) == 0 {
				delete(cleanHeaders, name)
			} else {
				cleanHeaders[name] = []string{strings.Join(kept, ", ")}
			}
			continue
		}
		if redact != nil {
			for i, value := range values {
				values[i] = redact.Replace(value)
			}
		}
	}
	cleanHeaders.Set("Content-Type", "application/json")
	req.Header = cleanHeaders
	return req, body, nil
}

func matchesOffloadClientModel(body map[string]any, models []string) bool {
	id, _ := body["model"].(string)
	return slices.Contains(models, id) || slices.Contains(models, protocol.NormalizeModelName(id))
}

func mappedOffloadTarget(body map[string]any, mapping map[string]string) string {
	id, _ := body["model"].(string)
	return mapping[protocol.NormalizeModelName(id)]
}

func isOriginalAnthropicRequest(src *http.Request, adapter string) bool {
	u := src.URL
	if u == nil || u.Scheme != "https" || !strings.EqualFold(u.Hostname(), "api.anthropic.com") ||
		(u.Port() != "" && u.Port() != "443") || u.User != nil {
		return false
	}
	return adapter == "anthropic-messages" && u.EscapedPath() == "/v1/messages" ||
		adapter == "anthropic-count-tokens" && u.EscapedPath() == "/v1/messages/count_tokens"
}

func hasNativeWebSearchTool(body map[string]any) bool {
	tools, _ := body["tools"].([]any)
	for _, raw := range tools {
		tool, _ := raw.(map[string]any)
		toolType, _ := tool["type"].(string)
		if protocol.IsAnthropicWebSearchTool(toolType) {
			return true
		}
	}
	messages, _ := body["messages"].([]any)
	for _, rawMessage := range messages {
		message, _ := rawMessage.(map[string]any)
		blocks, _ := message["content"].([]any)
		for _, rawBlock := range blocks {
			block, _ := rawBlock.(map[string]any)
			blockType, _ := block["type"].(string)
			name, _ := block["name"].(string)
			if blockType == "web_search_tool_result" || (blockType == "server_tool_use" && name == "web_search") {
				return true
			}
		}
	}
	return false
}
