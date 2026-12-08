package gateway

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lidessen/crabbro/internal/capture"
	"github.com/lidessen/crabbro/internal/gateway/codec"
	"github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/ring"
	"github.com/lidessen/crabbro/internal/secret"
	"github.com/lidessen/crabbro/internal/session"
)

func TestGeminiDecisionsIngressGateway(t *testing.T) {
	const gatewayToken = "fixture-gateway-token"
	const otherClientKey = "fixture-other-client-key"
	const upstreamToken = "fixture-upstream-token"
	for _, tc := range []struct {
		proto, path, requestField, response, mode string
	}{
		{
			config.ProtocolGeminiDecisions, "/v1beta/decisions", "vendor_extension",
			`{"answers":{"ok":{"type":"noul","noul":0.75}},"usage":{"total_input_tokens":12,"total_output_tokens":3},"vendor_result":true}`, "native",
		},
		{
			config.ProtocolTypeSafeJev, "/v1/systemone", "state",
			`{"answers":{"ok":{"type":"noul","noul":0.75}},"usage":{"input_tokens":12,"output_tokens":3}}`, "native",
		},
		{
			config.ProtocolOpenAIDecisions, "/v1/decisions", "input",
			`{"answers":[{"name":"ok","type":"predicate","probability":0.75}],"usage":{"input_tokens":12,"output_tokens":3}}`, "native",
		},
		{
			config.ProtocolOpenAIChat, "/v1/chat/completions", "response_format",
			`{"choices":[{"message":{"role":"assistant","content":"{\"answers\":{\"ok\":{\"noul\":0.75}}}"},"finish_reason":"stop"}],"usage":{"prompt_tokens":12,"completion_tokens":3}}`, "emulated",
		},
	} {
		t.Run(tc.proto, func(t *testing.T) {
			upstream := func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != tc.path || r.URL.RawQuery != "trace=on" {
					t.Error("unexpected upstream method, path, or query")
				}
				if tc.proto == config.ProtocolGeminiDecisions {
					if r.Header.Get("X-Goog-Api-Key") != upstreamToken || r.Header.Get("Authorization") != "" {
						t.Error("unexpected native upstream credentials")
					}
				} else if r.Header.Get("X-Goog-Api-Key") != "" || r.Header.Get("Authorization") != "Bearer "+upstreamToken {
					t.Error("unexpected translated upstream credentials")
				}
				var body map[string]json.RawMessage
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
				}
				if string(body["model"]) != `"upstream-model"` || len(body[tc.requestField]) == 0 {
					t.Errorf("upstream body has the wrong model or lacks %s", tc.requestField)
				}
				if tc.proto == config.ProtocolOpenAIDecisions && !strings.Contains(string(body["questions"]), `"type":"predicate"`) {
					t.Error("missing translated predicate question")
				}
				w.Header().Set("Content-Type", "application/json")
				io.WriteString(w, tc.response)
			}

			dir := t.TempDir()
			secrets := secret.New(filepath.Join(dir, "secrets"))
			if err := secrets.Set("test", upstreamToken); err != nil {
				t.Fatal(err)
			}
			records := ring.NewRequestBuffer(8)
			sink := capture.NewDefaultSink(records, capture.NewBodyCache(1<<20, 64*1024), capture.NewEventHub(), session.New(8), nil)
			gw, err := New(Options{RootDir: filepath.Join(dir, "gateway"), Token: gatewayToken}, secrets, sink)
			if err != nil {
				t.Fatal(err)
			}
			defer gw.Stop()
			transport, err := gw.Executor.Transports.ForProxy("")
			if err != nil {
				t.Fatal(err)
			}
			// Exercise HTTP serialization without requiring a listening socket.
			transport.DisableKeepAlives = true
			transport.DialContext = func(context.Context, string, string) (net.Conn, error) {
				client, server := net.Pipe()
				go func() {
					defer server.Close()
					req, err := http.ReadRequest(bufio.NewReader(server))
					if err != nil {
						t.Error(err)
						return
					}
					defer req.Body.Close()
					w := httptest.NewRecorder()
					upstream(w, req)
					resp := w.Result()
					defer resp.Body.Close()
					if err := resp.Write(server); err != nil {
						t.Error(err)
					}
				}()
				return client, nil
			}

			plan := fmt.Sprintf("version: 1\nid: backend\ncredential: test\nendpoints:\n  %s:\n    baseUrl: http://backend.invalid\nmodels:\n  upstream-model:\n    tier: fast\n", tc.proto)
			route := fmt.Sprintf(`version: 1
id: decision
family: decision
match:
  protocols: [gemini-decisions]
  models: [local]
policy:
  preset: strict-failover
  allowCrossProtocol: true
  allowEmulation: %t
targets:
  - plan: backend
    model: upstream-model
    endpointProtocol: %s
`, tc.mode == "emulated", tc.proto)
			for _, c := range []struct{ kind, id, body string }{
				{config.KindPlan, "backend", plan},
				{config.KindRoute, "decision", route},
			} {
				if err := gw.Config.Draft(c.kind, c.id, []byte(c.body)); err != nil {
					t.Fatal(err)
				}
				if err := gw.Config.Commit(c.kind, c.id); err != nil {
					t.Fatal(err)
				}
			}
			const body = `{"model":"local","input":"hello","questions":{"ok":{"type":"noul","instructions":"Ready?"}},"vendor_extension":true}`
			dreq, err := codec.DecodeGeminiDecisionRequest([]byte(body))
			if err != nil {
				t.Fatal(err)
			}
			for _, auth := range []struct{ queryKey, headerKey string }{
				{gatewayToken, otherClientKey},
				{otherClientKey, gatewayToken},
			} {
				req := httptest.NewRequest(http.MethodPost, "/v1beta/decisions?trace=on&key="+auth.queryKey, strings.NewReader(body))
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("X-Goog-Api-Key", auth.headerKey)
				w := httptest.NewRecorder()
				gw.ServeHTTP(w, req)
				if w.Code != http.StatusOK || w.Header().Get("X-Crabbro-Decision-Mode") != tc.mode {
					t.Fatalf("unexpected gateway status or mode: %d %s", w.Code, w.Body)
				}
				dresp, err := codec.DecodeGeminiDecisionResponse(w.Body.Bytes(), dreq, "local")
				if err != nil {
					t.Fatal(err)
				}
				if a := dresp.Answers["ok"]; a.Noul == nil || *a.Noul != 0.75 || dresp.Usage.InputTokens != 12 || dresp.Usage.OutputTokens != 3 {
					t.Fatalf("unexpected answer or usage: %+v", dresp)
				}
				if tc.proto == config.ProtocolGeminiDecisions && !strings.Contains(w.Body.String(), `"vendor_result":true`) {
					t.Fatal("native response lost its vendor field")
				}
			}
			captured := records.List(0)
			if len(captured) != 2 {
				t.Fatalf("captured %d requests, want 2", len(captured))
			}
			for _, rec := range captured {
				if rec.Gateway == nil || rec.Gateway.IngressProtocol != config.ProtocolGeminiDecisions || rec.Query != "trace=on" {
					t.Fatal("unexpected captured protocol or query")
				}
				data, err := json.Marshal(rec)
				if err != nil {
					t.Fatal(err)
				}
				for _, key := range []string{gatewayToken, otherClientKey, upstreamToken} {
					if strings.Contains(string(data), key) {
						t.Fatal("captured record contains a credential")
					}
				}
			}
		})
	}
}
