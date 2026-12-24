package gateway

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/secret"
)

func TestResolvePlanStatusProvider(t *testing.T) {
	tests := []struct {
		name string
		plan *config.Plan
		want string
	}{
		{
			name: "nil plan",
			plan: nil,
			want: "",
		},
		{
			name: "explicit provider metadata reused",
			plan: &config.Plan{
				ID:       "my-ds-1",
				Provider: "  DeepSeek ",
				Endpoints: map[string]*config.EndpointSpec{
					config.ProtocolOpenAIChat: {BaseURL: "https://api.deepseek.com/v1"},
				},
			},
			want: "deepseek",
		},
		{
			name: "explicit builtin alias preserved",
			plan: &config.Plan{
				ID:       "z-prod",
				Provider: "zcode",
			},
			want: "zcode",
		},
		{
			name: "official endpoint host agreement without explicit provider",
			plan: &config.Plan{
				ID: "ds-legacy",
				Endpoints: map[string]*config.EndpointSpec{
					config.ProtocolAnthropic:  {BaseURL: "https://api.deepseek.com/anthropic"},
					config.ProtocolOpenAIChat: {BaseURL: "https://api.deepseek.com/v1"},
				},
			},
			want: "deepseek",
		},
		{
			name: "regional bedrock host without explicit provider",
			plan: &config.Plan{
				ID: "prod-claude",
				Endpoints: map[string]*config.EndpointSpec{
					config.ProtocolAnthropic: {BaseURL: "https://bedrock-runtime.us-east-1.amazonaws.com"},
				},
			},
			want: "bedrock",
		},
		{
			name: "regional vertex host without explicit provider",
			plan: &config.Plan{
				ID: "eu-gemini",
				Endpoints: map[string]*config.EndpointSpec{
					config.ProtocolGemini: {BaseURL: "https://europe-west4-aiplatform.googleapis.com/v1"},
				},
			},
			want: "vertex",
		},
		{
			name: "regional xiaomi host without explicit provider",
			plan: &config.Plan{
				ID: "mimo-sg",
				Endpoints: map[string]*config.EndpointSpec{
					config.ProtocolOpenAIChat: {BaseURL: "https://token-plan-sg.xiaomimimo.com/v1"},
				},
			},
			want: "xiaomi",
		},
		{
			name: "multi-provider endpoint conflict returns empty",
			plan: &config.Plan{
				ID: "anthropic-pro",
				Endpoints: map[string]*config.EndpointSpec{
					config.ProtocolAnthropic:  {BaseURL: "https://api.anthropic.com"},
					config.ProtocolOpenAIChat: {BaseURL: "https://api.openai.com/v1"},
				},
			},
			want: "",
		},
		{
			name: "custom proxy url returns empty",
			plan: &config.Plan{
				ID: "anthropic-pro",
				Endpoints: map[string]*config.EndpointSpec{
					config.ProtocolAnthropic: {BaseURL: "https://proxy.example.com/v1"},
				},
			},
			want: "",
		},
		{
			name: "spoofed host returns empty",
			plan: &config.Plan{
				ID: "openai-direct",
				Endpoints: map[string]*config.EndpointSpec{
					config.ProtocolOpenAIChat: {BaseURL: "https://api.openai.com.evil.com/v1"},
				},
			},
			want: "",
		},
		{
			name: "non-https or credentialed url returns empty",
			plan: &config.Plan{
				ID: "openai-direct",
				Endpoints: map[string]*config.EndpointSpec{
					config.ProtocolOpenAIChat: {BaseURL: "https://user:secret@api.openai.com/v1"},
				},
			},
			want: "",
		},
		{
			name: "http url returns empty",
			plan: &config.Plan{
				ID: "deepseek",
				Endpoints: map[string]*config.EndpointSpec{
					config.ProtocolOpenAIChat: {BaseURL: "http://api.deepseek.com/v1"},
				},
			},
			want: "",
		},
		{
			name: "ip literal returns empty",
			plan: &config.Plan{
				ID: "deepseek",
				Endpoints: map[string]*config.EndpointSpec{
					config.ProtocolOpenAIChat: {BaseURL: "https://127.0.0.1:8443/v1"},
				},
			},
			want: "",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := resolvePlanStatusProvider(tc.plan)
			if got != tc.want {
				t.Fatalf("resolvePlanStatusProvider() = %q, want %q", got, tc.want)
			}
			if strings.Contains(got, "://") || strings.Contains(got, "@") {
				t.Fatalf("provider leaked URL or credentials: %q", got)
			}
		})
	}
}

func TestGatewayPlansProviderJSONSerialization(t *testing.T) {
	dir := t.TempDir()
	sec := secret.New(filepath.Join(dir, "secrets"))
	if err := sec.Set("test", "test-value"); err != nil {
		t.Fatal(err)
	}
	gw, err := New(Options{ListenAddr: "127.0.0.1:0", RootDir: filepath.Join(dir, "gateway")}, sec, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer gw.Stop()

	plans := []struct {
		id   string
		body string
	}{
		{
			id: "work-coding",
			body: `version: 1
id: work-coding
provider: zcode
credential: test
endpoints:
  openai-chat:
    baseUrl: https://relay.example.com/v1
models:
  glm-5: {}
`,
		},
		{
			id: "ds-official",
			body: `version: 1
id: ds-official
credential: test
endpoints:
  openai-chat:
    baseUrl: https://api.deepseek.com/v1
models:
  deepseek-chat: {}
`,
		},
		{
			id: "deepseek-relay",
			body: `version: 1
id: deepseek-relay
credential: test
endpoints:
  openai-chat:
    baseUrl: https://relay.example.com/v1
models:
  deepseek-chat: {}
`,
		},
		{
			id: "anthropic-mixed",
			body: `version: 1
id: anthropic-mixed
credential: test
endpoints:
  anthropic:
    baseUrl: https://api.anthropic.com
  openai-chat:
    baseUrl: https://api.openai.com/v1
models:
  claude-sonnet: {}
`,
		},
	}
	for _, p := range plans {
		if err := gw.Config.Draft(config.KindPlan, p.id, []byte(p.body)); err != nil {
			t.Fatalf("draft %s: %v", p.id, err)
		}
		if err := gw.Config.Commit(config.KindPlan, p.id); err != nil {
			t.Fatalf("commit %s: %v", p.id, err)
		}
	}

	raw, err := json.Marshal(gw.Plans())
	if err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		Plans []map[string]any `json:"plans"`
	}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	byID := make(map[string]map[string]any, len(decoded.Plans))
	for _, p := range decoded.Plans {
		byID[p["id"].(string)] = p
	}

	want := map[string]string{
		"work-coding":     "zcode",
		"ds-official":     "deepseek",
		"deepseek-relay":  "",
		"anthropic-mixed": "",
	}
	for id, expected := range want {
		item, ok := byID[id]
		if !ok {
			t.Fatalf("missing plan %q in response", id)
		}
		got, present := item["provider"]
		if !present {
			t.Fatalf("plan %q omitted provider key; new backend must always emit provider (even when empty)", id)
		}
		if got != expected {
			t.Fatalf("plan %q provider = %#v, want %q", id, got, expected)
		}
	}
}
