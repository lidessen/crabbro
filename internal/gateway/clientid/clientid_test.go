package clientid

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

func TestBuiltinClientResolution(t *testing.T) {
	r := DefaultResolver()
	cases := []struct {
		name     string
		headers  map[string]string
		wantID   string
		wantName string
		wantVer  string
		wantCat  string
	}{
		{
			name:     "claude code user-agent",
			headers:  map[string]string{"User-Agent": "claude-cli/2.1.358 (external, sdk-cli)"},
			wantID:   "claude-code",
			wantName: "Claude Code",
			wantVer:  "2.1.358",
			wantCat:  CategoryAgent,
		},
		{
			name:     "claude code session header fallback",
			headers:  map[string]string{"X-Claude-Code-Session-Id": "sess-1", "User-Agent": "node"},
			wantID:   "claude-code",
			wantName: "Claude Code",
			wantCat:  CategoryAgent,
		},
		{
			name:     "pi coding agent",
			headers:  map[string]string{"User-Agent": "pi/1.6.1 (darwin; node/v26.15.1; arm64)"},
			wantID:   "pi",
			wantName: "Pi",
			wantVer:  "1.6.1",
			wantCat:  CategoryAgent,
		},
		{
			name:     "omp",
			headers:  map[string]string{"User-Agent": "omp/19.8.9"},
			wantID:   "omp",
			wantName: "OMP",
			wantVer:  "19.8.9",
			wantCat:  CategoryAgent,
		},
		{
			name:     "codex cli",
			headers:  map[string]string{"User-Agent": "codex_cli_rs/0.32.0 (Mac OS 15.0; arm64)"},
			wantID:   "codex",
			wantName: "Codex CLI",
			wantVer:  "0.32.0",
			wantCat:  CategoryAgent,
		},
		{
			name:     "codex originator header",
			headers:  map[string]string{"Originator": "codex_vscode", "User-Agent": "OpenAI/JS 6.0.0"},
			wantID:   "codex",
			wantName: "Codex CLI",
			wantCat:  CategoryAgent,
		},
		{
			name:     "gemini cli tui",
			headers:  map[string]string{"User-Agent": "GeminiCLI-tui/0.4.2 (darwin; arm64)"},
			wantID:   "gemini-cli",
			wantName: "Gemini CLI",
			wantVer:  "0.4.2",
			wantCat:  CategoryAgent,
		},
		{
			name:     "qwen code",
			headers:  map[string]string{"User-Agent": "QwenCode/0.2.1 (darwin; arm64)"},
			wantID:   "qwen-code",
			wantName: "Qwen Code",
			wantVer:  "0.2.1",
			wantCat:  CategoryAgent,
		},
		{
			name:     "opencode latest channel ua",
			headers:  map[string]string{"User-Agent": "opencode/latest/0.9.14/cli"},
			wantID:   "opencode",
			wantName: "OpenCode",
			wantVer:  "0.9.14",
			wantCat:  CategoryAgent,
		},
		{
			name:     "crush via originator",
			headers:  map[string]string{"Originator": "crush", "User-Agent": "Go-http-client/2.0"},
			wantID:   "crush",
			wantName: "Crush",
			wantCat:  CategoryAgent,
		},
		{
			name:     "crush via user-agent",
			headers:  map[string]string{"User-Agent": "crush/0.11.3"},
			wantID:   "crush",
			wantName: "Crush",
			wantVer:  "0.11.3",
			wantCat:  CategoryAgent,
		},
		{
			name:     "kimi cli",
			headers:  map[string]string{"User-Agent": "KimiCLI/0.5.0"},
			wantID:   "kimi-cli",
			wantName: "Kimi CLI",
			wantVer:  "0.5.0",
			wantCat:  CategoryAgent,
		},
		{
			name:     "factory droid",
			headers:  map[string]string{"User-Agent": "factory-cli/1.4.0"},
			wantID:   "factory-droid",
			wantName: "Factory Droid",
			wantVer:  "1.4.0",
			wantCat:  CategoryAgent,
		},
		{
			name:     "kilo code",
			headers:  map[string]string{"User-Agent": "Kilo-Code/4.12.0", "HTTP-Referer": "https://kilocode.ai", "X-Title": "Kilo Code"},
			wantID:   "kilo-code",
			wantName: "Kilo Code",
			wantVer:  "4.12.0",
			wantCat:  CategoryAgent,
		},
		{
			name:     "cline over openai sdk",
			headers:  map[string]string{"User-Agent": "OpenAI/JS 4.80.0", "HTTP-Referer": "https://github.com/cline/cline", "X-Title": "Cline"},
			wantID:   "cline",
			wantName: "Cline",
			wantCat:  CategoryAgent,
		},
		{
			name:     "aider over litellm",
			headers:  map[string]string{"User-Agent": "litellm/1.62.0", "HTTP-Referer": "https://aider.chat", "X-Title": "Aider"},
			wantID:   "aider",
			wantName: "Aider",
			wantCat:  CategoryAgent,
		},
		{
			name:     "deepseek harness",
			headers:  map[string]string{"User-Agent": "deepseek-harness/0.7.0 (+https://github.com/deepseek-ai/deepseek-harness)"},
			wantID:   "deepseek-harness",
			wantName: "DeepSeek Harness",
			wantVer:  "0.7.0",
			wantCat:  CategoryAgent,
		},
		{
			name:     "goose via agent-session-id",
			headers:  map[string]string{"User-Agent": "goose-http/1.2.0", "agent-session-id": "gs_123"},
			wantID:   "goose",
			wantName: "Goose",
			wantVer:  "1.2.0",
			wantCat:  CategoryAgent,
		},
		{
			name:     "github copilot",
			headers:  map[string]string{"User-Agent": "GitHubCopilotChat/0.24.1"},
			wantID:   "github-copilot",
			wantName: "GitHub Copilot",
			wantVer:  "0.24.1",
			wantCat:  CategoryIDE,
		},
		{
			name:     "cherry studio over openai sdk",
			headers:  map[string]string{"User-Agent": "OpenAI/JS 4.90.0", "HTTP-Referer": "https://cherry-ai.com", "X-Title": "Cherry Studio"},
			wantID:   "cherry-studio",
			wantName: "Cherry Studio",
			wantCat:  CategoryApp,
		},
		{
			name:     "open webui",
			headers:  map[string]string{"User-Agent": "python-httpx/0.28.1", "HTTP-Referer": "https://openwebui.com/", "X-Title": "Open WebUI"},
			wantID:   "open-webui",
			wantName: "Open WebUI",
			wantCat:  CategoryApp,
		},
		{
			name:     "lobechat",
			headers:  map[string]string{"User-Agent": "OpenAI/JS 5.1.0", "HTTP-Referer": "https://lobehub.com", "X-Title": "LobeHub"},
			wantID:   "lobechat",
			wantName: "LobeChat",
			wantCat:  CategoryApp,
		},
		{
			name:     "generic X-Title fallback beats OpenAI SDK",
			headers:  map[string]string{"User-Agent": "OpenAI/JS 6.26.0", "X-Title": "Bolt.diy Studio"},
			wantID:   "bolt.diy-studio",
			wantName: "Bolt.diy Studio",
			wantCat:  CategoryApp,
		},
		{
			name:     "vercel ai sdk fallback",
			headers:  map[string]string{"User-Agent": "ai-sdk/4.3.2"},
			wantID:   "vercel-ai-sdk",
			wantName: "Vercel AI SDK",
			wantVer:  "4.3.2",
			wantCat:  CategorySDK,
		},
		{
			name:     "openai js sdk fallback",
			headers:  map[string]string{"User-Agent": "OpenAI/JS 6.26.0"},
			wantID:   "openai-sdk",
			wantName: "OpenAI SDK",
			wantVer:  "6.26.0",
			wantCat:  CategorySDK,
		},
		{
			name:     "fx cli",
			headers:  map[string]string{"User-Agent": "fx/0.0.21"},
			wantID:   "fx",
			wantName: "fx",
			wantVer:  "0.0.21",
			wantCat:  CategoryCLI,
		},
		{
			name:     "ureq http fallback",
			headers:  map[string]string{"User-Agent": "ureq/3.6.0"},
			wantID:   "ureq",
			wantName: "ureq",
			wantVer:  "3.6.0",
			wantCat:  CategoryHTTP,
		},
		{
			name:     "unknown when no headers match",
			headers:  map[string]string{"User-Agent": "custom-mystery/1.0"},
			wantID:   UnknownID,
			wantName: UnknownName,
			wantCat:  CategoryUnknown,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := make(http.Header)
			for k, v := range tc.headers {
				h.Set(k, v)
			}
			got := r.Resolve(Input{Headers: h})
			if got.ID != tc.wantID || got.Name != tc.wantName || got.Version != tc.wantVer || got.Category != tc.wantCat {
				t.Fatalf("Resolve() = %+v, want id=%q name=%q ver=%q cat=%q", got, tc.wantID, tc.wantName, tc.wantVer, tc.wantCat)
			}
		})
	}
}

func TestExplicitHeaderAndDeclarativeOverrides(t *testing.T) {
	yamlCfg := `
version: 1
clients:
  - id: workcells
    name: Workcells
    category: agent
    match:
      any:
        - header: { name: user-agent, prefix: "OpenAI/JS" }
          tokenId: "tok_wc_*"
        - header: { name: x-workcells-run, present: true }
    versionFrom:
      header: user-agent
      regex: "OpenAI/JS\\s+([^\\s]+)"
`
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ClientsFile), []byte(yamlCfg), 0o600); err != nil {
		t.Fatal(err)
	}
	res, diags, ok := LoadFile(dir)
	if !ok || len(diags) > 0 {
		t.Fatalf("LoadFile failed: ok=%v diags=%+v", ok, diags)
	}

	// Custom rule overrides generic OpenAI/JS SDK when token matches tok_wc_*.
	h := http.Header{"User-Agent": []string{"OpenAI/JS 6.26.0"}}
	got := res.Resolve(Input{Headers: h, TokenID: "tok_wc_worker1"})
	if got.ID != "workcells" || got.Name != "Workcells" || got.Version != "6.26.0" || got.Source != SourceConfig {
		t.Fatalf("custom override failed: %+v", got)
	}

	// Without matching token, falls back to builtin openai-sdk.
	got2 := res.Resolve(Input{Headers: h, TokenID: "tok_other"})
	if got2.ID != "openai-sdk" || got2.Source != SourceBuiltin {
		t.Fatalf("expected builtin fallback, got %+v", got2)
	}

	// Explicit X-Crabbro-Client header takes highest precedence and inherits known metadata.
	hExplicit := http.Header{
		"User-Agent":       []string{"curl/8.7.1"},
		"X-Crabbro-Client": []string{"workcells/0.9.1"},
	}
	got3 := res.Resolve(Input{Headers: hExplicit})
	if got3.ID != "workcells" || got3.Name != "Workcells" || got3.Version != "0.9.1" || got3.Source != SourceHeader {
		t.Fatalf("explicit header failed: %+v", got3)
	}
}

func TestRejectsCredentialHeaderMatchers(t *testing.T) {
	bad := `
version: 1
clients:
  - id: bad
    name: Bad
    match:
      any:
        - header: { name: Authorization, contains: "Bearer" }
`
	_, diags := ParseBytes(ClientsFile, []byte(bad))
	if len(diags) == 0 {
		t.Fatal("expected diagnostic rejecting Authorization header matcher")
	}
}
