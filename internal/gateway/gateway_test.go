package gateway

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/lidessen/crabbro/internal/capture"
	"github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/ring"
	"github.com/lidessen/crabbro/internal/secret"
	"github.com/lidessen/crabbro/internal/session"
	"github.com/lidessen/crabbro/internal/shared"
)

func TestFastPathPassthrough429AndFake200SSEPeekFailover(t *testing.T) {
	dir := t.TempDir()
	sec := secret.New(filepath.Join(dir, "secrets"))
	if err := sec.Set("key1", "sk-secret-plan-one"); err != nil {
		t.Fatal(err)
	}
	if err := sec.Set("key2", "sk-secret-plan-two"); err != nil {
		t.Fatal(err)
	}

	var p1Calls atomic.Int32
	var p1Mode atomic.Int32 // 0 = 429 JSON, 1 = fake 200 SSE rate_limit_error
	up1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p1Calls.Add(1)
		if r.Header.Get("x-api-key") != "sk-secret-plan-one" {
			t.Errorf("up1 got wrong key %q", r.Header.Get("x-api-key"))
		}
		if p1Mode.Load() == 0 {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
			io.WriteString(w, `{"error":{"type":"rate_limit_error","message":"429 limit"}}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		io.WriteString(w, ": keepalive\n\nevent: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"rate_limit_error\",\"message\":\"fake 200 quota\"}}\n\n")
	}))
	defer up1.Close()

	var p2GotBody string
	up2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		p2GotBody = string(b)
		if r.Header.Get("x-api-key") != "sk-secret-plan-two" {
			t.Errorf("up2 got wrong key %q", r.Header.Get("x-api-key"))
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		io.WriteString(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":50,\"cache_read_input_tokens\":200}}}\n\n")
		io.WriteString(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":\"hello\"}}\n\n")
		io.WriteString(w, "event: message_delta\ndata: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":12}}\n\n")
		io.WriteString(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
	}))
	defer up2.Close()

	rb := ring.NewRequestBuffer(32)
	bc := capture.NewBodyCache(1<<20, 64*1024)
	hub := capture.NewEventHub()
	sink := capture.NewDefaultSink(rb, bc, hub, session.New(32), nil)

	gw, err := New(Options{
		ListenAddr: "127.0.0.1:0",
		RootDir:    filepath.Join(dir, "gateway"),
	}, sec, sink)
	if err != nil {
		t.Fatal(err)
	}
	defer gw.Stop()

	plan1YAML := fmt.Sprintf(`version: 1
id: plan-one
credential: key1
endpoints:
  anthropic:
    baseUrl: %s
models:
  m-one:
    tier: strong
    contextWindow: 200000
`, up1.URL)
	plan2YAML := fmt.Sprintf(`version: 1
id: plan-two
credential: key2
endpoints:
  anthropic:
    baseUrl: %s
models:
  m-two:
    tier: strong
    contextWindow: 200000
`, up2.URL)
	routeYAML := `version: 1
id: coding-main
priority: 10
family: generative
match:
  protocols: [anthropic]
  models: ["coding-main"]
policy:
  preset: strict-failover
  maxAttempts: 3
targets:
  - plan: plan-one
    model: m-one
    priority: 10
  - plan: plan-two
    model: m-two
    priority: 20
`
	if err := gw.Config.Draft(config.KindPlan, "plan-one", []byte(plan1YAML)); err != nil {
		t.Fatal(err)
	}
	if err := gw.Config.Commit(config.KindPlan, "plan-one"); err != nil {
		t.Fatal(err)
	}
	if err := gw.Config.Draft(config.KindPlan, "plan-two", []byte(plan2YAML)); err != nil {
		t.Fatal(err)
	}
	if err := gw.Config.Commit(config.KindPlan, "plan-two"); err != nil {
		t.Fatal(err)
	}
	if err := gw.Config.Draft(config.KindRoute, "coding-main", []byte(routeYAML)); err != nil {
		t.Fatal(err)
	}
	if err := gw.Config.Commit(config.KindRoute, "coding-main"); err != nil {
		t.Fatal(err)
	}

	if err := gw.Start(); err != nil {
		t.Fatal(err)
	}

	// Case 1: 429 on plan-one silently fails over to plan-two and preserves unknown vendor fields!
	reqBody := `{"model":"coding-main","stream":true,"thinking":{"type":"enabled","budget_tokens":2048},"messages":[{"role":"user","content":"hi"}]}`
	resp, err := http.Post("http://"+gw.Addr()+"/v1/messages", "application/json", strings.NewReader(reqBody))
	if err != nil {
		t.Fatal(err)
	}
	sseBytes, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || resp.Header.Get("X-Crabbro-Plan") != "plan-two" {
		t.Fatalf("status=%d plan=%q body=%s", resp.StatusCode, resp.Header.Get("X-Crabbro-Plan"), sseBytes)
	}
	if !strings.Contains(p2GotBody, `"budget_tokens":2048`) || !strings.Contains(p2GotBody, `"model":"m-two"`) {
		t.Fatalf("patched body dropped vendor field or model: %s", p2GotBody)
	}
	if !strings.Contains(string(sseBytes), `"hello"`) {
		t.Fatalf("missing streamed text: %s", sseBytes)
	}

	// Reset cooldown, switch up1 to fake-200 SSE error, verify First-SSE-Event Peek catches it and fails over!
	if err := gw.ResetCooldown("plan-one"); err != nil {
		t.Fatal(err)
	}
	p1Mode.Store(1)
	resp2, err := http.Post("http://"+gw.Addr()+"/v1/messages", "application/json", strings.NewReader(reqBody))
	if err != nil {
		t.Fatal(err)
	}
	defer resp2.Body.Close()
	sc := bufio.NewScanner(resp2.Body)
	var lines []string
	for sc.Scan() {
		lines = append(lines, sc.Text())
	}
	if resp2.StatusCode != 200 || resp2.Header.Get("X-Crabbro-Plan") != "plan-two" {
		t.Fatalf("fake-200 peek did not fail over: status=%d plan=%q", resp2.StatusCode, resp2.Header.Get("X-Crabbro-Plan"))
	}
	if !strings.Contains(strings.Join(lines, "\n"), `"hello"`) {
		t.Fatalf("missing streamed payload after fake-200 failover: %v", lines)
	}

	// Verify GET /v1/models and usage.db accounting and zero secret leaks in ring buffer.
	mResp, err := http.Get("http://" + gw.Addr() + "/v1/models")
	if err != nil {
		t.Fatal(err)
	}
	mBody, _ := io.ReadAll(mResp.Body)
	mResp.Body.Close()
	if !strings.Contains(string(mBody), `"coding-main"`) {
		t.Fatalf("/v1/models = %s", mBody)
	}

	usage, err := gw.Usage("1h", "")
	if err != nil {
		t.Fatal(err)
	}
	if usage.Totals.CacheReadTokens != 400 || usage.Totals.OutputTokens != 24 {
		t.Fatalf("usage.db mismatch: %+v", usage.Totals)
	}

	if p1Calls.Load() != 2 {
		t.Fatalf("expected plan-one to be attempted on both requests (429 and fake-200 peek), got %d calls", p1Calls.Load())
	}
	captured := rb.List(0)
	if len(captured) < 2 {
		t.Fatalf("expected captured exchanges, got %d", len(captured))
	}
	rawCap, _ := json.Marshal(captured)
	if bytes.Contains(rawCap, []byte("sk-secret-plan")) {
		t.Fatalf("secret leaked into captured exchange records: %s", rawCap)
	}
	if captured[len(captured)-1].Kind != "gateway" || captured[len(captured)-1].Gateway == nil || len(captured[len(captured)-1].Gateway.Attempts) != 2 {
		t.Fatalf("unexpected gateway trace: %+v", captured[len(captured)-1])
	}
}

func TestNonLoopbackRequiresToken(t *testing.T) {
	dir := t.TempDir()
	gw, err := New(Options{ListenAddr: "0.0.0.0:0", RootDir: dir}, secret.New(filepath.Join(dir, "secrets")), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer gw.Stop()
	if err := gw.Start(); err == nil {
		t.Fatal("expected non-loopback listener without token to be rejected")
	}
}

func TestIsLoopbackListenStrict(t *testing.T) {
	for _, tc := range []struct {
		addr string
		want bool
	}{
		{"127.0.0.1:23881", true},
		{"[::1]:23881", true},
		{"localhost:23881", true},
		{"0.0.0.0:23881", false},
		{"[::]:23881", false},
		{":23881", false},
		{"192.168.1.5:23881", false},
		{"10.0.0.1:23881", false},
		{"", false},
	} {
		if got := isLoopbackListen(tc.addr); got != tc.want {
			t.Fatalf("isLoopbackListen(%q) = %t, want %t", tc.addr, got, tc.want)
		}
	}
}

func TestNonLoopbackWithTokenAndRequestAttrs(t *testing.T) {
	dir := t.TempDir()
	sec := secret.New(filepath.Join(dir, "secrets"))
	gw, err := New(Options{
		ListenAddr:     "0.0.0.0:0",
		Token:          "gateway-secret-token",
		TrustedProxies: []string{"127.0.0.1/32", "10.0.0.0/8"},
		RootDir:        dir,
	}, sec, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer gw.Stop()
	if err := gw.Start(); err != nil {
		t.Fatal(err)
	}
	addr := gw.Addr()
	host, port, err := net.SplitHostPort(addr)
	if err != nil || (host != "0.0.0.0" && host != "::") {
		t.Fatalf("unexpected bound addr %q", addr)
	}
	if !gw.trustedProxies.Contains(netip.MustParseAddr("10.1.2.3")) || gw.trustedProxies.Contains(netip.MustParseAddr("11.0.0.1")) {
		t.Fatal("gateway trusted proxies not compiled from Options")
	}
	url := "http://127.0.0.1:" + port

	// Direct loopback client is allowed without a gateway token.
	localResp, err := http.Get(url + "/v1/models")
	if err != nil {
		t.Fatal(err)
	}
	localResp.Body.Close()
	if localResp.StatusCode != http.StatusOK {
		t.Fatalf("direct loopback request status = %d, want 200", localResp.StatusCode)
	}

	// Non-loopback client (via trusted proxy X-Forwarded-For) requires the token.
	extUnauth, err := http.NewRequest(http.MethodGet, url+"/v1/models", nil)
	if err != nil {
		t.Fatal(err)
	}
	extUnauth.Header.Set("X-Forwarded-For", "192.168.1.50")
	unauth, err := http.DefaultClient.Do(extUnauth)
	if err != nil {
		t.Fatal(err)
	}
	unauth.Body.Close()
	if unauth.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated external request status = %d, want 401", unauth.StatusCode)
	}

	// Non-loopback client with valid token succeeds.
	req, err := http.NewRequest(http.MethodGet, url+"/v1/models", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Forwarded-For", "192.168.1.50")
	req.Header.Set("Authorization", "Bearer gateway-secret-token")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("authenticated external request status = %d, want 200", resp.StatusCode)
	}

	// Direct non-loopback peer spoofing X-Forwarded-For: 127.0.0.1 must still be rejected.
	spoofReq := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	spoofReq.RemoteAddr = "192.168.1.50:54321"
	spoofReq.Header.Set("X-Forwarded-For", "127.0.0.1")
	spoofRec := httptest.NewRecorder()
	gw.ServeHTTP(spoofRec, spoofReq)
	if spoofRec.Code != http.StatusUnauthorized {
		t.Fatalf("spoofed LAN request status = %d, want 401", spoofRec.Code)
	}
}

func TestInvalidTrustedProxiesRejected(t *testing.T) {
	dir := t.TempDir()
	if _, err := New(Options{ListenAddr: "127.0.0.1:0", TrustedProxies: []string{"not-an-ip"}, RootDir: dir}, secret.New(filepath.Join(dir, "secrets")), nil); err == nil {
		t.Fatal("expected invalid trusted proxy to be rejected")
	}
}

func TestDirectAddressHTTPAndModels(t *testing.T) {
	dir := t.TempDir()
	sec := secret.New(filepath.Join(dir, "secrets"))
	if err := sec.Set("key", "test-value"); err != nil {
		t.Fatal(err)
	}
	var gotBody string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		b, _ := io.ReadAll(req.Body)
		gotBody = string(b)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"msg","type":"message","role":"assistant","content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":5,"output_tokens":2}}`)
	}))
	defer up.Close()
	rb := ring.NewRequestBuffer(32)
	sink := capture.NewDefaultSink(rb, capture.NewBodyCache(1<<20, 64*1024), capture.NewEventHub(), session.New(32), nil)
	gw, err := New(Options{ListenAddr: "127.0.0.1:0", RootDir: filepath.Join(dir, "gateway")}, sec, sink)
	if err != nil {
		t.Fatal(err)
	}
	defer gw.Stop()
	plan := fmt.Sprintf(`version: 1
id: plan-one
credential: key
endpoints:
  anthropic: {baseUrl: %q}
models:
  m-one: {}
`, up.URL)
	restricted := fmt.Sprintf(`version: 1
id: restricted
credential: key
direct: {profiles: [work]}
endpoints:
  anthropic: {baseUrl: %q}
models:
  m-two: {}
`, up.URL)
	disabled := fmt.Sprintf(`version: 1
id: disabled
credential: key
direct: {enabled: false}
endpoints:
  anthropic: {baseUrl: %q}
models:
  m-three: {}
`, up.URL)
	for id, body := range map[string]string{"plan-one": plan, "restricted": restricted, "disabled": disabled} {
		if err := gw.Config.Draft(config.KindPlan, id, []byte(body)); err != nil {
			t.Fatal(err)
		}
		if err := gw.Config.Commit(config.KindPlan, id); err != nil {
			t.Fatal(err)
		}
	}
	route := `version: 1
id: fallback
match: {models: ["*"]}
targets:
  - {plan: plan-one, model: m-one}
`
	if err := gw.Config.Draft(config.KindRoute, "fallback", []byte(route)); err != nil {
		t.Fatal(err)
	}
	if err := gw.Config.Commit(config.KindRoute, "fallback"); err != nil {
		t.Fatal(err)
	}
	if err := gw.Start(); err != nil {
		t.Fatal(err)
	}
	post := func(model string) (*http.Response, string) {
		t.Helper()
		resp, err := http.Post("http://"+gw.Addr()+"/v1/messages", "application/json", strings.NewReader(fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":"hi"}]}`, model)))
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return resp, string(b)
	}
	resp, body := post("plan-one/m-one[1m]")
	if resp.StatusCode != 200 || resp.Header.Get("X-Crabbro-Route") != "direct:plan-one" || resp.Header.Get("X-Crabbro-Plan") != "plan-one" || !strings.Contains(gotBody, `"model":"m-one"`) {
		t.Fatalf("status=%d headers=%v body=%s upstream=%s", resp.StatusCode, resp.Header, body, gotBody)
	}
	captured := rb.List(0)
	if len(captured) == 0 {
		t.Fatal("missing trace")
	}
	trace := captured[len(captured)-1].Gateway
	if trace == nil || trace.RequestedModel != "plan-one/m-one[1m]" || trace.ChosenModel != "m-one" || trace.RouteDecision == nil || trace.RouteDecision.Resolution != "direct" {
		t.Fatalf("trace=%+v", trace)
	}
	usage, err := gw.Usage("1h", "plan-one")
	if err != nil || usage.Totals.InputTokens != 5 {
		t.Fatalf("usage=%+v err=%v", usage, err)
	}
	resp, body = post("plan-one/missing")
	if resp.StatusCode != http.StatusBadGateway || !strings.Contains(body, "not declared") {
		t.Fatalf("status=%d body=%s", resp.StatusCode, body)
	}
	for _, tc := range []struct {
		path          string
		hasRestricted bool
	}{{"/v1/models", false}, {"/p/work/v1/models", true}} {
		resp, err := http.Get("http://" + gw.Addr() + tc.path)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		s := string(b)
		if !strings.Contains(s, `"plan-one/m-one"`) || strings.Contains(s, `"disabled/m-three"`) || strings.Contains(s, `"restricted/m-two"`) != tc.hasRestricted || !strings.Contains(s, `"crabbro_kind":"direct"`) || !strings.Contains(s, `"created":0`) {
			t.Fatalf("%s: %s", tc.path, s)
		}
	}
}

func TestModelsFilteringSecretsAndCreatedField(t *testing.T) {
	dir := t.TempDir()
	sec := secret.New(filepath.Join(dir, "secrets"))
	if err := sec.Set("present_key", "secret-val"); err != nil {
		t.Fatal(err)
	}
	gw, err := New(Options{ListenAddr: "127.0.0.1:0", RootDir: filepath.Join(dir, "gateway")}, sec, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer gw.Stop()

	plans := map[string]string{
		"gen-ready": `version: 1
id: gen-ready
credential: present_key
endpoints:
  openai-responses: {baseUrl: "https://example.test/v1"}
models:
  gen-model: {}
`,
		"gen-missing-secret": `version: 1
id: gen-missing-secret
credential: missing_key
endpoints:
  openai-responses: {baseUrl: "https://example.test/v1"}
models:
  ghost-model: {}
`,
		"dec-ready": `version: 1
id: dec-ready
credential: present_key
endpoints:
  openai-decisions: {baseUrl: "https://example.test/v1"}
models:
  dec-model: {}
`,
	}
	for id, body := range plans {
		if err := gw.Config.Draft(config.KindPlan, id, []byte(body)); err != nil {
			t.Fatal(err)
		}
		if err := gw.Config.Commit(config.KindPlan, id); err != nil {
			t.Fatal(err)
		}
	}
	decRoute := `version: 1
id: decision-route
family: decision
match:
  protocols: [openai-decisions]
  models: [dec-alias]
targets:
  - {plan: dec-ready, model: dec-model, endpointProtocol: openai-decisions}
`
	if err := gw.Config.Draft(config.KindRoute, "decision-route", []byte(decRoute)); err != nil {
		t.Fatal(err)
	}
	if err := gw.Config.Commit(config.KindRoute, "decision-route"); err != nil {
		t.Fatal(err)
	}

	get := func(path string) (int, string) {
		t.Helper()
		rec := httptest.NewRecorder()
		gw.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		return rec.Code, rec.Body.String()
	}

	// Default /v1/models returns generative only, includes created, excludes missing-secret plans and decision models.
	code, body := get("/v1/models")
	if code != http.StatusOK || !strings.Contains(body, `"gen-ready/gen-model"`) || !strings.Contains(body, `"created":0`) ||
		strings.Contains(body, `"gen-missing-secret/ghost-model"`) || strings.Contains(body, `"dec-ready/dec-model"`) || strings.Contains(body, `"decision-route"`) {
		t.Fatalf("default /v1/models (%d): %s", code, body)
	}

	// ?family=decision returns only decision entries.
	code, body = get("/v1/models?family=decision")
	if code != http.StatusOK || !strings.Contains(body, `"dec-ready/dec-model"`) || !strings.Contains(body, `"decision-route"`) || strings.Contains(body, `"gen-ready/gen-model"`) {
		t.Fatalf("decision /v1/models (%d): %s", code, body)
	}

	// ?family=all returns both families (still excluding missing-secret plans).
	code, body = get("/v1/models?family=all")
	if code != http.StatusOK || !strings.Contains(body, `"gen-ready/gen-model"`) || !strings.Contains(body, `"dec-ready/dec-model"`) || strings.Contains(body, `"gen-missing-secret/ghost-model"`) {
		t.Fatalf("all /v1/models (%d): %s", code, body)
	}

	// Invalid family rejected with 400.
	code, _ = get("/v1/models?family=bogus")
	if code != http.StatusBadRequest {
		t.Fatalf("invalid family status = %d, want 400", code)
	}
}

func TestGatewayPolicyPersistsAcrossRestartAndAutoPrices(t *testing.T) {
	dir := t.TempDir()
	sec := secret.New(filepath.Join(dir, "secrets"))
	if err := sec.Set("k", "test-key"); err != nil {
		t.Fatal(err)
	}
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":500000,"output_tokens":100000}}`)
	}))
	defer up.Close()

	gwDir := filepath.Join(dir, "gateway")
	newGW := func() *Gateway {
		t.Helper()
		gw, err := New(Options{ListenAddr: "127.0.0.1:0", RootDir: gwDir}, sec, nil)
		if err != nil {
			t.Fatal(err)
		}
		return gw
	}

	gw1 := newGW()
	planYAML := fmt.Sprintf(`version: 1
id: priced-plan
credential: k
endpoints:
  anthropic: {baseUrl: %q}
models:
  priced-model:
    pricing:
      inputPerMillion: 2.0
      outputPerMillion: 10.0
`, up.URL)
	if err := gw1.Config.Draft(config.KindPlan, "priced-plan", []byte(planYAML)); err != nil {
		t.Fatal(err)
	}
	if err := gw1.Config.Commit(config.KindPlan, "priced-plan"); err != nil {
		t.Fatal(err)
	}
	// Policy uses cost_usd WITHOUT explicit pricing: 500k input @ $2/M ($1) + 100k output @ $10/M ($1) = $2.00 per call.
	policyYAML := `version: 1
policies:
  - id: lan-cost-cap
    match: [{field: is_lan, op: bool, value: true}]
    group_by: [client_ip]
    limit:
      metric: cost_usd
      amount: 1.5
      window: 1d
      action: reject
`
	if err := gw1.Config.Draft(config.KindPolicy, config.PoliciesID, []byte(policyYAML)); err != nil {
		t.Fatal(err)
	}
	if err := gw1.Config.Commit(config.KindPolicy, config.PoliciesID); err != nil {
		t.Fatal(err)
	}

	callFromLAN := func(gw *Gateway) int {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"priced-plan/priced-model","max_tokens":32,"messages":[{"role":"user","content":"hi"}]}`))
		req.RemoteAddr = "192.168.50.88:50000"
		rec := httptest.NewRecorder()
		gw.ServeHTTP(rec, req)
		return rec.Code
	}

	// First request succeeds and settles $2.00 into SQLite usage.db via automatic model pricing.
	if code := callFromLAN(gw1); code != http.StatusOK {
		t.Fatalf("first LAN request status = %d, want 200", code)
	}
	if err := gw1.Stop(); err != nil {
		t.Fatal(err)
	}

	// Restart a fresh Gateway on the same RootDir: persisted $2.00 >= $1.50 must still reject the same LAN IP.
	gw2 := newGW()
	defer gw2.Stop()
	usage := gw2.PolicyUsage()
	if len(usage.Buckets) != 1 || usage.Buckets[0].PolicyID != "lan-cost-cap" || usage.Buckets[0].Used < 1.99 {
		t.Fatalf("persisted policy usage after restart = %+v", usage.Buckets)
	}
	if code := callFromLAN(gw2); code != http.StatusTooManyRequests {
		t.Fatalf("post-restart LAN request status = %d, want 429", code)
	}
}

func TestGatewayClientAttributionUsageAndPricing(t *testing.T) {
	dir := t.TempDir()
	sec := secret.New(filepath.Join(dir, "secrets"))
	if err := sec.Set("k", "sk-test"); err != nil {
		t.Fatal(err)
	}

	var sawClientHeader string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if v := r.Header.Get("X-Crabbro-Client"); v != "" {
			sawClientHeader = v
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":500000,"output_tokens":100000}}`)
	}))
	defer up.Close()

	gwDir := filepath.Join(dir, "gateway")
	if err := os.MkdirAll(gwDir, 0o700); err != nil {
		t.Fatal(err)
	}
	clientsYAML := `version: 1
clients:
  - id: workcells
    name: Workcells
    category: agent
    match:
      any:
        - header: { name: x-workcells-cell, present: true }
`
	if err := os.WriteFile(filepath.Join(gwDir, "clients.yaml"), []byte(clientsYAML), 0o600); err != nil {
		t.Fatal(err)
	}

	gw, err := New(Options{ListenAddr: "127.0.0.1:0", RootDir: gwDir}, sec, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer gw.Stop()

	planYAML := fmt.Sprintf(`version: 1
id: priced-plan
credential: k
endpoints:
  anthropic: {baseUrl: %q}
models:
  gpt-6.2-sol:
    pricing:
      inputPerMillion: 2.0
      outputPerMillion: 10.0
      cacheReadPerMillion: 0.1
`, up.URL)
	if err := gw.Config.Draft(config.KindPlan, "priced-plan", []byte(planYAML)); err != nil {
		t.Fatal(err)
	}
	if err := gw.Config.Commit(config.KindPlan, "priced-plan"); err != nil {
		t.Fatal(err)
	}

	// 1. Built-in client detection (Claude Code).
	req1 := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"priced-plan/gpt-6.2-sol","max_tokens":32,"messages":[{"role":"user","content":"hi"}]}`))
	req1.Header.Set("User-Agent", "claude-cli/2.1.358 (external, sdk-cli)")
	rec1 := httptest.NewRecorder()
	gw.ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusOK {
		t.Fatalf("claude request status = %d", rec1.Code)
	}

	// 2. Explicit X-Crabbro-Client header (must be stripped upstream and attributed).
	req2 := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"priced-plan/gpt-6.2-sol","max_tokens":32,"messages":[{"role":"user","content":"hi"}]}`))
	req2.Header.Set("X-Crabbro-Client", "workcells/1.2.0")
	req2.Header.Set("User-Agent", "curl/8.7.1")
	rec2 := httptest.NewRecorder()
	gw.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("workcells request status = %d", rec2.Code)
	}
	if sawClientHeader != "" {
		t.Fatalf("X-Crabbro-Client leaked upstream: %q", sawClientHeader)
	}

	usage, err := gw.Usage("24h", "")
	if err != nil {
		t.Fatalf("Usage err = %v", err)
	}
	if len(usage.Buckets) != 1 || usage.Buckets[0].EstCostUSD == nil || *usage.Buckets[0].EstCostUSD < 3.99 {
		t.Fatalf("expected configured EstCostUSD ~= $4.00 across 2 calls, got %+v", usage.Buckets)
	}
	if len(usage.ClientBuckets) != 2 {
		t.Fatalf("expected 2 client buckets, got %+v", usage.ClientBuckets)
	}
	byClient := map[string]shared.GatewayUsageBucket{}
	for _, cb := range usage.ClientBuckets {
		byClient[cb.Client] = cb
	}
	if got := byClient["claude-code"]; got.ClientName != "Claude Code" || got.Requests != 1 || got.EstCostUSD == nil || *got.EstCostUSD < 1.99 {
		t.Fatalf("unexpected claude-code bucket: %+v", got)
	}
	if got := byClient["workcells"]; got.ClientName != "Workcells" || got.Requests != 1 || got.EstCostUSD == nil || *got.EstCostUSD < 1.99 {
		t.Fatalf("unexpected workcells bucket: %+v", got)
	}

	filtered, err := gw.UsageFiltered("24h", "", "claude-code")
	if err != nil {
		t.Fatalf("UsageFiltered err = %v", err)
	}
	if filtered.Totals.Requests != 1 || len(filtered.ClientBuckets) != 1 || filtered.ClientBuckets[0].Client != "claude-code" {
		t.Fatalf("UsageFiltered(claude-code) = %+v", filtered)
	}
}
