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
  request: {
    gateway?: GatewayTraceView;
    attribution?: { app?: string; clientId?: string; clientName?: string; clientVersion?: string };
    failureStage?: string;
    requestHeaders?: object;
    responseHeaders?: object;
  };
  headers?: object;
  body?: string;
  responseBody?: string;
}

export interface SecretGatewayPlan {
  id: string;
  provider?: string;
  role: "apiKey" | "quotaApiKey" | "session" | "hostId";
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

export interface NativePluginMatch {
  hosts?: readonly string[];
  methods?: readonly string[];
  pathPrefix?: string;
}

export interface NativePlugin {
  id: string;
  name: string;
  version: string;
  path: string;
  entry: string;
  api: string;
  enabled: boolean;
  priority: number;
  failureMode: string;
  isolation: string;
  permissions?: readonly string[] | null;
  activation?: readonly string[] | null;
  digest: string;
  match?: NativePluginMatch;
}

export interface OpenCodeAuthMethod {
  index: number;
  type: string;
  label: string;
}

export interface OpenCodeModelSummary {
  id: string;
  name: string;
  contextWindow: number;
  maxOutputTokens: number;
  reasoning: boolean;
  toolCall: boolean;
}

export interface OpenCodeProvider {
  id: string;
  packageName: string;
  version: string;
  source: string;
  trusted: boolean;
  enabled: boolean;
  providerId: string;
  displayName: string;
  baseUrl: string;
  models: readonly OpenCodeModelSummary[];
  authMethods: readonly OpenCodeAuthMethod[];
  hasUsage: boolean;
  hasModelFilter: boolean;
  installedAt: string;
  trustedAt: string;
}

export interface OpenCodeAccountStatus {
  planId: string;
  providerId: string;
  credentialRef: string;
  signedIn: boolean;
  accountId?: string;
  expiresAt?: string;
  expired: boolean;
  eligibleModels: readonly string[];
}

export interface OpenCodeInstallRequest {
  source: string;
  trust: boolean;
  enable?: boolean;
  options?: Record<string, unknown>;
}

export interface OpenCodeAuthStartRequest {
  planId?: string;
  methodIndex: number;
}

export interface OpenCodeAuthStartResponse {
  sessionId: string;
  providerId: string;
  planId?: string;
  url: string;
  instructions?: string;
  method: string;
}

export interface OpenCodeAuthCompleteRequest {
  sessionId: string;
  planId?: string;
  input?: string;
}

export interface OpenCodeAuthCompleteResponse {
  providerId: string;
  planId?: string;
  credentialRef: string;
  accountId?: string;
  expiresAt?: string;
  eligibleModels: readonly string[];
  planProvisioned: boolean;
}

export interface OpenCodeModelsResponse {
  providerId: string;
  planId?: string;
  models: readonly string[];
}

export type OpenCodeAvailabilityStatus = "available" | "unavailable" | "error";

export type PluginInterfaceKind = "native" | "opencode";

export interface UnifiedPluginSource {
  kind: string;
  label: string;
  raw: string;
}

export interface UnifiedPluginTrust {
  status: string;
  label: string;
  detail: string;
  explicitTrustRequired: boolean;
  trusted: boolean;
  trustedAt?: string;
}

export interface UnifiedPluginAccess {
  summary: string;
  permissions: readonly string[];
  accountAccess: string;
  requestContentAccess: string;
  networkAccess: string;
}

export interface UnifiedPluginRecord {
  key: string;
  id: string;
  name: string;
  subtitle: string;
  version: string;
  enabled: boolean;
  interface: PluginInterfaceKind;
  interfaceLabel: string;
  source: UnifiedPluginSource;
  trust: UnifiedPluginTrust;
  access: UnifiedPluginAccess;
  native?: NativePlugin;
  openCode?: OpenCodeProvider;
}

export interface PluginsSnapshot {
  nativeAvailable: boolean;
  nativeError?: string;
  nativePlugins: readonly NativePlugin[] | null;
  unifiedItems?: readonly UnifiedPluginRecord[] | null;
  openCodeAvailable: boolean;
  openCodeStatus: OpenCodeAvailabilityStatus;
  openCodeError?: string;
  openCodeProviders: readonly OpenCodeProvider[] | null;
  accountsAvailable: boolean;
  accountsError?: string;
  openCodeAccounts: readonly OpenCodeAccountStatus[] | null;
}

export const listPluginsSnapshot = () =>
  withBridge(p => p.listPluginsSnapshot(), () => call<PluginsSnapshot>("ListPluginsSnapshot"));
export const getOpenCodeProvider = (id: string) =>
  withBridge(p => p.getOpenCodeProvider(id), () => call<OpenCodeProvider>("GetOpenCodeProvider", id));
export const installOpenCodeProvider = (req: OpenCodeInstallRequest) =>
  withBridge(p => p.installOpenCodeProvider(req), () => call<OpenCodeProvider>("InstallOpenCodeProvider", req));
export const setOpenCodeProviderEnabled = (id: string, enabled: boolean) =>
  withBridge(p => p.setOpenCodeProviderEnabled(id, enabled), () => call<void>("SetOpenCodeProviderEnabled", id, enabled));
export const uninstallOpenCodeProvider = (id: string) =>
  withBridge(p => p.uninstallOpenCodeProvider(id), () => call<void>("UninstallOpenCodeProvider", id));
export const startOpenCodeAuth = (id: string, req: OpenCodeAuthStartRequest) =>
  withBridge(p => p.startOpenCodeAuth(id, req), () => call<OpenCodeAuthStartResponse>("StartOpenCodeAuth", id, req));
export const completeOpenCodeAuth = (id: string, req: OpenCodeAuthCompleteRequest) =>
  withBridge(p => p.completeOpenCodeAuth(id, req), () => call<OpenCodeAuthCompleteResponse>("CompleteOpenCodeAuth", id, req));
export const cancelOpenCodeAuth = (id: string, sessionId: string) =>
  withBridge(p => p.cancelOpenCodeAuth(id, sessionId), () => call<void>("CancelOpenCodeAuth", id, sessionId));
export const logoutOpenCodeAuth = (id: string, planId: string) =>
  withBridge(p => p.logoutOpenCodeAuth(id, planId), () => call<void>("LogoutOpenCodeAuth", id, planId));
export const getOpenCodeModels = (id: string, planId: string, refresh: boolean) =>
  withBridge(p => p.getOpenCodeModels(id, planId, refresh), () => call<OpenCodeModelsResponse>("GetOpenCodeModels", id, planId, refresh));
export const listOpenCodeAccounts = () =>
  withBridge(p => p.listOpenCodeAccounts(), () => call<OpenCodeAccountStatus[] | null>("ListOpenCodeAccounts"));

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
