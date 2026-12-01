package gateway

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/lidessen/crabbro/internal/gateway/codec"
	"github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/secret"
)

func TestLocalAdvisorRoundTrip(t *testing.T) {
	for _, tc := range []struct {
		name   string
		stream bool
		mixed  bool
		fail   bool
		model  string
		off    bool
	}{
		{name: "stream", stream: true},
		{name: "JSON", fail: true},
		{name: "mixed client tools", stream: true, mixed: true},
		{name: "select alternate advisor", stream: true, model: "sonnet-alternate[1m]"},
		{name: "unknown advisor model", stream: true, model: "uncatalogued"},
		{name: "advisor disabled", stream: true, off: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mainCalls, adviceCalls atomic.Int32
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				raw, err := io.ReadAll(req.Body)
				if err != nil {
					t.Errorf("read upstream body: %v", err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				b := string(raw)
				if req.Header.Get("Authorization") == "Bearer caller" || req.Header.Get("X-Client-Context") != "" && req.URL.Path == "/v1/messages" {
					t.Error("caller headers reached the advisor")
				}
				switch req.URL.Path {
				case "/v1/messages":
					adviceCalls.Add(1)
					wantModel := "sonnet"
					if tc.model == "sonnet-alternate[1m]" {
						wantModel = "sonnet-alternate"
					}
					if !strings.Contains(b, "context digest") || !strings.Contains(b, "latest question") ||
						strings.Contains(b, "private full history") || strings.Contains(b, `"tools"`) ||
						!strings.Contains(b, `"model":"`+wantModel+`"`) {
						t.Error("advisor received the wrong context")
					}
					w.Header().Set("Content-Type", "application/json")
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
						if !strings.Contains(b, `"context_summary"`) || strings.Contains(b, advisorToolType) {
							t.Error("advisor declaration was not converted")
						}
						chatAdvisorFrame(w, `{"delta":{"content":"Before advice. "}}`)
						chatAdvisorFrame(w, `{"delta":{"tool_calls":[{"index":0,"id":"call_advisor","type":"function","function":{"name":"advisor","arguments":"{\"context_summary\":\"context digest\","}}]}}`)
						chatAdvisorFrame(w, `{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"question\":\"latest question\"}"}}]}}`)
						if tc.mixed {
							chatAdvisorFrame(w, `{"delta":{"tool_calls":[{"index":1,"id":"call_client","type":"function","function":{"name":"client_tool","arguments":"{\"x\":1}"}}]}}`)
						}
						chatAdvisorFrame(w, `{"delta":{},"finish_reason":"tool_calls"}`)
					} else {
						want := "check the edge case"
						if tc.fail {
							want = "too_many_requests"
						} else if tc.model == "uncatalogued" {
							want = "model_not_found"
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

			g := setupAdvisorGateway(t, up.URL, tc.off)
			model := tc.model
			if model == "" {
				model = "sonnet"
			}
			choice := ""
			if tc.off {
				choice = `,"tool_choice":{"type":"tool","name":"advisor"}`
			}
			reqBody := fmt.Sprintf(`{"model":"main","stream":%t,"max_tokens":64,"messages":[{"role":"user","content":"private full history"}],
				"tools":[{"type":"advisor_20260301","name":"advisor","model":%q},
				{"name":"client_tool","input_schema":{"type":"object"}}]%s}`, tc.stream, model, choice)
			req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(reqBody))
			req.Header.Set("X-Client-Context", "synthetic")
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
			if tc.off || tc.model == "uncatalogued" {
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

func chatAdvisorFrame(w http.ResponseWriter, choice string) {
	fmt.Fprintf(w, "data: {\"id\":\"chat\",\"model\":\"deepseek\",\"choices\":[%s]}\n\n", choice)
}

func setupAdvisorGateway(t *testing.T, upstream string, off bool) *Gateway {
	t.Helper()
	dir := t.TempDir()
	sec := secret.New(filepath.Join(dir, "secrets"))
	if err := sec.Set("test-key", "synthetic-key"); err != nil {
		t.Fatal(err)
	}
	if err := sec.Set("review-key", "synthetic-review-key"); err != nil {
		t.Fatal(err)
	}
	g, err := New(Options{RootDir: filepath.Join(dir, "gateway")}, sec, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = g.Stop() })
	for _, cfg := range []struct{ kind, id, yaml string }{
		{config.KindPlan, "test-plan", fmt.Sprintf(`version: 1
id: test-plan
credential: test-key
endpoints:
  openai-chat: {baseUrl: %s}
models:
  deepseek: {endpoints: [openai-chat], capabilities: {tools: true}}
`, upstream)},
		{config.KindPlan, "review-plan", fmt.Sprintf(`version: 1
id: review-plan
credential: review-key
endpoints:
  anthropic: {baseUrl: %s}
models:
  sonnet: {endpoints: [anthropic]}
  sonnet-alternate: {endpoints: [anthropic]}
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
    enabled: %t
    models:
      sonnet: review
      sonnet-alternate: review-alternate
targets:
  - {plan: test-plan, model: deepseek, endpointProtocol: openai-chat}
`, !off)},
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
