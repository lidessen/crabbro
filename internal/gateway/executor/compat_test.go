package executor

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/lidessen/crabbro/internal/gateway/provider"
)

func TestProviderCompatIntegration(t *testing.T) {
	up := &testUpstream{server: &httptest.Server{URL: "http://example.test"}}
	exec, snap := newExecutorFixture(t, up)
	snap.Plans["plan-0"].Provider = "minimax-cn"
	body := `{"context_management":{"edits":[]},"messages":[{"role":"user","content":"hello"}],"model":"claude-0","output_config":{"effort":"high"},"thinking":{"type":"adaptive","display":"updates"},"tools":[{"name":"custom","input_schema":{"type":"object","properties":{}}},{"type":"advisor_20260301","name":"advisor"}]}`
	var upstream []byte
	exec.roundTrip = func(r *http.Request) (*http.Response, error) {
		var err error
		upstream, err = io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(anthropicOK))}, nil
	}
	rec := serveAnthropic(t, exec, snap, body)
	if rec.Code != 200 {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	if bytes.Contains(upstream, []byte("advisor_20260301")) {
		t.Fatalf("advisor retained: %s", upstream)
	}
	for _, want := range []string{"custom", "thinking", "updates", "output_config", "context_management"} {
		if !bytes.Contains(upstream, []byte(want)) {
			t.Fatalf("missing %s: %s", want, upstream)
		}
	}
	reg := provider.NewRegistry()
	modules := reg.List()
	if !reg.UnregisterModule("minimax-cn") {
		t.Fatal("MiniMax module not registered")
	}
	if len(reg.List()) != len(modules)-1 {
		t.Fatal("unexpected module count after unregister")
	}
	for _, module := range modules {
		if module.ID != "minimax-cn" {
			if _, ok := reg.LookupModule(module.ID); !ok {
				t.Fatalf("module %s was removed", module.ID)
			}
		}
	}
	for name, registry := range map[string]*provider.Registry{"empty": provider.NewEmptyRegistry(), "unplugged": reg} {
		t.Run(name, func(t *testing.T) {
			exec.Providers = registry
			rec = serveAnthropic(t, exec, snap, body)
			if rec.Code != 200 {
				t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
			}
			if string(upstream) != body {
				t.Fatalf("expected unchanged body; got %s", upstream)
			}
		})
	}
}

func TestMiniMaxTools(t *testing.T) {
	a := provider.NewRegistry()
	ctx := provider.TargetContext{ProviderID: "minimax-cn", Protocol: "anthropic"}
	input := `{"tools":[{"type":"advisor_20260301","name":"advisor"},{"type":"tool_search_tool_bm25_20251119","name":"search"},{"name":"one"},{"type":"custom","name":"two","input_schema":null},{"name":"three","input_schema":{}},{"name":"valid","input_schema":{"type":"object"}},{"type":"server","name":"schema","input_schema":{"type":"object"}}],"tool_choice":{"type":"tool","name":"advisor"},"thinking":{"type":"adaptive"},"output_config":{"effort":"high"},"context_management":{"edits":[]}}`
	out, err := a.AdaptRequest(ctx, []byte(input))
	if err != nil {
		t.Fatal(err)
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(out, &top); err != nil {
		t.Fatal(err)
	}
	if _, ok := top["tool_choice"]; ok {
		t.Fatal("removed tool choice retained")
	}
	for _, key := range []string{"thinking", "output_config", "context_management"} {
		if top[key] == nil {
			t.Fatalf("missing %s", key)
		}
	}
	var tools []map[string]json.RawMessage
	if err := json.Unmarshal(top["tools"], &tools); err != nil {
		t.Fatal(err)
	}
	if len(tools) != 5 {
		t.Fatalf("tools: %s", top["tools"])
	}
	for _, tool := range tools[:3] {
		var schema map[string]any
		if err := json.Unmarshal(tool["input_schema"], &schema); err != nil || schema["type"] != "object" || !reflect.DeepEqual(schema["properties"], map[string]any{}) {
			t.Fatalf("schema: %s", tool["input_schema"])
		}
	}
	all := []byte(`{"tools":[{"type":"advisor_20260301","name":"advisor"}],"tool_choice":{"type":"auto"}}`)
	out, err = a.AdaptRequest(ctx, all)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(out, &top); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(out, []byte(`"tools"`)) || bytes.Contains(out, []byte(`"tool_choice"`)) {
		t.Fatalf("fields retained: %s", out)
	}
	for _, body := range []string{`{"model":"x"}`, `{"tools":null}`, `{"tools":[]}`, `{ "tools": [{"name":"a","input_schema":{"type":"object"}}] }`} {
		got, err := a.AdaptRequest(ctx, []byte(body))
		if err != nil || string(got) != body {
			t.Fatalf("passthrough %s: %s %v", body, got, err)
		}
	}
}
