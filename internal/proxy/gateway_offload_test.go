package proxy

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lidessen/crabbro/internal/gateway"
	"github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/ring"
	"github.com/lidessen/crabbro/internal/rule"
	"github.com/lidessen/crabbro/internal/secret"
	"github.com/lidessen/crabbro/internal/shared"
	"github.com/lidessen/crabbro/pkg/api"
)

const offloadRule = `version: 1
id: offload
on:
  request:
    method: POST
    path: /v1/responses
request:
  pipeline:
    - uses: crabbro.gateway-offload
      with:
        protocol: responses
        model: mock-plan/mock-model
`

type offloadFunc func(*http.Request) (*http.Response, error)

func (f offloadFunc) Offload(r *http.Request) (*http.Response, error) { return f(r) }

func offloadProxy(t *testing.T, offloader GatewayOffloader) *Proxy {
	t.Helper()
	return offloadProxyWithRule(t, offloader, offloadRule)
}

func offloadProxyWithRule(t *testing.T, offloader GatewayOffloader, script string) *Proxy {
	t.Helper()
	rs := rule.NewRuleStore()
	if _, err := rs.Create("offload", 10, script); err != nil {
		t.Fatal(err)
	}
	p := New("127.0.0.1:0", ring.NewRequestBuffer(20), rs, rule.NewRuleEngine())
	p.GatewayOffloader = offloader
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Stop() })
	return p
}

type lockedLog struct {
	mu   sync.Mutex
	data bytes.Buffer
}

func (b *lockedLog) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.data.Write(p)
}
func (b *lockedLog) String() string { b.mu.Lock(); defer b.mu.Unlock(); return b.data.String() }

func TestGatewayOffloadEndToEnd(t *testing.T) {
	logs := &lockedLog{}
	originalLog := log.Writer()
	log.SetOutput(logs)
	t.Cleanup(func() { log.SetOutput(originalLog) })
	var subscriptionCalls atomic.Int32
	subscription := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		subscriptionCalls.Add(1)
		_, _ = io.WriteString(w, "subscription")
	}))
	defer subscription.Close()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		all := r.URL.String() + fmt.Sprint(r.Header) + string(body)
		for _, private := range []string{"synthetic-auth", "synthetic-cookie", "synthetic-query", "synthetic-account", "subscription-model"} {
			if strings.Contains(all, private) {
				t.Error("subscription value reached gateway upstream")
			}
		}
		if r.URL.RawQuery != "" || !strings.Contains(string(body), `"model":"mock-model"`) {
			t.Errorf("unexpected gateway request: %s %s", r.URL, body)
		}
		if strings.Contains(string(body), `"stream":true`) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_1\",\"status\":\"completed\",\"output\":[{\"type\":\"message\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":\"ok\"}]}]}}\n\n")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"resp_1","object":"response","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}]}`)
	}))
	defer upstream.Close()
	dir := t.TempDir()
	sec := secret.New(filepath.Join(dir, "secrets"))
	if err := sec.Set("gateway_key", "synthetic-gateway-key"); err != nil {
		t.Fatal(err)
	}
	gw, err := gateway.New(gateway.Options{RootDir: filepath.Join(dir, "gateway"), Token: "synthetic-local-token"}, sec, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer gw.Stop()
	plan := fmt.Sprintf("version: 1\nid: mock-plan\ncredential: gateway_key\nendpoints:\n  openai-responses:\n    baseUrl: %s\nmodels:\n  mock-model:\n    tier: strong\n", upstream.URL)
	if err := gw.Config.Draft(config.KindPlan, "mock-plan", []byte(plan)); err != nil {
		t.Fatal(err)
	}
	if err := gw.Config.Commit(config.KindPlan, "mock-plan"); err != nil {
		t.Fatal(err)
	}
	p := offloadProxy(t, gw)
	client := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(mustParse(t, "http://"+p.Addr()))}}
	for _, stream := range []bool{false, true} {
		body := fmt.Sprintf(`{"model":"subscription-model","input":"hello synthetic-auth","stream":%t,"metadata":{"account":"synthetic-account"}}`, stream)
		req, _ := http.NewRequest(http.MethodPost, subscription.URL+"/v1/responses?token=synthetic-query", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer synthetic-auth")
		req.Header.Set("Cookie", "synthetic-cookie")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		got, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 200 || !strings.Contains(string(got), "resp_1") {
			t.Fatalf("status %d body %s", resp.StatusCode, got)
		}
		if stream && !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
			t.Fatal("missing SSE content type")
		}
	}
	resp, err := client.Get(subscription.URL + "/miss")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if subscriptionCalls.Load() != 1 {
		t.Fatalf("subscription calls = %d", subscriptionCalls.Load())
	}
	for _, rec := range p.DefaultSink().List(0) {
		if rec.Path != "/v1/responses" {
			continue
		}
		data, _ := json.Marshal(rec)
		body := p.DefaultSink().GetBody(rec.RequestBodyRef)
		for _, private := range []string{"synthetic-auth", "synthetic-cookie", "synthetic-query", "synthetic-account", "subscription-model"} {
			if strings.Contains(string(data)+string(body), private) {
				t.Errorf("subscription value reached capture")
			}
		}
		if rec.Query != "" || rec.Host != "gateway.internal" || !strings.Contains(string(body), `"model":"mock-plan/mock-model"`) {
			t.Fatalf("unexpected capture: %s %s", data, body)
		}
		if len(rec.OffloadAttempts) != 1 || rec.OffloadAttempts[0].Outcome != api.OffloadForwarded || rec.OffloadAttempts[0].RuleID == "" {
			t.Fatalf("missing forwarding receipt: %+v", rec.OffloadAttempts)
		}
	}
	for _, private := range []string{"synthetic-auth", "synthetic-cookie", "synthetic-query", "synthetic-account", "subscription-model"} {
		if strings.Contains(logs.String(), private) {
			t.Error("subscription value reached logs")
		}
	}
}

func TestGatewayOffloadFailClosedAndCancellation(t *testing.T) {
	var calls atomic.Int32
	subscription := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1) }))
	defer subscription.Close()
	p := offloadProxy(t, offloadFunc(func(r *http.Request) (*http.Response, error) { return nil, errors.New("synthetic failure") }))
	client := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(mustParse(t, "http://"+p.Addr()))}}
	resp, err := client.Post(subscription.URL+"/v1/responses", "application/json", strings.NewReader(`{"input":"hello"}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadGateway || calls.Load() != 0 {
		t.Fatalf("status %d; upstream calls %d", resp.StatusCode, calls.Load())
	}

	started, canceled := make(chan struct{}), make(chan struct{})
	p2 := offloadProxy(t, offloadFunc(func(r *http.Request) (*http.Response, error) {
		close(started)
		<-r.Context().Done()
		close(canceled)
		return nil, r.Context().Err()
	}))
	client2 := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(mustParse(t, "http://"+p2.Addr()))}}
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, subscription.URL+"/v1/responses", strings.NewReader(`{"input":"hello"}`))
	done := make(chan struct{})
	go func() {
		defer close(done)
		r, _ := client2.Do(req)
		if r != nil {
			r.Body.Close()
		}
	}()
	<-started
	cancel()
	select {
	case <-canceled:
	case <-time.After(3 * time.Second):
		t.Fatal("gateway context not canceled")
	}
	<-done
	if calls.Load() != 0 {
		t.Fatal("canceled request reached subscription")
	}
}

func TestGatewayOffloadFallback(t *testing.T) {
	for _, tc := range []struct {
		name      string
		offloader GatewayOffloader
		body      string
		fallback  bool
		status    int
	}{
		{"error default", offloadFunc(func(*http.Request) (*http.Response, error) { return nil, errors.New("failure") }), `{"input":"hello"}`, false, http.StatusBadGateway},
		{"nil default", nil, `{"input":"hello"}`, false, http.StatusBadGateway},
		{"error fallback", offloadFunc(func(r *http.Request) (*http.Response, error) {
			_, _ = io.ReadAll(r.Body)
			return nil, errors.New("failure")
		}), `{"input":"hello"}`, true, http.StatusOK},
		{"nil fallback", nil, `{"input":"hello"}`, true, http.StatusOK},
		{"invalid body fallback", nil, `invalid json`, true, http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				body, _ := io.ReadAll(r.Body)
				if string(body) != tc.body || r.URL.RawQuery != "test=original" || r.Header.Get("Authorization") != "Bearer original" {
					t.Errorf("unexpected upstream request: body=%q query=%q authorization=%q", body, r.URL.RawQuery, r.Header.Get("Authorization"))
				}
			}))
			defer upstream.Close()
			script := offloadRule
			if tc.fallback {
				script += "        fallbackToUpstream: true\n"
			}
			p := offloadProxyWithRule(t, tc.offloader, script)
			client := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(mustParse(t, "http://"+p.Addr()))}}
			req, _ := http.NewRequest(http.MethodPost, upstream.URL+"/v1/responses?test=original", strings.NewReader(tc.body))
			req.Header.Set("Authorization", "Bearer original")
			resp, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != tc.status || (calls.Load() == 1) != tc.fallback {
				t.Fatalf("status %d; upstream calls %d", resp.StatusCode, calls.Load())
			}
			want := api.OffloadFailed
			if tc.fallback {
				want = api.OffloadFallback
			}
			records := p.DefaultSink().List(0)
			if len(records) != 1 || len(records[0].OffloadAttempts) != 1 || records[0].OffloadAttempts[0].Outcome != want {
				t.Fatalf("missing %q receipt", want)
			}
		})
	}
}

func TestGatewayOffloadGroupedModels(t *testing.T) {
	const script = `version: 1
id: offload
on:
  request:
    method: POST
    path: /v1/messages
request:
  pipeline:
    - uses: crabbro.rewrite-request-json
      with:
        edits:
          - select: "$"
            set: {max_tokens: 17}
    - uses: crabbro.gateway-offload
      with:
        protocol: anthropic-messages
        modelOverrides:
          - models: [fast, coding]
            target: fast-route
          - models: [strong, review]
            target: plan/strong
`
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var payload struct {
			Model     string `json:"model"`
			MaxTokens int    `json:"max_tokens"`
		}
		if err := json.NewDecoder(req.Body).Decode(&payload); err != nil {
			t.Error(err)
		}
		if payload.Model != "native" || payload.MaxTokens != 48 || req.Header.Get("Authorization") != "Bearer fixture-auth" {
			t.Error("unmatched request was modified")
		}
		_, _ = io.WriteString(w, "original")
	}))
	defer upstream.Close()
	p := offloadProxyWithRule(t, offloadFunc(func(req *http.Request) (*http.Response, error) {
		var payload struct {
			Model     string `json:"model"`
			MaxTokens int    `json:"max_tokens"`
		}
		if err := json.NewDecoder(req.Body).Decode(&payload); err != nil {
			return nil, err
		}
		if payload.MaxTokens != 17 || req.Header.Get("Authorization") != "" {
			t.Error("gateway request did not apply JSON edits and credential isolation")
		}
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(payload.Model))}, nil
	}), script)
	for _, tc := range []struct{ model, response string }{
		{"fast", "fast-route"}, {"coding[1m]", "fast-route"}, {"strong", "plan/strong"}, {"review", "plan/strong"}, {"native", "original"},
	} {
		body := fmt.Sprintf(`{"max_tokens":48,"system":"%s","model":%q}`, strings.Repeat("x", shared.MaxBodySize+1), tc.model)
		req := httptest.NewRequest(http.MethodPost, upstream.URL+"/v1/messages", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer fixture-auth")
		w := httptest.NewRecorder()
		p.handleProxy(w, req)
		if w.Code != http.StatusOK || w.Body.String() != tc.response {
			t.Fatalf("model %s got %d %q, want %q", tc.model, w.Code, w.Body.String(), tc.response)
		}
	}
}

func TestGatewayOffloadConfiguresNativeWebSearchUpstream(t *testing.T) {
	const ruleDoc = `version: 1
id: offload
on:
  request:
    method: POST
    path: /v1/messages
request:
  pipeline:
    - uses: crabbro.rewrite-request-json
      with:
        edits:
          - select: "$"
            set: {max_tokens: 17}
    - uses: crabbro.gateway-offload
      with:
        protocol: anthropic-messages
        model: coding
        clientModels: [alias]
        webSearchUpstreamModel: %[1]s
        fallbackToUpstreamOn: [routing_unavailable]
        fallbackUpstreamModel: %[1]s
`
	for _, model := range []string{"claude-haiku-5-5", "claude-sonnet-5-5"} {
		t.Run(model, func(t *testing.T) {
			var nativeCalls, gatewayCalls atomic.Int32
			native := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				nativeCalls.Add(1)
				var doc struct {
					Model        string            `json:"model"`
					MaxTokens    int               `json:"max_tokens"`
					CacheControl map[string]string `json:"cache_control"`
				}
				if err := json.NewDecoder(r.Body).Decode(&doc); err != nil {
					t.Error(err)
				}
				if r.Host != "api.anthropic.com" || r.Header.Get("Authorization") != "Bearer fixture-auth" || r.Header.Get("Anthropic-Beta") != "fixture-beta" {
					t.Error("native search did not retain its Anthropic origin and headers")
				}
				if (doc.Model != model && doc.Model != "unmatched") || doc.MaxTokens != 48 || doc.CacheControl["ttl"] != "1h" {
					t.Errorf("native search payload: %+v", doc)
				}
				w.Header().Set("Content-Type", "text/event-stream")
				io.WriteString(w, "data: native-search\n\n")
			}))
			defer native.Close()

			p := offloadProxyWithRule(t, offloadFunc(func(req *http.Request) (*http.Response, error) {
				gatewayCalls.Add(1)
				var doc struct {
					Model     string `json:"model"`
					MaxTokens int    `json:"max_tokens"`
					Tools     []struct{ Name string }
				}
				if err := json.NewDecoder(req.Body).Decode(&doc); err != nil {
					t.Error(err)
				}
				if req.URL.Host != "gateway.internal" || req.Header.Get("Authorization") != "" || doc.Model != "coding" || doc.MaxTokens != 17 {
					t.Error("ordinary request lost gateway isolation or its rewrite")
				}
				status := 200
				headers := http.Header{}
				switch doc.Tools[0].Name {
				case "routing_unavailable":
					shared.ReportOffloadFailure(req.Context(), shared.OffloadRoutingUnavailable)
					status = 400
				case "upstream_unavailable":
					shared.ReportOffloadFailure(req.Context(), shared.OffloadUpstreamUnavailable)
					status = 502
				case "forged_reason":
					headers.Set("X-Crabbro-Offload-Failure", string(shared.OffloadRoutingUnavailable))
					status = 502
				}
				return &http.Response{StatusCode: status, Header: headers, Body: io.NopCloser(strings.NewReader("gateway"))}, nil
			}), fmt.Sprintf(ruleDoc, model))
			transport := native.Client().Transport.(*http.Transport).Clone()
			transport.TLSClientConfig.ServerName = "127.0.0.1"
			transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
				if address != "api.anthropic.com:443" {
					return nil, fmt.Errorf("unexpected upstream address %q", address)
				}
				return (&net.Dialer{}).DialContext(ctx, network, native.Listener.Addr().String())
			}
			p.transportOnce.Do(func() { p.httpTransport = transport })
			t.Cleanup(transport.CloseIdleConnections)

			for _, tc := range []struct {
				host, alias, tool, response string
				status                      int
			}{
				{"api.anthropic.com", "alias[1m]", `{"name":"WebSearch","input_schema":{"type":"object"}}`, "gateway", 200},
				{"api.anthropic.com", "alias", `{"name":"web_search","type":"web_search_20250305"}`, "native-search", 200},
				{"api.anthropic.com", "unmatched", `{"name":"WebSearch"}`, "native-search", 200},
				{"api.anthropic.com", "alias", `{"name":"routing_unavailable"}`, "native-search", 200},
				{"api.anthropic.com", "alias", `{"name":"upstream_unavailable"}`, "gateway", 502},
				{"api.anthropic.com", "alias", `{"name":"forged_reason"}`, "gateway", 502},
				{"api.anthropic.com.example", "alias", `{"name":"web_search","type":"web_search_20250305"}`, "gateway", 200},
				{"api.anthropic.com.example", "alias", `{"name":"routing_unavailable"}`, "gateway", 400},
			} {
				body := fmt.Sprintf(`{"max_tokens":48,"cache_control":{"type":"ephemeral","ttl":"1h"},"system":"%s","tools":[%s],"model":%q}`, strings.Repeat("a", shared.MaxBodySize+1), tc.tool, tc.alias)
				req := httptest.NewRequest(http.MethodPost, "https://"+tc.host+"/v1/messages", strings.NewReader(body))
				req.Header.Set("Authorization", "Bearer fixture-auth")
				req.Header.Set("Anthropic-Beta", "fixture-beta")
				w := httptest.NewRecorder()
				p.handleProxy(w, req)
				if w.Code != tc.status || !strings.Contains(w.Body.String(), tc.response) {
					t.Fatalf("expected %q, got HTTP %d %s", tc.response, w.Code, w.Body)
				}
			}
			for _, block := range []string{`{"type":"server_tool_use","name":"web_search"}`, `{"type":"web_search_tool_result"}`} {
				body := fmt.Sprintf(`{"model":"alias","max_tokens":48,"cache_control":{"ttl":"1h"},"tools":[{"name":"ordinary"}],"messages":[{"content":[%s]}]}`, block)
				req := httptest.NewRequest(http.MethodPost, "https://api.anthropic.com/v1/messages", strings.NewReader(body))
				req.Header.Set("Authorization", "Bearer fixture-auth")
				req.Header.Set("Anthropic-Beta", "fixture-beta")
				w := httptest.NewRecorder()
				p.handleProxy(w, req)
				if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "native-search") {
					t.Fatalf("history block %s: %d %s", block, w.Code, w.Body)
				}
			}
			if nativeCalls.Load() != 5 || gatewayCalls.Load() != 6 {
				t.Fatalf("native calls=%d, gateway calls=%d", nativeCalls.Load(), gatewayCalls.Load())
			}
		})
	}
}

func TestGatewayOffloadFallbackRestoresRequest(t *testing.T) {
	for _, tc := range []struct {
		name      string
		body      string
		offloader GatewayOffloader
	}{
		{"invalid body", "invalid json", nil},
		{"missing offloader", `{"input":"hello"}`, nil},
		{"offloader error", `{"input":"hello"}`, offloadFunc(func(r *http.Request) (*http.Response, error) {
			_, _ = io.ReadAll(r.Body)
			return nil, errors.New("failure")
		})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req, _ := http.NewRequest(http.MethodPost, "http://example.test/v1/responses?token=original", strings.NewReader(tc.body))
			req.Header.Set("Authorization", "Bearer original")
			ex := &Exchange{ctx: context.Background(), outbound: req, sourceURL: req.URL, sourceHeader: req.Header.Clone(), record: &shared.Request{Host: "example.test"}}
			originalRecord := ex.record
			p := &Proxy{GatewayOffloader: tc.offloader}
			_, err := p.offload(ex, shared.RuleAction{Params: map[string]any{"protocol": "responses", "model": "test/model", "fallbackToUpstream": true}})
			if !errors.Is(err, errOffloadFallback) || ex.offloaded || ex.decision != "gateway-offload-fallback" || ex.record != originalRecord || ex.outbound != req {
				t.Fatalf("fallback state: error=%v offloaded=%v decision=%q", err, ex.offloaded, ex.decision)
			}
			body, readErr := io.ReadAll(ex.outbound.Body)
			if readErr != nil || string(body) != tc.body || ex.outbound.URL.RawQuery != "token=original" || ex.outbound.Header.Get("Authorization") != "Bearer original" {
				t.Fatalf("original request not restored: body=%q error=%v", body, readErr)
			}
		})
	}
}

func TestGatewayOffloadStreamingFlushAndCancel(t *testing.T) {
	started := make(chan struct{})
	stopped := make(chan struct{})
	p := offloadProxy(t, offloadFunc(func(r *http.Request) (*http.Response, error) {
		body, _ := io.ReadAll(r.Body)
		if r.URL.RawQuery != "" || r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" || r.Header.Get("Anthropic-Beta") != "prompt-caching" || r.Header.Get("X-Client-Info") != "client" || strings.Contains(string(body), "synthetic-private") {
			t.Error("unclean offload ingress")
		}
		reader, writer := io.Pipe()
		go func() {
			defer close(stopped)
			_, _ = io.WriteString(writer, "data: first\n\n")
			close(started)
			<-r.Context().Done()
			_ = writer.Close()
		}()
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: reader}, nil
	}))
	client := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(mustParse(t, "http://"+p.Addr()))}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, "http://subscription.example/v1/responses?token=synthetic-private", strings.NewReader(`{"input":"hello"}`))
	req.Header.Set("Authorization", "synthetic-private")
	req.Header.Set("Cookie", "session=synthetic-private")
	req.Header.Set("Anthropic-Beta", "prompt-caching")
	req.Header.Set("X-Client-Info", "client")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	first := make([]byte, len("data: first\n\n"))
	if _, err := io.ReadFull(resp.Body, first); err != nil || string(first) != "data: first\n\n" {
		t.Fatalf("first event: %q %v", first, err)
	}
	<-started
	cancel()
	resp.Body.Close()
	select {
	case <-stopped:
	case <-time.After(3 * time.Second):
		t.Fatal("stream cancellation did not reach gateway")
	}
}

func TestGatewayOffloadInvalidRequestCapture(t *testing.T) {
	p := offloadProxy(t, offloadFunc(func(*http.Request) (*http.Response, error) {
		t.Error("invalid request reached gateway")
		return nil, nil
	}))
	client := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(mustParse(t, "http://"+p.Addr()))}}
	req, _ := http.NewRequest(http.MethodPost, "http://subscription.example/v1/responses?token=synthetic-private", strings.NewReader(`{"input":"synthetic-private"`))
	req.Header.Set("Authorization", "synthetic-private")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("status %d", resp.StatusCode)
	}
	for _, rec := range p.DefaultSink().List(0) {
		data, _ := json.Marshal(rec)
		if strings.Contains(string(data)+string(p.DefaultSink().GetBody(rec.RequestBodyRef)), "synthetic-private") {
			t.Fatal("invalid request leaked to capture")
		}
	}
}

func TestGatewayOffloadRuleModelOptions(t *testing.T) {
	script := strings.Replace(offloadRule, "protocol: responses", "protocol: anthropic-count-tokens", 1) + "        modelMap:\n          'claude-haiku-*': route/small\n        preserveClientModel: true\n"
	rs := rule.NewRuleStore()
	if _, err := rs.Create("offload", 10, script); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ client, want string }{{"claude-haiku-1", "route/small"}, {"claude-main", "claude-main"}} {
		t.Run(tc.client, func(t *testing.T) {
			p := New("127.0.0.1:0", ring.NewRequestBuffer(20), rs, rule.NewRuleEngine())
			p.GatewayOffloader = offloadFunc(func(r *http.Request) (*http.Response, error) {
				var body map[string]any
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
				}
				if r.URL.Path != "/v1/messages/count_tokens" || body["model"] != tc.want {
					t.Errorf("path %s body %v", r.URL.Path, body)
				}
				return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"input_tokens":1}`))}, nil
			})
			if err := p.Start(); err != nil {
				t.Fatal(err)
			}
			defer p.Stop()
			client := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(mustParse(t, "http://"+p.Addr()))}}
			resp, err := client.Post("http://subscription.example/v1/responses", "application/json", strings.NewReader(fmt.Sprintf(`{"model":%q,"messages":[]}`, tc.client)))
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != 200 {
				t.Fatalf("status %d", resp.StatusCode)
			}
		})
	}
}

type limitedOffloader struct {
	limit int64
	calls int
}

func (o *limitedOffloader) MaxRequestBody() int64 { return o.limit }
func (o *limitedOffloader) Offload(r *http.Request) (*http.Response, error) {
	o.calls++
	return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: http.NoBody}, nil
}

func TestGatewayOffloadCustomMaxRequestBody(t *testing.T) {
	for _, tc := range []struct {
		name      string
		limit     int64
		wantCalls int
	}{
		{name: "exceeds limit", limit: 10},
		{name: "within limit", limit: 1024, wantCalls: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			offloader := &limitedOffloader{limit: tc.limit}
			req := httptest.NewRequest(http.MethodPost, "http://example.test/v1/responses", strings.NewReader(`{"input":"hello"}`))
			ex := &Exchange{ctx: req.Context(), outbound: req, sourceURL: req.URL, sourceHeader: req.Header.Clone(), record: &shared.Request{}}
			p := &Proxy{GatewayOffloader: offloader}
			resp, err := p.offload(ex, shared.RuleAction{Params: map[string]any{"protocol": "responses", "model": "test/model"}})
			if (err == nil) != (tc.wantCalls == 1) || offloader.calls != tc.wantCalls {
				t.Fatalf("response=%v error=%v calls=%d", resp, err, offloader.calls)
			}
		})
	}
}

func TestGatewayOffloadGzipAndUnmatchedPassthrough(t *testing.T) {
	const script = `version: 1
id: offload
on:
  request:
    method: POST
    path: /v1/messages
request:
  pipeline:
    - uses: crabbro.gateway-offload
      with:
        protocol: anthropic-messages
        model: route
        clientModels: [matched]
`
	check := func(r *http.Request, want string) {
		t.Helper()
		if r.Header.Get("Content-Encoding") != "" {
			t.Error("stale content encoding")
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body["model"] != want {
			t.Errorf("body = %v, error = %v", body, err)
		}
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		check(r, "unmatched")
		_, _ = io.WriteString(w, "upstream")
	}))
	defer upstream.Close()
	p := offloadProxyWithRule(t, offloadFunc(func(r *http.Request) (*http.Response, error) {
		check(r, "route")
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("gateway"))}, nil
	}), script)
	for _, tc := range []struct{ model, want string }{{"matched", "gateway"}, {"unmatched", "upstream"}} {
		var buf bytes.Buffer
		gz := gzip.NewWriter(&buf)
		_, _ = fmt.Fprintf(gz, `{"model":%q,"messages":[]}`, tc.model)
		_ = gz.Close()
		req := httptest.NewRequest(http.MethodPost, upstream.URL+"/v1/messages", &buf)
		req.Header.Set("Content-Encoding", "gzip")
		w := httptest.NewRecorder()
		p.handleProxy(w, req)
		if w.Code != 200 || w.Body.String() != tc.want {
			t.Fatalf("%s: %d %s", tc.model, w.Code, w.Body)
		}
	}
}

func TestGatewayOffloadBodyBytesAndErrorStatuses(t *testing.T) {
	p := offloadProxy(t, &limitedOffloader{limit: int64(shared.MaxBodySize) + 2048})
	large := fmt.Sprintf(`{"input":"%s"}`, strings.Repeat("x", shared.MaxBodySize+512))
	req := httptest.NewRequest(http.MethodPost, "http://subscription.example/v1/responses", strings.NewReader(large))
	w := httptest.NewRecorder()
	p.handleProxy(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("large body status = %d %s", w.Code, w.Body.String())
	}
	recs := p.DefaultSink().List(0)
	if len(recs) != 1 || !recs[0].RequestBodyTruncated || recs[0].RequestBodyBytes <= int64(shared.MaxBodySize) {
		t.Fatalf("expected full RequestBodyBytes > MaxBodySize, got %+v", recs)
	}

	pSmall := offloadProxy(t, &limitedOffloader{limit: 32})
	reqOver := httptest.NewRequest(http.MethodPost, "http://subscription.example/v1/responses", strings.NewReader(`{"input":"`+strings.Repeat("y", 100)+`"}`))
	wOver := httptest.NewRecorder()
	pSmall.handleProxy(wOver, reqOver)
	if wOver.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized status = %d, want 413", wOver.Code)
	}
	overRecs := pSmall.DefaultSink().List(0)
	if len(overRecs) != 1 || overRecs[0].FailureStage != "gateway_offload" {
		t.Fatalf("oversized failure stage = %+v", overRecs)
	}

	reqEnc := httptest.NewRequest(http.MethodPost, "http://subscription.example/v1/responses", strings.NewReader(`{"input":"hi"}`))
	reqEnc.Header.Set("Content-Encoding", "br")
	wEnc := httptest.NewRecorder()
	p.handleProxy(wEnc, reqEnc)
	if wEnc.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("unsupported encoding status = %d, want 415", wEnc.Code)
	}
}

func TestGatewayOffloadUnmatchedRunsSiblingActions(t *testing.T) {
	const script = `version: 1
id: offload
on:
  request:
    method: POST
    path: /v1/messages
request:
  pipeline:
    - uses: crabbro.tag
      with:
        tags: [matched-rule]
    - uses: crabbro.rewrite-request-json
      with:
        edits:
          - select: "$"
            set: {max_tokens: 17}
    - uses: crabbro.gateway-offload
      with:
        protocol: anthropic-messages
        model: coding-route
        clientModels: [worker]
`
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Model     string `json:"model"`
			MaxTokens int    `json:"max_tokens"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		if body.Model != "native" || body.MaxTokens != 99 {
			t.Errorf("unmatched request was rewritten: %+v", body)
		}
		_, _ = io.WriteString(w, "upstream")
	}))
	defer upstream.Close()

	p := offloadProxyWithRule(t, offloadFunc(func(*http.Request) (*http.Response, error) {
		t.Error("unmatched model should not reach gateway")
		return nil, nil
	}), script)
	req := httptest.NewRequest(http.MethodPost, upstream.URL+"/v1/messages", strings.NewReader(`{"model":"native","max_tokens":99}`))
	w := httptest.NewRecorder()
	p.handleProxy(w, req)
	if w.Code != http.StatusOK || w.Body.String() != "upstream" {
		t.Fatalf("got %d %q", w.Code, w.Body.String())
	}
	recs := p.DefaultSink().List(0)
	if len(recs) != 1 || len(recs[0].Tags) != 1 || recs[0].Tags[0] != "matched-rule" {
		t.Fatalf("sibling tag action was skipped: %+v", recs)
	}
}
