import type { Request } from "./data";
import type { RequestDetail } from "./bridge";

export interface Hop {
  name: string;
  detail: string;
  code?: number;
  ms?: number;
  ok: boolean;
}

export interface Traffic {
  id: string;
  time: string;
  client: string;
  method: string;
  path: string;
  icon: string;
  source: string;
  proxy: boolean;
  gateway: boolean;
  offload: boolean;
  route: string;
  totalMs: number;
  finalCode: number;
  verdict: string;
  tone: string;
  heroNote: string;
  hops: Hop[];
  summary: string;
  error: string | null;
  headers: { k: string; v: string }[];
  focus: string;
  timestamp?: number;
  proxyDetail?: string;
  offloadDetail?: string;
  gatewayDetail?: string;
  evidenceMeta?: string;
  noErrorText?: string;
}

export function sanitizeUrlTarget(rawUrl: string): { path: string; host: string } {
  try {
    const parsed = new URL(rawUrl);
    return { path: parsed.pathname || "/", host: parsed.hostname };
  } catch {
    const withoutQuery = rawUrl.split(/[?#]/)[0] ?? "";
    const withoutAuth = withoutQuery.replace(/^[a-z][a-z0-9+.-]*:\/\/[^/@]*@/i, "");
    return { path: withoutAuth || "/", host: "" };
  }
}

function sanitizeDraftToken(value: string, stripQuery = false): string {
  let clean = value.replace(/[\r\n\t]+/g, " ").replace(/\s+/g, " ").trim();
  if (stripQuery) {
    clean = sanitizeUrlTarget(clean).path;
  }
  clean = clean
    .replace(/\bBearer\s+\S+/gi, "Bearer [redacted]")
    .replace(/\b(?:sk|rk|pk|pat|ghp|gho|xoxb|xoxp)-[A-Za-z0-9._-]{8,}\b/g, "[redacted]")
    .replace(/\b(api[_-]?key|token|secret|password|authorization)=([^\s&;,]+)/gi, "$1=[redacted]");
  return clean;
}

export function trafficFromRequest(r: Request, detail?: RequestDetail): Traffic {
  const trace = detail?.request.gateway ?? r.gatewayTrace;
  const offload = Boolean(r.offloadAttempts?.length);
  const proxy = r.kind === "proxy";
  const gateway = r.kind === "gateway" || offload;
  const source = offload ? "offload" : gateway ? "gateway" : proxy ? "proxy" : "unknown";
  const { path, host } = sanitizeUrlTarget(r.url);
  const hops: Hop[] = (trace?.attempts ?? []).map(a => ({
    name: a.plan,
    detail: [a.model, a.errorKind].filter(Boolean).join(" · "),
    code: a.status,
    ms: a.latencyMs,
    ok: Boolean(a.status && a.status < 400 && !a.errorKind),
  }));
  const failed = r.status >= 400;
  const recovered = !failed && r.status > 0 && hops.length > 1 && hops.some(h => !h.ok);
  const route = trace?.routeId ?? r.gatewayRoute ?? "";
  const timestamp = Date.parse(r.startedAt);
  const clientName =
    detail?.request.attribution?.clientName ||
    r.clientName ||
    detail?.request.attribution?.app ||
    r.clientId ||
    r.sourceId ||
    host ||
    "Unknown source";
  const clientVersion = detail?.request.attribution?.clientVersion || r.clientVersion || "";
  const clientMeta =
    detail?.request.attribution?.clientName || r.clientName || detail?.request.attribution?.clientId || r.clientId
      ? [clientName, clientVersion].filter(Boolean).join(" ")
      : "";
  const headers = [
    { k: "client", v: clientMeta },
    { k: "route", v: route },
    { k: "plan", v: trace?.chosenPlan ?? r.gatewayPlan ?? "" },
    { k: "model", v: trace?.chosenModel ?? r.gatewayModel ?? "" },
  ].filter(h => h.v);
  const client = clientName;
  const offloadSummary = (r.offloadAttempts ?? [])
    .map(a => [a.ruleId, a.outcome].filter(Boolean).join(" · "))
    .filter(Boolean)
    .join(", ");

  return {
    id: r.id,
    time: Number.isFinite(timestamp) ? new Date(timestamp).toLocaleTimeString("en-GB") : "—",
    timestamp,
    client,
    method: r.method,
    path,
    icon: "list",
    source,
    proxy,
    gateway,
    offload,
    route,
    totalMs: r.durationMs,
    finalCode: r.status,
    verdict: failed ? "Failed" : recovered ? "Recovered" : r.status ? "Complete" : "Pending",
    tone: failed ? "error" : recovered ? "recovered" : "ok",
    heroNote: hops.length
      ? `${hops.length} ${hops.length === 1 ? "attempt" : "attempts"}${recovered ? " · failover" : ""}`
      : "Elapsed request time",
    hops,
    summary: r.status ? `HTTP ${r.status}` : "Awaiting response",
    error: detail?.request.failureStage ?? hops.find(h => !h.ok)?.detail ?? null,
    headers,
    focus: "Inspect the captured request and explain the recorded outcome. Exclude headers and bodies.",
    proxyDetail: client,
    offloadDetail: offloadSummary,
    gatewayDetail: route ? `Route ${route}${recovered ? " · failover" : ""}` : "",
    evidenceMeta: "",
    noErrorText: "No error reported",
  };
}

export const seconds = (ms: number) => `${(ms / 1000).toFixed(2)} s`;
export const duration = (ms?: number) => (ms === undefined ? "—" : ms < 1000 ? `${Math.round(ms)} ms` : seconds(ms));

function flowSentence(r: Traffic, route: string): string {
  if (r.offload) {
    return route
      ? `It traveled Proxy :23880 → Offload → Gateway :23881 on route ${route}.`
      : "It traveled Proxy :23880 → Offload → Gateway :23881.";
  }
  if (r.gateway) {
    return route
      ? `It entered Gateway :23881 directly on route ${route}, without using Proxy or Offload.`
      : "It entered Gateway :23881 directly, without using Proxy or Offload.";
  }
  if (r.proxy) {
    return route
      ? `It entered Proxy :23880 only and was handled by route ${route}; no Offload or Gateway hop was involved.`
      : "It entered Proxy :23880 only; no Offload or Gateway hop was involved.";
  }
  return "Entry path was not recorded.";
}

function hopsSentence(hops: Hop[]): string {
  if (!hops.length) return "";
  const parts = hops.map((hop, index) => {
    const name = sanitizeDraftToken(hop.name);
    const code = hop.code ?? "unknown status";
    const dur = duration(hop.ms);
    if (hops.length === 1 || index === 0) {
      return `${name} returned ${code} in ${dur}`;
    }
    if (hop.ok) {
      return `failover reached ${name} with ${code} in ${dur}`;
    }
    return `failover to ${name} returned ${code} in ${dur}`;
  });
  return `Upstream hops: ${parts.join("; then ")}. `;
}

export function buildInvestigationDraft(r: Traffic): string {
  const id = sanitizeDraftToken(r.id);
  const method = sanitizeDraftToken(r.method);
  const path = sanitizeDraftToken(r.path, true);
  const client = sanitizeDraftToken(r.client);
  const time = sanitizeDraftToken(r.time);
  const route = sanitizeDraftToken(r.route);
  const focus = sanitizeDraftToken(r.focus);
  const statusText = r.finalCode ? `${r.verdict} (${r.finalCode})` : r.verdict;
  const first =
    `Using the Crabbro CLI in read-only mode, investigate request ${id} ` +
    `(${method} ${path} from ${client} at ${time}). ` +
    `${flowSentence(r, route)} ${hopsSentence(r.hops)}` +
    `Total latency was ${seconds(r.totalMs)} and the final status was ${statusText}.`;
  const second = `${focus} Do not replay the request or modify routing, credentials, or configuration.`;
  return `${first}\n\n${second}`;
}
