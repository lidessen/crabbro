package gateway

import (
	"encoding/json"
	"strings"
	"testing"
)

// conversationContext must stay inside the shared budget even when the
// pre-consultation text and the history are both oversized.
func TestConversationContextRespectsBudget(t *testing.T) {
	turn := &advisorTurn{
		messages: []advisorMessage{
			{Role: "user", Content: json.RawMessage(`"please review the design"`)},
			{Role: "assistant", Content: json.RawMessage(`"` + strings.Repeat("a", maxAdvisorContextBytes*2) + `"`)},
		},
	}
	before := []map[string]any{{"type": "text", "text": strings.Repeat("b", maxAdvisorContextBytes*2)}}
	ctx := turn.conversationContext(before, nil)
	if len(ctx) > maxAdvisorContextBytes {
		t.Fatalf("advisor context was %d bytes, budget is %d", len(ctx), maxAdvisorContextBytes)
	}
	if !strings.Contains(ctx, "please review the design") {
		t.Fatal("advisor context lost the current user request")
	}
}

// The pre-consultation text must not starve the current user request.
func TestConversationContextKeepsTaskWithinBudget(t *testing.T) {
	turn := &advisorTurn{
		messages: []advisorMessage{
			{Role: "user", Content: json.RawMessage(`"current request"`)},
			{Role: "assistant", Content: json.RawMessage(`"` + strings.Repeat("x", maxAdvisorContextBytes*3) + `"`)},
		},
	}
	before := []map[string]any{{"type": "text", "text": strings.Repeat("y", maxAdvisorContextBytes*3)}}
	ctx := turn.conversationContext(before, nil)
	if len(ctx) > maxAdvisorContextBytes {
		t.Fatalf("advisor context was %d bytes, budget is %d", len(ctx), maxAdvisorContextBytes)
	}
	if !strings.Contains(ctx, "current request") {
		t.Fatal("advisor context lost the current user request")
	}
}
