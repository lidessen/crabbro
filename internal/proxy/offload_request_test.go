package proxy

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"fmt"

	"encoding/base64"
	"encoding/json"
	"errors"
	"github.com/lidessen/crabbro/internal/gateway/codec"
	"github.com/lidessen/crabbro/internal/shared"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestOffloadStripsOAuthHeadersAndBetaTokens(t *testing.T) {
	for _, tc := range []struct {
		name string
		beta []string
		want string
	}{
		{"mixed", []string{"oauth-2025-04-20, interleaved-thinking-2025-05-14, prompt-caching-2024-07-31"}, "interleaved-thinking-2025-05-14, prompt-caching-2024-07-31"},
		{"only oauth across lines", []string{"OAuth-2025-04-20", " , oauth-other, "}, ""},
		{"multiple lines and redaction", []string{"oauth-2025-04-20, feature-synthetic-token", " another-feature, ,"}, "feature-[REDACTED], another-feature"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src, err := http.NewRequest(http.MethodPost, "https://subscription.example/?echo=synthetic-session", strings.NewReader(`{"messages":[{"role":"user","content":"synthetic-token synthetic-session"}]}`))
			if err != nil {
				t.Fatal(err)
			}
			src.Header.Set("OAuth-Token", "synthetic-token")
			src.Header.Set("X-OAuth-Session", "synthetic-session")
			src.Header.Set("X-Echo", "synthetic-token")
			for _, value := range tc.beta {
				src.Header.Add("Anthropic-Beta", value)
			}
			clean, err := buildOffloadRequest(src, "anthropic-messages", "route/model", 4096)
			if err != nil {
				t.Fatal(err)
			}
			defer clean.Body.Close()
			body, err := io.ReadAll(clean.Body)
			if err != nil {
				t.Fatal(err)
			}
			if clean.Header.Get("OAuth-Token") != "" || clean.Header.Get("X-OAuth-Session") != "" || clean.Header.Get("X-Echo") != "[REDACTED]" || clean.URL.Query().Get("echo") != "[REDACTED]" || !strings.Contains(string(body), `"content":"[REDACTED] [REDACTED]"`) {
				t.Fatalf("OAuth credentials not stripped or redacted: %v %s %s", clean.Header, clean.URL, body)
			}
			values := clean.Header.Values("Anthropic-Beta")
			if tc.want == "" {
				if _, ok := clean.Header[http.CanonicalHeaderKey("Anthropic-Beta")]; ok {
					t.Fatalf("empty Anthropic-Beta retained: %v", values)
				}
			} else if len(values) != 1 || values[0] != tc.want {
				t.Fatalf("Anthropic-Beta = %q, want %q", values, tc.want)
			}
		})
	}
}

func TestOffloadPreservesImageAndTextWithPublicMetadata(t *testing.T) {
	const image = "aajsnodeaclimaintruecustomModeZZ"
	if _, err := base64.StdEncoding.DecodeString(image); err != nil {
		t.Fatalf("invalid Base64 fixture: %v", err)
	}
	body := `{"model":"custom-model","metadata":{"token_count":"scroll"},"messages":[{"role":"user","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"` + image + `"}},{"type":"text","text":"js node cli main true click check-text custom-model scroll synthetic-auth synthetic-query"}]}]}`
	src, err := http.NewRequest(http.MethodPost, "https://subscription.example/v1/messages?beta=true&mode=check-text&token=synthetic-query", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	src.Header.Set("X-Stainless-Lang", "js")
	src.Header.Set("X-Client-Mode", "customModeZZ")
	src.Header.Set("X-Stainless-Runtime", "node")
	src.Header.Set("X-App", "cli")
	src.Header.Set("X-Claude-1P-Request-Class", "main")
	src.Header.Set("Anthropic-Dangerous-Direct-Browser-Access", "true")
	src.Header.Set("Authorization", "Bearer synthetic-auth")
	req, err := buildOffloadRequest(src, "anthropic-messages", "route/model", 4096)
	if err != nil {
		t.Fatal(err)
	}
	defer req.Body.Close()
	var out struct {
		Messages []struct {
			Content []struct {
				Text   string
				Source struct{ Data string }
			}
		}
	}
	if err := json.NewDecoder(req.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	parts := out.Messages[0].Content
	if parts[0].Source.Data != image {
		t.Fatal("SDK metadata corrupted the image Base64")
	}
	if parts[1].Text != "js node cli main true click check-text custom-model scroll [REDACTED] [REDACTED]" {
		t.Fatal("public metadata or credential copies were handled incorrectly")
	}
	if req.URL.RawQuery != "beta=true&mode=check-text" || req.Header.Get("Authorization") != "" || req.Header.Get("X-Stainless-Lang") != "js" || req.Header.Get("X-Client-Mode") != "customModeZZ" {
		t.Fatal("discarded transport metadata leaked into the outbound request")
	}
}

func TestOffloadPreservesRawFieldsAndRemovesMCPSecrets(t *testing.T) {
	body := `{"system":{"z":1,"a":2},"messages":[{"role":"user","content":"mcp-secret"}],"tools":[{"z":1,"a":2}],"metadata":{"z":1,"a":2},"large":900719925474099312345,"mcp_servers":[{"nested":{"authorization_token":"mcp-secret"}}],"account_id":"private-account"}`
	src, err := http.NewRequest(http.MethodPost, "https://subscription.example/?beta=true&keep=1&token=synthetic-query&api_key=synthetic-key&echo=mcp-secret", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"X-Crabbro-Session", "X-Crabbro-Replay", "X-Crabbro-Offload-Failure", "X-Crabbro-Initiator", "X-Crabbro-Page"} {
		src.Header.Set(name, "private")
	}
	req, err := buildOffloadRequest(src, "anthropic-messages", "route/model", 4096)
	if err != nil {
		t.Fatal(err)
	}
	defer req.Body.Close()
	out, err := io.ReadAll(req.Body)
	if err != nil {
		t.Fatal(err)
	}
	query := req.URL.Query()
	if query.Get("beta") != "true" || query.Get("keep") != "1" || query.Get("echo") != "[REDACTED]" || query.Has("token") || query.Has("api_key") {
		t.Fatalf("unexpected query: %s", req.URL.RawQuery)
	}
	for name := range req.Header {
		if strings.HasPrefix(strings.ToLower(name), "x-crabbro-") {
			t.Fatalf("internal header retained: %s", name)
		}
	}
	for _, want := range []string{`"system":{"z":1,"a":2}`, `"tools":[{"z":1,"a":2}]`, `"metadata":{"z":1,"a":2}`, `"large":900719925474099312345`, `"content":"[REDACTED]"`} {
		if !strings.Contains(string(out), want) {
			t.Errorf("missing %s in %s", want, out)
		}
	}
	for _, unwanted := range []string{"mcp_servers", "mcp-secret", "account_id", "private-account"} {
		if strings.Contains(string(out), unwanted) {
			t.Errorf("unexpected %s in %s", unwanted, out)
		}
	}
}

func TestOffloadPreservesUntouchedMessageBytes(t *testing.T) {
	body := `{"messages":[ { "z":900719925474099312345, "a":2 } ],"metadata":{"z":1,"a":2}}`
	src, _ := http.NewRequest(http.MethodPost, "https://subscription.example/?beta=true&keep=1", strings.NewReader(body))
	req, err := buildOffloadRequest(src, "anthropic-messages", "route/model", 4096)
	if err != nil {
		t.Fatal(err)
	}
	defer req.Body.Close()
	out, err := io.ReadAll(req.Body)
	if err != nil {
		t.Fatal(err)
	}
	if req.URL.RawQuery != "beta=true&keep=1" || !strings.Contains(string(out), `"messages":[ { "z":900719925474099312345, "a":2 } ]`) {
		t.Fatalf("original field bytes or query changed: %s %s", req.URL, out)
	}
}

func TestOffloadRejectsConfirmedCredentialInStructuredField(t *testing.T) {
	const credential = "aajsnode"
	for _, tc := range []struct {
		name, adapter, body string
	}{
		{"Anthropic image", "anthropic-messages", `{"messages":[{"role":"user","content":[{"type":"image","source":{"type":"base64","data":"aajsnodeaclimaintrue"}}]}]}`},
		{"Responses image", "responses", `{"input":[{"role":"user","content":[{"type":"input_image","image_url":"data:image/png;base64,aajsnodeaclimaintrue"}]}]}`},
		{"tool schema key", "responses", `{"tools":[{"type":"function","name":"apply","parameters":{"properties":{"aajsnode":{"type":"string"}}}}]}`},
		{"serialized arguments", "responses", `{"input":[{"type":"function_call","arguments":"{\"aajsnode\":true}"}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src, err := http.NewRequest(http.MethodPost, "https://subscription.example", strings.NewReader(tc.body))
			if err != nil {
				t.Fatal(err)
			}
			src.Header.Set("Authorization", "Bearer "+credential)
			req, err := buildOffloadRequest(src, tc.adapter, "route/model", 4096)
			if req != nil || !errors.Is(err, errOffloadCredentialInStructuredField) {
				t.Fatal("expected the request to be rejected without changing its structured fields")
			}
		})
	}
}

func TestBuildOffloadRequestIsolation(t *testing.T) {
	for _, tc := range []struct{ adapter, path, body, field string }{
		{"responses", "/v1/responses", `{"model":"subscription-model","input":"hello","stream":true,"account_id":"private-account","metadata":{"user_id":"public-user","cookie":"private-cookie"},"prompt_cache_key":"cache-key"}`, "input"},
		{"anthropic-messages", "/v1/messages", `{"model":"subscription-model","messages":[],"max_tokens":10,"account_id":"private-account","metadata":{"user_id":"public-user","cookie":"private-cookie"},"prompt_cache_key":"cache-key"}`, "messages"},
	} {
		t.Run(tc.adapter, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			src, _ := http.NewRequestWithContext(ctx, http.MethodPost, "https://subscription.example/path?token=private-query", strings.NewReader(tc.body))
			src.Header.Set("Authorization", "private-auth")
			src.Header.Set("Cookie", "private-cookie")
			src.Header.Set("X-Account-ID", "private-account")
			src.Header.Set("Anthropic-Beta", "prompt-caching")
			src.Header.Set("X-Api-Key", "private-api-key")
			src.Header.Set("X-Client-Info", "account private-account")
			src.Header.Set("Connection", "X-Hop")
			src.Header.Set("X-Hop", "discard")
			req, err := buildOffloadRequest(src, tc.adapter, "plan/model", 4096)
			if err != nil {
				t.Fatal(err)
			}
			body, _ := io.ReadAll(req.Body)
			var obj map[string]json.RawMessage
			if err := json.Unmarshal(body, &obj); err != nil {
				t.Fatal(err)
			}
			if req.URL.Path != tc.path || req.URL.RawQuery != "" || req.Header.Get("Content-Type") != "application/json" || req.Header.Get("Anthropic-Beta") != "prompt-caching" || req.Header.Get("Authorization") != "" || req.Header.Get("Cookie") != "" || req.Header.Get("X-Account-ID") != "" || req.Header.Get("X-Api-Key") != "" || req.Header.Get("X-Hop") != "" || req.Header.Get("X-Client-Info") != "account [REDACTED]" || string(obj["model"]) != `"plan/model"` || obj[tc.field] == nil {
				t.Fatalf("unexpected clean request: %s %v %s", req.URL, req.Header, body)
			}
			var metadata map[string]any
			if err := json.Unmarshal(obj["metadata"], &metadata); err != nil || metadata["user_id"] != "public-user" || metadata["cookie"] != nil || obj["account_id"] != nil || string(obj["prompt_cache_key"]) != `"cache-key"` {
				t.Fatalf("unexpected preserved fields: %s", body)
			}
			for _, secret := range []string{"private-auth", "private-cookie", "private-account", "private-query", "private-api-key", "subscription-model"} {
				if strings.Contains(req.URL.String()+string(body), secret) {
					t.Fatal("subscription value leaked")
				}
			}
			cancel()
			if req.Context().Err() != context.Canceled {
				t.Fatal("context cancellation was not preserved")
			}
		})
	}
}

func TestBuildOffloadRequestRejectsInvalidInput(t *testing.T) {
	for _, tc := range []struct {
		adapter, body, model, encoding string
		limit                          int64
	}{
		{"unknown", `{}`, "route", "", 10},
		{"responses", `{}`, "", "", 10},
		{"responses", `[]`, "route", "", 10},
		{"responses", `{"input":"too long"}`, "route", "", 10},
		{"responses", `{}`, "route", "gzip", 10},
	} {
		src, _ := http.NewRequest(http.MethodPost, "http://subscription.example/", strings.NewReader(tc.body))
		src.Header.Set("Content-Encoding", tc.encoding)
		if _, err := buildOffloadRequest(src, tc.adapter, tc.model, tc.limit); err == nil {
			t.Fatalf("accepted invalid input: %+v", tc)
		}
	}
}

func TestOffloadStripsEnvelopeCredentialsAndPreservesToolSchema(t *testing.T) {
	src, _ := http.NewRequest(http.MethodPost, "https://subscription.example/v1/responses?token=synthetic-query", strings.NewReader(`{"input":[{"role":"user","content":"synthetic-auth synthetic-nested synthetic-query synthetic-description","metadata":{"access_token":"synthetic-nested","description":"synthetic-description"},"account_id":"synthetic-account"}],"tools":[{"type":"function","name":"example","parameters":{"properties":{"credential":{"value":"synthetic-credential"},"token_count":{"type":"number"},"metadata":{"type":"object"}}}}],"max_output_tokens":10}`))
	src.Header.Set("Authorization", "Bearer synthetic-auth")
	req, err := buildOffloadRequest(src, "responses", "route/model", 4096)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(req.Body)
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{"synthetic-auth", "synthetic-nested", "synthetic-query", "synthetic-account", "account_id", "access_token"} {
		if strings.Contains(string(body), value) {
			t.Fatalf("private value or field retained: %q", value)
		}
	}
	for _, value := range []string{`"max_output_tokens":10`, `"credential":{"value":"synthetic-credential"}`, `"token_count":{"type":"number"}`, `"metadata":{"type":"object"}`, "synthetic-description"} {
		if !strings.Contains(string(body), value) {
			t.Fatalf("expected legitimate content to survive: %q", value)
		}
	}
}

func TestOffloadRedactsCredentialComponents(t *testing.T) {
	for _, tc := range []struct {
		adapter, body, field string
	}{
		{"responses", `{"input":"czNjcjN0 s3cr3t other=value query-secret theme-dark cli"}`, "input"},
		{"anthropic-messages", `{"messages":[{"role":"user","content":"czNjcjN0 s3cr3t other=value query-secret theme-dark cli"}]}`, "messages"},
	} {
		t.Run(tc.adapter, func(t *testing.T) {
			src, err := http.NewRequest(http.MethodPost, "https://subscription.example/?key=query-secret", strings.NewReader(tc.body))
			if err != nil {
				t.Fatal(err)
			}
			src.Header.Set("Authorization", "Basic czNjcjN0")
			src.Header.Add("Cookie", "session=s3cr3t; auth_token=other=value; theme=theme-dark; session_id=cli")
			req, err := buildOffloadRequest(src, tc.adapter, "route/model", 4096)
			if err != nil {
				t.Fatal(err)
			}
			body, err := io.ReadAll(req.Body)
			if err != nil {
				t.Fatal(err)
			}
			var obj map[string]json.RawMessage
			if err := json.Unmarshal(body, &obj); err != nil {
				t.Fatal(err)
			}
			field := string(obj[tc.field])
			for _, secret := range []string{"czNjcjN0", "s3cr3t", "other=value", "query-secret"} {
				if strings.Contains(field, secret) {
					t.Errorf("credential component %q was retained in %s", secret, field)
				}
			}
			if strings.Count(field, "[REDACTED]") != 4 {
				t.Fatalf("unexpected sanitized field: %s", field)
			}
			if !strings.Contains(field, "theme-dark cli") {
				t.Fatal("ordinary cookies and ambiguous short values must not redact text")
			}
		})
	}
}

func TestOffloadPreservesAnthropicThinkingBudget(t *testing.T) {
	src, err := http.NewRequest(http.MethodPost, "https://subscription.example/", strings.NewReader(`{"messages":[],"thinking":{"type":"enabled","budget_tokens":4096}}`))
	if err != nil {
		t.Fatal(err)
	}
	req, err := buildOffloadRequest(src, "anthropic-messages", "route/model", 4096)
	if err != nil {
		t.Fatal(err)
	}
	var obj struct {
		Thinking struct {
			Type         string `json:"type"`
			BudgetTokens int    `json:"budget_tokens"`
		} `json:"thinking"`
	}
	if err := json.NewDecoder(req.Body).Decode(&obj); err != nil {
		t.Fatal(err)
	}
	if obj.Thinking.Type != "enabled" || obj.Thinking.BudgetTokens != 4096 {
		t.Fatalf("thinking was not preserved: %+v", obj.Thinking)
	}
}

func TestOffloadPreservesAnthropicCacheControl(t *testing.T) {
	const body = `{"model":"client-model","messages":[{"role":"user","content":"prompt"}],"cache_control":{"type":"ephemeral","ttl":"1h"}}`
	src, err := http.NewRequest(http.MethodPost, "https://subscription.example/v1/messages", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req, err := buildOffloadRequest(src, "anthropic-messages", "route/model", 4096)
	if err != nil {
		t.Fatal(err)
	}
	defer req.Body.Close()
	var got struct {
		CacheControl map[string]string `json:"cache_control"`
	}
	if err := json.NewDecoder(req.Body).Decode(&got); err != nil {
		t.Fatal(err)
	}
	if got.CacheControl["type"] != "ephemeral" || got.CacheControl["ttl"] != "1h" {
		t.Fatalf("automatic cache settings were not preserved: %+v", got.CacheControl)
	}
}

func TestOffloadModelOptions(t *testing.T) {
	mapping := map[string]string{"claude-*": "route/general", "claude-haiku-*": "route/small", "claude-haiku-exact": "route/exact"}
	for _, tc := range []struct {
		name, client, want string
		options            offloadOptions
	}{
		{"exact", "claude-haiku-exact", "route/exact", offloadOptions{modelMap: mapping}},
		{"longest prefix", "claude-haiku-latest", "route/small", offloadOptions{modelMap: mapping}},
		{"fallback", "other", "route/default", offloadOptions{modelMap: mapping}},
		{"preserve", " other ", "other", offloadOptions{modelMap: mapping, preserveClientModel: true}},
		{"missing", " ", "route/default", offloadOptions{preserveClientModel: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body, _ := json.Marshal(map[string]any{"model": tc.client, "messages": []any{}, "max_tokens": 100, "stream": true, "system": "hello", "tools": []any{}, "tool_choice": map[string]any{}, "thinking": map[string]any{}})
			src, _ := http.NewRequest(http.MethodPost, "http://example.test", strings.NewReader(string(body)))
			req, err := buildOffloadRequestWithOptions(src, "anthropic-count-tokens", "route/default", 4096, tc.options)
			if err != nil {
				t.Fatal(err)
			}
			var got map[string]any
			if err := json.NewDecoder(req.Body).Decode(&got); err != nil {
				t.Fatal(err)
			}
			if req.URL.Path != "/v1/messages/count_tokens" || got["model"] != tc.want {
				t.Fatalf("path %s body %v", req.URL.Path, got)
			}
			for _, key := range []string{"messages", "system", "tools", "tool_choice", "thinking"} {
				if _, ok := got[key]; !ok {
					t.Errorf("missing %s", key)
				}
			}
			for _, key := range []string{"max_tokens", "stream"} {
				if _, ok := got[key]; !ok {
					t.Errorf("missing %s", key)
				}
			}
		})
	}
}

func TestOffloadKeepsClientModelNamesInContent(t *testing.T) {
	for _, tc := range []struct {
		name    string
		options offloadOptions
	}{
		{"default", offloadOptions{}},
		{"map enabled", offloadOptions{modelMap: map[string]string{}}},
		{"preserve enabled", offloadOptions{preserveClientModel: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src, _ := http.NewRequest(http.MethodPost, "http://example.test", strings.NewReader(`{"model":"client-model","input":"client-model"}`))
			req, err := buildOffloadRequestWithOptions(src, "responses", "route/default", 4096, tc.options)
			if err != nil {
				t.Fatal(err)
			}
			var got map[string]any
			if err := json.NewDecoder(req.Body).Decode(&got); err != nil {
				t.Fatal(err)
			}
			if got["input"] != "client-model" {
				t.Fatalf("input = %v, want client-model", got["input"])
			}
		})
	}
}

func TestOffloadPreservesAdvisorToolTypeWithSDKCounter(t *testing.T) {
	src, err := http.NewRequest(http.MethodPost, "https://subscription.example/v1/messages", strings.NewReader(
		`{"messages":[{"role":"user","content":"10 synthetic-auth"}],"tools":[{"type":"advisor_20260301","name":"advisor","model":"claude-sonnet-5-5"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	src.Header.Set("X-Stainless-Retry-Count", "0")
	src.Header.Set("Authorization", "Bearer synthetic-auth")
	req, err := buildOffloadRequest(src, "anthropic-messages", "route/model", 4096)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(req.Body)
	if err != nil {
		t.Fatal(err)
	}
	encoded := string(body)
	if !strings.Contains(encoded, `"type":"advisor_20260301"`) || !strings.Contains(encoded, "10 [REDACTED]") ||
		strings.Contains(encoded, "synthetic-auth") || req.Header.Get("X-Stainless-Retry-Count") != "0" {
		t.Fatal("advisor request was corrupted or private transport data was forwarded")
	}
}

func TestOffloadFieldsAndSessionHint(t *testing.T) {
	for _, tc := range []struct{ extra, hint string }{
		{`"metadata":{"user_id":" private-user "},"prompt_cache_key":"other"`, "private-user"},
		{`"metadata":{"user_id":" "},"prompt_cache_key":" cache "`, "cache"},
		{`"previous_response_id":" previous "`, "previous"},
	} {
		body := `{"messages":[],"output_config":{"effort":"high","format":{"type":"json_schema"}},"context_management":{"edits":[]},` + tc.extra + `}`
		src, _ := http.NewRequest(http.MethodPost, "https://example.test", strings.NewReader(body))
		req, err := buildOffloadRequest(src, "anthropic-messages", "route", 4096)
		if err != nil {
			t.Fatal(err)
		}
		out, err := io.ReadAll(req.Body)
		if err != nil {
			t.Fatal(err)
		}
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(out, &obj); err != nil {
			t.Fatal(err)
		}
		if string(obj["output_config"]) != `{"effort":"high","format":{"type":"json_schema"}}` || string(obj["context_management"]) != `{"edits":[]}` {
			t.Fatalf("fields lost: %s", out)
		}
		sum := sha256.Sum256([]byte("offload-session\x00anthropic-messages\x00" + tc.hint))
		want := fmt.Sprintf("off_%x", sum[:12])
		if got := shared.OffloadSessionHint(req.Context()); got != want {
			t.Fatalf("hint = %q, want %q", got, want)
		}
		if !strings.Contains(string(out), tc.hint) || strings.Contains(req.URL.String(), tc.hint) {
			t.Fatal("session source field was not preserved in the body")
		}
		info, err := codec.ParseIngress(req, out)
		if err != nil || info.SessionHint != want {
			t.Fatalf("ingress = %+v (want sessionHint %q), %v", info, want, err)
		}
	}
}

func TestOffloadStripsWebSocketHeadersAndProtocolSecrets(t *testing.T) {
	body := `{"input":"realtime mode with sk-ws-secret-value and openai-beta.realtime-v1"}`
	src, err := http.NewRequest(http.MethodPost, "https://subscription.example/v1/responses", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	src.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
	src.Header.Set("Sec-WebSocket-Version", "13")
	src.Header.Set("Sec-WebSocket-Extensions", "permessage-deflate")
	src.Header.Set("Sec-WebSocket-Protocol", "realtime, openai-insecure-api-key.sk-ws-secret-value, openai-beta.realtime-v1")
	req, err := buildOffloadRequest(src, "responses", "route/model", 4096)
	if err != nil {
		t.Fatal(err)
	}
	for name := range req.Header {
		if strings.HasPrefix(strings.ToLower(name), "sec-websocket-") {
			t.Fatalf("websocket header retained: %s", name)
		}
	}
	out, err := io.ReadAll(req.Body)
	if err != nil {
		t.Fatal(err)
	}
	got := string(out)
	if strings.Contains(got, "sk-ws-secret-value") {
		t.Fatalf("websocket protocol secret leaked: %s", got)
	}
	if !strings.Contains(got, "realtime mode with [REDACTED] and openai-beta.realtime-v1") {
		t.Fatalf("unexpected redaction result: %s", got)
	}
}

func TestOffloadRedactsBodyAccountAndSessionCookies(t *testing.T) {
	body := `{"account_id":"acct-only-in-body","metadata":{"account":"meta-acct-secret","user_id":"user-acct-only-in-body"},"messages":[{"role":"user","content":"acct-only-in-body meta-acct-secret cf-clear-secret sess-key-secret theme-dark"}]}`
	src, err := http.NewRequest(http.MethodPost, "https://subscription.example/v1/messages", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	src.Header.Add("Cookie", "sessionKey=sess-key-secret; cf_clearance=cf-clear-secret; theme=theme-dark")
	req, err := buildOffloadRequest(src, "anthropic-messages", "route/model", 4096)
	if err != nil {
		t.Fatal(err)
	}
	out, err := io.ReadAll(req.Body)
	if err != nil {
		t.Fatal(err)
	}
	got := string(out)
	for _, secret := range []string{"acct-only-in-body", "meta-acct-secret", "cf-clear-secret", "sess-key-secret"} {
		if strings.Contains(got, secret) {
			t.Fatalf("secret %q leaked into %s", secret, got)
		}
	}
	if !strings.Contains(got, "theme-dark") {
		t.Fatalf("ordinary cookie value was unexpectedly redacted: %s", got)
	}
	info, err := codec.ParseIngress(req, out)
	if err != nil || !strings.HasPrefix(info.SessionHint, "off_") {
		t.Fatalf("expected anonymized offload session hint, got %+v err=%v", info, err)
	}
}

func TestNativeWebSearchHistory(t *testing.T) {
	for _, tc := range []struct {
		body string
		want bool
	}{
		{`{"messages":[{"content":[{"type":"server_tool_use","name":"web_search"}]}]}`, true},
		{`{"messages":[{"content":[{"type":"web_search_tool_result"}]}]}`, true},
		{`{"messages":[null, {"content":[null, {"type":[],"name":{}}, {"type":"server_tool_use","name":"other"}]}]}`, false},
		{`{"messages":{},"tools":"bad"}`, false},
	} {
		var body map[string]any
		if err := json.Unmarshal([]byte(tc.body), &body); err != nil {
			t.Fatal(err)
		}
		if got := hasNativeWebSearchTool(body); got != tc.want {
			t.Fatalf("%s: got %v", tc.body, got)
		}
	}
}

func TestReadRequestJSONGzipLimit(t *testing.T) {
	var compressed bytes.Buffer
	gz := gzip.NewWriter(&compressed)
	_, _ = gz.Write([]byte(`{"input":"` + strings.Repeat("x", 1000) + `"}`))
	_ = gz.Close()
	req, _ := http.NewRequest(http.MethodPost, "http://example.test", &compressed)
	req.Header.Set("Content-Encoding", "GZip")
	if _, _, err := readRequestJSON(req, 100); err == nil {
		t.Fatal("accepted oversized decompressed body")
	}
}
