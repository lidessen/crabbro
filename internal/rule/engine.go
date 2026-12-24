package rule

import (
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dop251/goja"
	"github.com/lidessen/crabbro/internal/shared"
)

// RuleEngine executes JavaScript rules in isolated Goja VMs.
//
// The engine creates a fresh VM per evaluation, sandboxes it, injects the
// request context as a global `ctx` object, runs the script, and validates
// the output. No runtime state is shared across evaluations.
//
// The JS context object shape is:
//
//	ctx = { request: { method, scheme, host, path, query, url,
//	    headers: { "Header-Name": "value" }, body, clientAddr } }
type RuleEngine struct {
	// Runtime calls plugins. Nil means a plugin uses stage fails the rule.
	Runtime Runtime
}

// Result is the validated outcome of a single rule evaluation.
type Result struct {
	Matched     bool                `json:"matched"`
	Actions     []shared.RuleAction `json:"actions,omitempty"`
	DurationMs  int64               `json:"durationMs"`
	Error       string              `json:"error,omitempty"`
	SchemaValid bool                `json:"schemaValid"`
	SchemaErrs  []string            `json:"schemaErrors,omitempty"`
	// HasResponsePipeline tells the proxy whether the document has response stages.
	HasResponsePipeline bool `json:"-"`
	// Format identifies the rule document format.
	Format string              `json:"format,omitempty"`
	Stages []shared.StageTrace `json:"stages,omitempty"`
	Vars   map[string]any      `json:"vars,omitempty"`
}

// Runtime is the plugin host a YAML pipeline calls for uses, tools, and secrets.
type Runtime interface {
	Invoke(ctx context.Context, req InvokeRequest) (InvokeResult, error)
	Secret(plugin, instance, name string) (string, error)
	HasInstance(plugin, instance string) bool
}

// InvokeRequest is one plugin call. Kind is "uses", "tool", "hook", or "middleware".
type InvokeRequest struct {
	Plugin     string
	Instance   string
	Capability string
	Kind       string
	With       map[string]any
	Env        map[string]any
	Payload    map[string]any
	Timeout    time.Duration
	ExchangeID string
}

// InvokeResult is the validated plugin reply.
type InvokeResult struct {
	Outputs map[string]any
	Actions []shared.RuleAction
	Effect  string
	Match   bool
}

// NewRuleEngine creates a RuleEngine.
func NewRuleEngine() *RuleEngine {
	return &RuleEngine{}
}

// Evaluate executes a rule script against the given request snapshot and
// returns the validated result.
//
// The script should export a default function that receives a context object
// with the request details. The function must return { match: bool, actions?: [] }.
//
// script   — the JavaScript source code.
// req      — the captured HTTP request metadata.
// body     — the request body content (empty string if unavailable).
// timeout  — per-rule execution deadline; 0 means no timeout.
// Phase is an optional response or WebSocket frame passed to a later evaluation.
type Phase struct {
	HasResponse           bool
	ResponseStatus        int
	ResponseHeaders       map[string]string
	ResponseBody          string
	ResponseBodyTruncated bool
	Frame                 *shared.FrameView
	// Extra is copied onto the Goja context for a run stage (vars, pipeline, env).
	Extra map[string]any
}

// EvaluatePhase is Evaluate with a response view or a WebSocket frame.
func (e *RuleEngine) EvaluatePhase(script string, req *shared.Request, body string, phase *Phase, timeout time.Duration) Result {
	return e.dispatch(script, req, body, phase, timeout)
}

func (e *RuleEngine) Evaluate(script string, req *shared.Request, body string, timeout time.Duration) Result {
	return e.dispatch(script, req, body, nil, timeout)
}

// compiled is a rule script parsed and checked once: the document, and the
// diagnostics that stop it from running. A rule is evaluated for every
// exchange that reaches it, so none of this is repeated per request.
type compiled struct {
	doc      *Document
	parseErr error
	schema   []Diagnostic
	semantic []Diagnostic
}

// maxCompiled bounds the cache. Scripts are immutable strings, so an entry
// never goes stale; when the cache is full it starts over.
const maxCompiled = 1024

var compileCache sync.Map // [32]byte (sha256 of the script) -> *compiled

var compileCount atomic.Int64

func compileScript(script string) *compiled {
	key := sha256.Sum256([]byte(script))
	if v, ok := compileCache.Load(key); ok {
		return v.(*compiled)
	}
	c := &compiled{}
	c.doc, c.parseErr = ParseYAML(script)
	if c.parseErr == nil {
		c.schema = schemaDiagnostics(script)
		if len(c.schema) == 0 {
			c.semantic = semanticDiagnostics(c.doc, true, nil)
		}
	}
	if compileCount.Add(1) > maxCompiled {
		compileCache.Range(func(k, _ any) bool { compileCache.Delete(k); return true })
		compileCount.Store(1)
	}
	compileCache.Store(key, c)
	return c
}

func (e *RuleEngine) dispatch(script string, req *shared.Request, body string, phase *Phase, timeout time.Duration) Result {
	c := compileScript(script)
	if c.parseErr != nil {
		return evalError(time.Now(), notYAMLMessage(c.parseErr))
	}
	if len(c.schema) > 0 {
		return Result{
			Format: "yaml", DurationMs: 0, SchemaValid: false,
			Error: c.schema[0].Error(), SchemaErrs: diagStrings(c.schema),
		}
	}
	return e.evalDocument(c.doc, c.semantic, req, body, phase, timeout)
}

// notYAMLMessage says a script that does not parse as a rule document is
// not legacy JavaScript anymore: rules are YAML, and old scripts go
// through crabbro rules migrate.
func notYAMLMessage(err error) string {
	return "rule scripts must be YAML rule v1 documents (legacy JavaScript is not supported; convert it with crabbro rules migrate): " + err.Error()
}

// maxCompiledPrograms bounds the compiled Goja program cache.
const maxCompiledPrograms = 1024

type programCacheEntry struct {
	key  [32]byte
	prog *goja.Program
}

// programCache is a concurrency-safe, bounded LRU cache of compiled Goja
// programs keyed by the SHA-256 digest of the preprocessed script source.
// Returned *goja.Program values are runtime-independent and safe for
// concurrent execution; callers must run each program in a fresh goja.Runtime.
type programCache struct {
	mu      sync.Mutex
	max     int
	compile func(name, src string, strict bool) (*goja.Program, error)
	entries map[[32]byte]*list.Element
	order   *list.List // front = most recently used, back = least recently used
}

func newProgramCache(max int) *programCache {
	return &programCache{
		max:     max,
		compile: goja.Compile,
		entries: make(map[[32]byte]*list.Element),
		order:   list.New(),
	}
}

var defaultProgramCache = newProgramCache(maxCompiledPrograms)

func (c *programCache) get(script string) (*goja.Program, error) {
	processed := preprocessScript(script)
	key := sha256.Sum256([]byte(processed))

	if c.max > 0 {
		c.mu.Lock()
		if el, ok := c.entries[key]; ok {
			c.order.MoveToFront(el)
			prog := el.Value.(*programCacheEntry).prog
			c.mu.Unlock()
			return prog, nil
		}
		c.mu.Unlock()
	}

	prog, err := c.compile("", processed, false)
	if err != nil {
		return nil, err
	}

	if c.max <= 0 {
		return prog, nil
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.entries[key]; ok {
		c.order.MoveToFront(el)
		return el.Value.(*programCacheEntry).prog, nil
	}
	el := c.order.PushFront(&programCacheEntry{key: key, prog: prog})
	c.entries[key] = el
	for len(c.entries) > c.max {
		oldest := c.order.Back()
		if oldest == nil {
			break
		}
		c.order.Remove(oldest)
		delete(c.entries, oldest.Value.(*programCacheEntry).key)
	}
	return prog, nil
}

func (c *programCache) len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.entries)
}

// callScript runs a Goja script and returns the raw result. The script text
// is not an expression expansion site.
func (e *RuleEngine) callScript(script string, req *shared.Request, body string, phase *Phase, timeout time.Duration) (ruleOutput, map[string]any, error) {
	return e.callScriptWithCache(defaultProgramCache, script, req, body, phase, timeout)
}

func (e *RuleEngine) callScriptWithCache(cache *programCache, script string, req *shared.Request, body string, phase *Phase, timeout time.Duration) (ruleOutput, map[string]any, error) {
	var deadline time.Time
	if timeout > 0 {
		deadline = time.Now().Add(timeout)
	}
	prog, err := cache.get(script)
	if err != nil {
		return ruleOutput{}, nil, fmt.Errorf("script error: %v", err)
	}
	if timeout > 0 && time.Until(deadline) <= 0 {
		return ruleOutput{}, nil, fmt.Errorf("script error: rule execution timeout")
	}
	vm := goja.New()
	setupSandbox(vm)
	ctx := buildContext(req, body, phase)
	if err := vm.Set("ctx", ctx); err != nil {
		return ruleOutput{}, nil, fmt.Errorf("failed to set context: %v", err)
	}
	var timer *time.Timer
	if timeout > 0 {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return ruleOutput{}, nil, fmt.Errorf("script error: rule execution timeout")
		}
		timer = time.AfterFunc(remaining, func() {
			vm.Interrupt("rule execution timeout")
		})
		defer timer.Stop()
	}
	if _, err := vm.RunProgram(prog); err != nil {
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

// preprocessScript converts ES module export syntax to a form Goja can
// evaluate. Goja does not support ES module syntax natively, so we
// transform export default declarations into variable assignments.
//
//	export default function(ctx) { ... }     → var __rule__ = function(ctx) { ... }
//	export default function name(ctx) {...}  → var __rule__ = function name(ctx) {...}
//	export default (ctx) => { ... }          → var __rule__ = (ctx) => { ... }
//	export default <expr>                    → var __rule__ = <expr>
//
// Scripts without export default are used as-is; the engine looks for a
// top-level function named __rule__ or rule.
func preprocessScript(script string) string {
	s := strings.TrimSpace(script)
	if !strings.HasPrefix(s, "export default") {
		return s
	}
	body := strings.TrimPrefix(s, "export default ")
	return "var __rule__ = " + body
}

// getRuleFunction looks up the rule entry point in the Goja runtime.
// It tries "__rule__" first, then "rule" as a fallback.
func getRuleFunction(vm *goja.Runtime) goja.Callable {
	for _, name := range []string{"__rule__", "rule"} {
		if v := vm.Get(name); v != nil && !goja.IsUndefined(v) && v != goja.Null() {
			if fn, ok := goja.AssertFunction(v); ok {
				return fn
			}
		}
	}
	return nil
}

// setupSandbox configures a Goja runtime with security constraints.
//
// Goja's default runtime is already isolated from the filesystem, network,
// and process environment. This function adds console.log as a safe no-op.
func setupSandbox(vm *goja.Runtime) {
	_ = vm.Set("console", map[string]any{
		"log": func(goja.FunctionCall) goja.Value {
			return goja.Undefined()
		},
	})
}

// buildContext constructs the JS context object from a Request and optional body.
// Returns a map so Goja creates the exact property structure we need.
func buildContext(req *shared.Request, body string, phase *Phase) map[string]any {
	headers := make(map[string]any)
	if req != nil {
		for k, v := range req.RequestHeaders {
			headers[k] = v
		}
	}
	ctx := map[string]any{
		"request": map[string]any{
			"method":     req.Method,
			"scheme":     req.Scheme,
			"host":       req.Host,
			"path":       req.Path,
			"query":      req.Query,
			"url":        req.URL,
			"headers":    headers,
			"body":       body,
			"clientAddr": req.ClientAddr,
		},
	}
	if phase != nil && phase.HasResponse {
		rh := make(map[string]any, len(phase.ResponseHeaders))
		for k, v := range phase.ResponseHeaders {
			rh[k] = v
		}
		ctx["response"] = map[string]any{
			"status":        phase.ResponseStatus,
			"headers":       rh,
			"body":          phase.ResponseBody,
			"bodyTruncated": phase.ResponseBodyTruncated,
		}
	}
	if phase != nil && phase.Frame != nil {
		ctx["frame"] = map[string]any{
			"direction": phase.Frame.Direction,
			"opcode":    phase.Frame.Opcode,
			"payload":   phase.Frame.Payload,
			"fin":       phase.Frame.Fin,
		}
	}
	if phase != nil {
		for k, v := range phase.Extra {
			ctx[k] = v
		}
	}
	return ctx
}

// evalError constructs a Result for a failed evaluation.
func evalError(start time.Time, errMsg string) Result {
	return Result{
		Matched:     false,
		DurationMs:  time.Since(start).Milliseconds(),
		Error:       errMsg,
		SchemaValid: false,
	}
}

// errString joins schema validation errors into a single error string.
func errString(errs []string) string {
	if len(errs) == 0 {
		return ""
	}
	return strings.Join(errs, "; ")
}
