package gateway

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/lidessen/crabbro/internal/gateway/codec"
	"github.com/lidessen/crabbro/internal/transform"
)

func readAdvisorReply(response *http.Response) (advisorReply, error) {
	if strings.Contains(strings.ToLower(response.Header.Get("Content-Type")), "text/event-stream") {
		return readAdvisorReplyStream(response.Body)
	}
	body, err := transform.ReadResponse(response.Body)
	if err != nil {
		return advisorReply{}, err
	}
	var answer struct {
		StopReason string             `json:"stop_reason"`
		Content    []advisorTextBlock `json:"content"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		return advisorReply{}, err
	}
	var text strings.Builder
	for _, block := range answer.Content {
		switch block.Type {
		case "text":
			text.WriteString(block.Text)
		case "tool_use":
			return advisorClientToolFailure(), nil
		}
	}
	if answer.StopReason == "tool_use" {
		return advisorClientToolFailure(), nil
	}
	return advisorReply{text: text.String(), stopReason: answer.StopReason}, nil
}

func readAdvisorReplyStream(body io.Reader) (advisorReply, error) {
	var reply advisorReply
	var text strings.Builder
	complete := false
	clientTool := false
	err := codec.ReadSSEEvents(body, func(_ string, data string) (bool, error) {
		// Drain the stream so the executor can record the completed upstream call.
		if complete {
			return false, nil
		}
		var event struct {
			Type         string           `json:"type"`
			ContentBlock advisorTextBlock `json:"content_block"`
			Delta        struct {
				advisorTextBlock
				StopReason string `json:"stop_reason"`
			} `json:"delta"`
		}
		if err := json.Unmarshal([]byte(data), &event); err != nil {
			return true, err
		}
		var part string
		switch event.Type {
		case "content_block_start":
			clientTool = clientTool || event.ContentBlock.Type == "tool_use"
			if event.ContentBlock.Type == "text" {
				part = event.ContentBlock.Text
			}
		case "content_block_delta":
			if event.Delta.Type == "text_delta" {
				part = event.Delta.Text
			}
		case "message_delta":
			if event.Delta.StopReason != "" {
				reply.stopReason = event.Delta.StopReason
			}
		case "message_stop":
			complete = true
		case "error":
			return true, errors.New("advisor response stream failed")
		}
		if len(part) > transform.MaxResponseBody-text.Len() {
			return true, errors.New("advisor response exceeds the gateway body limit")
		}
		text.WriteString(part)
		return false, nil
	})
	if err != nil {
		return advisorReply{}, err
	}
	if !complete {
		return advisorReply{}, io.ErrUnexpectedEOF
	}
	if clientTool || reply.stopReason == "tool_use" {
		return advisorClientToolFailure(), nil
	}
	reply.text = text.String()
	return reply, nil
}

func advisorClientToolFailure() advisorReply {
	return advisorReply{code: "unavailable", detail: "The advisor requested a client tool. Its tool call cannot complete inside this advisory response."}
}

func advisorGuidance(text, stopReason string) string {
	if stopReason != "max_tokens" {
		return text
	}
	if text == "" {
		return "Advisor reached its output token limit before returning guidance."
	}
	return "Advisor reached its output token limit. The following guidance is incomplete:\n\n" + text
}
