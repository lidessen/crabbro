import { signal } from "meowjsx/signal";
import { gatewayAction, getGateway, resetQuota } from "./bridge";
import { mergeGateway, type GatewayActions, type GatewaySnapshot, type ResetQuotaResult, type UsageWindow } from "./gateway-contract";

const totals = { plan: "", model: "", requests: 0, errors: 0, inputTokens: 0, outputTokens: 0, totalTokens: 0 };
export const gatewaySnapshot = signal<GatewaySnapshot>({
  status: { enabled: false, planCount: 0, healthyPlans: 0, routeCount: 0 },
  statusFreshness: "unknown", plans: [], plansFreshness: "unknown", routes: [], routesFreshness: "unknown",
  usage: { window: "", totals, buckets: [] }, usageFreshness: "unknown",
  resetHistory: [], resetHistoryFreshness: "unknown",
  resetGuards: [], resetGuardsFreshness: "unknown",
});
export const usageWindow = signal<UsageWindow>("24h");
export const gatewayBusy = signal(false);
export const gatewayLoading = signal(false);
export const gatewayFeedback = signal("");
let revision = 0;

export async function refreshGateway() {
  const request = ++revision;
  gatewayLoading.value = true;
  try {
    const next = await getGateway(usageWindow.value);
    if (request === revision) gatewaySnapshot.value = mergeGateway(gatewaySnapshot.value, next);
  } catch {
    if (request === revision) gatewaySnapshot.value = mergeGateway(gatewaySnapshot.value);
  } finally {
    if (request === revision) gatewayLoading.value = false;
  }
}

export function pollGateway() {
  if (!gatewayBusy.value && !gatewayLoading.value) void refreshGateway();
}

function errorMessage(error: unknown, fallback: string): string {
  if (error instanceof Error && error.message.trim() !== "") return error.message;
  if (typeof error === "string" && error.trim() !== "") return error;
  return fallback;
}

export async function runGatewayAction<K extends keyof GatewayActions>(kind: K, payload: GatewayActions[K]) {
  if (gatewayBusy.value) return;
  gatewayBusy.value = true;
  gatewayFeedback.value = "";
  try {
    await gatewayAction(kind, payload);
  } catch (error) {
    gatewayFeedback.value = errorMessage(error, "The gateway action failed.");
  } finally {
    await refreshGateway();
    gatewayBusy.value = false;
  }
}

export async function runResetQuota(plan: string, scope: string, dryRun: boolean): Promise<ResetQuotaResult> {
  if (dryRun) {
    try {
      return await resetQuota(plan, scope, true);
    } catch (error) {
      const message = errorMessage(error, "Failed to preview quota reset.");
      return { plan, scope, dryRun: true, redeemed: false, couponsAvailable: 0, error: message };
    }
  }
  if (gatewayBusy.value) {
    return { plan, scope, dryRun: false, redeemed: false, couponsAvailable: 0, error: "Another gateway action is already in progress." };
  }
  gatewayBusy.value = true;
  gatewayFeedback.value = "";
  try {
    const result = await resetQuota(plan, scope, false);
    if (result.error) {
      gatewayFeedback.value = result.error;
    } else if (!result.redeemed) {
      const message = "Provider did not redeem the reset.";
      gatewayFeedback.value = message;
      return { ...result, error: message };
    }
    return result;
  } catch (error) {
    const message = errorMessage(error, "Quota reset failed.");
    gatewayFeedback.value = message;
    return { plan, scope, dryRun: false, redeemed: false, couponsAvailable: 0, error: message };
  } finally {
    await refreshGateway();
    gatewayBusy.value = false;
  }
}
