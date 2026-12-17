package media

import (
	"encoding/base64"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"math"
	"strings"

	"github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/gateway/protocol"
	_ "golang.org/x/image/webp"
)

type RequestImage struct {
	Width, Height int
	LowDetail     bool
}

type RequestImages struct {
	Images         []RequestImage
	TransportBytes int
}

// Inspect only structured image fields. Strings that resemble images inside text, tool
// arguments, or schemas still contribute to the text estimate.
func ExtractRequestImages(proto string, doc map[string]any) RequestImages {
	var media RequestImages
	switch proto {
	case config.ProtocolTypeSafeJev:
		assets, _ := doc["assets"].(map[string]any)
		for _, raw := range assets {
			asset, _ := raw.(map[string]any)
			if asset["type"] == "image" {
				data, _ := asset["data_base64"].(string)
				media.add(data, data, "")
			}
		}
	case config.ProtocolGeminiDecisions:
		parts, _ := doc["input"].([]any)
		for _, raw := range parts {
			part, _ := raw.(map[string]any)
			if part["type"] == "image" {
				data, _ := part["data"].(string)
				media.add(data, data, "")
			}
		}
	case config.ProtocolAnthropic, config.ProtocolOpenAIChat:
		messages, _ := doc["messages"].([]any)
		for _, raw := range messages {
			message, _ := raw.(map[string]any)
			media.addParts(proto, message["content"])
		}
	case config.ProtocolOpenAIResponses, config.ProtocolOpenAIDecisions:
		input, _ := doc["input"].([]any)
		for _, raw := range input {
			item, _ := raw.(map[string]any)
			switch item["type"] {
			case "function_call_output", "custom_tool_call_output":
				media.addParts(proto, item["output"])
			case "input_image":
				media.addPart(proto, item)
			default:
				media.addParts(proto, item["content"])
			}
		}
	case config.ProtocolGemini:
		contents, _ := doc["contents"].([]any)
		for _, raw := range contents {
			content, _ := raw.(map[string]any)
			media.addParts(proto, content["parts"])
		}
	}
	return media
}

func (m *RequestImages) addParts(proto string, content any) {
	parts, _ := content.([]any)
	for _, raw := range parts {
		part, _ := raw.(map[string]any)
		m.addPart(proto, part)
	}
}

func (m *RequestImages) addPart(proto string, part map[string]any) {
	switch proto {
	case config.ProtocolAnthropic:
		switch part["type"] {
		case "tool_result":
			// Anthropic tool results can contain image blocks, but cannot
			// contain another tool result.
			blocks, _ := part["content"].([]any)
			for _, raw := range blocks {
				block, _ := raw.(map[string]any)
				if block["type"] == "image" {
					m.addPart(proto, block)
				}
			}
		case "image":
			source, _ := part["source"].(map[string]any)
			switch source["type"] {
			case "base64":
				data, _ := source["data"].(string)
				m.add(data, data, "")
			case "url":
				url, _ := source["url"].(string)
				m.addURL(url, "")
			case "file":
				id, _ := source["file_id"].(string)
				m.add(id, "", "")
			}
		}
	case config.ProtocolOpenAIChat:
		if part["type"] == "image_url" {
			switch url := part["image_url"].(type) {
			case map[string]any:
				value, _ := url["url"].(string)
				detail, _ := url["detail"].(string)
				m.addURL(value, detail)
			case string:
				m.addURL(url, "")
			}
		}
	case config.ProtocolOpenAIResponses, config.ProtocolOpenAIDecisions:
		if part["type"] == "input_image" {
			url, _ := part["image_url"].(string)
			detail, _ := part["detail"].(string)
			id, _ := part["file_id"].(string)
			if url != "" {
				m.addURL(url, detail)
			} else {
				m.add(id, "", "")
			}
		}
	case config.ProtocolGemini:
		inline, _ := part["inlineData"].(map[string]any)
		if mime, _ := inline["mimeType"].(string); strings.HasPrefix(mime, "image/") {
			data, _ := inline["data"].(string)
			m.add(data, data, "")
		}
		file, _ := part["fileData"].(map[string]any)
		if mime, _ := file["mimeType"].(string); strings.HasPrefix(mime, "image/") {
			uri, _ := file["fileUri"].(string)
			m.add(uri, "", "")
		}
	}
}

func (m *RequestImages) addURL(url, detail string) {
	if strings.HasPrefix(url, "data:image/") {
		header, data, ok := strings.Cut(url, ",")
		if ok && strings.HasSuffix(header, ";base64") && data != "" {
			m.add(url, data, detail)
		}
	} else if strings.HasPrefix(url, "https://") || strings.HasPrefix(url, "http://") {
		m.add(url, "", detail)
	}
}

func (m *RequestImages) add(transport, base64Data, detail string) {
	if transport == "" {
		return
	}
	img := RequestImage{LowDetail: detail == "low"}
	if base64Data != "" {
		// Read dimensions from a bounded prefix without decoding pixels or
		// fetching remote images. Unknown dimensions use the model's budget.
		const imageHeaderLimit = 64 << 10
		decoded := base64.NewDecoder(base64.StdEncoding, strings.NewReader(base64Data))
		cfg, _, err := image.DecodeConfig(io.LimitReader(decoded, imageHeaderLimit))
		if err == nil {
			img.Width, img.Height = cfg.Width, cfg.Height
		}
	}
	m.TransportBytes += len(transport)
	m.Images = append(m.Images, img)
}

// EstimateTokens combines text and image estimates for the requested model.
func EstimateTokens(images []RequestImage, textTokens int, model string, fallback int) int {
	if len(images) == 0 {
		return fallback
	}
	tokens := textTokens
	deepSeekVision := usesDeepSeekFlashVision(model)
	for _, img := range images {
		if deepSeekVision {
			tokens += DeepSeekImageTokens(img)
		} else {
			tokens += roughImageTokens(img)
		}
	}
	return max(1, tokens)
}

func usesDeepSeekFlashVision(model string) bool {
	model = strings.ToLower(protocol.NormalizeModelName(model))
	model = strings.TrimPrefix(strings.TrimPrefix(model, "deepseek/"), "deepseek.")
	switch model {
	case "deepseek-flash", "deepseek-v4-flash", "deepseek-v4-flash-vision-exp",
		"deepseek-v4.1-flash", "deepseek-v4.1-flash-1017":
		return true
	default:
		return false
	}
}

func roughImageTokens(img RequestImage) int {
	// A local fallback based on Claude's 28px visual patches and high
	// resolution budget. Other providers can use a different projection.
	// https://platform.claude.com/docs/en/build-with-claude/vision
	const maxTokens = 4784
	if img.Width <= 0 || img.Height <= 0 {
		return maxTokens
	}
	tokens := math.Ceil(float64(img.Width)/28) * math.Ceil(float64(img.Height)/28)
	return int(min(tokens, maxTokens))
}

const (
	deepSeekPatchSize   = 14
	deepSeekTokenCell   = deepSeekPatchSize * 3
	deepSeekImageBudget = 1024
)

// DeepSeek V4.1 Flash projects a resized image onto a visual token grid.
// https://api-docs.deepseek.com/quick_start/token_usage/#calculate-image-token-usage
func DeepSeekImageTokens(img RequestImage) int {
	if img.Width <= 0 || img.Height <= 0 {
		return deepSeekImageBudget
	}
	width, height := float64(img.Width), float64(img.Height)
	if img.LowDetail && max(width, height) > 512 {
		scale := 512 / max(width, height)
		width, height = max(1, math.Floor(width*scale)), max(1, math.Floor(height*scale))
	}
	for range 10 {
		nextWidth, nextHeight := deepSeekImageGrid(width, height)
		if nextWidth == width && nextHeight == height {
			return int(deepSeekGridTokens(width, height))
		}
		width, height = nextWidth, nextHeight
	}
	return deepSeekImageBudget
}

func deepSeekGridTokens(width, height float64) float64 {
	columns := math.Ceil(width / deepSeekTokenCell)
	rows := math.Ceil(height / deepSeekTokenCell)
	return rows*(columns+1) + 2
}

func deepSeekImageGrid(width, height float64) (float64, float64) {
	if pixels := width * height; pixels < 544*544 {
		scale := math.Sqrt(544 * 544 / pixels)
		width, height = math.Floor(width*scale), math.Floor(height*scale)
	}
	paddedWidth := math.Ceil(width/deepSeekPatchSize) * deepSeekPatchSize
	paddedHeight := math.Ceil(height/deepSeekPatchSize) * deepSeekPatchSize
	if deepSeekGridTokens(paddedWidth, paddedHeight) <= deepSeekImageBudget {
		return paddedWidth, paddedHeight
	}

	// Solve rows*(columns+1)+2 <= budget while preserving the aspect ratio.
	aspect := height / width
	columns := math.Sqrt((deepSeekImageBudget-2)/aspect+0.25) - 0.5
	rows := columns * aspect
	switch {
	case columns < 1:
		return deepSeekTokenCell, (deepSeekImageBudget - 2) / 2 * deepSeekTokenCell
	case rows < 1:
		return (deepSeekImageBudget - 3) * deepSeekTokenCell, deepSeekTokenCell
	default:
		scale := min(math.Floor(columns)*deepSeekTokenCell/width, math.Floor(rows)*deepSeekTokenCell/height)
		return math.Floor(width*scale/deepSeekPatchSize) * deepSeekPatchSize,
			math.Floor(height*scale/deepSeekPatchSize) * deepSeekPatchSize
	}
}
