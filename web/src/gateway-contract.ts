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
  note?: string;
  usedUsd?: number;
  maxUsd?: number;
  usedTokens?: number;
  maxTokens?: number;
  usedRequests?: number;
  maxRequests?: number;
  resetAt?: string;
  source: string;
}

export interface PlanBilling {
  kind?: string;
  cycle?: string;
  allowance?: string;
  expiresAt?: string;
}

export interface ResetCouponView {
  scope: string;
  expiresAt?: string;
}

export interface QuotaReminderView {
  planId: string;
  kind: string;
  scope?: string;
  message: string;
  expiresAt?: string;
  remainingPct?: number;
}

export interface ResetSafeguardView {
  enabled: boolean;
  leadTime?: string;
  minUsedPercent?: number;
}

export interface AutoResetView {
  enabled: boolean;
  scopes?: readonly string[];
  expiringWithin?: string;
  minInterval?: string;
  safeguard: ResetSafeguardView;
}

export interface QuotaReminderSpecView {
  leadTime?: string;
}

export interface ResetHistoryView {
  id: number;
  startedAt: string;
  completedAt?: string;
  plan: string;
  scope: string;
  automatic: boolean;
  couponExpiresAt?: string;
  outcome: string;
}

export interface ResetGuardView {
  id: string;
  plan?: string;
  scope?: string;
  active: boolean;
}

export interface ResetQuotaResult {
  plan: string;
  scope?: string;
  dryRun: boolean;
  redeemed: boolean;
  couponsAvailable: number;
  couponExpiresAt?: string;
  error?: string;
}

export interface PlanView {
  id: string;
  name: string;
  provider?: string;
  description?: string;
  billing?: PlanBilling;
  billingSummary?: string;
  state: PlanState;
  endpoints?: readonly string[];
  keyState?: { readonly id: string; readonly state: KeyState };
  quotaCredential?: string;
  quotaBalance?: string;
  quotaPlanTier?: string;
  quotaWindows: readonly QuotaWindowView[];
  quotaFreshness: Freshness;
  lastQuotaError?: string;
  supportsReset?: boolean;
  supportedResetScopes?: readonly string[];
  resets?: readonly ResetCouponView[];
  resetsRemaining?: number;
  soonestResetExpiry?: string;
  resetListError?: string;
  reminders?: readonly QuotaReminderView[];
  autoReset?: AutoResetView;
  quotaReminder?: QuotaReminderSpecView;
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
  clientId?: string;
  clientName?: string;
  clientVersion?: string;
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

export interface UsagePoint {
  requests: number;
  errors: number;
  totalTokens: number;
  retries: number;
}

export interface UsageTrend {
  startMs: number;
  stepMs: number;
  current: readonly UsagePoint[];
  previous?: readonly UsagePoint[];
}

export interface UsageBucketView {
  plan: string;
  model: string;
  client?: string;
  clientName?: string;
  requests: number;
  errors: number;
  retries?: number;
  inputTokens: number;
  outputTokens: number;
  totalTokens: number;
  cacheHitRatio?: number;
  cacheReadTokens?: number;
  cacheWriteTokens?: number;
  reasoningTokens?: number;
  avgTtftMs?: number;
  avgDurationMs?: number;
  avgTokensPerSec?: number;
  ttftSamples?: number;
  durationSamples?: number;
  genTokens?: number;
  genMs?: number;
  estCostUsd?: number | null;
  costBasis?: string;
}

export interface GatewaySnapshot {
  status: { enabled: boolean; listenAddr?: string; planCount: number; healthyPlans: number; routeCount: number };
  statusFreshness: Freshness;
  plans: readonly PlanView[] | null;
  plansFreshness: Freshness;
  routes: readonly RouteView[] | null;
  routesFreshness: Freshness;
  usage: {
    window: string;
    totals: UsageBucketView;
    buckets: readonly UsageBucketView[] | null;
    clientBuckets?: readonly UsageBucketView[] | null;
    trend?: UsageTrend;
  };
  usageFreshness: Freshness;
  resetHistory?: readonly ResetHistoryView[] | null;
  resetHistoryFreshness?: Freshness;
  resetGuards?: readonly ResetGuardView[] | null;
  resetGuardsFreshness?: Freshness;
}

export interface GatewayActions {
  start: undefined;
  stop: undefined;
  reload: undefined;
  refreshQuotas: undefined;
  resetPlanCooldown: { plan: string };
  resetKeyCooldown: { plan: string; key: string };
  setKeyDisabled: { plan: string; key: string; disabled: boolean };
  resetQuota: { plan: string; scope: string; dryRun?: boolean };
  clearResetGuard: { id: string };
}

export interface GatewayCallbacks {
  onSelect(section: GatewaySection): void;
  onAction<K extends keyof GatewayActions>(kind: K, payload: GatewayActions[K]): Promise<void>;
  onResetQuota(plan: string, scope: string, dryRun: boolean): Promise<ResetQuotaResult>;
  onRefresh(): Promise<void>;
}

export const gatewaySections = [
  ["overview", "Overview"],
  ["plans", "Plans & Quotas"],
  ["routes", "Routes"],
  ["usage", "Usage"],
] as const satisfies readonly (readonly [GatewaySection, string])[];

const percent = new Intl.NumberFormat(undefined, { style: "percent", maximumFractionDigits: 1 });

export type QuotaStatus =
  | { readonly kind: "known"; readonly ratio: number; readonly label: string }
  | { readonly kind: "exhausted"; readonly ratio: 0; readonly label: "Exhausted" }
  | { readonly kind: "unknown"; readonly ratio: null; readonly label: "Unknown" };

const unknownQuota: QuotaStatus = { kind: "unknown", ratio: null, label: "Unknown" };
const exhaustedQuota: QuotaStatus = { kind: "exhausted", ratio: 0, label: "Exhausted" };

export function isProviderQuotaWindow(quotaWindow: QuotaWindowView): boolean {
  return quotaWindow.source === "provider";
}

/**
 * Evaluate a single quota window. `plan.quotaFreshness` applies only to
 * provider-sourced remote windows; local `limits.windows` (e.g. ledger/header)
 * remain valid when `quotaFreshness` is `"unknown"` or `"stale"`.
 */
export function quotaWindowStatus(plan: PlanView, quotaWindow: QuotaWindowView): QuotaStatus {
  const ratio = quotaWindow.remainingRatio;
  const knownState = quotaWindow.state === "ok" || quotaWindow.state === "warn" || quotaWindow.state === "critical";
  if ((isProviderQuotaWindow(quotaWindow) && plan.quotaFreshness !== "fresh") || ratio === undefined || !Number.isFinite(ratio) || !knownState) {
    return unknownQuota;
  }
  const clamped = Math.max(0, Math.min(1, ratio));
  if (clamped <= 0) return exhaustedQuota;
  return { kind: "known", ratio: clamped, label: `${percent.format(clamped)} remaining` };
}

/** Format supplemental budget/remaining detail for a quota window, if available. */
export function formatQuotaWindowDetail(quotaWindow: QuotaWindowView): string {
  if (quotaWindow.note) return quotaWindow.note;
  if (quotaWindow.maxUsd !== undefined && quotaWindow.maxUsd > 0) {
    return `$${(quotaWindow.usedUsd ?? 0).toFixed(2)} / $${quotaWindow.maxUsd.toFixed(2)}`;
  }
  if (quotaWindow.maxTokens !== undefined && quotaWindow.maxTokens > 0) {
    return `${(quotaWindow.usedTokens ?? 0).toLocaleString()} / ${quotaWindow.maxTokens.toLocaleString()} tokens`;
  }
  if (quotaWindow.maxRequests !== undefined && quotaWindow.maxRequests > 0) {
    return `${(quotaWindow.usedRequests ?? 0).toLocaleString()} / ${quotaWindow.maxRequests.toLocaleString()} req`;
  }
  return "";
}

/** Return the tightest known/exhausted quota window for a plan, if any. */
export function primaryQuotaWindow(plan: PlanView): { quotaWindow: QuotaWindowView | null; status: QuotaStatus } {
  let tightest: QuotaWindowView | null = null;
  let tightestStatus: QuotaStatus | null = null;
  for (const quotaWindow of plan.quotaWindows) {
    const status = quotaWindowStatus(plan, quotaWindow);
    if (status.kind === "unknown") continue;
    if (!tightestStatus || (status.ratio ?? 1) < (tightestStatus.ratio ?? 1)) {
      tightest = quotaWindow;
      tightestStatus = status;
    }
  }
  return tightest && tightestStatus
    ? { quotaWindow: tightest, status: tightestStatus }
    : { quotaWindow: null, status: unknownQuota };
}

function isPluralSubject(what: string): boolean {
  const head = what.trim().split(/\s+(?:for|of|in|on|with)\s+/i, 1)[0]?.trim().toLowerCase() ?? "";
  return head.endsWith("s") && !head.endsWith("ss") && !head.endsWith("us") && !head.endsWith("is");
}

export function emptyAnswer(what: string, freshness: Freshness, gatewayOff = false, directory?: string): string {
  if (freshness === "unknown") {
    return `${what} ${isPluralSubject(what) ? "are" : "is"} unavailable until crabbrod answers.`;
  }
  if (freshness === "stale") return `The last successful answer reported no ${what.toLowerCase()}.`;
  if (gatewayOff) return `The gateway is off. Crabbrod returns empty ${what.toLowerCase()} in this state.`;
  return `No ${what.toLowerCase()} reported.${directory ? ` Check ${directory} for configuration.` : ""}`;
}

export function mergeGateway(previous: GatewaySnapshot, next?: GatewaySnapshot): GatewaySnapshot {
  const failed = (freshness: Freshness): Freshness => freshness === "unknown" ? "unknown" : "stale";
  const merged: GatewaySnapshot = {
    status: next?.statusFreshness === "fresh" ? next.status : previous.status,
    statusFreshness: next?.statusFreshness === "fresh" ? "fresh" : failed(previous.statusFreshness),
    plans: next?.plansFreshness === "fresh" ? next.plans : previous.plans,
    plansFreshness: next?.plansFreshness === "fresh" ? "fresh" : failed(previous.plansFreshness),
    routes: next?.routesFreshness === "fresh" ? next.routes : previous.routes,
    routesFreshness: next?.routesFreshness === "fresh" ? "fresh" : failed(previous.routesFreshness),
    usage: next?.usageFreshness === "fresh" ? next.usage : previous.usage,
    usageFreshness: next?.usageFreshness === "fresh" ? "fresh" : failed(previous.usageFreshness),
  };
  if (previous.resetHistoryFreshness !== undefined || next?.resetHistoryFreshness !== undefined) {
    merged.resetHistory = next?.resetHistoryFreshness === "fresh" ? next.resetHistory : previous.resetHistory;
    merged.resetHistoryFreshness = next?.resetHistoryFreshness === "fresh" ? "fresh" : failed(previous.resetHistoryFreshness ?? "unknown");
  }
  if (previous.resetGuardsFreshness !== undefined || next?.resetGuardsFreshness !== undefined) {
    merged.resetGuards = next?.resetGuardsFreshness === "fresh" ? next.resetGuards : previous.resetGuards;
    merged.resetGuardsFreshness = next?.resetGuardsFreshness === "fresh" ? "fresh" : failed(previous.resetGuardsFreshness ?? "unknown");
  }
  if (JSON.stringify(merged) === JSON.stringify(previous)) {
    return previous;
  }
  return merged;
}
