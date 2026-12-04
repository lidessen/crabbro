package gateway

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/secret"
)

func TestAdvisorThroughNewGatewayOffload(t *testing.T) {
	var primary, advice atomic.Int32
	upstream := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read request: %v", err)
			return
		}
		switch r.URL.Path {
		case "/v1/messages":
			advice.Add(1)
			if !strings.Contains(string(raw), "latest question") {
				t.Error("advisor did not receive the question")
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":"adv","type":"message","role":"assistant","content":[{"type":"text","text":"check the edge case"}],"model":"sonnet","stop_reason":"end_turn","usage":{"input_tokens":10,"output_tokens":5}}`)
		case "/v1/chat/completions":
			w.Header().Set("Content-Type", "text/event-stream")
			if primary.Add(1) == 1 {
				_, _ = io.WriteString(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_advisor\",\"type\":\"function\",\"function\":{\"name\":\"advisor\",\"arguments\":\"{\\\"context_summary\\\":\\\"context digest\\\",\\\"question\\\":\\\"latest question\\\"}\"}}]},\"finish_reason\":null}]}\n\n")
				_, _ = io.WriteString(w, "data: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\n")
			} else {
				if !strings.Contains(string(raw), "check the edge case") {
					t.Error("primary did not receive advice")
				}
				_, _ = io.WriteString(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"After advice.\"},\"finish_reason\":\"stop\"}]}\n\n")
			}
			_, _ = io.WriteString(w, "data: [DONE]\n\n")
		default:
			http.NotFound(w, r)
		}
	})
	dir := t.TempDir()
	sec := secret.New(filepath.Join(dir, "secrets"))
	if err := sec.Set("test-key", "synthetic-key"); err != nil {
		t.Fatal(err)
	}
	gw, err := New(Options{RootDir: filepath.Join(dir, "gateway")}, sec, nil)
	if err != nil {
		t.Fatal(err)
	}
	tr, err := gw.Executor.Transports.ForProxy("")
	if err != nil {
		t.Fatal(err)
	}
	tr.DialContext = func(_ context.Context, _, _ string) (net.Conn, error) {
		client, server := net.Pipe()
		go func() {
			defer server.Close()
			req, err := http.ReadRequest(bufio.NewReader(server))
			if err != nil {
				return
			}
			recorder := httptest.NewRecorder()
			upstream.ServeHTTP(recorder, req)
			resp := recorder.Result()
			defer resp.Body.Close()
			resp.Close = true
			_ = resp.Write(server)
		}()
		return client, nil
	}
	t.Cleanup(func() { gw.Executor.Transports.Close(); _ = gw.Ledger.Close() })
	for _, c := range []struct{ kind, id, body string }{
		{config.KindPlan, "primary", fmt.Sprintf("version: 1\nid: primary\ncredential: test-key\nendpoints:\n  openai-chat: {baseUrl: %s}\nmodels:\n  deepseek: {endpoints: [openai-chat], capabilities: {tools: true}}\n", "http://upstream.invalid")},
		{config.KindPlan, "review", fmt.Sprintf("version: 1\nid: review\ncredential: test-key\nendpoints:\n  anthropic: {baseUrl: %s}\nmodels:\n  sonnet: {endpoints: [anthropic], maxOutputTokens: 128000}\n", "http://upstream.invalid")},
		{config.KindRoute, "review", "version: 1\nid: review\nmatch:\n  protocols: [anthropic]\n  models: [review]\ntargets:\n  - {plan: review, model: sonnet, endpointProtocol: anthropic}\n"},
		{config.KindRoute, "main", "version: 1\nid: main\nmatch:\n  protocols: [anthropic]\n  models: [main]\npolicy:\n  advisor:\n    enabled: true\n    models:\n      sonnet: review\ntargets:\n  - {plan: primary, model: deepseek, endpointProtocol: openai-chat}\n"},
	} {
		if err := gw.Config.Draft(c.kind, c.id, []byte(c.body)); err != nil {
			t.Fatal(err)
		}
		if err := gw.Config.Commit(c.kind, c.id); err != nil {
			t.Fatalf("%s: %v", c.id, err)
		}
	}
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"main","max_tokens":64,"messages":[{"role":"user","content":"hello"}],"tools":[{"type":"advisor_20260301","name":"advisor","model":"sonnet"}]}`))
	resp, err := gw.Offload(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "After advice.") || !strings.Contains(string(body), "advisor_tool_result") || primary.Load() != 2 || advice.Load() != 1 {
		t.Fatalf("status=%d primary=%d advice=%d body=%s err=%v", resp.StatusCode, primary.Load(), advice.Load(), body, err)
	}
}
