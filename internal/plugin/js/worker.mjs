import { parentPort, workerData } from "node:worker_threads";
import { pathToFileURL } from "node:url";
import { heapStats } from "bun:jsc";
import { installPluginSandbox } from "./preload.mjs";

const MB = 1024 * 1024;
const MEMORY_ERROR = "plugin memory limit exceeded";
const heapMb = Number(workerData?.heapMb || process.env.CRABBRO_PLUGIN_HEAP_MB || 64);
const exitProcess = process.exit.bind(process);
const getHeapStats = heapStats;
const postParent = parentPort.postMessage.bind(parentPort);

let lastReportedHeap = -1;
let reportTick = 0;

const pending = new Map();
const active = new Set();
let seq = 1;

installPluginSandbox({ heapMb });

function broker(op, payload, callId) {
  const id = "b" + seq++;
  return new Promise((resolve, reject) => {
    pending.set(id, { resolve, reject });
    const frame = { type: "broker", id, op, payload };
    if (callId) frame.callId = callId;
    parentPort.postMessage(frame);
  });
}

function stripDecision(body) {
  const out = { ...(body || {}) };
  delete out.endpoint;
  delete out.baseUrl;
  delete out.apiKey;
  delete out.authorization;
  delete out.headers;
  delete out.model;
  return out;
}

function makeCtx(msg) {
  const payload = msg.payload || {};
  return {
    config: msg.config || {},
    secrets: msg.secrets || {},
    request: payload.request,
    response: payload.response,
    frame: payload.frame,
    env: msg.env || {},
    vars: payload.vars,
    decision: {
      ask: (body) => broker("decision.ask", stripDecision(body), msg.id),
    },
    history: {
      list: (q) => broker("history.list", q || {}),
      get: (id) => broker("history.get", { id }),
    },
    net: {
      fetch: (url, opts) => broker("net.fetch", { url, ...(opts || {}) }),
    },
    fs: {
      read: (path) => broker("fs.read", { path }),
      write: (path, data) => broker("fs.write", { path, data }),
    },
  };
}

function catalog(obj) {
  const out = {};
  if (!obj) return out;
  for (const [key, value] of Object.entries(obj)) {
    out[key] = {
      description: (value && (value.description || value.summary)) || "",
      effect: (value && value.effect) || "mutate",
      inputSchema: (value && (value.inputSchema || value.params)) || { type: "object" },
    };
  }
  return out;
}

function normalize(result) {
  if (!result || typeof result !== "object") return { match: true, outputs: {}, actions: [] };
  return {
    match: result.match !== false,
    outputs: result.outputs || {},
    actions: result.actions || [],
  };
}

function currentHeapBytes() {
  try {
    const stats = getHeapStats();
    if (!stats) return 0;
    // On Bun/JSC, heapSize already includes extraMemorySize; take max to
    // avoid double-counting external ArrayBuffer/Buffer allocations.
    const heapSize = Number(stats.heapSize || 0);
    const extra = Number(stats.extraMemorySize || 0);
    return heapSize >= extra ? heapSize : extra;
  } catch {
    return 0;
  }
}

function reportHeap(force = false) {
  const bytes = currentHeapBytes();
  reportTick++;
  if (force || reportTick >= 4 || Math.abs(bytes - lastReportedHeap) >= 256 * 1024) {
    lastReportedHeap = bytes;
    reportTick = 0;
    try {
      postParent({ type: "heap", bytes });
    } catch {
      /* ignore */
    }
  }
  return bytes;
}

function memoryExceeded() {
  // Enforce strictly per-worker isolated JSC heap stats here; never check
  // process-wide RSS inside a worker thread or one plugin kills another.
  return currentHeapBytes() > heapMb * MB;
}

function killOnMemory() {
  for (const id of active) {
    postParent({ type: "result", id, error: MEMORY_ERROR });
  }
  active.clear();
  postParent({ type: "memory", error: MEMORY_ERROR });
  try {
    exitProcess(1);
  } catch {
    /* ignore */
  }
}

const memTimer = setInterval(() => {
  if (reportHeap(false) > heapMb * MB) killOnMemory();
}, 25);
try {
  memTimer.unref?.();
} catch {
  /* ignore */
}

let plugin = {};
try {
  const loaded = await import(pathToFileURL(workerData.entry).href);
  plugin = loaded.default || loaded;
} catch (err) {
  postParent({ type: "ready", error: String(err && err.message ? err.message : err) });
  throw err;
}
if (reportHeap(true) > heapMb * MB) killOnMemory();
postParent({ type: "ready" });

parentPort.on("message", async (msg) => {
  if (!msg || typeof msg !== "object") return;
  if (msg.type === "memProbe") {
    postParent({ type: "memProbeResult", probeId: msg.probeId, bytes: currentHeapBytes() });
    return;
  }
  if (msg.type === "brokerResult") {
    const waiter = pending.get(msg.id);
    if (!waiter) return;
    pending.delete(msg.id);
    if (msg.error) waiter.reject(new Error(msg.error));
    else waiter.resolve(msg.payload);
    return;
  }
  const requestId = msg.id;
  if (requestId) active.add(requestId);
  try {
    if (memoryExceeded()) killOnMemory();
    if (msg.type === "provider.auth.prepare" || msg.type === "provider.auth.refresh") {
      const auth = plugin.providers?.[msg.providerId]?.auth?.[msg.kind];
      const fn = msg.type === "provider.auth.prepare" ? auth?.prepare : auth?.refresh;
      if (typeof fn !== "function") throw new Error("unknown provider auth method");
      const result = await fn({ credentialRef: msg.credentialRef, instance: msg.instance });
      parentPort.postMessage({ type: "result", id: msg.id, result });
      return;
    }
    if (msg.type === "provider.adaptAttempt") {
      const fn = plugin.providers?.[msg.providerId]?.adaptAttempt;
      if (typeof fn !== "function") throw new Error("unknown provider adaptAttempt hook");
      const result = await fn({
        target: msg.target || {},
        ingressProtocol: msg.ingressProtocol || "",
        action: msg.action || "",
        method: msg.method || "",
        targetPath: msg.targetPath || "",
        sessionKey: msg.sessionKey || "",
        ingressHeaders: msg.ingressHeaders || {},
        headers: msg.headers || {},
        body: msg.body || "",
        state: msg.state || {},
      });
      if (memoryExceeded()) return killOnMemory();
      parentPort.postMessage({ type: "result", id: msg.id, result: result || null });
      return;
    }
    if (msg.type === "provider.quota.probe") {
      const fn = plugin.providers?.[msg.providerId]?.probeQuota;
      if (typeof fn !== "function") throw new Error("unknown provider probeQuota hook");
      const result = await fn({
        target: msg.target || {},
        fetch: (url, opts) => broker("quota.fetch", { quotaCallId: msg.quotaCallId, url, ...(opts || {}) }),
      });
      parentPort.postMessage({ type: "result", id: msg.id, result: result || null });
      return;
    }
    if (msg.type === "provider.reset.list") {
      const fn = plugin.providers?.[msg.providerId]?.listResetCoupons;
      if (typeof fn !== "function") throw new Error("unknown provider listResetCoupons hook");
      const result = await fn({
        target: msg.target || {},
        fetch: (url, opts) => broker("quota.fetch", { quotaCallId: msg.quotaCallId, url, ...(opts || {}) }),
      });
      parentPort.postMessage({ type: "result", id: msg.id, result: result ?? null });
      return;
    }
    if (msg.type === "provider.reset.redeem") {
      const fn = plugin.providers?.[msg.providerId]?.redeemResetCoupon;
      if (typeof fn !== "function") throw new Error("unknown provider redeemResetCoupon hook");
      const result = await fn({
        target: msg.target || {},
        coupon: msg.coupon || {},
        requestId: msg.requestId || "",
        fetch: (url, opts) => broker("quota.fetch", { quotaCallId: msg.quotaCallId, url, ...(opts || {}) }),
      });
      parentPort.postMessage({ type: "result", id: msg.id, result: result ?? null });
      return;
    }
    if (msg.type === "describe") {
      parentPort.postMessage({
        type: "result",
        id: msg.id,
        describe: {
          uses: catalog(plugin.uses || plugin.actions),
          tools: catalog(plugin.tools || plugin.commands),
          hooks: Object.keys(plugin.hooks || {}),
          middleware: Object.keys(plugin.middleware || {}),
          match: plugin.match || null,
        },
      });
      return;
    }
    const ctx = makeCtx(msg);
    if (msg.type === "uses" || msg.type === "middleware") {
      const table = msg.type === "uses" ? plugin.uses || plugin.actions || {} : plugin.middleware || {};
      const cap = table[msg.capability];
      const fn = cap && (cap.execute || cap.handle || (typeof cap === "function" ? cap : null));
      if (!fn) throw new Error("unknown capability");
      const result = await fn(ctx, msg.with || {});
      if (memoryExceeded()) return killOnMemory();
      parentPort.postMessage({
        type: "result",
        id: msg.id,
        result: normalize(result),
        effect: (cap && cap.effect) || "mutate",
      });
      return;
    }
    if (msg.type === "tool") {
      const table = plugin.tools || plugin.commands || {};
      const cap = table[msg.capability];
      const fn = cap && (cap.execute || cap.run);
      if (!fn) throw new Error("unknown tool");
      const result = await fn(ctx, msg.arguments || msg.with || {});
      parentPort.postMessage({ type: "result", id: msg.id, result: normalize(result), effect: "observe" });
      return;
    }
    if (msg.type === "hook") {
      const fn = plugin.hooks && plugin.hooks[msg.hook];
      if (!fn) {
        parentPort.postMessage({ type: "result", id: msg.id, result: { match: false, outputs: {}, actions: [] } });
        return;
      }
      const result = await fn(ctx);
      parentPort.postMessage({ type: "result", id: msg.id, result: normalize(result) });
      return;
    }
  } catch (err) {
    parentPort.postMessage({ type: "result", id: msg.id, error: String(err && err.message ? err.message : err) });
  } finally {
    if (requestId) active.delete(requestId);
    if (reportHeap(true) > heapMb * MB) killOnMemory();
  }
});
