package advisor

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lidessen/crabbro/internal/gateway/executor"
	"github.com/lidessen/crabbro/internal/gateway/ledger"
	"github.com/lidessen/crabbro/internal/gateway/router"
	"github.com/lidessen/crabbro/internal/shared"

	"github.com/lidessen/crabbro/internal/gateway/codec"
	"github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/secret"
)

func TestTranscriptRequestFields(t *testing.T) {
	for _, tc := range []struct {
		name      string
		tools     string
		choice    string
		wantTools bool
	}{
		{"client tool retained", `[{"name":"advisor"},{"name":"client_tool","input_schema":{"type":"object"}}]`, `{"type":"auto"}`, true},
		{"advisor only", `[{"name":"advisor"}]`, `{"type":"any"}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			turn := advisorTurn{
				body: map[string]json.RawMessage{
					"system": json.RawMessage(`"instructions"`), "temperature": json.RawMessage(`0.5`),
					"tools": json.RawMessage(tc.tools), "tool_choice": json.RawMessage(tc.choice),
					"thinking": json.RawMessage(`{"type":"enabled"}`), "output_config": json.RawMessage(`{}`),
					"context_management": json.RawMessage(`{}`), "metadata": json.RawMessage(`{"user_id":"user-123"}`),
					"custom": json.RawMessage(`{"setting":true}`), "mcp_servers": json.RawMessage(`[]`),
				},
				messages: []advisorMessage{{Role: "user", Content: json.RawMessage(`"original message"`)}},
			}
			body, failure := turn.transcriptRequest("reviewer", nil, nil)
			if failure.code != "" {
				t.Fatalf("transcript request failed: %+v", failure)
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(body, &fields); err != nil {
				t.Fatal(err)
			}
			for _, key := range []string{"thinking", "output_config", "context_management", "mcp_servers"} {
				if _, ok := fields[key]; ok {
					t.Errorf("unexpected field %q", key)
				}
			}
			if string(fields["metadata"]) != `{"user_id":"user-123"}` || string(fields["custom"]) != `{"setting":true}` {
				t.Errorf("metadata or custom field not preserved: %s", body)
			}
			if string(fields["system"]) != `"instructions"` || string(fields["temperature"]) != `0.5` || !strings.Contains(string(fields["messages"]), "original message") {
				t.Errorf("transcript fields not preserved: %s", body)
			}
			_, hasTools := fields["tools"]
			_, hasChoice := fields["tool_choice"]
			if hasTools != tc.wantTools || hasChoice != tc.wantTools {
				t.Errorf("tools present=%t, tool_choice present=%t; want %t", hasTools, hasChoice, tc.wantTools)
			}
			if tc.wantTools && (!strings.Contains(string(fields["tools"]), "client_tool") || strings.Contains(string(fields["tools"]), `"advisor"`)) {
				t.Errorf("unexpected tools: %s", fields["tools"])
			}
		})
	}
}

func TestTranscriptRequestRejectsMCPServers(t *testing.T) {
	for _, value := range []string{`[{"url":"https://example.com"}]`, `{}`, `"invalid"`} {
		turn := advisorTurn{body: map[string]json.RawMessage{"tools": json.RawMessage(`[]`), "mcp_servers": json.RawMessage(value)}}
		if _, failure := turn.transcriptRequest("reviewer", nil, nil); failure.code != "unavailable" {
			t.Errorf("mcp_servers %s: got failure %+v", value, failure)
		}
	}
}

func TestPrepareAdvisorTranscriptDropsEmptyText(t *testing.T) {
	body := []byte(`{"messages":[
		{"role":"user","content":""},
		{"role":"user","content":[{"type":"text","text":""},{"type":"text","text":"first"}]},
		{"role":"assistant","content":[{"type":"text","text":""}]},
		{"role":"user","content":[{"type":"text","text":""},{"type":"text","text":"second"}]},
		{"role":"assistant","content":[{"type":"text","text":""},{"type":"tool_use","id":"tool_1","name":"example","input":{}}]}
	]}`)
	got, err := prepareAdvisorTranscript(body, nil)
	if err != nil {
		t.Fatal(err)
	}
	var actual, expected map[string]any
	if err := json.Unmarshal(got, &actual); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(`{"messages":[
		{"role":"user","content":[{"type":"text","text":"first"}]},
		{"role":"user","content":[{"type":"text","text":"second"}]},
		{"role":"assistant","content":[{"type":"tool_use","id":"tool_1","name":"example","input":{}}]}
	]}`), &expected); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(actual, expected) {
		t.Errorf("unexpected transcript: %s", got)
	}
}

func TestPrepareAdvisorTranscriptDropsPrivateBlocks(t *testing.T) {
	body := []byte(`{"messages":[
		{"role":"system","content":[{"type":"tool_addition","name":"private"},{"type":"text","text":"instructions"}]},
		{"role":"assistant","content":[{"type":"tool_addition"},{"type":"tool_use","id":"tool_1","name":"example","input":{}},{"type":"server_tool_use"}]},
		{"role":"user","content":[{"type":"tool_result","tool_use_id":"tool_1","content":"result"},{"type":"image"},{"type":"document"},{"type":"search_result"},{"type":"advisor_tool_result"},{"type":"web_search_tool_result"},{"type":"tool_addition"},{"type":"unknown"},{}]}
	]}`)
	got, err := prepareAdvisorTranscript(body, nil)
	if err != nil {
		t.Fatal(err)
	}
	var actual, expected map[string]any
	if err := json.Unmarshal(got, &actual); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(`{"messages":[
		{"role":"user","content":[{"type":"text","text":"instructions"}]},
		{"role":"assistant","content":[{"type":"tool_use","id":"tool_1","name":"example","input":{}},{"type":"server_tool_use"}]},
		{"role":"user","content":[{"type":"tool_result","tool_use_id":"tool_1","content":"result"},{"type":"image"},{"type":"document"},{"type":"search_result"},{"type":"advisor_tool_result"},{"type":"web_search_tool_result"}]}
	]}`), &expected); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(actual, expected) {
		t.Errorf("unexpected transcript: %s", got)
	}
}

func TestTranscriptRequestMergesAdjacentRoles(t *testing.T) {
	for _, tc := range []struct {
		name     string
		messages []advisorMessage
		want     [][]string
	}{
		{
			name:     "no visible assistant text",
			messages: []advisorMessage{{Role: "user", Content: json.RawMessage(`"original message"`)}},
			want:     [][]string{{"original message", advisorConsultation}},
		},
		{
			name: "system turn normalized",
			messages: []advisorMessage{
				{Role: "user", Content: json.RawMessage(`"first"`)},
				{Role: "system", Content: json.RawMessage(`"instructions"`)},
			},
			want: [][]string{{"first", "instructions", advisorConsultation}},
		},
		{
			name: "user follows converted system",
			messages: []advisorMessage{
				{Role: "system", Content: json.RawMessage(`"instructions"`)},
				{Role: "user", Content: json.RawMessage(`"first"`)},
				{Role: "user", Content: json.RawMessage(`"second"`)},
			},
			want: [][]string{{"instructions", "first"}, {"second", advisorConsultation}},
		},
		{
			name: "thinking only turn removed",
			messages: []advisorMessage{
				{Role: "user", Content: json.RawMessage(`"first"`)},
				{Role: "assistant", Content: json.RawMessage(`[{"type":"thinking","thinking":"private"}]`)},
				{Role: "user", Content: json.RawMessage(`[{"type":"text","text":"second"}]`)},
			},
			want: [][]string{{"first"}, {"second", advisorConsultation}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			turn := advisorTurn{body: map[string]json.RawMessage{"tools": json.RawMessage(`[]`)}, messages: tc.messages}
			body, failure := turn.transcriptRequest("reviewer", nil, nil)
			if failure.code != "" {
				t.Fatalf("transcript request failed: %+v", failure)
			}
			var request struct {
				Messages []struct {
					Role    string          `json:"role"`
					Content json.RawMessage `json:"content"`
				} `json:"messages"`
			}
			if err := json.Unmarshal(body, &request); err != nil {
				t.Fatal(err)
			}
			if len(request.Messages) != len(tc.want) {
				t.Fatalf("unexpected messages: %s", body)
			}
			for i, wantBlocks := range tc.want {
				message := request.Messages[i]
				var raw any
				if err := json.Unmarshal(message.Content, &raw); err != nil {
					t.Fatal(err)
				}
				blocks, ok := advisorContentBlocks(raw)
				if !ok || message.Role != "user" || len(blocks) != len(wantBlocks) {
					t.Fatalf("unexpected message %d: %s", i, body)
				}
				for j, want := range wantBlocks {
					block := blocks[j].(map[string]any)
					if block["type"] != "text" || block["text"] != want {
						t.Errorf("message %d block %d = %+v, want text %q", i, j, block, want)
					}
				}
			}
		})
	}
}

func TestLocalAdvisorRoundTrip(t *testing.T) {
	for _, tc := range []struct {
		name        string
		stream      bool
		mixed       bool
		fail        bool
		model       string
		off         bool
		mode        string
		emptyInput  bool
		legacyLimit bool
		forced      bool
		reviewTool  bool
		maxTokens   int
		truncated   string
	}{
		{name: "stream", stream: true},
		{name: "JSON", fail: true},
		{name: "mixed client tools", stream: true, mixed: true},
		{name: "select alternate advisor", stream: true, model: "sonnet-alternate[1m]"},
		{name: "unknown advisor model", stream: true, model: "uncatalogued"},
		{name: "advisor disabled", stream: true, off: true},
		{name: "empty input with compacted transcript", stream: true, mode: config.AdvisorContextTranscript, emptyInput: true},
		{name: "transcript with mixed client tools", stream: true, mode: config.AdvisorContextTranscript, emptyInput: true, mixed: true},
		{name: "transcript with forced Advisor choice", stream: true, mode: config.AdvisorContextTranscript, emptyInput: true, forced: true},
		{name: "advisor returns a client tool call", stream: true, mode: config.AdvisorContextTranscript, emptyInput: true, reviewTool: true},
		{name: "empty input with legacy conversation", stream: true, mode: config.AdvisorContextConversation, emptyInput: true},
		{name: "oversized legacy conversation", stream: true, mode: config.AdvisorContextConversation, emptyInput: true, legacyLimit: true},
		{name: "empty input with summary", stream: true, emptyInput: true},
		{name: "explicit advisor budget with partial streamed advice", stream: true, maxTokens: 2048, truncated: "partial"},
		{name: "advisor budget above model limit with no visible advice", stream: true, maxTokens: 256000, truncated: "empty"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			zeroArgs := advisorWithoutArguments(tc.mode)
			var mainCalls, adviceCalls atomic.Int32
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				raw, err := io.ReadAll(req.Body)
				if err != nil {
					t.Errorf("read upstream body: %v", err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				b := string(raw)
				switch req.URL.Path {
				case "/v1/messages":
					if req.Header.Get("Authorization") == "Bearer caller" || req.Header.Get("X-Client-Context") != "synthetic" || req.Header.Get("Anthropic-Beta") != "cache-test" {
						t.Error("advisor headers did not preserve client context or strip caller authorization")
					}
					adviceCalls.Add(1)
					wantModel := "sonnet"
					wantMaxTokens := 128000
					if tc.model == "sonnet-alternate[1m]" {
						wantModel = "sonnet-alternate"
						wantMaxTokens = 32000
					}
					if tc.maxTokens > 0 {
						wantMaxTokens = min(wantMaxTokens, tc.maxTokens)
					}
					var request struct {
						Stream    bool `json:"stream"`
						MaxTokens int  `json:"max_tokens"`
					}
					if err := json.Unmarshal(raw, &request); err != nil || !request.Stream || request.MaxTokens != wantMaxTokens {
						t.Errorf("advisor request stream=%t max_tokens=%d, want streaming with %d", request.Stream, request.MaxTokens, wantMaxTokens)
					}
					if (tc.mode != config.AdvisorContextTranscript && strings.Contains(b, `"tools"`)) || !strings.Contains(b, `"model":"`+wantModel+`"`) {
						t.Error("advisor received the wrong context")
					}
					switch tc.mode {
					case config.AdvisorContextTranscript:
						if !strings.Contains(b, `"user_id":"user-123"`) {
							t.Error("advisor transcript lost metadata")
						}
						checkAdvisorTranscript(t, raw)
					case config.AdvisorContextConversation:
						checkAdvisorConversation(t, raw)
					default:
						if !strings.Contains(b, "context digest") || !strings.Contains(b, "latest question") || strings.Contains(b, "private full history") {
							t.Error("summary route did not preserve its context boundary")
						}
					}
					if tc.truncated != "" {
						writeTruncatedAdvisor(w, tc.truncated == "partial")
						return
					}
					w.Header().Set("Content-Type", "application/json")
					if tc.reviewTool {
						io.WriteString(w, `{"id":"adv","type":"message","role":"assistant","content":[{"type":"text","text":"Partial review."},{"type":"tool_use","id":"toolu_read","name":"client_tool","input":{}}],"model":"sonnet","stop_reason":"tool_use","usage":{"input_tokens":10,"output_tokens":5}}`)
						return
					}
					if tc.fail {
						w.WriteHeader(http.StatusTooManyRequests)
						io.WriteString(w, `{"type":"error","error":{"type":"rate_limit_error","message":"upstream diagnostics"}}`)
						return
					}
					io.WriteString(w, `{"id":"adv","type":"message","role":"assistant","content":[{"type":"text","text":"check the edge case"}],"model":"sonnet","stop_reason":"end_turn","usage":{"input_tokens":10,"output_tokens":5}}`)
				case "/v1/chat/completions":
					w.Header().Set("Content-Type", "text/event-stream")
					attempt := mainCalls.Add(1)
					if tc.off {
						if strings.Contains(b, `"name":"advisor"`) || strings.Contains(b, `"tool_choice"`) {
							t.Error("disabled Advisor was sent to the primary model")
						}
						chatAdvisorFrame(w, `{"delta":{"content":"Direct answer."},"finish_reason":"stop"}`)
					} else if attempt == 1 {
						if strings.Contains(b, `"context_summary"`) == zeroArgs || strings.Contains(b, advisorToolType) {
							t.Error("advisor declaration was not converted")
						}
						chatAdvisorFrame(w, `{"delta":{"content":"Before advice. "}}`)
						if tc.emptyInput {
							chatAdvisorFrame(w, `{"delta":{"tool_calls":[{"index":0,"id":"call_advisor","type":"function","function":{"name":"advisor","arguments":"{}"}}]}}`)
						} else {
							chatAdvisorFrame(w, `{"delta":{"tool_calls":[{"index":0,"id":"call_advisor","type":"function","function":{"name":"advisor","arguments":"{\"context_summary\":\"context digest\","}}]}}`)
							chatAdvisorFrame(w, `{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"question\":\"latest question\"}"}}]}}`)
						}
						if zeroArgs {
							chatAdvisorFrame(w, `{"delta":{"content":"After the consultation request."}}`)
						}
						if tc.mixed {
							chatAdvisorFrame(w, `{"delta":{"tool_calls":[{"index":1,"id":"call_client","type":"function","function":{"name":"client_tool","arguments":"{\"x\":1}"}}]}}`)
						}
						chatAdvisorFrame(w, `{"delta":{},"finish_reason":"tool_calls"}`)
					} else {
						want := "check the edge case"
						if tc.legacyLimit {
							want = "prompt_too_long"
						} else if tc.forced {
							want = "The original tool_choice forces Advisor"
						} else if tc.reviewTool {
							want = "The advisor requested a client tool"
						} else if tc.emptyInput && !zeroArgs {
							want = "unavailable"
						} else if tc.fail {
							want = "too_many_requests"
						} else if tc.model == "uncatalogued" {
							want = "model_not_found"
						} else if tc.truncated != "" {
							want = "Advisor reached its output token limit"
						}
						if !strings.Contains(b, want) || !strings.Contains(b, `"tool_call_id":"call_advisor"`) {
							t.Error("primary model did not receive the advice result")
						}
						chatAdvisorFrame(w, `{"delta":{"content":"After advice."}}`)
						chatAdvisorFrame(w, `{"delta":{},"finish_reason":"stop"}`)
					}
					io.WriteString(w, "data: [DONE]\n\n")
				default:
					http.NotFound(w, req)
				}
			}))
			defer up.Close()

			g := setupAdvisorGateway(t, up.URL, tc.off, tc.mode)
			model := tc.model
			if model == "" {
				model = "sonnet"
			}
			choice := ""
			if tc.off || tc.forced {
				choice = `,"tool_choice":{"type":"tool","name":"advisor"}`
			} else if tc.mode == config.AdvisorContextTranscript {
				choice = `,"tool_choice":{"type":"auto","disable_parallel_tool_use":true}`
			}
			messages := `[{"role":"user","content":"private full history"}]`
			if zeroArgs {
				padding := ""
				if tc.mode == config.AdvisorContextTranscript || tc.legacyLimit {
					padding = strings.Repeat("r", 40*1024)
				}
				messages = fmt.Sprintf(`[
					{"role":"user","content":"Earlier conversation"},
					{"role":"assistant","content":[{"type":"thinking","thinking":"private reasoning"},{"type":"tool_use","name":"client_tool","id":"toolu_read_design","input":{"file":"docs/memory-design.md"}}]},
					{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_read_design","content":[{"type":"text","text":"Design material with synthetic-review-key"}]}]},
					{"role":"user","content":[{"type":"text","text":"<system-reminder>Skills restored</system-reminder>"},{"type":"text","text":%q}]}
				]`, "This session is being continued.\n"+padding+"\nCurrent task: Review the atomic-write design")
			}
			budget := ""
			if tc.maxTokens > 0 {
				budget = fmt.Sprintf(`,"max_tokens":%d`, tc.maxTokens)
			}
			reqBody := fmt.Sprintf(`{"model":"main","stream":%t,"max_tokens":64,"metadata":{"user_id":"user-123"},"system":[{"type":"text","text":"private system instructions","cache_control":{"type":"ephemeral"}}],"messages":%s,"top_p":0.85,
				"tools":[{"type":"advisor_20260301","name":"advisor","model":%q%s},
				{"name":"client_tool","description":"Read project evidence","input_schema":{"type":"object","properties":{"file":{"type":"string"}}}}]%s}`, tc.stream, messages, model, budget, choice)
			req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(reqBody))
			req.Header.Set("X-Client-Context", "synthetic")
			req.Header.Set("Anthropic-Beta", "cache-test")
			req.Header.Set("Authorization", "Bearer caller")
			w := httptest.NewRecorder()
			g.ServeHTTP(w, req)
			if w.Code != http.StatusOK {
				t.Fatalf("status %d: %s", w.Code, w.Body.String())
			}
			wire := w.Body.String()
			wantCalls, wantAdvice, wantStop := int32(2), int32(1), "end_turn"
			if tc.mixed {
				wantCalls, wantStop = 1, "tool_use"
			}
			if tc.off {
				wantCalls = 1
			}
			if tc.off || tc.model == "uncatalogued" || (tc.emptyInput && !zeroArgs) || tc.legacyLimit || tc.forced {
				wantAdvice = 0
			}
			if mainCalls.Load() != wantCalls || adviceCalls.Load() != wantAdvice {
				t.Fatalf("main calls=%d, advisor calls=%d", mainCalls.Load(), adviceCalls.Load())
			}
			if tc.off {
				if !strings.Contains(wire, "Direct answer.") || strings.Contains(wire, "advisor_tool_result") {
					t.Fatalf("disabled Advisor altered the response: %s", wire)
				}
				return
			}
			if tc.model == "uncatalogued" && !strings.Contains(wire, `"error_code":"model_not_found"`) {
				t.Fatalf("unconfigured Advisor did not return model_not_found: %s", wire)
			}
			if zeroArgs && !tc.legacyLimit && !tc.forced && !tc.reviewTool && (!strings.Contains(wire, `"type":"advisor_result"`) || strings.Contains(wire, `"error_code"`)) {
				t.Fatal("zero-argument Advisor did not return advice")
			}
			if (tc.forced || tc.reviewTool) && (!strings.Contains(wire, `"error_code":"unavailable"`) || strings.Contains(wire, "Partial review.")) {
				t.Fatal("advisor returned an incompatible tool call or choice as successful advice")
			}
			if tc.mixed && !strings.Contains(wire, `"name":"client_tool","type":"tool_use"`) {
				t.Fatal("the executor's client tool call was not forwarded")
			}
			if tc.emptyInput && !zeroArgs && !strings.Contains(wire, `"error_code":"unavailable"`) {
				t.Fatal("summary route accepted an empty call")
			}
			if tc.legacyLimit && !strings.Contains(wire, `"error_code":"prompt_too_long"`) {
				t.Fatal("legacy conversation route did not report its size limit")
			}
			if tc.truncated != "" {
				want := `"stop_reason":"max_tokens","text":"","type":"advisor_result"`
				if tc.truncated == "partial" {
					want = `"stop_reason":"max_tokens","text":"check the edge case","type":"advisor_result"`
				}
				if !strings.Contains(wire, want) || strings.Contains(wire, "private child thinking") {
					t.Fatal("truncated advice lost its stop reason or exposed thinking")
				}
			}
			if !strings.Contains(wire, `"type":"server_tool_use"`) || !strings.Contains(wire, `"type":"advisor_tool_result"`) ||
				!strings.Contains(wire, `"stop_reason":"`+wantStop+`"`) || strings.Contains(wire, `"name":"advisor","type":"tool_use"`) {
				t.Fatalf("invalid advisor output: %s", wire)
			}
			if tc.stream {
				var starts, stops int
				if err := codec.ReadSSEEvents(strings.NewReader(wire), func(event, _ string) (bool, error) {
					switch event {
					case "message_start":
						starts++
					case "message_stop":
						stops++
					}
					return false, nil
				}); err != nil || starts != 1 || stops != 1 {
					t.Fatalf("invalid stream envelope: starts=%d stops=%d err=%v", starts, stops, err)
				}
			} else if !json.Valid([]byte(wire)) || !strings.Contains(wire, "too_many_requests") ||
				strings.Contains(wire, "upstream diagnostics") || !strings.Contains(wire, "After advice.") {
				t.Fatalf("invalid fallback JSON: %s", wire)
			}
		})
	}
}

func checkAdvisorConversation(t *testing.T, raw []byte) {
	t.Helper()
	var request struct {
		Messages []struct{ Content string }
	}
	if err := json.Unmarshal(raw, &request); err != nil || len(request.Messages) != 1 {
		t.Error("invalid conversation request")
		return
	}
	content := request.Messages[0].Content
	if len(content) > maxAdvisorConversationBytes {
		t.Errorf("advisor context was %d bytes", len(content))
	}
	for _, want := range []string{"Earlier conversation", "Design material with [REDACTED]", "Skills restored", "Review the atomic-write design", "Before advice."} {
		_, rest, found := strings.Cut(content, want)
		if !found {
			t.Fatalf("advisor text misplaced or missed %q", want)
		}
		content = rest
	}
	for _, excluded := range []string{"private reasoning", "docs/memory-design.md", "private system instructions", "After the consultation request.", "synthetic-review-key"} {
		if strings.Contains(string(raw), excluded) {
			t.Errorf("advisor request included %q", excluded)
		}
	}
}

func checkAdvisorTranscript(t *testing.T, raw []byte) {
	t.Helper()
	var request struct {
		Messages []advisorMessage
	}
	if err := json.Unmarshal(raw, &request); err != nil || len(request.Messages) != 6 {
		t.Error("invalid advisor transcript")
		return
	}
	for i, want := range []struct{ role, evidence string }{
		{"user", "Earlier conversation"},
		{"assistant", `"file":"docs/memory-design.md"`},
		{"user", `"tool_use_id":"toolu_read_design"`},
		{"user", "Current task: Review the atomic-write design"},
		{"assistant", "Before advice."},
		{"user", "Answer that consultation directly"},
	} {
		message := request.Messages[i]
		if message.Role != want.role || !strings.Contains(string(message.Content), want.evidence) {
			t.Errorf("advisor transcript message %d missed %q or its role", i, want.evidence)
		}
	}
	compact := string(request.Messages[3].Content)
	if !strings.Contains(compact, strings.Repeat("r", 40*1024)) ||
		strings.Index(compact, "Skills restored") >= strings.Index(compact, "This session is being continued.") ||
		!strings.Contains(string(request.Messages[2].Content), "Design material with [REDACTED]") {
		t.Error("advisor did not receive the compacted message and tool result intact")
	}
	for _, expected := range []string{
		`"system":[{"cache_control":{"type":"ephemeral"},"text":"private system instructions","type":"text"}]`,
		`"tools":[{"description":"Read project evidence","input_schema":{"properties":{"file":{"type":"string"}},"type":"object"},"name":"client_tool"}]`,
		`"tool_choice":{"disable_parallel_tool_use":true,"type":"auto"}`,
		`"top_p":0.85`,
	} {
		if !strings.Contains(string(raw), expected) {
			t.Errorf("advisor transcript lost original request field %s", expected)
		}
	}
	for _, excluded := range []string{advisorToolType, "private reasoning", "After the consultation request.", "synthetic-review-key", "Most recent user request"} {
		if strings.Contains(string(raw), excluded) {
			t.Errorf("advisor transcript included %q", excluded)
		}
	}
}

func chatAdvisorFrame(w http.ResponseWriter, choice string) {
	fmt.Fprintf(w, "data: {\"id\":\"chat\",\"model\":\"deepseek\",\"choices\":[%s]}\n\n", choice)
}

func writeTruncatedAdvisor(w http.ResponseWriter, partial bool) {
	w.Header().Set("Content-Type", "text/event-stream")
	send := func(kind string, fields map[string]any) {
		fields["type"] = kind
		_ = codec.WriteSSE(w, kind, fields)
	}
	send("message_start", map[string]any{"message": map[string]any{"id": "adv", "role": "assistant", "model": "sonnet", "usage": map[string]int{"input_tokens": 10}}})
	send("content_block_start", map[string]any{"index": 0, "content_block": map[string]string{"type": "thinking", "thinking": ""}})
	thinking := strings.Repeat("private child thinking ", 600)
	for range 22 {
		send("content_block_delta", map[string]any{"index": 0, "delta": map[string]string{"type": "thinking_delta", "thinking": thinking}})
	}
	send("content_block_stop", map[string]any{"index": 0})
	if partial {
		send("content_block_start", map[string]any{"index": 1, "content_block": map[string]string{"type": "text", "text": "check the "}})
		send("content_block_delta", map[string]any{"index": 1, "delta": map[string]string{"type": "text_delta", "text": "edge case"}})
		send("content_block_stop", map[string]any{"index": 1})
	}
	send("message_delta", map[string]any{"delta": map[string]string{"stop_reason": "max_tokens"}, "usage": map[string]int{"output_tokens": 2048}})
	send("message_stop", map[string]any{})
}

type testGateway struct {
	Config  *config.Store
	handler Handler
}

func (g *testGateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		panic(err)
	}
	ingress, err := codec.ParseIngress(r, body)
	if err != nil {
		panic(err)
	}
	snap := g.Config.Snapshot()
	if policy := g.handler.LocalPolicy(snap, ingress); policy != nil && g.handler.Serve(w, r, snap, ingress, body, policy) {
		return
	}
	g.handler.Executor.ServeHTTP(w, r, snap, ingress, body)
}

func setupAdvisorGateway(t *testing.T, upstream string, off bool, mode string) *testGateway {
	t.Helper()
	dir := t.TempDir()
	sec := secret.New(filepath.Join(dir, "secrets"))
	if err := sec.Set("test-key", "synthetic-key"); err != nil {
		t.Fatal(err)
	}
	if err := sec.Set("review-key", "synthetic-review-key"); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(dir, "gateway")
	ldg, err := ledger.Open(filepath.Join(root, "usage.db"), 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	rtr := router.New(sec, router.NewSessionCacheStore(4096), router.NewHealthStore(), ldg)
	exec := executor.New(rtr, sec, ldg, nil)
	exec.Bridge = codec.NewBridge()
	exec.CaptureMode = executor.CapturePreview
	exec.MaxRequestBody = shared.DefaultMaxGatewayRequestBody
	g := &testGateway{Config: config.Open(root), handler: Handler{Executor: exec, MaxBody: shared.DefaultMaxGatewayRequestBody}}
	t.Cleanup(func() { exec.Transports.Close(); _ = ldg.Close() })
	contextMode := ""
	if mode != "" {
		contextMode = "\n    contextMode: " + mode
	}
	for _, cfg := range []struct{ kind, id, yaml string }{
		{config.KindPlan, "test-plan", fmt.Sprintf(`version: 1
id: test-plan
credential: test-key
endpoints:
  openai-chat: {baseUrl: %s}
models:
  deepseek: {endpoints: [openai-chat], modelFamily: deepseek, capabilities: {tools: true}}
`, upstream)},
		{config.KindPlan, "review-plan", fmt.Sprintf(`version: 1
id: review-plan
credential: review-key
endpoints:
  anthropic: {baseUrl: %s}
models:
  sonnet: {endpoints: [anthropic], modelFamily: anthropic, maxOutputTokens: 128000}
  sonnet-alternate: {endpoints: [anthropic], modelFamily: anthropic, maxOutputTokens: 32000}
`, upstream)},
		{config.KindRoute, "review", `version: 1
id: review
match:
  protocols: [anthropic]
  models: [review]
targets:
  - {plan: review-plan, model: sonnet, endpointProtocol: anthropic}
`},
		{config.KindRoute, "review-alternate", `version: 1
id: review-alternate
match:
  protocols: [anthropic]
  models: [review-alternate]
targets:
  - {plan: review-plan, model: sonnet-alternate, endpointProtocol: anthropic}
`},
		{config.KindRoute, "main", fmt.Sprintf(`version: 1
id: main
match:
  protocols: [anthropic]
  models: [main]
policy:
  advisor:
    enabled: %t%s
    models:
      sonnet: review
      sonnet-alternate: review-alternate
targets:
  - {plan: test-plan, model: deepseek, endpointProtocol: openai-chat}
`, !off, contextMode)},
	} {
		if err := g.Config.Draft(cfg.kind, cfg.id, []byte(cfg.yaml)); err != nil {
			t.Fatal(err)
		}
		if err := g.Config.Commit(cfg.kind, cfg.id); err != nil {
			t.Fatalf("%s: %v", cfg.id, err)
		}
	}
	return g
}

func TestAdvisorRoundForwardsServedFamilyHeader(t *testing.T) {
	var mainCalls atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/chat/completions":
			w.Header().Set("Content-Type", "text/event-stream")
			if mainCalls.Add(1) == 1 {
				chatAdvisorFrame(w, `{"delta":{"tool_calls":[{"index":0,"id":"call_advisor","type":"function","function":{"name":"advisor","arguments":"{\"context_summary\":\"context digest\",\"question\":\"latest question\"}"}}]}}`)
				chatAdvisorFrame(w, `{"delta":{},"finish_reason":"tool_calls"}`)
			} else {
				chatAdvisorFrame(w, `{"delta":{"content":"After advice."}}`)
				chatAdvisorFrame(w, `{"delta":{},"finish_reason":"stop"}`)
			}
			_, _ = io.WriteString(w, "data: [DONE]\n\n")
		case "/v1/messages":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":"adv","type":"message","role":"assistant","content":[{"type":"text","text":"check the edge case"}],"model":"sonnet","stop_reason":"end_turn","usage":{"input_tokens":10,"output_tokens":5}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer up.Close()
	g := setupAdvisorGateway(t, up.URL, false, "")
	body := `{"model":"main","stream":true,"max_tokens":64,"messages":[{"role":"user","content":"hi"}],"tools":[{"type":"advisor_20260301","name":"advisor","model":"sonnet"}]}`
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body))
	w := httptest.NewRecorder()
	g.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
	if got := w.Header().Get("X-Crabbro-Family"); got != "deepseek" {
		t.Fatalf("X-Crabbro-Family = %q, want deepseek", got)
	}
	if got := w.Header().Get("X-Crabbro-Plan"); got != "test-plan" {
		t.Fatalf("X-Crabbro-Plan = %q, want test-plan", got)
	}
	if mainCalls.Load() != 2 {
		t.Fatalf("main calls = %d, want 2", mainCalls.Load())
	}
}

func TestAdvisorSessionHintRouting(t *testing.T) {
	for _, tc := range []struct{ name, hint, metadata, want string }{
		{"ingress hint", "header-session", `{"user_id":"body-session"}`, "header-session"},
		{"metadata fallback", "", `{"user_id":" body-session "}`, "body-session"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				io.WriteString(w, `{"id":"adv","type":"message","role":"assistant","content":[{"type":"text","text":"advice"}],"model":"sonnet","stop_reason":"end_turn","usage":{"input_tokens":10,"output_tokens":5}}`)
			}))
			defer up.Close()
			g := setupAdvisorGateway(t, up.URL, false, "")
			turn := &advisorTurn{body: map[string]json.RawMessage{"metadata": json.RawMessage(tc.metadata)}, advisorMaxTokens: 100}
			reply := g.handler.askAdvisor(context.Background(), g.Config.Snapshot(), "", "review", turn, json.RawMessage(`{"context_summary":"summary","question":"question"}`), nil, nil, tc.hint)
			if reply.code != "" {
				t.Fatalf("advisor reply: %+v", reply)
			}
			entry, ok := g.handler.Executor.Router.Sessions.Get(tc.want)
			if !ok || entry.LastPlan != "review-plan" {
				t.Fatalf("session %q not routed to advisor: %+v, present=%t", tc.want, entry, ok)
			}
		})
	}
}
