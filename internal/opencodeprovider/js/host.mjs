// Crabbro isolated Bun host for explicitly trusted OpenCode v1 provider plugins.
//
// Startup protocol: exactly one JSON line on stdin carrying
// { socketPath, hostToken, callbackSocketPath, callbackToken }.
// Secrets are never passed through argv or process.env, and are never written
// to disk from this process. Credential persistence is always brokerd back to
// Go through the private callback socket.

import { chmodSync, statSync } from "node:fs";
import { timingSafeEqual, randomUUID } from "node:crypto";
import { pathToFileURL } from "node:url";

const rawStdoutWrite = process.stdout.write.bind(process.stdout);

// Keep plugin logging from ever writing to stdout/stderr (or leaking tokens).
for (const name of ["log", "info", "warn", "error", "debug", "trace"]) {
  try {
    console[name] = () => {};
  } catch {}
}

function readStartupLine() {
  return new Promise((resolve, reject) => {
    const decoder = new TextDecoder();
    let buffer = "";
    const cleanup = () => {
      process.stdin.off("data", onData);
      process.stdin.off("end", onEnd);
      process.stdin.off("error", onError);
      process.stdin.pause();
    };
    const onData = (chunk) => {
      buffer += typeof chunk === "string" ? chunk : decoder.decode(chunk, { stream: true });
      const idx = buffer.indexOf("\n");
      if (idx >= 0) {
        cleanup();
        resolve(buffer.slice(0, idx));
      } else if (buffer.length > 1 << 20) {
        cleanup();
        reject(new Error("startup line too large"));
      }
    };
    const onEnd = () => {
      cleanup();
      reject(new Error("stdin closed before startup line"));
    };
    const onError = () => {
      cleanup();
      reject(new Error("stdin read failed"));
    };
    process.stdin.on("data", onData);
    process.stdin.on("end", onEnd);
    process.stdin.on("error", onError);
    process.stdin.resume();
  });
}

const startupLine = await readStartupLine();
let startup;
try {
  startup = JSON.parse(startupLine);
} catch {
  emitReady({ ready: false, error: "invalid startup line" });
  process.exit(1);
}
if (
  !startup ||
  typeof startup.socketPath !== "string" ||
  typeof startup.hostToken !== "string" ||
  typeof startup.callbackSocketPath !== "string" ||
  typeof startup.callbackToken !== "string"
) {
  emitReady({ ready: false, error: "incomplete startup config" });
  process.exit(1);
}

function emitReady(payload) {
  rawStdoutWrite(JSON.stringify(payload) + "\n");
}

// Silence any further plugin/runtime writes to stdout/stderr after startup.
try {
  process.stdout.write = () => true;
} catch {}
try {
  process.stderr.write = () => true;
} catch {}

const LOGIN_SESSION_TTL_MS = 10 * 60 * 1000;
const instances = new Map();
const loginSessions = new Map();

function jsonResponse(payload, status = 200) {
  return new Response(JSON.stringify(payload), {
    status,
    headers: { "content-type": "application/json" },
  });
}

function safeMessage(err) {
  const msg = err && typeof err.message === "string" ? err.message : String(err || "error");
  return msg.slice(0, 500);
}

function abortError() {
  const err = new Error("aborted");
  err.name = "AbortError";
  return err;
}

function raceAbort(promise, signal) {
  if (!signal) return promise;
  if (signal.aborted) return Promise.reject(abortError());
  return new Promise((resolve, reject) => {
    const onAbort = () => reject(abortError());
    signal.addEventListener("abort", onAbort, { once: true });
    Promise.resolve(promise).then(
      (value) => {
        signal.removeEventListener("abort", onAbort);
        resolve(value);
      },
      (err) => {
        signal.removeEventListener("abort", onAbort);
        reject(err);
      },
    );
  });
}

function authorized(req) {
  const header = req.headers.get("authorization") || "";
  const expected = `Bearer ${startup.hostToken}`;
  const a = Buffer.from(header, "utf8");
  const b = Buffer.from(expected, "utf8");
  if (a.length !== b.length) return false;
  try {
    return timingSafeEqual(a, b);
  } catch {
    return false;
  }
}

async function callGo(path, payload) {
  const resp = await fetch(`http://localhost${path}`, {
    method: "POST",
    headers: {
      "content-type": "application/json",
      authorization: `Bearer ${startup.callbackToken}`,
    },
    body: JSON.stringify(payload ?? {}),
    unix: startup.callbackSocketPath,
  });
  const text = await resp.text();
  let data = {};
  if (text) {
    try {
      data = JSON.parse(text);
    } catch {
      data = {};
    }
  }
  if (!resp.ok) {
    if (resp.status === 404) return null;
    throw new Error(data && typeof data.error === "string" ? data.error : "callback failed");
  }
  return data;
}

async function getAuth(accountHandle) {
  if (!accountHandle) return null;
  const res = await callGo("/internal/auth/get", { accountHandle });
  return res && res.credential ? res.credential : null;
}

async function setAuth(accountHandle, credential) {
  if (!accountHandle) throw new Error("auth store unavailable");
  const res = await callGo("/internal/auth/set", { accountHandle, credential });
  if (!res || res.ok !== true) throw new Error("auth persistence failed");
  return true;
}

function makeClient(accountHandle) {
  const client = {
    auth: {
      async get() {
        const credential = await getAuth(accountHandle);
        return { data: credential ?? undefined };
      },
      async set(params) {
        const body = params && params.body ? params.body : params ?? {};
        await setAuth(accountHandle, body);
        return { data: true };
      },
    },
    app: {
      async log() {
        return { data: true };
      },
    },
  };
  // Deliberately no client.tui: update checks and toast output never run.
  return client;
}

function makeGetAuth(accountHandle) {
  return async () => {
    const credential = await getAuth(accountHandle);
    return credential ?? undefined;
  };
}

async function loadPluginFactory(entryPath) {
  if (!entryPath || typeof entryPath !== "string") {
    throw new Error("entry path is required");
  }
  const url = pathToFileURL(entryPath);
  try {
    const st = statSync(entryPath);
    url.searchParams.set("mtime", String(st.mtimeMs));
  } catch {
    // Ignore stat failures; Bun will produce a clear import error.
  }
  const mod = await import(url.href);
  return pickFactory(mod);
}

function pickFactory(mod) {
  if (!mod) throw new Error("plugin module is empty");
  if (typeof mod.default === "function") return mod.default;
  if (mod.default && typeof mod.default.server === "function") return mod.default.server;
  if (typeof mod.server === "function") return mod.server;
  if (typeof mod.Plugin === "function") return mod.Plugin;
  for (const [key, value] of Object.entries(mod)) {
    if (key === "default") continue;
    if (typeof value === "function") return value;
  }
  throw new Error("plugin entry exports no function");
}

async function createPluginContext({ entryPath, options, accountHandle }) {
  const factory = await loadPluginFactory(entryPath);
  const client = makeClient(accountHandle || null);
  const hooks = await factory({ client }, options && typeof options === "object" ? options : {});
  if (!hooks || typeof hooks !== "object") {
    throw new Error("plugin returned no hooks");
  }
  const cfg = { provider: {} };
  if (typeof hooks.config === "function") {
    await hooks.config(cfg);
  }
  const providers = cfg && cfg.provider && typeof cfg.provider === "object" ? cfg.provider : {};
  let providerId =
    (hooks.auth && typeof hooks.auth.provider === "string" && hooks.auth.provider) ||
    (hooks.provider && typeof hooks.provider.id === "string" && hooks.provider.id) ||
    "";
  if (!providerId) {
    const keys = Object.keys(providers);
    if (keys.length > 0) providerId = keys[0];
  }
  if (!providerId) {
    throw new Error("plugin did not declare a provider id");
  }
  const providerConfig = providers[providerId] && typeof providers[providerId] === "object" ? providers[providerId] : {};
  return { hooks, client, providerId, providerConfig };
}

function instanceKey({ packageId, providerId, accountHandle, options }) {
  return JSON.stringify([packageId || "", accountHandle || "", providerId || "", options || {}]);
}

async function getInstance(body, accountHandleOverride) {
  const packageId = String(body.packageId || "");
  const entryPath = String(body.entryPath || "");
  const options = body.options && typeof body.options === "object" ? body.options : {};
  const accountHandle = accountHandleOverride !== undefined ? accountHandleOverride : String(body.accountHandle || "");
  const requestedProviderId = String(body.providerId || "");
  if (!entryPath) throw new Error("entry path is required");
  const key = instanceKey({ packageId, providerId: requestedProviderId, accountHandle, options });
  let inst = instances.get(key);
  if (!inst) {
    const ctx = await createPluginContext({ entryPath, options, accountHandle });
    inst = {
      ...ctx,
      packageId,
      entryPath,
      options,
      accountHandle,
      loaderPromise: null,
    };
    if (requestedProviderId && !inst.providerId) inst.providerId = requestedProviderId;
    instances.set(key, inst);
  }
  return inst;
}

function getLoader(inst) {
  if (!inst.loaderPromise) {
    const loader = inst.hooks && inst.hooks.auth && inst.hooks.auth.loader;
    if (typeof loader !== "function") {
      throw new Error("plugin does not implement auth.loader");
    }
    const getAuthFn = makeGetAuth(inst.accountHandle);
    inst.loaderPromise = Promise.resolve()
      .then(() => loader(getAuthFn, inst.providerConfig))
      .catch((err) => {
        inst.loaderPromise = null;
        throw err;
      });
  }
  return inst.loaderPromise;
}

async function loadProviderConfig(inst) {
  if (inst.providerConfig && Object.keys(inst.providerConfig).length > 0) {
    return inst.providerConfig;
  }
  const cfg = { provider: {} };
  if (typeof inst.hooks.config === "function") {
    await inst.hooks.config(cfg);
  }
  const providers = cfg && cfg.provider && typeof cfg.provider === "object" ? cfg.provider : {};
  if (providers[inst.providerId] && typeof providers[inst.providerId] === "object") {
    inst.providerConfig = providers[inst.providerId];
  }
  return inst.providerConfig || {};
}

function normalizeInspect(entryPath, options) {
  return createPluginContext({ entryPath, options, accountHandle: null }).then(({ hooks, providerId, providerConfig }) => {
    const models = [];
    const rawModels = providerConfig && providerConfig.models && typeof providerConfig.models === "object" ? providerConfig.models : {};
    for (const [id, m] of Object.entries(rawModels)) {
      const model = m && typeof m === "object" ? m : {};
      const limit = model.limit && typeof model.limit === "object" ? model.limit : {};
      const contextWindow = Number(limit.context || model.contextWindow || 0);
      const maxOutputTokens = Number(limit.output || model.maxOutputTokens || 0);
      const modalities =
        model.modalities && typeof model.modalities === "object" ? model.modalities : {};
      models.push({
        id,
        name: typeof model.name === "string" && model.name ? model.name : id,
        contextWindow: Number.isFinite(contextWindow) && contextWindow > 0 ? Math.trunc(contextWindow) : 0,
        maxOutputTokens: Number.isFinite(maxOutputTokens) && maxOutputTokens > 0 ? Math.trunc(maxOutputTokens) : 0,
        reasoning: Boolean(model.reasoning),
        toolCall: Boolean(model.tool_call ?? model.toolCall),
        modalities: {
          input: Array.isArray(modalities.input) ? modalities.input.filter((x) => typeof x === "string") : [],
          output: Array.isArray(modalities.output) ? modalities.output.filter((x) => typeof x === "string") : [],
        },
        variants:
          model.variants && typeof model.variants === "object" ? Object.keys(model.variants) : [],
      });
    }
    const methodList = hooks.auth && Array.isArray(hooks.auth.methods) ? hooks.auth.methods : [];
    const authMethods = methodList.map((m, index) => ({
      index,
      type: m && typeof m.type === "string" && m.type ? m.type : "api",
      label: m && typeof m.label === "string" && m.label ? m.label : m && m.type ? String(m.type) : "auth",
    }));
    const baseURL =
      (providerConfig.options && typeof providerConfig.options.baseURL === "string" && providerConfig.options.baseURL) ||
      (typeof providerConfig.api === "string" && providerConfig.api) ||
      "";
    return {
      providerId,
      displayName:
        (typeof providerConfig.name === "string" && providerConfig.name) || providerId,
      baseURL,
      models,
      authMethods,
      hasUsage: Boolean(hooks.auth && typeof hooks.auth.usage === "function"),
      hasModelFilter: Boolean(hooks.provider && typeof hooks.provider.models === "function"),
      rawProviderConfig: providerConfig,
    };
  });
}

function normalizeUsageResult(raw) {
  const out = {};
  if (!raw || typeof raw !== "object") return out;
  if (typeof raw.plan === "string" && raw.plan) out.plan = raw.plan;
  if (typeof raw.user === "string" && raw.user) out.user = raw.user;
  if (typeof raw.signIn === "string" && raw.signIn) out.signIn = raw.signIn;
  if (typeof raw.error === "string" && raw.error) out.error = raw.error;
  if (Array.isArray(raw.windows)) {
    out.windows = raw.windows
      .filter((w) => w && typeof w === "object")
      .map((w) => {
        const item = { name: typeof w.name === "string" ? w.name : "" };
        if (typeof w.used === "number" && Number.isFinite(w.used)) item.used = w.used;
        if (typeof w.resetsAt === "string" && w.resetsAt) item.resetsAt = w.resetsAt;
        return item;
      });
  }
  return out;
}

function normalizeAuthResult(raw) {
  if (!raw || typeof raw !== "object" || raw.type !== "success") {
    return { ok: false, result: { type: "failed" }, error: "authorization failed" };
  }
  const result = { type: "success" };
  if (typeof raw.refresh === "string" && raw.refresh) result.refresh = raw.refresh;
  if (typeof raw.access === "string" && raw.access) result.access = raw.access;
  if (raw.expires !== undefined && raw.expires !== null && Number.isFinite(Number(raw.expires))) {
    result.expires = Math.trunc(Number(raw.expires));
  }
  if (typeof raw.accountId === "string" && raw.accountId) result.accountId = raw.accountId;
  if (typeof raw.key === "string" && raw.key) result.key = raw.key;
  if (typeof raw.provider === "string" && raw.provider) result.provider = raw.provider;
  return { ok: true, result };
}

function purgeSession(sessionId) {
  const session = loginSessions.get(sessionId);
  if (!session) return null;
  if (session.timer) clearTimeout(session.timer);
  loginSessions.delete(sessionId);
  return session;
}

async function handleAuthStart(body) {
  const entryPath = String(body.entryPath || "");
  const options = body.options && typeof body.options === "object" ? body.options : {};
  const methodIndex = Number(body.methodIndex || 0);
  if (!entryPath) throw new Error("entry path is required");
  const ctx = await createPluginContext({ entryPath, options, accountHandle: null });
  const methods = ctx.hooks.auth && Array.isArray(ctx.hooks.auth.methods) ? ctx.hooks.auth.methods : [];
  const method = methods[methodIndex];
  if (!method || typeof method.authorize !== "function") {
    throw new Error("auth method is unavailable");
  }
  const started = await method.authorize();
  if (!started || typeof started.callback !== "function") {
    throw new Error("auth method returned no callback");
  }
  const sessionId = randomUUID();
  const flowMethod = started.method === "auto" ? "auto" : "code";
  const session = {
    id: sessionId,
    packageId: String(body.packageId || ""),
    entryPath,
    options,
    providerId: ctx.providerId,
    method: flowMethod,
    callback: started.callback,
    promise: null,
    cancel: new AbortController(),
    timer: null,
  };
  if (flowMethod === "auto") {
    session.promise = Promise.resolve().then(() => started.callback());
    // Prevent unhandled rejections while the result is awaited by complete.
    session.promise.catch(() => {});
  }
  session.timer = setTimeout(() => {
    try {
      session.cancel.abort();
    } catch {}
    purgeSession(sessionId);
  }, LOGIN_SESSION_TTL_MS);
  if (session.timer && typeof session.timer.unref === "function") session.timer.unref();
  loginSessions.set(sessionId, session);
  return {
    sessionId,
    url: typeof started.url === "string" ? started.url : "",
    instructions: typeof started.instructions === "string" ? started.instructions : "",
    method: flowMethod,
    providerId: ctx.providerId,
  };
}

async function handleAuthComplete(req, body) {
  const sessionId = String(body.sessionId || "");
  const session = loginSessions.get(sessionId);
  if (!session) {
    return jsonResponse({ ok: false, result: { type: "failed" }, error: "login session not found" }, 404);
  }
  const input = typeof body.input === "string" ? body.input : "";
  let result;
  try {
    let work;
    if (session.method === "auto") {
      work = session.promise;
    } else {
      work = Promise.resolve().then(() => session.callback(input || undefined));
    }
    if (req.signal) {
      work = raceAbort(work, req.signal);
    }
    work = raceAbort(work, session.cancel.signal);
    result = await work;
  } catch {
    purgeSession(sessionId);
    return jsonResponse({ ok: false, result: { type: "failed" }, error: "authorization failed" });
  }
  purgeSession(sessionId);
  return jsonResponse(normalizeAuthResult(result));
}

function handleAuthCancel(body) {
  const sessionId = String(body.sessionId || "");
  const session = purgeSession(sessionId);
  if (session) {
    try {
      session.cancel.abort();
    } catch {}
  }
  return { ok: true };
}

async function handleModels(req, body) {
  if (!body.accountHandle) throw new Error("account handle is required");
  const inst = await getInstance(body);
  const providerConfig = await loadProviderConfig(inst);
  const filter = inst.hooks.provider && inst.hooks.provider.models;
  if (typeof filter !== "function") {
    return { models: Object.keys(providerConfig.models || {}) };
  }
  const auth = await getAuth(inst.accountHandle);
  const result = await filter(providerConfig, { auth: auth ?? undefined, signal: req.signal });
  return { models: result && typeof result === "object" ? Object.keys(result) : [] };
}

async function handleUsage(req, body) {
  if (!body.accountHandle) throw new Error("account handle is required");
  const inst = await getInstance(body);
  const providerConfig = await loadProviderConfig(inst);
  const usage = inst.hooks.auth && inst.hooks.auth.usage;
  if (typeof usage !== "function") {
    return {};
  }
  const getAuthFn = makeGetAuth(inst.accountHandle);
  const result = await usage(getAuthFn, providerConfig, {
    asked: Boolean(body.asked),
    signal: req.signal,
  });
  return normalizeUsageResult(result);
}

async function handleFetch(req) {
  const packageId = req.headers.get("x-crabbro-package-id") || "";
  const entryPath = req.headers.get("x-crabbro-entry-path") || "";
  const providerId = req.headers.get("x-crabbro-provider-id") || "";
  const accountHandle = req.headers.get("x-crabbro-account-handle") || "";
  const targetURLHeader = req.headers.get("x-crabbro-target-url") || "";
  const method = (req.headers.get("x-crabbro-method") || "GET").toUpperCase();
  if (!entryPath || !targetURLHeader || !packageId || !providerId || !accountHandle) {
    return jsonResponse({ error: "incomplete fetch headers" }, 400);
  }
  let options = {};
  const optionsHeader = req.headers.get("x-crabbro-options");
  if (optionsHeader) {
    try {
      options = JSON.parse(Buffer.from(optionsHeader, "base64").toString("utf8"));
    } catch {
      options = {};
    }
  }
  const inst = await getInstance(
    { packageId, entryPath, providerId, options, accountHandle },
    accountHandle,
  );
  const providerConfig = await loadProviderConfig(inst);
  const loader = await getLoader(inst);
  let targetURL = targetURLHeader;
  const loaderBase = loader && typeof loader.baseURL === "string" ? loader.baseURL : "";
  if (loaderBase && !/^https?:\/\//i.test(targetURL)) {
    try {
      targetURL = new URL(targetURL, loaderBase).toString();
    } catch {}
  }
  const forwardHeaders = {};
  for (const [name, value] of req.headers.entries()) {
    const lower = name.toLowerCase();
    if (
      lower === "authorization" ||
      lower === "host" ||
      lower === "content-length" ||
      lower === "connection" ||
      lower === "transfer-encoding" ||
      lower.startsWith("x-crabbro-")
    ) {
      continue;
    }
    forwardHeaders[name] = value;
  }
  let body;
  if (method !== "GET" && method !== "HEAD") {
    const buf = new Uint8Array(await req.arrayBuffer());
    if (buf.byteLength > 0) body = buf;
  }
  const controller = new AbortController();
  const abortFromRequest = () => {
    try {
      controller.abort(req.signal ? req.signal.reason : undefined);
    } catch {
      try {
        controller.abort();
      } catch {}
    }
  };
  if (req.signal) {
    if (req.signal.aborted) abortFromRequest();
    else req.signal.addEventListener("abort", abortFromRequest, { once: true });
  }
  const init = { method, headers: forwardHeaders, signal: controller.signal };
  if (body !== undefined) init.body = body;
  let upstream;
  try {
    if (loader && typeof loader.fetch === "function") {
      upstream = await loader.fetch(targetURL, init);
    } else {
      const hasAPIKey = Boolean(loader && typeof loader.apiKey === "string" && loader.apiKey.trim() !== "");
      const hasHeaders = Boolean(
        loader &&
          loader.headers &&
          typeof loader.headers === "object" &&
          Object.values(loader.headers).some((v) => typeof v === "string" && v.trim() !== ""),
      );
      let isVirtualLocal = false;
      try {
        const parsedTarget = new URL(targetURL);
        isVirtualLocal = parsedTarget.hostname.toLowerCase().endsWith(".local");
      } catch {
        isVirtualLocal = true;
      }
      if (isVirtualLocal || (!hasAPIKey && !hasHeaders)) {
        return new Response(
          JSON.stringify({
            error: {
              code: "OAUTH_NOT_SIGNED_IN",
              message: "OpenCode provider is not signed in",
            },
          }),
          {
            status: 401,
            headers: {
              "content-type": "application/json",
              "x-should-retry": "false",
            },
          },
        );
      }
      const headers = new Headers(forwardHeaders);
      if (loader && loader.headers && typeof loader.headers === "object") {
        for (const [k, v] of Object.entries(loader.headers)) {
          if (typeof v === "string") headers.set(k, v);
        }
      }
      if (hasAPIKey && !headers.has("authorization")) {
        headers.set("authorization", `Bearer ${loader.apiKey}`);
      }
      upstream = await fetch(targetURL, { ...init, headers });
    }
  } catch {
    return jsonResponse({ error: "provider fetch failed" }, 502);
  }
  if (!(upstream instanceof Response)) {
    return jsonResponse({ error: "provider fetch returned invalid response" }, 502);
  }
  if (!upstream.body || upstream.status === 204 || upstream.status === 205 || upstream.status === 304) {
    return upstream;
  }
  const reader = upstream.body.getReader();
  const stream = new ReadableStream({
    async pull(streamController) {
      try {
        const { done, value } = await reader.read();
        if (done) streamController.close();
        else streamController.enqueue(value);
      } catch (err) {
        try {
          streamController.error(err);
        } catch {}
      }
    },
    cancel(reason) {
      try {
        controller.abort(reason);
      } catch {}
      try {
        reader.cancel(reason);
      } catch {}
    },
  });
  const headers = new Headers(upstream.headers);
  return new Response(stream, {
    status: upstream.status,
    statusText: upstream.statusText,
    headers,
  });
}

async function handleRequest(req) {
  if (!authorized(req)) {
    return jsonResponse({ error: "unauthorized" }, 401);
  }
  const url = new URL(req.url);
  const path = url.pathname;
  if (req.method === "GET" && path === "/v1/health") {
    return jsonResponse({ ok: true, pid: process.pid, bunVersion: Bun.version });
  }
  if (req.method === "POST" && path === "/v1/fetch") {
    return handleFetch(req);
  }
  if (req.method !== "POST") {
    return jsonResponse({ error: "not found" }, 404);
  }
  const body = await (async () => {
    const text = await req.text();
    if (!text) return {};
    const parsed = JSON.parse(text);
    if (!parsed || typeof parsed !== "object" || Array.isArray(parsed)) {
      throw new Error("invalid json");
    }
    return parsed;
  })();
  switch (path) {
    case "/v1/inspect": {
      return jsonResponse(await normalizeInspect(String(body.entryPath || ""), body.options || {}));
    }
    case "/v1/auth/start": {
      return jsonResponse(await handleAuthStart(body));
    }
    case "/v1/auth/complete": {
      return handleAuthComplete(req, body);
    }
    case "/v1/auth/cancel": {
      return jsonResponse(handleAuthCancel(body));
    }
    case "/v1/models": {
      return jsonResponse(await handleModels(req, body));
    }
    case "/v1/usage": {
      return jsonResponse(await handleUsage(req, body));
    }
    case "/v1/account/invalidate": {
      const handle = String(body.accountHandle || "");
      for (const [key, inst] of instances) {
        if (inst.accountHandle === handle) {
          instances.delete(key);
        }
      }
      return jsonResponse({ ok: true });
    }
    default:
      return jsonResponse({ error: "not found" }, 404);
  }
}

let server;
try {
  server = Bun.serve({
    unix: startup.socketPath,
    idleTimeout: 0,
    async fetch(req) {
      try {
        return await handleRequest(req);
      } catch (err) {
        return jsonResponse({ error: safeMessage(err) }, 500);
      }
    },
  });
  try {
    chmodSync(startup.socketPath, 0o600);
  } catch {
    await Bun.sleep(10);
    try {
      chmodSync(startup.socketPath, 0o600);
    } catch {}
  }
  const shutdown = () => {
    try {
      server.stop(true);
    } catch {}
    process.exit(0);
  };
  process.stdin.on("data", () => {});
  process.stdin.on("end", shutdown);
  process.stdin.on("close", shutdown);
  process.stdin.resume();
  process.on("SIGTERM", shutdown);
  process.on("SIGINT", shutdown);
  emitReady({
    ready: true,
    pid: process.pid,
    bunVersion: Bun.version,
    socketPath: startup.socketPath,
  });
} catch (err) {
  emitReady({ ready: false, error: safeMessage(err) });
  process.exit(1);
}
