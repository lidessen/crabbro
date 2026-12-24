package rule

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dop251/goja"
	"github.com/lidessen/crabbro/internal/shared"
)

func TestProgramCache_HitAndScriptUpdate(t *testing.T) {
	cache := newProgramCache(8)

	scriptV1 := `function rule(ctx) { return { match: ctx.request.path === "/v1" }; }`
	scriptV1Whitespace := "\n  " + scriptV1 + "  \n"
	scriptV2 := `function rule(ctx) { return { match: ctx.request.path === "/v2" }; }`

	p1, err := cache.get(scriptV1)
	if err != nil {
		t.Fatalf("compile v1 failed: %v", err)
	}
	p1Again, err := cache.get(scriptV1)
	if err != nil {
		t.Fatalf("compile v1 again failed: %v", err)
	}
	if p1 != p1Again {
		t.Fatal("expected cache hit to return identical *goja.Program pointer")
	}

	p1Trimmed, err := cache.get(scriptV1Whitespace)
	if err != nil {
		t.Fatalf("compile v1 with surrounding whitespace failed: %v", err)
	}
	if p1 != p1Trimmed {
		t.Fatal("expected whitespace-equivalent script to hit the same cached program")
	}

	p2, err := cache.get(scriptV2)
	if err != nil {
		t.Fatalf("compile v2 failed: %v", err)
	}
	if p2 == p1 {
		t.Fatal("expected updated script to miss cache and compile a new *goja.Program")
	}
	if got := cache.len(); got != 2 {
		t.Fatalf("expected cache size 2, got %d", got)
	}
}

func TestProgramCache_BoundedLRUEviction(t *testing.T) {
	cache := newProgramCache(3)

	s1 := `function rule(ctx) { return { match: true, outputs: { v: 1 } }; }`
	s2 := `function rule(ctx) { return { match: true, outputs: { v: 2 } }; }`
	s3 := `function rule(ctx) { return { match: true, outputs: { v: 3 } }; }`
	s4 := `function rule(ctx) { return { match: true, outputs: { v: 4 } }; }`

	p1, err := cache.get(s1)
	if err != nil {
		t.Fatalf("compile s1: %v", err)
	}
	if _, err := cache.get(s2); err != nil {
		t.Fatalf("compile s2: %v", err)
	}
	p3, err := cache.get(s3)
	if err != nil {
		t.Fatalf("compile s3: %v", err)
	}
	if got := cache.len(); got != 3 {
		t.Fatalf("expected len 3, got %d", got)
	}

	// Touch s1 so s2 becomes least recently used.
	p1Hit, err := cache.get(s1)
	if err != nil {
		t.Fatalf("hit s1: %v", err)
	}
	if p1Hit != p1 {
		t.Fatal("expected s1 to still be cached")
	}

	// Inserting s4 must evict s2 while keeping s1 and s3.
	p4, err := cache.get(s4)
	if err != nil {
		t.Fatalf("compile s4: %v", err)
	}
	if got := cache.len(); got != 3 {
		t.Fatalf("expected cache to remain bounded at 3, got %d", got)
	}

	if p1After, err := cache.get(s1); err != nil || p1After != p1 {
		t.Fatalf("expected s1 to remain cached after evicting s2 (err=%v)", err)
	}
	if p3After, err := cache.get(s3); err != nil || p3After != p3 {
		t.Fatalf("expected s3 to remain cached after evicting s2 (err=%v)", err)
	}
	if p4After, err := cache.get(s4); err != nil || p4After != p4 {
		t.Fatalf("expected s4 to remain cached (err=%v)", err)
	}

	// s1, s3, s4 are all recently used; re-inserting s2 must now evict s1 and stay bounded.
	if _, err := cache.get(s2); err != nil {
		t.Fatalf("recompile s2: %v", err)
	}
	if got := cache.len(); got != 3 {
		t.Fatalf("expected cache to remain bounded at 3 after reinserting s2, got %d", got)
	}
	p1Recompiled, err := cache.get(s1)
	if err != nil {
		t.Fatalf("recompile s1: %v", err)
	}
	if p1Recompiled == p1 {
		t.Fatal("expected s1 to have been evicted and recompiled")
	}
}

func TestProgramCache_ZeroMaxDisablesCaching(t *testing.T) {
	cache := newProgramCache(0)
	script := `function rule(ctx) { return { match: true }; }`

	p1, err := cache.get(script)
	if err != nil {
		t.Fatalf("first compile failed: %v", err)
	}
	p2, err := cache.get(script)
	if err != nil {
		t.Fatalf("second compile failed: %v", err)
	}
	if cache.len() != 0 {
		t.Fatalf("expected 0 cached entries when max=0, got %d", cache.len())
	}
	if p1 == p2 {
		t.Fatal("expected distinct *goja.Program instances when caching is disabled")
	}
}

func TestProgramCache_CompileErrorNotCached(t *testing.T) {
	cache := newProgramCache(4)
	bad := `function rule(ctx) { return { match: ; }; }`

	if _, err := cache.get(bad); err == nil {
		t.Fatal("expected compile error for invalid syntax")
	}
	if got := cache.len(); got != 0 {
		t.Fatalf("expected compile errors not to be cached, got len=%d", got)
	}

	e := NewRuleEngine()
	_, _, err := e.callScript(bad, newTestRequest(), "", nil, shared.DefaultRuleTimeout)
	if err == nil || !strings.HasPrefix(err.Error(), "script error:") {
		t.Fatalf("expected script error prefix, got: %v", err)
	}
}

func TestEvaluate_ScriptUpdateInvalidatesCachedProgram(t *testing.T) {
	e := NewRuleEngine()
	req := newTestRequest()

	ruleV1 := yamlRun(`function rule(ctx) { return { match: false }; }`)
	ruleV2 := yamlRun(`function rule(ctx) { return { match: true, actions: [{ type: "tag", params: { tags: ["updated"] } }] }; }`)

	r1 := e.Evaluate(ruleV1, req, "", shared.DefaultRuleTimeout)
	if r1.Error != "" || r1.Matched {
		t.Fatalf("expected v1 match=false with no error, got matched=%v err=%q", r1.Matched, r1.Error)
	}

	r2 := e.Evaluate(ruleV2, req, "", shared.DefaultRuleTimeout)
	if r2.Error != "" || !r2.Matched {
		t.Fatalf("expected v2 match=true with no error, got matched=%v err=%q", r2.Matched, r2.Error)
	}
	if len(r2.Actions) != 1 || r2.Actions[0].Type != shared.ActionTag {
		t.Fatalf("expected tag action from updated rule, got %+v", r2.Actions)
	}
}

func TestEvaluate_CachedProgramSandboxIsolation(t *testing.T) {
	e := NewRuleEngine()
	req := newTestRequest()

	script := `
		var count = (typeof count === "number" ? count : 0) + 1;
		function rule(ctx) {
			var leaked = typeof globalThis.sentinel !== "undefined";
			globalThis.sentinel = ctx.request.body;
			var protoLeaked = Array.prototype.crabbroTest === "dirty";
			Array.prototype.crabbroTest = "dirty";
			var matches = count === 1 && !leaked && !protoLeaked;
			return { match: matches, outputs: { count: count, leaked: leaked, protoLeaked: protoLeaked } };
		}
	`
	doc := yamlRun(script)

	first := e.Evaluate(doc, req, "req-1", shared.DefaultRuleTimeout)
	if first.Error != "" || !first.Matched {
		t.Fatalf("first eval should be isolated and match=true, got matched=%v err=%q stages=%+v", first.Matched, first.Error, first.Stages)
	}
	second := e.Evaluate(doc, req, "req-2", shared.DefaultRuleTimeout)
	if second.Error != "" || !second.Matched {
		t.Fatalf("second eval with cached program leaked runtime state: matched=%v err=%q stages=%+v", second.Matched, second.Error, second.Stages)
	}
}

func TestCallScript_CachedProgramTimeoutAndRecovery(t *testing.T) {
	e := NewRuleEngine()
	req := newTestRequest()

	script := `
		function rule(ctx) {
			if (ctx.request.body === "spin") {
				while (true) {}
			}
			return { match: true, outputs: { ok: true } };
		}
	`

	// Warm the cache with a normal execution.
	out, outputs, err := e.callScript(script, req, "ok", nil, 100*time.Millisecond)
	if err != nil || !out.Match || outputs["ok"] != true {
		t.Fatalf("initial call failed: out=%+v outputs=%+v err=%v", out, outputs, err)
	}

	progBefore, err := defaultProgramCache.get(script)
	if err != nil {
		t.Fatalf("expected cached program: %v", err)
	}

	// Trigger interrupt timeout against the cached program.
	_, _, err = e.callScript(script, req, "spin", nil, 40*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "rule execution timeout") {
		t.Fatalf("expected rule execution timeout error, got: %v", err)
	}

	// Confirm the cached program is unchanged and still executes cleanly.
	progAfter, err := defaultProgramCache.get(script)
	if err != nil {
		t.Fatalf("expected cached program after timeout: %v", err)
	}
	if progAfter != progBefore {
		t.Fatal("expected timeout not to evict or replace the cached program")
	}

	out, outputs, err = e.callScript(script, req, "ok", nil, 100*time.Millisecond)
	if err != nil || !out.Match || outputs["ok"] != true {
		t.Fatalf("recovery call after timeout failed: out=%+v outputs=%+v err=%v", out, outputs, err)
	}
}

func TestCallScript_ColdMissCountsCompileAgainstTimeout(t *testing.T) {
	e := NewRuleEngine()
	req := newTestRequest()

	t.Run("exhausted during compile", func(t *testing.T) {
		cache := newProgramCache(4)
		cache.compile = func(name, src string, strict bool) (*goja.Program, error) {
			time.Sleep(60 * time.Millisecond)
			return goja.Compile(name, src, strict)
		}

		script := `function rule(ctx) { return { match: true, actions: [{ type: "tag", params: { tags: ["late"] } }] }; }`
		_, _, err := e.callScriptWithCache(cache, script, req, "", nil, 25*time.Millisecond)
		if err == nil || !strings.Contains(err.Error(), "rule execution timeout") {
			t.Fatalf("expected rule execution timeout when compile exhausts budget, got: %v", err)
		}
	})

	t.Run("partial budget remains after compile", func(t *testing.T) {
		cache := newProgramCache(4)
		cache.compile = func(name, src string, strict bool) (*goja.Program, error) {
			time.Sleep(80 * time.Millisecond)
			return goja.Compile(name, src, strict)
		}

		// Spins for 80ms: exceeds the ~40ms left after compile on a cold miss,
		// but succeeds within the full 120ms budget once the program is cached.
		script := `
			function rule(ctx) {
				var end = Date.now() + 80;
				while (Date.now() < end) {}
				return { match: true, outputs: { ok: true } };
			}
		`

		start := time.Now()
		_, _, err := e.callScriptWithCache(cache, script, req, "", nil, 120*time.Millisecond)
		elapsed := time.Since(start)
		if err == nil || !strings.Contains(err.Error(), "rule execution timeout") {
			t.Fatalf("expected timeout using remaining budget after compile, got: %v (elapsed=%v)", err, elapsed)
		}
		if elapsed >= 180*time.Millisecond {
			t.Fatalf("cold miss exceeded combined compile+execution deadline budget: elapsed=%v", elapsed)
		}

		// Warm cache hit skips compilation and completes within the same 120ms timeout.
		out, outputs, err := e.callScriptWithCache(cache, script, req, "", nil, 120*time.Millisecond)
		if err != nil || !out.Match || outputs["ok"] != true {
			t.Fatalf("expected warm hit to succeed within 120ms budget: out=%+v outputs=%+v err=%v", out, outputs, err)
		}
	})
}

func TestEvaluate_ConcurrentCachedExecution(t *testing.T) {
	e := NewRuleEngine()
	doc := yamlRun(`
		function rule(ctx) {
			var match = ctx.request.body.indexOf("match:") === 0;
			return {
				match: match,
				actions: match ? [{ type: "tag", params: { tags: [ctx.request.body] } }] : []
			};
		}
	`)

	const workers = 16
	const iters = 25
	var wg sync.WaitGroup
	errCh := make(chan error, workers*iters)

	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < iters; i++ {
				wantMatch := (id+i)%2 == 0
				body := fmt.Sprintf("skip:%d:%d", id, i)
				if wantMatch {
					body = fmt.Sprintf("match:%d:%d", id, i)
				}
				res := e.Evaluate(doc, newTestRequest(), body, shared.DefaultRuleTimeout)
				if res.Error != "" {
					errCh <- fmt.Errorf("worker %d iter %d unexpected error: %s", id, i, res.Error)
					return
				}
				if res.Matched != wantMatch {
					errCh <- fmt.Errorf("worker %d iter %d got matched=%v want %v", id, i, res.Matched, wantMatch)
					return
				}
				if wantMatch {
					if len(res.Actions) != 1 {
						errCh <- fmt.Errorf("worker %d iter %d got %d actions, want 1", id, i, len(res.Actions))
						return
					}
					tags, ok := res.Actions[0].Params["tags"].([]string)
					if !ok || len(tags) != 1 || tags[0] != body {
						errCh <- fmt.Errorf("worker %d iter %d got tags=%#v want [%s]", id, i, res.Actions[0].Params["tags"], body)
						return
					}
				}
			}
		}(w)
	}

	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Error(err)
	}
}

func TestProgramCache_ConcurrentChurnBounded(t *testing.T) {
	const maxEntries = 8
	cache := newProgramCache(maxEntries)

	var wg sync.WaitGroup
	for w := 0; w < 12; w++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 60; i++ {
				// Mix hot scripts, churning scripts, and invalid scripts.
				var script string
				switch i % 5 {
				case 0:
					script = `function rule(ctx) { return { match: true }; }`
				case 1:
					script = `function rule(ctx) { return { match: ; }; }`
				default:
					script = fmt.Sprintf(`function rule(ctx) { return { match: %d === %d }; }`, id*100+i, id*100+i)
				}
				_, err := cache.get(script)
				if i%5 == 1 && err == nil {
					t.Errorf("expected compile error for invalid script")
				}
				if i%5 != 1 && err != nil {
					t.Errorf("unexpected compile error: %v", err)
				}
				if n := cache.len(); n > maxEntries {
					t.Errorf("cache exceeded bound: got %d > %d", n, maxEntries)
				}
			}
		}(w)
	}
	wg.Wait()

	if n := cache.len(); n > maxEntries {
		t.Fatalf("final cache size exceeded bound: got %d > %d", n, maxEntries)
	}
}
