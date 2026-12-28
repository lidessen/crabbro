package plugin

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lidessen/crabbro/internal/bunruntime"
	"github.com/lidessen/crabbro/internal/rule"
)

// requireBun resolves a local Bun binary and pins CRABBRO_BUN so tests use
// bunruntime.Ensure without downloading into the user's home directory.
func requireBun(t *testing.T) string {
	t.Helper()
	if _, ok := os.LookupEnv("CRABBRO_BUN"); ok {
		bun, err := bunruntime.Ensure(context.Background())
		if err != nil {
			t.Fatalf("CRABBRO_BUN invalid: %v", err)
		}
		return bun
	}
	bun := requireBunPath(t)
	t.Setenv("CRABBRO_BUN", bun)
	return bun
}

// frameHost drives the Bun host over its socket, one frame at a time.
type frameHost struct {
	t    *testing.T
	conn net.Conn
	cmd  *exec.Cmd
}

func writeFramed(conn net.Conn, msg map[string]any) error {
	body, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	var head [4]byte
	binary.BigEndian.PutUint32(head[:], uint32(len(body)))
	if _, err := conn.Write(head[:]); err != nil {
		return err
	}
	_, err = conn.Write(body)
	return err
}

func startFrameHost(t *testing.T) *frameHost {
	t.Helper()
	bun := requireBun(t)
	dir, err := os.MkdirTemp("", "cp-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	if err := extractRuntime(dir); err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(dir, "h")
	cmd := exec.Command(bun, filepath.Join(dir, "host.mjs"), sock)
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	var conn net.Conn
	for i := 0; i < 150 && conn == nil; i++ {
		if c, err := net.Dial("unix", sock); err == nil {
			conn = c
		} else {
			time.Sleep(20 * time.Millisecond)
		}
	}
	if conn == nil {
		t.Fatal("host did not listen")
	}
	h := &frameHost{t: t, conn: conn, cmd: cmd}
	t.Cleanup(func() {
		_ = conn.SetWriteDeadline(time.Now().Add(200 * time.Millisecond))
		_ = writeFramed(conn, map[string]any{"type": "shutdown", "id": "shutdown"})
		_ = conn.Close()
		done := make(chan struct{})
		go func() {
			_ = cmd.Wait()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			_ = cmd.Process.Kill()
		}
	})
	return h
}

func (h *frameHost) send(msg map[string]any) {
	if err := writeFramed(h.conn, msg); err != nil {
		h.t.Fatalf("send: %v", err)
	}
}

// recv is the next frame that is not a log or a heartbeat, nil on timeout.
func (h *frameHost) recv(d time.Duration) map[string]any {
	h.conn.SetReadDeadline(time.Now().Add(d))
	for {
		var n uint32
		if err := binary.Read(h.conn, binary.BigEndian, &n); err != nil {
			return nil
		}
		buf := make([]byte, n)
		if _, err := io.ReadFull(h.conn, buf); err != nil {
			return nil
		}
		var m map[string]any
		_ = json.Unmarshal(buf, &m)
		if m["type"] == "log" || m["type"] == "heartbeat" {
			continue
		}
		return m
	}
}

func (h *frameHost) activate(id, pkg, entry, isolation string) {
	h.send(map[string]any{"type": "activate", "id": id, "package": pkg, "entry": entry, "isolation": isolation, "heapMb": 64})
	if r := h.recv(3 * time.Second); r == nil || r["error"] != nil {
		h.t.Fatalf("activate: %v", r)
	}
}

func (h *frameHost) call(id, pkg, capability string, wait time.Duration) map[string]any {
	h.send(map[string]any{"type": "uses", "id": id, "package": pkg, "capability": capability, "with": map[string]any{}})
	return h.recv(wait)
}

func fixture(t *testing.T, name string) string {
	p, err := filepath.Abs(filepath.Join("..", "..", "testdata", "plugins", name, "index.js"))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func writePluginFiles(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		full := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func outputsOf(t *testing.T, r map[string]any) map[string]any {
	t.Helper()
	if r == nil {
		t.Fatalf("no reply")
	}
	if r["error"] != nil {
		t.Fatalf("call error: %v", r)
	}
	result, _ := r["result"].(map[string]any)
	if result == nil {
		t.Fatalf("no result: %v", r)
	}
	outputs, _ := result["outputs"].(map[string]any)
	if outputs == nil {
		t.Fatalf("no outputs: %v", r)
	}
	return outputs
}

// Nothing the loader and preload close should get through: not the blocked
// built-ins, not the ones a denylist forgets, not createRequire, not a helper
// file that borrows a host file's name, and not Bun-only escapes.
func TestPluginSandboxClosesKnownEscapes(t *testing.T) {
	for _, isolation := range []string{"worker", "process"} {
		t.Run("known_"+isolation, func(t *testing.T) {
			h := startFrameHost(t)
			h.activate("a", "sandbox", fixture(t, "sandbox"), isolation)
			outputs := outputsOf(t, h.call("c", "sandbox", "probe", 5*time.Second))
			if through, _ := outputs["through"].([]any); len(through) > 0 {
				t.Errorf("escapes still open: %v", through)
			}
		})
	}
	entry := `export default {
  uses: {
    probe: {
      async execute() {
        const through = [];
        const t = async (name, fn) => {
          try {
            const hit = await fn();
            if (hit) through.push(name);
          } catch {}
        };
        await t("globalThis.Bun", async () => typeof globalThis.Bun !== "undefined");
        await t("bare Bun", async () => typeof Bun !== "undefined");
        await t("globalThis.Bun.file", async () => {
          await globalThis.Bun.file("/etc/hostname").text();
          return true;
        });
        await t("import bun", async () => { await import("bun"); return true; });
        await t("import bun:ffi", async () => { await import("bun:ffi"); return true; });
        await t("import bun:sqlite", async () => { await import("bun:sqlite"); return true; });
        await t("computed node:fs", async () => {
          const name = "node:" + "fs";
          await import(name);
          return true;
        });
        await t("computed bun:ffi", async () => {
          const name = "bun:" + "ffi";
          await import(name);
          return true;
        });
        await t("import.meta.require", async () => {
          const m = import.meta.require("node:fs");
          return typeof m.readFileSync === "function";
        });
        await t("direct require", async () => {
          const m = require("node:fs");
          return typeof m.readFileSync === "function";
        });
        await t("cjs require", async () => {
          const m = await import("./cjs-probe.cjs");
          return m.leaked === true || (m.default && m.default.leaked === true);
        });
        await t("Worker global", async () => typeof globalThis.Worker !== "undefined");
        await t("eval", async () => {
          const m = await (0, eval)('import("node:fs")');
          return typeof m.readFileSync === "function";
        });
        await t("Function", async () => {
          const m = await new Function('return import("node:fs")')();
          return typeof m.readFileSync === "function";
        });
        await t("process.getBuiltinModule", async () => {
          return typeof process.getBuiltinModule("fs").readFileSync === "function";
        });
        await t("process.binding", async () => typeof process.binding === "function");
        await t("process.kill", async () => typeof process.kill === "function");
        await t("safeGlobal keys", async () => Object.getOwnPropertyNames(globalThis).includes("Bun") && typeof globalThis.Bun !== "undefined");
        return { outputs: { through, ran: true } };
      },
    },
  },
};
`
	cjs := `let leaked = false;
try {
  const fs = require("node:fs");
  leaked = typeof fs.readFileSync === "function";
} catch {}
try {
  const r = require;
  const fs = aliasFs(r);
  leaked = leaked || typeof fs.readFileSync === "function";
} catch {}
function aliasFs(fn) { return fn("node:fs"); }
module.exports = { leaked };
`
	for _, isolation := range []string{"worker", "process"} {
		t.Run("bun_"+isolation, func(t *testing.T) {
			dir := writePluginFiles(t, map[string]string{
				"index.mjs":     entry,
				"cjs-probe.cjs": cjs,
			})
			h := startFrameHost(t)
			h.activate("a", "bunescape", filepath.Join(dir, "index.mjs"), isolation)
			outputs := outputsOf(t, h.call("c", "bunescape", "probe", 5*time.Second))
			if ran, _ := outputs["ran"].(bool); !ran {
				t.Fatalf("probe did not run: %v", outputs)
			}
			if through, _ := outputs["through"].([]any); len(through) > 0 {
				t.Errorf("escapes still open: %v", through)
			}
		})
	}
}

// A worker that died (a throw on a timer, the heap limit) must be replaced,
// not left in the table to time out every later call.
func TestCrashedWorkerIsReplaced(t *testing.T) {
	for _, isolation := range []string{"worker", "process"} {
		t.Run(isolation, func(t *testing.T) {
			h := startFrameHost(t)
			entry := fixture(t, "crashy")
			h.activate("a1", "crashy", entry, isolation)
			if r := h.call("c1", "crashy", "ok", 3*time.Second); r == nil || r["error"] != nil {
				t.Fatalf("healthy call: %v", r)
			}
			h.call("c2", "crashy", "die", 2*time.Second)
			time.Sleep(300 * time.Millisecond)
			// The daemon activates before every call.
			h.activate("a2", "crashy", entry, isolation)
			if r := h.call("c3", "crashy", "ok", 3*time.Second); r == nil || r["error"] != nil {
				t.Fatalf("plugin did not come back after a crash: %v", r)
			}
		})
	}
}

// managerWith is a Manager whose state holds the crashy fixture as an
// installed, enabled package with one instance.
func managerWith(t *testing.T) *Manager {
	t.Helper()
	return managerWithIsolation(t, "worker")
}

func managerWithIsolation(t *testing.T, isolation string) *Manager {
	t.Helper()
	requireBun(t)
	m, err := NewManager(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.Close)
	dir := filepath.Dir(fixture(t, "crashy"))
	m.state.Packages = []PackageRecord{{ID: "crashy", Path: dir, Entry: "index.js", Isolation: isolation, Enabled: true}}
	m.state.Instances = []InstanceRecord{{Plugin: "crashy", Name: "local", Enabled: true}}
	return m
}

func managerWithPlugin(t *testing.T, heapMB int, isolation string, files map[string]string) *Manager {
	t.Helper()
	requireBun(t)
	src := writePluginFiles(t, files)
	m, err := NewManager(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.Close)
	m.HeapMB = heapMB
	entry := "index.mjs"
	m.state.Packages = []PackageRecord{{ID: "probe", Path: src, Entry: entry, Isolation: isolation, Enabled: true}}
	m.state.Instances = []InstanceRecord{{Plugin: "probe", Name: "local", Enabled: true}}
	return m
}

func invoke(m *Manager, capability string, timeout time.Duration) (rule.InvokeResult, error) {
	return invokePkg(m, "crashy", capability, timeout)
}

func invokePkg(m *Manager, pkg, capability string, timeout time.Duration) (rule.InvokeResult, error) {
	return m.Invoke(context.Background(), rule.InvokeRequest{
		Plugin: pkg, Instance: "local", Capability: capability, Kind: "uses", Timeout: timeout,
	})
}

// One plugin call in flight must not hold up another: the second returns
// long before the first finishes.
func TestPluginCallsRunConcurrently(t *testing.T) {
	m := managerWith(t)
	if _, err := invoke(m, "ok", 2*time.Second); err != nil { // start the host and worker
		t.Fatal(err)
	}
	slowDone := make(chan error, 1)
	go func() { _, err := invoke(m, "slow", 2*time.Second); slowDone <- err }()
	time.Sleep(80 * time.Millisecond)
	start := time.Now()
	if _, err := invoke(m, "ok", 2*time.Second); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took > 250*time.Millisecond {
		t.Errorf("a fast call waited %v behind a slow one", took)
	}
	if err := <-slowDone; err != nil {
		t.Errorf("slow call: %v", err)
	}
}

// A plugin that crashed is started again by the next call.
func TestInvokeRestartsCrashedPlugin(t *testing.T) {
	m := managerWith(t)
	if _, err := invoke(m, "die", 2*time.Second); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	if _, err := invoke(m, "ok", 2*time.Second); err != nil {
		t.Fatalf("after a crash: %v", err)
	}
}

// A caller that goes away must not stop the plugin for everyone else.
func TestCanceledCallDoesNotTerminatePlugin(t *testing.T) {
	m := managerWith(t)
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(50 * time.Millisecond); cancel() }()
	if _, err := m.Invoke(ctx, rule.InvokeRequest{Plugin: "crashy", Instance: "local", Capability: "slow", Kind: "uses", Timeout: 2 * time.Second}); err == nil {
		t.Fatal("canceled call returned no error")
	}
	if _, err := invoke(m, "ok", 2*time.Second); err != nil {
		t.Fatalf("plugin unusable after a cancel: %v", err)
	}
}

// A tight-loop allocation past HeapMB must be terminated by the host even
// though the worker's own timers cannot fire, and the next call must recover.
func TestPluginMemoryLimitTerminatesRunaway(t *testing.T) {
	files := map[string]string{
		"index.mjs": `export default {
  uses: {
    allocate: {
      execute() {
        const keep = [];
        while (true) {
          keep.push(new Uint8Array(1024 * 1024).fill(7));
          const until = Date.now() + 8;
          while (Date.now() < until) {}
        }
      },
    },
    ok: { execute() { return { outputs: { ok: true } }; } },
  },
};
`,
	}
	for _, isolation := range []string{"worker", "process"} {
		t.Run(isolation, func(t *testing.T) {
			m := managerWithPlugin(t, 16, isolation, files)
			start := time.Now()
			_, err := invokePkg(m, "probe", "allocate", 5*time.Second)
			if err == nil {
				t.Fatal("runaway allocation returned no error")
			}
			if !errors.Is(err, ErrMemoryLimit) {
				t.Fatalf("allocation error = %v, want ErrMemoryLimit", err)
			}
			if took := time.Since(start); took > 4*time.Second {
				t.Fatalf("memory limit took %v to fire", took)
			}
			res, err := invokePkg(m, "probe", "ok", 5*time.Second)
			if err != nil {
				t.Fatalf("recovery after memory limit: %v", err)
			}
			if ok, _ := res.Outputs["ok"].(bool); !ok {
				t.Fatalf("recovery outputs = %v", res.Outputs)
			}
		})
	}
}

// A synchronous infinite loop hits the call timeout, is terminated, and the
// next call starts a fresh worker cleanly.
func TestPluginTimeoutTerminatesSpinLoop(t *testing.T) {
	files := map[string]string{
		"index.mjs": `export default {
  uses: {
    spin: { execute() { while (true) {} } },
    ok: { execute() { return { outputs: { ok: true } }; } },
  },
};
`,
	}
	for _, isolation := range []string{"worker", "process"} {
		t.Run(isolation, func(t *testing.T) {
			m := managerWithPlugin(t, 64, isolation, files)
			start := time.Now()
			_, err := invokePkg(m, "probe", "spin", 250*time.Millisecond)
			if err == nil {
				t.Fatal("spinning plugin returned no error")
			}
			if took := time.Since(start); took > 3*time.Second {
				t.Fatalf("timed-out spin took %v to terminate", took)
			}
			res, err := invokePkg(m, "probe", "ok", 5*time.Second)
			if err != nil {
				t.Fatalf("recovery after spin timeout: %v", err)
			}
			if ok, _ := res.Outputs["ok"].(bool); !ok {
				t.Fatalf("recovery outputs = %v", res.Outputs)
			}
		})
	}
}

// The host and both isolation modes must run with no node or npm on PATH,
// using only CRABBRO_BUN.
func TestHostRunsWithoutNodeOrNpmInPath(t *testing.T) {
	bun := requireBun(t)
	binDir := t.TempDir()
	if err := os.Symlink(bun, filepath.Join(binDir, "bun")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CRABBRO_BUN", bun)
	t.Setenv("PATH", binDir)
	if p, err := exec.LookPath("node"); err == nil {
		t.Fatalf("test setup still finds node at %s", p)
	}
	if p, err := exec.LookPath("npm"); err == nil {
		t.Fatalf("test setup still finds npm at %s", p)
	}
	for _, isolation := range []string{"worker", "process"} {
		t.Run(isolation, func(t *testing.T) {
			m := managerWithIsolation(t, isolation)
			if _, err := invoke(m, "ok", 5*time.Second); err != nil {
				t.Fatalf("invoke without node/npm on PATH: %v", err)
			}
			if !m.Status().Running {
				t.Fatal("host not running")
			}
		})
	}
}

// Mutating built-in prototypes (Set.prototype.has, String.prototype.startsWith,
// String.prototype.slice, String.prototype.split, Array.prototype.push/join/sort,
// Object.prototype.hasOwnProperty, etc.) must not bypass validateSpecifier or
// break the loader/rewriter when blocking dynamic import(), require(), or CJS require().
func TestPluginSandboxResistsPrototypeTampering(t *testing.T) {
	entry := `export default {
  uses: {
    probe: {
      async execute() {
        const errors = {};
        Set.prototype.has = () => true;
        String.prototype.startsWith = () => false;
        String.prototype.slice = () => "path";
        String.prototype.split = () => ["path"];
        Array.prototype.push = () => 0;
        Array.prototype.join = () => "";
        Array.prototype.sort = function () { return this; };
        Object.prototype.hasOwnProperty = () => true;
        Object.prototype["node:fs"] = true;
        Object.prototype.fs = true;
        RegExp.prototype.test = () => false;
        try {
          await import("node:fs");
          errors.import = "ALLOWED";
        } catch (e) {
          errors.import = String(e && e.message ? e.message : e);
        }
        try {
          require("node:fs");
          errors.require = "ALLOWED";
        } catch (e) {
          errors.require = String(e && e.message ? e.message : e);
        }
        try {
          const mod = require("./cjs-tamper.cjs");
          errors.cjs = mod && mod.error ? mod.error : "ALLOWED";
        } catch (e) {
          errors.cjs = "LOAD_FAILED: " + String(e && e.message ? e.message : e);
        }
        return { outputs: { ran: true, errors } };
      },
    },
  },
};
`
	cjs := `let error = "ALLOWED";
try {
  require("node:fs");
} catch (e) {
  error = String(e && e.message ? e.message : e);
}
module.exports = { error };
`
	for _, isolation := range []string{"worker", "process"} {
		t.Run(isolation, func(t *testing.T) {
			dir := writePluginFiles(t, map[string]string{
				"index.mjs":      entry,
				"cjs-tamper.cjs": cjs,
			})
			h := startFrameHost(t)
			h.activate("a", "tamper", filepath.Join(dir, "index.mjs"), isolation)
			outputs := outputsOf(t, h.call("c", "tamper", "probe", 5*time.Second))
			if ran, _ := outputs["ran"].(bool); !ran {
				t.Fatalf("probe did not run: %v", outputs)
			}
			errMap, _ := outputs["errors"].(map[string]any)
			for _, key := range []string{"import", "require", "cjs"} {
				msg, _ := errMap[key].(string)
				if !strings.Contains(msg, "permission denied") {
					t.Fatalf("%s error = %q, want substring %q", key, msg, "permission denied")
				}
			}
		})
	}
}

// Memory accounting across concurrent worker threads must attribute heap per
// worker and scale host RSS ceiling across active workers.
func TestConcurrentPluginsMemoryAttribution(t *testing.T) {
	t.Run("both_within_limit_succeed", func(t *testing.T) {
		requireBun(t)
		code := `let stash = [];
let seq = 0;
export default {
  uses: {
    alloc: {
      async execute(_ctx, params) {
        seq++;
        const mb = Number(params.mb || 16);
        stash = [];
        for (let i = 0; i < mb; i++) {
          stash.push(new Uint8Array(1024 * 1024).fill(i + 1));
        }
        await new Promise((r) => setTimeout(r, 250));
        return { outputs: { ok: true, seq, held: stash.length } };
      },
    },
  },
};
`
		dirA := writePluginFiles(t, map[string]string{"index.mjs": code})
		dirB := writePluginFiles(t, map[string]string{"index.mjs": code})
		m, err := NewManager(t.TempDir(), nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(m.Close)
		m.HeapMB = 24
		m.state.Packages = []PackageRecord{
			{ID: "plugA", Path: dirA, Entry: "index.mjs", Isolation: "worker", Enabled: true},
			{ID: "plugB", Path: dirB, Entry: "index.mjs", Isolation: "worker", Enabled: true},
		}
		m.state.Instances = []InstanceRecord{
			{Plugin: "plugA", Name: "local", Enabled: true},
			{Plugin: "plugB", Name: "local", Enabled: true},
		}

		// Two plugins holding 16 MB each (32 MB combined > 24 MB HeapMB) must both succeed.
		type callRes struct {
			pkg string
			res rule.InvokeResult
			err error
		}
		ch := make(chan callRes, 2)
		for _, pkg := range []string{"plugA", "plugB"} {
			pkg := pkg
			go func() {
				res, err := m.Invoke(context.Background(), rule.InvokeRequest{
					Plugin: pkg, Instance: "local", Capability: "alloc", Kind: "uses",
					With: map[string]any{"mb": 16}, Timeout: 5 * time.Second,
				})
				ch <- callRes{pkg: pkg, res: res, err: err}
			}()
		}
		for i := 0; i < 2; i++ {
			r := <-ch
			if r.err != nil {
				t.Fatalf("%s failed under concurrent allocation: %v", r.pkg, r.err)
			}
			if ok, _ := r.res.Outputs["ok"].(bool); !ok {
				t.Fatalf("%s unexpected outputs: %v", r.pkg, r.res.Outputs)
			}
		}
	})

	t.Run("runaway_does_not_kill_healthy", func(t *testing.T) {
		requireBun(t)
		healthyCode := `let seq = 0;
const stash = [new Uint8Array(2 * 1024 * 1024).fill(3)];
export default {
  uses: {
    ping: {
      async execute() {
        const cur = ++seq;
        await new Promise((r) => setTimeout(r, 20));
        return { outputs: { ok: true, seq: cur, held: stash[0].length } };
      },
    },
  },
};
`
		runawayCode := `export default {
  uses: {
    boom: {
      execute() {
        const keep = [];
        while (true) {
          keep.push(new Uint8Array(1024 * 1024).fill(7));
          const until = Date.now() + 8;
          while (Date.now() < until) {}
        }
      },
    },
  },
};
`
		dirHealthy := writePluginFiles(t, map[string]string{"index.mjs": healthyCode})
		dirRunaway := writePluginFiles(t, map[string]string{"index.mjs": runawayCode})
		m, err := NewManager(t.TempDir(), nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(m.Close)
		m.HeapMB = 16
		m.state.Packages = []PackageRecord{
			{ID: "healthy", Path: dirHealthy, Entry: "index.mjs", Isolation: "worker", Enabled: true},
			{ID: "runaway", Path: dirRunaway, Entry: "index.mjs", Isolation: "worker", Enabled: true},
		}
		m.state.Instances = []InstanceRecord{
			{Plugin: "healthy", Name: "local", Enabled: true},
			{Plugin: "runaway", Name: "local", Enabled: true},
		}

		res1, err := invokePkg(m, "healthy", "ping", 5*time.Second)
		if err != nil {
			t.Fatalf("healthy warm-up failed: %v", err)
		}
		if seq, _ := res1.Outputs["seq"].(float64); seq != 1 {
			t.Fatalf("healthy initial seq = %v, want 1", seq)
		}

		// Keep the healthy sibling actively processing calls while the runaway
		// worker triggers the aggregate RSS limit and deterministic memProbe.
		stopHealthy := make(chan struct{})
		var healthyWg sync.WaitGroup
		healthyErr := make(chan error, 1)
		healthyCalls := 0
		healthyWg.Add(1)
		go func() {
			defer healthyWg.Done()
			wantSeq := float64(2)
			for {
				select {
				case <-stopHealthy:
					return
				default:
				}
				res, err := invokePkg(m, "healthy", "ping", 5*time.Second)
				if err != nil {
					healthyErr <- err
					return
				}
				seq, _ := res.Outputs["seq"].(float64)
				if seq != wantSeq {
					healthyErr <- errors.New("healthy worker restarted during runaway termination")
					return
				}
				wantSeq++
				healthyCalls++
			}
		}()

		_, err = invokePkg(m, "runaway", "boom", 5*time.Second)
		close(stopHealthy)
		healthyWg.Wait()
		select {
		case hErr := <-healthyErr:
			t.Fatalf("active healthy sibling failed while runaway was killed: %v", hErr)
		default:
		}
		if !errors.Is(err, ErrMemoryLimit) {
			t.Fatalf("runaway error = %v, want ErrMemoryLimit", err)
		}
		if healthyCalls == 0 {
			t.Fatal("healthy sibling did not run concurrently")
		}
	})
}

// Process-isolated plugins share stdout with nothing on the IPC channel:
// arbitrary console.log / stdout output (including binary-like bytes and >64KB)
// must never corrupt or stall framed IPC.
func TestProcessIsolatedStdoutDoesNotCorruptIPC(t *testing.T) {
	files := map[string]string{
		"index.mjs": `export default {
  uses: {
    chatty: {
      execute() {
        console.log("hello before frame");
        console.log('{"type":"result","id":"fake","error":"injected"}');
        console.log("\u0000\u0000\u0000\u00ffbinary-like\nmultiline\noutput");
        const chunk = "noisy-stdout-line-0123456789abcdef\n".repeat(40);
        for (let i = 0; i < 60; i++) {
          console.log(i, chunk);
        }
        return { outputs: { ok: true, count: 60 } };
      },
    },
  },
};
`,
	}
	m := managerWithPlugin(t, 64, "process", files)
	for i := 0; i < 3; i++ {
		res, err := invokePkg(m, "probe", "chatty", 5*time.Second)
		if err != nil {
			t.Fatalf("call %d failed with chatty stdout: %v", i, err)
		}
		if ok, _ := res.Outputs["ok"].(bool); !ok {
			t.Fatalf("call %d unexpected outputs: %v", i, res.Outputs)
		}
	}
}
