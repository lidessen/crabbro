package executor

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strconv"

	"github.com/lidessen/crabbro/internal/gateway/codec"
	"github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/gateway/router"
	"github.com/lidessen/crabbro/internal/transform"
)

// Use the Zcode ceiling as a guardrail for plans without output metadata.
// Models with different limits can override it in either direction.
const fallbackMaxOutputTokens = 131072

func (e *Executor) transformUpstreamRequest(req *http.Request, body []byte, cand router.Candidate) ([]byte, error) {
	body, err := transform.Request(req, body, cand.Endpoint.AuthHeader, planRequestTransform(cand.Plan), cand.Endpoint.RequestTransform, cand.ModelSpec.RequestTransform)
	if err != nil {
		return nil, err
	}
	// Transforms can rename or replace the budget. Clamp the final wire field
	// independently on each attempt, keeping the original input for failover.
	limited, err := clampOutputTokens(body, cand.EndpointProto, cand.ModelSpec.MaxOutputTokens)
	// Check the actual wire history after adapters and transforms, on both
	// native and bridged attempts. Rebind the HTTP body and replay reader
	// together if either the budget or the history changed.
	if err == nil {
		limited, err = codec.NormalizeUpstreamBody(limited, cand.EndpointProto, codec.CandidateSignatureOrigin(cand), e.Signatures)
	}
	if err != nil || bytes.Equal(limited, body) {
		return limited, err
	}
	return transform.Request(req, limited, cand.Endpoint.AuthHeader)
}

func clampOutputTokens(body []byte, proto string, limit int) ([]byte, error) {
	var keys []string
	switch proto {
	case config.ProtocolOpenAIChat:
		keys = []string{"max_tokens", "max_completion_tokens"}
	case config.ProtocolOpenAIResponses:
		keys = []string{"max_output_tokens"}
	case config.ProtocolAnthropic:
		keys = []string{"max_tokens"}
	case config.ProtocolGemini:
		keys = []string{"maxOutputTokens"}
	default:
		return body, nil
	}
	if limit <= 0 {
		limit = fallbackMaxOutputTokens
	}
	var root map[string]json.RawMessage
	if err := json.Unmarshal(body, &root); err != nil {
		return nil, err
	}
	fields := root
	if proto == config.ProtocolGemini {
		fields = nil
		if json.Unmarshal(root["generationConfig"], &fields) != nil {
			return body, nil
		}
	}
	changed := false
	for _, key := range keys {
		var requested int
		if raw := fields[key]; raw != nil && json.Unmarshal(raw, &requested) == nil && requested > limit {
			fields[key] = strconv.AppendInt(nil, int64(limit), 10)
			changed = true
		}
	}
	if !changed {
		return body, nil
	}
	if proto == config.ProtocolGemini {
		gen, err := json.Marshal(fields)
		if err != nil {
			return nil, err
		}
		root["generationConfig"] = gen
	}
	return json.Marshal(root)
}
