package provider

import (
	"bytes"
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	"github.com/lidessen/crabbro/internal/gateway/protocol"
)

type testAdapter struct {
	name, suffix string
	match        bool
	err          error
}

func (a testAdapter) Name() string             { return a.name }
func (a testAdapter) Match(CompatContext) bool { return a.match }
func (a testAdapter) AdaptRequest(_ CompatContext, b []byte) ([]byte, error) {
	return append(b, a.suffix...), a.err
}

func TestCompatRegistry(t *testing.T) {
	r := NewCompatRegistry()
	r.Register(nil)
	r.Register(testAdapter{name: " "})
	r.Register(testAdapter{name: "a", suffix: "1", match: true})
	r.Register(testAdapter{name: "b", suffix: "2", match: true})
	r.Register(testAdapter{name: "a", suffix: "3", match: true})
	if !reflect.DeepEqual(r.Names(), []string{"a", "b"}) {
		t.Fatalf("names: %v", r.Names())
	}
	got, err := r.AdaptRequest(CompatContext{}, []byte("x"))
	if err != nil || string(got) != "x32" {
		t.Fatalf("adapt: %q %v", got, err)
	}
	if !r.Unregister("a") || r.Unregister("a") || !reflect.DeepEqual(r.Names(), []string{"b"}) {
		t.Fatal("unregister failed")
	}
	r.Register(testAdapter{name: "failure", match: true, err: errors.New("failure")})
	if _, err := r.AdaptRequest(CompatContext{}, []byte("x")); err == nil {
		t.Fatal("expected adapter error")
	}
	var nilRegistry *CompatRegistry
	b := []byte("invalid json")
	got, err = nilRegistry.AdaptRequest(CompatContext{}, b)
	if err != nil || !bytes.Equal(got, b) {
		t.Fatal("nil registry passthrough")
	}
	empty := NewCompatRegistry()
	empty.Register(testAdapter{name: "unmatched"})
	got, err = empty.AdaptRequest(CompatContext{}, b)
	if err != nil || !bytes.Equal(got, b) {
		t.Fatal("unmatched passthrough")
	}
}

func TestMiniMaxMatch(t *testing.T) {
	a := minimaxAnthropicToolsAdapter{}
	for _, tc := range []struct {
		ctx  CompatContext
		want bool
	}{
		{CompatContext{Protocol: protocol.ProtocolAnthropic, ProviderID: " minimax-cn "}, true},
		{CompatContext{Protocol: protocol.ProtocolAnthropic, ProviderID: "MINIMAX"}, true},
		{CompatContext{Protocol: protocol.ProtocolAnthropic, PlanID: "minimax-cn"}, true},
		{CompatContext{Protocol: protocol.ProtocolAnthropic, PlanID: "minimax-coding"}, true},
		{CompatContext{Protocol: protocol.ProtocolAnthropic, BaseURL: "https://api.minimaxi.com/anthropic"}, true},
		{CompatContext{Protocol: protocol.ProtocolAnthropic, BaseURL: "https://api.minimax.io/anthropic"}, true},
		{CompatContext{Protocol: protocol.ProtocolOpenAIChat, ProviderID: "minimax"}, false},
		{CompatContext{Protocol: protocol.ProtocolAnthropic, ProviderID: "anthropic", BaseURL: "https://api.anthropic.com"}, false},
		{CompatContext{Protocol: protocol.ProtocolAnthropic, ProviderID: "zcode"}, false},
	} {
		if got := a.Match(tc.ctx); got != tc.want {
			t.Errorf("Match(%+v) = %v", tc.ctx, got)
		}
	}
}

func TestMiniMaxTools(t *testing.T) {
	a := minimaxAnthropicToolsAdapter{}
	input := `{"tools":[{"type":"advisor_20260301","name":"advisor"},{"type":"tool_search_tool_bm25_20251119","name":"search"},{"name":"one"},{"type":"custom","name":"two","input_schema":null},{"name":"three","input_schema":{}},{"name":"valid","input_schema":{"type":"object"}},{"type":"server","name":"schema","input_schema":{"type":"object"}}],"tool_choice":{"type":"tool","name":"advisor"},"thinking":{"type":"adaptive"},"output_config":{"effort":"high"},"context_management":{"edits":[]}}`
	out, err := a.AdaptRequest(CompatContext{}, []byte(input))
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
	out, err = a.AdaptRequest(CompatContext{}, all)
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
		got, err := a.AdaptRequest(CompatContext{}, []byte(body))
		if err != nil || string(got) != body {
			t.Fatalf("passthrough %s: %s %v", body, got, err)
		}
	}
}
