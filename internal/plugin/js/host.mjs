import net from "node:net";
import { Worker } from "node:worker_threads";
import { spawn } from "node:child_process";
import { fileURLToPath } from "node:url";
import { readFileSync } from "node:fs";

const sockPath = process.argv[2];
const heartbeatMs = Number(process.env.CRABBRO_PLUGIN_HEARTBEAT_MS || 2000);
const runtimeDir = new URL(".", import.meta.url);

const MB = 1024 * 1024;
const MEMORY_ERROR = "plugin memory limit exceeded";
const RSS_OVERHEAD = 8 * MB;
const WORKER_RSS_OVERHEAD = 8 * MB;
const CHILD_RSS_OVERHEAD = 16 * MB;

const workers = new Map();
let hostRssBaseline = process.memoryUsage().rss;
let rssCooldownUntil = 0;
let rssKillPeak = 0;
let activeProbe = null;
let probeSeq = 1;

function encode(obj) {
  const body = Buffer.from(JSON.stringify(obj));
  const head = Buffer.alloc(4);
  head.writeUInt32BE(body.length);
  return Buffer.concat([head, body]);
}

let socket;
function send(obj) {
  if (!socket || socket.destroyed) return;
  socket.write(encode(obj), (err) => {
    if (err && socket) socket = null;
  });
}

// child process RSS without spawning ps on macOS: libproc.proc_pidinfo returns
// a proc_taskinfo whose pti_resident_size is the second uint64.
let darwinProcPidinfo = null;
let rssBuf = null;
if (process.platform === "darwin") {
  try {
    const lib = Bun.FFI.dlopen("/usr/lib/libproc.dylib", {
      proc_pidinfo: { args: ["i32", "i32", "u64", "ptr", "i32"], returns: "i32" },
    });
    darwinProcPidinfo = lib.symbols.proc_pidinfo;
    rssBuf = Buffer.alloc(128);
  } catch {
    darwinProcPidinfo = null;
  }
}

function readProcessRSS(pid) {
  if (!pid) return 0;
  if (process.platform === "linux") {
    try {
      const text = readFileSync("/proc/" + pid + "/status", "utf8");
      const m = text.match(/^VmRSS:\s+(\d+)\s+kB/m);
      if (m) return Number(m[1]) * 1024;
    } catch {
      /* fall through */
    }
  }
  if (darwinProcPidinfo && rssBuf) {
    try {
      rssBuf.fill(0);
      const ret = darwinProcPidinfo(pid, 4, 0n, rssBuf, rssBuf.length);
      if (ret >= 16) return Number(rssBuf.readBigUInt64LE(8));
    } catch {
      /* fall through */
    }
  }
  return 0;
}

function workerFor(msg) {
  return workers.get(msg.package);
}

function sendPendingError(slot, error) {
  for (const id of slot.pending) {
    send({ type: "result", id, error });
  }
  slot.pending.clear();
}

function cancelActiveProbe() {
  if (!activeProbe) return;
  clearTimeout(activeProbe.timer);
  activeProbe = null;
}

function killSlot(slot, packageName, pendingError, logMessage) {
  if (!slot || slot.terminating) return;
  slot.terminating = true;
  slot.exited = true;
  if (activeProbe && activeProbe.targets.has(slot)) {
    cancelActiveProbe();
  }
  if (workers.get(packageName) === slot) workers.delete(packageName);
  if (pendingError) sendPendingError(slot, pendingError);
  if (slot.child) {
    try {
      slot.ipcOut.write(encode({ type: "terminate" }));
    } catch {
      /* pipe already closed */
    }
    try {
      slot.ipcOut.end();
    } catch {
      /* pipe already closed */
    }
    try {
      slot.child.kill("SIGKILL");
    } catch {
      /* the child also exits on IPC close / terminate frame */
    }
  } else if (slot.worker) {
    try {
      const p = slot.worker.terminate();
      if (p && typeof p.catch === "function") p.catch(() => {});
    } catch {
      /* ignore */
    }
  }
  if (logMessage) {
    send({ type: "log", package: packageName, level: "error", message: logMessage });
  }
}

function threadCeiling(threadSlots) {
  let threadBudget = 0;
  for (const slot of threadSlots) {
    threadBudget += Number(slot.heapMb || 64) * MB;
  }
  return hostRssBaseline + threadBudget + RSS_OVERHEAD + threadSlots.length * WORKER_RSS_OVERHEAD;
}

function currentThreadSlots() {
  const out = [];
  for (const slot of workers.values()) {
    if (!slot.terminating && !slot.exited && slot.worker) out.push(slot);
  }
  return out;
}

function handleMemProbeResult(slot, msg) {
  if (!activeProbe || msg.probeId !== activeProbe.id) return;
  const entry = activeProbe.targets.get(slot);
  if (!entry) return;
  const bytes = Number(msg.bytes) || 0;
  entry.replied = true;
  entry.bytes = bytes;
  slot.heapBytes = bytes;
  slot.lastHeapAt = Date.now();
  for (const [target, info] of activeProbe.targets) {
    if (!target.terminating && !target.exited && !info.replied) return;
  }
  finishMemProbe(activeProbe.id);
}

function finishMemProbe(probeId) {
  if (!activeProbe || activeProbe.id !== probeId) return;
  const probe = activeProbe;
  cancelActiveProbe();

  const live = [];
  for (const [slot, info] of probe.targets) {
    if (!slot.terminating && !slot.exited && slot.worker) {
      live.push({ slot, info });
    }
  }
  if (live.length === 0) return;

  const now = Date.now();
  const totalRss = process.memoryUsage().rss;

  // (a) Exact attribution: any worker reporting over its own heapMb is killed.
  const overLimit = live.filter(({ slot, info }) => info.replied && info.bytes > Number(slot.heapMb || 64) * MB);
  if (overLimit.length > 0) {
    rssCooldownUntil = now + 400;
    rssKillPeak = totalRss;
    for (const { slot } of overLimit) {
      killSlot(slot, slot.packageName, MEMORY_ERROR, MEMORY_ERROR);
    }
    return;
  }

  // Re-check whether the aggregate spike is still present.
  const ceiling = threadCeiling(currentThreadSlots());
  if (totalRss <= ceiling) return;

  // (b) Any worker that failed to reply within 50ms is synchronously wedged
  // during the RSS spike; responsive healthy siblings are never killed.
  const unresponsive = live.filter(({ info }) => !info.replied);
  if (unresponsive.length > 0) {
    let candidates = unresponsive.filter(({ slot }) => slot.pending.size > 0 || !slot.ready);
    if (candidates.length === 0) candidates = unresponsive;
    rssCooldownUntil = now + 400;
    rssKillPeak = totalRss;
    for (const { slot } of candidates) {
      killSlot(slot, slot.packageName, MEMORY_ERROR, MEMORY_ERROR);
    }
    return;
  }

  // (c) All workers replied within 50ms and are individually <= heapMb, yet
  // RSS remains above ceiling (e.g. off-heap leak): pick the single highest
  // fresh ratio among in-flight / mid-import workers.
  let candidates = live.filter(({ slot }) => slot.pending.size > 0 || !slot.ready);
  if (candidates.length === 0) {
    if (live.length !== 1) return;
    candidates = live;
  }
  let victim = null;
  let bestRatio = -1;
  for (const { slot, info } of candidates) {
    const limit = Number(slot.heapMb || 64) * MB;
    const ratio = limit > 0 ? info.bytes / limit : info.bytes;
    if (!victim || ratio > bestRatio) {
      victim = slot;
      bestRatio = ratio;
    }
  }
  if (!victim) return;
  rssCooldownUntil = now + 400;
  rssKillPeak = totalRss;
  killSlot(victim, victim.packageName, MEMORY_ERROR, MEMORY_ERROR);
}

function activeThreadCount() {
  let count = 0;
  for (const slot of workers.values()) {
    if (!slot.terminating && !slot.exited && slot.worker) count++;
  }
  return count;
}

function monitorTick() {
  const now = Date.now();
  const totalRss = process.memoryUsage().rss;
  const threadSlots = [];
  for (const [name, slot] of workers) {
    if (slot.terminating || slot.exited) continue;
    const heapMb = Number(slot.heapMb || 64);
    if (slot.worker) {
      threadSlots.push(slot);
      continue;
    }
    if (slot.child) {
      const rss = readProcessRSS(slot.child.pid);
      if (!rss) continue;
      if (!slot.rssBase) {
        slot.rssBase = rss;
        continue;
      }
      if (rss - slot.rssBase > heapMb * MB + CHILD_RSS_OVERHEAD) {
        killSlot(slot, name, MEMORY_ERROR, MEMORY_ERROR);
      }
    }
  }

  if (threadSlots.length === 0) {
    hostRssBaseline = totalRss;
    cancelActiveProbe();
    return;
  }

  // Lower baseline if the host shrinks while all worker threads are idle.
  const allIdle = threadSlots.every((s) => s.ready && s.pending.size === 0);
  if (allIdle && totalRss < hostRssBaseline) {
    hostRssBaseline = totalRss;
  }

  const ceiling = threadCeiling(threadSlots);
  if (totalRss <= ceiling) return;

  // Give a just-terminated worker thread a brief window to release pages
  // before blaming another worker, unless RSS keeps growing rapidly.
  if (now < rssCooldownUntil && totalRss <= rssKillPeak + RSS_OVERHEAD) return;

  // Kill any worker that already self-reported above its own heap limit.
  const alreadyOver = threadSlots.filter((s) => Number(s.heapBytes || 0) > Number(s.heapMb || 64) * MB);
  if (alreadyOver.length > 0) {
    cancelActiveProbe();
    rssCooldownUntil = now + 400;
    rssKillPeak = totalRss;
    for (const slot of alreadyOver) {
      killSlot(slot, slot.packageName, MEMORY_ERROR, MEMORY_ERROR);
    }
    return;
  }

  if (activeProbe) return;

  // Send deterministic memProbe to all active thread workers and wait up to 50ms.
  const probeId = "p" + probeSeq++;
  const targets = new Map();
  for (const slot of threadSlots) {
    targets.set(slot, { replied: false, bytes: 0 });
  }
  const timer = setTimeout(() => finishMemProbe(probeId), 50);
  if (timer && typeof timer.unref === "function") timer.unref();
  activeProbe = { id: probeId, targets, timer, startRss: totalRss };
  for (const slot of targets.keys()) {
    try {
      slot.worker.postMessage({ type: "memProbe", probeId });
    } catch {
      const info = targets.get(slot);
      if (info) info.replied = true;
    }
  }
}

setInterval(monitorTick, 25).unref();

function post(msg) {
  const slot = workerFor(msg);
  if (!slot || (!slot.worker && !slot.child)) {
    send({ type: "result", id: msg.id, error: "plugin is not active" });
    return;
  }
  if (slot.poisoned) {
    send({ type: "result", id: msg.id, error: "plugin is poisoned" });
    return;
  }
  if (slot.exited) {
    // The worker is gone (crash, heap limit, failed import). Drop the slot
    // so the next activate starts a fresh one, and answer now rather than
    // let the caller wait out its deadline.
    if (workers.get(msg.package) === slot) workers.delete(msg.package);
    send({ type: "result", id: msg.id, error: "plugin exited" });
    return;
  }
  slot.lastUsed = Date.now();
  if (msg.id) slot.pending.add(msg.id);
  if (slot.child) {
    try {
      slot.ipcOut.write(encode(msg));
    } catch {
      if (msg.id) slot.pending.delete(msg.id);
      send({ type: "result", id: msg.id, error: "plugin exited" });
    }
    return;
  }
  try {
    slot.worker.postMessage(msg);
  } catch {
    if (msg.id) slot.pending.delete(msg.id);
    send({ type: "result", id: msg.id, error: "plugin exited" });
  }
}

function startWorker(msg) {
  const existing = workers.get(msg.package);
  if (existing && !existing.poisoned && !existing.exited && !existing.terminating) {
    send({ type: "result", id: msg.id, ok: true });
    return;
  }
  const heap = Number(msg.heapMb || 64);
  if (msg.isolation === "process") {
    const child = spawn(process.execPath, [fileURLToPath(new URL("./process.mjs", runtimeDir))], {
      // fd 0 ignored, fd 1/2 drained as logs, fd 3/4 dedicated binary IPC.
      stdio: ["ignore", "pipe", "pipe", "pipe", "pipe"],
      env: {
        PATH: process.env.PATH || "",
        HOME: process.env.HOME || "",
        CRABBRO_PLUGIN_ENTRY: msg.entry,
        CRABBRO_PLUGIN_HEAP_MB: String(heap),
        CRABBRO_PLUGIN_PACKAGE: msg.package,
      },
    });
    const ipcIn = child.stdio[3];
    const ipcOut = child.stdio[4];
    const slot = {
      child,
      ipcOut,
      packageName: msg.package,
      lastUsed: Date.now(),
      lastHeapAt: Date.now(),
      heapBytes: 0,
      poisoned: false,
      exited: false,
      terminating: false,
      ready: false,
      heapMb: heap,
      pending: new Set(),
      rssBase: 0,
      buf: Buffer.alloc(0),
    };
    workers.set(msg.package, slot);
    ipcIn.on("data", (chunk) => readChild(slot, chunk));
    // Drain stdout and stderr: an unread pipe fills at 64 KB and stalls the plugin.
    child.stdout.on("data", (chunk) => {
      send({ type: "log", package: msg.package, level: "info", message: chunk.toString("utf8").slice(0, 2000) });
    });
    child.stderr.on("data", (chunk) => {
      send({ type: "log", package: msg.package, level: "error", message: chunk.toString("utf8").slice(0, 2000) });
    });
    // A child that dies between our write and its exit event must not
    // become an uncaught error in the host, which every plugin shares.
    ipcOut.on("error", () => {});
    ipcIn.on("error", () => {});
    child.on("error", (err) => {
      slot.exited = true;
      send({ type: "log", package: msg.package, level: "error", message: String(err && err.message ? err.message : err) });
    });
    child.on("exit", () => {
      slot.exited = true;
      if (workers.get(msg.package) === slot) workers.delete(msg.package);
      sendPendingError(slot, "plugin exited");
    });
    send({ type: "result", id: msg.id, ok: true });
    return;
  }
  if (activeThreadCount() === 0) {
    hostRssBaseline = process.memoryUsage().rss;
  }
  const worker = new Worker(fileURLToPath(new URL("./worker.mjs", runtimeDir)), {
    workerData: { entry: msg.entry, packageName: msg.package, heapMb: heap },
    env: { PATH: process.env.PATH || "", HOME: process.env.HOME || "" },
  });
  const slot = {
    worker,
    packageName: msg.package,
    lastUsed: Date.now(),
    lastHeapAt: Date.now(),
    heapBytes: 0,
    poisoned: false,
    exited: false,
    terminating: false,
    ready: false,
    heapMb: heap,
    pending: new Set(),
  };
  workers.set(msg.package, slot);
  worker.on("message", (fromWorker) => {
    if (!fromWorker) return;
    if (slot.terminating) return;
    if (fromWorker.type === "memProbeResult") {
      handleMemProbeResult(slot, fromWorker);
      return;
    }
    if (fromWorker.type === "heap") {
      slot.heapBytes = Number(fromWorker.bytes) || 0;
      slot.lastHeapAt = Date.now();
      return;
    }
    if (fromWorker.type === "broker") {
      const frame = {
        type: "broker",
        id: fromWorker.id,
        package: msg.package,
        op: fromWorker.op,
        payload: fromWorker.payload,
      };
      if (fromWorker.callId) frame.callId = fromWorker.callId;
      send(frame);
      return;
    }
    if (fromWorker.type === "memory") {
      killSlot(slot, msg.package, MEMORY_ERROR, MEMORY_ERROR);
      return;
    }
    if (fromWorker.type === "result" && fromWorker.id) {
      slot.pending.delete(fromWorker.id);
    }
    if (fromWorker.type === "ready") {
      if (fromWorker.error) {
        killSlot(slot, msg.package, "plugin exited", fromWorker.error);
        return;
      }
      slot.ready = true;
      slot.lastHeapAt = Date.now();
      send({ type: "log", package: msg.package, message: "ready" });
      return;
    }
    if (fromWorker.type === "result") {
      send({ ...fromWorker, package: msg.package });
    }
  });
  worker.on("error", (err) => {
    send({ type: "log", package: msg.package, level: "error", message: String(err && err.message ? err.message : err) });
  });
  worker.on("exit", (code) => {
    slot.exited = true;
    if (workers.get(msg.package) === slot) workers.delete(msg.package);
    if (activeThreadCount() === 0) {
      hostRssBaseline = process.memoryUsage().rss;
    }
    sendPendingError(slot, "plugin exited");
    send({ type: "log", package: msg.package, message: "exit " + code });
  });
  send({ type: "result", id: msg.id, ok: true });
}

function readChild(slot, chunk) {
  slot.buf = Buffer.concat([slot.buf, chunk]);
  while (slot.buf.length >= 4) {
    const len = slot.buf.readUInt32BE(0);
    if (len <= 0 || len > 8 * 1024 * 1024) {
      slot.buf = Buffer.alloc(0);
      return;
    }
    if (slot.buf.length < 4 + len) return;
    const body = slot.buf.subarray(4, 4 + len).toString("utf8");
    slot.buf = slot.buf.subarray(4 + len);
    let msg;
    try {
      msg = JSON.parse(body);
    } catch {
      /* ignore a partial log line */
      continue;
    }
    if (!msg || typeof msg !== "object") continue;
    if (msg.type === "heap") {
      slot.heapBytes = Number(msg.bytes) || 0;
      slot.lastHeapAt = Date.now();
      continue;
    }
    if (msg.type === "mem") {
      if (!slot.rssBase) {
        const measured = readProcessRSS(slot.child.pid);
        slot.rssBase = measured || Number(msg.rss) || 0;
      }
      continue;
    }
    if (msg.type === "memory") {
      killSlot(slot, slot.packageName, MEMORY_ERROR, MEMORY_ERROR);
      continue;
    }
    if (msg.type === "ready") {
      if (msg.error) {
        killSlot(slot, slot.packageName, "plugin exited", msg.error);
        continue;
      }
      slot.ready = true;
      send({ type: "log", package: slot.packageName, message: "ready" });
      continue;
    }
    if (msg.type === "result" && msg.id) slot.pending.delete(msg.id);
    // The package is the one this child belongs to, whatever it claims:
    // the daemon checks permissions by it.
    send({ ...msg, package: slot.packageName });
  }
}

function onDaemon(msg) {
  if (!msg || typeof msg !== "object") return;
  switch (msg.type) {
    case "hello":
      send({ type: "hello", id: msg.id, protocol: "1", api: "1.0.0" });
      return;
    case "activate":
      try {
        startWorker(msg);
      } catch (err) {
        send({ type: "result", id: msg.id, error: String(err && err.message ? err.message : err) });
      }
      return;
    case "uses":
    case "tool":
    case "hook":
    case "middleware":
    case "describe":
    case "provider.auth.prepare":
    case "provider.auth.refresh":
    case "provider.adaptAttempt":
    case "provider.quota.probe":
    case "provider.reset.list":
    case "provider.reset.redeem":
      post(msg);
      return;
    case "brokerResult": {
      const slot = workers.get(msg.package);
      if (slot && slot.worker && !slot.exited) slot.worker.postMessage(msg);
      else if (slot && slot.child && !slot.exited) {
        try {
          slot.ipcOut.write(encode(msg));
        } catch {
          /* pipe closed */
        }
      }
      return;
    }
    case "terminate": {
      const slot = workers.get(msg.package);
      if (!slot) {
        send({ type: "result", id: msg.id, ok: true });
        return;
      }
      killSlot(slot, msg.package, "plugin exited", null);
      send({ type: "result", id: msg.id, ok: true });
      return;
    }
    case "deactivate": {
      const slot = workers.get(msg.package);
      if (slot) killSlot(slot, msg.package, "plugin exited", null);
      send({ type: "result", id: msg.id, ok: true });
      return;
    }
    case "shutdown":
      for (const slot of workers.values()) {
        killSlot(slot, slot.packageName, "plugin exited", null);
      }
      send({ type: "result", id: msg.id, ok: true });
      setTimeout(() => process.exit(0), 20);
      return;
    default:
      return;
  }
}

// The daemon proves itself in its first frame. Until then a connection is
// not the one replies go to, and a wrong token closes it: whoever connects
// last must not be able to take the plugin traffic over.
const token = process.env.CRABBRO_PLUGIN_TOKEN || "";

const server = net.createServer((conn) => {
  let authed = token === "";
  if (authed) socket = conn;
  let buf = Buffer.alloc(0);
  conn.on("error", () => {});
  conn.on("data", (chunk) => {
    buf = Buffer.concat([buf, chunk]);
    while (buf.length >= 4) {
      const len = buf.readUInt32BE(0);
      if (len <= 0 || len > 8 * 1024 * 1024) {
        conn.destroy();
        return;
      }
      if (buf.length < 4 + len) return;
      const body = buf.subarray(4, 4 + len).toString("utf8");
      buf = buf.subarray(4 + len);
      try {
        const frame = JSON.parse(body);
        if (!authed) {
          if (!frame || frame.type !== "hello" || frame.token !== token) {
            conn.destroy();
            return;
          }
          authed = true;
          socket = conn;
        }
        onDaemon(frame);
      } catch (err) {
        send({ type: "log", level: "error", message: "bad frame" });
      }
    }
  });
});

server.listen(sockPath);
setInterval(() => {
  const rss = process.memoryUsage().rss;
  send({ type: "heartbeat", rssBytes: rss, workers: workers.size });
}, heartbeatMs).unref();

// Drop idle workers. The daemon also stops the host after its own grace period.
setInterval(() => {
  const now = Date.now();
  for (const [name, slot] of workers) {
    if (now - slot.lastUsed > 30_000) {
      killSlot(slot, name, "plugin exited", null);
      send({ type: "log", package: name, message: "idle" });
    }
  }
}, 5_000).unref();
