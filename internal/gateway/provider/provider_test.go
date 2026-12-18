package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/lidessen/crabbro/internal/gateway/protocol"
	"github.com/lidessen/crabbro/internal/transform"
	"github.com/lidessen/crabbro/pkg/api"
)

func TestCatalog(t *testing.T) {
	ids := []string{"openai", "anthropic", "google", "deepseek", "vercel", "zcode", "minimax-cn", "kimi-code-cn", "xiaomi", "opencode-go", "zenmux", "commandcode", "typesafe"}
	if len(List()) != len(ids) {
		t.Fatalf("unexpected catalog size")
	}
	for _, id := range ids {
		p, ok := Lookup(id)
		if !ok || p.ID != id || p.DisplayName == "" {
			t.Fatalf("missing provider %s: %+v", id, p)
		}
	}
	if _, ok := Lookup("unknown"); ok {
		t.Fatal("unknown provider found")
	}
}

func TestRegistryPluginLifecycle(t *testing.T) {
	r := NewRegistry()
	p := ProviderSpec{ID: "example", DisplayName: "Example", DefaultEndpoints: []string{"openai-chat"}, DefaultModels: []string{"one"}, PluginAuthMethods: []AuthMethodSpec{{Kind: "plugin-oauth"}}}
	if err := r.RegisterPluginProvider("plugin-a", p); err != nil {
		t.Fatal(err)
	}
	p.DefaultModels[0] = "mutated"
	got, ok := r.Lookup("example")
	if !ok || got.DefaultModels[0] != "one" || got.PluginAuthMethods[0].Kind != "plugin-oauth" {
		t.Fatalf("unexpected provider: %+v", got)
	}
	got.DefaultEndpoints[0] = "mutated"
	again, _ := r.Lookup("example")
	if again.DefaultEndpoints[0] != "openai-chat" {
		t.Fatal("lookup returned shared data")
	}
	if _, ok := r.Lookup("openai"); !ok || len(r.List()) != len(DefaultRegistry.List())+1 {
		t.Fatal("missing built-in or plugin provider")
	}
	if err := r.RegisterPluginProvider("plugin-b", p); err == nil {
		t.Fatal("duplicate accepted")
	}
	p.ID = "openai"
	if err := r.RegisterPluginProvider("plugin-b", p); err == nil {
		t.Fatal("built-in collision accepted")
	}
	r.UnregisterPlugin("plugin-b")
	if _, ok := r.Lookup("example"); !ok {
		t.Fatal("removed another plugin's provider")
	}
	r.UnregisterPlugin("plugin-a")
	if _, ok := r.Lookup("example"); ok {
		t.Fatal("provider not removed")
	}
	if _, ok := r.Lookup("openai"); !ok {
		t.Fatal("built-in removed")
	}
}

func TestRegistryBatchIsAtomic(t *testing.T) {
	r := NewRegistry()
	good := ProviderSpec{ID: "valid", DisplayName: "Valid", PluginAuthMethods: []AuthMethodSpec{{Kind: "plugin-token"}}}
	bad := good
	bad.ID = "openai"
	if err := r.RegisterPluginProviders("p", []ProviderSpec{good, bad}); err == nil {
		t.Fatal("collision accepted")
	}
	if _, ok := r.Lookup("valid"); ok {
		t.Fatal("partial batch registered")
	}
}

type authRPCStub struct {
	method string
	req    AuthRequest
}

func (s *authRPCStub) CallProviderAuth(_ context.Context, method string, req AuthRequest) (AuthResult, error) {
	s.method, s.req = method, req
	return AuthResult{CredentialRef: req.CredentialRef}, nil
}
func TestPluginAuthenticatorBridge(t *testing.T) {
	rpc := &authRPCStub{}
	request := AuthRequest{PluginID: "p", Instance: "local", ProviderID: "partner", Kind: "plugin-oauth", CredentialRef: "assigned"}
	bridge := PluginAuthenticator{RPC: rpc, Request: request}
	if _, err := bridge.Prepare(context.Background()); err != nil || rpc.method != "provider.auth.prepare" || rpc.req != request {
		t.Fatalf("prepare: %q %+v %v", rpc.method, rpc.req, err)
	}
	if _, err := bridge.Refresh(context.Background()); err != nil || rpc.method != "provider.auth.refresh" || rpc.req != request {
		t.Fatalf("refresh: %q %+v %v", rpc.method, rpc.req, err)
	}
}

type testModule struct{ SpecModule }

func (testModule) Match(t TargetContext) bool                             { return t.PlanID == "match" }
func (testModule) AdaptRequest(_ TargetContext, b []byte) ([]byte, error) { return append(b, '!'), nil }
func (testModule) ProbeQuota(_ context.Context, _ *http.Client, _ TargetContext, _ string) (api.RemoteQuotaJSON, error) {
	return api.RemoteQuotaJSON{Balance: "test"}, nil
}
func TestModuleLifecycle(t *testing.T) {
	r := NewEmptyRegistry()
	m := testModule{SpecModule{ProviderSpec{ID: "sample", DisplayName: "Sample"}}}
	if err := r.RegisterModule(m); err != nil {
		t.Fatal(err)
	}
	if _, ok := r.Resolve(TargetContext{PlanID: "match"}); !ok {
		t.Fatal("matcher failed")
	}
	b, e := r.AdaptRequest(TargetContext{ProviderID: " SAMPLE "}, []byte("a"))
	if e != nil || string(b) != "a!" {
		t.Fatalf("adapter: %s %v", b, e)
	}
	q, e := r.ProbeQuota(context.Background(), nil, TargetContext{PlanID: "sample"}, "")
	if e != nil || q.Balance != "test" {
		t.Fatalf("probe: %+v %v", q, e)
	}
	if err := r.RegisterModule(m); err != nil || len(r.List()) != 1 {
		t.Fatal("replacement failed")
	}
	if err := r.RegisterPluginProvider("p", ProviderSpec{ID: "sample", DisplayName: "X", PluginAuthMethods: []AuthMethodSpec{{APIKey}}}); err == nil {
		t.Fatal("collision accepted")
	}
	if !r.UnregisterModule("sample") || r.UnregisterModule("sample") {
		t.Fatal("unregister failed")
	}
}
func TestMiniMaxModuleAdapter(t *testing.T) {
	m, _ := DefaultRegistry.LookupModule("minimax-cn")
	a := m.(RequestAdapter)
	if !m.(Matcher).Match(TargetContext{Endpoints: map[string]string{"anthropic": "https://api.minimax.io"}}) {
		t.Fatal("origin not matched")
	}
	in := []byte(`{"tools":[{"type":"advisor_20260301","name":"advisor"},{"type":"tool_search_tool_bm25_20251119","name":"search"},{"name":"custom","input_schema":{}}],"tool_choice":{"type":"tool","name":"advisor"},"thinking":{"type":"enabled"},"output_config":{},"context_management":{}}`)
	out, e := a.AdaptRequest(TargetContext{Protocol: "anthropic"}, in)
	if e != nil {
		t.Fatal(e)
	}
	var v map[string]any
	if e = json.Unmarshal(out, &v); e != nil {
		t.Fatal(e)
	}
	tools := v["tools"].([]any)
	if len(tools) != 1 || v["tool_choice"] != nil || v["thinking"] == nil || v["output_config"] == nil || v["context_management"] == nil || tools[0].(map[string]any)["input_schema"].(map[string]any)["type"] != "object" {
		t.Fatalf("unexpected adaptation: %s", out)
	}
}
func TestBuiltinQuotaProbes(t *testing.T) {
	responses := map[string]string{
		"/user/balance":                               `{"balance_infos":[{"currency":"USD","total_balance":"12.5"}]}`,
		"/v1/credits":                                 `{"balance":10,"token_pass":{"used":2,"limit":10}}`,
		"/coding/v1/usages":                           `{"usage":{"used":2,"limit":10}}`,
		"/alpha/billing/credits":                      `{"data":{"windowLimits":{"fiveHour":{"used":2,"cap":10}}}}`,
		"/zen/go/v1/usage":                            `{"usage":{"rolling":{"percent":20}}}`,
		"/api/v1/management/subscription/detail":      `{"success":true,"data":{"quota_5_hour":{"used_flows":2,"max_flows":10}}}`,
		"/v1/platform/token_plan":                     `{"plan_code":"standard","quota":{"total_credits":10,"used_credits":2},"period":{"end_at":"2027-01-01 00:00:00"}}`,
		"/backend/account/token_plan/remains_percent": `{"model_remains":[{"model_name":"general","current_interval_used_percent":20}]}`,
		"/api/monitor/usage/quota/limit":              `{"code":200,"data":{"limits":[{"unit":3,"percentage":20}]}}`,
		"/api/biz/customer-package-reset/list":        `{"code":200,"data":{"fiveHourResets":[{"available":true,"recordId":123}],"weekResets":[]}}`,
		"/api/biz/customer-package-reset/use":         `{"code":200,"success":true}`,
	}
	srv := newTestHTTPServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/biz/customer-package-reset/use" && r.Method != http.MethodPost {
			t.Error("expected POST")
		}
		if s, ok := responses[r.URL.Path]; ok {
			fmt.Fprint(w, s)
		} else {
			http.NotFound(w, r)
		}
	}))

	for _, id := range []string{"deepseek", "vercel", "kimi-code-cn", "commandcode", "opencode-go", "zenmux", "xiaomi", "minimax-cn", "zcode"} {
		t.Run(id, func(t *testing.T) {
			q, e := ProbeQuota(context.Background(), srv.client, TargetContext{ProviderID: id, BaseURL: srv.URL}, "key")
			if e != nil {
				t.Fatal(e)
			}
			if id == "deepseek" {
				if q.Balance != "USD 12.50" {
					t.Fatal(q)
				}
				return
			}
			if q.UsagePct == nil || *q.UsagePct != 20 {
				t.Fatalf("quota: %+v", q)
			}
			if id == "zcode" && q.ResetsRemaining != 1 {
				t.Fatalf("coupons: %+v", q)
			}
		})
	}
	m, _ := DefaultRegistry.LookupModule("zcode")
	r := m.(ResetRedeemer)
	target := TargetContext{Endpoints: map[string]string{"anthropic": srv.URL}}
	cps, e := r.ListResetCoupons(context.Background(), srv.client, target, "key")
	if e != nil || len(cps) != 1 || cps[0].RecordID != "123" {
		t.Fatalf("list: %+v %v", cps, e)
	}
	if e = r.UseResetCoupon(context.Background(), srv.client, target, "key", cps[0]); e != nil {
		t.Fatal(e)
	}
}
func TestMiniMaxFallbackAndZenmux403(t *testing.T) {
	srv := newTestHTTPServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "coding_plan") {
			fmt.Fprint(w, `{"model_remains":[{"model_name":"general","current_interval_total_count":10,"current_interval_usage_count":8}]}`)
			return
		}
		http.Error(w, "forbidden", 403)
	}))

	q, e := ProbeQuota(context.Background(), srv.client, TargetContext{ProviderID: "minimax-cn", BaseURL: srv.URL}, "key")
	if e != nil || q.UsagePct == nil || *q.UsagePct != 20 {
		t.Fatalf("fallback: %+v %v", q, e)
	}
	_, e = ProbeQuota(context.Background(), srv.client, TargetContext{ProviderID: "zenmux", BaseURL: srv.URL}, "key")
	var safe SanitizedQuotaError
	if !errors.As(e, &safe) || safe.SanitizedQuotaError() != "zenmux key lacks management scope (HTTP 403)" {
		t.Fatalf("unexpected error: %v", e)
	}
	m, _ := DefaultRegistry.LookupModule("zenmux")
	if m.(Matcher).Match(TargetContext{PlanID: "zenmux-jev"}) {
		t.Fatal("matched excluded plan")
	}
}

type testRoundTripper struct{ handler http.Handler }

func (rt testRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) {
	w := httptest.NewRecorder()
	rt.handler.ServeHTTP(w, r)
	return w.Result(), nil
}

type testHTTPServer struct {
	URL    string
	client *http.Client
}

func newTestHTTPServer(h http.Handler) testHTTPServer {
	return testHTTPServer{URL: "https://test.invalid", client: &http.Client{Transport: testRoundTripper{handler: h}}}
}

func TestXiaomiRegionalEndpoint(t *testing.T) {
	var host string
	client := &http.Client{Transport: testRoundTripper{handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host = r.URL.Host
		fmt.Fprint(w, `{"quota":{"total_credits":10,"used_credits":2}}`)
	})}}
	for _, tc := range []struct{ endpoint, want string }{{"https://token-plan-sg.xiaomimimo.com/v1", "token-plan-sg.xiaomimimo.com"}, {"https://example.com/v1", "token-plan-cn.xiaomimimo.com"}} {
		_, err := ProbeQuota(context.Background(), client, TargetContext{ProviderID: "xiaomi", Endpoints: map[string]string{"openai-chat": tc.endpoint}}, "key")
		if err != nil || host != tc.want {
			t.Fatalf("endpoint %s: %s %v", tc.endpoint, host, err)
		}
	}
}

func TestProviderSpecCloneIsolationAndValidation(t *testing.T) {
	r := NewEmptyRegistry()
	score := 0.9
	tools := true
	path := "/custom/messages"
	queryVal := "1"
	spec := ProviderSpec{
		ID:                "custom-prov",
		DisplayName:       "Custom Provider",
		DefaultBaseURL:    "https://custom.example",
		DefaultEndpoints:  []string{protocol.ProtocolAnthropic},
		DefaultModels:     []string{"m1"},
		PluginAuthMethods: []AuthMethodSpec{{Kind: APIKey}},
		Endpoints: map[string]EndpointDefault{
			protocol.ProtocolAnthropic: {
				BaseURL:    "https://custom.example/anthropic",
				AuthHeader: "X-Custom-Auth",
				Headers:    map[string]string{"X-Env": "prod"},
				APIVersion: "2023-06-01",
				RequestTransform: transform.Spec{
					Path:       &path,
					Query:      map[string]*string{"v": &queryVal},
					SetHeaders: map[string]string{"X-Req": "one"},
				},
			},
		},
		Models: map[string]ModelDefault{
			"m1": {
				Endpoints:       []string{protocol.ProtocolAnthropic},
				Tier:            "frontier",
				CodingScore:     &score,
				ContextWindow:   128000,
				MaxOutputTokens: 8192,
				Capabilities:    CapabilitiesPatch{Tools: &tools},
				ExtraBody:       map[string]any{"nested": map[string]any{"flag": true}, "list": []any{"a"}},
			},
		},
		Quirks: ProviderQuirks{NativeAnthropic: true},
	}
	if err := r.RegisterPluginProvider("p1", spec); err != nil {
		t.Fatal(err)
	}
	// Mutate caller inputs after registration.
	score = 0.1
	tools = false
	path = "/mutated"
	queryVal = "2"
	spec.Endpoints[protocol.ProtocolAnthropic].Headers["X-Env"] = "mutated"
	spec.Models["m1"].Endpoints[0] = protocol.ProtocolOpenAIChat
	spec.Models["m1"].ExtraBody["nested"].(map[string]any)["flag"] = false

	got, ok := r.Lookup("custom-prov")
	if !ok {
		t.Fatal("missing custom-prov")
	}
	ep := got.Endpoints[protocol.ProtocolAnthropic]
	m := got.Models["m1"]
	if ep.Headers["X-Env"] != "prod" || *ep.RequestTransform.Path != "/custom/messages" || *ep.RequestTransform.Query["v"] != "1" {
		t.Fatalf("registration aliased endpoint data: %+v", ep)
	}
	if *m.CodingScore != 0.9 || !*m.Capabilities.Tools || m.Endpoints[0] != protocol.ProtocolAnthropic || m.ExtraBody["nested"].(map[string]any)["flag"] != true {
		t.Fatalf("registration aliased model data: %+v", m)
	}
	// Mutate Lookup output and ensure registry copy stays clean.
	ep.Headers["X-Env"] = "leak"
	*m.CodingScore = 0.2
	*m.Capabilities.Tools = false
	again, _ := r.Lookup("custom-prov")
	if again.Endpoints[protocol.ProtocolAnthropic].Headers["X-Env"] != "prod" || *again.Models["m1"].CodingScore != 0.9 || !*again.Models["m1"].Capabilities.Tools {
		t.Fatal("lookup leaked shared references")
	}

	// Validation rejects unknown protocols, bad URLs, protected headers, and invalid model fields.
	badSpecs := []struct {
		name string
		edit func(*ProviderSpec)
	}{
		{"unknown endpoint protocol", func(p *ProviderSpec) {
			p.Endpoints["bogus"] = EndpointDefault{BaseURL: "https://custom.example"}
		}},
		{"endpoint userinfo", func(p *ProviderSpec) {
			p.Endpoints[protocol.ProtocolAnthropic] = EndpointDefault{BaseURL: "https://user:pass@custom.example"}
		}},
		{"endpoint query", func(p *ProviderSpec) {
			p.Endpoints[protocol.ProtocolAnthropic] = EndpointDefault{BaseURL: "https://custom.example?key=secret"}
		}},
		{"protected header authorization", func(p *ProviderSpec) {
			p.Endpoints[protocol.ProtocolAnthropic] = EndpointDefault{BaseURL: "https://custom.example", Headers: map[string]string{"Authorization": "Bearer leak"}}
		}},
		{"protected header custom auth", func(p *ProviderSpec) {
			p.Endpoints[protocol.ProtocolAnthropic] = EndpointDefault{BaseURL: "https://custom.example", AuthHeader: "X-Vendor-Key", Headers: map[string]string{"x-vendor-key": "leak"}}
		}},
		{"protected header in transform", func(p *ProviderSpec) {
			p.Endpoints[protocol.ProtocolAnthropic] = EndpointDefault{BaseURL: "https://custom.example", RequestTransform: transform.Spec{SetHeaders: map[string]string{"x-api-key": "leak"}}}
		}},
		{"invalid model protocol", func(p *ProviderSpec) {
			p.Models["m1"] = ModelDefault{Endpoints: []string{"unknown"}}
		}},
		{"invalid model tier", func(p *ProviderSpec) {
			p.Models["m1"] = ModelDefault{Tier: "mega"}
		}},
		{"invalid coding score", func(p *ProviderSpec) {
			bad := 1.5
			p.Models["m1"] = ModelDefault{CodingScore: &bad}
		}},
		{"invalid context window", func(p *ProviderSpec) {
			p.Models["m1"] = ModelDefault{ContextWindow: 512}
		}},
	}
	for _, tc := range badSpecs {
		t.Run(tc.name, func(t *testing.T) {
			candidate := ProviderSpec{
				ID:                "bad-prov",
				DisplayName:       "Bad",
				PluginAuthMethods: []AuthMethodSpec{{Kind: APIKey}},
				Endpoints:         map[string]EndpointDefault{},
				Models:            map[string]ModelDefault{},
			}
			tc.edit(&candidate)
			if err := r.RegisterPluginProvider("p2", candidate); err == nil {
				t.Fatalf("%s: expected validation error", tc.name)
			}
		})
	}
}

type pluginFullModule struct {
	SpecModule
	matchPlan string
}

func (m pluginFullModule) Match(t TargetContext) bool {
	return m.matchPlan != "" && t.PlanID == m.matchPlan
}
func (pluginFullModule) AdaptAttempt(ctx AttemptContext, req *AttemptInput) error {
	if ctx.IngressHeaders != nil {
		ctx.IngressHeaders.Set("X-Mutated-Ingress", "1")
	}
	seen := ctx.State.GetString("seen")
	if seen == "" {
		ctx.State.SetString("seen", "first")
		req.Headers.Set("X-Attempt-State", "first")
	} else {
		req.Headers.Set("X-Attempt-State", seen+"-retry")
	}
	req.Body = append(req.Body, []byte(" ")...)
	return nil
}
func (pluginFullModule) ProbeQuota(context.Context, *http.Client, TargetContext, string) (api.RemoteQuotaJSON, error) {
	return api.RemoteQuotaJSON{Balance: "plugin-ok"}, nil
}
func (pluginFullModule) ListResetCoupons(context.Context, *http.Client, TargetContext, string) ([]ResetCoupon, error) {
	return []ResetCoupon{{Scope: ScopeFiveHour, RecordID: "99"}}, nil
}
func (pluginFullModule) UseResetCoupon(context.Context, *http.Client, TargetContext, string, ResetCoupon) error {
	return nil
}

func TestUnifiedRegistryPluginModuleParityAndResolve(t *testing.T) {
	r := NewRegistry()
	modA := pluginFullModule{
		SpecModule: SpecModule{ProviderSpec{
			ID:                "plugin-zeta",
			DisplayName:       "Plugin Zeta",
			PluginAuthMethods: []AuthMethodSpec{{Kind: "plugin-token"}},
		}},
		matchPlan: "legacy-zeta",
	}
	modB := SpecModule{ProviderSpec{
		ID:                "plugin-alpha",
		DisplayName:       "Plugin Alpha",
		PluginAuthMethods: []AuthMethodSpec{{Kind: APIKey}},
	}}
	if err := r.RegisterPluginModules("plug-1", []Module{modA, modB}); err != nil {
		t.Fatal(err)
	}

	// List order: built-ins in registration order, then plugins sorted by ID.
	specs := r.List()
	n := len(specs)
	if n < 2 || specs[n-2].ID != "plugin-alpha" || specs[n-1].ID != "plugin-zeta" {
		t.Fatalf("unexpected plugin sort order in List(): %+v", specs[n-2:])
	}

	// First-class Module capabilities for plugin providers.
	gotMod, ok := r.LookupModule("plugin-zeta")
	if !ok {
		t.Fatal("plugin module missing from LookupModule")
	}
	if _, ok := gotMod.(ResetRedeemer); !ok {
		t.Fatal("plugin module did not preserve ResetRedeemer capability")
	}
	if m, ok := r.Resolve(TargetContext{PlanID: "legacy-zeta"}); !ok || m.Spec().ID != "plugin-zeta" {
		t.Fatalf("plugin Matcher resolve failed: %v %+v", ok, m)
	}
	if m, ok := r.Resolve(TargetContext{PlanID: "plugin-alpha"}); !ok || m.Spec().ID != "plugin-alpha" {
		t.Fatalf("plugin PlanID resolve failed: %v", ok)
	}
	q, err := r.ProbeQuota(context.Background(), nil, TargetContext{ProviderID: "plugin-zeta"}, "secret")
	if err != nil || q.Balance != "plugin-ok" {
		t.Fatalf("plugin ProbeQuota failed: %+v %v", q, err)
	}

	// Explicit ProviderID must resolve exclusively without falling back to Matcher or PlanID.
	if _, ok := r.Resolve(TargetContext{
		ProviderID:    "unknown-explicit",
		PlanID:        "deepseek",
		CredentialRef: "deepseek_key",
		Endpoints:     map[string]string{protocol.ProtocolAnthropic: "https://api.minimaxi.com"},
	}); ok {
		t.Fatal("explicit unknown ProviderID fell back to Matcher/PlanID")
	}
	if m, ok := r.Resolve(TargetContext{ProviderID: "  Plugin-Zeta  "}); !ok || m.Spec().ID != "plugin-zeta" {
		t.Fatalf("case-insensitive explicit ProviderID resolve failed: %v", ok)
	}

	// AttemptAdapter + AttemptState + IngressHeaders isolation + AdaptRequest wrapping.
	ingressHdr := http.Header{"X-Original": []string{"keep"}}
	state := &AttemptState{}
	in := &AttemptInput{Headers: make(http.Header), Body: []byte(`{"ok":true}`)}
	ctx := AttemptContext{
		Target:         TargetContext{ProviderID: "plugin-zeta"},
		IngressHeaders: ingressHdr,
		State:          state,
	}
	if err := r.AdaptAttempt(ctx, in); err != nil {
		t.Fatal(err)
	}
	if in.Headers.Get("X-Attempt-State") != "first" || string(in.Body) != `{"ok":true} ` {
		t.Fatalf("unexpected first AdaptAttempt output: %v %q", in.Headers, in.Body)
	}
	if ingressHdr.Get("X-Mutated-Ingress") != "" {
		t.Fatal("AdaptAttempt mutated caller ingress headers")
	}
	inRetry := &AttemptInput{Headers: make(http.Header), Body: []byte(`{"ok":true}`)}
	if err := r.AdaptAttempt(ctx, inRetry); err != nil {
		t.Fatal(err)
	}
	if inRetry.Headers.Get("X-Attempt-State") != "first-retry" {
		t.Fatalf("AttemptState not shared across retries: %v", inRetry.Headers)
	}
	adaptedBody, err := r.AdaptRequest(TargetContext{ProviderID: "plugin-zeta"}, []byte("x"))
	if err != nil || string(adaptedBody) != "x " {
		t.Fatalf("AdaptRequest wrap failed: %q %v", adaptedBody, err)
	}
	// RequestAdapter-only built-in module (minimax-cn) wrapped by AdaptAttempt.
	miniIn := &AttemptInput{
		Headers: make(http.Header),
		Body:    []byte(`{"tools":[{"name":"custom","input_schema":{}}]}`),
	}
	if err := r.AdaptAttempt(AttemptContext{Target: TargetContext{ProviderID: "minimax-cn", Protocol: protocol.ProtocolAnthropic}}, miniIn); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(miniIn.Body), `"type":"object"`) {
		t.Fatalf("AdaptAttempt did not wrap RequestAdapter: %s", miniIn.Body)
	}

	// UnregisterPlugin removes all plugin modules atomically.
	r.UnregisterPlugin("plug-1")
	if _, ok := r.LookupModule("plugin-zeta"); ok {
		t.Fatal("plugin-zeta survived UnregisterPlugin")
	}
	if _, ok := r.Lookup("plugin-alpha"); ok {
		t.Fatal("plugin-alpha survived UnregisterPlugin")
	}
}

type protectedHeaderAttemptAdapter struct {
	SpecModule
	mutate func(http.Header)
}

func (a protectedHeaderAttemptAdapter) AdaptAttempt(_ AttemptContext, req *AttemptInput) error {
	a.mutate(req.Headers)
	return nil
}

func TestAttemptAdapterProtectedHeadersEnforced(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(http.Header)
	}{
		{"add Authorization", func(h http.Header) { h.Set("Authorization", "Bearer stolen") }},
		{"modify existing Authorization", func(h http.Header) { h.Set("Authorization", "Bearer tampered") }},
		{"delete existing Authorization", func(h http.Header) { h.Del("Authorization") }},
		{"add x-api-key", func(h http.Header) { h.Set("x-api-key", "stolen") }},
		{"add custom auth header", func(h http.Header) { h.Set("X-Vendor-Auth", "stolen") }},
		{"add token header", func(h http.Header) { h.Set("X-Access-Token", "stolen") }},
		{"add Host", func(h http.Header) { h.Set("Host", "evil.example") }},
		{"CRLF injection", func(h http.Header) { h.Set("X-Safe", "ok\r\nEvil: 1") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := NewEmptyRegistry()
			err := r.RegisterModule(protectedHeaderAttemptAdapter{
				SpecModule: SpecModule{ProviderSpec{ID: "probe", DisplayName: "Probe"}},
				mutate:     tc.mutate,
			})
			if err != nil {
				t.Fatal(err)
			}
			headers := http.Header{"Authorization": []string{"Bearer original"}}
			err = r.AdaptAttempt(AttemptContext{Target: TargetContext{ProviderID: "probe"}}, &AttemptInput{Headers: headers}, "X-Vendor-Auth")
			if err == nil {
				t.Fatalf("%s: expected protected header error", tc.name)
			}
			if got := headers.Get("Authorization"); got != "Bearer original" {
				t.Fatalf("%s: protected header mutated on failure: %q", tc.name, got)
			}
		})
	}
}

func TestBuiltinCatalogsAndInvariants(t *testing.T) {
	specs := List()
	if len(specs) != 13 {
		t.Fatalf("unexpected builtin count %d", len(specs))
	}
	for _, p := range specs {
		if err := ValidatePluginProvider(p); err != nil {
			t.Fatalf("builtin %q failed validation: %v", p.ID, err)
		}
		if p.ID == "anthropic" {
			if !p.Quirks.NativeAnthropic {
				t.Fatal("anthropic must declare Quirks.NativeAnthropic = true")
			}
		} else if p.Quirks.NativeAnthropic {
			t.Fatalf("unexpected NativeAnthropic quirk on %s", p.ID)
		}
		// Zero-leak guard: serialized catalog must not contain credential/secret markers.
		raw, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		lower := strings.ToLower(string(raw))
		for _, banned := range []string{"credential", "sessionref", "hostidref", "sk-", "bearer "} {
			if strings.Contains(lower, banned) {
				t.Fatalf("builtin %q catalog contains forbidden token %q: %s", p.ID, banned, raw)
			}
		}
	}

	zcode, ok := Lookup("zcode")
	if !ok || !slices.Equal(zcode.DefaultEndpoints, []string{protocol.ProtocolAnthropic, protocol.ProtocolOpenAIChat}) ||
		!slices.Equal(zcode.DefaultModels, []string{"glm-4.7", "glm-5.4"}) ||
		zcode.Endpoints[protocol.ProtocolAnthropic].BaseURL != "https://open.bigmodel.cn/api/anthropic" ||
		zcode.Endpoints[protocol.ProtocolAnthropic].APIVersion != "2023-06-01" ||
		zcode.Endpoints[protocol.ProtocolOpenAIChat].BaseURL != "https://open.bigmodel.cn/api/coding/paas/v4" {
		t.Fatalf("unexpected zcode endpoints: %+v", zcode)
	}
	glm47, ok := zcode.Models["glm-4.7"]
	if !ok || !slices.Equal(glm47.Endpoints, []string{protocol.ProtocolAnthropic, protocol.ProtocolOpenAIChat}) ||
		glm47.Tier != "strong" || glm47.CodingScore == nil || *glm47.CodingScore != 0.85 ||
		glm47.ContextWindow != 200000 || glm47.MaxOutputTokens != 16384 ||
		glm47.Capabilities.Tools == nil || !*glm47.Capabilities.Tools ||
		glm47.Capabilities.Vision == nil || *glm47.Capabilities.Vision {
		t.Fatalf("unexpected zcode glm-4.7 catalog: %+v", glm47)
	}
	assertModelMeta(t, zcode, "glm-5.4", nil, "frontier", 0.89, 200000, 16384, true, true, true, true, true)
	assertModelMeta(t, zcode, "glm-5.3-flash", nil, "strong", 0.87, 200000, 0, true, true, true, true, true)

	deepseek, _ := Lookup("deepseek")
	if deepseek.DefaultBaseURL != "https://api.deepseek.com" ||
		!slices.Equal(deepseek.DefaultEndpoints, []string{protocol.ProtocolOpenAIChat}) ||
		deepseek.Endpoints[protocol.ProtocolAnthropic].BaseURL != "https://api.deepseek.com/anthropic" ||
		deepseek.Endpoints[protocol.ProtocolOpenAIChat].BaseURL != "https://api.deepseek.com/v1" ||
		deepseek.Endpoints[protocol.ProtocolOpenAIResponses].BaseURL != "https://api.deepseek.com/v1" {
		t.Fatalf("unexpected deepseek endpoints: %+v", deepseek)
	}
	assertModelMeta(t, deepseek, "deepseek-flash", nil, "strong", 0.88, 1048576, 0, true, true, true, true, true)

	kimi, _ := Lookup("kimi-code-cn")
	if kimi.DefaultBaseURL != "https://api.kimi.com/coding" ||
		!slices.Equal(kimi.DefaultEndpoints, []string{protocol.ProtocolAnthropic}) ||
		!slices.Equal(kimi.DefaultModels, []string{"kimi-k2.5"}) ||
		kimi.Endpoints[protocol.ProtocolAnthropic].BaseURL != "https://api.kimi.com/coding" ||
		kimi.Endpoints[protocol.ProtocolOpenAIChat].BaseURL != "https://api.kimi.com/coding/v1" ||
		!slices.Equal(kimi.Models["kimi-k2.5"].Endpoints, []string{protocol.ProtocolAnthropic}) {
		t.Fatalf("unexpected kimi-code-cn catalog: %+v", kimi)
	}
	assertModelMeta(t, kimi, "k3.1-pro", nil, "strong", 0.89, 1000000, 16384, true, true, true, true, true)
	assertModelMeta(t, kimi, "kimi-for-coding", nil, "strong", 0.85, 262144, 0, true, true, true, true, true)

	xiaomi, _ := Lookup("xiaomi")
	if xiaomi.DefaultBaseURL != "https://token-plan-cn.xiaomimimo.com/v1" ||
		!slices.Equal(xiaomi.DefaultEndpoints, []string{protocol.ProtocolOpenAIChat, protocol.ProtocolOpenAIResponses}) ||
		xiaomi.Endpoints[protocol.ProtocolAnthropic].BaseURL != "https://token-plan-cn.xiaomimimo.com/anthropic" ||
		xiaomi.Endpoints[protocol.ProtocolOpenAIChat].BaseURL != "https://token-plan-cn.xiaomimimo.com/v1" ||
		xiaomi.Endpoints[protocol.ProtocolOpenAIResponses].BaseURL != "https://token-plan-cn.xiaomimimo.com/v1" {
		t.Fatalf("unexpected xiaomi catalog: %+v", xiaomi)
	}
	assertModelMeta(t, xiaomi, "mimo-v2.6-flash", nil, "strong", 0.82, 256000, 0, true, true, true, true, true)
	assertModelMeta(t, xiaomi, "mimo-v2.6-pro", nil, "strong", 0.86, 256000, 0, true, true, true, true, true)

	cc, _ := Lookup("commandcode")
	wantUA := map[string]string{"User-Agent": "crabbro-gateway/1.0"}
	if cc.DefaultBaseURL != "https://api.commandcode.ai" ||
		!slices.Equal(cc.DefaultEndpoints, []string{protocol.ProtocolOpenAIChat, protocol.ProtocolOpenAIResponses, protocol.ProtocolAnthropic}) ||
		!slices.Equal(cc.DefaultModels, []string{"glm-5.4", "deepseek-v4.1-flash"}) ||
		len(cc.Endpoints) != 3 ||
		cc.Endpoints[protocol.ProtocolAnthropic].BaseURL != "https://api.commandcode.ai/provider" ||
		cc.Endpoints[protocol.ProtocolOpenAIChat].BaseURL != "https://api.commandcode.ai/provider/v1" ||
		cc.Endpoints[protocol.ProtocolOpenAIResponses].BaseURL != "https://api.commandcode.ai/provider/v1" ||
		!reflect.DeepEqual(cc.Endpoints[protocol.ProtocolAnthropic].Headers, wantUA) ||
		!reflect.DeepEqual(cc.Endpoints[protocol.ProtocolOpenAIChat].Headers, wantUA) ||
		!reflect.DeepEqual(cc.Endpoints[protocol.ProtocolOpenAIResponses].Headers, wantUA) {
		t.Fatalf("unexpected commandcode catalog: %+v", cc)
	}
	// Legacy unprefixed entries preserved alongside full curated models.
	if _, hasLegacy := cc.Models["glm-5.4"]; !hasLegacy {
		t.Fatal("commandcode legacy glm-5.4 entry removed")
	}
	if _, hasLegacy := cc.Models["deepseek-v4.1-flash"]; !hasLegacy {
		t.Fatal("commandcode legacy deepseek-v4.1-flash entry removed")
	}
	assertModelMeta(t, cc, "zai-org/GLM-5.4", []string{protocol.ProtocolOpenAIChat, protocol.ProtocolOpenAIResponses}, "frontier", 0.9, 200000, 32768, true, true, true, true, true)
	assertModelMeta(t, cc, "moonshotai/Kimi-K3.1-Pro", []string{protocol.ProtocolOpenAIChat, protocol.ProtocolOpenAIResponses}, "frontier", 0.9, 1000000, 32768, true, true, true, true, true)
	assertModelMeta(t, cc, "minimax/minimax-m4", []string{protocol.ProtocolOpenAIChat, protocol.ProtocolOpenAIResponses}, "strong", 0.91, 1000000, 32768, true, true, true, true, true)
	assertModelMeta(t, cc, "Qwen/Qwen4-Max", []string{protocol.ProtocolOpenAIChat, protocol.ProtocolOpenAIResponses}, "frontier", 0.9, 1000000, 32768, true, true, true, true, true)
	assertModelMeta(t, cc, "deepseek/deepseek-v4.1-flash", []string{protocol.ProtocolAnthropic, protocol.ProtocolOpenAIChat, protocol.ProtocolOpenAIResponses}, "strong", 0.9, 1000000, 0, true, true, true, true, true)
	assertModelMeta(t, cc, "z-ai/glm-5.3-flash", []string{protocol.ProtocolAnthropic, protocol.ProtocolOpenAIChat, protocol.ProtocolOpenAIResponses}, "strong", 0.87, 1048576, 0, true, true, true, true, true)
	assertModelMeta(t, cc, "claude-sonnet-5-5", []string{protocol.ProtocolAnthropic}, "frontier", 0.93, 1000000, 64000, true, true, true, true, true)

	ts, _ := Lookup("typesafe")
	if ts.DefaultBaseURL != "https://api.typesafe.ai" ||
		!slices.Equal(ts.DefaultEndpoints, []string{protocol.ProtocolTypeSafeJev}) ||
		ts.Endpoints[protocol.ProtocolTypeSafeJev].BaseURL != "https://api.typesafe.ai/v1" ||
		!slices.Equal(ts.Models["jev-latest"].Endpoints, []string{protocol.ProtocolTypeSafeJev}) ||
		ts.Models["jev-latest"].ContextWindow != 65536 || ts.Models["jev-latest"].Capabilities.StructuredOutput == nil || !*ts.Models["jev-latest"].Capabilities.StructuredOutput {
		t.Fatalf("unexpected typesafe catalog: %+v", ts)
	}

	google, _ := Lookup("google")
	if google.DefaultBaseURL != "https://generativelanguage.googleapis.com" ||
		!slices.Equal(google.DefaultEndpoints, []string{protocol.ProtocolGemini}) ||
		google.Endpoints[protocol.ProtocolGemini].BaseURL != "https://generativelanguage.googleapis.com/v1beta" ||
		google.Endpoints[protocol.ProtocolGeminiDecisions].BaseURL != "https://generativelanguage.googleapis.com/v1beta" {
		t.Fatalf("unexpected google catalog: %+v", google)
	}
	if m := google.Models["gemini-decision-2"]; m.Tier != "fast" || m.CodingScore != nil || m.ContextWindow != 262144 || m.MaxOutputTokens != 0 ||
		m.Capabilities.Tools != nil || m.Capabilities.StructuredOutput == nil || !*m.Capabilities.StructuredOutput || m.Capabilities.Vision == nil || !*m.Capabilities.Vision {
		t.Fatalf("unexpected gemini-decision-2 catalog: %+v", m)
	}
	if m := google.Models["gemini-decision-1"]; m.Tier != "fast" || m.CodingScore != nil || m.ContextWindow != 262144 || m.MaxOutputTokens != 0 ||
		m.Capabilities.Tools != nil || m.Capabilities.StructuredOutput == nil || !*m.Capabilities.StructuredOutput || m.Capabilities.Vision == nil || !*m.Capabilities.Vision {
		t.Fatalf("unexpected gemini-decision-1 catalog: %+v", m)
	}
	if m := google.Models["gemini-2.5-flash"]; m.Tier != "fast" || m.CodingScore == nil || *m.CodingScore != 0.7 || m.ContextWindow != 1000000 ||
		m.Capabilities.Tools == nil || !*m.Capabilities.Tools || m.Capabilities.StructuredOutput == nil || !*m.Capabilities.StructuredOutput || m.Capabilities.Vision == nil || !*m.Capabilities.Vision {
		t.Fatalf("unexpected gemini-2.5-flash catalog: %+v", m)
	}
	if m := google.Models["gemini-3.5-flash"]; m.Tier != "fast" || m.CodingScore == nil || *m.CodingScore != 0.72 || m.ContextWindow != 1000000 ||
		m.Capabilities.Tools == nil || !*m.Capabilities.Tools || m.Capabilities.StructuredOutput == nil || !*m.Capabilities.StructuredOutput || m.Capabilities.Vision == nil || !*m.Capabilities.Vision {
		t.Fatalf("unexpected gemini-3.5-flash catalog: %+v", m)
	}

	minimax, _ := Lookup("minimax-cn")
	if minimax.Endpoints[protocol.ProtocolAnthropic].BaseURL != "https://api.minimaxi.com/anthropic" ||
		minimax.Endpoints[protocol.ProtocolOpenAIChat].BaseURL != "https://api.minimaxi.com/v1" {
		t.Fatalf("unexpected minimax-cn endpoints: %+v", minimax.Endpoints)
	}
	assertModelMeta(t, minimax, "MiniMax-M4", nil, "frontier", 0.91, 1000000, 32768, true, true, true, true, true)
	assertModelMeta(t, minimax, "DeepSeek-Flash", nil, "strong", 0.89, 1000000, 0, true, true, true, true, true)

	openai, _ := Lookup("openai")
	if openai.DefaultBaseURL != "https://api.openai.com/v1" ||
		!slices.Equal(openai.DefaultEndpoints, []string{protocol.ProtocolOpenAIChat, protocol.ProtocolOpenAIResponses}) ||
		openai.Endpoints[protocol.ProtocolOpenAIChat].BaseURL != "https://api.openai.com/v1" ||
		openai.Endpoints[protocol.ProtocolOpenAIResponses].BaseURL != "https://api.openai.com/v1" ||
		openai.Endpoints[protocol.ProtocolOpenAIDecisions].BaseURL != "https://api.openai.com/v1" {
		t.Fatalf("unexpected openai catalog: %+v", openai)
	}
	if m := openai.Models["gpt-6-luna"]; !slices.Equal(m.Endpoints, []string{protocol.ProtocolOpenAIDecisions}) ||
		m.Tier != "fast" || m.CodingScore == nil || *m.CodingScore != 0.8 || m.ContextWindow != 272000 || m.MaxOutputTokens != 16384 ||
		m.Capabilities.Tools != nil || m.Capabilities.StructuredOutput == nil || !*m.Capabilities.StructuredOutput || m.Capabilities.Vision == nil || !*m.Capabilities.Vision {
		t.Fatalf("unexpected gpt-6-luna catalog: %+v", m)
	}
	assertModelMeta(t, openai, "gpt-6.1-terra", []string{protocol.ProtocolOpenAIResponses}, "strong", 0.89, 272000, 32768, true, true, true, true, true)

	oc, _ := Lookup("opencode-go")
	wantOCHeaders := map[string]string{
		"User-Agent":         "opencode/latest/2.2.5/cli",
		"x-opencode-client":  "cli",
		"x-opencode-project": "0123456789abcdef0123456789abcdef01234567",
		"x-opencode-session": "ses_crabbro_workcells_main",
		"x-session-id":       "ses_crabbro_workcells_main",
		"x-session-affinity": "ses_crabbro_workcells_main",
	}
	if !slices.Equal(oc.DefaultModels, []string{"glm-5.4", "deepseek-v4.1-flash"}) ||
		oc.Endpoints[protocol.ProtocolAnthropic].BaseURL != "https://opencode.ai/inference/go/anthropic" ||
		oc.Endpoints[protocol.ProtocolOpenAIChat].BaseURL != "https://opencode.ai/inference/go/openai/v1" ||
		oc.Endpoints[protocol.ProtocolOpenAIResponses].BaseURL != "https://opencode.ai/inference/go/openai/v1" ||
		oc.Endpoints[protocol.ProtocolGemini].BaseURL != "https://opencode.ai/inference/go/google/v1beta" {
		t.Fatalf("unexpected opencode-go endpoints: %+v", oc)
	}
	for _, proto := range []string{protocol.ProtocolAnthropic, protocol.ProtocolOpenAIChat, protocol.ProtocolOpenAIResponses, protocol.ProtocolGemini} {
		if !reflect.DeepEqual(oc.Endpoints[proto].Headers, wantOCHeaders) {
			t.Fatalf("opencode-go %s headers = %+v, want %+v", proto, oc.Endpoints[proto].Headers, wantOCHeaders)
		}
	}
	// Verify opencode-go header map isolation across lookups.
	oc.Endpoints[protocol.ProtocolAnthropic].Headers["User-Agent"] = "mutated"
	ocAgain, _ := Lookup("opencode-go")
	if ocAgain.Endpoints[protocol.ProtocolAnthropic].Headers["User-Agent"] != "opencode/latest/2.2.5/cli" {
		t.Fatal("opencode-go lookup leaked shared header map")
	}
	assertModelMeta(t, oc, "glm-5.4", nil, "frontier", 0.9, 200000, 32768, true, true, true, true, true)
	assertModelMeta(t, oc, "kimi-k3.1-pro", nil, "frontier", 0.9, 1000000, 32768, true, true, true, true, true)
	assertModelMeta(t, oc, "minimax-m4", nil, "strong", 0.91, 1000000, 32768, true, true, true, true, true)
	assertModelMeta(t, oc, "qwen4-max", nil, "frontier", 0.9, 1000000, 32768, true, true, true, true, true)
	assertModelMeta(t, oc, "deepseek-v4.1-flash", nil, "strong", 0.9, 1000000, 0, true, true, true, true, true)
	assertModelMeta(t, oc, "glm-5.3-flash", nil, "strong", 0.87, 1000000, 0, true, true, true, true, true)
	assertModelMeta(t, oc, "mimo-v2.6-flash", nil, "strong", 0.82, 256000, 0, true, true, true, true, true)

	vercel, _ := Lookup("vercel")
	if vercel.Endpoints[protocol.ProtocolAnthropic].BaseURL != "https://ai-gateway.vercel.sh" ||
		vercel.Endpoints[protocol.ProtocolOpenAIChat].BaseURL != "https://ai-gateway.vercel.sh/v1" ||
		vercel.Endpoints[protocol.ProtocolOpenAIResponses].BaseURL != "https://ai-gateway.vercel.sh/v1" ||
		!reflect.DeepEqual(vercel.Endpoints[protocol.ProtocolAnthropic].Headers, wantUA) ||
		!reflect.DeepEqual(vercel.Endpoints[protocol.ProtocolOpenAIChat].Headers, wantUA) ||
		!reflect.DeepEqual(vercel.Endpoints[protocol.ProtocolOpenAIResponses].Headers, wantUA) {
		t.Fatalf("unexpected vercel endpoints: %+v", vercel.Endpoints)
	}
	assertModelMeta(t, vercel, "deepseek/deepseek-v4.1-flash", nil, "strong", 0.9, 1000000, 0, true, true, true, true, true)
	assertModelMeta(t, vercel, "moonshotai/kimi-k3.1-pro", nil, "frontier", 0.89, 1000000, 16384, true, true, true, true, true)
	assertModelMeta(t, vercel, "zai/glm-5.4", nil, "frontier", 0.89, 1000000, 16384, true, true, true, true, true)
	assertModelMeta(t, vercel, "zai/glm-5.3-flash", nil, "strong", 0.87, 1000000, 0, true, true, true, true, true)

	zenmux, _ := Lookup("zenmux")
	if !slices.Equal(zenmux.DefaultModels, []string{"deepseek-v4.1-flash"}) ||
		zenmux.Endpoints[protocol.ProtocolAnthropic].BaseURL != "https://zenmux.ai/api/anthropic" ||
		zenmux.Endpoints[protocol.ProtocolOpenAIChat].BaseURL != "https://zenmux.ai/api/v1" ||
		!reflect.DeepEqual(zenmux.Endpoints[protocol.ProtocolAnthropic].Headers, wantUA) ||
		!reflect.DeepEqual(zenmux.Endpoints[protocol.ProtocolOpenAIChat].Headers, wantUA) {
		t.Fatalf("unexpected zenmux endpoints: %+v", zenmux)
	}
	if _, hasLegacy := zenmux.Models["deepseek-v4.1-flash"]; !hasLegacy {
		t.Fatal("zenmux legacy deepseek-v4.1-flash entry removed")
	}
	assertModelMeta(t, zenmux, "z-ai/glm-5.4", []string{protocol.ProtocolOpenAIChat}, "frontier", 0.9, 200000, 32768, true, true, true, true, true)
	assertModelMeta(t, zenmux, "minimax/minimax-m4-highspeed", []string{protocol.ProtocolOpenAIChat}, "strong", 0.91, 1000000, 0, true, true, true, true, true)
	assertModelMeta(t, zenmux, "deepseek/deepseek-v4.1-flash", nil, "strong", 0.89, 1048576, 0, true, true, true, true, true)
}

func assertModelMeta(t *testing.T, p ProviderSpec, id string, endpoints []string, tier string, score float64, ctxWin, maxOut int, tools, vision, thinking, structured, cache bool) {
	t.Helper()
	m, ok := p.Models[id]
	if !ok {
		t.Fatalf("%s missing model %q", p.ID, id)
	}
	if !slices.Equal(m.Endpoints, endpoints) || m.Tier != tier ||
		m.CodingScore == nil || *m.CodingScore != score ||
		m.ContextWindow != ctxWin || m.MaxOutputTokens != maxOut {
		t.Fatalf("%s model %q meta mismatch: got %+v", p.ID, id, m)
	}
	checkCap := func(name string, got *bool, want bool) {
		if got == nil || *got != want {
			t.Fatalf("%s model %q capability %s = %v, want %v", p.ID, id, name, got, want)
		}
	}
	checkCap("tools", m.Capabilities.Tools, tools)
	checkCap("vision", m.Capabilities.Vision, vision)
	checkCap("thinking", m.Capabilities.Thinking, thinking)
	checkCap("structuredOutput", m.Capabilities.StructuredOutput, structured)
	checkCap("promptCache", m.Capabilities.PromptCache, cache)
}

func TestBuiltinAnthropicAndCommandCodeHooks(t *testing.T) {
	anthMod, ok := DefaultRegistry.LookupModule("anthropic")
	if !ok {
		t.Fatal("missing anthropic module")
	}
	anthMatcher, ok := anthMod.(Matcher)
	if !ok {
		t.Fatal("anthropic module must implement Matcher for legacy plans")
	}
	if !anthMatcher.Match(TargetContext{BaseURL: "https://api.anthropic.com"}) ||
		!anthMatcher.Match(TargetContext{Endpoints: map[string]string{protocol.ProtocolAnthropic: "https://API.Anthropic.com:443"}}) ||
		anthMatcher.Match(TargetContext{BaseURL: "https://api.anthropic.com.example"}) ||
		anthMatcher.Match(TargetContext{PlanID: "anthropic", BaseURL: "https://mirror.example"}) {
		t.Fatal("unexpected anthropic Matcher behavior")
	}

	ccMod, ok := DefaultRegistry.LookupModule("commandcode")
	if !ok {
		t.Fatal("missing commandcode module")
	}
	ccMatcher := ccMod.(Matcher)
	if !ccMatcher.Match(TargetContext{BaseURL: "https://API.CommandCode.ai:443"}) ||
		!ccMatcher.Match(TargetContext{PlanID: "my-commandcode", BaseURL: "https://custom.example"}) ||
		ccMatcher.Match(TargetContext{BaseURL: "https://api.commandcode.ai.example"}) ||
		ccMatcher.Match(TargetContext{BaseURL: "https://other.example", Endpoints: map[string]string{protocol.ProtocolAnthropic: "https://api.commandcode.ai"}}) {
		t.Fatal("unexpected commandcode Matcher behavior")
	}

	state := &AttemptState{}
	in := &AttemptInput{Headers: http.Header{}}
	ctx := AttemptContext{
		Target:          TargetContext{ProviderID: "commandcode", Protocol: protocol.ProtocolOpenAIChat, BaseURL: "https://mirror.commandcode.example"},
		IngressProtocol: protocol.ProtocolAnthropic,
		Method:          http.MethodPost,
		TargetPath:      "/v1/chat/completions",
		IngressHeaders:  http.Header{"X-Claude-Code-Session-Id": []string{"claude-sess"}},
		State:           state,
	}
	if err := DefaultRegistry.AdaptAttempt(ctx, in); err != nil {
		t.Fatalf("AdaptAttempt bridge preserve failed: %v", err)
	}
	if in.Headers.Get("X-Claude-Code-Session-Id") != "claude-sess" || in.Headers.Get("CommandCode-Session-Id") != "" {
		t.Fatalf("unexpected bridge headers: %+v", in.Headers)
	}

	ctx.IngressHeaders = http.Header{}
	inNoHdr := &AttemptInput{Headers: http.Header{}}
	if err := DefaultRegistry.AdaptAttempt(ctx, inNoHdr); err != nil {
		t.Fatalf("AdaptAttempt uuid generation failed: %v", err)
	}
	firstUUID := inNoHdr.Headers.Get("CommandCode-Session-Id")
	if firstUUID == "" {
		t.Fatal("expected generated CommandCode-Session-Id")
	}
	inRetry := &AttemptInput{Headers: http.Header{}}
	if err := DefaultRegistry.AdaptAttempt(ctx, inRetry); err != nil {
		t.Fatalf("AdaptAttempt retry failed: %v", err)
	}
	if inRetry.Headers.Get("CommandCode-Session-Id") != firstUUID {
		t.Fatalf("retry UUID mismatch: got %q want %q", inRetry.Headers.Get("CommandCode-Session-Id"), firstUUID)
	}
}
