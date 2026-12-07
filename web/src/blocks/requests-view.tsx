import { mapSignal } from "meowjsx/signal";
import { Button, Card, CardContent, CardHeader, CardTitle, SearchInput } from "meowtail";
import { filteredRequests, searchQuery, selectedRequestId, snapshot } from "../data";
import { getRequest, replayRequest } from "../bridge";
import { signal } from "meowjsx/signal";
import type { GatewayTraceView } from "../gateway-contract";
const detail = signal<unknown>(null);
const tab = signal("Overview");
const gatewayTrace = signal<GatewayTraceView | undefined>(undefined);
let selection = 0;

async function selectRequest(id: string, record: unknown, connected: boolean) {
  const revision = ++selection;
  selectedRequestId.value = id;
  detail.value = record;
  gatewayTrace.value = undefined;
  if (!connected) return;
  try {
    const response = await getRequest(id);
    if (revision === selection) {
      detail.value = response;
      gatewayTrace.value = response.request.gateway;
    }
  } catch (error) {
    if (revision === selection) detail.value = String(error);
  }
}

function Trace({ trace }: { trace?: GatewayTraceView }) {
  if (!trace) return <p>No gateway trace for the selected exchange.</p>;
  return <div>
    {trace.routeId && <p>Route {trace.routeId}</p>}
    {trace.chosenPlan && <p>Selected {trace.chosenPlan}/{trace.chosenModel}</p>}
    {trace.attempts?.length ? <>
      <h3>Attempts</h3>
      <ol>{trace.attempts.map(attempt => <li>{attempt.plan}/{attempt.model} · {attempt.errorKind ?? attempt.status ?? "Unknown outcome"}</li>)}</ol>
    </> : null}
    {trace.routeDecision?.candidates?.length ? <>
      <h3>Evaluated candidates</h3>
      <ul>{trace.routeDecision.candidates.map(candidate => <li>
        {candidate.plan}/{candidate.model} · {candidate.protocol} · {candidate.eligible ? "Eligible" : "Skipped"}
      </li>)}</ul>
    </> : null}
  </div>;
}
export function RequestsView() { return <div class="inspector"><div><SearchInput aria-label="Search requests" placeholder="Search requests" value={searchQuery} onValueChange={v => searchQuery.value=v}/>{mapSignal(snapshot, s => mapSignal(searchQuery, q => <div class="list">{filteredRequests(s.requests,q).map(r => <button class="request" onClick={() => { void selectRequest(r.id, r, s.connected); }}><b>{r.method}</b><span>{r.url}</span><small>{r.status} · {r.durationMs} ms</small></button>)}</div>))}</div><Card><CardHeader><CardTitle>Request detail</CardTitle></CardHeader><CardContent><div class="tabs">{["Overview","Headers","Body","Gateway trace"].map(t => <button onClick={() => tab.value=t}>{t}</button>)}</div>{mapSignal(tab,t => <p class="muted">{t}</p>)}{mapSignal(tab,t => t === "Gateway trace" ? mapSignal(gatewayTrace,trace => <Trace trace={trace}/>) : <pre>{mapSignal(detail,d => { if (d === null) return "Select a request to inspect it."; if (typeof d !== "object") return String(d); const value=d as Record<string,unknown>; return JSON.stringify(t === "Headers" ? (value.headers ?? "No headers available") : t === "Body" ? (value.body ?? "No body available") : (value.request ?? value),null,2); })}</pre>)}<Button onClick={() => { if (snapshot.value.connected) void replayRequest(selectedRequestId.value).then(x => detail.value=x).catch(e => detail.value=String(e)); else detail.value="Replay is unavailable in demo mode."; }}>Replay</Button></CardContent></Card></div>; }
