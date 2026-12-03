package proxy

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/lidessen/crabbro/internal/gateway/protocol"
	"github.com/lidessen/crabbro/internal/shared"
	"github.com/lidessen/crabbro/internal/transform"
)

// buildOffloadRequest constructs a gateway ingress request without inheriting
// the subscription request's URL, headers, host, or transport metadata.
// Only protocol fields explicitly listed below are retained.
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
	var allowed []string
	switch adapter {
	case "responses":
		path = "/v1/responses"
		allowed = []string{"input", "instructions", "tools", "tool_choice", "parallel_tool_calls", "text", "reasoning", "max_output_tokens", "temperature", "top_p", "stream", "truncation"}
	case "anthropic-messages":
		path = "/v1/messages"
		allowed = []string{"messages", "system", "max_tokens", "tools", "tool_choice", "temperature", "top_p", "top_k", "stop_sequences", "stream", "thinking", "cache_control", "output_config", "context_management"}
	case "anthropic-count-tokens":
		path = "/v1/messages/count_tokens"
		allowed = []string{"messages", "system", "tools", "tool_choice", "thinking"}
	default:
		return nil, nil, errors.New("unsupported offload adapter")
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
	if len(rewrites) > 0 {
		credentials.collectBody(source, false)
		if _, err := transform.ApplyJSONRewrites(source, rewrites, maxBody-int64(len(raw))); err != nil {
			return nil, nil, err
		}
	}
	credentials.collectBody(source, true)
	redact := credentials.replacer()
	clean := make(map[string]any, len(allowed)+1)
	for _, name := range allowed {
		if value, ok := source[name]; ok {
			if err := redactOffloadContent(&value, redact, false); err != nil {
				return nil, nil, err
			}
			clean[name] = value
		}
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
	body, err := json.Marshal(clean)
	if err != nil {
		return nil, nil, errors.New("invalid offload JSON fields")
	}
	if int64(len(body)) > maxBody {
		return nil, nil, errors.New("offload body exceeds limit")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://gateway.internal"+path, bytes.NewReader(body))
	if err != nil {
		return nil, nil, errors.New("failed creating offload request")
	}
	req.Header.Set("Content-Type", "application/json")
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
