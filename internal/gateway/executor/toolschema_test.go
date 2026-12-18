package executor

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestAnthropicCompatibleToolSchemaNormalization(t *testing.T) {
	const body = `{"model":"coding-main","max_tokens":64,"messages":[{"role":"user","content":"hi"}],"tools":[{"name":"files","input_schema":{"type":"object","properties":{"paths":{"type":["array","string"]}}}}]}`
	for _, tc := range []struct {
		name       string
		provider   string
		baseURL    string
		normalized bool
	}{
		{name: "compatible endpoint", baseURL: "https://compatible.example", normalized: true},
		{name: "official endpoint", baseURL: "https://api.anthropic.com", normalized: false},
		{name: "anthropic provider on custom mirror", provider: "anthropic", baseURL: "https://mirror.example", normalized: false},
		{name: "non-native provider even on anthropic host", provider: "zcode", baseURL: "https://api.anthropic.com", normalized: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			up := &testUpstream{server: &httptest.Server{URL: tc.baseURL}}
			exec, snap := newExecutorFixture(t, up)
			snap.Plans["plan-0"].Provider = tc.provider
			var sent []byte
			exec.roundTrip = func(r *http.Request) (*http.Response, error) {
				var err error
				sent, err = io.ReadAll(r.Body)
				if err != nil {
					return nil, err
				}
				return vendorResponse(200, anthropicOK), nil
			}
			rec := serveAnthropic(t, exec, snap, body)
			if rec.Code != 200 {
				t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
			}
			var payload struct {
				Tools []struct {
					InputSchema map[string]any `json:"input_schema"`
				} `json:"tools"`
			}
			if err := json.Unmarshal(sent, &payload); err != nil {
				t.Fatal(err)
			}
			props := payload.Tools[0].InputSchema["properties"].(map[string]any)
			paths := props["paths"].(map[string]any)
			if tc.normalized {
				if _, ok := paths["type"]; ok {
					t.Fatalf("compatible payload retained type array: %s", sent)
				}
				branches, ok := paths["anyOf"].([]any)
				if !ok || len(branches) != 2 || branches[0].(map[string]any)["items"] == nil {
					t.Fatalf("compatible payload schema not normalized: %#v", paths)
				}
				return
			}
			if got, ok := paths["type"].([]any); !ok || len(got) != 2 || got[0] != "array" || got[1] != "string" {
				t.Fatalf("official payload schema was modified: %s", sent)
			}
			if _, ok := paths["anyOf"]; ok {
				t.Fatalf("official payload gained anyOf: %s", sent)
			}
		})
	}
}
