import type { Request } from "./data";
import type { RequestDetail } from "./bridge";

export interface Hop { name: string; detail: string; code?: number; ms?: number; ok: boolean }
export interface Traffic {
  id: string; time: string; client: string; method: string; path: string; icon: string;
  source: string; proxy: boolean; gateway: boolean; offload: boolean;
  route: string; totalMs: number; finalCode: number; verdict: string; tone: string;
  heroNote: string; hops: Hop[]; summary: string; error: string | null;
  headers: {k:string; v:string}[]; focus: string; timestamp?: number;
}

export function trafficFromRequest(r: Request, detail?: RequestDetail): Traffic {
  const trace = detail?.request.gateway;
  const offload = Boolean(r.offloadAttempts?.length);
  const proxy = r.kind === "proxy";
  const gateway = r.kind === "gateway" || offload;
  const source = offload ? "offload" : gateway ? "gateway" : proxy ? "proxy" : "unknown";
  let path = r.url.split("?")[0];
  let host = "";
  try { const url = new URL(r.url); path = url.pathname; host = url.hostname; } catch {}
  const hops = (trace?.attempts ?? []).map(a => ({
    name: a.plan, detail: [a.model, a.errorKind].filter(Boolean).join(" · "),
    code: a.status, ms: a.latencyMs, ok: Boolean(a.status && a.status < 400 && !a.errorKind),
  }));
  const failed = r.status >= 400;
  const route = trace?.routeId ?? r.gatewayRoute ?? "";
  const headers = [{k:"route",v:route},{k:"plan",v:trace?.chosenPlan ?? r.gatewayPlan ?? ""},
    {k:"model",v:trace?.chosenModel ?? r.gatewayModel ?? ""}].filter(h => h.v);
  const timestamp = Date.parse(r.startedAt);
  return {
    id:r.id, time:Number.isFinite(timestamp) ? new Date(timestamp).toLocaleTimeString("en-GB") : "—",
    timestamp, client:detail?.request.attribution?.app || r.sourceId || host || "Unknown source",
    method:r.method,path,icon:gateway?"chat":"layers",source,proxy,gateway,offload,route,
    totalMs:r.durationMs,finalCode:r.status,verdict:failed?"Failed":r.status? "Complete":"Pending",tone:failed?"error":"ok",
    heroNote:hops.length ? hops.length+" attempts" : "Elapsed request time",
    hops,summary:r.status ? "HTTP "+r.status : "Awaiting response",
    error:detail?.request.failureStage ?? hops.find(h=>!h.ok)?.detail ?? null,headers,
    focus:"Inspect the captured request and explain the recorded outcome. Exclude headers and bodies."
  };
}
export const seconds = (ms:number) => (ms/1000).toFixed(2)+" s";
export const duration = (ms?:number) => ms === undefined ? "—" : ms<1000 ? ms+" ms" : seconds(ms);
