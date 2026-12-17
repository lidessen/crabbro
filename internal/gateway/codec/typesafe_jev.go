package codec

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"

	_ "golang.org/x/image/webp"

	"github.com/lidessen/crabbro/internal/gateway/ir"
)

// DecodeDecisionRequest parses a TypeSafe System One (/v1/systemone) request body.
func DecodeDecisionRequest(body []byte) (*ir.DecisionRequest, error) {
	var req ir.DecisionRequest
	if err := json.Unmarshal(body, &req); err != nil {
		return nil, fmt.Errorf("invalid typesafe-jev decision request: %w", err)
	}
	if len(req.Questions) == 0 {
		return nil, fmt.Errorf("typesafe-jev decision request requires questions")
	}
	return &req, nil
}

// EncodeDecisionRequest serializes a DecisionRequest for upstream dispatch.
func EncodeDecisionRequest(req *ir.DecisionRequest) ([]byte, error) {
	if req == nil {
		return nil, fmt.Errorf("decision request is nil")
	}
	return json.Marshal(req)
}

type jevDecisionUsage struct {
	InputTokens              int64 `json:"input_tokens"`
	OutputTokens             int64 `json:"output_tokens"`
	CachedTokens             int64 `json:"cached_tokens,omitempty"`
	CacheCreationInputTokens int64 `json:"cache_creation_input_tokens,omitempty"`
	ReasoningTokens          int64 `json:"reasoning_tokens,omitempty"`
	TotalTokens              int64 `json:"total_tokens,omitempty"`
}

// EncodeDecisionResponse serializes a DecisionResponse back to HTTP JSON.
func EncodeDecisionResponse(resp *ir.DecisionResponse) ([]byte, error) {
	if resp == nil {
		return nil, fmt.Errorf("decision response is nil")
	}
	return json.Marshal(struct {
		*ir.DecisionResponse
		Usage jevDecisionUsage `json:"usage"`
	}{
		DecisionResponse: resp,
		Usage: jevDecisionUsage{
			InputTokens:              resp.Usage.InputTokens,
			OutputTokens:             resp.Usage.OutputTokens,
			CachedTokens:             resp.Usage.CacheReadTokens,
			CacheCreationInputTokens: resp.Usage.CacheWriteTokens,
			ReasoningTokens:          resp.Usage.ReasoningTokens,
			TotalTokens:              resp.Usage.Total(),
		},
	})
}

// decisionImage resolves the supported Jev image state without discarding fields.
func decisionImage(req *ir.DecisionRequest) (text, dataBase64, mimeType string, err error) {
	state, object := req.State.(map[string]any)
	_, hasImage := state["image"]
	if len(req.Assets) == 0 && !hasImage {
		return "", "", "", nil
	}
	if !object || len(state) != 2 {
		return "", "", "", fmt.Errorf("unsupported image state")
	}
	text, ok := state["text"].(string)
	if !ok {
		return "", "", "", fmt.Errorf("image state requires text")
	}
	ref, ok := state["image"].(string)
	if !ok || ref == "" {
		return "", "", "", fmt.Errorf("image state requires an asset reference")
	}
	asset, ok := req.Assets[ref]
	if !ok || len(req.Assets) != 1 {
		return "", "", "", fmt.Errorf("unresolved or unused image asset")
	}
	if asset.Type != "image" || len(asset.DataBase64) > 8*1024*1024 {
		return "", "", "", fmt.Errorf("unsupported or oversized image asset")
	}
	format := asset.Format
	if format == "jpg" {
		format = "jpeg"
	}
	switch format {
	case "png", "jpeg", "webp":
	default:
		return "", "", "", fmt.Errorf("unsupported image format")
	}
	data, err := base64.StdEncoding.Strict().DecodeString(asset.DataBase64)
	if err != nil || len(data) == 0 || len(data) > 6*1024*1024 {
		return "", "", "", fmt.Errorf("invalid image data")
	}
	cfg, detected, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || detected != format || cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > 4096 || cfg.Height > 4096 || int64(cfg.Width)*int64(cfg.Height) > 16000000 {
		return "", "", "", fmt.Errorf("invalid or oversized image")
	}
	if _, _, err := image.Decode(bytes.NewReader(data)); err != nil {
		return "", "", "", fmt.Errorf("invalid image")
	}
	return text, asset.DataBase64, "image/" + format, nil
}
