import { demo, type Snapshot, type Rule } from "./data";
import type { GatewayActions, GatewaySnapshot, GatewayTraceView, UsageWindow } from "./gateway-contract";

declare global { interface Window { mygo?: { call<T>(method:string,...args:unknown[]):Promise<T> } } }
function call<T>(method:string,...args:unknown[]):Promise<T> { if (!window.mygo) return Promise.reject(new Error("MyGo runtime unavailable")); return window.mygo.call<T>(`Bridge.${method}`,...args); }
export async function loadSnapshot():Promise<Snapshot> { try { const result = await call<Snapshot>("Snapshot"); if (!result.connected) return {...demo,error:result.error}; return {...result,requests:result.requests ?? [],rules:result.rules ?? [],offloads:result.offloads ?? []}; } catch (error) { return {...demo,error:String(error)}; } }
export const getRequest = (id:string) => call<RequestDetail>("GetRequest",id);
export const setRuleEnabled = (id:string, enabled:boolean) => call<Rule>("SetRuleEnabled",id,enabled);
export const replayRequest = (id:string) => call<unknown>("ReplayRequest",id);

interface RequestDetail {
  request: { gateway?: GatewayTraceView };
  headers?: object;
  body?: string;
  responseBody?: string;
}

export interface SecretSummary { name: string; updatedAt: string; sizeBytes: number }
export const getGateway = (window: UsageWindow) => call<GatewaySnapshot>("GatewaySnapshot", window);
export const gatewayAction = <K extends keyof GatewayActions>(kind: K, payload: GatewayActions[K]) =>
  call<void>("GatewayAction", kind, payload ?? {});
export const listSecrets = () => call<SecretSummary[] | null>("ListSecrets");
export const saveSecret = (name: string, value: string) => call<void>("SaveSecret", name, value);
export const deleteSecret = (name: string) => call<void>("DeleteSecret", name);
