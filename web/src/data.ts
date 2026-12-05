import { signal } from "meowjsx/signal";
export type View = "requests" | "gateway" | "rules" | "daemon";
export interface Request { id:string; method:string; url:string; status:number; durationMs:number }
export interface Rule { id:string; name?:string; enabled:boolean; priority:number }
export interface Snapshot { connected:boolean; error?:string; udsPath?:string; status:Record<string, unknown>; gateway:Record<string, unknown>; plans:Record<string, unknown>[]; routes:Record<string, unknown>[]; requests:Request[]; rules:Rule[] }
export const demo: Snapshot = { connected:false, status:{version:"Demo",proxyAddr:"127.0.0.1:23880",gatewayAddr:"127.0.0.1:23881",mitmCertInstalled:false},gateway:{healthyPlans:2}, plans:[{id:"primary",healthy:true},{id:"fallback",healthy:true}], routes:[{id:"default",family:"openai",enabled:true,priority:10}], requests:[{id:"demo-1",method:"POST",url:"https://api.example.com/v1/chat/completions",status:200,durationMs:284},{id:"demo-2",method:"GET",url:"https://api.example.com/v1/models",status:200,durationMs:42}],rules:[{id:"demo-rule",name:"Inspect API traffic",enabled:true,priority:10}] };
export const activeView = signal<View>("requests");
export const theme = signal<"light"|"dark">("light");
export const selectedRequestId = signal("demo-1");
export const searchQuery = signal("");
export const snapshot = signal<Snapshot>(demo);
export const requests = () => snapshot.value.requests;
export const gateway = () => snapshot.value.gateway;
export const rules = () => snapshot.value.rules;
export const connected = () => snapshot.value.connected;
export function filteredRequests(items:Request[], query:string):Request[] { const q=query.toLowerCase(); return items.filter(r => `${r.method} ${r.url} ${r.status}`.toLowerCase().includes(q)); }
export function toggleRule(items:Rule[], id:string):Rule[] { return items.map(r => r.id === id ? {...r,enabled:!r.enabled} : r); }
