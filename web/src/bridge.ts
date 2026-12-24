import { emptySnapshot, type Snapshot, type Rule } from "./data";
import type { GatewayActions, GatewaySnapshot, GatewayTraceView, ResetQuotaResult, UsageWindow } from "./gateway-contract";

declare global { interface Window { mygo?: { call<T>(method:string,...args:unknown[]):Promise<T> } } }

type PreviewBridgeModule = typeof import("./preview-bridge");

function isPreviewSearch(search = typeof location !== "undefined" ? location.search : ""): boolean {
  return new URLSearchParams(search).has("reference");
}

async function getPreviewBridge(): Promise<PreviewBridgeModule | undefined> {
  if (!import.meta.env.DEV) return undefined;
  if (!isPreviewSearch()) return undefined;
  return import("./preview-bridge");
}

async function withBridge<T>(
  previewCall: (preview: PreviewBridgeModule) => Promise<T>,
  liveCall: () => Promise<T>,
): Promise<T> {
  const preview = await getPreviewBridge();
  if (preview) return previewCall(preview);
  return liveCall();
}

function call<T>(method:string,...args:unknown[]):Promise<T> { if (!window.mygo) return Promise.reject(new Error("MyGo runtime unavailable")); return window.mygo.call<T>(`Bridge.${method}`,...args); }
export async function loadSnapshot():Promise<Snapshot> {
  const preview = await getPreviewBridge();
  if (preview) return preview.loadSnapshot();
  try { const result = await call<Snapshot>("Snapshot"); if (!result.connected) return {...emptySnapshot,error:result.error}; return {...result,requests:result.requests ?? [],rules:result.rules ?? [],offloads:result.offloads ?? []}; } catch (error) { return {...emptySnapshot,error:"Control connection unavailable"}; }
}
export const getRequest = (id:string) => withBridge(p => p.getRequest(id), () => call<RequestDetail>("GetRequest",id));
export const setRuleEnabled = (id:string, enabled:boolean) => withBridge(p => p.setRuleEnabled(id, enabled), () => call<Rule>("SetRuleEnabled",id,enabled));
export const replayRequest = (id:string) => withBridge(p => p.replayRequest(id), () => call<unknown>("ReplayRequest",id));

export interface RequestDetail {
  request: { gateway?: GatewayTraceView; attribution?: { app?: string }; failureStage?: string; requestHeaders?: object; responseHeaders?: object };
  headers?: object;
  body?: string;
  responseBody?: string;
}

export interface SecretGatewayPlan {
  id: string;
  provider?: string;
  role: "apiKey" | "session" | "hostId";
}

export interface SecretSummary {
  name: string;
  updatedAt: string;
  sizeBytes: number;
  gatewayPlans?: readonly SecretGatewayPlan[] | null;
}
export const getGateway = (window: UsageWindow) => withBridge(p => p.getGateway(window), () => call<GatewaySnapshot>("GatewaySnapshot", window));
export const gatewayAction = <K extends keyof GatewayActions>(kind: K, payload: GatewayActions[K]) =>
  withBridge(p => p.gatewayAction(kind, payload), () => call<void>("GatewayAction", kind, payload ?? {}));
export const resetQuota = (plan: string, scope: string, dryRun: boolean) =>
  withBridge(p => p.resetQuota(plan, scope, dryRun), () => call<ResetQuotaResult>("ResetQuota", plan, scope, dryRun));
export const listSecrets = () => withBridge(p => p.listSecrets(), () => call<SecretSummary[] | null>("ListSecrets"));
export const saveSecret = (name: string, value: string) => withBridge(p => p.saveSecret(name, value), () => call<void>("SaveSecret", name, value));
export const deleteSecret = (name: string) => withBridge(p => p.deleteSecret(name), () => call<void>("DeleteSecret", name));

export interface RecordingState { recording: boolean; id: string }
export function parseRecording(raw: string): RecordingState {
  const value = JSON.parse(raw);
  if (!value || typeof value.recording !== "boolean" || typeof value.id !== "string" ||
      (value.recording ? !value.id.trim() : value.id !== "")) throw new Error("Invalid recording response");
  return value;
}
export async function recordingState() { return withBridge(p => p.recordingState(), async () => parseRecording(await call<string>("RecordingState"))); }
export async function startRecording() { return withBridge(p => p.startRecording(), async () => parseRecording(await call<string>("StartRecording"))); }
export async function stopRecording(id: string) { return withBridge(p => p.stopRecording(id), async () => parseRecording(await call<string>("StopRecording", id))); }

export interface CaptureBrowserResult { url: string; proxyUrl: string }
export function isCaptureBrowserSupported(): boolean {
  return typeof window !== "undefined" && Boolean(window.mygo);
}
export async function openCaptureBrowser(url = ""): Promise<CaptureBrowserResult> {
  return withBridge(
    p => p.openCaptureBrowser(url),
    () => {
      if (!isCaptureBrowserSupported()) {
        return Promise.reject(new Error("Capture Browser requires the Crabbro desktop app"));
      }
      return call<CaptureBrowserResult>("OpenCaptureBrowser", url);
    },
  );
}
