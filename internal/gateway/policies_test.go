package gateway

import (
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/secret"
)

func TestGatewayPoliciesAbsentAndMainPathIntegration(t *testing.T) {
	dir := t.TempDir()
	sec := secret.New(filepath.Join(dir, "secrets"))
	if err := sec.Set("key1", "sk-test-key"); err != nil {
		t.Fatal(err)
	}
	var upstreamCalls atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"chatcmpl-1","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":100,"completion_tokens":50}}`)
	}))
	defer up.Close()

	gw, err := New(Options{ListenAddr: "127.0.0.1:0", RootDir: filepath.Join(dir, "gateway")}, sec, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer gw.Stop()
	planYAML := fmt.Sprintf(`version: 1
id: primary
credential: key1
endpoints:
  openai-chat:
    baseUrl: %s
models:
  m1:
    tier: fast
`, up.URL)
	routeYAML := `version: 1
id: main
priority: 10
family: generative
match:
  protocols: [openai-chat]
  models: [main]
targets:
  - plan: primary
    model: m1
`
	for _, c := range []struct{ kind, id, body string }{
		{config.KindPlan, "primary", planYAML},
		{config.KindRoute, "main", routeYAML},
	} {
		if err := gw.Config.Draft(c.kind, c.id, []byte(c.body)); err != nil {
			t.Fatal(err)
		}
		if err := gw.Config.Commit(c.kind, c.id); err != nil {
			t.Fatal(err)
		}
	}
	if err := gw.Start(); err != nil {
		t.Fatal(err)
	}
	base := "http://" + gw.Addr()
	post := func(tenant string) *http.Response {
		req, err := http.NewRequest(http.MethodPost, base+"/v1/chat/completions",
			strings.NewReader(`{"model":"main","messages":[{"role":"user","content":"hi"}]}`))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		if tenant != "" {
			req.Header.Set("X-Tenant", tenant)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		return resp
	}

	// Without policies.yaml gateway requests and usage status behave as before.
	resp := post("t1")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("request without policies failed: %d", resp.StatusCode)
	}
	if buckets := gw.PolicyUsage().Buckets; len(buckets) != 0 {
		t.Fatalf("expected empty policy usage without policies.yaml, got %+v", buckets)
	}

	policiesV1 := `version: 1
policies:
  - id: model-cost
    match:
      - field: model
        op: exact
        value: main
    group_by: [model]
    limit:
      metric: cost_usd
      amount: 0.003
      window: 1h
      window_mode: sliding
      action: reject
    pricing:
      input_per_million: 10
      output_per_million: 20
  - id: model-token-warn
    match:
      - field: model
        op: exact
        value: main
      - field: header.x-tenant
        op: string
        value: t1
    group_by: [header.x-tenant]
    limit:
      metric: tokens
      amount: 100
      window: 1m
      action: warn
      warn_header: X-Test-Warn
`
	if err := gw.Config.Draft(config.KindPolicy, config.PoliciesID, []byte(policiesV1)); err != nil {
		t.Fatal(err)
	}
	if err := gw.Config.Commit(config.KindPolicy, config.PoliciesID); err != nil {
		t.Fatal(err)
	}

	// Request 1: pre-check passes; post-settle records real tokens and cost_usd.
	resp = post("t1")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("first policy request status = %d", resp.StatusCode)
	}
	if got := resp.Header.Get("X-Test-Warn"); got != "" {
		t.Fatalf("first request should not warn, got %q", got)
	}
	// Request 2: token usage is already over the warn threshold; header + allow.
	resp = post("t1")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("second policy request status = %d", resp.StatusCode)
	}
	if warn := resp.Header.Get("X-Test-Warn"); !strings.Contains(warn, "model-token-warn") || !strings.Contains(warn, "tokens") {
		t.Fatalf("missing policy warning header: %q", warn)
	}
	// Request 3: cost settled from the previous two requests now exceeds limit.
	resp = post("t1")
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("third policy request status = %d, want 429", resp.StatusCode)
	}
	if resp.Header.Get("X-Crabbro-Policy") != "model-cost" {
		t.Fatalf("reject policy header = %q", resp.Header.Get("X-Crabbro-Policy"))
	}
	if resp.Header.Get("Retry-After") == "" {
		t.Fatal("reject response missing Retry-After")
	}
	if calls := upstreamCalls.Load(); calls != 3 {
		t.Fatalf("rejected request reached upstream: calls=%d want 3", calls)
	}

	usage := gw.PolicyUsage()
	if len(usage.Buckets) != 2 {
		t.Fatalf("expected 2 abstract policy buckets, got %+v", usage.Buckets)
	}
	seen := map[string]float64{}
	for _, b := range usage.Buckets {
		seen[b.PolicyID] = b.Used
		switch b.PolicyID {
		case "model-cost":
			if b.BucketKey != `model="main"` || b.Metric != "cost_usd" || b.Status != "limited" || b.Action != "reject" {
				t.Fatalf("unexpected cost bucket: %+v", b)
			}
		case "model-token-warn":
			if b.BucketKey != `header.x-tenant="t1"` || b.Metric != "tokens" || b.Status != "warning" {
				t.Fatalf("unexpected token bucket: %+v", b)
			}
		default:
			t.Fatalf("unexpected bucket: %+v", b)
		}
	}
	if math.Abs(seen["model-cost"]-0.004) > 1e-9 {
		t.Fatalf("settled cost = %v, want 0.004", seen["model-cost"])
	}
	if math.Abs(seen["model-token-warn"]-300) > 1e-9 {
		t.Fatalf("settled tokens = %v, want 300", seen["model-token-warn"])
	}

	// Hot reload changing only limits preserves existing bucket counts.
	policiesV2 := strings.Replace(policiesV1, "amount: 0.003", "amount: 0.01", 1)
	if err := gw.Config.Draft(config.KindPolicy, config.PoliciesID, []byte(policiesV2)); err != nil {
		t.Fatal(err)
	}
	if err := gw.Config.Commit(config.KindPolicy, config.PoliciesID); err != nil {
		t.Fatal(err)
	}
	reloaded := gw.PolicyUsage()
	for _, b := range reloaded.Buckets {
		switch b.PolicyID {
		case "model-cost":
			if math.Abs(b.Used-0.004) > 1e-9 || b.Limit != 0.01 {
				t.Fatalf("hot reload lost or corrupted cost bucket: %+v", b)
			}
		case "model-token-warn":
			if math.Abs(b.Used-300) > 1e-9 {
				t.Fatalf("hot reload lost token bucket: %+v", b)
			}
		}
	}
	resp = post("t1")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("request after raising cost limit status = %d", resp.StatusCode)
	}

	// Gateway Reload also atomically updates policies while preserving counts.
	policiesV3 := strings.Replace(policiesV2, "amount: 0.01", "amount: 0.02", 1)
	if err := os.WriteFile(filepath.Join(gw.Config.RootDir, config.PoliciesFile), []byte(policiesV3), 0o600); err != nil {
		t.Fatal(err)
	}
	if diags, complete := gw.Reload(); !complete || len(diags) != 0 {
		t.Fatalf("gateway reload failed: complete=%v diags=%+v", complete, diags)
	}
	for _, b := range gw.PolicyUsage().Buckets {
		if b.PolicyID == "model-cost" && (math.Abs(b.Used-0.006) > 1e-9 || b.Limit != 0.02) {
			t.Fatalf("gateway reload did not preserve counts or apply new limit: %+v", b)
		}
	}
}

func TestGatewayPoliciesConcurrentRequests(t *testing.T) {
	dir := t.TempDir()
	sec := secret.New(filepath.Join(dir, "secrets"))
	if err := sec.Set("key1", "sk-test-key"); err != nil {
		t.Fatal(err)
	}
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"c","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":5}}`)
	}))
	defer up.Close()
	gw, err := New(Options{ListenAddr: "127.0.0.1:0", RootDir: filepath.Join(dir, "gateway")}, sec, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer gw.Stop()
	planYAML := fmt.Sprintf(`version: 1
id: primary
credential: key1
endpoints:
  openai-chat: {baseUrl: %s}
models:
  m1: {tier: fast}
`, up.URL)
	routeYAML := `version: 1
id: main
priority: 10
family: generative
match:
  protocols: [openai-chat]
  models: [main]
targets:
  - {plan: primary, model: m1}
`
	policies := `version: 1
policies:
  - id: concurrent-request-limit
    group_by: []
    limit:
      metric: requests
      amount: 100
      window: 1m
      action: reject
  - id: concurrent-token-warn
    group_by: [header.x-tenant]
    limit:
      metric: tokens
      amount: 10
      window: 1m
      action: warn
`
	for _, c := range []struct{ kind, id, body string }{
		{config.KindPlan, "primary", planYAML},
		{config.KindRoute, "main", routeYAML},
		{config.KindPolicy, config.PoliciesID, policies},
	} {
		if err := gw.Config.Draft(c.kind, c.id, []byte(c.body)); err != nil {
			t.Fatal(err)
		}
		if err := gw.Config.Commit(c.kind, c.id); err != nil {
			t.Fatal(err)
		}
	}
	if err := gw.Start(); err != nil {
		t.Fatal(err)
	}
	base := "http://" + gw.Addr()
	const workers = 8
	const perWorker = 4
	var wg sync.WaitGroup
	var failures atomic.Int32
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < perWorker; i++ {
				req, err := http.NewRequest(http.MethodPost, base+"/v1/chat/completions",
					strings.NewReader(`{"model":"main","messages":[{"role":"user","content":"hi"}]}`))
				if err != nil {
					failures.Add(1)
					return
				}
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("X-Tenant", "t1")
				resp, err := http.DefaultClient.Do(req)
				if err != nil {
					failures.Add(1)
					return
				}
				_, _ = io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
				if resp.StatusCode != http.StatusOK {
					failures.Add(1)
				}
			}
		}()
	}
	// Query status concurrently with traffic.
	stop := make(chan struct{})
	queryDone := make(chan struct{})
	go func() {
		defer close(queryDone)
		ticker := time.NewTicker(time.Millisecond)
		defer ticker.Stop()
		for {
			_ = gw.PolicyUsage()
			select {
			case <-stop:
				return
			case <-ticker.C:
			}
		}
	}()
	wg.Wait()
	close(stop)
	<-queryDone
	if failures.Load() != 0 {
		t.Fatalf("concurrent requests failed: %d", failures.Load())
	}
	var requests, tokens float64
	for _, b := range gw.PolicyUsage().Buckets {
		switch b.PolicyID {
		case "concurrent-request-limit":
			requests = b.Used
		case "concurrent-token-warn":
			tokens = b.Used
		}
	}
	if requests != workers*perWorker {
		t.Fatalf("concurrent request count = %v, want %d", requests, workers*perWorker)
	}
	if tokens != float64(workers*perWorker*15) {
		t.Fatalf("concurrent token count = %v, want %d", tokens, workers*perWorker*15)
	}
}
