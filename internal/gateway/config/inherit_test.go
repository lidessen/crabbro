package config

import (
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/lidessen/crabbro/internal/gateway/protocol"
	"github.com/lidessen/crabbro/internal/gateway/provider"
	"github.com/lidessen/crabbro/internal/transform"
)

func testBoolPtr(v bool) *bool          { return &v }
func testFloat64Ptr(v float64) *float64 { return &v }
func testStringPtr(v string) *string    { return &v }

func newRichTestRegistry() *provider.Registry {
	reg := provider.NewEmptyRegistry()
	_ = reg.RegisterModule(provider.SpecModule{ProviderSpec: provider.ProviderSpec{
		ID:          "acme",
		DisplayName: "Acme AI",
		Endpoints: map[string]provider.EndpointDefault{
			protocol.ProtocolAnthropic: {
				BaseURL:    "https://acme.example.com/anthropic",
				AuthHeader: "X-Acme-Key",
				AuthPrefix: "Acme ",
				APIVersion: "2024-01-01",
				Headers: map[string]string{
					"X-Vendor":  "acme",
					"X-Drop-Me": "yes",
					"X-Case":    "upper",
				},
				RequestTransform: transform.Spec{
					StripHeaders:     []string{"x-strip-prov"},
					SetHeaders:       map[string]string{"X-Req-Prov": "1", "X-Shared": "prov"},
					Path:             testStringPtr("/prov/messages"),
					PathPrefix:       testStringPtr("/v1"),
					Query:            map[string]*string{"keep": testStringPtr("1"), "override": testStringPtr("old")},
					DropBodyFields:   []string{"prov_drop"},
					RenameBodyFields: map[string]string{"old_a": "new_a", "shared": "prov_dst"},
					BodyRewrites:     []transform.JSONRewriteSpec{{Select: "$.items[*]", Set: map[string]any{"x": 1}}},
					SetBodyFields:    map[string]any{"prov_field": "p", "nested": map[string]any{"a": 1, "b": 2}},
				},
				ResponseTransform: transform.ResponseSpec{
					StripHeaders:     []string{"x-resp-prov"},
					SetHeaders:       map[string]string{"X-Resp": "prov"},
					UnwrapPath:       "data",
					DropBodyFields:   []string{"resp_drop"},
					RenameBodyFields: map[string]string{"r_old": "r_new"},
					SetBodyFields:    map[string]any{"r_prov": true},
				},
			},
			protocol.ProtocolOpenAIChat: {
				BaseURL: "https://acme.example.com/openai",
			},
		},
		Models: map[string]provider.ModelDefault{
			"acme-pro": {
				Endpoints:       []string{protocol.ProtocolAnthropic, protocol.ProtocolOpenAIChat},
				Tier:            TierFrontier,
				CodingScore:     testFloat64Ptr(0.92),
				ContextWindow:   200000,
				MaxOutputTokens: 32768,
				CacheTTL:        "10m",
				Capabilities: provider.CapabilitiesPatch{
					Tools:            testBoolPtr(true),
					CountTokens:      testBoolPtr(false),
					WebSearch:        testBoolPtr(true),
					Vision:           testBoolPtr(false),
					Thinking:         testBoolPtr(true),
					StructuredOutput: testBoolPtr(true),
					PromptCache:      testBoolPtr(true),
				},
				ExtraBody: map[string]any{
					"temperature": 0.3,
					"drop_key":    "gone",
					"thinking":    map[string]any{"type": "enabled", "budget_tokens": 1024},
				},
				RequestTransform: transform.Spec{
					StripHeaders:   []string{"x-model-prov"},
					SetHeaders:     map[string]string{"X-Model": "prov"},
					Path:           testStringPtr("/model/path"),
					Query:          map[string]*string{"m": testStringPtr("1")},
					DropBodyFields: []string{"m_drop"},
					SetBodyFields:  map[string]any{"m_keep": 1, "m_obj": map[string]any{"x": 1}},
				},
				ResponseTransform: transform.ResponseSpec{
					StripHeaders: []string{"x-mresp-prov"},
					UnwrapPath:   "result",
				},
			},
			"acme-open": {
				Tier: TierFast,
			},
		},
	}})
	_ = reg.RegisterModule(provider.SpecModule{ProviderSpec: provider.ProviderSpec{
		ID:          "empty-ep",
		DisplayName: "No Default Endpoints",
	}})
	_ = reg.RegisterModule(provider.SpecModule{ProviderSpec: provider.ProviderSpec{
		ID:          "openai",
		DisplayName: "OpenAI",
		Endpoints: map[string]provider.EndpointDefault{
			protocol.ProtocolOpenAIChat:      {BaseURL: "https://api.openai.com/v1"},
			protocol.ProtocolOpenAIResponses: {BaseURL: "https://api.openai.com/v1"},
		},
	}})
	return reg
}

func TestMinimalDeclarativePlansBuiltins(t *testing.T) {
	// Zcode plan omitting endpoints and baseUrl, using list-form models (including legacy, merged, and uncataloged models).
	zcodeYAML := `version: 1
id: my-zcode
provider: zcode
credential: zcode_key
models: [glm-4.7, glm-5.4, uncataloged-zcode]
`
	p, diags := ValidatePlanBytes("my-zcode.yaml", "my-zcode", []byte(zcodeYAML))
	if len(diags) != 0 {
		t.Fatalf("unexpected diagnostics: %+v", diags)
	}
	if len(p.Endpoints) != 2 ||
		p.Endpoints[ProtocolAnthropic] == nil || p.Endpoints[ProtocolAnthropic].BaseURL != "https://open.bigmodel.cn/api/anthropic" ||
		p.Endpoints[ProtocolAnthropic].APIVersion != "2023-06-01" ||
		p.Endpoints[ProtocolOpenAIChat] == nil || p.Endpoints[ProtocolOpenAIChat].BaseURL != "https://open.bigmodel.cn/api/coding/paas/v4" {
		t.Fatalf("unexpected materialized endpoints: %+v", p.Endpoints)
	}
	glm47 := p.Models["glm-4.7"]
	if glm47 == nil || glm47.Tier != TierStrong || glm47.EffectiveCodingScore() != 0.85 ||
		glm47.ContextWindow != 200000 || glm47.MaxOutputTokens != 16384 ||
		!glm47.Capabilities.Tools || glm47.Capabilities.Vision || !glm47.Capabilities.Thinking ||
		!glm47.Capabilities.StructuredOutput || !glm47.AllowsPromptCache() ||
		!slices.Equal(glm47.Endpoints, []string{ProtocolAnthropic, ProtocolOpenAIChat}) {
		t.Fatalf("unexpected materialized glm-4.7: %+v", glm47)
	}
	glm54 := p.Models["glm-5.4"]
	if glm54 == nil || len(glm54.Endpoints) != 0 || glm54.Tier != TierFrontier ||
		glm54.EffectiveCodingScore() != 0.89 || glm54.ContextWindow != 200000 || glm54.MaxOutputTokens != 16384 ||
		!glm54.Capabilities.Tools || !glm54.Capabilities.Vision || !glm54.Capabilities.Thinking ||
		!glm54.Capabilities.StructuredOutput || !glm54.AllowsPromptCache() {
		t.Fatalf("unexpected materialized glm-5.4: %+v", glm54)
	}
	uncat := p.Models["uncataloged-zcode"]
	if uncat == nil || len(uncat.Endpoints) != 0 || uncat.Capabilities != (Capabilities{}) {
		t.Fatalf("unexpected materialized uncataloged-zcode: %+v", uncat)
	}

	// OpenAI SIWC minimal plan omitting endpoints filters to openai-responses.
	siwcYAML := `version: 1
id: my-siwc
provider: openai
siwc:
  sessionRef: sess_ref
  hostIdRef: host_ref
models: [gpt-5]
`
	sp, diags := ValidatePlanBytes("my-siwc.yaml", "my-siwc", []byte(siwcYAML))
	if len(diags) != 0 {
		t.Fatalf("unexpected SIWC diagnostics: %+v", diags)
	}
	if len(sp.Endpoints) != 1 || sp.Endpoints[ProtocolOpenAIResponses] == nil ||
		sp.Endpoints[ProtocolOpenAIResponses].BaseURL != "https://api.openai.com/v1" {
		t.Fatalf("expected SIWC endpoints filtered to openai-responses, got %+v", sp.Endpoints)
	}
	if sp.Models["gpt-5"] == nil || sp.Models["gpt-5"].Capabilities != (Capabilities{}) {
		t.Fatalf("uncataloged SIWC model should remain zero-capabilities: %+v", sp.Models["gpt-5"])
	}
}

func TestMinimalDeclarativePlansAllBuiltinsMaterialize(t *testing.T) {
	wantUA := map[string]string{"User-Agent": "crabbro-gateway/1.0"}
	wantOCHeaders := map[string]string{
		"User-Agent":         "opencode/latest/2.2.5/cli",
		"x-opencode-client":  "cli",
		"x-opencode-project": "0123456789abcdef0123456789abcdef01234567",
		"x-opencode-session": "ses_crabbro_workcells_main",
		"x-session-id":       "ses_crabbro_workcells_main",
		"x-session-affinity": "ses_crabbro_workcells_main",
	}

	cases := []struct {
		provider      string
		modelsYAML    string
		wantEndpoints map[string]string
		wantHeaders   map[string]map[string]string
		check         func(*testing.T, *Plan)
	}{
		{
			provider:   "commandcode",
			modelsYAML: `[glm-5.4, deepseek-v4.1-flash, zai-org/GLM-5.4, claude-sonnet-5-5]`,
			wantEndpoints: map[string]string{
				ProtocolAnthropic:       "https://api.commandcode.ai/provider",
				ProtocolOpenAIChat:      "https://api.commandcode.ai/provider/v1",
				ProtocolOpenAIResponses: "https://api.commandcode.ai/provider/v1",
			},
			wantHeaders: map[string]map[string]string{
				ProtocolAnthropic:       wantUA,
				ProtocolOpenAIChat:      wantUA,
				ProtocolOpenAIResponses: wantUA,
			},
			check: func(t *testing.T, p *Plan) {
				if p.Models["glm-5.4"].Capabilities != (Capabilities{}) || p.Models["deepseek-v4.1-flash"].Capabilities != (Capabilities{}) {
					t.Fatal("legacy commandcode models altered unexpectedly")
				}
				glm := p.Models["zai-org/GLM-5.4"]
				if !slices.Equal(glm.Endpoints, []string{ProtocolOpenAIChat, ProtocolOpenAIResponses}) ||
					glm.Tier != TierFrontier || glm.EffectiveCodingScore() != 0.9 || glm.ContextWindow != 200000 || glm.MaxOutputTokens != 32768 {
					t.Fatalf("unexpected materialized commandcode zai-org/GLM-5.4: %+v", glm)
				}
				sonnet := p.Models["claude-sonnet-5-5"]
				if !slices.Equal(sonnet.Endpoints, []string{ProtocolAnthropic}) || sonnet.MaxOutputTokens != 64000 || sonnet.EffectiveCodingScore() != 0.93 {
					t.Fatalf("unexpected materialized commandcode claude-sonnet-5-5: %+v", sonnet)
				}
			},
		},
		{
			provider:   "deepseek",
			modelsYAML: `[deepseek-flash]`,
			wantEndpoints: map[string]string{
				ProtocolAnthropic:       "https://api.deepseek.com/anthropic",
				ProtocolOpenAIChat:      "https://api.deepseek.com/v1",
				ProtocolOpenAIResponses: "https://api.deepseek.com/v1",
			},
			check: func(t *testing.T, p *Plan) {
				m := p.Models["deepseek-flash"]
				if m.Tier != TierStrong || m.EffectiveCodingScore() != 0.88 || m.ContextWindow != 1048576 || !m.Capabilities.Thinking || !m.AllowsPromptCache() {
					t.Fatalf("unexpected deepseek-flash: %+v", m)
				}
			},
		},
		{
			provider:   "google",
			modelsYAML: `[gemini-decision-2, gemini-decision-1, gemini-2.5-flash, gemini-3.5-flash]`,
			wantEndpoints: map[string]string{
				ProtocolGemini:          "https://generativelanguage.googleapis.com/v1beta",
				ProtocolGeminiDecisions: "https://generativelanguage.googleapis.com/v1beta",
			},
			check: func(t *testing.T, p *Plan) {
				d := p.Models["gemini-decision-2"]
				if d.Tier != TierFast || d.ContextWindow != 262144 || d.CodingScore != nil || !d.Capabilities.StructuredOutput || !d.Capabilities.Vision || d.Capabilities.Tools {
					t.Fatalf("unexpected gemini-decision-2: %+v", d)
				}
				f := p.Models["gemini-3.5-flash"]
				if f.Tier != TierFast || f.EffectiveCodingScore() != 0.72 || f.ContextWindow != 1000000 || !f.Capabilities.Tools {
					t.Fatalf("unexpected gemini-3.5-flash: %+v", f)
				}
			},
		},
		{
			provider:   "kimi-code-cn",
			modelsYAML: `[kimi-k2.5, k3.1-pro, kimi-for-coding]`,
			wantEndpoints: map[string]string{
				ProtocolAnthropic:  "https://api.kimi.com/coding",
				ProtocolOpenAIChat: "https://api.kimi.com/coding/v1",
			},
			check: func(t *testing.T, p *Plan) {
				if !slices.Equal(p.Models["kimi-k2.5"].Endpoints, []string{ProtocolAnthropic}) {
					t.Fatalf("legacy kimi-k2.5 endpoints lost: %+v", p.Models["kimi-k2.5"])
				}
				k31 := p.Models["k3.1-pro"]
				if k31.Tier != TierStrong || k31.EffectiveCodingScore() != 0.89 || k31.ContextWindow != 1000000 || k31.MaxOutputTokens != 16384 {
					t.Fatalf("unexpected k3.1-pro: %+v", k31)
				}
			},
		},
		{
			provider:   "minimax-cn",
			modelsYAML: `[MiniMax-M4, DeepSeek-Flash]`,
			wantEndpoints: map[string]string{
				ProtocolAnthropic:  "https://api.minimaxi.com/anthropic",
				ProtocolOpenAIChat: "https://api.minimaxi.com/v1",
			},
			check: func(t *testing.T, p *Plan) {
				m4 := p.Models["MiniMax-M4"]
				if m4.Tier != TierFrontier || m4.EffectiveCodingScore() != 0.91 || m4.ContextWindow != 1000000 || m4.MaxOutputTokens != 32768 {
					t.Fatalf("unexpected MiniMax-M4: %+v", m4)
				}
			},
		},
		{
			provider:   "openai",
			modelsYAML: `[gpt-6-luna, gpt-6.1-terra]`,
			wantEndpoints: map[string]string{
				ProtocolOpenAIChat:      "https://api.openai.com/v1",
				ProtocolOpenAIResponses: "https://api.openai.com/v1",
				ProtocolOpenAIDecisions: "https://api.openai.com/v1",
			},
			check: func(t *testing.T, p *Plan) {
				luna := p.Models["gpt-6-luna"]
				if !slices.Equal(luna.Endpoints, []string{ProtocolOpenAIDecisions}) || luna.Tier != TierFast || luna.EffectiveCodingScore() != 0.8 || luna.ContextWindow != 272000 || luna.MaxOutputTokens != 16384 {
					t.Fatalf("unexpected gpt-6-luna: %+v", luna)
				}
				terra := p.Models["gpt-6.1-terra"]
				if !slices.Equal(terra.Endpoints, []string{ProtocolOpenAIResponses}) || terra.Tier != TierStrong || terra.EffectiveCodingScore() != 0.89 || terra.MaxOutputTokens != 32768 {
					t.Fatalf("unexpected gpt-6.1-terra: %+v", terra)
				}
			},
		},
		{
			provider:   "opencode-go",
			modelsYAML: `[glm-5.4, kimi-k3.1-pro, minimax-m4, qwen4-max, deepseek-v4.1-flash, glm-5.3-flash, mimo-v2.6-flash]`,
			wantEndpoints: map[string]string{
				ProtocolAnthropic:       "https://opencode.ai/inference/go/anthropic",
				ProtocolOpenAIChat:      "https://opencode.ai/inference/go/openai/v1",
				ProtocolOpenAIResponses: "https://opencode.ai/inference/go/openai/v1",
				ProtocolGemini:          "https://opencode.ai/inference/go/google/v1beta",
			},
			wantHeaders: map[string]map[string]string{
				ProtocolAnthropic:       wantOCHeaders,
				ProtocolOpenAIChat:      wantOCHeaders,
				ProtocolOpenAIResponses: wantOCHeaders,
				ProtocolGemini:          wantOCHeaders,
			},
			check: func(t *testing.T, p *Plan) {
				if p.Models["glm-5.4"].MaxOutputTokens != 32768 || p.Models["mimo-v2.6-flash"].EffectiveCodingScore() != 0.82 {
					t.Fatalf("unexpected opencode-go models: %+v", p.Models)
				}
			},
		},
		{
			provider:   "typesafe",
			modelsYAML: `[jev-latest]`,
			wantEndpoints: map[string]string{
				ProtocolTypeSafeJev: "https://api.typesafe.ai/v1",
			},
			check: func(t *testing.T, p *Plan) {
				jev := p.Models["jev-latest"]
				if !slices.Equal(jev.Endpoints, []string{ProtocolTypeSafeJev}) || jev.ContextWindow != 65536 || !jev.Capabilities.StructuredOutput {
					t.Fatalf("unexpected jev-latest: %+v", jev)
				}
			},
		},
		{
			provider:   "vercel",
			modelsYAML: `[deepseek/deepseek-v4.1-flash, moonshotai/kimi-k3.1-pro, zai/glm-5.4, zai/glm-5.3-flash]`,
			wantEndpoints: map[string]string{
				ProtocolAnthropic:       "https://ai-gateway.vercel.sh",
				ProtocolOpenAIChat:      "https://ai-gateway.vercel.sh/v1",
				ProtocolOpenAIResponses: "https://ai-gateway.vercel.sh/v1",
			},
			wantHeaders: map[string]map[string]string{
				ProtocolAnthropic:       wantUA,
				ProtocolOpenAIChat:      wantUA,
				ProtocolOpenAIResponses: wantUA,
			},
			check: func(t *testing.T, p *Plan) {
				if p.Models["zai/glm-5.4"].MaxOutputTokens != 16384 || p.Models["zai/glm-5.3-flash"].EffectiveCodingScore() != 0.87 {
					t.Fatalf("unexpected vercel models: %+v", p.Models)
				}
			},
		},
		{
			provider:   "xiaomi",
			modelsYAML: `[mimo-v2.6-flash, mimo-v2.6-pro]`,
			wantEndpoints: map[string]string{
				ProtocolAnthropic:       "https://token-plan-cn.xiaomimimo.com/anthropic",
				ProtocolOpenAIChat:      "https://token-plan-cn.xiaomimimo.com/v1",
				ProtocolOpenAIResponses: "https://token-plan-cn.xiaomimimo.com/v1",
			},
			check: func(t *testing.T, p *Plan) {
				if p.Models["mimo-v2.6-pro"].EffectiveCodingScore() != 0.86 || p.Models["mimo-v2.6-flash"].ContextWindow != 256000 {
					t.Fatalf("unexpected xiaomi models: %+v", p.Models)
				}
			},
		},
		{
			provider:   "zcode",
			modelsYAML: `[glm-4.7, glm-5.4, glm-5.3-flash]`,
			wantEndpoints: map[string]string{
				ProtocolAnthropic:  "https://open.bigmodel.cn/api/anthropic",
				ProtocolOpenAIChat: "https://open.bigmodel.cn/api/coding/paas/v4",
			},
			check: func(t *testing.T, p *Plan) {
				if p.Models["glm-5.3-flash"].EffectiveCodingScore() != 0.87 || p.Models["glm-5.4"].Tier != TierFrontier || p.Models["glm-4.7"].EffectiveCodingScore() != 0.85 {
					t.Fatalf("unexpected zcode models: %+v", p.Models)
				}
			},
		},
		{
			provider:   "zenmux",
			modelsYAML: `[deepseek-v4.1-flash, z-ai/glm-5.4, minimax/minimax-m4-highspeed, deepseek/deepseek-v4.1-flash]`,
			wantEndpoints: map[string]string{
				ProtocolAnthropic:  "https://zenmux.ai/api/anthropic",
				ProtocolOpenAIChat: "https://zenmux.ai/api/v1",
			},
			wantHeaders: map[string]map[string]string{
				ProtocolAnthropic:  wantUA,
				ProtocolOpenAIChat: wantUA,
			},
			check: func(t *testing.T, p *Plan) {
				if p.Models["deepseek-v4.1-flash"].Capabilities != (Capabilities{}) {
					t.Fatal("legacy zenmux deepseek-v4.1-flash altered unexpectedly")
				}
				glm := p.Models["z-ai/glm-5.4"]
				if !slices.Equal(glm.Endpoints, []string{ProtocolOpenAIChat}) || glm.MaxOutputTokens != 32768 {
					t.Fatalf("unexpected zenmux z-ai/glm-5.4: %+v", glm)
				}
				mm := p.Models["minimax/minimax-m4-highspeed"]
				if !slices.Equal(mm.Endpoints, []string{ProtocolOpenAIChat}) || mm.EffectiveCodingScore() != 0.91 || mm.ContextWindow != 1000000 {
					t.Fatalf("unexpected zenmux minimax-m4-highspeed: %+v", mm)
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.provider, func(t *testing.T) {
			planID := "min-" + tc.provider
			y := "version: 1\nid: " + planID + "\nprovider: " + tc.provider + "\ncredential: " + tc.provider + "_key\nmodels: " + tc.modelsYAML + "\n"
			p, diags := ValidatePlanBytes(planID+".yaml", planID, []byte(y))
			if len(diags) != 0 {
				t.Fatalf("unexpected diagnostics: %+v", diags)
			}
			if len(p.Endpoints) != len(tc.wantEndpoints) {
				t.Fatalf("endpoint count = %d, want %d (%+v)", len(p.Endpoints), len(tc.wantEndpoints), p.Endpoints)
			}
			for proto, wantURL := range tc.wantEndpoints {
				ep := p.Endpoints[proto]
				if ep == nil || ep.BaseURL != wantURL {
					t.Fatalf("endpoint %s = %+v, want baseUrl %q", proto, ep, wantURL)
				}
				if wantHdr := tc.wantHeaders[proto]; wantHdr != nil && !reflect.DeepEqual(ep.Headers, wantHdr) {
					t.Fatalf("endpoint %s headers = %+v, want %+v", proto, ep.Headers, wantHdr)
				}
			}
			if tc.check != nil {
				tc.check(t, p)
			}
		})
	}
}

func TestEndpointsUserKeySetWins(t *testing.T) {
	y := `version: 1
id: zcode-anth
provider: zcode
credential: zcode_key
endpoints:
  anthropic: {}
models: [glm-4.7]
`
	p, diags := ValidatePlanBytes("zcode-anth.yaml", "zcode-anth", []byte(y))
	if len(diags) != 0 {
		t.Fatalf("unexpected diagnostics: %+v", diags)
	}
	if len(p.Endpoints) != 1 || p.Endpoints[ProtocolAnthropic] == nil || p.Endpoints[ProtocolOpenAIChat] != nil {
		t.Fatalf("user key-set must win without adding openai-chat: %+v", p.Endpoints)
	}
	if p.Endpoints[ProtocolAnthropic].BaseURL != "https://open.bigmodel.cn/api/anthropic" {
		t.Fatalf("expected inherited baseUrl, got %q", p.Endpoints[ProtocolAnthropic].BaseURL)
	}
	if !slices.Equal(p.Models["glm-4.7"].Endpoints, []string{ProtocolAnthropic}) {
		t.Fatalf("expected glm-4.7 endpoints intersected to [anthropic], got %v", p.Models["glm-4.7"].Endpoints)
	}
}

func TestDeepMergeMatrixPresenceAware(t *testing.T) {
	reg := newRichTestRegistry()
	y := `version: 1
id: acme-plan
provider: acme
credential: acme_key
endpoints:
  anthropic:
    authPrefix: ""
    headers:
      X-Drop-Me: null
      x-case: null
      X-User: added
    requestTransform:
      stripHeaders: []
      setHeaders:
        X-Shared: user
        X-Req-User: "2"
      path: ""
      query:
        override: null
        added: "3"
      dropBodyFields: [user_drop]
      renameBodyFields:
        shared: user_dst
        extra_old: extra_new
      bodyRewrites: []
      setBodyFields:
        nested:
          only_user: true
        user_field: u
    responseTransform:
      stripHeaders: []
      extractField: payload
      setBodyFields:
        r_user: 1
models: [acme-pro, acme-uncataloged]
modelOverrides:
  acme-pro:
    endpoints: []
    tier: strong
    codingScore: 0
    capabilities:
      tools: false
      countTokens: true
      vision: true
      promptCache: false
    extraBody:
      drop_key: null
      thinking:
        type: disabled
      added_extra: true
    requestTransform:
      stripHeaders: [x-user-model]
      setHeaders:
        X-Model-User: yes
      pathPrefix: ""
      query:
        m: null
      dropBodyFields: []
      setBodyFields:
        m_obj:
          y: 2
    responseTransform:
      extractField: inner
`
	p, diags := ValidatePlanBytesWithRegistry("acme-plan.yaml", "acme-plan", []byte(y), reg)
	if len(diags) != 0 {
		t.Fatalf("unexpected diagnostics: %+v", diags)
	}

	ep := p.Endpoints[ProtocolAnthropic]
	if ep == nil {
		t.Fatal("missing anthropic endpoint")
	}
	if ep.BaseURL != "https://acme.example.com/anthropic" || ep.AuthHeader != "X-Acme-Key" || ep.AuthPrefix != "" || ep.APIVersion != "2024-01-01" {
		t.Fatalf("unexpected scalar merge on endpoint: %+v", ep)
	}
	wantHeaders := map[string]string{"X-Vendor": "acme", "X-User": "added"}
	if !reflect.DeepEqual(ep.Headers, wantHeaders) {
		t.Fatalf("headers = %+v, want %+v", ep.Headers, wantHeaders)
	}
	if len(ep.RequestTransform.StripHeaders) != 0 {
		t.Fatalf("stripHeaders should be cleared by [], got %v", ep.RequestTransform.StripHeaders)
	}
	wantReqHeaders := map[string]string{"X-Req-Prov": "1", "X-Shared": "user", "X-Req-User": "2"}
	if !reflect.DeepEqual(ep.RequestTransform.SetHeaders, wantReqHeaders) {
		t.Fatalf("setHeaders = %+v, want %+v", ep.RequestTransform.SetHeaders, wantReqHeaders)
	}
	if ep.RequestTransform.Path == nil || *ep.RequestTransform.Path != "" {
		t.Fatalf("expected explicit empty path override, got %v", ep.RequestTransform.Path)
	}
	if ep.RequestTransform.PathPrefix == nil || *ep.RequestTransform.PathPrefix != "/v1" {
		t.Fatalf("expected inherited pathPrefix /v1, got %v", ep.RequestTransform.PathPrefix)
	}
	// Verify Query null semantics: keep="1", override=nil (strips incoming param), added="3".
	if len(ep.RequestTransform.Query) != 3 ||
		ep.RequestTransform.Query["keep"] == nil || *ep.RequestTransform.Query["keep"] != "1" ||
		ep.RequestTransform.Query["override"] != nil ||
		ep.RequestTransform.Query["added"] == nil || *ep.RequestTransform.Query["added"] != "3" {
		t.Fatalf("unexpected merged query: %+v", ep.RequestTransform.Query)
	}
	// Verify transform.Apply strips incoming "override" query param using the materialized nil entry.
	u, _ := url.Parse("https://acme.example.com/v1/messages?override=client&stay=ok")
	outU, _, _, err := transform.Apply(u, http.Header{}, []byte(`{"a":1}`), ep.RequestTransform, ep.AuthHeader)
	if err != nil {
		t.Fatalf("transform.Apply failed: %v", err)
	}
	if outU.Query().Has("override") || outU.Query().Get("keep") != "1" || outU.Query().Get("added") != "3" || outU.Query().Get("stay") != "ok" {
		t.Fatalf("query null runtime semantics failed: %s", outU.RawQuery)
	}

	if !slices.Equal(ep.RequestTransform.DropBodyFields, []string{"user_drop"}) {
		t.Fatalf("dropBodyFields must replace wholesale: %v", ep.RequestTransform.DropBodyFields)
	}
	wantRename := map[string]string{"old_a": "new_a", "shared": "user_dst", "extra_old": "extra_new"}
	if !reflect.DeepEqual(ep.RequestTransform.RenameBodyFields, wantRename) {
		t.Fatalf("renameBodyFields = %+v, want %+v", ep.RequestTransform.RenameBodyFields, wantRename)
	}
	if len(ep.RequestTransform.BodyRewrites) != 0 {
		t.Fatalf("bodyRewrites should be cleared by [], got %+v", ep.RequestTransform.BodyRewrites)
	}
	wantSetBody := map[string]any{
		"prov_field": "p",
		"nested":     map[string]any{"only_user": true},
		"user_field": "u",
	}
	if !reflect.DeepEqual(ep.RequestTransform.SetBodyFields, wantSetBody) {
		t.Fatalf("setBodyFields = %+v, want %+v", ep.RequestTransform.SetBodyFields, wantSetBody)
	}
	if ep.ResponseTransform.ExtractField != "payload" || ep.ResponseTransform.UnwrapPath != "" {
		t.Fatalf("extractField override should clear inherited unwrapPath: %+v", ep.ResponseTransform)
	}
	if len(ep.ResponseTransform.StripHeaders) != 0 {
		t.Fatalf("response stripHeaders should be cleared: %v", ep.ResponseTransform.StripHeaders)
	}

	ms := p.Models["acme-pro"]
	if ms == nil {
		t.Fatal("missing acme-pro")
	}
	if len(ms.Endpoints) != 0 {
		t.Fatalf("explicit endpoints: [] must clear catalog restriction, got %v", ms.Endpoints)
	}
	if ms.Tier != TierStrong || ms.CodingScore == nil || *ms.CodingScore != 0 || ms.EffectiveCodingScore() != 0 {
		t.Fatalf("codingScore 0 override failed: tier=%q score=%v", ms.Tier, ms.CodingScore)
	}
	if ms.ContextWindow != 200000 || ms.MaxOutputTokens != 32768 || ms.CacheTTL != "10m" {
		t.Fatalf("inherited numeric/duration scalars wrong: %+v", ms)
	}
	if ms.Capabilities.Tools {
		t.Fatal("explicit capabilities.tools: false must disable provider true")
	}
	if !ms.Capabilities.Vision || !ms.Capabilities.Thinking || !ms.Capabilities.StructuredOutput || !ms.Capabilities.WebSearch {
		t.Fatalf("unexpected capabilities merge: %+v", ms.Capabilities)
	}
	if ms.Capabilities.CountTokens == nil || !*ms.Capabilities.CountTokens || ms.AllowsCountTokens() != true {
		t.Fatalf("countTokens override to true failed: %v", ms.Capabilities.CountTokens)
	}
	if ms.Capabilities.PromptCache == nil || *ms.Capabilities.PromptCache || ms.AllowsPromptCache() != false {
		t.Fatalf("promptCache override to false failed: %v", ms.Capabilities.PromptCache)
	}
	wantExtra := map[string]any{
		"temperature": 0.3,
		"thinking":    map[string]any{"type": "disabled"},
		"added_extra": true,
	}
	if !reflect.DeepEqual(ms.ExtraBody, wantExtra) {
		t.Fatalf("extraBody = %+v, want %+v", ms.ExtraBody, wantExtra)
	}
	if !slices.Equal(ms.RequestTransform.StripHeaders, []string{"x-user-model"}) ||
		ms.RequestTransform.PathPrefix == nil || *ms.RequestTransform.PathPrefix != "" ||
		len(ms.RequestTransform.DropBodyFields) != 0 ||
		ms.RequestTransform.Query["m"] != nil {
		t.Fatalf("unexpected model requestTransform merge: %+v", ms.RequestTransform)
	}
	if ms.ResponseTransform.ExtractField != "inner" || ms.ResponseTransform.UnwrapPath != "" ||
		!slices.Equal(ms.ResponseTransform.StripHeaders, []string{"x-mresp-prov"}) {
		t.Fatalf("unexpected model responseTransform merge: %+v", ms.ResponseTransform)
	}

	uncat := p.Models["acme-uncataloged"]
	if uncat == nil || uncat.Capabilities != (Capabilities{}) || len(uncat.Endpoints) != 0 {
		t.Fatalf("uncataloged model should materialize zero capabilities and all endpoints: %+v", uncat)
	}
}

func TestValidationRejectionsAndEdgeCases(t *testing.T) {
	reg := newRichTestRegistry()

	cases := []struct {
		name     string
		yaml     string
		wantPath string
	}{
		{
			name: "unknown provider fails hard without matcher fallback",
			yaml: `version: 1
id: zcode
provider: nonexistent
credential: key
models: [glm-4.7]
`,
			wantPath: "$.provider",
		},
		{
			name: "omitted endpoints without provider",
			yaml: `version: 1
id: no-ep
credential: key
models: [m1]
`,
			wantPath: "$.endpoints",
		},
		{
			name: "omitted endpoints with provider lacking defaults",
			yaml: `version: 1
id: empty-ep-plan
provider: empty-ep
credential: key
models: [m1]
`,
			wantPath: "$.endpoints",
		},
		{
			name: "omitted baseUrl without catalog default",
			yaml: `version: 1
id: missing-base
provider: acme
credential: key
endpoints:
  gemini: {}
models: [m1]
`,
			wantPath: "$.endpoints.gemini.baseUrl",
		},
		{
			name: "empty intersection of cataloged model endpoints with plan endpoints",
			yaml: `version: 1
id: bad-inter
provider: acme
credential: key
endpoints:
  gemini:
    baseUrl: https://generativelanguage.googleapis.com
models: [acme-pro]
`,
			wantPath: "$.models.acme-pro.endpoints",
		},
		{
			name: "modelOverrides alongside map models",
			yaml: `version: 1
id: both-forms
provider: acme
credential: key
models:
  acme-pro: {}
modelOverrides:
  acme-pro:
    tier: fast
`,
			wantPath: "$.modelOverrides",
		},
		{
			name: "modelOverrides referencing model not in models list",
			yaml: `version: 1
id: unref-override
provider: acme
credential: key
models: [acme-pro]
modelOverrides:
  typo-model:
    tier: fast
`,
			wantPath: "$.modelOverrides.typo-model",
		},
		{
			name: "duplicate entries in models list",
			yaml: `version: 1
id: dup-list
provider: acme
credential: key
models: [acme-pro, acme-pro]
`,
			wantPath: "$.models",
		},
		{
			name: "inherited authHeader blocks setHeaders on model transform",
			yaml: `version: 1
id: auth-header-protect
provider: acme
credential: key
endpoints:
  anthropic: {}
models: [acme-pro]
modelOverrides:
  acme-pro:
    requestTransform:
      setHeaders:
        X-Acme-Key: leak
`,
			wantPath: "$.models.acme-pro.requestTransform",
		},
		{
			name: "endpoint headers cannot set protected headers",
			yaml: `version: 1
id: ep-headers-protect
provider: acme
credential: key
endpoints:
  anthropic:
    headers:
      Authorization: Bearer bad
models: [acme-pro]
`,
			wantPath: "$.endpoints.anthropic.headers",
		},
		{
			name: "siwc with provider lacking openai-responses",
			yaml: `version: 1
id: siwc-bad-provider
provider: acme
siwc:
  sessionRef: s1
  hostIdRef: h1
models: [acme-pro]
`,
			wantPath: "$.endpoints",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, diags := ValidatePlanBytesWithRegistry("plan.yaml", "", []byte(tc.yaml), reg)
			if len(diags) == 0 {
				t.Fatalf("expected error diagnostic on %s, got none", tc.wantPath)
			}
			for _, d := range diags {
				if d.Path == tc.wantPath {
					return
				}
			}
			t.Fatalf("expected diagnostic path %s, got %+v", tc.wantPath, diags)
		})
	}
}

func TestModelEndpointsMaxItemsSevenAccepted(t *testing.T) {
	y := `version: 1
id: all-seven
credential: key
endpoints:
  openai-chat: {baseUrl: "https://example.com/1"}
  openai-responses: {baseUrl: "https://example.com/2"}
  anthropic: {baseUrl: "https://example.com/3"}
  gemini: {baseUrl: "https://example.com/4"}
  typesafe-jev: {baseUrl: "https://example.com/5"}
  openai-decisions: {baseUrl: "https://example.com/6"}
  gemini-decisions: {baseUrl: "https://example.com/7"}
models:
  omni:
    endpoints:
      - openai-chat
      - openai-responses
      - anthropic
      - gemini
      - typesafe-jev
      - openai-decisions
      - gemini-decisions
`
	p, diags := ValidatePlanBytes("all-seven.yaml", "all-seven", []byte(y))
	if len(diags) != 0 {
		t.Fatalf("expected 7 model endpoints to validate, got %+v", diags)
	}
	if len(p.Models["omni"].Endpoints) != 7 {
		t.Fatalf("expected 7 endpoints, got %d", len(p.Models["omni"].Endpoints))
	}
}

func TestNullStrippingOnStandaloneExtraBodyAndHeaders(t *testing.T) {
	y := `version: 1
id: null-strip
credential: key
endpoints:
  anthropic:
    baseUrl: https://example.com
    headers:
      X-Remove: null
      X-Keep: ok
models:
  m1:
    extraBody:
      dropped: null
      kept: 123
`
	p, diags := ValidatePlanBytes("null-strip.yaml", "null-strip", []byte(y))
	if len(diags) != 0 {
		t.Fatalf("unexpected diagnostics: %+v", diags)
	}
	if _, exists := p.Endpoints[ProtocolAnthropic].Headers["X-Remove"]; exists {
		t.Fatal("null header must be stripped")
	}
	if p.Endpoints[ProtocolAnthropic].Headers["X-Keep"] != "ok" {
		t.Fatalf("unexpected headers: %+v", p.Endpoints[ProtocolAnthropic].Headers)
	}
	if _, exists := p.Models["m1"].ExtraBody["dropped"]; exists {
		t.Fatal("null extraBody key must be stripped")
	}
	if p.Models["m1"].ExtraBody["kept"] != 123 {
		t.Fatalf("unexpected extraBody: %+v", p.Models["m1"].ExtraBody)
	}
}

func TestStoreOpenUsesDefaultRegistryAndCustomRegistryReloadPreservesLastValid(t *testing.T) {
	// 1. Default Open(dir) uses provider.DefaultRegistry and loads a minimal declarative plan.
	dir := t.TempDir()
	st := Open(dir)
	if st.Registry != provider.DefaultRegistry {
		t.Fatal("Open must default Registry to provider.DefaultRegistry")
	}
	minPlan := `version: 1
id: zcode-min
provider: zcode
credential: zcode_key
models: [glm-4.7]
`
	if err := st.Draft(KindPlan, "zcode-min", []byte(minPlan)); err != nil {
		t.Fatal(err)
	}
	if diags := st.ValidateFile(KindPlan, "zcode-min"); len(diags) != 0 {
		t.Fatalf("unexpected draft diags: %+v", diags)
	}
	if err := st.Commit(KindPlan, "zcode-min"); err != nil {
		t.Fatal(err)
	}
	routeYAML := `version: 1
id: main
family: generative
match:
  models: ["*"]
targets:
  - plan: zcode-min
    model: glm-4.7
`
	if err := st.Draft(KindRoute, "main", []byte(routeYAML)); err != nil {
		t.Fatal(err)
	}
	if err := st.Commit(KindRoute, "main"); err != nil {
		t.Fatal(err)
	}
	snap := st.Snapshot()
	if snap.Plans["zcode-min"] == nil || snap.Plans["zcode-min"].Endpoints[ProtocolAnthropic] == nil {
		t.Fatalf("expected materialized plan in snapshot: %+v", snap.Plans)
	}
	statuses, complete, err := st.Status()
	if err != nil || !complete || len(statuses) != 2 {
		t.Fatalf("unexpected status: complete=%v err=%v statuses=%+v", complete, err, statuses)
	}

	// 2. Custom registry Store preserves lastValidPlans when provider module is unregistered.
	customDir := t.TempDir()
	reg := provider.NewEmptyRegistry()
	if err := reg.RegisterPluginProvider("plugin-a", provider.ProviderSpec{
		ID:                "custom-vendor",
		DisplayName:       "Custom Vendor",
		PluginAuthMethods: []provider.AuthMethodSpec{{Kind: provider.APIKey}},
		Endpoints: map[string]provider.EndpointDefault{
			protocol.ProtocolOpenAIChat: {BaseURL: "https://custom.example.com/v1"},
		},
		Models: map[string]provider.ModelDefault{
			"custom-1": {Tier: TierFast, ContextWindow: 65536},
		},
	}); err != nil {
		t.Fatal(err)
	}
	customPlanDir := filepath.Join(customDir, "plans")
	if err := os.MkdirAll(customPlanDir, 0o700); err != nil {
		t.Fatal(err)
	}
	customPlanYAML := `version: 1
id: custom-plan
provider: custom-vendor
credential: custom_key
models: [custom-1]
`
	if err := os.WriteFile(filepath.Join(customPlanDir, "custom-plan.yaml"), []byte(customPlanYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	customStore := OpenWithRegistry(customDir, reg)
	if customStore.Snapshot().Plans["custom-plan"] == nil ||
		customStore.Snapshot().Plans["custom-plan"].Models["custom-1"].ContextWindow != 65536 {
		t.Fatalf("expected custom-plan loaded from custom registry: %+v", customStore.Snapshot().Plans)
	}

	reg.UnregisterPlugin("plugin-a")
	diags, complete := customStore.Reload()
	if complete || len(diags) == 0 || !strings.Contains(diags[0].Path, "$.provider") {
		t.Fatalf("expected $.provider diagnostic after uninstall, got complete=%v diags=%+v", complete, diags)
	}
	if customStore.Snapshot().Plans["custom-plan"] == nil {
		t.Fatal("lastValidPlans must preserve previously valid custom-plan on reload failure")
	}
}

func TestLegacyHandwrittenPlanCompatibility(t *testing.T) {
	// Existing handwritten plan with provider: zcode + explicit endpoints + offload + direct + autoReset + uncataloged model.
	legacyYAML := `version: 1
id: zcode-legacy
provider: zcode
credential: zcode_key
direct:
  enabled: true
autoReset:
  enabled: true
  scopes: [fiveHour]
limits:
  rpm: 60
  windows:
    - duration: 5h
      maxRequests: 100
offload:
  - protocol: anthropic-messages
    model: glm-4.7
endpoints:
  anthropic:
    baseUrl: https://custom-zcode-mirror.example.com/anthropic
models:
  glm-4.7:
    tier: frontier
    endpoints: []
  custom-alias:
    contextWindow: 32768
`
	p, diags := ValidatePlanBytes("zcode-legacy.yaml", "zcode-legacy", []byte(legacyYAML))
	if len(diags) != 0 {
		t.Fatalf("legacy plan failed validation: %+v", diags)
	}
	if len(p.Endpoints) != 1 || p.Endpoints[ProtocolAnthropic].BaseURL != "https://custom-zcode-mirror.example.com/anthropic" {
		t.Fatalf("explicit mirror baseUrl/key-set not preserved: %+v", p.Endpoints)
	}
	if p.Models["glm-4.7"].Tier != TierFrontier || len(p.Models["glm-4.7"].Endpoints) != 0 {
		t.Fatalf("explicit tier/endpoints=[] not honored: %+v", p.Models["glm-4.7"])
	}
	if p.Models["custom-alias"].Capabilities != (Capabilities{}) || p.Models["custom-alias"].ContextWindow != 32768 {
		t.Fatalf("uncataloged legacy model altered: %+v", p.Models["custom-alias"])
	}
	rules, err := BuildOffloadRules(p)
	if err != nil || len(rules) != 1 {
		t.Fatalf("BuildOffloadRules on materialized plan failed: len=%d err=%v", len(rules), err)
	}
}
