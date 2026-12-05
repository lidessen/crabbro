import { demo, type Snapshot, type Rule } from "./data";
declare global { interface Window { mygo?: { call<T>(method:string,...args:unknown[]):Promise<T> } } }
function call<T>(method:string,...args:unknown[]):Promise<T> { if (!window.mygo) return Promise.reject(new Error("MyGo runtime unavailable")); return window.mygo.call<T>(`Bridge.${method}`,...args); }
export async function loadSnapshot():Promise<Snapshot> { try { const result = await call<Snapshot>("Snapshot"); if (!result.connected) return {...demo,error:result.error}; return {...result,requests:result.requests ?? [],rules:result.rules ?? [],plans:result.plans ?? [],routes:result.routes ?? []}; } catch (error) { return {...demo,error:String(error)}; } }
export const getRequest = (id:string) => call<unknown>("GetRequest",id);
export const setRuleEnabled = (id:string, enabled:boolean) => call<Rule>("SetRuleEnabled",id,enabled);
export const replayRequest = (id:string) => call<unknown>("ReplayRequest",id);
