export type GatewaySection = "overview" | "plans" | "routes" | "usage" | "credentials";
export type Freshness = "unknown" | "fresh" | "stale";
export type PlanState = "disabled" | "missingCredential" | "ready" | "unhealthy" | "cooling" | "cooldownEnded";
export type KeyState = "disabled" | "missing" | "unhealthy" | "cooling" | "modelCooling" | "ready";
export type QuotaWindowState = "ok" | "warn" | "critical";
export type UsageWindow = "1h" | "24h" | "7d";

export interface QuotaWindowView {
  name: string;
  remainingRatio?: number;
  state?: QuotaWindowState;
  timeLeftRatio?: number;
  surplus?: number;
  mode?: string;
  resetAt?: string;
  source: string;
}

export interface PlanBilling {
  kind?: string;
  cycle?: string;
  allowance?: string;
  expiresAt?: string;
}

export interface PlanView {
  id: string;
  name: string;
  description?: string;
  billing?: PlanBilling;
  billingSummary?: string;
  state: PlanState;
  endpoints?: readonly string[];
  keyState?: { readonly id: string; readonly state: KeyState };
  quotaWindows: readonly QuotaWindowView[];
  quotaFreshness: Freshness;
  lastQuotaError?: string;
  resetScopes?: readonly string[];
}

export interface RouteTargetView {
  plan: string;
  model: string;
  endpointProtocol?: string;
  priority: number;
  whenTier?: readonly string[];
  enabled: boolean;
}

export interface RouteView {
  id: string;
  name: string;
  family: string;
  preset?: string;
  priority: number;
  protocols?: readonly string[];
  enabled: boolean;
  targets: readonly RouteTargetView[] | null;
  fallback: boolean;
}

export interface GatewayTraceView {
  routeId?: string;
  chosenPlan?: string;
  chosenModel?: string;
  attempts?: readonly { plan: string; model: string; status?: number; errorKind?: string; latencyMs?: number }[];
  routeDecision?: {
    candidates?: readonly { plan: string; model: string; protocol: string; eligible: boolean; rejectReason?: string }[];
  };
}

export interface ExchangeView {
  sourceId?: string;
  gatewayRoute?: string;
  gatewayPlan?: string;
  gatewayModel?: string;
  id: string;
  startedAt: string;
  method: string;
  url: string;
  status: number;
  durationMs: number;
  kind?: string;
  offloadAttempts?: readonly { ruleId: string; outcome: string }[];
  gatewayTrace?: GatewayTraceView;
}

export interface UsageBucketView {
  plan: string;
  model: string;
  requests: number;
  errors: number;
  retries?: number;
  inputTokens: number;
  outputTokens: number;
  totalTokens: number;
  cacheHitRatio?: number;
}

export interface GatewaySnapshot {
  status: { enabled: boolean; listenAddr?: string; planCount: number; healthyPlans: number; routeCount: number };
  statusFreshness: Freshness;
  plans: readonly PlanView[] | null;
  plansFreshness: Freshness;
  routes: readonly RouteView[] | null;
  routesFreshness: Freshness;
  usage: { window: string; totals: UsageBucketView; buckets: readonly UsageBucketView[] | null };
  usageFreshness: Freshness;
}

export interface GatewayActions {
  start: undefined;
  stop: undefined;
  reload: undefined;
  refreshQuotas: undefined;
  resetPlanCooldown: { plan: string };
  resetKeyCooldown: { plan: string; key: string };
  setKeyDisabled: { plan: string; key: string; disabled: boolean };
  resetQuota: { plan: string; scope: string };
}

export interface GatewayCallbacks {
  onSelect(section: GatewaySection): void;
  onAction<K extends keyof GatewayActions>(kind: K, payload: GatewayActions[K]): Promise<void>;
  onRefresh(): Promise<void>;
}

export const gatewaySections = [
  ["overview", "Overview"],
  ["plans", "Plans & Quotas"],
  ["routes", "Routes"],
  ["usage", "Usage"],
] as const satisfies readonly (readonly [GatewaySection, string])[];

export function emptyAnswer(what: string, freshness: Freshness, gatewayOff = false, directory?: string): string {
  if (freshness === "unknown") return `${what} is unavailable until crabbrod answers.`;
  if (freshness === "stale") return `The last successful answer reported no ${what.toLowerCase()}.`;
  if (gatewayOff) return `The gateway is off. Crabbrod returns empty ${what.toLowerCase()} in this state.`;
  return `No ${what.toLowerCase()} reported.${directory ? ` Check ${directory} for configuration.` : ""}`;
}

export function mergeGateway(previous: GatewaySnapshot, next?: GatewaySnapshot): GatewaySnapshot {
  const failed = (freshness: Freshness): Freshness => freshness === "unknown" ? "unknown" : "stale";
  return {
    status: next?.statusFreshness === "fresh" ? next.status : previous.status,
    statusFreshness: next?.statusFreshness === "fresh" ? "fresh" : failed(previous.statusFreshness),
    plans: next?.plansFreshness === "fresh" ? next.plans : previous.plans,
    plansFreshness: next?.plansFreshness === "fresh" ? "fresh" : failed(previous.plansFreshness),
    routes: next?.routesFreshness === "fresh" ? next.routes : previous.routes,
    routesFreshness: next?.routesFreshness === "fresh" ? "fresh" : failed(previous.routesFreshness),
    usage: next?.usageFreshness === "fresh" ? next.usage : previous.usage,
    usageFreshness: next?.usageFreshness === "fresh" ? "fresh" : failed(previous.usageFreshness),
  };
}
