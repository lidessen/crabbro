export interface PluginContext {
  config: Record<string, unknown>;
  secrets: Record<string, string>;
  request?: { method?: string; host?: string; path?: string; headers?: Record<string, string>; body?: string };
  response?: { status?: number; headers?: Record<string, string>; body?: string; bodyTruncated?: boolean };
  frame?: { direction?: string; opcode?: string; payload?: string; fin?: boolean };
  env?: Record<string, string | number | boolean>;
  decision: { ask(body: { type?: "noul" | "choice"; prompt?: string; options?: string[] }): Promise<Record<string, unknown>> };
  history: { list(query?: { limit?: number }): Promise<unknown>; get(id: string): Promise<unknown> };
  net: { fetch(url: string, opts?: { method?: string }): Promise<unknown> };
  fs: { read(path: string): Promise<{ data: string }>; write(path: string, data: string): Promise<unknown> };
}

export interface PluginResult {
  match?: boolean;
  outputs?: Record<string, unknown>;
  actions?: Array<{ type: string; params?: Record<string, unknown> }>;
}

export interface Capability {
  description?: string;
  effect?: "mutate" | "observe";
  inputSchema?: Record<string, unknown>;
  execute(ctx: PluginContext, params: Record<string, unknown>): Promise<PluginResult> | PluginResult;
}

export type GatewayProtocol =
  | "openai-chat"
  | "openai-responses"
  | "anthropic"
  | "gemini"
  | "typesafe-jev"
  | "openai-decisions"
  | "gemini-decisions";

export interface ProviderTargetContext {
  providerId: string;
  planId: string;
  credentialRef: string;
  protocol: string;
  baseUrl: string;
  endpoints?: Record<string, string>;
  model: string;
}

export interface AttemptAdaptContext {
  target: ProviderTargetContext;
  ingressProtocol: string;
  action: string;
  method: string;
  targetPath: string;
  sessionKey: string;
  ingressHeaders: Record<string, string>;
  headers: Record<string, string>;
  body: string;
  state: Record<string, unknown>;
}

export interface AttemptAdaptResult {
  setHeaders?: Record<string, string>;
  headers?: Record<string, string>;
  removeHeaders?: string[];
  body?: string;
  bodyJson?: unknown;
  state?: Record<string, unknown>;
}

export interface ProviderQuotaFetchResponse {
  status: number;
  body: string;
  data?: Record<string, unknown>;
}

export interface ProviderQuotaContext {
  target: ProviderTargetContext;
  fetch(
    url: string,
    opts?: { method?: "GET" | "POST"; headers?: Record<string, string>; body?: string }
  ): Promise<ProviderQuotaFetchResponse>;
}

export interface ProviderQuotaWindow {
  name: string;
  scope?: string;
  models?: string[];
  usagePct?: number;
  note?: string;
  resetAt?: string | number;
}

export interface ProviderResetCouponSummary {
  scope: string;
  expiresAt?: string | number;
}

export interface ProviderResetCoupon {
  scope: string;
  recordId: string | number;
  grantType?: string;
  expiresAt?: string | number;
}

export interface ProviderResetListContext {
  target: ProviderTargetContext;
  fetch(
    url: string,
    opts?: { method?: "GET" | "POST"; headers?: Record<string, string>; body?: string }
  ): Promise<ProviderQuotaFetchResponse>;
}

export interface ProviderResetRedeemContext {
  target: ProviderTargetContext;
  coupon: ProviderResetCoupon;
  requestId: string;
  fetch(
    url: string,
    opts?: { method?: "GET" | "POST"; headers?: Record<string, string>; body?: string }
  ): Promise<ProviderQuotaFetchResponse>;
}

export interface ProviderResetRedeemResult {
  redeemed: boolean;
}

export interface ProviderQuotaResult {
  planTier?: string;
  balance?: string;
  extraUsageEnabled?: boolean;
  usagePct?: number;
  resetAt?: string | number;
  expiresAt?: string | number;
  windows?: ProviderQuotaWindow[];
  resets?: ProviderResetCouponSummary[];
  resetListError?: string;
  resetsRemaining?: number;
  soonestResetExpiry?: string | number;
}

export interface ProviderAuthHandler {
  prepare?(ctx: { credentialRef: string; instance: string }): Promise<{ credentialRef: string }> | { credentialRef: string };
  refresh?(ctx: {
    credentialRef: string;
    instance: string;
  }): Promise<{ credentialRef: string; retry?: boolean }> | { credentialRef: string; retry?: boolean };
}

export interface PluginProvider {
  auth?: Record<string, ProviderAuthHandler>;
  adaptAttempt?(ctx: AttemptAdaptContext): Promise<AttemptAdaptResult | void> | AttemptAdaptResult | void;
  probeQuota?(ctx: ProviderQuotaContext): Promise<ProviderQuotaResult> | ProviderQuotaResult;
  listResetCoupons?(ctx: ProviderResetListContext): Promise<ProviderResetCoupon[]> | ProviderResetCoupon[];
  redeemResetCoupon?(ctx: ProviderResetRedeemContext): Promise<ProviderResetRedeemResult> | ProviderResetRedeemResult;
}

export interface ProviderEndpointManifest {
  baseUrl: string;
  authHeader?: string;
  authPrefix?: string;
  headers?: Record<string, string>;
  apiVersion?: string;
  requestTransform?: Record<string, unknown>;
  responseTransform?: Record<string, unknown>;
}

export interface ProviderModelManifest {
  endpoints?: GatewayProtocol[];
  tier?: "fast" | "strong" | "frontier";
  codingScore?: number;
  contextWindow?: number;
  maxOutputTokens?: number;
  cacheTtl?: string;
  capabilities?: {
    tools?: boolean;
    countTokens?: boolean;
    webSearch?: boolean;
    vision?: boolean;
    thinking?: boolean;
    structuredOutput?: boolean;
    promptCache?: boolean;
  };
  extraBody?: Record<string, unknown>;
  requestTransform?: Record<string, unknown>;
  responseTransform?: Record<string, unknown>;
}

export interface ProviderQuotaProbeManifest {
  endpoint: string;
  method?: "GET" | "POST";
  authHeader?: string;
  authPrefix?: string;
  planTierField?: string;
  balanceField?: string;
  usagePctField?: string;
  resetAtField?: string;
}

export interface ProviderManifestSpec {
  id: string;
  displayName: string;
  defaultBaseUrl?: string;
  defaultEndpoints?: GatewayProtocol[];
  defaultModels?: string[];
  authMethods: Array<{ kind: string }>;
  endpoints?: Partial<Record<GatewayProtocol, ProviderEndpointManifest>>;
  models?: Record<string, ProviderModelManifest>;
  quirks?: { nativeAnthropic?: boolean };
  hasAttemptHook?: boolean;
  hasQuotaProbe?: boolean;
  hasAuthHook?: boolean;
  quotaProbe?: ProviderQuotaProbeManifest;
  supportedResetScopes?: string[];
}

export interface Plugin {
  match?: { hosts?: string[]; methods?: string[]; pathPrefix?: string };
  hooks?: {
    onRequest?(ctx: PluginContext): Promise<PluginResult> | PluginResult;
    onResponse?(ctx: PluginContext): Promise<PluginResult> | PluginResult;
    onWebSocketFrame?(ctx: PluginContext): Promise<PluginResult> | PluginResult;
  };
  uses?: Record<string, Capability>;
  tools?: Record<string, Capability>;
  middleware?: Record<string, Capability>;
  providers?: Record<string, PluginProvider>;
}
