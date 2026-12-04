package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/lidessen/crabbro/pkg/api"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCatalog(t *testing.T) {
	ids := []string{"openai", "anthropic", "google", "deepseek", "vercel", "zcode", "minimax-cn", "kimi-code-cn", "xiaomi", "opencode-go", "zenmux", "commandcode", "typesafe"}
	if len(List()) != len(ids) {
		t.Fatalf("unexpected catalog size")
	}
	for _, id := range ids {
		p, ok := Lookup(id)
		if !ok || p.ID != id || p.DisplayName == "" || len(p.SupportedAuth) == 0 {
			t.Fatalf("missing provider %s: %+v", id, p)
		}
	}
	p, _ := Lookup("openai")
	methods := map[AuthKind]bool{}
	for _, method := range p.SupportedAuth {
		methods[method.Kind] = true
	}
	if !methods[APIKey] || !methods[OAuthSIWC] {
		t.Fatal("OpenAI methods missing")
	}
	p.SupportedAuth[0].Kind = "changed"
	again, _ := Lookup("openai")
	if again.SupportedAuth[0].Kind == "changed" {
		t.Fatal("catalog was mutated")
	}
	if _, ok := Lookup("unknown"); ok {
		t.Fatal("unknown provider found")
	}
}

func TestRegistryPluginLifecycle(t *testing.T) {
	r := NewRegistry()
	p := ProviderSpec{ID: "example", DisplayName: "Example", DefaultEndpoints: []string{"openai-chat"}, DefaultModels: []string{"one"}, SupportedAuth: []AuthMethodSpec{{Kind: "plugin-oauth"}}}
	if err := r.RegisterPluginProvider("plugin-a", p); err != nil {
		t.Fatal(err)
	}
	p.DefaultModels[0] = "mutated"
	got, ok := r.Lookup("example")
	if !ok || got.DefaultModels[0] != "one" || got.SupportedAuth[0].Kind != "plugin-oauth" {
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
	good := ProviderSpec{ID: "valid", DisplayName: "Valid", SupportedAuth: []AuthMethodSpec{{Kind: "plugin-token"}}}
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
	if err := r.RegisterPluginProvider("p", ProviderSpec{ID: "sample", DisplayName: "X", SupportedAuth: []AuthMethodSpec{{APIKey}}}); err == nil {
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
