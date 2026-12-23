import { mapSignal, signal, derived } from "meowjsx/signal";
import { snapshot, theme, searchQuery, selectedRequestId } from "../data";
import { getRequest, replayRequest, recordingState, startRecording, stopRecording, type RecordingState, type RequestDetail } from "../bridge";
import { trafficFromRequest, seconds, duration, type Traffic } from "../traffic";
import { Crab, Icon, Sprite } from "./workbench-icons";
import "../workbench.css";

const filter = signal("all");
const face = signal("System");
const fonts = signal<string[]>([]);
const recording = signal<RecordingState | undefined>(undefined);
const busy = signal(false);
const recordingError = signal("");
const detail = signal<{id:string; value?:RequestDetail; error?:string}>({id:""});
const ask = signal(false);
const copy = signal("");
const reference = import.meta.env.DEV ? signal<Traffic[] | undefined>(undefined) : undefined;
const rows = derived(() => (import.meta.env.DEV ? reference?.value : undefined) ?? snapshot.value.requests.map(r=>trafficFromRequest(r)));
const visible = derived(() => rows.value.filter(r => {
  const f=filter.value, q=searchQuery.value.toLowerCase();
  return (f==="all" || (f==="proxy"?r.proxy:f==="gateway"?r.gateway:r.offload)) &&
    [r.method,r.path,r.client,r.finalCode,r.id].join(" ").toLowerCase().includes(q);
}));
const selected = derived(() => visible.value.find(r=>r.id===selectedRequestId.value) ?? visible.value[0]);
const selectedId = derived(() => selected.value?.id ?? "");
selectedId.subscribe(id => { if (id && detail.value.id!==id) void select(id); });
const inspectionTab = signal("Overview");
const searchOpen = signal(false);
const replayResult = signal("");
if (import.meta.env.DEV && new URLSearchParams(location.search).has("reference")) {
  void import("../reference-data").then(m => { if (reference) reference.value = m.default; });
}
let revision = 0;
async function select(id:string) {
  detail.value = {id};
  selectedRequestId.value = id;
  ask.value = false;
  copy.value = "";
  replayResult.value = "";
  const current = ++revision;
  if (!snapshot.value.connected || (import.meta.env.DEV && reference?.value)) return;
  try {
    const value = await getRequest(id);
    if (current === revision) detail.value = {id,value};
  } catch {
    if (current === revision) detail.value = {id,error:"Request detail unavailable."};
  }
}
export async function refreshRecording(toggle = false) {
  if (busy.value) return;
  busy.value = true;
  recordingError.value = "";
  try {
    const current = await recordingState();
    recording.value = toggle ? await (current.recording ? stopRecording(current.id) : startRecording()) : current;
  } catch {
    recording.value = undefined;
    recordingError.value = "Recording state unavailable";
  } finally { busy.value = false; }
}
if (typeof document !== "undefined") {
  if (matchMedia("(prefers-color-scheme: dark)").matches) setTheme("dark");
  for (const name of ["Inter","Geist"]) {
    void document.fonts.load("500 13px "+name,"Gateway").then(result => {
      if (result.length) fonts.value = [...fonts.value,name];
    }).catch(()=>{});
  }
}
function sourceLabel(r:Traffic) { return r.source[0].toUpperCase()+r.source.slice(1); }
function draft(r:Traffic) {
  const path = r.offload ? "Proxy :23880 → Offload → Gateway :23881" :
    r.gateway ? "Gateway :23881" : r.proxy ? "Proxy :23880" : "Unknown entry";
  const hops = r.hops.map(h=>h.name+" returned "+(h.code??"unknown status")+" in "+duration(h.ms)).join("; then ");
  return "Using the Crabbro CLI in read-only mode, investigate request "+r.id+
    " ("+r.method+" "+r.path+" from "+r.client+" at "+r.time+"). Entry path: "+path+
    (r.route?" · route "+r.route:"")+". "+(hops?"Upstream hops: "+hops+". ":"")+
    "Total latency was "+seconds(r.totalMs)+" and final status was "+r.verdict+" ("+r.finalCode+").\n\n"+r.focus+
    " Do not replay the request or modify routing, credentials, or configuration.";
}
function Header() {
  return <header class="bar">
    <div class="brand"><Crab/><div class="brand-name">Crabbro</div></div>
    <div class="capture">{mapSignal(recording,r => <span class="capture-label">{r ? r.recording?"Recording":"Paused":"Recording unknown"}</span>)}
      {mapSignal(busy,b => mapSignal(recording,r => <button class="record-control" role="switch" aria-label="Recording" aria-checked={r?.recording} disabled={b||!r} onClick={()=>void refreshRecording(true)}><span class="switch-track"><span class="switch-thumb"/></span></button>))}
      {mapSignal(recordingError,e => <span role="status" title={e} aria-label={e}>{e?"⚠":""}</span>)}
    </div>
    <select class="workbench-menu" aria-label="Workbench view" onChange={(e:Event)=>location.hash=(e.target as HTMLSelectElement).value}>
      {["Requests","Gateway","Offload","Rules","Daemon","Settings"].map(v=><option value={v.toLowerCase()}>{v}</option>)}
    </select>
    <div class="test-type"><div class="typebox">{mapSignal(fonts,available=><select aria-label="Interface font" onChange={(e:Event)=>face.value=(e.target as HTMLSelectElement).value}>
      {["System","Inter","Geist"].map(f=><option value={f} disabled={f!=="System"&&!available.includes(f)} selected={face.value===f}>{f}</option>)}
    </select>)}<Icon name="chevron"/></div>
    <div class="modes">{mapSignal(theme,t => <>
      <button aria-label="Light" aria-pressed={t==="light"} onClick={()=>setTheme("light")}><svg class="ico" viewBox="0 0 24 24"><circle cx="12" cy="12" r="4"/><path d="M12 2v2m0 16v2M2 12h2m16 0h2M5 5l1.5 1.5M17.5 17.5 19 19M5 19l1.5-1.5m11-11L19 5"/></svg></button>
      <button aria-label="Dark" aria-pressed={t==="dark"} onClick={()=>setTheme("dark")}><svg class="ico" viewBox="0 0 24 24"><path d="M20.8 14A9 9 0 0 1 10 3.2a9 9 0 1 0 10.8 10.8Z"/></svg></button>
    </>)}</div></div>
  </header>;
}
function setTheme(value:"light"|"dark") { theme.value=value; document.documentElement.style.colorScheme=value; }
function Rail({rows,selected}:{rows:Traffic[];selected?:Traffic}) {
  const time = (r:Traffic) => r.timestamp ?? r.time.split(":").reduce((n,s)=>n*60+Number(s),0)*1000;
  const times = rows.map(time).filter(Number.isFinite);
  const end = times.length ? Math.ceil(Math.max(...times)/30000)*30000 : 0;
  const start = Math.min(end-240000,...times);
  const label = (t:number) => new Date(t).toLocaleTimeString("en-GB",{hour:"2-digit",minute:"2-digit",...(end<86400000?{timeZone:"UTC"}:{})});
  return <div class="ruler" aria-label="Request timeline"><div class="lane-names"><span>Selected</span><span class="mono">{selected?.time??"—"}</span><span>Proxy</span><small>:23880</small><span>Gateway</span><small>:23881</small></div>
    <div class="scale"><div class="ticks">{[.125,.375,.625,.875].map(x=><span>{times.length?label(start+(end-start)*x):"—"}</span>)}</div>
      {rows.filter(r=>Number.isFinite(time(r))).map(r=><button class={"impulse "+(r.tone==="error"?"error":"")} style={{left:((time(r)-start)/(end-start)*100)+"%"}} title={r.time+" · "+r.client+" · "+r.finalCode} aria-label={r.time+" "+r.method+" "+r.path} aria-pressed={r.id===selected?.id} onClick={()=>{void select(r.id);requestAnimationFrame(()=>document.querySelector<HTMLElement>(".traffic-row.is-selected")?.scrollIntoView({block:"nearest"}));}}>{r.proxy&&<i/>}{r.gateway&&<i class="g"/>}</button>)}
    </div></div>;
}
function Inspector({r}:{r:Traffic}) {
  const nodes = [
    ...(r.proxy?[{name:"Proxy :23880",detail:r.client+(r.offload?" · offload attempted":""),kind:"infra",meta:""}]:[]),
    ...(r.offload?[{name:"Offload",detail:"Secrets redacted",kind:"infra",meta:""}]:[]),
    ...(r.gateway?[{name:"Gateway :23881",detail:r.route? "Route "+r.route+(r.hops.length>1?" · failover":""):"",kind:"infra",meta:""}]:[]),
    ...r.hops.map(h=>({name:h.name,detail:h.detail,kind:h.ok?"ok":"fail",meta:[h.code,duration(h.ms)].filter(Boolean).join(" · ")}))
  ];
  return <main class="detail-pane"><div class="detail-head"><div class="detail-heading"><h2 class="detail-title">{r.method} {r.path}</h2><div class="detail-meta"><code id="pearl-detail-id">{r.id}</code><span>·</span><span>{r.client}</span><span>·</span><span class="mono">{r.time}</span></div></div>
    <div class={"detail-verdict "+(r.tone==="error"?"is-error":"is-good")}><span class="verdict-dot"/>{r.verdict}<span class="verdict-code">{r.finalCode||"—"}</span></div></div>
    <div class="detail-body"><section class="hero"><div class="hero-total"><div class="section-label">Total latency</div><div class="hero-readout"><span class="hero-value">{(r.totalMs/1000).toFixed(2)}</span><span class="hero-unit">s</span></div><div class="hero-note">{r.heroNote}</div></div>
    <figure class="waterfall"><figcaption class="wf-head"><span class="section-label">Timing waterfall</span><span class="wf-total">0 → {seconds(r.totalMs)}</span></figcaption><div class="wf-track">{r.hops.filter(h=>h.ms!==undefined).map(h=><span class={"wf-seg "+(h.ok?"is-ok":"is-fail")} style={{flex:h.ms+" 1 0"}}/>)}</div><div class="wf-axis"><span>0 ms</span><span>{seconds(r.totalMs)}</span></div><div class="wf-legend">{r.hops.length?r.hops.map(h=><span class="wf-key"><span class={"wf-swatch "+(h.ok?"is-ok":"is-fail")}/><span class="wf-key-name">{h.name} {h.code}</span><span class="wf-key-ms">{duration(h.ms)}</span></span>):<span class="section-meta">No attempt timing reported</span>}</div></figure></section>
    <section class="timeline-section"><div class="section-head"><h3 class="section-label">Execution timeline</h3><span class="section-meta">{nodes.length} nodes · {r.hops.length} attempts</span></div><ol class="timeline">{nodes.map(n=><li class={"tl-node is-"+n.kind}><span class="tl-mark"/><span class="tl-name">{n.name}</span><span class="tl-detail" title={n.detail}>{n.detail}</span><span class="tl-meta">{n.meta}</span></li>)}</ol></section>
    <section class="evidence-section"><div class="section-head"><h3 class="section-label">Evidence</h3><span class="section-meta">Sanitized · secrets redacted</span></div><dl class="evidence"><div class="ev-row"><dt>Summary</dt><dd>{r.summary}</dd></div><div class="ev-row"><dt>Error</dt><dd>{r.error??"No error reported"}</dd></div><div class="ev-row"><dt>Metadata</dt><dd class="ev-headers">{r.headers.map(h=><span class="ev-pair"><span class="ev-key">{h.k}: </span><span class="ev-val">{h.v}</span></span>)}</dd></div></dl></section>
    {mapSignal(ask,open=><section class={"ask "+(open?"is-open":"")}><button class="ask-toggle" aria-expanded={open} onClick={()=>ask.value=!open}><Icon name="terminal"/><span class="ask-title">Ask agent</span><span class="ask-hint">Draft a read-only investigation</span><span class="ask-chev"><Icon name="chevron"/></span></button>{open&&<div class="ask-panel"><div class="ask-panel-head"><span class="ask-panel-label">Investigation draft</span><button class="copy-btn" onClick={async()=>{try{await navigator.clipboard.writeText(draft(r));copy.value="Copied";}catch{copy.value="Clipboard unavailable. Select the draft to copy.";}}}><Icon name="copy"/>Copy</button></div><p class="ask-draft">{draft(r)}</p><p role="status">{copy}</p></div>}</section>)}
    {mapSignal(detail,d=>d.id===r.id&&<details class="inspection"><summary>Captured request detail</summary>
      <div class="tabs">{["Overview","Headers","Body","Gateway trace"].map(t=><button onClick={()=>inspectionTab.value=t}>{t}</button>)}</div>
      {d.error?<p>{d.error}</p>:d.value?mapSignal(inspectionTab,t=><pre>{JSON.stringify(t==="Headers"?{request:d.value?.request.requestHeaders,response:d.value?.request.responseHeaders,headers:d.value?.headers}:t==="Body"?{request:d.value?.body,response:d.value?.responseBody}:t==="Gateway trace"?d.value?.request.gateway:d.value?.request,null,2)??"Unavailable"}</pre>):<p>Details unavailable</p>}
      {mapSignal(snapshot,s=><button disabled={!s.connected} onClick={async()=>{try{replayResult.value=JSON.stringify(await replayRequest(r.id),null,2);}catch{replayResult.value="Replay failed.";}}}>Replay</button>)}
      <p role="status">{replayResult}</p>
    </details>)}
    </div></main>;
}
function Workbench() {
  return <>{mapSignal(visible,shown=>mapSignal(selected,r=><Rail rows={shown} selected={r}/>))}
    <div class="app"><section class="traffic-pane"><nav class="source-nav" aria-label="Traffic source">
      {["all","proxy","gateway","offload"].map(k=>mapSignal(filter,f=><button data-filter={k} class={(k==="offload"?"offload-btn ":"")+(k===f?"is-active":"")} aria-pressed={k===f} onClick={()=>filter.value=k}>{k==="all"?"All traffic":k[0].toUpperCase()+k.slice(1)}{k==="all"&&<span class="nav-count">{mapSignal(rows,items=>items.length)}</span>}</button>))}
    </nav>
    {mapSignal(searchOpen,open=>open&&<input class="search" aria-label="Search requests" placeholder="Search requests" value={searchQuery} onInput={(e:Event)=>searchQuery.value=(e.target as HTMLInputElement).value}/>)}
    <div class="traffic-list" role="listbox" aria-label="Traffic requests" onKeyDown={(e:KeyboardEvent)=>{
      const shown=visible.value, i=shown.findIndex(r=>r.id===selectedId.value);
      const next=e.key==="ArrowDown"?i+1:e.key==="ArrowUp"?i-1:e.key==="Home"?0:e.key==="End"?shown.length-1:-1;
      if(next>=0&&next<shown.length){e.preventDefault();void select(shown[next].id); requestAnimationFrame(()=>document.querySelector<HTMLElement>(".traffic-row.is-selected")?.focus());}
    }}>{mapSignal(visible,shown=>shown.length?shown.map(r=><button class={mapSignal(selectedId,id=>"traffic-row "+(r.id===id?"is-selected":""))} role="option" aria-selected={mapSignal(selectedId,id=>r.id===id)} onClick={()=>void select(r.id)}><span class="row-icon"><Icon name={r.icon}/></span><span class="row-copy"><span class="row-title"><span class="row-method">{r.method}</span>{r.path}</span><span class="row-sub">{r.client}<span class="row-sep">·</span>{sourceLabel(r)}</span></span><span class="row-result"><span class="row-latency">{seconds(r.totalMs)}</span><span class={"row-state "+(r.tone==="error"?"is-error":"is-ok")}><span class="state-dot"/>{r.verdict}<span class="state-code">{r.finalCode||"—"}</span></span></span></button>):<p class="empty">{mapSignal(snapshot,s=>s.connected?"No matching requests":"Offline · no captured requests")}</p>)}</div>
    <div class="list-foot"><button class="foot-hint search-toggle" aria-expanded={searchOpen} onClick={()=>{searchOpen.value=!searchOpen.value;if(!searchOpen.value)searchQuery.value="";}}>Search</button><span class="foot-hint">↑ ↓ select</span><span class="foot-origin">Proxy :23880 · Gateway :23881</span></div></section>
    {mapSignal(selected,r=>r?mapSignal(detail,d=>{
      const original=import.meta.env.DEV && reference?.value ? undefined : snapshot.value.requests.find(item=>item.id===r.id);
      return <Inspector r={original&&d.id===r.id&&d.value?trafficFromRequest(original,d.value):r}/>;
    }):<main class="detail-pane"><p class="empty">Select a request to inspect it.</p></main>)}</div></>;
}
export function RequestsView() {
  return <div id="cb-pearl" data-appearance={mapSignal(theme,t=>t==="dark"?"night":"day")} data-face={face}><Sprite/><Header/><Workbench/></div>;
}
