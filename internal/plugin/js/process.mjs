// Process-isolated plugin supervisor. The child process owns a worker thread
// that runs the sandboxed plugin (worker.mjs), while this main thread relays
// frames over stdio and monitors the child's memory. Keeping the main thread
// free means a tight-looping plugin in the worker can always be terminated
// and the child can exit cleanly even when the plugin blocks its own thread.

import { Worker } from "node:worker_threads";
import { fileURLToPath } from "node:url";
import { createReadStream, writeSync } from "node:fs";

const MB = 1024 * 1024;
const MEMORY_ERROR = "plugin memory limit exceeded";
const exitProcess = process.exit.bind(process);
const heapMb = Number(process.env.CRABBRO_PLUGIN_HEAP_MB || 64);
const entry = process.env.CRABBRO_PLUGIN_ENTRY || "";
const packageName = process.env.CRABBRO_PLUGIN_PACKAGE || "";
const baseRss = process.memoryUsage().rss;

// Dedicated IPC file descriptors keep stdout/stderr strictly as log streams
// so plugin console.log/process.stdout writes can never corrupt binary frames.
const IPC_OUT_FD = 3;
const IPC_IN_FD = 4;
const ipcIn = createReadStream(null, { fd: IPC_IN_FD });

let buffered = Buffer.alloc(0);
let shuttingDown = false;
let worker;
const pendingIds = new Set();

function encode(obj) {
  const body = Buffer.from(JSON.stringify(obj));
  const head = Buffer.alloc(4);
  head.writeUInt32BE(body.length);
  return Buffer.concat([head, body]);
}

function send(obj) {
  try {
    const buf = encode(obj);
    let off = 0;
    while (off < buf.length) {
      const n = writeSync(IPC_OUT_FD, buf, off, buf.length - off);
      if (n <= 0) break;
      off += n;
    }
  } catch {
    /* host went away */
  }
}

function failPending(error) {
  for (const id of pendingIds) {
    send({ type: "result", id, error });
  }
  pendingIds.clear();
}

function stop(code, error) {
  if (shuttingDown) return;
  shuttingDown = true;
  if (error) failPending(error);
  try {
    if (worker) {
      const p = worker.terminate();
      if (p && typeof p.catch === "function") p.catch(() => {});
    }
  } catch {
    /* ignore */
  }
  try {
    exitProcess(code);
  } catch {
    /* ignore */
  }
}

// Give the host the child's startup baseline before any plugin code runs.
send({ type: "mem", rss: baseRss });

worker = new Worker(fileURLToPath(new URL("./worker.mjs", import.meta.url)), {
  workerData: { entry, packageName, heapMb },
  env: { PATH: process.env.PATH || "", HOME: process.env.HOME || "" },
});

worker.on("message", (fromWorker) => {
  if (!fromWorker || typeof fromWorker !== "object") return;
  if (fromWorker.type === "broker") {
    send(fromWorker);
    return;
  }
  if (fromWorker.type === "memory") {
    if (!shuttingDown) {
      failPending(MEMORY_ERROR);
      send({ type: "log", level: "error", message: MEMORY_ERROR });
      stop(1);
    }
    return;
  }
  if (fromWorker.type === "result" && fromWorker.id) {
    pendingIds.delete(fromWorker.id);
  }
  if (fromWorker.type === "ready" || fromWorker.type === "result" || fromWorker.type === "log" || fromWorker.type === "heap") {
    send(fromWorker);
  }
});

worker.on("error", (err) => {
  send({ type: "log", level: "error", message: String(err && err.message ? err.message : err) });
});

worker.on("exit", (code) => {
  if (!shuttingDown) stop(code === 0 ? 0 : 1);
});

// Catch a plugin that allocates unbounded memory in a tight loop on the
// worker thread where its own timers cannot run.
const memTimer = setInterval(() => {
  if (shuttingDown) return;
  try {
    if (process.memoryUsage().rss - baseRss > heapMb * MB + 8 * MB) {
      failPending(MEMORY_ERROR);
      send({ type: "log", level: "error", message: MEMORY_ERROR });
      stop(1);
    }
  } catch {
    /* ignore */
  }
}, 25);
try {
  memTimer.unref?.();
} catch {
  /* ignore */
}

ipcIn.on("data", (chunk) => {
  buffered = Buffer.concat([buffered, chunk]);
  while (buffered.length >= 4) {
    const len = buffered.readUInt32BE(0);
    if (len <= 0 || len > 8 * 1024 * 1024) {
      stop(1);
      return;
    }
    if (buffered.length < 4 + len) return;
    const body = buffered.subarray(4, 4 + len).toString("utf8");
    buffered = buffered.subarray(4 + len);
    let msg;
    try {
      msg = JSON.parse(body);
    } catch {
      send({ type: "log", message: "bad frame" });
      continue;
    }
    if (!msg || typeof msg !== "object") continue;
    if (msg.type === "terminate" || msg.type === "shutdown") {
      stop(0);
      return;
    }
    if (msg.type === "brokerResult") {
      if (worker) worker.postMessage(msg);
      continue;
    }
    if (msg.id) pendingIds.add(msg.id);
    if (worker) worker.postMessage(msg);
  }
});

ipcIn.on("end", () => stop(0));
ipcIn.on("close", () => stop(0));
ipcIn.on("error", () => {});
