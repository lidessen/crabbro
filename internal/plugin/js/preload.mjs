// Sandbox runtime installed in every plugin worker/process isolate before the
// plugin entry is imported. It runs on Bun 1.5 where neither
// node:module.register() nor Bun.plugin() onResolve intercepts built-in
// modules, so the sandbox works by combining:
//
//   1. an onLoad hook that scans static imports and rewrites every dynamic
//      import()/require() call through frozen host guards;
//   2. a first-registered onResolve hook that resolves plugin modules itself
//      and forbids plugin code from importing host runtime files;
//   3. realm lockdown: safe globalThis, no Bun/fetch/WebSocket/Worker/eval/
//      Function constructors, locked process methods, neutralised Bun APIs.

import { createRequire, isBuiltin } from "node:module";
import { pathToFileURL, fileURLToPath } from "node:url";
import { dirname, extname, resolve as resolvePath } from "node:path";
import { readFileSync, realpathSync } from "node:fs";

const realGlobal = globalThis;
const bunObject = Bun;
const BunPlugin = Bun.plugin;
const TranspilerCtor = Bun.Transpiler;
const FunctionCtor = Function;
const URLCtor = URL;
const NativeError = Error;
const NativeTypeError = TypeError;

// Capture primordials before any plugin code executes so mutating
// Set.prototype, String.prototype, Object.prototype, Map.prototype,
// RegExp.prototype, Function.prototype, or URL.prototype cannot bypass guards.
const ObjectCreate = Object.create;
const ObjectFreeze = Object.freeze;
const ObjectDefineProperty = Object.defineProperty;
const ObjectGetOwnPropertyDescriptor = Object.getOwnPropertyDescriptor;
const ObjectGetOwnPropertyNames = Object.getOwnPropertyNames;
const ObjectGetPrototypeOf = Object.getPrototypeOf;
const ObjectSetPrototypeOf = Object.setPrototypeOf;
const fnCall = Function.prototype.call;
const fnBind = Function.prototype.bind;
const callFn = fnCall.bind(fnCall);
const objHasOwnProp = Object.prototype.hasOwnProperty;
const hasOwn = (obj, key) => callFn(objHasOwnProp, obj, key);
const strStartsWithFn = String.prototype.startsWith;
const strEndsWithFn = String.prototype.endsWith;
const strSliceFn = String.prototype.slice;
const strSplitFn = String.prototype.split;
const strIndexOfFn = String.prototype.indexOf;
const strCharCodeAtFn = String.prototype.charCodeAt;
const strToLowerCaseFn = String.prototype.toLowerCase;
const strTrimFn = String.prototype.trim;
const arrPushFn = Array.prototype.push;
const arrJoinFn = Array.prototype.join;
const arrSortFn = Array.prototype.sort;
const regExpTestFn = RegExp.prototype.test;
const jsonStringify = JSON.stringify;
const mathMin = Math.min;
const strStartsWith = (s, prefix) => callFn(strStartsWithFn, s, prefix);
const strEndsWith = (s, suffix) => callFn(strEndsWithFn, s, suffix);
const strSlice = (s, start, end) => (end === undefined ? callFn(strSliceFn, s, start) : callFn(strSliceFn, s, start, end));
const strSplit = (s, sep) => callFn(strSplitFn, s, sep);
const strIndexOf = (s, sub) => callFn(strIndexOfFn, s, sub);
const strCharCodeAt = (s, i) => callFn(strCharCodeAtFn, s, i);
const strToLowerCase = (s) => callFn(strToLowerCaseFn, s);
const strTrim = (s) => callFn(strTrimFn, s);
const arrPush = (arr, val) => callFn(arrPushFn, arr, val);
const arrJoin = (arr, sep) => callFn(arrJoinFn, arr, sep);
const arrSort = (arr, cmp) => callFn(arrSortFn, arr, cmp);
const regexTest = (re, s) => callFn(regExpTestFn, re, s);
const urlHrefGetter = ObjectGetOwnPropertyDescriptor(URLCtor.prototype, "href")?.get;
const urlHref = (u) => (urlHrefGetter ? callFn(urlHrefGetter, u) : u.href);
const winDriveRe = /^[A-Za-z]:[\\/]/;
const numCharRe = /[0-9A-Za-z_.]/;

const createRequireFn = createRequire;
const isBuiltinFn = isBuiltin;
const pathToFileURLFn = pathToFileURL;
const fileURLToPathFn = fileURLToPath;
const dirnameFn = dirname;
const extnameFn = extname;
const resolvePathFn = resolvePath;
const readFileSyncFn = readFileSync;
const realpathSyncFn = realpathSync;

function makeNullSet(items) {
  const dict = ObjectCreate(null);
  for (let i = 0; i < items.length; i++) {
    ObjectDefineProperty(dict, items[i], {
      value: true,
      writable: false,
      configurable: false,
      enumerable: true,
    });
  }
  return ObjectFreeze(dict);
}

const runtimePath = fileURLToPathFn(new URLCtor(".", import.meta.url));
const hostNames = ["preload.mjs", "worker.mjs", "process.mjs", "host.mjs", "loader.mjs"];
const hostPathList = [];
for (let i = 0; i < hostNames.length; i++) {
  const p = resolvePathFn(runtimePath, hostNames[i]);
  hostPathList[hostPathList.length] = p;
  try {
    hostPathList[hostPathList.length] = realpathSyncFn(p);
  } catch {
    /* the file might not be extracted in a test harness */
  }
}
const hostPaths = makeNullSet(hostPathList);

const allowed = makeNullSet([
  "assert",
  "assert/strict",
  "buffer",
  "crypto",
  "events",
  "path",
  "path/posix",
  "process",
  "querystring",
  "stream",
  "stream/promises",
  "string_decoder",
  "timers",
  "timers/promises",
  "url",
  "util",
  "zlib",
]);

function isHostPath(p) {
  if (typeof p !== "string" || p === "") return false;
  if (hasOwn(hostPaths, p)) return true;
  try {
    if (hasOwn(hostPaths, realpathSyncFn(p))) return true;
  } catch {
    /* a bare specifier or a virtual path */
  }
  return false;
}

function builtinSpecifier(spec) {
  return strStartsWith(spec, "node:") || strStartsWith(spec, "bun:") || spec === "bun" || isBuiltinFn(spec);
}

function validateSpecifier(spec) {
  if (typeof spec !== "string") {
    throw new NativeTypeError("module specifier must be a string");
  }
  if (spec === "bun" || strStartsWith(spec, "bun:")) {
    throw new NativeError("permission denied: " + spec);
  }
  if (strStartsWith(spec, "node:") || isBuiltinFn(spec)) {
    const name = strStartsWith(spec, "node:") ? strSlice(spec, 5) : spec;
    if (!hasOwn(allowed, name)) {
      throw new NativeError("permission denied: " + spec);
    }
  }
}

// --- source lexer + rewriter ------------------------------------------------

const keywordAllowsRegex = makeNullSet([
  "return", "typeof", "void", "delete", "in", "instanceof", "new", "throw",
  "case", "do", "else", "yield", "await", "of",
]);

function tokenizeJS(source) {
  const tokens = [];
  const len = source.length;
  let i = 0;
  if (strStartsWith(source, "#!")) {
    while (i < len && source[i] !== "\n") i++;
  }
  const isIdentStart = (ch) => {
    const c = strCharCodeAt(ch, 0);
    return (ch >= "a" && ch <= "z") || (ch >= "A" && ch <= "Z") || ch === "_" || ch === "$" || c > 127;
  };
  const isIdentPart = (ch) => isIdentStart(ch) || (ch >= "0" && ch <= "9");
  const push = (type, start, end, value) => {
    tokens[tokens.length] = { type, start, end, value: value !== undefined ? value : strSlice(source, start, end) };
  };
  const regexAllowed = () => {
    const t = tokens[tokens.length - 1];
    if (!t) return true;
    if (t.type === "punct") {
      return !(t.value === ")" || t.value === "]" || t.value === "}" || t.value === "++" || t.value === "--");
    }
    if (t.type === "ident") return hasOwn(keywordAllowsRegex, t.value);
    return false;
  };

  function scanRegex() {
    const start = i;
    i++; // opening /
    let inClass = false;
    while (i < len) {
      const ch = source[i];
      if (ch === "\\") {
        i += 2;
        continue;
      }
      if (ch === "\n" || ch === "\r") break;
      if (ch === "[") inClass = true;
      else if (ch === "]") inClass = false;
      else if (ch === "/" && !inClass) {
        i++;
        break;
      }
      i++;
    }
    while (i < len && isIdentPart(source[i])) i++;
    push("regex", start, i);
  }

  function scanCode(stopAtBrace) {
    let braceDepth = 0;
    while (i < len) {
      const ch = source[i];
      if (ch === " " || ch === "\t" || ch === "\n" || ch === "\r" || ch === "\v" || ch === "\f") {
        i++;
        continue;
      }
      if (ch === "/" && source[i + 1] === "/") {
        i += 2;
        while (i < len && source[i] !== "\n" && source[i] !== "\r") i++;
        continue;
      }
      if (ch === "/" && source[i + 1] === "*") {
        i += 2;
        while (i < len && !(source[i] === "*" && source[i + 1] === "/")) i++;
        i = mathMin(len, i + 2);
        continue;
      }
      if (ch === "'" || ch === '"') {
        const start = i;
        const quote = ch;
        i++;
        while (i < len) {
          const c = source[i];
          if (c === "\\") {
            i += 2;
            continue;
          }
          if (c === quote) {
            i++;
            break;
          }
          if (c === "\n" || c === "\r") break;
          i++;
        }
        push("string", start, i);
        continue;
      }
      if (ch === "`") {
        scanTemplate();
        continue;
      }
      if (ch === "/" && regexAllowed()) {
        scanRegex();
        continue;
      }
      if (isIdentStart(ch)) {
        const start = i;
        i++;
        while (i < len && isIdentPart(source[i])) i++;
        push("ident", start, i);
        continue;
      }
      if (ch >= "0" && ch <= "9") {
        const start = i;
        i++;
        while (i < len && regexTest(numCharRe, source[i])) i++;
        push("number", start, i);
        continue;
      }
      if (ch === "{") {
        if (stopAtBrace) braceDepth++;
        push("punct", i, i + 1);
        i++;
        continue;
      }
      if (ch === "}") {
        if (stopAtBrace && braceDepth === 0) {
          i++;
          return;
        }
        if (stopAtBrace) braceDepth--;
        push("punct", i, i + 1);
        i++;
        continue;
      }
      if ((ch === "+" && source[i + 1] === "+") || (ch === "-" && source[i + 1] === "-")) {
        push("punct", i, i + 2);
        i += 2;
        continue;
      }
      push("punct", i, i + 1);
      i++;
    }
  }

  function scanTemplate() {
    let chunkStart = i;
    i++; // opening `
    while (i < len) {
      const ch = source[i];
      if (ch === "\\") {
        i += 2;
        continue;
      }
      if (ch === "`") {
        i++;
        push("template", chunkStart, i);
        return;
      }
      if (ch === "$" && source[i + 1] === "{") {
        if (i > chunkStart) push("template", chunkStart, i);
        const bracePos = i;
        i += 2;
        push("punct", bracePos, bracePos + 2, "{");
        scanCode(true);
        push("punct", i - 1, i, "}");
        chunkStart = i;
        continue;
      }
      i++;
    }
    push("template", chunkStart, len);
  }

  scanCode(false);
  return tokens;
}

function rewriteSource(source, moduleURL) {
  const tokens = tokenizeJS(source);
  const edits = [];
  for (let k = 0; k < tokens.length; k++) {
    const t = tokens[k];
    if (t.type !== "ident") continue;
    const prev = tokens[k - 1];
    const next = tokens[k + 1];
    const isProperty = !!(prev && prev.type === "punct" && prev.value === ".");
    if (t.value === "import") {
      if (isProperty) continue;
      if (next && next.type === "punct" && next.value === "(") {
        arrPush(edits, { start: t.start, end: t.end, text: "globalThis.__crabbro_import" });
        arrPush(edits, { start: next.end, end: next.end, text: " " + jsonStringify(moduleURL) + "," });
        continue;
      }
      const t1 = tokens[k + 1];
      const t2 = tokens[k + 2];
      const t3 = tokens[k + 3];
      const t4 = tokens[k + 4];
      if (
        t1 && t1.type === "punct" && t1.value === "." &&
        t2 && t2.type === "ident" && t2.value === "meta" &&
        t3 && t3.type === "punct" && t3.value === "." &&
        t4 && t4.type === "ident" && t4.value === "require"
      ) {
        arrPush(edits, { start: t.start, end: t4.end, text: "globalThis.__crabbro_blocked" });
        k += 4;
      }
      continue;
    }
    if (t.value === "require") {
      if (isProperty) continue;
      if (next && next.type === "punct" && next.value === "(") {
        arrPush(edits, { start: t.start, end: t.end, text: "globalThis.__crabbro_require" });
        arrPush(edits, { start: next.end, end: next.end, text: " " + jsonStringify(moduleURL) + "," });
      }
    }
  }
  if (edits.length === 0) return source;
  arrSort(edits, (a, b) => a.start - b.start || a.end - b.end);
  let out = "";
  let pos = 0;
  for (let idx = 0; idx < edits.length; idx++) {
    const e = edits[idx];
    if (e.start < pos) continue;
    out += strSlice(source, pos, e.start) + e.text;
    pos = e.end;
  }
  out += strSlice(source, pos);
  return out;
}

function buildPrelude(moduleURL) {
  return arrJoin([
    '"use strict";',
    "const Bun = undefined;",
    ";(function () {",
    "  try {",
    "    if (typeof require === \"function\") {",
    "      var g = globalThis.__crabbro_bindRequire(" + jsonStringify(moduleURL) + ");",
    "      require = g;",
    "      if (typeof module !== \"undefined\" && module) module.require = g;",
    "    }",
    "  } catch (e) {}",
    "})();",
    "try {",
    "  Object.defineProperty(import.meta, \"require\", { value: undefined, configurable: false, writable: false });",
    "} catch (e) {}",
    "",
  ], "\n");
}

function loaderFor(path) {
  const ext = strToLowerCase(extnameFn(path));
  if (ext === ".ts" || ext === ".mts" || ext === ".cts") return "ts";
  if (ext === ".tsx") return "tsx";
  if (ext === ".jsx") return "jsx";
  return "js";
}

function resolvePluginModule(args) {
  const spec = args.path;
  if (typeof spec !== "string" || spec === "") return undefined;
  if (spec === "bun" || strStartsWith(spec, "bun:") || strStartsWith(spec, "node:") || isBuiltinFn(spec)) {
    return undefined;
  }
  let importerPath = args.importer || "";
  if (strStartsWith(importerPath, "file:")) {
    try {
      importerPath = fileURLToPathFn(importerPath);
    } catch {
      importerPath = "";
    }
  }
  const importerIsHost = !!importerPath && isHostPath(importerPath);
  let resolved;
  if (strStartsWith(spec, "file:")) {
    try {
      resolved = fileURLToPathFn(spec);
    } catch {
      return undefined;
    }
  } else if (strStartsWith(spec, "/") || regexTest(winDriveRe, spec)) {
    resolved = spec;
  } else if (strStartsWith(spec, ".")) {
    if (!importerPath) return undefined;
    resolved = resolvePathFn(dirnameFn(importerPath), spec);
  } else {
    try {
      const baseURL = importerPath
        ? urlHref(pathToFileURLFn(importerPath))
        : urlHref(pathToFileURLFn(resolvePathFn(runtimePath, "worker.mjs")));
      resolved = requireFor(baseURL).resolve(spec);
    } catch {
      return undefined;
    }
  }
  if (!importerIsHost && isHostPath(resolved)) {
    throw new NativeError("permission denied: host module");
  }
  return { path: resolved };
}

async function loadPluginModule(args) {
  const path = args.path;
  if (isHostPath(path)) return undefined;
  const loader = loaderFor(path);
  let source = readFileSyncFn(path, "utf8");
  if (strCharCodeAt(source, 0) === 0xfeff) source = strSlice(source, 1);
  if (strStartsWith(source, "#!")) {
    const nl = strIndexOf(source, "\n");
    source = nl >= 0 ? strSlice(source, nl + 1) : "";
  }
  const transpiler = new TranspilerCtor({ loader });
  const imports = transpiler.scanImports(source);
  for (let i = 0; i < imports.length; i++) {
    const imp = imports[i];
    if (!imp || typeof imp.path !== "string" || imp.path === "") continue;
    // Static imports cannot be caught by plugin code, so reject them before
    // evaluation. Literal dynamic imports and require() calls are rewritten
    // to the runtime guards so plugin try/catch can observe the denial.
    if (imp.kind === "import-statement" || imp.kind === "export-from" || imp.kind === "import-rule") {
      validateSpecifier(imp.path);
    }
  }
  let js = transpiler.transformSync(source);
  const moduleURL = urlHref(pathToFileURLFn(path));
  js = rewriteSource(js, moduleURL);
  js = buildPrelude(moduleURL) + js;
  return { contents: js, loader: "js" };
}

// --- guards -----------------------------------------------------------------

const requireCache = ObjectCreate(null);

function requireFor(base) {
  let entry = hasOwn(requireCache, base) ? requireCache[base] : undefined;
  if (!entry) {
    const req = createRequireFn(base);
    entry = { req, resolve: callFn(fnBind, req.resolve, req) };
    ObjectDefineProperty(requireCache, base, {
      value: entry,
      writable: false,
      configurable: false,
      enumerable: false,
    });
  }
  return entry;
}

function resolveTarget(base, spec) {
  validateSpecifier(spec);
  if (strStartsWith(spec, "node:") || isBuiltinFn(spec)) return null;
  let target;
  if (
    strStartsWith(spec, "./") || strStartsWith(spec, "../") || strStartsWith(spec, "/") ||
    strStartsWith(spec, "file:") || regexTest(winDriveRe, spec)
  ) {
    target = urlHref(new URLCtor(spec, base));
  } else {
    try {
      target = urlHref(pathToFileURLFn(requireFor(base).resolve(spec)));
    } catch {
      throw new NativeError("cannot resolve module: " + spec);
    }
  }
  let targetPath = target;
  if (strStartsWith(target, "file:")) {
    try {
      targetPath = fileURLToPathFn(target);
    } catch {
      /* keep URL */
    }
  }
  if (isHostPath(targetPath)) {
    throw new NativeError("permission denied: host module");
  }
  return target;
}

function createGuards() {
  const nativeImport = (specifier, options) => import(specifier, options);

  const guardImport = async function __crabbro_import(base, spec, options) {
    if (typeof base !== "string") throw new NativeTypeError("invalid import base");
    const target = resolveTarget(base, spec);
    if (target === null) return await nativeImport(spec, options);
    return await nativeImport(target, options);
  };

  const guardRequire = function __crabbro_require(base, spec) {
    if (typeof base !== "string") throw new NativeTypeError("invalid require base");
    validateSpecifier(spec);
    if (strStartsWith(spec, "node:") || isBuiltinFn(spec)) {
      return requireFor(base).req(spec);
    }
    resolveTarget(base, spec);
    return requireFor(base).req(spec);
  };

  const bindRequire = function __crabbro_bindRequire(base) {
    if (typeof base !== "string") throw new NativeTypeError("invalid require base");
    const bound = function (spec) {
      return guardRequire(base, spec);
    };
    try {
      ObjectDefineProperty(bound, "resolve", {
        value: (spec) => {
          validateSpecifier(spec);
          return requireFor(base).resolve(spec);
        },
        enumerable: false,
        writable: false,
        configurable: false,
      });
    } catch {
      /* ignore */
    }
    return ObjectFreeze(bound);
  };

  const blocked = function __crabbro_blocked() {
    throw new NativeError("permission denied: import.meta.require");
  };

  return { guardImport, guardRequire, bindRequire, blocked };
}

// --- lockdown ---------------------------------------------------------------

function lockValue(obj, name, value) {
  let enumerable = false;
  try {
    const d = Object.getOwnPropertyDescriptor(obj, name);
    if (d) enumerable = !!d.enumerable;
  } catch {
    /* ignore */
  }
  try {
    Object.defineProperty(obj, name, { value, writable: false, configurable: false, enumerable });
    return true;
  } catch {
    return false;
  }
}

function lockProcess() {
  for (const name of [
    "binding", "_linkedBinding", "dlopen", "getBuiltinModule", "kill", "abort",
    "reallyExit", "_kill", "report", "chdir", "exit",
  ]) {
    lockValue(process, name, undefined);
  }
  try {
    Object.defineProperty(process, "mainModule", { value: undefined, writable: false, configurable: false });
  } catch {
    /* ignore */
  }
}

function lockFunctionConstructors() {
  const protos = [];
  try {
    arrPush(protos, FunctionCtor.prototype);
  } catch {
    /* ignore */
  }
  try {
    arrPush(protos, ObjectGetPrototypeOf(async function () {}));
  } catch {
    /* ignore */
  }
  try {
    arrPush(protos, ObjectGetPrototypeOf(function* () {}));
  } catch {
    /* ignore */
  }
  try {
    arrPush(protos, ObjectGetPrototypeOf(async function* () {}));
  } catch {
    /* ignore */
  }
  for (const proto of protos) {
    if (!proto) continue;
    try {
      Object.defineProperty(proto, "constructor", {
        value: undefined,
        writable: false,
        configurable: false,
      });
    } catch {
      /* ignore */
    }
  }
}

function neutralizeBun() {
  const bun = bunObject;
  if (!bun || typeof bun !== "object") return;
  try {
    Object.setPrototypeOf(bun, null);
  } catch {
    /* ignore */
  }
  for (const name of Object.getOwnPropertyNames(bun)) {
    const d = Object.getOwnPropertyDescriptor(bun, name);
    if (!d || !("value" in d)) continue;
    if (d.writable) {
      lockValue(bun, name, undefined);
    }
  }
  const dns = bun.dns;
  if (dns && typeof dns === "object") {
    for (const name of Object.getOwnPropertyNames(dns)) {
      const d = Object.getOwnPropertyDescriptor(dns, name);
      if (d && "value" in d && d.writable) lockValue(dns, name, undefined);
    }
  }
  for (const cls of ["ModuleGraph", "WebView"]) {
    const ctor = bun[cls];
    if (ctor && ctor.prototype) {
      for (const name of Object.getOwnPropertyNames(ctor.prototype)) {
        if (name === "constructor") continue;
        const d = Object.getOwnPropertyDescriptor(ctor.prototype, name);
        if (d && "value" in d && d.writable) {
          try {
            Object.defineProperty(ctor.prototype, name, { value: undefined, writable: false, configurable: false, enumerable: d.enumerable });
          } catch {
            /* ignore */
          }
        }
      }
    }
  }
}

function buildSafeGlobal(guards) {
  const safe = {};
  const blocked = makeNullSet([
    "Bun", "Worker", "fetch", "WebSocket", "EventSource", "XMLHttpRequest",
    "WebTransport", "ShadowRealm", "require", "eval", "Function",
    "globalThis", "self", "global", "postMessage", "onmessage", "onerror",
  ]);
  for (const name of ObjectGetOwnPropertyNames(realGlobal)) {
    if (hasOwn(blocked, name) || strStartsWith(name, "__crabbro_")) continue;
    try {
      safe[name] = realGlobal[name];
    } catch {
      /* ignore accessors that throw */
    }
  }
  for (const [name, value] of [
    ["globalThis", safe],
    ["self", safe],
    ["global", safe],
    ["__crabbro_import", guards.guardImport],
    ["__crabbro_require", guards.guardRequire],
    ["__crabbro_bindRequire", guards.bindRequire],
    ["__crabbro_blocked", guards.blocked],
  ]) {
    try {
      ObjectDefineProperty(safe, name, { value, writable: false, configurable: false, enumerable: false });
    } catch {
      /* ignore */
    }
  }
  return ObjectFreeze(safe);
}

export function installPluginSandbox(options = {}) {
  // Register the loader hook first: Bun stops at the first onResolve result
  // and the first non-null onLoad for a path, so a plugin calling Bun.plugin()
  // cannot override our resolution or load rewriting.
  BunPlugin({
    name: "crabbro-sandbox",
    setup(build) {
      build.onResolve({ filter: /.*/ }, (args) => resolvePluginModule(args));
      build.onLoad({ filter: /\.[cm]?[jt]sx?$/ }, (args) => loadPluginModule(args));
    },
  });

  const guards = createGuards();
  for (const fn of [guards.guardImport, guards.guardRequire, guards.bindRequire, guards.blocked]) {
    try {
      Object.freeze(fn);
    } catch {
      /* ignore */
    }
  }

  lockValue(realGlobal, "__crabbro_import", guards.guardImport);
  lockValue(realGlobal, "__crabbro_require", guards.guardRequire);
  lockValue(realGlobal, "__crabbro_bindRequire", guards.bindRequire);
  lockValue(realGlobal, "__crabbro_blocked", guards.blocked);

  lockProcess();
  neutralizeBun();
  lockFunctionConstructors();

  // Remove the global constructors and network/thread/loader APIs before
  // building the safe view so bare identifiers and globalThis cannot reach
  // them. Bun itself is non-configurable, so plugin modules also shadow the
  // Bun identifier in the generated prelude.
  for (const name of [
    "Worker", "fetch", "WebSocket", "EventSource", "XMLHttpRequest",
    "WebTransport", "ShadowRealm", "Function", "eval",
  ]) {
    if (name === "ShadowRealm" && !(name in realGlobal)) continue;
    lockValue(realGlobal, name, undefined);
  }

  const safeGlobal = buildSafeGlobal(guards);
  lockValue(realGlobal, "globalThis", safeGlobal);
  lockValue(realGlobal, "self", safeGlobal);
  lockValue(realGlobal, "global", safeGlobal);

  return { heapMb: Number(options.heapMb || 64), safeGlobal };
}
