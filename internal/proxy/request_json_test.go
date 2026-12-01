package proxy

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lidessen/crabbro/internal/ring"
	"github.com/lidessen/crabbro/internal/rule"
	"github.com/lidessen/crabbro/internal/shared"
	"github.com/lidessen/crabbro/internal/transform"
)

func TestRewriteRequestJSONPipeline(t *testing.T) {
	const script = `version: 1
id: rewrite
on:
  request:
    method: POST
    path: /v1/messages
vars:
  cache_controls: "$.messages[*].content[*].cache_control"
request:
  pipeline:
    - uses: crabbro.rewrite-request-json
      with:
        edits:
          - select: "$.messages[*]"
            where: {role: system}
            set: {role: user}
            remove: [clear_at]
          - select: "$.messages[1]"
            where: {role: user}
            remove: [session_token]
    - uses: crabbro.rewrite-request-json
      with:
        edits:
          - select: "${{ vars.cache_controls }}"
            where: {ttl: "1h"}
            set: {ttl: "5m"}
`
	const offload = `    - uses: crabbro.gateway-offload
      with:
        protocol: anthropic-messages
        model: pilot-route
`
	for _, tc := range []struct {
		name         string
		offload      bool
		separateRule bool
	}{
		{name: "forward"},
		{name: "same rule offload", offload: true},
		{name: "later rule offload", offload: true, separateRule: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			check := func(req *http.Request) {
				raw, err := io.ReadAll(req.Body)
				if err != nil {
					t.Errorf("read request: %v", err)
					return
				}
				if int64(len(raw)) != req.ContentLength {
					t.Errorf("Content-Length = %d, got %d body bytes", req.ContentLength, len(raw))
				}
				var doc struct {
					Messages []struct {
						Role         string
						ClearAt      string `json:"clear_at"`
						SessionToken string `json:"session_token"`
						Content      json.RawMessage
					}
					MaxTokens json.Number `json:"max_tokens"`
				}
				if err := json.Unmarshal(raw, &doc); err != nil {
					t.Errorf("invalid rewritten JSON: %v", err)
					return
				}
				if len(doc.Messages) != 3 || doc.Messages[0].Role != "user" ||
					doc.Messages[1].Role != "user" || doc.Messages[1].ClearAt != "" ||
					doc.Messages[1].SessionToken != "" ||
					!strings.Contains(string(doc.Messages[1].Content), `"ttl":"5m"`) ||
					doc.Messages[2].Role != "assistant" || doc.Messages[2].ClearAt != "untouched" ||
					doc.MaxTokens != "9007199254740993" {
					t.Error("unexpected message rewrite")
				}
				if tc.offload && (strings.Contains(string(raw), "synthetic-session-token") ||
					req.Header.Get("Authorization") != "") {
					t.Error("subscription credentials reached the gateway")
				}
			}
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if tc.offload {
					t.Error("offloaded request went to the subscription upstream")
				}
				check(req)
				w.WriteHeader(http.StatusNoContent)
			}))
			t.Cleanup(upstream.Close)

			rs := rule.NewRuleStore()
			rewriteScript := script
			if tc.offload && !tc.separateRule {
				rewriteScript += offload
			}
			if _, err := rs.Create("rewrite", 10, rewriteScript); err != nil {
				t.Fatal(err)
			}
			if tc.separateRule {
				prefix, _, _ := strings.Cut(script, "    - uses:")
				offloadScript := strings.Replace(prefix, "id: rewrite", "id: offload", 1) + offload
				if _, err := rs.Create("offload", 20, offloadScript); err != nil {
					t.Fatal(err)
				}
			}
			p := New("127.0.0.1:0", ring.NewRequestBuffer(8), rs, rule.NewRuleEngine())
			p.GatewayOffloader = offloadFunc(func(req *http.Request) (*http.Response, error) {
				check(req)
				return textResponse(http.StatusNoContent, ""), nil
			})
			if err := p.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = p.Stop() })

			client := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(mustParse(t, "http://"+p.Addr()))}}
			body := `{"messages":[{"role":"user","content":"` + strings.Repeat("x", shared.MaxBodySize+16) +
				`"},{"role":"system","clear_at":"next_user_message","session_token":"synthetic-session-token","content":[{"type":"text","text":"remember synthetic-session-token","cache_control":{"type":"ephemeral","ttl":"1h"}}]},{"role":"assistant","clear_at":"untouched","content":[]}],"max_tokens":9007199254740993}`
			req, err := http.NewRequest(http.MethodPost, upstream.URL+"/v1/messages", strings.NewReader(body))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer synthetic-subscription-key")
			resp, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusNoContent {
				t.Fatalf("status = %d, want %d", resp.StatusCode, http.StatusNoContent)
			}
		})
	}
}

func TestOffloadScrubsSensitiveValuesIntroducedByJSONEdits(t *testing.T) {
	const marker = "synthetic-added-token"
	edits, err := transform.ParseJSONRewrites(map[string]any{"edits": []any{
		map[string]any{
			"select": "$.messages[0]",
			"set":    map[string]any{"session_token": marker, "content": marker},
		},
	}})
	if err != nil {
		t.Fatal(err)
	}
	source := httptest.NewRequest(http.MethodPost, "http://source.test/v1/messages",
		strings.NewReader(`{"messages":[{"role":"user","content":"hello"}]}`))
	clean, err := buildOffloadRequest(source, "anthropic-messages", "pilot-route", 4096, edits...)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(clean.Body)
	clean.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(body), marker) || strings.Contains(string(body), "session_token") ||
		!strings.Contains(string(body), `"content":"[REDACTED]"`) {
		t.Fatal("rewritten sensitive value was not scrubbed before offload")
	}
}
