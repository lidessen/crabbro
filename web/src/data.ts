import { signal } from "meowjsx/signal";
import type { ExchangeView } from "./gateway-contract";
export { activeView, type View } from "./navigation";
export type Request = ExchangeView;
export interface OffloadRule { id: string; name: string; match: string; targets: string[]; source?: string; enabled: boolean }
export interface Rule { id:string; name?:string; enabled:boolean; priority:number }
export interface Snapshot { connected:boolean; error?:string; udsPath?:string; status:Record<string, unknown>; rulesAvailable?:boolean; offloads:OffloadRule[]; requests:Request[]; rules:Rule[] }
export const emptySnapshot: Snapshot = { connected:false, status:{}, offloads:[], requests:[], rules:[] };
export const theme = signal<"light"|"dark">("light");
export const selectedRequestId = signal("");
export const searchQuery = signal("");
export const snapshot = signal<Snapshot>(emptySnapshot);
export const requests = () => snapshot.value.requests;
export const rules = () => snapshot.value.rules;
export const connected = () => snapshot.value.connected;
export function filteredRequests(items:Request[], query:string):Request[] { const q=query.toLowerCase(); return items.filter(r => `${r.method} ${r.url} ${r.status}`.toLowerCase().includes(q)); }
export function toggleRule(items:Rule[], id:string):Rule[] { return items.map(r => r.id === id ? {...r,enabled:!r.enabled} : r); }
