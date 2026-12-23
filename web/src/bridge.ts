import { emptySnapshot, type Snapshot, type Rule } from "./data";
import type { GatewayActions, GatewaySnapshot, GatewayTraceView, UsageWindow } from "./gateway-contract";

declare global { interface Window { mygo?: { call<T>(method:string,...args:unknown[]):Promise<T> } } }
function call<T>(method:string,...args:unknown[]):Promise<T> { if (!window.mygo) return Promise.reject(new Error("MyGo runtime unavailable")); return window.mygo.call<T>(`Bridge.${method}`,...args); }
export async function loadSnapshot():Promise<Snapshot> { try { const result = await call<Snapshot>("Snapshot"); if (!result.connected) return {...emptySnapshot,error:result.error}; return {...result,requests:result.requests ?? [],rules:result.rules ?? [],offloads:result.offloads ?? []}; } catch (error) { return {...emptySnapshot,error:"Control connection unavailable"}; } }
export const getRequest = (id:string) => call<RequestDetail>("GetRequest",id);
export const setRuleEnabled = (id:string, enabled:boolean) => call<Rule>("SetRuleEnabled",id,enabled);
export const replayRequest = (id:string) => call<unknown>("ReplayRequest",id);

export interface RequestDetail {
  request: { gateway?: GatewayTraceView; attribution?: { app?: string }; failureStage?: string; requestHeaders?: object; responseHeaders?: object };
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

export interface RecordingState { recording: boolean; id: string }
export function parseRecording(raw: string): RecordingState {
  const value = JSON.parse(raw);
  if (!value || typeof value.recording !== "boolean" || typeof value.id !== "string" ||
      (value.recording ? !value.id.trim() : value.id !== "")) throw new Error("Invalid recording response");
  return value;
}
export async function recordingState() { return parseRecording(await call<string>("RecordingState")); }
export async function startRecording() { return parseRecording(await call<string>("StartRecording")); }
export async function stopRecording(id: string) { return parseRecording(await call<string>("StopRecording", id)); }
