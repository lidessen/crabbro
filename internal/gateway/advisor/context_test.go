package advisor

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestConversationTextRespectsBudget(t *testing.T) {
	const task = "please review the design"
	const prefix = "user:\n" + task + "\n\nAssistant before consulting:\n"
	turn := &advisorTurn{
		messages: []advisorMessage{{Role: "user", Content: json.RawMessage(`"` + task + `"`)}},
	}
	visible := strings.Repeat("x", maxAdvisorConversationBytes-len(prefix))
	before := []map[string]any{{"type": "text", "text": visible}}
	if context, fits := turn.conversationText(before, nil); !fits || context != prefix+visible {
		t.Fatal("advisor lost conversation text at the budget")
	}
	before[0]["text"] = visible + "x"
	if context, fits := turn.conversationText(before, nil); fits || context != "" {
		t.Fatal("advisor accepted or returned a partial oversized conversation")
	}
}
