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
