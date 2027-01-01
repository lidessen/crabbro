import { expect, test } from "bun:test";
import { createRuntime, type VNode } from "meowjsx";
import { createWebRenderer } from "meowjsx/web";
import { componentContent, snapshotVNode } from "./component-content";
import { GatewayView } from "../src/blocks/gateway-view";
import { OffloadView } from "../src/blocks/offload-view";
import { emptySnapshot, snapshot, theme } from "../src/data";
import { emptyAnswer, mergeGateway, type GatewayCallbacks, type GatewaySection, type GatewaySnapshot } from "../src/gateway-contract";
import { gatewayBusy, gatewayLoading, gatewaySnapshot, usageWindow } from "../src/gateway-store";
import { selectedPlanId, resetPreview, clearResetPreview } from "../src/blocks/gateway/plans";
import { selectedRouteId } from "../src/blocks/gateway/routes";
import {
  activeTrendIndex,
  buildMonotonePath,
  computeTrendDelta,
  niceChartCeiling,
  resetTrendInspection,
  setTrendMetric,
  trendMetric,
  validateUsageTrend,
} from "../src/blocks/gateway/usage-trend";
import { gatewaySection, parseView } from "../src/navigation";

const renderer = createWebRenderer(createRuntime());
const noopResetQuota: GatewayCallbacks["onResetQuota"] = async (plan, scope, dryRun) => ({
  plan, scope, dryRun, redeemed: false, couponsAvailable: 0,
});
const makeCallbacks = (overrides: Partial<GatewayCallbacks> = {}): GatewayCallbacks => ({
  onSelect: () => {},
  onAction: async () => {},
  onResetQuota: noopResetQuota,
  onRefresh: async () => {},
  ...overrides,
});

const fresh: GatewaySnapshot = {
  status: { enabled: true, listenAddr: ":23881", planCount: 1, healthyPlans: 1, routeCount: 1 },
  statusFreshness: "fresh",
  plans: [{ id: "primary", name: "Primary", state: "ready", quotaWindows: [], quotaFreshness: "unknown" }],
  plansFreshness: "fresh",
  routes: [],
  routesFreshness: "fresh",
  usage: {
    window: "24h", buckets: [],
    totals: { plan: "", model: "", requests: 12, errors: 0, inputTokens: 0, outputTokens: 0, totalTokens: 0 },
  },
  usageFreshness: "fresh",
};

function collectText(node: unknown): string {
  if (typeof node === "string" || typeof node === "number") return String(node);
  if (!node || typeof node !== "object") return "";
  if (Array.isArray(node)) return node.map(collectText).join("");
  if ("value" in node) return collectText((node as { value: unknown }).value);
  if ("type" in node && typeof (node as { type?: unknown }).type === "function") {
    return collectText(componentContent(node as VNode));
  }
  if ("props" in node) {
    const props = (node as { props?: { children?: unknown; title?: unknown } }).props;
    return [collectText(props?.title), collectText(props?.children)].join(" ");
  }
  return "";
}

function findNodes(node: unknown, match: (vnode: VNode) => boolean): VNode[] {
  const results: VNode[] = [];
  const visit = (cur: unknown) => {
    if (!cur || typeof cur !== "object") return;
    if (Array.isArray(cur)) {
      cur.forEach(visit);
      return;
    }
    if ("value" in cur) {
      visit((cur as { value: unknown }).value);
      return;
    }
    const vnode = cur as VNode & { type?: unknown; props?: Record<string, unknown> };
    if (typeof vnode.type === "function") {
      if (match(vnode)) results.push(vnode);
      visit(componentContent(vnode));
      return;
    }
    if (typeof vnode.type === "string") {
      const snap = snapshotVNode(vnode);
      if (match(snap)) results.push(snap);
      visit(vnode.props?.children);
    }
  };
  visit(node);
  return results;
}

function namedButton(tree: unknown, label: string): VNode | undefined {
  return findNodes(tree, n => n.type === "button" && collectText(n).trim() === label)[0];
}

function planRows(tree: unknown): VNode[] {
  return findNodes(tree, n => n.type === "button" && String(n.props?.class ?? "").includes("gw-plan-row"));
}

function routeRows(tree: unknown): VNode[] {
  return findNodes(tree, n => n.type === "button" && String(n.props?.class ?? "").includes("gw-route-row"));
}

function targetSteps(tree: unknown): VNode[] {
  return findNodes(tree, n => n.type === "li" && String(n.props?.class ?? "").includes("gw-route-target"));
}

function disabled(vnode: VNode | undefined): boolean {
  return Boolean(vnode?.props?.disabled);
}

test("gateway fragment links map to views and shell navigation dispatches section selections", () => {
  expect(parseView("#gateway")).toEqual({ view: "gateway", section: "overview" });
  for (const section of ["plans", "routes", "usage"]) {
    expect(parseView(`#gateway/${section}`)).toEqual({ view: "gateway", section });
  }
  expect(parseView("#gateway/credentials")).toEqual({ view: "settings" });
  expect(parseView("#offload")).toEqual({ view: "offload" });
  expect(parseView("#gateway/missing")).toEqual({ view: "requests" });

  const prevSnapshot = gatewaySnapshot.value;
  const prevSection = gatewaySection.value;
  const prevLoading = gatewayLoading.value;
  gatewaySection.value = "overview";
  gatewayLoading.value = false;
  gatewaySnapshot.value = fresh;
  const selected: GatewaySection[] = [];
  let refreshes = 0;
  try {
    const tree = GatewayView(makeCallbacks({
      onSelect: section => { selected.push(section); },
      onRefresh: async () => { refreshes += 1; },
    }));
    const navLinks = findNodes(tree, n => n.type === "a");
    expect(navLinks.map(n => n.props?.href)).toEqual([
      "#gateway/overview", "#gateway/plans", "#gateway/routes", "#gateway/usage",
    ]);
    navLinks.find(n => n.props?.href === "#gateway/routes")?.props?.onClick?.({ preventDefault() {} } as MouseEvent);
    expect(selected).toEqual(["routes"]);
    const refreshBtn = namedButton(tree, "Refresh");
    expect(disabled(refreshBtn)).toBe(false);
    refreshBtn?.props?.onClick?.({} as MouseEvent);
    expect(refreshes).toBe(1);
  } finally {
    gatewaySnapshot.value = prevSnapshot;
    gatewaySection.value = prevSection;
    gatewayLoading.value = prevLoading;
  }
});

test("a partial refresh keeps failed answers stale and updates successful endpoints", () => {
  const next = mergeGateway(fresh, {
    ...fresh,
    status: { ...fresh.status, enabled: false },
    plans: null, plansFreshness: "unknown",
    usage: { ...fresh.usage, window: "" }, usageFreshness: "unknown",
  });
  expect(next.status.enabled).toBe(false);
  expect(next.statusFreshness).toBe("fresh");
  expect(next.plans).toEqual(fresh.plans);
  expect(next.plansFreshness).toBe("stale");
  expect(next.usage.window).toBe("24h");
  expect(next.usageFreshness).toBe("stale");
  expect(next.routesFreshness).toBe("fresh");
  expect(mergeGateway(next, fresh)).toEqual(fresh);
});

test("empty-state answers distinguish unknown, stale, off, and fresh-empty states", () => {
  const unknown = emptyAnswer("Plans", "unknown", true);
  const stale = emptyAnswer("Plans", "stale", true);
  const off = emptyAnswer("Plans", "fresh", true);
  const freshEmpty = emptyAnswer("Plans", "fresh", false, "~/.crabbro/gateway/plans/");
  expect(new Set([unknown, stale, off, freshEmpty]).size).toBe(4);
  expect(unknown).toContain("Plans");
  expect(unknown).toContain("unavailable");
  expect(stale).toContain("last successful");
  expect(off).toContain("gateway is off");
  expect(off).toContain("empty plans");
  expect(freshEmpty).toContain("No plans reported");
  expect(freshEmpty).toContain("~/.crabbro/gateway/plans/");
});

test("Offload renders plan-managed rules read-only and lets file-backed rules be toggled", () => {
  const previous = snapshot.value;
  snapshot.value = {
    ...emptySnapshot,
    connected: true,
    rulesAvailable: true,
    offloads: [
      { id: "plan", name: "Plan rule", match: "POST example.test", targets: ["primary"], source: "gateway-plan", enabled: true },
      { id: "file", name: "File rule", match: "POST example.test", targets: ["primary"], source: "file", enabled: false },
      { id: "legacy", name: "Legacy rule", match: "POST example.test", targets: ["primary"], source: "", enabled: true },
    ],
  };
  try {
    const html = renderer.renderToHtml(OffloadView());
    const policies = html.split("<article").slice(1).map(part => part.split("</article>")[0]);
    const policy = (name: string) => policies.find(part => part.includes(`>${name}</h2>`))!;
    const plan = policy("Plan rule");
    expect(plan).not.toContain("<button");

    for (const [name, action] of [
      ["File rule", "Enable rule"],
      ["Legacy rule", "Disable rule"],
    ]) {
      const row = policy(name);
      expect(row).toContain(`>${action}</button>`);
      expect(row).not.toContain("disabled");
    }
  } finally {
    snapshot.value = previous;
  }
});

test("Gateway Overview displays serving status, real metrics, attention cues, and dispatches actions and jumps", () => {
  const previousSnapshot = gatewaySnapshot.value;
  const previousSection = gatewaySection.value;
  const previousBusy = gatewayBusy.value;
  const selected: GatewaySection[] = [];
  const actions: { kind: string; payload: unknown }[] = [];

  gatewaySection.value = "overview";
  gatewayBusy.value = false;
  gatewaySnapshot.value = {
    status: { enabled: true, listenAddr: "127.0.0.1:23881", planCount: 2, healthyPlans: 1, routeCount: 2 },
    statusFreshness: "fresh",
    plans: [
      {
        id: "main", name: "Main Plan", state: "ready",
        quotaWindows: [{ name: "5h", remainingRatio: 0.72, state: "ok", source: "header" }],
        quotaFreshness: "fresh",
      },
      {
        id: "backup", name: "Backup Plan", state: "cooling",
        quotaWindows: [], quotaFreshness: "stale", lastQuotaError: "429 rate limited",
      },
    ],
    plansFreshness: "fresh",
    routes: [
      {
        id: "coding", name: "coding-main", family: "anthropic", priority: 10, enabled: true,
        targets: [{ plan: "main", model: "claude-sonnet", priority: 1, enabled: true }],
        fallback: true,
      },
      { id: "fast", name: "fast-tier", family: "", priority: 20, enabled: false, targets: null, fallback: false },
    ],
    routesFreshness: "fresh",
    usage: {
      window: "24h",
      buckets: [],
      totals: {
        plan: "", model: "", requests: 128, retries: 3, errors: 2,
        inputTokens: 15000, outputTokens: 4500, totalTokens: 19500, cacheHitRatio: 0.42,
      },
    },
    usageFreshness: "fresh",
  };

  try {
    const callbacks = makeCallbacks({
      onSelect: section => { selected.push(section); },
      onAction: async (kind, payload) => { actions.push({ kind, payload }); },
    });
    const tree = GatewayView(callbacks);
    const text = collectText(tree);

    expect(text).toContain("127.0.0.1:23881");
    expect(text).toContain("1 of 2 plans healthy · 2 routes");
    expect(text).toContain("1 plan needs attention");
    expect(text).toContain("128");
    expect(text).toContain("19,500");
    expect(text).toContain("42%");
    expect(text).toContain("Main Plan");
    expect(text).toContain("5h · 72% remaining");
    expect(text).toContain("Backup Plan");
    expect(text).toContain("coding-main");

    namedButton(tree, "Stop gateway")?.props?.onClick?.({} as MouseEvent);
    namedButton(tree, "Reload configuration")?.props?.onClick?.({} as MouseEvent);
    expect(actions).toEqual([
      { kind: "stop", payload: undefined },
      { kind: "reload", payload: undefined },
    ]);

    namedButton(tree, "Plans & Quotas")?.props?.onClick?.({} as MouseEvent);
    namedButton(tree, "Routes")?.props?.onClick?.({} as MouseEvent);
    namedButton(tree, "View usage")?.props?.onClick?.({} as MouseEvent);
    expect(selected).toEqual(["plans", "routes", "usage"]);
  } finally {
    gatewaySnapshot.value = previousSnapshot;
    gatewaySection.value = previousSection;
    gatewayBusy.value = previousBusy;
  }
});

test("Gateway Overview disables actions when status is unknown, stale, or gateway is off", () => {
  const previousSnapshot = gatewaySnapshot.value;
  const previousSection = gatewaySection.value;
  const previousBusy = gatewayBusy.value;
  gatewaySection.value = "overview";
  gatewayBusy.value = false;

  try {
    const callbacks = makeCallbacks();

    gatewaySnapshot.value = {
      ...fresh,
      status: { enabled: false, planCount: 0, healthyPlans: 0, routeCount: 0 },
      statusFreshness: "unknown",
      plans: [], plansFreshness: "unknown",
      routes: [], routesFreshness: "unknown",
      usage: { window: "", buckets: [], totals: fresh.usage.totals }, usageFreshness: "unknown",
    };
    const unknownTree = GatewayView(callbacks);
    expect(disabled(namedButton(unknownTree, "Start gateway"))).toBe(true);
    expect(disabled(namedButton(unknownTree, "Reload configuration"))).toBe(true);

    gatewaySnapshot.value = {
      ...fresh,
      status: { enabled: false, listenAddr: ":23881", planCount: 0, healthyPlans: 0, routeCount: 0 },
      statusFreshness: "fresh",
      plans: [], routes: [],
      usage: { window: "", buckets: [], totals: fresh.usage.totals },
    };
    const offTree = GatewayView(callbacks);
    expect(disabled(namedButton(offTree, "Start gateway"))).toBe(false);
    expect(disabled(namedButton(offTree, "Reload configuration"))).toBe(true);

    gatewaySnapshot.value = { ...fresh, statusFreshness: "stale" };
    const staleTree = GatewayView(callbacks);
    expect(disabled(namedButton(staleTree, "Stop gateway"))).toBe(true);
    expect(disabled(namedButton(staleTree, "Reload configuration"))).toBe(true);
  } finally {
    gatewaySnapshot.value = previousSnapshot;
    gatewaySection.value = previousSection;
    gatewayBusy.value = previousBusy;
  }
});

const detailedResetAt = "2099-06-01T12:00:00Z";
const detailedExpiryAt = "2099-01-01T00:00:00Z";
const detailedResetLabel = new Date(detailedResetAt).toLocaleString();
const detailedExpiryLabel = new Date(detailedExpiryAt).toLocaleString();

const detailedPlans: GatewaySnapshot = {
  ...fresh,
  plans: [
    {
      id: "alpha", name: "Alpha Plan", description: "Primary capacity", state: "ready",
      billingSummary: "Subscription · Monthly",
      billing: { kind: "subscription", cycle: "monthly", expiresAt: detailedExpiryAt },
      keyState: { id: "key_alpha", state: "ready" },
      quotaWindows: [
        { name: "5h rolling", remainingRatio: 0.72, state: "ok", source: "provider", resetAt: detailedResetAt },
        { name: "Weekly cap", remainingRatio: 0.11, state: "critical", source: "local-tracker", resetAt: detailedResetAt },
      ],
      quotaFreshness: "fresh",
      supportsReset: true,
      supportedResetScopes: ["fiveHour", "weekly"],
      resets: [
        { scope: "fiveHour", expiresAt: detailedResetAt },
        { scope: "fiveHour" },
        { scope: "weekly", expiresAt: detailedExpiryAt },
      ],
      resetsRemaining: 3,
      soonestResetExpiry: detailedExpiryAt,
      resetScopes: ["fiveHour", "fiveHour", "weekly"],
    },
    {
      id: "beta", name: "Beta Plan", state: "cooling",
      keyState: { id: "key_beta", state: "cooling" },
      quotaWindows: [{ name: "Daily", remainingRatio: 0, state: "critical", source: "provider", resetAt: detailedResetAt }],
      quotaFreshness: "fresh",
      supportsReset: false,
    },
  ],
};

function withGatewayState<T>(snapshot: GatewaySnapshot, run: () => T): T {
  const prevSnapshot = gatewaySnapshot.value;
  const prevSection = gatewaySection.value;
  const prevBusy = gatewayBusy.value;
  const prevSelection = selectedPlanId.value;
  gatewaySnapshot.value = snapshot;
  gatewaySection.value = "plans";
  gatewayBusy.value = false;
  selectedPlanId.value = "";
  clearResetPreview();
  try {
    return run();
  } finally {
    gatewaySnapshot.value = prevSnapshot;
    gatewaySection.value = prevSection;
    gatewayBusy.value = prevBusy;
    selectedPlanId.value = prevSelection;
    clearResetPreview();
  }
}

test("Gateway Plans master-detail shows quota windows, reset timestamps, billing, key status, and dispatches guarded actions", () => {
  withGatewayState(detailedPlans, () => {
    const actions: { kind: string; payload: unknown }[] = [];
    const resetCalls: { plan: string; scope: string; dryRun: boolean }[] = [];
    const callbacks = makeCallbacks({
      onAction: async (kind, payload) => { actions.push({ kind, payload }); },
      onResetQuota: async (plan, scope, dryRun) => {
        resetCalls.push({ plan, scope, dryRun });
        return { plan, scope, dryRun, redeemed: false, couponsAvailable: 2 };
      },
    });
    const tree = GatewayView(callbacks);
    const text = collectText(tree);
    const rows = planRows(tree);
    expect(rows).toHaveLength(2);
    expect(rows[0]?.props?.["aria-pressed"]).toBe("true");
    expect(rows[1]?.props?.["aria-pressed"]).toBe("false");

    expect(collectText(rows[0])).toContain("5h");
    expect(collectText(rows[0])).toContain("72%");
    expect(collectText(rows[0])).toContain("Weekly");
    expect(collectText(rows[0])).toContain("11%");
    expect(collectText(rows[1])).toContain("Exhausted");

    expect(text).toContain("Alpha Plan");
    expect(text).toContain("72% remaining");
    expect(text).toContain("11% remaining");
    expect(text).toContain(`Resets ${detailedResetLabel}`);
    expect(text).toContain(`Expires ${detailedExpiryLabel}`);
    expect(text).toContain("key_alpha · Ready");
    expect(text).toContain("Reset coupons remaining: 3 · fiveHour: 2 · weekly: 1");
    expect(text).toContain(`Soonest coupon expiry: ${detailedExpiryLabel}`);

    namedButton(tree, "Refresh quotas")?.props?.onClick?.({} as MouseEvent);
    namedButton(tree, "Reset plan cooldown")?.props?.onClick?.({} as MouseEvent);
    namedButton(tree, "Reset key cooldown")?.props?.onClick?.({} as MouseEvent);
    namedButton(tree, "Disable key")?.props?.onClick?.({} as MouseEvent);
    namedButton(tree, "Redeem quota reset · fiveHour")?.props?.onClick?.({} as MouseEvent);

    expect(actions).toEqual([
      { kind: "refreshQuotas", payload: undefined },
      { kind: "resetPlanCooldown", payload: { plan: "alpha" } },
      { kind: "resetKeyCooldown", payload: { plan: "alpha", key: "key_alpha" } },
      { kind: "setKeyDisabled", payload: { plan: "alpha", key: "key_alpha", disabled: true } },
    ]);
    expect(resetCalls).toEqual([{ plan: "alpha", scope: "fiveHour", dryRun: true }]);
  });
});

test("Gateway Plans distinguishes unknown quota from exhausted without showing 0% for unknown", () => {
  const snapshot: GatewaySnapshot = {
    ...fresh,
    plans: [
      {
        id: "mixed", name: "Mixed", state: "ready", quotaFreshness: "fresh",
        quotaWindows: [
          { name: "Missing ratio", source: "provider", state: "critical" },
          { name: "Missing state", source: "local-tracker", remainingRatio: 0.42 },
          { name: "Used up", source: "provider", state: "critical", remainingRatio: 0, resetAt: detailedResetAt },
        ],
      },
      {
        id: "stale", name: "Stale", state: "ready", quotaFreshness: "stale",
        lastQuotaError: "Provider quota endpoint returned HTTP 503",
        quotaWindows: [{ name: "5h", source: "provider", state: "critical", remainingRatio: 0 }],
      },
    ],
  };

  withGatewayState(snapshot, () => {
    const html = renderer.renderToHtml(GatewayView(makeCallbacks()));
    expect(html).toContain('data-state="unknown"');
    expect(html).toContain('data-state="exhausted"');
    expect(html).not.toContain("0% remaining");

    const rows = planRows(GatewayView(makeCallbacks()));
    expect(collectText(rows[0])).toContain("Used up · Exhausted");
    expect(collectText(rows[1])).toContain("Unknown");

    // Stale quota with a literal 0 ratio is still Unknown, never Exhausted.
    rows[1]?.props?.onClick?.({} as MouseEvent);
    const staleHtml = renderer.renderToHtml(GatewayView(makeCallbacks()));
    expect(staleHtml).toContain('data-state="unknown"');
    expect(staleHtml).toContain("Provider quota endpoint returned HTTP 503");
    expect(staleHtml).not.toContain('data-state="exhausted"');
  });
});

test("Gateway Plans keeps the selected plan across refresh, actions, and removal", () => {
  withGatewayState(detailedPlans, () => {
    const actions: { kind: string; payload: unknown }[] = [];
    const callbacks = makeCallbacks({
      onAction: async (kind, payload) => { actions.push({ kind, payload }); },
    });
    selectedPlanId.value = "beta";
    const initial = GatewayView(callbacks);
    expect(planRows(initial)[1]?.props?.["aria-pressed"]).toBe("true");
    expect(collectText(initial)).toContain("Beta Plan");

    namedButton(initial, "Refresh quotas")?.props?.onClick?.({} as MouseEvent);
    namedButton(initial, "Reset plan cooldown")?.props?.onClick?.({} as MouseEvent);
    expect(selectedPlanId.value).toBe("beta");
    expect(actions).toEqual([
      { kind: "refreshQuotas", payload: undefined },
      { kind: "resetPlanCooldown", payload: { plan: "beta" } },
    ]);

    gatewaySnapshot.value = {
      ...detailedPlans,
      plans: detailedPlans.plans?.map(plan => plan.id === "beta"
        ? { ...plan, quotaWindows: [{ name: "Daily", remainingRatio: 0.35, state: "warn", source: "provider" }] }
        : plan),
    };
    const refreshed = GatewayView(callbacks);
    expect(selectedPlanId.value).toBe("beta");
    expect(planRows(refreshed)[1]?.props?.["aria-pressed"]).toBe("true");
    expect(collectText(refreshed)).toContain("35% remaining");

    // Removing the selected plan falls back to the first remaining plan.
    gatewaySnapshot.value = {
      ...detailedPlans,
      plans: (detailedPlans.plans ?? []).filter(plan => plan.id !== "beta"),
    };
    const removed = GatewayView(callbacks);
    expect(selectedPlanId.value).toBe("beta");
    expect(planRows(removed)[0]?.props?.["aria-pressed"]).toBe("true");
    expect(collectText(removed)).toContain("Alpha Plan");
  });
});

test("Gateway Plans disables guarded actions when busy, stale, unknown, or gateway is off", () => {
  const guardedLabels = [
    "Refresh quotas", "Reset plan cooldown", "Disable key", "Reset key cooldown", "Redeem quota reset · fiveHour",
  ];
  const assertDisabled = (tree: unknown) => {
    for (const label of guardedLabels) {
      expect(disabled(namedButton(tree, label)), label).toBe(true);
    }
  };

  withGatewayState(detailedPlans, () => {
    const callbacks = makeCallbacks();
    gatewayBusy.value = true;
    assertDisabled(GatewayView(callbacks));
    gatewayBusy.value = false;

    gatewaySnapshot.value = { ...detailedPlans, plansFreshness: "stale" };
    assertDisabled(GatewayView(callbacks));

    gatewaySnapshot.value = { ...detailedPlans, statusFreshness: "stale" };
    assertDisabled(GatewayView(callbacks));

    gatewaySnapshot.value = {
      ...detailedPlans, statusFreshness: "unknown",
      status: { enabled: false, planCount: 0, healthyPlans: 0, routeCount: 0 },
    };
    assertDisabled(GatewayView(callbacks));

    gatewaySnapshot.value = {
      ...detailedPlans,
      status: { ...detailedPlans.status, enabled: false },
    };
    assertDisabled(GatewayView(callbacks));

    // Stale plan quota only disables redeeming quota resets, not plan/key controls.
    gatewaySnapshot.value = {
      ...detailedPlans,
      plans: detailedPlans.plans?.map(plan => ({ ...plan, quotaFreshness: "stale" })),
    };
    const staleQuota = GatewayView(callbacks);
    expect(disabled(namedButton(staleQuota, "Refresh quotas"))).toBe(false);
    expect(disabled(namedButton(staleQuota, "Reset plan cooldown"))).toBe(false);
    expect(disabled(namedButton(staleQuota, "Disable key"))).toBe(false);
    expect(disabled(namedButton(staleQuota, "Redeem quota reset · fiveHour"))).toBe(true);
  });
});

test("Gateway Plans renders honest empty, offline, stale, and missing-quota-window states", () => {
  const callbacks = makeCallbacks();
  withGatewayState({
    ...fresh,
    statusFreshness: "unknown",
    status: { enabled: false, planCount: 0, healthyPlans: 0, routeCount: 0 },
    plans: [], plansFreshness: "unknown",
  }, () => {
    const tree = GatewayView(callbacks);
    expect(collectText(tree)).toContain(emptyAnswer("Plans", "unknown", true));
    expect(disabled(namedButton(tree, "Refresh quotas"))).toBe(true);
  });

  withGatewayState({ ...fresh, plans: null, plansFreshness: "stale" }, () => {
    const tree = GatewayView(callbacks);
    expect(collectText(tree)).toContain(emptyAnswer("Plans", "stale", true));
    expect(disabled(namedButton(tree, "Refresh quotas"))).toBe(true);
  });

  withGatewayState({
    ...fresh,
    status: { ...fresh.status, enabled: false },
    plans: [], plansFreshness: "fresh",
  }, () => {
    const tree = GatewayView(callbacks);
    expect(collectText(tree)).toContain(emptyAnswer("Plans", "fresh", true));
    expect(disabled(namedButton(tree, "Refresh quotas"))).toBe(true);
  });

  withGatewayState({ ...fresh, plans: [], plansFreshness: "fresh" }, () => {
    const tree = GatewayView(callbacks);
    expect(collectText(tree)).toContain(emptyAnswer("Plans", "fresh", false, "~/.crabbro/gateway/plans/"));
  });

  withGatewayState({
    ...fresh,
    plans: [{ id: "bare", name: "Bare", state: "ready", quotaWindows: [], quotaFreshness: "unknown" }],
  }, () => {
    const html = renderer.renderToHtml(GatewayView(callbacks));
    expect(html).not.toContain("% remaining");
  });
});

const detailedRoutes: GatewaySnapshot = {
  ...fresh,
  routes: [
    {
      id: "r-coding", name: "coding-main", family: "anthropic", preset: "quality-cache-quota",
      priority: 10, protocols: ["anthropic-messages", "openai-responses"], enabled: true, fallback: true,
      targets: [
        {
          plan: "anthropic-pro", model: "claude-sonnet-4-5", endpointProtocol: "anthropic-messages",
          priority: 100, whenTier: ["reasoning", "coding"], enabled: true,
        },
        {
          plan: "bedrock-us-east", model: "us.anthropic.claude-sonnet-4-5-v1", endpointProtocol: "bedrock-converse",
          priority: 80, whenTier: ["coding", "fallback"], enabled: false,
        },
        { plan: "vertex-eu", model: "claude-sonnet-4-5@20250929", priority: 60, enabled: true },
      ],
    },
    { id: "r-empty", name: "empty-route", family: "", priority: 30, enabled: true, fallback: false, targets: null },
    {
      id: "r-canary", name: "experimental-canary", family: "anthropic", preset: "canary",
      priority: 5, protocols: ["anthropic-messages"], enabled: false, fallback: false,
      targets: [
        {
          plan: "bedrock-us-east", model: "us.anthropic.claude-haiku-4-5-v1",
          endpointProtocol: "bedrock-converse", priority: 50, enabled: false,
        },
      ],
    },
  ],
};

function withRoutesState<T>(snapshot: GatewaySnapshot, run: () => T): T {
  const prevSnapshot = gatewaySnapshot.value;
  const prevSection = gatewaySection.value;
  const prevBusy = gatewayBusy.value;
  const prevSelection = selectedRouteId.value;
  gatewaySnapshot.value = snapshot;
  gatewaySection.value = "routes";
  gatewayBusy.value = false;
  selectedRouteId.value = "";
  try {
    return run();
  } finally {
    gatewaySnapshot.value = prevSnapshot;
    gatewaySection.value = prevSection;
    gatewayBusy.value = prevBusy;
    selectedRouteId.value = prevSelection;
  }
}

test("Gateway Routes master-detail shows route facts and ordered target chain with disabled semantics", () => {
  withRoutesState(detailedRoutes, () => {
    const tree = GatewayView(makeCallbacks());
    const rows = routeRows(tree);
    const steps = targetSteps(tree);

    expect(rows).toHaveLength(3);
    expect(rows[0]?.props?.["aria-expanded"]).toBe("false");
    expect(rows[0]?.props?.["data-enabled"]).toBe("true");
    expect(rows[2]?.props?.["data-enabled"]).toBe("false");
    expect(collectText(rows[0])).toContain("coding-main");
    expect(collectText(rows[0])).toContain("3 targets");
    expect(collectText(rows[1])).toContain("0 targets");
    expect(collectText(rows[2])).toContain("Disabled");

    const text = collectText(tree);
    expect(text).toContain("Target Chain");
    expect(steps).toHaveLength(3);

    const first = collectText(steps[0]);
    expect(first).toContain("anthropic-pro");
    expect(first).toContain("claude-sonnet-4-5");
    expect(first).toContain("100");
    expect(first).toContain("anthropic-messages");
    expect(first).toContain("reasoning");
    expect(steps[0]?.props?.["data-enabled"]).toBe("true");
    expect(steps[1]?.props?.["data-enabled"]).toBe("false");
    expect(collectText(steps[1])).toContain("bedrock-us-east");
    expect(collectText(steps[2])).toContain("vertex-eu");

    rows[2]?.props?.onClick?.({} as MouseEvent);
    const canary = GatewayView(makeCallbacks());
    const canaryStep = collectText(targetSteps(canary)[0]);
    expect(canaryStep).toContain("Disabled");
    expect(canaryStep).toContain("us.anthropic.claude-haiku-4-5-v1");
  });
});

test("Gateway Routes keeps the selected route across refresh and removal", () => {
  withRoutesState(detailedRoutes, () => {
    const callbacks = makeCallbacks();
    const initial = GatewayView(callbacks);
    routeRows(initial)[1]?.props?.onClick?.({} as MouseEvent);
    expect(selectedRouteId.value).toBe("r-empty");
    const chosen = GatewayView(callbacks);
    expect(routeRows(chosen)[1]?.props?.["aria-expanded"]).toBe("true");
    expect(targetSteps(chosen)).toHaveLength(0);

    gatewaySnapshot.value = {
      ...detailedRoutes,
      routes: detailedRoutes.routes?.map(route => route.id === "r-empty" ? { ...route, priority: 35 } : route),
    };
    const refreshed = GatewayView(callbacks);
    expect(selectedRouteId.value).toBe("r-empty");
    expect(routeRows(refreshed)[1]?.props?.["aria-expanded"]).toBe("true");
    expect(collectText(refreshed)).toContain("Priority 35");

    gatewaySnapshot.value = {
      ...detailedRoutes,
      routes: (detailedRoutes.routes ?? []).filter(route => route.id !== "r-empty"),
    };
    const removed = GatewayView(callbacks);
    expect(selectedRouteId.value).toBe("r-empty");
    expect(routeRows(removed)[0]?.props?.["aria-expanded"]).toBe("false");
    expect(collectText(removed)).toContain("coding-main");
  });
});

test("Gateway Routes renders honest empty, offline, stale, and missing-target states", () => {
  const callbacks = makeCallbacks();

  withRoutesState({
    ...fresh,
    statusFreshness: "unknown",
    status: { enabled: false, planCount: 0, healthyPlans: 0, routeCount: 0 },
    routes: [], routesFreshness: "unknown",
  }, () => {
    const text = collectText(GatewayView(callbacks));
    expect(text).toContain(emptyAnswer("Routes", "unknown", true));
  });

  withRoutesState({ ...detailedRoutes, routesFreshness: "stale" }, () => {
    const text = collectText(GatewayView(callbacks));
    expect(text).toContain("Last successful answer · latest refresh failed");
    expect(text).toContain("coding-main");
  });

  withRoutesState({ ...detailedRoutes, routes: null, routesFreshness: "stale" }, () => {
    const text = collectText(GatewayView(callbacks));
    expect(text).toContain(emptyAnswer("Routes", "stale", true));
  });

  withRoutesState({
    ...detailedRoutes,
    status: { ...detailedRoutes.status, enabled: false },
    routes: [], routesFreshness: "fresh",
  }, () => {
    const text = collectText(GatewayView(callbacks));
    expect(text).toContain(emptyAnswer("Routes", "fresh", true));
  });

  withRoutesState({ ...detailedRoutes, routes: [], routesFreshness: "fresh" }, () => {
    const text = collectText(GatewayView(callbacks));
    expect(text).toContain(emptyAnswer("Routes", "fresh", false, "~/.crabbro/gateway/routes/"));
  });

  withRoutesState(detailedRoutes, () => {
    routeRows(GatewayView(callbacks))[1]?.props?.onClick?.({} as MouseEvent);
    const tree = GatewayView(callbacks);
    expect(targetSteps(tree)).toHaveLength(0);
    expect(renderer.renderToHtml(tree)).not.toContain("undefined");
  });
});

test("Gateway Overview keeps unknown, stale, off, and fresh empty states strictly distinct", () => {
  const prevSnapshot = gatewaySnapshot.value;
  const prevSection = gatewaySection.value;
  const prevBusy = gatewayBusy.value;
  gatewaySection.value = "overview";
  gatewayBusy.value = false;
  const callbacks = makeCallbacks();

  try {
    gatewaySnapshot.value = {
      status: { enabled: false, planCount: 0, healthyPlans: 0, routeCount: 0 },
      statusFreshness: "unknown",
      plans: [], plansFreshness: "unknown",
      routes: [], routesFreshness: "unknown",
      usage: { window: "", buckets: [], totals: fresh.usage.totals },
      usageFreshness: "unknown",
    };
    const unknownText = collectText(GatewayView(callbacks));
    expect(unknownText).toContain(emptyAnswer("Gateway status", "unknown"));
    expect(unknownText).toContain(emptyAnswer("Usage", "unknown"));
    expect(unknownText).toContain(emptyAnswer("Plans", "unknown", true));
    expect(unknownText).toContain(emptyAnswer("Routes", "unknown", true));

    gatewaySnapshot.value = {
      ...fresh,
      status: { enabled: false, planCount: 0, healthyPlans: 0, routeCount: 0 },
      statusFreshness: "fresh",
      plans: [], plansFreshness: "fresh",
      routes: [], routesFreshness: "fresh",
      usage: { window: "", buckets: [], totals: fresh.usage.totals },
      usageFreshness: "fresh",
    };
    const offText = collectText(GatewayView(callbacks));
    expect(offText).toContain(emptyAnswer("Plans", "fresh", true));
    expect(offText).toContain(emptyAnswer("Routes", "fresh", true));

    gatewaySnapshot.value = {
      ...fresh,
      plans: [], plansFreshness: "fresh",
      routes: [], routesFreshness: "fresh",
    };
    const emptyText = collectText(GatewayView(callbacks));
    expect(emptyText).toContain(emptyAnswer("Plans", "fresh", false, "~/.crabbro/gateway/plans/"));
    expect(emptyText).toContain(emptyAnswer("Routes", "fresh", false, "~/.crabbro/gateway/routes/"));
  } finally {
    gatewaySnapshot.value = prevSnapshot;
    gatewaySection.value = prevSection;
    gatewayBusy.value = prevBusy;
  }
});

test("Local limits.windows remainingRatio renders accurately even when quotaFreshness is unknown or stale, while preserving remote/reset boundaries", () => {
  const callbacks = makeCallbacks();
  const snapshot: GatewaySnapshot = {
    ...fresh,
    status: { enabled: true, listenAddr: ":23881", planCount: 4, healthyPlans: 3, routeCount: 1 },
    plans: [
      {
        id: "local-only", name: "Local Ledger", state: "ready",
        keyState: { id: "key_local", state: "ready" },
        quotaFreshness: "unknown",
        quotaWindows: [
          { name: "5h", remainingRatio: 0.72, state: "ok", source: "ledger", resetAt: detailedResetAt },
          { name: "rpm", remainingRatio: 0.25, state: "warn", source: "header" },
        ],
        supportsReset: true, resets: [{ scope: "fiveHour" }], resetsRemaining: 1, resetScopes: ["fiveHour"],
      },
      {
        id: "local-exhausted", name: "Local Exhausted", state: "ready", quotaFreshness: "unknown",
        quotaWindows: [{ name: "Daily", remainingRatio: 0, state: "critical", source: "ledger" }],
      },
      {
        id: "remote-unknown", name: "Remote Unknown", state: "ready", quotaFreshness: "unknown",
        quotaWindows: [{ name: "5h remote", remainingRatio: 0.88, state: "ok", source: "provider" }],
      },
      {
        id: "mixed-stale", name: "Mixed Stale", state: "ready",
        keyState: { id: "key_mixed", state: "ready" },
        quotaFreshness: "stale",
        quotaWindows: [
          { name: "Local 5h", remainingRatio: 0.64, state: "ok", source: "ledger" },
          { name: "Remote weekly", remainingRatio: 0, state: "critical", source: "provider" },
        ],
        supportsReset: true, resets: [{ scope: "weekly" }], resetsRemaining: 1, resetScopes: ["weekly"],
      },
    ],
  };

  withGatewayState(snapshot, () => {
    const initial = GatewayView(callbacks);
    const rows = planRows(initial);
    expect(rows).toHaveLength(4);

    // Local valid ratio with quotaFreshness: "unknown" -> tightest local window in list & both in detail
    expect(collectText(rows[0])).toContain("rpm · 25% remaining");
    const localTree = GatewayView(callbacks);
    expect(collectText(localTree)).toContain("72% remaining");
    expect(collectText(localTree)).toContain("25% remaining");
    expect(namedButton(localTree, "Redeem quota reset · fiveHour")).toBeUndefined();
    expect(disabled(namedButton(localTree, "Refresh quotas"))).toBe(false);
    expect(disabled(namedButton(localTree, "Reset plan cooldown"))).toBe(false);
    expect(disabled(namedButton(localTree, "Disable key"))).toBe(false);
    expect(disabled(namedButton(localTree, "Reset key cooldown"))).toBe(false);

    // Local genuinely exhausted 0 with quotaFreshness: "unknown" -> Exhausted in list & detail
    expect(collectText(rows[1])).toContain("Daily · Exhausted");
    rows[1]?.props?.onClick?.({} as MouseEvent);
    const exhaustedHtml = renderer.renderToHtml(GatewayView(callbacks));
    expect(exhaustedHtml).toContain('data-state="exhausted"');

    // Provider window when quotaFreshness === "unknown" stays Unknown
    expect(collectText(rows[2])).toContain("Unknown");
    expect(collectText(rows[2])).not.toContain("88%");
    rows[2]?.props?.onClick?.({} as MouseEvent);
    const remoteUnknownHtml = renderer.renderToHtml(GatewayView(callbacks));
    expect(remoteUnknownHtml).toContain('data-state="unknown"');
    expect(remoteUnknownHtml).not.toContain("88% remaining");

    // Mixed stale: local 5h stays known, stale remote weekly stays Unknown, reset stays disabled
    const mixedRowText = collectText(rows[3]);
    expect(mixedRowText).toContain("64%");
    expect(mixedRowText).toContain("Unknown");
    expect(mixedRowText).not.toContain("Exhausted");
    rows[3]?.props?.onClick?.({} as MouseEvent);
    const mixedTree = GatewayView(callbacks);
    const mixedHtml = renderer.renderToHtml(mixedTree);
    expect(mixedHtml).toContain("64% remaining");
    expect(mixedHtml).toContain('data-state="known"');
    expect(mixedHtml).toContain('data-state="unknown"');
    expect(mixedHtml).not.toContain('data-state="exhausted"');
    expect(disabled(namedButton(mixedTree, "Reset plan cooldown"))).toBe(false);
    expect(disabled(namedButton(mixedTree, "Redeem quota reset · weekly"))).toBe(true);
  });

  // Overview consistency across all 4 plans
  const prevSnapshot = gatewaySnapshot.value;
  const prevSection = gatewaySection.value;
  const prevBusy = gatewayBusy.value;
  gatewaySnapshot.value = snapshot;
  gatewaySection.value = "overview";
  gatewayBusy.value = false;
  try {
    const overviewText = collectText(GatewayView(callbacks));
    expect(overviewText).toContain("3 plans need attention");
    expect(overviewText).toContain("rpm · 25% remaining");
    expect(overviewText).toContain("Daily · Exhausted");
    expect(overviewText).not.toContain("0% remaining");
    expect(overviewText).not.toContain("88% remaining");
  } finally {
    gatewaySnapshot.value = prevSnapshot;
    gatewaySection.value = prevSection;
    gatewayBusy.value = prevBusy;
  }
});

test("Gateway Plans Reset Bank distinguishes unsupported, 0 remaining, resetListError, and wires history and guards", () => {
  const actions: { kind: string; payload: unknown }[] = [];
  const callbacks = makeCallbacks({
    onAction: async (kind, payload) => { actions.push({ kind, payload }); },
  });
  const soonestAt = "2099-02-01T10:00:00Z";
  const laterAt = "2099-03-01T10:00:00Z";
  const soonestLabel = new Date(soonestAt).toLocaleString();
  const laterLabel = new Date(laterAt).toLocaleString();

  const snapshot: GatewaySnapshot = {
    ...fresh,
    plans: [
      {
        id: "unsupported", name: "No Reset Plan", state: "ready",
        quotaWindows: [], quotaFreshness: "fresh", supportsReset: false,
      },
      {
        id: "empty", name: "Empty Bank Plan", state: "ready",
        quotaWindows: [], quotaFreshness: "fresh",
        supportsReset: true, supportedResetScopes: ["fiveHour"], resets: [], resetsRemaining: 0,
      },
      {
        id: "listerr", name: "List Error Plan", state: "ready",
        quotaWindows: [], quotaFreshness: "fresh",
        supportsReset: true, supportedResetScopes: ["weekly"],
        resets: [], resetsRemaining: 0, resetListError: "provider coupon list returned 503",
      },
      {
        id: "rich", name: "Rich Bank Plan", state: "ready",
        quotaWindows: [], quotaFreshness: "fresh",
        supportsReset: true, supportedResetScopes: ["fiveHour", "weekly"],
        resets: [
          { scope: "fiveHour", expiresAt: soonestAt },
          { scope: "fiveHour", expiresAt: laterAt },
          { scope: "weekly" },
        ],
        resetsRemaining: 3,
        soonestResetExpiry: soonestAt,
        resetListError: "secondary region timed out",
        reminders: [
          {
            planId: "rich", kind: "expiring_coupon", scope: "fiveHour",
            message: "fiveHour coupon expires soon", expiresAt: soonestAt, remainingPct: 68,
          },
        ],
      },
    ],
    resetHistory: [
      {
        id: 11, startedAt: soonestAt, completedAt: soonestAt,
        plan: "rich", scope: "fiveHour", automatic: false, couponExpiresAt: soonestAt, outcome: "redeemed",
      },
      { id: 12, startedAt: soonestAt, plan: "other-plan", scope: "weekly", automatic: true, outcome: "pending" },
    ],
    resetHistoryFreshness: "fresh",
    resetGuards: [
      { id: "guard/rich-stuck", plan: "rich", scope: "fiveHour", active: false },
      { id: "guard/rich-live", plan: "rich", scope: "weekly", active: true },
    ],
    resetGuardsFreshness: "fresh",
  };

  withGatewayState(snapshot, () => {
    const unsupportedHtml = renderer.renderToHtml(GatewayView(callbacks));
    expect(unsupportedHtml).toContain('data-reset-state="unsupported"');
    expect(unsupportedHtml).not.toContain("Redeem quota reset");

    selectedPlanId.value = "empty";
    const emptyHtml = renderer.renderToHtml(GatewayView(callbacks));
    expect(emptyHtml).toContain('data-reset-state="empty"');

    selectedPlanId.value = "listerr";
    const listErrHtml = renderer.renderToHtml(GatewayView(callbacks));
    expect(listErrHtml).toContain('data-reset-state="unavailable"');
    expect(listErrHtml).toContain("provider coupon list returned 503");

    selectedPlanId.value = "rich";
    const richTree = GatewayView(callbacks);
    const richText = collectText(richTree);
    expect(richText).toContain(`Expires ${soonestLabel}`);
    expect(richText).toContain(`Expires ${laterLabel}`);
    expect(richText).toContain("secondary region timed out");
    expect(richText).toContain("fiveHour coupon expires soon");
    expect(richText).toContain("fiveHour · redeemed");
    expect(richText).not.toContain("other-plan");
    expect(richText).toContain("guard/rich-stuck");
    expect(richText).toContain("guard/rich-live");

    const clearButtons = findNodes(richTree, n => n.type === "button" && collectText(n).trim() === "Clear guard");
    expect(clearButtons).toHaveLength(2);
    expect(disabled(clearButtons[0])).toBe(false);
    expect(disabled(clearButtons[1])).toBe(true);
    clearButtons[0]?.props?.onClick?.({} as MouseEvent);
    expect(actions).toEqual([{ kind: "clearResetGuard", payload: { id: "guard/rich-stuck" } }]);
  });
});

test("Gateway Plans manual reset flow runs dry-run preview first, shows errors, and confirms redemption", async () => {
  const expiryAt = "2099-04-01T15:00:00Z";
  const expiryLabel = new Date(expiryAt).toLocaleString();
  const calls: { plan: string; scope: string; dryRun: boolean }[] = [];
  let mode: "ok" | "dry-err" | "redeem-err" = "ok";

  const callbacks: GatewayCallbacks = {
    onSelect: () => {},
    onAction: async () => {},
    onRefresh: async () => {},
    onResetQuota: async (plan, scope, dryRun) => {
      calls.push({ plan, scope, dryRun });
      if (dryRun) {
        if (mode === "dry-err") {
          return { plan, scope, dryRun: true, redeemed: false, couponsAvailable: 0, error: "safeguard blocked redemption" };
        }
        return { plan, scope, dryRun: true, redeemed: false, couponsAvailable: 2, couponExpiresAt: expiryAt };
      }
      if (mode === "redeem-err") {
        return { plan, scope, dryRun: false, redeemed: false, couponsAvailable: 2, error: "upstream returned 429" };
      }
      return { plan, scope, dryRun: false, redeemed: true, couponsAvailable: 1, couponExpiresAt: expiryAt };
    },
  };

  const prevSnapshot = gatewaySnapshot.value;
  const prevSection = gatewaySection.value;
  const prevBusy = gatewayBusy.value;
  const prevSelection = selectedPlanId.value;
  gatewaySnapshot.value = detailedPlans;
  gatewaySection.value = "plans";
  gatewayBusy.value = false;
  selectedPlanId.value = "";
  clearResetPreview();
  try {
    const initial = GatewayView(callbacks);
    namedButton(initial, "Redeem quota reset · fiveHour")?.props?.onClick?.({} as MouseEvent);
    await Promise.resolve();
    expect(resetPreview.value?.result?.couponsAvailable).toBe(2);
    expect(resetPreview.value?.result?.couponExpiresAt).toBe(expiryAt);
    const previewTree = GatewayView(callbacks);
    expect(disabled(namedButton(previewTree, "Confirm redemption"))).toBe(false);

    namedButton(previewTree, "Confirm redemption")?.props?.onClick?.({} as MouseEvent);
    await Promise.resolve();
    expect(resetPreview.value).toBeNull();
    expect(calls).toEqual([
      { plan: "alpha", scope: "fiveHour", dryRun: true },
      { plan: "alpha", scope: "fiveHour", dryRun: false },
    ]);

    mode = "dry-err";
    namedButton(GatewayView(callbacks), "Redeem quota reset · fiveHour")?.props?.onClick?.({} as MouseEvent);
    await Promise.resolve();
    const dryErrTree = GatewayView(callbacks);
    expect(collectText(dryErrTree)).toContain("safeguard blocked redemption");
    expect(disabled(namedButton(dryErrTree, "Confirm redemption"))).toBe(true);
    namedButton(dryErrTree, "Cancel")?.props?.onClick?.({} as MouseEvent);
    expect(resetPreview.value).toBeNull();

    mode = "ok";
    namedButton(GatewayView(callbacks), "Redeem quota reset · fiveHour")?.props?.onClick?.({} as MouseEvent);
    await Promise.resolve();
    mode = "redeem-err";
    namedButton(GatewayView(callbacks), "Confirm redemption")?.props?.onClick?.({} as MouseEvent);
    await Promise.resolve();
    const redeemErrTree = GatewayView(callbacks);
    expect(resetPreview.value).not.toBeNull();
    expect(collectText(redeemErrTree)).toContain("upstream returned 429");
  } finally {
    gatewaySnapshot.value = prevSnapshot;
    gatewaySection.value = prevSection;
    gatewayBusy.value = prevBusy;
    selectedPlanId.value = prevSelection;
    clearResetPreview();
  }
});

test("Gateway Plans ignores stale dry-run preview responses after Cancel, scope switch, or plan switch", async () => {
  type Deferred = {
    resolve: (value: { plan: string; scope: string; dryRun: boolean; redeemed: boolean; couponsAvailable: number; couponExpiresAt?: string }) => void;
    reject: (reason: unknown) => void;
  };
  const pending: Deferred[] = [];
  const callbacks = makeCallbacks({
    onResetQuota: () => new Promise((resolve, reject) => {
      pending.push({ resolve, reject });
    }),
  });
  const fiveHourExpiry = "2099-05-01T10:00:00Z";
  const weeklyExpiry = "2099-06-01T10:00:00Z";
  const prevSnapshot = gatewaySnapshot.value;
  const prevSection = gatewaySection.value;
  const prevBusy = gatewayBusy.value;
  const prevSelection = selectedPlanId.value;
  gatewaySnapshot.value = detailedPlans;
  gatewaySection.value = "plans";
  gatewayBusy.value = false;
  selectedPlanId.value = "";
  clearResetPreview();
  try {
    namedButton(GatewayView(callbacks), "Redeem quota reset · fiveHour")?.props?.onClick?.({} as MouseEvent);
    expect(resetPreview.value?.loading).toBe(true);
    namedButton(GatewayView(callbacks), "Cancel")?.props?.onClick?.({} as MouseEvent);
    expect(resetPreview.value).toBeNull();
    pending[0]?.resolve({
      plan: "alpha", scope: "fiveHour", dryRun: true, redeemed: false, couponsAvailable: 2, couponExpiresAt: fiveHourExpiry,
    });
    await Promise.resolve();
    expect(resetPreview.value).toBeNull();

    namedButton(GatewayView(callbacks), "Redeem quota reset · fiveHour")?.props?.onClick?.({} as MouseEvent);
    namedButton(GatewayView(callbacks), "Cancel")?.props?.onClick?.({} as MouseEvent);
    pending[1]?.reject(new Error("late failure"));
    await Promise.resolve();
    expect(resetPreview.value).toBeNull();

    namedButton(GatewayView(callbacks), "Redeem quota reset · fiveHour")?.props?.onClick?.({} as MouseEvent);
    namedButton(GatewayView(callbacks), "Redeem quota reset · weekly")?.props?.onClick?.({} as MouseEvent);
    pending[3]?.resolve({
      plan: "alpha", scope: "weekly", dryRun: true, redeemed: false, couponsAvailable: 1, couponExpiresAt: weeklyExpiry,
    });
    await Promise.resolve();
    expect(resetPreview.value?.scope).toBe("weekly");
    pending[2]?.resolve({
      plan: "alpha", scope: "fiveHour", dryRun: true, redeemed: false, couponsAvailable: 2, couponExpiresAt: fiveHourExpiry,
    });
    await Promise.resolve();
    expect(resetPreview.value?.scope).toBe("weekly");
    expect(resetPreview.value?.result?.couponExpiresAt).toBe(weeklyExpiry);

    namedButton(GatewayView(callbacks), "Redeem quota reset · fiveHour")?.props?.onClick?.({} as MouseEvent);
    planRows(GatewayView(callbacks))[1]?.props?.onClick?.({} as MouseEvent);
    expect(resetPreview.value).toBeNull();
    pending[4]?.resolve({
      plan: "alpha", scope: "fiveHour", dryRun: true, redeemed: false, couponsAvailable: 2, couponExpiresAt: fiveHourExpiry,
    });
    await Promise.resolve();
    expect(resetPreview.value).toBeNull();
  } finally {
    gatewaySnapshot.value = prevSnapshot;
    gatewaySection.value = prevSection;
    gatewayBusy.value = prevBusy;
    selectedPlanId.value = prevSelection;
    clearResetPreview();
  }
});

test("Gateway Plans distinguishes missing remote quota snapshot from 0 remaining coupons", () => {
  const snapshot: GatewaySnapshot = {
    ...fresh,
    plans: [
      {
        id: "unfetched", name: "Unfetched Plan", state: "ready",
        quotaWindows: [], quotaFreshness: "unknown",
        supportsReset: true, supportedResetScopes: ["fiveHour"], resetsRemaining: 0,
      },
      {
        id: "zero", name: "Zero Plan", state: "ready",
        quotaWindows: [], quotaFreshness: "fresh",
        supportsReset: true, supportedResetScopes: ["fiveHour"], resets: [], resetsRemaining: 0,
      },
    ],
  };

  withGatewayState(snapshot, () => {
    const unfetchedHtml = renderer.renderToHtml(GatewayView(makeCallbacks()));
    expect(unfetchedHtml).toContain('data-reset-state="unavailable"');
    expect(unfetchedHtml).not.toContain('data-reset-state="empty"');

    selectedPlanId.value = "zero";
    const zeroHtml = renderer.renderToHtml(GatewayView(makeCallbacks()));
    expect(zeroHtml).toContain('data-reset-state="empty"');
    expect(zeroHtml).not.toContain('data-reset-state="unavailable"');
  });
});

test("usage trend math prevents overshoot, validates payloads, and computes honest deltas", () => {
  const pts = [
    { x: 0, y: 180 }, { x: 50, y: 180 }, { x: 100, y: 20 }, { x: 150, y: 180 },
    { x: 200, y: 180 }, { x: 250, y: 60 }, { x: 300, y: 60 }, { x: 350, y: 140 },
  ];
  const path = buildMonotonePath(pts);
  const segments = [...path.matchAll(/C\s*([\d.-]+)\s+([\d.-]+),\s*([\d.-]+)\s+([\d.-]+),\s*([\d.-]+)\s+([\d.-]+)/g)];
  expect(segments.length).toBe(pts.length - 1);
  for (let i = 0; i < segments.length; i += 1) {
    const p0 = pts[i];
    const p1 = pts[i + 1];
    const [, c1xs, c1ys, c2xs, c2ys, x1s, y1s] = segments[i];
    expect(Number(c1xs)).toBeGreaterThanOrEqual(p0.x);
    expect(Number(c2xs)).toBeLessThanOrEqual(p1.x);
    expect(Number(x1s)).toBeCloseTo(p1.x, 2);
    const minY = Math.min(p0.y, p1.y);
    const maxY = Math.max(p0.y, p1.y);
    for (let s = 0; s <= 20; s += 1) {
      const t = s / 20;
      const u = 1 - t;
      const y = u * u * u * p0.y + 3 * u * u * t * Number(c1ys) + 3 * u * t * t * Number(c2ys) + t * t * t * Number(y1s);
      expect(y).toBeGreaterThanOrEqual(minY - 0.01);
      expect(y).toBeLessThanOrEqual(maxY + 0.01);
    }
  }
  expect(buildMonotonePath([])).toBe("");
  expect(buildMonotonePath([{ x: 10, y: 20 }])).toBe("M 10 20");
  expect(buildMonotonePath([{ x: 0, y: 10 }, { x: 100, y: 40 }])).toBe("M 0 10 L 100 40");

  expect(validateUsageTrend(undefined)).toBeNull();
  expect(validateUsageTrend({ startMs: 0, stepMs: 0, current: [{ requests: 1, errors: 0, totalTokens: 10, retries: 0 }] })).toBeNull();
  expect(validateUsageTrend({ startMs: Number.NaN, stepMs: 60_000, current: [{ requests: 1, errors: 0, totalTokens: 10, retries: 0 }] })).toBeNull();
  expect(validateUsageTrend({ startMs: 0, stepMs: 60_000, current: [] })).toBeNull();
  const mismatchedPrev = validateUsageTrend({
    startMs: 1_000,
    stepMs: 60_000,
    current: [
      { requests: 5, errors: 0, totalTokens: 100, retries: 0 },
      { requests: -2, errors: Number.NaN, totalTokens: 50, retries: 1 },
    ],
    previous: [{ requests: 3, errors: 0, totalTokens: 60, retries: 0 }],
  });
  expect(mismatchedPrev?.previous).toBeUndefined();
  expect(mismatchedPrev?.current[1]).toEqual({ requests: 0, errors: 0, totalTokens: 50, retries: 1 });

  expect(computeTrendDelta(100, 0, false)).toEqual({ kind: "none", ratio: null, label: "" });
  expect(computeTrendDelta(100, 0, true)).toEqual({ kind: "new", ratio: null, label: "New vs prior" });
  expect(computeTrendDelta(0, 0, true)).toEqual({ kind: "percent", ratio: 0, label: "0% vs prior" });
  expect(computeTrendDelta(120, 100, true).label).toBe("+20% vs prior");
  expect(computeTrendDelta(75, 100, true).label).toBe("−25% vs prior");
  expect(niceChartCeiling(0)).toBe(1);
  expect(niceChartCeiling(37)).toBe(40);
  expect(niceChartCeiling(1240)).toBe(1500);
});

test("Gateway Overview renders interactive usage trend, metric toggle, keyboard inspection, and truthful fallbacks", () => {
  const prevSnapshot = gatewaySnapshot.value;
  const prevSection = gatewaySection.value;
  const prevWindow = usageWindow.value;
  const prevMetric = trendMetric.value;
  const prevIndex = activeTrendIndex.value;
  const prevBusy = gatewayBusy.value;

  const trend = {
    startMs: Date.UTC(2026, 11, 23, 12, 0, 0),
    stepMs: 30 * 60_000,
    current: [
      { requests: 10, errors: 0, totalTokens: 1000, retries: 0 },
      { requests: 25, errors: 1, totalTokens: 2800, retries: 2 },
      { requests: 15, errors: 0, totalTokens: 1200, retries: 0 },
    ],
    previous: [
      { requests: 8, errors: 0, totalTokens: 900, retries: 0 },
      { requests: 20, errors: 0, totalTokens: 2100, retries: 1 },
      { requests: 12, errors: 0, totalTokens: 1000, retries: 0 },
    ],
  };

  gatewaySection.value = "overview";
  usageWindow.value = "24h";
  gatewayBusy.value = false;
  setTrendMetric("requests");
  resetTrendInspection();

  try {
    gatewaySnapshot.value = {
      ...fresh,
      usage: {
        window: "24h",
        buckets: [],
        totals: { plan: "", model: "", requests: 50, errors: 1, retries: 2, inputTokens: 4000, outputTokens: 1000, totalTokens: 5000, cacheHitRatio: 0.3 },
        trend,
      },
      usageFreshness: "fresh",
    };

    const refreshes: string[] = [];
    const callbacks = makeCallbacks({ onRefresh: async () => { refreshes.push(usageWindow.value); } });
    const tree = GatewayView(callbacks);
    const html = renderer.renderToHtml(tree);

    expect(html).toContain('class="gw-trend-line-curr"');
    expect(html).toContain("+25% vs prior");

    const slider = findNodes(tree, n => n.props?.role === "slider")[0];
    expect(slider).toBeTruthy();
    const onKeyDown = slider.props?.onKeyDown as (event: KeyboardEvent) => void;
    const preventDefault = () => {};
    onKeyDown({ key: "ArrowRight", preventDefault } as KeyboardEvent);
    expect(activeTrendIndex.value).toBe(0);
    onKeyDown({ key: "ArrowRight", preventDefault } as KeyboardEvent);
    expect(activeTrendIndex.value).toBe(1);
    const inspectedText = collectText(GatewayView(callbacks));
    expect(inspectedText).toContain("25 req");
    expect(inspectedText).toContain("prev 20 req");
    expect(inspectedText).toContain("1 err");
    expect(inspectedText).toContain("2 retries");
    onKeyDown({ key: "End", preventDefault } as KeyboardEvent);
    expect(activeTrendIndex.value).toBe(2);
    onKeyDown({ key: "Home", preventDefault } as KeyboardEvent);
    expect(activeTrendIndex.value).toBe(0);
    onKeyDown({ key: "Escape", preventDefault } as KeyboardEvent);
    expect(activeTrendIndex.value).toBeNull();

    const tokensBtn = findNodes(GatewayView(callbacks), n => n.type === "button" && collectText(n).trim() === "Tokens")[0];
    tokensBtn?.props?.onClick?.({} as MouseEvent);
    expect(trendMetric.value).toBe("totalTokens");
    const tokensText = collectText(GatewayView(callbacks));
    expect(tokensText).toContain("5,000");
    expect(tokensText).toContain("tok");

    const sevenDayBtn = findNodes(GatewayView(callbacks), n => n.type === "button" && collectText(n).trim() === "7d")[0];
    sevenDayBtn?.props?.onClick?.({} as MouseEvent);
    expect(usageWindow.value).toBe("7d");
    expect(refreshes).toEqual(["7d"]);
    const transitionText = collectText(GatewayView(callbacks));
    expect(transitionText).toMatch(/24h.*7d/);

    usageWindow.value = "24h";
    setTrendMetric("requests");
    gatewaySnapshot.value = {
      ...gatewaySnapshot.value,
      usage: { ...gatewaySnapshot.value.usage, trend: { startMs: trend.startMs, stepMs: trend.stepMs, current: trend.current } },
    };
    const noPrevHtml = renderer.renderToHtml(GatewayView(callbacks));
    expect(noPrevHtml).not.toContain('class="gw-trend-line-prev"');

    gatewaySnapshot.value = {
      ...gatewaySnapshot.value,
      usage: { ...gatewaySnapshot.value.usage, trend: undefined },
    };
    const oldDaemonHtml = renderer.renderToHtml(GatewayView(callbacks));
    expect(oldDaemonHtml).toContain("50");
    expect(oldDaemonHtml).not.toContain('class="gw-trend-line-curr"');

    gatewaySnapshot.value = {
      ...gatewaySnapshot.value,
      usage: { ...gatewaySnapshot.value.usage, trend: { startMs: trend.startMs, stepMs: trend.stepMs, current: [] } },
    };
    const emptyTrendHtml = renderer.renderToHtml(GatewayView(callbacks));
    expect(emptyTrendHtml).not.toContain('class="gw-trend-line-curr"');

    gatewaySnapshot.value = {
      ...gatewaySnapshot.value,
      usage: {
        ...gatewaySnapshot.value.usage,
        trend: {
          startMs: trend.startMs,
          stepMs: trend.stepMs,
          current: [
            { requests: 0, errors: 0, totalTokens: 0, retries: 0 },
            { requests: 0, errors: 0, totalTokens: 0, retries: 0 },
          ],
        },
      },
    };
    const zeroHtml = renderer.renderToHtml(GatewayView(callbacks));
    expect(zeroHtml).not.toContain('class="gw-trend-area"');
    expect(zeroHtml).not.toContain('class="gw-trend-endpoint-glow"');
  } finally {
    gatewaySnapshot.value = prevSnapshot;
    gatewaySection.value = prevSection;
    usageWindow.value = prevWindow;
    trendMetric.value = prevMetric;
    activeTrendIndex.value = prevIndex;
    gatewayBusy.value = prevBusy;
  }
});

test("Gateway Overview prioritizes attention plans and folds long lists", () => {
  const prevSnapshot = gatewaySnapshot.value;
  const prevSection = gatewaySection.value;
  const prevSelected = selectedPlanId.value;
  gatewaySection.value = "overview";
  const healthy = (i: number) => ({
    id: `ok-${i}`, name: `Healthy ${i}`, state: "ready" as const,
    quotaWindows: [], quotaFreshness: "fresh" as const,
  });
  gatewaySnapshot.value = {
    ...fresh,
    status: { enabled: true, listenAddr: ":23881", planCount: 8, healthyPlans: 6, routeCount: 6 },
    plans: [
      healthy(1), healthy(2), healthy(3), healthy(4), healthy(5), healthy(6),
      { id: "cool", name: "Cooling Plan", state: "cooling", quotaWindows: [], quotaFreshness: "fresh" },
      { id: "down", name: "Unhealthy Plan", state: "unhealthy", quotaWindows: [], quotaFreshness: "fresh" },
    ],
    routes: Array.from({ length: 6 }, (_, i) => ({
      id: `r-${i}`, name: `route-${i}`, family: "anthropic", priority: i * 10,
      enabled: i > 1, targets: [], fallback: false,
    })),
  };

  try {
    const html = renderer.renderToHtml(GatewayView(makeCallbacks()));
    expect(html.indexOf("Unhealthy Plan")).toBeGreaterThan(-1);
    expect(html.indexOf("Unhealthy Plan")).toBeLessThan(html.indexOf("Cooling Plan"));
    expect(html.indexOf("Cooling Plan")).toBeLessThan(html.indexOf("Healthy 1"));
    expect(html.indexOf("route-2")).toBeLessThan(html.indexOf("route-3"));
    expect(html).not.toContain("route-0");
  } finally {
    gatewaySnapshot.value = prevSnapshot;
    gatewaySection.value = prevSection;
    selectedPlanId.value = prevSelected;
  }
});

test("Gateway Plans renders billing summary, balances, window notes, USD budgets, and quotaCredential", () => {
  withGatewayState({
    ...fresh,
    plans: [
      { id: "legacy", name: "legacy", state: "ready", quotaWindows: [], quotaFreshness: "unknown" },
      {
        id: "pass", name: "pass", state: "ready",
        description: "One-month coding pass",
        billingSummary: "Token pass · One-time · Expiring",
        billing: { kind: "token-pass", cycle: "one-time", allowance: "expiring", expiresAt: "2099-01-01T00:00:00Z" },
        quotaWindows: [], quotaFreshness: "unknown",
      },
    ],
  }, () => {
    const view = GatewayView(makeCallbacks());
    expect(collectText(view)).toContain("Billing: Unspecified");
    planRows(view).find(n => collectText(n).includes("pass"))?.props?.onClick?.({} as MouseEvent);
    const selectedHtml = renderer.renderToHtml(GatewayView(makeCallbacks()));
    expect(selectedHtml).toContain("One-month coding pass");
    expect(selectedHtml).toContain("Token pass · One-time · Expiring");
    expect(selectedHtml).toContain("Expires");
  });

  withGatewayState({
    ...fresh,
    plans: [
      {
        id: "deepseek", name: "deepseek", provider: "deepseek", state: "ready" as const,
        quotaBalance: "CNY 40.21", quotaWindows: [], quotaFreshness: "fresh" as const,
      },
      {
        id: "vercel", name: "vercel", provider: "vercel", state: "ready" as const,
        quotaBalance: "$0.00",
        quotaWindows: [{
          name: "Token Pass", remainingRatio: 0.781, state: "ok" as const,
          note: "$117.11 of $150.00 remaining", source: "provider",
        }],
        quotaFreshness: "fresh" as const,
      },
      {
        id: "openai", name: "openai", provider: "openai", state: "ready" as const,
        quotaCredential: "openai_admin_key",
        quotaWindows: [{
          name: "Monthly", remainingRatio: 0, state: "critical" as const,
          usedUsd: 100.46, maxUsd: 100, source: "ledger",
        }],
        quotaFreshness: "unknown" as const,
      },
    ],
  }, () => {
    selectedPlanId.value = "deepseek";
    const dsHtml = renderer.renderToHtml(GatewayView(makeCallbacks()));
    expect(dsHtml).toContain("Balance · CNY 40.21");
    expect(dsHtml).toContain("$117.11 of $150.00 remaining");
    expect(dsHtml).toContain("$100.46 / $100.00");

    selectedPlanId.value = "openai";
    const oaHtml = renderer.renderToHtml(GatewayView(makeCallbacks()));
    expect(oaHtml).toContain("openai_admin_key");
  });
});
