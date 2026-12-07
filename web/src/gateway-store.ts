import { signal } from "meowjsx/signal";
import { gatewayAction, getGateway } from "./bridge";
import { mergeGateway, type GatewayActions, type GatewaySnapshot, type UsageWindow } from "./gateway-contract";

const totals = { plan: "", model: "", requests: 0, errors: 0, inputTokens: 0, outputTokens: 0, totalTokens: 0 };
export const gatewaySnapshot = signal<GatewaySnapshot>({
  status: { enabled: false, planCount: 0, healthyPlans: 0, routeCount: 0 },
  statusFreshness: "unknown", plans: [], plansFreshness: "unknown", routes: [], routesFreshness: "unknown",
  usage: { window: "", totals, buckets: [] }, usageFreshness: "unknown",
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

export async function runGatewayAction<K extends keyof GatewayActions>(kind: K, payload: GatewayActions[K]) {
  if (gatewayBusy.value) return;
  gatewayBusy.value = true;
  gatewayFeedback.value = "";
  try {
    await gatewayAction(kind, payload);
  } catch {
    gatewayFeedback.value = "The gateway action failed.";
  } finally {
    await refreshGateway();
    gatewayBusy.value = false;
  }
}
