package rule

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/dop251/goja"
	"github.com/lidessen/crabbro/internal/shared"
)

const benchSmallScript = `
function rule(ctx) {
	if (ctx.request.method !== "POST") return { match: false };
	if (ctx.request.path !== "/v1/chat") return { match: false };
	return { match: true, actions: [{ type: "tag", params: { tags: ["chat"] } }] };
}
`

const benchComplexScript = `
function hasHeader(headers, name, expected) {
	var val = headers[name];
	return typeof val === "string" && val.indexOf(expected) >= 0;
}

function normalizePath(path) {
	return path.replace(/\/+/g, "/").replace(/\/$/, "");
}

function inspectBody(raw) {
	if (!raw || raw.length === 0) return { ok: false, model: "" };
	try {
		var parsed = JSON.parse(raw);
		return { ok: true, model: parsed.model || "", stream: !!parsed.stream };
	} catch (e) {
		return { ok: false, model: "" };
	}
}

function rule(ctx) {
	var req = ctx.request;
	var path = normalizePath(req.path);
	if (req.method !== "POST" || path.indexOf("/v1/") !== 0) {
		return { match: false };
	}
	if (!hasHeader(req.headers, "Content-Type", "application/json")) {
		return { match: false };
	}
	var info = inspectBody(req.body);
	if (!info.ok) {
		return { match: false };
	}
	var tags = ["api", "json"];
	if (info.model) tags.push("model:" + info.model);
	if (info.stream) tags.push("stream");
	return {
		match: true,
		actions: [{ type: "tag", params: { tags: tags } }],
		outputs: { model: info.model, stream: info.stream }
	};
}
`

// callScriptUncached reproduces the pre-cache execution path (compiling and
// running the script string via vm.RunString on every call) for benchmarking.
func (e *RuleEngine) callScriptUncached(script string, req *shared.Request, body string, phase *Phase, timeout time.Duration) (ruleOutput, map[string]any, error) {
	vm := goja.New()
	setupSandbox(vm)
	ctx := buildContext(req, body, phase)
	if err := vm.Set("ctx", ctx); err != nil {
		return ruleOutput{}, nil, fmt.Errorf("failed to set context: %v", err)
	}
	processedScript := preprocessScript(script)
	var timer *time.Timer
	if timeout > 0 {
		timer = time.AfterFunc(timeout, func() {
			vm.Interrupt("rule execution timeout")
		})
		defer timer.Stop()
	}
	if _, err := vm.RunString(processedScript); err != nil {
		return ruleOutput{}, nil, fmt.Errorf("script error: %v", err)
	}
	ruleFn := getRuleFunction(vm)
	if ruleFn == nil {
		return ruleOutput{}, nil, fmt.Errorf("rule entry point not found: define __rule__ or rule function")
	}
	resultVal, err := ruleFn(goja.Undefined(), vm.ToValue(ctx))
	if err != nil {
		return ruleOutput{}, nil, fmt.Errorf("rule execution error: %v", err)
	}
	exported := resultVal.Export()
	resultJSON, err := json.Marshal(exported)
	if err != nil {
		return ruleOutput{}, nil, fmt.Errorf("result serialization error: %v", err)
	}
	if len(resultJSON) > MaxSerializedResultLen {
		return ruleOutput{}, nil, fmt.Errorf("rule result exceeds max size (%d bytes)", MaxSerializedResultLen)
	}
	var out ruleOutput
	if err := json.Unmarshal(resultJSON, &out); err != nil {
		return ruleOutput{}, nil, fmt.Errorf("result format error: %v", err)
	}
	for i := range out.Actions {
		out.Actions[i].liftFlatParams()
	}
	var outputs map[string]any
	if m, ok := exported.(map[string]any); ok {
		if o, ok := m["outputs"].(map[string]any); ok {
			outputs = o
		}
	}
	return out, outputs, nil
}

func BenchmarkCallScript(b *testing.B) {
	e := NewRuleEngine()
	req := newTestRequest()
	body := `{"model":"gpt-4o","stream":true}`

	cases := []struct {
		name   string
		script string
	}{
		{name: "Small", script: benchSmallScript},
		{name: "Complex", script: benchComplexScript},
	}

	for _, tc := range cases {
		b.Run(tc.name+"/Uncached", func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				out, _, err := e.callScriptUncached(tc.script, req, body, nil, shared.DefaultRuleTimeout)
				if err != nil || !out.Match {
					b.Fatalf("unexpected result: out=%+v err=%v", out, err)
				}
			}
		})

		b.Run(tc.name+"/Cached", func(b *testing.B) {
			// Warm cache before timing.
			if out, _, err := e.callScript(tc.script, req, body, nil, shared.DefaultRuleTimeout); err != nil || !out.Match {
				b.Fatalf("warmup failed: out=%+v err=%v", out, err)
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				out, _, err := e.callScript(tc.script, req, body, nil, shared.DefaultRuleTimeout)
				if err != nil || !out.Match {
					b.Fatalf("unexpected result: out=%+v err=%v", out, err)
				}
			}
		})
	}
}

func BenchmarkEvaluate_GojaRule(b *testing.B) {
	e := NewRuleEngine()
	req := newTestRequest()
	body := `{"model":"gpt-4o","stream":true}`
	doc := yamlRun(benchComplexScript)

	// Warm caches before timing.
	if res := e.Evaluate(doc, req, body, shared.DefaultRuleTimeout); res.Error != "" || !res.Matched {
		b.Fatalf("warmup failed: %+v", res)
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		res := e.Evaluate(doc, req, body, shared.DefaultRuleTimeout)
		if res.Error != "" || !res.Matched {
			b.Fatalf("unexpected result: %+v", res)
		}
	}
}
