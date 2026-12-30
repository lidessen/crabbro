import { Table, type TableProps } from "meowtail/components";
import { componentContent, snapshotVNode } from "./component-content";
import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { createRuntime, type ReadableSignal, type VNode } from "meowjsx";
import { createWebRenderer } from "meowjsx/web";
import { Icon } from "../src/blocks/workbench-icons";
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

test("gateway fragment links open specific sections and Settings", () => {
  expect(parseView("#gateway")).toEqual({ view: "gateway", section: "overview" });
  for (const section of ["plans", "routes", "usage"]) {
    expect(parseView(`#gateway/${section}`)).toEqual({ view: "gateway", section });
  }
  expect(parseView("#gateway/credentials")).toEqual({ view: "settings" });
  expect(parseView("#offload")).toEqual({ view: "offload" });
  expect(parseView("#gateway/missing")).toEqual({ view: "requests" });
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

test("empty answers distinguish unknown, stale, off and fresh reads with accurate grammar", () => {
  expect(emptyAnswer("Plans", "unknown", true)).toBe("Plans are unavailable until crabbrod answers.");
  expect(emptyAnswer("Routes", "unknown", true)).toBe("Routes are unavailable until crabbrod answers.");
  expect(emptyAnswer("Targets for this route", "unknown", true)).toBe("Targets for this route are unavailable until crabbrod answers.");
  expect(emptyAnswer("Credentials", "unknown", false)).toBe("Credentials are unavailable until crabbrod answers.");
  expect(emptyAnswer("Usage buckets", "unknown", false)).toBe("Usage buckets are unavailable until crabbrod answers.");
  expect(emptyAnswer("Gateway status", "unknown", false)).toBe("Gateway status is unavailable until crabbrod answers.");
  expect(emptyAnswer("Usage", "unknown", false)).toBe("Usage is unavailable until crabbrod answers.");
  expect(emptyAnswer("Plans", "stale", true)).toContain("last successful answer");
  expect(emptyAnswer("Plans", "fresh", true)).toContain("gateway is off");
  expect(emptyAnswer("Plans", "fresh", false, "~/.crabbro/gateway/plans/")).toContain("Check ~/.crabbro/gateway/plans/");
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
    const html = createWebRenderer(createRuntime()).renderToHtml(OffloadView());
    const policies = html.split("<article").slice(1).map(part => part.split("</article>")[0]);
    const policy = (name: string) => policies.find(part => part.includes(`>${name}</h2>`))!;
    const plan = policy("Plan rule");
    expect(plan).toContain(">Enabled · Managed by plan<");
    expect(plan).not.toContain("<button");

    for (const [name, state, action] of [
      ["File rule", "Disabled", "Enable rule"],
      ["Legacy rule", "Enabled", "Disable rule"],
    ]) {
      const row = policy(name);
      expect(row).toContain(`>${state}<`);
      expect(row).not.toContain("Managed by plan");
      expect(row).toContain("#pearl-ico-switch");
      expect(row).toContain(`>${action}</button>`);
      expect(row).not.toContain("disabled");
    }
  } finally {
    snapshot.value = previous;
  }
});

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

test("Gateway plans view renders billing summary and honest Unspecified fallback", () => {
  const previousSnapshot = gatewaySnapshot.value;
  const previousSection = gatewaySection.value;
  const previousSelection = selectedPlanId.value;
  selectedPlanId.value = "";
  gatewaySection.value = "plans";
  gatewaySnapshot.value = {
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
  };
  try {
    const view = GatewayView(makeCallbacks());
    const text = collectText(view);
    expect(text).toContain("Billing: Unspecified");
    const passRow = findNodes(view, n => n.type === "button" &&
      String(n.props?.class ?? "").includes("gw-plan-row") &&
      collectText(n).includes("pass"))[0];
    passRow?.props?.onClick?.({} as MouseEvent);
    const selectedText = collectText(view);
    expect(selectedText).toContain("One-month coding pass");
    expect(selectedText).toContain("Token pass · One-time · Expiring");
    expect(selectedText).toContain("Expires");
  } finally {
    gatewaySnapshot.value = previousSnapshot;
    gatewaySection.value = previousSection;
    selectedPlanId.value = previousSelection;
  }
});

test("Gateway shell renders compact secondary nav with Refresh and no duplicate toolbar h2", () => {
  const previousSnapshot = gatewaySnapshot.value;
  const previousSection = gatewaySection.value;
  const previousLoading = gatewayLoading.value;
  const selected: GatewaySection[] = [];
  let refreshes = 0;

  gatewaySection.value = "overview";
  gatewayLoading.value = false;
  gatewaySnapshot.value = fresh;

  try {
    const callbacks: GatewayCallbacks = makeCallbacks({
      onSelect: section => { selected.push(section); },
      onRefresh: async () => { refreshes += 1; },
    });
    const tree = GatewayView(callbacks);
    const html = renderer.renderToHtml(tree);

    expect(html).toContain('aria-label="Gateway sections"');
    expect(html).toContain('href="#gateway/overview" class="gw-tab is-active" aria-current="page"');
    expect(html).toContain("Refresh");
    expect(html).not.toContain("gateway-toolbar");

    const navLinks = findNodes(tree, n => n.type === "a");
    expect(navLinks).toHaveLength(4);
    const routesLink = navLinks.find(n => n.props?.href === "#gateway/routes");
    routesLink?.props?.onClick?.({ preventDefault() {} } as MouseEvent);
    expect(selected).toEqual(["routes"]);

    const refreshBtn = findNodes(tree, n => n.type === "button" && collectText(n).includes("Refresh"))[0];
    expect(refreshBtn?.props?.disabled).toBe(false);
    refreshBtn?.props?.onClick?.({} as MouseEvent);
    expect(refreshes).toBe(1);
  } finally {
    gatewaySnapshot.value = previousSnapshot;
    gatewaySection.value = previousSection;
    gatewayLoading.value = previousLoading;
  }
});

test("Gateway Overview displays serving status, real metrics, attention cues, and subpage jumps", () => {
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
        id: "main",
        name: "Main Plan",
        state: "ready",
        quotaWindows: [{ name: "5h", remainingRatio: 0.72, state: "ok", source: "header" }],
        quotaFreshness: "fresh",
      },
      {
        id: "backup",
        name: "Backup Plan",
        state: "cooling",
        quotaWindows: [],
        quotaFreshness: "stale",
        lastQuotaError: "429 rate limited",
      },
    ],
    plansFreshness: "fresh",
    routes: [
      {
        id: "coding",
        name: "coding-main",
        family: "anthropic",
        priority: 10,
        enabled: true,
        targets: [
          { plan: "main", model: "claude-sonnet", priority: 1, enabled: true },
          { plan: "backup", model: "claude-sonnet", priority: 2, enabled: false },
        ],
        fallback: true,
      },
      {
        id: "fast",
        name: "fast-tier",
        family: "",
        priority: 20,
        enabled: false,
        targets: null,
        fallback: false,
      },
    ],
    routesFreshness: "fresh",
    usage: {
      window: "24h",
      buckets: [],
      totals: {
        plan: "",
        model: "",
        requests: 128,
        retries: 3,
        errors: 2,
        inputTokens: 15000,
        outputTokens: 4500,
        totalTokens: 19500,
        cacheHitRatio: 0.42,
      },
    },
    usageFreshness: "fresh",
  };

  try {
    const callbacks: GatewayCallbacks = makeCallbacks({
      onSelect: section => { selected.push(section); },
      onAction: async (kind, payload) => { actions.push({ kind, payload }); },
    });
    const tree = GatewayView(callbacks);
    const text = collectText(tree);

    expect(text).toContain("Serving");
    expect(text).toContain("127.0.0.1:23881");
    expect(text).toContain("1 of 2 plans healthy · 2 routes");
    expect(text).toContain("1 plan needs attention");

    // Metrics strip uses real production fields
    expect(text).toContain("Requests");
    expect(text).toContain("128");
    expect(text).toContain("Retries");
    expect(text).toContain("3");
    expect(text).toContain("Errors");
    expect(text).toContain("2");
    expect(text).toContain("Tokens");
    expect(text).toContain("19,500");
    expect(text).toContain("Cache hit rate");
    expect(text).toContain("42%");

    // Plan Health & Routes overview rows
    expect(text).toContain("Plan Health");
    expect(text).toContain("Main Plan");
    expect(text).toContain("5h · 72% remaining");
    expect(text).toContain("Backup Plan");
    expect(text).toContain("429 rate limited");
    expect(text).toContain("coding-main");
    expect(text).toContain("anthropic · Priority 10 · 1/2 targets · Fallback");
    expect(text).toContain("fast-tier");
    expect(text).toContain("Any family · Priority 20 · 0 targets");

    // Actions & subpage jumps
    const buttons = findNodes(tree, n => n.type === "button");
    const stopBtn = buttons.find(b => collectText(b).includes("Stop gateway"));
    const reloadBtn = buttons.find(b => collectText(b).includes("Reload configuration"));
    expect(stopBtn?.props?.disabled).toBe(false);
    expect(reloadBtn?.props?.disabled).toBe(false);
    stopBtn?.props?.onClick?.({} as MouseEvent);
    reloadBtn?.props?.onClick?.({} as MouseEvent);
    expect(actions).toEqual([
      { kind: "stop", payload: undefined },
      { kind: "reload", payload: undefined },
    ]);

    const jumpPlans = buttons.find(b => collectText(b).trim() === "Plans & Quotas");
    const jumpRoutes = buttons.find(b => collectText(b).trim() === "Routes");
    const jumpUsage = buttons.find(b => collectText(b).trim() === "View usage");
    jumpPlans?.props?.onClick?.({} as MouseEvent);
    jumpRoutes?.props?.onClick?.({} as MouseEvent);
    jumpUsage?.props?.onClick?.({} as MouseEvent);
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
    const callbacks: GatewayCallbacks = makeCallbacks();

    // Unknown status
    gatewaySnapshot.value = {
      ...fresh,
      status: { enabled: false, planCount: 0, healthyPlans: 0, routeCount: 0 },
      statusFreshness: "unknown",
      plans: [],
      plansFreshness: "unknown",
      routes: [],
      routesFreshness: "unknown",
      usage: { window: "", buckets: [], totals: fresh.usage.totals },
      usageFreshness: "unknown",
    };
    const unknownTree = GatewayView(callbacks);
    expect(collectText(unknownTree)).toContain("Gateway status unknown");
    const unknownBtns = findNodes(unknownTree, n => n.type === "button");
    expect(unknownBtns.find(b => collectText(b).includes("Start gateway"))?.props?.disabled).toBe(true);
    expect(unknownBtns.find(b => collectText(b).includes("Reload configuration"))?.props?.disabled).toBe(true);

    // Gateway off + fresh
    gatewaySnapshot.value = {
      ...fresh,
      status: { enabled: false, listenAddr: ":23881", planCount: 0, healthyPlans: 0, routeCount: 0 },
      statusFreshness: "fresh",
      plans: [],
      routes: [],
      usage: { window: "", buckets: [], totals: fresh.usage.totals },
    };
    const offTree = GatewayView(callbacks);
    const offText = collectText(offTree);
    expect(offText).toContain("Disabled");
    expect(offText).toContain("The gateway is off.");
    const offBtns = findNodes(offTree, n => n.type === "button");
    expect(offBtns.find(b => collectText(b).includes("Start gateway"))?.props?.disabled).toBe(false);
    expect(offBtns.find(b => collectText(b).includes("Reload configuration"))?.props?.disabled).toBe(true);
  } finally {
    gatewaySnapshot.value = previousSnapshot;
    gatewaySection.value = previousSection;
    gatewayBusy.value = previousBusy;
  }
});

test("gateway.css scopes all selectors under #cb-pearl and uses only allowed tokens", () => {
  const css = readFileSync(new URL("../src/blocks/gateway.css", import.meta.url), "utf8");
  const stripped = css.replace(/\/\*[\s\S]*?\*\//g, "");
  const headers = [...stripped.matchAll(/([^{}]+)\{/g)]
    .map(m => m[1].trim())
    .filter(h => !h.startsWith("@media"));

  expect(headers.length).toBeGreaterThan(10);
  for (const header of headers) {
    for (const selector of header.split(",").map(s => s.trim()).filter(Boolean)) {
      expect(selector.startsWith("#cb-pearl")).toBe(true);
    }
  }
  const allowedVars = new Set([
    "--ink", "--muted", "--soft", "--surface", "--lift", "--sel",
    "--line", "--aqua", "--bad", "--edge", "--font", "--mono",
    "--glass-quiet", "--highlight", "--shadow-rest", "--shadow-active",
    "--accent-soft", "--ink-disabled", "--focus", "--mark",
  ]);
  for (const [, name] of stripped.matchAll(/var\((--[a-z0-9-]+)\)/g)) {
    expect(allowedVars.has(name)).toBe(true);
  }
  expect(stripped.replace(/#cb-pearl/g, "")).not.toMatch(/#[0-9a-fA-F]{3,8}\b|rgb\(|rgba\(|hsl\(|light-dark\(/);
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

function planRows(tree: unknown): VNode[] {
  return findNodes(tree, n => n.type === "button" && String(n.props?.class ?? "").includes("gw-plan-row"));
}

function namedButton(tree: unknown, label: string): VNode | undefined {
  return findNodes(tree, n => n.type === "button" && collectText(n).trim() === label)[0];
}

test("Gateway Plans master-detail shows quota windows, reset timestamps, billing, key status, and guarded actions", () => {
  withGatewayState(detailedPlans, () => {
    const actions: { kind: string; payload: unknown }[] = [];
    const resetCalls: { plan: string; scope: string; dryRun: boolean }[] = [];
    const callbacks: GatewayCallbacks = makeCallbacks({
      onAction: async (kind, payload) => { actions.push({ kind, payload }); },
      onResetQuota: async (plan, scope, dryRun) => {
        resetCalls.push({ plan, scope, dryRun });
        return { plan, scope, dryRun, redeemed: false, couponsAvailable: 2 };
      },
    });
    const tree = GatewayView(callbacks);
    const html = renderer.renderToHtml(tree);
    const text = collectText(tree);

    expect(html).toContain('class="gw-plans"');
    expect(html).toContain('class="gw-plans-list"');
    expect(html).toContain('class="gw-plans-detail"');
    const rows = planRows(tree);
    expect(rows).toHaveLength(2);
    expect(rows[0]?.props?.["aria-pressed"]).toBe("true");
    expect(rows[1]?.props?.["aria-pressed"]).toBe("false");

    // Compact left list renders concentric dual rings for 5h (outer) + Weekly (inner).
    const alphaRowText = collectText(rows[0]);
    expect(alphaRowText).toContain("5h");
    expect(alphaRowText).toContain("72%");
    expect(alphaRowText).toContain("outer");
    expect(alphaRowText).toContain("Weekly");
    expect(alphaRowText).toContain("11%");
    expect(alphaRowText).toContain("inner");
    expect(collectText(rows[1])).toContain("Exhausted");

    // Selected detail pane answers which plan is usable and when quota recovers.
    expect(text).toContain("Alpha Plan");
    expect(text).toContain("Primary capacity");
    expect(text).toContain("Ready");
    expect(text).toContain("5h rolling");
    expect(text).toContain("provider");
    expect(text).toContain("72% remaining");
    expect(text).toContain("11% remaining");
    expect(text).toContain(`Resets ${detailedResetLabel}`);
    expect(text).toContain("Billing: Subscription · Monthly");
    expect(text).toContain(`Expires ${detailedExpiryLabel}`);
    expect(text).toContain("key_alpha · Ready");
    expect(text).toContain("Disable key");
    expect(text).toContain("Reset key cooldown");
    expect(text).toContain("Reset plan cooldown");
    expect(text).toContain("Redeem quota reset · fiveHour");
    expect(text).toContain("Redeem quota reset · weekly");
    expect(text).toContain("Reset coupons remaining: 3 · fiveHour: 2 · weekly: 1");
    expect(text).toContain(`Soonest coupon expiry: ${detailedExpiryLabel}`);
    expect(findNodes(tree, n => n.type === "button" && collectText(n).trim() === "Redeem quota reset · fiveHour"))
      .toHaveLength(1);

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
    expect(html).toContain('class="gw-quota-track is-unknown"');
    expect(html).toContain('class="gw-quota-track is-bad"');
    expect(html).toContain(">Unknown<");
    expect(html).toContain(">Exhausted<");

    const rows = planRows(GatewayView(makeCallbacks()));
    expect(collectText(rows[0])).toContain("Used up · Exhausted");
    expect(collectText(rows[1])).toContain("Unknown");
    expect(collectText(rows[1])).toContain("Provider quota is stale");

    // Stale quota with a literal 0 ratio is still Unknown, never Exhausted.
    rows[1]?.props?.onClick?.({} as MouseEvent);
    const staleHtml = renderer.renderToHtml(GatewayView(makeCallbacks()));
    expect(staleHtml).toContain('data-state="unknown"');
    expect(staleHtml).toContain('class="gw-quota-track is-unknown"');
    expect(staleHtml).toContain("Provider quota is stale");
    expect(staleHtml).toContain("Provider quota endpoint returned HTTP 503");
    expect(staleHtml).not.toContain('data-state="exhausted"');
  });
});

test("Gateway Plans keeps the selected plan across refresh, actions, auto-refresh, and Overview jumps", () => {
  withGatewayState(detailedPlans, () => {
    const actions: { kind: string; payload: unknown }[] = [];
    const callbacks: GatewayCallbacks = makeCallbacks({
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

    // Simulate an auto-refresh with updated quotas and busy toggles.
    gatewayBusy.value = true;
    gatewaySnapshot.value = {
      ...detailedPlans,
      plans: detailedPlans.plans?.map(plan => plan.id === "beta"
        ? { ...plan, quotaWindows: [{ name: "Daily", remainingRatio: 0.35, state: "warn", source: "provider" }] }
        : plan),
    };
    gatewayBusy.value = false;
    const refreshed = GatewayView(callbacks);
    expect(selectedPlanId.value).toBe("beta");
    expect(planRows(refreshed)[1]?.props?.["aria-pressed"]).toBe("true");
    expect(collectText(refreshed)).toContain("35% remaining");
    expect(collectText(refreshed)).toContain("Beta Plan");

    // Removing the selected plan falls back to the first remaining plan.
    gatewaySnapshot.value = {
      ...detailedPlans,
      plans: (detailedPlans.plans ?? []).filter(plan => plan.id !== "beta"),
    };
    const removed = GatewayView(callbacks);
    expect(selectedPlanId.value).toBe("beta");
    expect(planRows(removed)[0]?.props?.["aria-pressed"]).toBe("true");
    expect(collectText(removed)).toContain("Alpha Plan");

    // Overview's Plan Health jump still opens the Plans subpage.
    const selected: GatewaySection[] = [];
    gatewaySection.value = "overview";
    const overview = GatewayView({ ...callbacks, onSelect: section => { selected.push(section); } });
    namedButton(overview, "Plans & Quotas")?.props?.onClick?.({} as MouseEvent);
    expect(selected).toEqual(["plans"]);
    selectedPlanId.value = "alpha";
    gatewaySection.value = "plans";
    expect(collectText(GatewayView(callbacks))).toContain("Alpha Plan");
  });
});

test("Gateway Plans disables guarded actions when busy, stale, unknown, or gateway is off", () => {
  const guardedLabels = [
    "Refresh quotas", "Reset plan cooldown", "Disable key", "Reset key cooldown", "Redeem quota reset · fiveHour",
  ];
  const assertDisabled = (tree: unknown) => {
    for (const label of guardedLabels) {
      expect(namedButton(tree, label)?.props?.disabled, label).toBe(true);
    }
  };

  withGatewayState(detailedPlans, () => {
    const callbacks: GatewayCallbacks = makeCallbacks();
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
    expect(namedButton(staleQuota, "Refresh quotas")?.props?.disabled).toBe(false);
    expect(namedButton(staleQuota, "Reset plan cooldown")?.props?.disabled).toBe(false);
    expect(namedButton(staleQuota, "Disable key")?.props?.disabled).toBe(false);
    expect(namedButton(staleQuota, "Redeem quota reset · fiveHour")?.props?.disabled).toBe(true);
  });
});

test("Gateway Plans renders honest empty, offline, stale, and missing-quota-window states", () => {
  const callbacks: GatewayCallbacks = makeCallbacks();
  withGatewayState({
    ...fresh,
    statusFreshness: "unknown",
    status: { enabled: false, planCount: 0, healthyPlans: 0, routeCount: 0 },
    plans: [], plansFreshness: "unknown",
  }, () => {
    const tree = GatewayView(callbacks);
    const html = renderer.renderToHtml(tree);
    const text = collectText(tree);
    expect(text).toContain("Plans are temporarily unavailable.");
    expect(text).toContain("Plans are unavailable until crabbrod answers.");
    expect(text).not.toContain("No plans listed.");
    expect(text).not.toContain("Plans is unavailable");
    expect(html).not.toContain('<span class="gw-pill">0</span>');
    expect(namedButton(tree, "Refresh quotas")?.props?.disabled).toBe(true);
  });

  withGatewayState({ ...fresh, plans: null, plansFreshness: "stale" }, () => {
    const html = renderer.renderToHtml(GatewayView(callbacks));
    const text = collectText(GatewayView(callbacks));
    expect(text).toContain("No plans in the last successful answer.");
    expect(text).toContain("The last successful answer reported no plans.");
    expect(text).toContain("Last successful answer · latest refresh failed");
    expect(text).not.toContain("No plans listed.");
    expect(html).not.toContain('<span class="gw-pill">0</span>');
    expect(namedButton(GatewayView(callbacks), "Refresh quotas")?.props?.disabled).toBe(true);
  });

  withGatewayState({
    ...fresh,
    status: { ...fresh.status, enabled: false },
    plans: [], plansFreshness: "fresh",
  }, () => {
    const text = collectText(GatewayView(callbacks));
    expect(text).toContain("Gateway is off.");
    expect(text).toContain("The gateway is off. Crabbrod returns empty plans in this state.");
    expect(text).not.toContain("No plans listed.");
    expect(namedButton(GatewayView(callbacks), "Refresh quotas")?.props?.disabled).toBe(true);
  });

  withGatewayState({
    ...fresh,
    plans: [], plansFreshness: "fresh",
  }, () => {
    const html = renderer.renderToHtml(GatewayView(callbacks));
    const text = collectText(GatewayView(callbacks));
    expect(html).toContain('<span class="gw-pill">0</span>');
    expect(text).toContain("No plans listed.");
    expect(text).toContain("No plans reported. Check ~/.crabbro/gateway/plans/ for configuration.");
  });

  withGatewayState({
    ...fresh,
    plans: [{ id: "bare", name: "Bare", state: "ready", quotaWindows: [], quotaFreshness: "unknown" }],
  }, () => {
    const html = renderer.renderToHtml(GatewayView(callbacks));
    expect(html).toContain("No quota windows reported.");
    expect(html).toContain("Quota unknown");
    expect(html).toContain(">Unknown<");
    expect(html).toContain("Billing: Unspecified");
    expect(html).not.toContain("% remaining");
  });
});

const detailedRoutes: GatewaySnapshot = {
  ...fresh,
  routes: [
    {
      id: "r-coding",
      name: "coding-main",
      family: "anthropic",
      preset: "quality-cache-quota",
      priority: 10,
      protocols: ["anthropic-messages", "openai-responses"],
      enabled: true,
      fallback: true,
      targets: [
        {
          plan: "anthropic-pro",
          model: "claude-sonnet-4-5",
          endpointProtocol: "anthropic-messages",
          priority: 100,
          whenTier: ["reasoning", "coding"],
          enabled: true,
        },
        {
          plan: "bedrock-us-east",
          model: "us.anthropic.claude-sonnet-4-5-v1",
          endpointProtocol: "bedrock-converse",
          priority: 80,
          whenTier: ["coding", "fallback"],
          enabled: false,
        },
        {
          plan: "vertex-eu",
          model: "claude-sonnet-4-5@20250929",
          priority: 60,
          enabled: true,
        },
      ],
    },
    {
      id: "r-empty",
      name: "empty-route",
      family: "",
      priority: 30,
      enabled: true,
      fallback: false,
      targets: null,
    },
    {
      id: "r-canary",
      name: "experimental-canary",
      family: "anthropic",
      preset: "canary",
      priority: 5,
      protocols: ["anthropic-messages"],
      enabled: false,
      fallback: false,
      targets: [
        {
          plan: "bedrock-us-east",
          model: "us.anthropic.claude-haiku-4-5-v1",
          endpointProtocol: "bedrock-converse",
          priority: 50,
          enabled: false,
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

function routeRows(tree: unknown): VNode[] {
  return findNodes(tree, n => n.type === "button" && String(n.props?.class ?? "").includes("gw-route-row"));
}

function targetSteps(tree: unknown): VNode[] {
  return findNodes(tree, n => n.type === "li" && String(n.props?.class ?? "").includes("gw-route-target"));
}

test("Gateway Routes master-detail shows route facts and step-by-step target chain", () => {
  withRoutesState(detailedRoutes, () => {
    const tree = GatewayView(makeCallbacks());
    const html = renderer.renderToHtml(tree);
    const rows = routeRows(tree);
    const steps = targetSteps(tree);

    expect(html).toContain('class="gw-routes"');
    expect(html).toContain('class="gw-routes-list"');
    expect(html).toContain('class="gw-routes-detail"');
    expect(html).toContain("2/3 enabled");
    expect(rows).toHaveLength(3);
    expect(String(rows[0]?.props?.class)).toContain("is-selected");
    expect(rows[0]?.props?.["aria-expanded"]).toBe("false");
    expect(rows[1]?.props?.["aria-expanded"]).toBe("false");
    expect(collectText(rows[0])).toContain("coding-main");
    expect(collectText(rows[0])).toContain("Priority 10");
    expect(collectText(rows[0])).toContain("3 targets");
    expect(collectText(rows[0])).toContain("anthropic-messages, openai-responses");
    expect(collectText(rows[0])).toContain("Fallback");
    expect(collectText(rows[0])).toContain("quality-cache-quota");
    expect(collectText(rows[1])).toContain("0 targets");

    const text = collectText(tree);
    expect(text).toContain("Target Chain");
    expect(text).toContain("Configured order");
    expect(text).toContain("Preset");
    expect(text).toContain("quality-cache-quota");
    expect(text).toContain("Fallback");
    expect(text).toContain("Fallback candidates configured");
    expect(text).toContain("anthropic");
    expect(steps).toHaveLength(3);

    const first = collectText(steps[0]);
    expect(first).toContain("Step 1 of 3");
    expect(first).toContain("Plan");
    expect(first).toContain("anthropic-pro");
    expect(first).toContain("Model");
    expect(first).toContain("claude-sonnet-4-5");
    expect(first).toContain("Priority");
    expect(first).toContain("100");
    expect(first).toContain("Protocol");
    expect(first).toContain("anthropic-messages");
    expect(first).toContain("Tiers");
    expect(first).toContain("reasoning");
    expect(first).toContain("coding");
    expect(steps[0]?.props?.["data-enabled"]).toBe("true");

    const second = collectText(steps[1]);
    expect(second).toContain("Step 2 of 3");
    expect(second).toContain("bedrock-us-east");
    expect(second).toContain("us.anthropic.claude-sonnet-4-5-v1");
    expect(second).toContain("bedrock-converse");
    expect(second).toContain("80");
    expect(second).toContain("fallback");

    const third = collectText(steps[2]);
    expect(third).toContain("Step 3 of 3");
    expect(third).toContain("vertex-eu");
    expect(third).toContain("60");
    expect(third).toContain("All tiers");
    expect(third).not.toContain("Protocol");
  });
});

test("Gateway Routes keeps the selected route across refresh, auto-refresh, and Overview jumps", () => {
  withRoutesState(detailedRoutes, () => {
    let refreshes = 0;
    const selectedSections: GatewaySection[] = [];
    const callbacks: GatewayCallbacks = makeCallbacks({
      onSelect: section => { selectedSections.push(section); },
      onRefresh: async () => { refreshes += 1; },
    });

    const initial = GatewayView(callbacks);
    routeRows(initial)[1]?.props?.onClick?.({} as MouseEvent);
    expect(selectedRouteId.value).toBe("r-empty");
    const chosen = GatewayView(callbacks);
    expect(routeRows(chosen)[1]?.props?.["aria-expanded"]).toBe("true");
    expect(collectText(chosen)).toContain("No targets for this route reported.");

    // Nav refresh and auto-refresh must not reset selection.
    const refreshBtn = findNodes(chosen, n => n.type === "button" && collectText(n).includes("Refresh"))[0];
    refreshBtn?.props?.onClick?.({} as MouseEvent);
    expect(refreshes).toBe(1);
    gatewayBusy.value = true;
    gatewaySnapshot.value = {
      ...detailedRoutes,
      routes: detailedRoutes.routes?.map(route => route.id === "r-empty"
        ? { ...route, priority: 35 }
        : route),
    };
    gatewayBusy.value = false;
    const refreshed = GatewayView(callbacks);
    expect(selectedRouteId.value).toBe("r-empty");
    expect(routeRows(refreshed)[1]?.props?.["aria-expanded"]).toBe("true");
    expect(collectText(refreshed)).toContain("No targets for this route reported.");
    expect(collectText(refreshed)).toContain("Priority 35");

    // Removing the selected route falls back to the first remaining route.
    gatewaySnapshot.value = {
      ...detailedRoutes,
      routes: (detailedRoutes.routes ?? []).filter(route => route.id !== "r-empty"),
    };
    const removed = GatewayView(callbacks);
    expect(selectedRouteId.value).toBe("r-empty");
    expect(String(routeRows(removed)[0]?.props?.class)).toContain("is-selected");
    expect(routeRows(removed)[0]?.props?.["aria-expanded"]).toBe("false");
    expect(collectText(removed)).toContain("coding-main");

    // Overview's Routes jump still opens the Routes subpage.
    gatewaySection.value = "overview";
    const overview = GatewayView(callbacks);
    namedButton(overview, "Routes")?.props?.onClick?.({} as MouseEvent);
    expect(selectedSections).toEqual(["routes"]);
  });
});

test("Gateway Routes distinguishes disabled routes and disabled targets visually and semantically", () => {
  withRoutesState(detailedRoutes, () => {
    const tree = GatewayView(makeCallbacks());
    const html = renderer.renderToHtml(tree);
    const rows = routeRows(tree);
    expect(rows[0]?.props?.["data-enabled"]).toBe("true");
    expect(rows[2]?.props?.["data-enabled"]).toBe("false");
    expect(String(rows[2]?.props?.class)).toContain("is-disabled");
    expect(collectText(rows[2])).toContain("Disabled");
    expect(targetSteps(tree)[1]?.props?.["data-enabled"]).toBe("false");

    rows[2]?.props?.onClick?.({} as MouseEvent);
    const canary = GatewayView(makeCallbacks());
    const canaryHtml = renderer.renderToHtml(canary);
    expect(canaryHtml).toContain("Disabled");
    expect(canaryHtml).toContain('class="gw-route-target is-disabled"');
    expect(canaryHtml).toContain('data-enabled="false"');
    expect(collectText(targetSteps(canary)[0])).toContain("Disabled");
    expect(collectText(targetSteps(canary)[0])).toContain("us.anthropic.claude-haiku-4-5-v1");
    expect(collectText(targetSteps(canary)[0])).toContain("50");
  });
});

test("Gateway Routes renders honest empty, offline, stale, and missing-target states", () => {
  const callbacks: GatewayCallbacks = makeCallbacks();

  withRoutesState({
    ...fresh,
    statusFreshness: "unknown",
    status: { enabled: false, planCount: 0, healthyPlans: 0, routeCount: 0 },
    routes: [], routesFreshness: "unknown",
  }, () => {
    const html = renderer.renderToHtml(GatewayView(callbacks));
    const text = collectText(GatewayView(callbacks));
    expect(text).toContain("Routes are temporarily unavailable.");
    expect(text).toContain("Routes are unavailable until crabbrod answers.");
    expect(text).not.toContain("No routes listed.");
    expect(text).not.toContain("Routes is unavailable");
    expect(text).not.toContain("0/0 enabled");
    expect(html).not.toContain('<span class="gw-pill">0</span>');
  });

  withRoutesState({ ...detailedRoutes, routesFreshness: "stale" }, () => {
    const text = collectText(GatewayView(callbacks));
    expect(text).toContain("Last successful answer · latest refresh failed");
    expect(text).toContain("coding-main");
  });

  withRoutesState({ ...detailedRoutes, routes: null, routesFreshness: "stale" }, () => {
    const html = renderer.renderToHtml(GatewayView(callbacks));
    const text = collectText(GatewayView(callbacks));
    expect(text).toContain("No routes in the last successful answer.");
    expect(text).toContain("The last successful answer reported no routes.");
    expect(text).toContain("Last successful answer · latest refresh failed");
    expect(text).not.toContain("No routes listed.");
    expect(html).not.toContain('<span class="gw-pill">0</span>');
  });

  withRoutesState({
    ...detailedRoutes,
    status: { ...detailedRoutes.status, enabled: false },
    routes: [], routesFreshness: "fresh",
  }, () => {
    const text = collectText(GatewayView(callbacks));
    expect(text).toContain("Gateway is off.");
    expect(text).toContain("The gateway is off. Crabbrod returns empty routes in this state.");
    expect(text).not.toContain("No routes listed.");
    expect(text).not.toContain("0/0 enabled");
  });

  withRoutesState({
    ...detailedRoutes,
    routes: [], routesFreshness: "fresh",
  }, () => {
    const html = renderer.renderToHtml(GatewayView(callbacks));
    const text = collectText(GatewayView(callbacks));
    expect(html).toContain('<span class="gw-pill">0</span>');
    expect(text).toContain("No routes listed.");
    expect(text).toContain("No routes reported. Check ~/.crabbro/gateway/routes/ for configuration.");
    expect(text).not.toContain("0/0 enabled");
  });

  withRoutesState(detailedRoutes, () => {
    const tree = GatewayView(callbacks);
    routeRows(tree)[1]?.props?.onClick?.({} as MouseEvent);
    const html = renderer.renderToHtml(GatewayView(callbacks));
    expect(html).toContain("No targets for this route reported.");
    expect(html).toContain("No targets");
    expect(html).not.toContain("undefined");
    expect(html).not.toContain("NaN");
  });
});

test("Gateway Overview keeps unknown, stale, off, and fresh empty states strictly distinct", () => {
  const prevSnapshot = gatewaySnapshot.value;
  const prevSection = gatewaySection.value;
  const prevBusy = gatewayBusy.value;
  gatewaySection.value = "overview";
  gatewayBusy.value = false;
  const callbacks: GatewayCallbacks = makeCallbacks();

  try {
    gatewaySnapshot.value = {
      status: { enabled: false, planCount: 0, healthyPlans: 0, routeCount: 0 },
      statusFreshness: "unknown",
      plans: [],
      plansFreshness: "unknown",
      routes: [],
      routesFreshness: "unknown",
      usage: { window: "", buckets: [], totals: fresh.usage.totals },
      usageFreshness: "unknown",
    };
    const unknownText = collectText(GatewayView(callbacks));
    expect(unknownText).toContain("Gateway status is unavailable until crabbrod answers.");
    expect(unknownText).toContain("Usage is unavailable until crabbrod answers.");
    expect(unknownText).toContain("Plans are unavailable until crabbrod answers.");
    expect(unknownText).toContain("Routes are unavailable until crabbrod answers.");
    expect(unknownText).not.toContain("0/0 enabled");
    expect(unknownText).not.toContain("0/0 healthy");
    expect(unknownText).not.toContain("No plans reported.");
    expect(unknownText).not.toContain("No routes reported.");

    gatewaySnapshot.value = {
      ...fresh,
      status: { enabled: false, planCount: 0, healthyPlans: 0, routeCount: 0 },
      statusFreshness: "fresh",
      plans: [],
      plansFreshness: "fresh",
      routes: [],
      routesFreshness: "fresh",
      usage: { window: "", buckets: [], totals: fresh.usage.totals },
      usageFreshness: "fresh",
    };
    const offText = collectText(GatewayView(callbacks));
    expect(offText).toContain("The gateway is off. Crabbrod returns empty plans in this state.");
    expect(offText).toContain("The gateway is off. Crabbrod returns empty routes in this state.");

    gatewaySnapshot.value = {
      ...fresh,
      plans: [],
      plansFreshness: "fresh",
      routes: [],
      routesFreshness: "fresh",
    };
    const emptyText = collectText(GatewayView(callbacks));
    expect(emptyText).toContain("No plans reported. Check ~/.crabbro/gateway/plans/ for configuration.");
    expect(emptyText).toContain("No routes reported. Check ~/.crabbro/gateway/routes/ for configuration.");
  } finally {
    gatewaySnapshot.value = prevSnapshot;
    gatewaySection.value = prevSection;
    gatewayBusy.value = prevBusy;
  }
});

test("Local limits.windows remainingRatio renders accurately even when quotaFreshness is unknown or stale, while preserving remote/reset boundaries", () => {
  const callbacks: GatewayCallbacks = makeCallbacks();
  const snapshot: GatewaySnapshot = {
    ...fresh,
    status: { enabled: true, listenAddr: ":23881", planCount: 4, healthyPlans: 3, routeCount: 1 },
    plans: [
      {
        id: "local-only",
        name: "Local Ledger",
        state: "ready",
        keyState: { id: "key_local", state: "ready" },
        quotaFreshness: "unknown",
        quotaWindows: [
          { name: "5h", remainingRatio: 0.72, state: "ok", source: "ledger", resetAt: detailedResetAt },
          { name: "rpm", remainingRatio: 0.25, state: "warn", source: "header" },
        ],
        supportsReset: true,
        resets: [{ scope: "fiveHour" }],
        resetsRemaining: 1,
        resetScopes: ["fiveHour"],
      },
      {
        id: "local-exhausted",
        name: "Local Exhausted",
        state: "ready",
        quotaFreshness: "unknown",
        quotaWindows: [
          { name: "Daily", remainingRatio: 0, state: "critical", source: "ledger" },
        ],
      },
      {
        id: "remote-unknown",
        name: "Remote Unknown",
        state: "ready",
        quotaFreshness: "unknown",
        quotaWindows: [
          { name: "5h remote", remainingRatio: 0.88, state: "ok", source: "provider" },
        ],
      },
      {
        id: "mixed-stale",
        name: "Mixed Stale",
        state: "ready",
        keyState: { id: "key_mixed", state: "ready" },
        quotaFreshness: "stale",
        quotaWindows: [
          { name: "Local 5h", remainingRatio: 0.64, state: "ok", source: "ledger" },
          { name: "Remote weekly", remainingRatio: 0, state: "critical", source: "provider" },
        ],
        supportsReset: true,
        resets: [{ scope: "weekly" }],
        resetsRemaining: 1,
        resetScopes: ["weekly"],
      },
    ],
  };

  // Plans list & detail views
  withGatewayState(snapshot, () => {
    const initial = GatewayView(callbacks);
    const rows = planRows(initial);
    expect(rows).toHaveLength(4);

    // 1. Local valid ratio with quotaFreshness: "unknown" -> tightest local window in list & both in detail
    expect(collectText(rows[0])).toContain("rpm · 25% remaining");
    const localHtml = renderer.renderToHtml(initial);
    expect(localHtml).toContain("72% remaining");
    expect(localHtml).toContain("25% remaining");
    expect(localHtml).not.toContain("Quota unknown");
    // Permission boundaries: local controls work; unfetched remote quota hides reset count and redeem actions.
    expect(localHtml).toContain("Reset coupon count unavailable");
    expect(namedButton(initial, "Refresh quotas")?.props?.disabled).toBe(false);
    expect(namedButton(initial, "Reset plan cooldown")?.props?.disabled).toBe(false);
    expect(namedButton(initial, "Disable key")?.props?.disabled).toBe(false);
    expect(namedButton(initial, "Reset key cooldown")?.props?.disabled).toBe(false);
    expect(namedButton(initial, "Redeem quota reset · fiveHour")).toBeUndefined();

    // 2. Local genuinely exhausted 0 with quotaFreshness: "unknown" -> Exhausted in list & detail
    expect(collectText(rows[1])).toContain("Daily · Exhausted");
    rows[1]?.props?.onClick?.({} as MouseEvent);
    const exhaustedHtml = renderer.renderToHtml(GatewayView(callbacks));
    expect(exhaustedHtml).toContain('data-state="exhausted"');
    expect(exhaustedHtml).toContain('class="gw-quota-track is-bad"');
    expect(exhaustedHtml).toContain(">Exhausted<");

    // 3. Provider window when quotaFreshness === "unknown" stays Unknown (never treats unconfirmed remote as known)
    expect(collectText(rows[2])).toContain("Unknown");
    expect(collectText(rows[2])).not.toContain("88%");
    rows[2]?.props?.onClick?.({} as MouseEvent);
    const remoteUnknownHtml = renderer.renderToHtml(GatewayView(callbacks));
    expect(remoteUnknownHtml).toContain('data-state="unknown"');
    expect(remoteUnknownHtml).toContain("Quota unknown");
    expect(remoteUnknownHtml).not.toContain("88% remaining");

    // 4. Mixed stale: local 5h (outer, 64%) stays known, stale remote weekly (inner, 0) stays Unknown, reset stays disabled
    const mixedRowText = collectText(rows[3]);
    expect(mixedRowText).toContain("5h");
    expect(mixedRowText).toContain("64%");
    expect(mixedRowText).toContain("Weekly");
    expect(mixedRowText).toContain("Unknown");
    expect(mixedRowText).not.toContain("Exhausted");
    expect(mixedRowText).toContain("Provider quota is stale");
    rows[3]?.props?.onClick?.({} as MouseEvent);
    const mixedTree = GatewayView(callbacks);
    const mixedHtml = renderer.renderToHtml(mixedTree);
    expect(mixedHtml).toContain("64% remaining");
    expect(mixedHtml).toContain('data-state="known"');
    expect(mixedHtml).toContain('data-state="unknown"');
    expect(mixedHtml).not.toContain('data-state="exhausted"');
    expect(mixedHtml).toContain("Stale provider quota");
    expect(mixedHtml).toContain("Provider quota is stale");
    expect(namedButton(mixedTree, "Reset plan cooldown")?.props?.disabled).toBe(false);
    expect(namedButton(mixedTree, "Redeem quota reset · weekly")?.props?.disabled).toBe(true);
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
    expect(overviewText).toContain("1 quota window · Unknown");
    expect(overviewText).not.toContain("88% remaining");
    expect(overviewText).toContain("Local 5h · 64% remaining · Provider quota is stale");
  } finally {
    gatewaySnapshot.value = prevSnapshot;
    gatewaySection.value = prevSection;
    gatewayBusy.value = prevBusy;
  }
});

const detailedUsage: GatewaySnapshot = {
  ...fresh,
  usage: {
    window: "24h",
    totals: {
      plan: "", model: "", requests: 128, retries: 3, errors: 2,
      inputTokens: 15000, outputTokens: 4500, totalTokens: 19500, cacheHitRatio: 0.42,
    },
    buckets: [
      {
        plan: "anthropic-pro", model: "claude-sonnet-4-5", requests: 100, errors: 2, retries: 3,
        inputTokens: 12000, outputTokens: 3000, totalTokens: 15000, cacheHitRatio: 0.44,
      },
      {
        plan: "bedrock-us-east", model: "us.anthropic.claude-sonnet-4-5-v1", requests: 28, errors: 0, retries: 0,
        inputTokens: 3000, outputTokens: 1500, totalTokens: 4500, cacheHitRatio: 0.33,
      },
    ],
  },
  usageFreshness: "fresh",
};

function withUsageState<T>(snapshot: GatewaySnapshot, run: () => T): T {
  const prevSnapshot = gatewaySnapshot.value;
  const prevSection = gatewaySection.value;
  const prevBusy = gatewayBusy.value;
  const prevWindow = usageWindow.value;
  gatewaySnapshot.value = snapshot;
  gatewaySection.value = "usage";
  gatewayBusy.value = false;
  usageWindow.value = "24h";
  try {
    return run();
  } finally {
    gatewaySnapshot.value = prevSnapshot;
    gatewaySection.value = prevSection;
    gatewayBusy.value = prevBusy;
    usageWindow.value = prevWindow;
  }
}

function usageWindowButtons(tree: unknown): VNode[] {
  return findNodes(tree, n => n.type === "button" && String(n.props?.class ?? "").includes("gw-usage-window"));
}

test("Gateway Usage window switcher exposes aria-pressed, disables when busy, and keeps selection across refreshes", () => {
  withUsageState(detailedUsage, () => {
    let refreshes = 0;
    const callbacks: GatewayCallbacks = makeCallbacks({
      onRefresh: async () => { refreshes += 1; },
    });

    const initial = GatewayView(callbacks);
    const html = renderer.renderToHtml(initial);
    expect(html).toContain('aria-label="Usage window"');
    const buttons = usageWindowButtons(initial);
    expect(buttons.map(b => collectText(b).trim())).toEqual(["1h", "24h", "7d"]);
    expect(buttons.map(b => b.props?.["aria-pressed"])).toEqual(["false", "true", "false"]);
    expect(buttons.every(b => b.props?.disabled === false)).toBe(true);

    gatewayBusy.value = true;
    expect(usageWindowButtons(GatewayView(callbacks)).every(b => b.props?.disabled === true)).toBe(true);
    gatewayBusy.value = false;

    // Selecting a new window triggers a refresh, preserves the choice, and calls out a stale window answer.
    usageWindowButtons(GatewayView(callbacks))[2]?.props?.onClick?.({} as MouseEvent);
    expect(usageWindow.value).toBe("7d");
    expect(refreshes).toBe(1);
    const pending = GatewayView(callbacks);
    expect(usageWindowButtons(pending).map(b => b.props?.["aria-pressed"])).toEqual(["false", "false", "true"]);
    expect(collectText(pending)).toContain("Showing the 24h answer · 7d selected");

    // Nav refresh and auto-refresh do not reset the selected window.
    const refreshBtn = findNodes(pending, n => n.type === "button" && collectText(n).includes("Refresh"))[0];
    refreshBtn?.props?.onClick?.({} as MouseEvent);
    expect(refreshes).toBe(2);
    expect(usageWindow.value).toBe("7d");

    gatewaySnapshot.value = {
      ...detailedUsage,
      usage: { ...detailedUsage.usage, window: "7d", totals: { ...detailedUsage.usage.totals, requests: 512 } },
    };
    const refreshed = GatewayView(callbacks);
    expect(usageWindow.value).toBe("7d");
    expect(usageWindowButtons(refreshed).map(b => b.props?.["aria-pressed"])).toEqual(["false", "false", "true"]);
    expect(collectText(refreshed)).not.toContain("Showing the 24h answer");
    expect(collectText(refreshed)).toContain("512");
  });
});

test("Gateway Usage 4-group summary shows real production fields, retries/errors, and — when absent", () => {
  withUsageState(detailedUsage, () => {
    const tree = GatewayView(makeCallbacks());
    const totals = findNodes(tree, n => n.type === "dl" && String(n.props?.class ?? "").includes("gw-usage-totals"));
    expect(totals).toHaveLength(1);
    const text = collectText(totals[0]).replace(/\s+/g, " ");
    expect(text).toContain("Total Tokens");
    expect(text).toContain("19.5K");
    expect(text).toContain("In / Out");
    expect(text).toContain("Generation Speed");
    expect(text).toContain("TTFT");
    expect(text).toContain("Cache Hit Rate");
    expect(text).toContain("Cache read");
    expect(text).toContain("API-Equivalent");
    expect(text).toContain("Coverage");
    expect(text).toContain("0 of 2 priced");

    const health = findNodes(tree, n => String(n.props?.class ?? "").includes("gw-usage-health"))[0];
    const healthText = collectText(health).replace(/\s+/g, " ");
    expect(healthText).toContain("Requests 128");
    expect(healthText).toContain("Retries");
    expect(healthText).toContain("Errors 2");

    const zeroTokens = {
      ...detailedUsage,
      usage: {
        ...detailedUsage.usage,
        totals: { ...detailedUsage.usage.totals, totalTokens: 0, cacheHitRatio: 0.42 },
        buckets: [],
      },
    };
    gatewaySnapshot.value = zeroTokens;
    const zeroText = collectText(findNodes(GatewayView(makeCallbacks()),
      n => n.type === "dl" && String(n.props?.class ?? "").includes("gw-usage-totals"))[0]).replace(/\s+/g, " ");
    expect(zeroText).toContain("Cache Hit Rate");
    expect(zeroText).toContain("—");
    expect(zeroText).not.toContain("42%");
  });
});

test("Gateway Usage breakdown list fits 1040px and aligns real numbers without overflow", () => {
  withUsageState(detailedUsage, () => {
    const tree = GatewayView(makeCallbacks());
    const html = renderer.renderToHtml(tree);
    expect(html).toContain('role="table" aria-label="Usage breakdown"');

    const sortButtons = findNodes(tree, n => n.type === "button" && String(n.props?.class ?? "").includes("gw-usage-sort-btn"));
    expect(sortButtons.map(b => collectText(b).replace(/[↑↓]/g, "").trim())).toEqual([
      "Plan", "Tokens", "Requests", "Speed", "Cache", "Est. Cost",
    ]);

    const rows = findNodes(tree, n => n.type === "button" && String(n.props?.class ?? "").includes("gw-usage-row"));
    expect(rows).toHaveLength(2);
    const row0 = collectText(rows[0]).replace(/\s+/g, " ");
    const row1 = collectText(rows[1]).replace(/\s+/g, " ");
    expect(row0).toContain("anthropic-pro");
    expect(row0).toContain("claude-sonnet-4-5");
    expect(row0).toContain("100");
    expect(row0).toContain("15K");
    expect(row0).toContain("76.9%");
    expect(row1).toContain("bedrock-us-east");
    expect(row1).toContain("us.anthropic.claude-sonnet-4-5-v1");
    expect(row1).toContain("28");
    expect(row1).toContain("4.5K");
    expect(row1).toContain("23.1%");
    expect(html).not.toContain("undefined");
    expect(html).not.toContain("NaN");

    // Token share bars use full-window totals: 15,000 / 19,500 = 76.9%, 4,500 / 19,500 = 23.1%.
    const fills = findNodes(tree, n => n.type === "span" && String(n.props?.class ?? "").includes("gw-usage-bar-fill"));
    expect(fills.map(f => (f.props?.style as { width?: string })?.width)).toEqual(["76.9%", "23.1%"]);
  });
});

test("Gateway Usage CSS constrains numeric columns and long identifiers without overflow", () => {
  const css = readFileSync(new URL("../src/blocks/gateway.css", import.meta.url), "utf8");
  expect(css).toContain('#cb-pearl .gw-usage-table[data-narrow="true"] td[data-label]');
  expect(css).toContain("#cb-pearl .gw-usage-cell-num {\n  font-family: var(--mono);\n  font-variant-numeric: tabular-nums;\n  white-space: nowrap;");
  expect(css).not.toContain("#cb-pearl .gw-usage-table th:last-child");
  expect(css).toContain("#cb-pearl .gw-usage-truncate {\n  display: block;\n  min-width: 0;\n  overflow: hidden;\n  text-overflow: ellipsis;");
  expect(css).not.toContain("gateway-actions");
  expect(css).not.toContain("gateway-metrics");
  expect(css).not.toContain("gateway-table");
});

test("Gateway Plans detail pane is viewport-bounded sticky on wide screens only", () => {
  const css = readFileSync(new URL("../src/blocks/gateway.css", import.meta.url), "utf8");
  expect(css).toMatch(/@media \(min-width: 641px\) \{\n  #cb-pearl \.gw-plans-detail \{\n    position: sticky;\n    top: 12px;\n    max-height: calc\(100vh - 104px\);\n    overflow-y: auto;/);
  expect(css).toContain("#cb-pearl .gw-plans,\n  #cb-pearl .gw-routes {\n    grid-template-columns: 1fr;\n  }");
});

test("Gateway Usage renders honest empty, offline, stale, and window-mismatch states", () => {
  const callbacks: GatewayCallbacks = makeCallbacks();

  withUsageState({
    ...fresh,
    statusFreshness: "unknown",
    status: { enabled: false, planCount: 0, healthyPlans: 0, routeCount: 0 },
    usage: { window: "", buckets: [], totals: fresh.usage.totals },
    usageFreshness: "unknown",
  }, () => {
    const tree = GatewayView(callbacks);
    expect(collectText(tree)).toContain("Usage is unavailable until crabbrod answers.");
    expect(collectText(tree)).toContain("Usage buckets are unavailable until crabbrod answers.");
    expect(findNodes(tree, n => n.type === "dl")).toHaveLength(0);
    expect(findNodes(tree, n => n.type === "table")).toHaveLength(0);
  });

  withUsageState({ ...detailedUsage, usage: { ...detailedUsage.usage, buckets: [] }, usageFreshness: "stale" }, () => {
    const tree = GatewayView(callbacks);
    expect(collectText(tree)).toContain("Last successful answer · latest refresh failed");
    expect(collectText(tree)).toContain("The last successful answer reported no usage buckets.");
    expect(findNodes(tree, n => n.type === "p" && String(n.props?.class ?? "").includes("is-stale"))).toHaveLength(1);
  });

  withUsageState({
    ...detailedUsage,
    status: { ...detailedUsage.status, enabled: false },
    usage: { window: "", buckets: [], totals: fresh.usage.totals },
  }, () => {
    const text = collectText(GatewayView(callbacks));
    expect(text).toContain("The gateway is off. Crabbrod returns empty usage in this state.");
    expect(text).toContain("The gateway is off. Crabbrod returns empty usage buckets in this state.");
  });

  withUsageState({ ...detailedUsage, usage: { ...detailedUsage.usage, buckets: [] } }, () => {
    expect(collectText(GatewayView(callbacks))).toContain("No usage buckets reported.");
  });

  withUsageState(detailedUsage, () => {
    usageWindow.value = "1h";
    const tree = GatewayView(callbacks);
    expect(collectText(tree)).toContain("Showing the 24h answer · 1h selected");
    expect(usageWindowButtons(tree).map(b => b.props?.["aria-pressed"])).toEqual(["true", "false", "false"]);
  });
});

test("Gateway Plans Reset Bank distinguishes unsupported, 0 remaining, resetListError, and renders coupons, reminders, policy, history, and guards", () => {
  const actions: { kind: string; payload: unknown }[] = [];
  const callbacks: GatewayCallbacks = makeCallbacks({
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
        quotaWindows: [], quotaFreshness: "fresh",
        supportsReset: false,
      },
      {
        id: "empty", name: "Empty Bank Plan", state: "ready",
        quotaWindows: [], quotaFreshness: "fresh",
        supportsReset: true, supportedResetScopes: ["fiveHour"],
        resets: [], resetsRemaining: 0,
      },
      {
        id: "listerr", name: "List Error Plan", state: "ready",
        quotaWindows: [], quotaFreshness: "fresh",
        supportsReset: true, supportedResetScopes: ["weekly"],
        resets: [], resetsRemaining: 0,
        resetListError: "provider coupon list returned 503",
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
        autoReset: {
          enabled: true, scopes: ["fiveHour"], expiringWithin: "12h", minInterval: "30m",
          safeguard: { enabled: true, leadTime: "6h", minUsedPercent: 90 },
        },
        quotaReminder: { leadTime: "24h" },
      },
    ],
    resetHistory: [
      {
        id: 11, startedAt: soonestAt, completedAt: soonestAt,
        plan: "rich", scope: "fiveHour", automatic: false, couponExpiresAt: soonestAt, outcome: "redeemed",
      },
      {
        id: 12, startedAt: soonestAt,
        plan: "other-plan", scope: "weekly", automatic: true, outcome: "pending",
      },
    ],
    resetHistoryFreshness: "fresh",
    resetGuards: [
      { id: "guard/rich-stuck", plan: "rich", scope: "fiveHour", active: false },
      { id: "guard/rich-live", plan: "rich", scope: "weekly", active: true },
    ],
    resetGuardsFreshness: "fresh",
  };

  withGatewayState(snapshot, () => {
    // Unsupported plan: clearly distinct from 0 remaining.
    const unsupportedHtml = renderer.renderToHtml(GatewayView(callbacks));
    expect(unsupportedHtml).toContain('data-reset-state="unsupported"');
    expect(unsupportedHtml).toContain("Quota reset unsupported");
    expect(unsupportedHtml).not.toContain("Reset coupons remaining: 0");
    expect(unsupportedHtml).not.toContain("Redeem quota reset");

    // Empty bank plan: explicitly 0 remaining, not unsupported.
    selectedPlanId.value = "empty";
    const emptyHtml = renderer.renderToHtml(GatewayView(callbacks));
    expect(emptyHtml).toContain('data-reset-state="empty"');
    expect(emptyHtml).toContain("Reset coupons remaining: 0");
    expect(emptyHtml).not.toContain("Quota reset unsupported");

    // List error with 0 remaining: count unavailable + concrete error shown.
    selectedPlanId.value = "listerr";
    const listErrHtml = renderer.renderToHtml(GatewayView(callbacks));
    expect(listErrHtml).toContain('data-reset-state="unavailable"');
    expect(listErrHtml).toContain("Reset coupon count unavailable");
    expect(listErrHtml).toContain("provider coupon list returned 503");

    // Rich bank plan: counts, individual coupons, soonest expiry, partial list error,
    // reminders, read-only autoReset + safeguard + quotaReminder, scoped history, and guards.
    selectedPlanId.value = "rich";
    const richTree = GatewayView(callbacks);
    const richText = collectText(richTree);
    expect(richText).toContain("Reset coupons remaining: 3 · fiveHour: 2 · weekly: 1");
    expect(richText).toContain(`Soonest coupon expiry: ${soonestLabel}`);
    expect(richText).toContain(`Expires ${soonestLabel}`);
    expect(richText).toContain(`Expires ${laterLabel}`);
    expect(richText).toContain("No expiry reported");
    expect(richText).toContain("secondary region timed out");
    expect(richText).toContain("fiveHour coupon expires soon");
    expect(richText).toContain("68% remaining");
    expect(richText).toContain("Enabled · scopes: fiveHour · expiring within 12h · min interval 30m");
    expect(richText).toContain("Enabled · min used 90% · lead 6h");
    expect(richText).toContain("24h");
    expect(richText).toContain("fiveHour · redeemed");
    expect(richText).not.toContain("other-plan");
    expect(richText).toContain("guard/rich-stuck");
    expect(richText).toContain("Inactive (stuck)");
    expect(richText).toContain("guard/rich-live");
    expect(richText).toContain("Active (in progress)");

    const clearButtons = findNodes(richTree, n => n.type === "button" && collectText(n).trim() === "Clear guard");
    expect(clearButtons).toHaveLength(2);
    expect(clearButtons[0]?.props?.disabled).toBe(false);
    expect(clearButtons[1]?.props?.disabled).toBe(true);
    clearButtons[0]?.props?.onClick?.({} as MouseEvent);
    expect(actions).toEqual([{ kind: "clearResetGuard", payload: { id: "guard/rich-stuck" } }]);
  });
});

test("Gateway Plans manual reset flow runs dry-run preview first, shows expiry and concrete errors, and confirms redemption", async () => {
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
    // 1. Happy path: dry-run preview -> confirm -> preview cleared.
    const initial = GatewayView(callbacks);
    namedButton(initial, "Redeem quota reset · fiveHour")?.props?.onClick?.({} as MouseEvent);
    await Promise.resolve();
    const previewTree = GatewayView(callbacks);
    const previewText = collectText(previewTree);
    expect(previewText).toContain("Confirm fiveHour reset for Alpha Plan");
    expect(previewText).toContain("Coupons available: 2");
    expect(previewText).toContain(`Selected coupon expiry: ${expiryLabel}`);
    expect(namedButton(previewTree, "Confirm redemption")?.props?.disabled).toBe(false);

    namedButton(previewTree, "Confirm redemption")?.props?.onClick?.({} as MouseEvent);
    await Promise.resolve();
    expect(resetPreview.value).toBeNull();
    expect(calls).toEqual([
      { plan: "alpha", scope: "fiveHour", dryRun: true },
      { plan: "alpha", scope: "fiveHour", dryRun: false },
    ]);

    // 2. Dry-run error disables Confirm and surfaces concrete message.
    mode = "dry-err";
    namedButton(GatewayView(callbacks), "Redeem quota reset · fiveHour")?.props?.onClick?.({} as MouseEvent);
    await Promise.resolve();
    const dryErrTree = GatewayView(callbacks);
    expect(collectText(dryErrTree)).toContain("safeguard blocked redemption");
    expect(namedButton(dryErrTree, "Confirm redemption")?.props?.disabled).toBe(true);
    namedButton(dryErrTree, "Cancel")?.props?.onClick?.({} as MouseEvent);
    expect(resetPreview.value).toBeNull();

    // 3. Redemption failure keeps preview open with concrete backend error.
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

test("Gateway Overview attention summary includes reset guards, resetListError, and quota reminders", () => {
  const prevSnapshot = gatewaySnapshot.value;
  const prevSection = gatewaySection.value;
  gatewaySection.value = "overview";
  gatewaySnapshot.value = {
    ...fresh,
    plans: [
      {
        id: "reminded", name: "Reminded Plan", state: "ready",
        quotaWindows: [{ name: "5h", remainingRatio: 0.7, state: "ok", source: "provider" }],
        quotaFreshness: "fresh",
        reminders: [{ planId: "reminded", kind: "expiring_coupon", message: "Expires soon" }],
      },
      {
        id: "broken", name: "Broken Plan", state: "ready",
        quotaWindows: [], quotaFreshness: "fresh",
        resetListError: "coupon endpoint timeout",
      },
    ],
    resetGuards: [{ id: "guard/1", plan: "reminded", scope: "fiveHour", active: false }],
    resetGuardsFreshness: "fresh",
  };
  try {
    const text = collectText(GatewayView(makeCallbacks()));
    expect(text).toContain("2 plans need attention");
    expect(text).toContain("1 reset guard");
    expect(text).toContain("1 quota reminder");
    expect(text).toContain("Reset list error: coupon endpoint timeout");
  } finally {
    gatewaySnapshot.value = prevSnapshot;
    gatewaySection.value = prevSection;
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
    // 1. Cancel while dry-run is in flight: late resolve must not reopen preview.
    namedButton(GatewayView(callbacks), "Redeem quota reset · fiveHour")?.props?.onClick?.({} as MouseEvent);
    expect(resetPreview.value?.loading).toBe(true);
    namedButton(GatewayView(callbacks), "Cancel")?.props?.onClick?.({} as MouseEvent);
    expect(resetPreview.value).toBeNull();
    pending[0]?.resolve({
      plan: "alpha", scope: "fiveHour", dryRun: true, redeemed: false, couponsAvailable: 2, couponExpiresAt: fiveHourExpiry,
    });
    await Promise.resolve();
    expect(resetPreview.value).toBeNull();

    // 2. Cancel while dry-run is in flight: late reject must not reopen preview with an error.
    namedButton(GatewayView(callbacks), "Redeem quota reset · fiveHour")?.props?.onClick?.({} as MouseEvent);
    namedButton(GatewayView(callbacks), "Cancel")?.props?.onClick?.({} as MouseEvent);
    pending[1]?.reject(new Error("late failure"));
    await Promise.resolve();
    expect(resetPreview.value).toBeNull();

    // 3. Switch scopes while first dry-run is in flight: older response must not overwrite newer preview.
    namedButton(GatewayView(callbacks), "Redeem quota reset · fiveHour")?.props?.onClick?.({} as MouseEvent);
    namedButton(GatewayView(callbacks), "Redeem quota reset · weekly")?.props?.onClick?.({} as MouseEvent);
    pending[3]?.resolve({
      plan: "alpha", scope: "weekly", dryRun: true, redeemed: false, couponsAvailable: 1, couponExpiresAt: weeklyExpiry,
    });
    await Promise.resolve();
    expect(resetPreview.value?.scope).toBe("weekly");
    expect(resetPreview.value?.result?.couponExpiresAt).toBe(weeklyExpiry);

    pending[2]?.resolve({
      plan: "alpha", scope: "fiveHour", dryRun: true, redeemed: false, couponsAvailable: 2, couponExpiresAt: fiveHourExpiry,
    });
    await Promise.resolve();
    expect(resetPreview.value?.scope).toBe("weekly");
    expect(resetPreview.value?.result?.couponExpiresAt).toBe(weeklyExpiry);
    expect(resetPreview.value?.result?.couponsAvailable).toBe(1);

    // 4. Switch plans while dry-run is in flight: late resolve must not reopen preview.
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

test("QuotaTrack renders single/concentric dual SVG rings with independent theme-aware colors, labels, extras, and reset states", () => {
  const prevTheme = theme.value;
  const pastReset = new Date(Date.now() - 25 * 60_000).toISOString();
  const soonReset = new Date(Date.now() + 2 * 3_600_000 + 15 * 60_000).toISOString();
  const ringSnapshot: GatewaySnapshot = {
    ...fresh,
    plans: [
      {
        id: "dual-mixed",
        name: "Dual Mixed",
        state: "ready",
        quotaFreshness: "fresh",
        quotaWindows: [
          { name: "5h rolling", remainingRatio: 0.72, state: "ok", source: "provider", resetAt: soonReset },
          { name: "7d window", remainingRatio: 0.11, state: "critical", source: "provider", resetAt: pastReset },
          { name: "Monthly", remainingRatio: 0.24, state: "warn", source: "provider", resetAt: soonReset },
          { name: "RPM budget", remainingRatio: 0.9, state: "ok", source: "local-tracker" },
        ],
      },
      {
        id: "dual-warn-ok",
        name: "Dual Warn Ok",
        state: "ready",
        quotaFreshness: "fresh",
        quotaWindows: [
          { name: "fiveHour", remainingRatio: 0.25, state: "warn", source: "provider" },
          { name: "Weekly", remainingRatio: 0.85, state: "ok", source: "provider" },
        ],
      },
      {
        id: "single-exhausted",
        name: "Single Exhausted",
        state: "cooling",
        quotaFreshness: "fresh",
        quotaWindows: [
          { name: "Daily", remainingRatio: 0, state: "critical", source: "provider", resetAt: pastReset },
        ],
      },
      {
        id: "single-unknown",
        name: "Single Unknown",
        state: "ready",
        quotaFreshness: "stale",
        quotaWindows: [
          { name: "Daily", remainingRatio: 0, state: "critical", source: "provider" },
        ],
      },
    ],
  };

  try {
    theme.value = "light";
    withGatewayState(ringSnapshot, () => {
      const tree = GatewayView(makeCallbacks());
      const html = renderer.renderToHtml(tree);
      const rows = planRows(tree);
      expect(rows).toHaveLength(4);

      // Dual ring list row shows outer/inner cues, percentages, and +2 more for extras.
      expect(collectText(rows[0])).toContain("5h");
      expect(collectText(rows[0])).toContain("72%");
      expect(collectText(rows[0])).toContain("Weekly");
      expect(collectText(rows[0])).toContain("11%");
      expect(collectText(rows[0])).toContain("+2 more");

      // Detail dual ring puts 5h on outer ring (green) and 7d on inner ring (red).
      const detailSvgs = findNodes(tree, n => n.type === "svg" && String(n.props?.class ?? "").includes("gw-quota-svg"));
      const dualDetailSvg = detailSvgs.find(s => s.props?.width === "84");
      expect(dualDetailSvg).toBeDefined();
      const dualLayers = findNodes(dualDetailSvg, n => n.type === "g" && String(n.props?.class ?? "").includes("gw-quota-ring-layer"));
      expect(dualLayers).toHaveLength(2);
      const outerLayer = dualLayers.find(l => l.props?.["data-ring"] === "outer");
      const innerLayer = dualLayers.find(l => l.props?.["data-ring"] === "inner");
      expect(outerLayer?.props?.["data-tone"]).toBe("ok");
      expect(innerLayer?.props?.["data-tone"]).toBe("bad");

      const outerArc = findNodes(outerLayer, n => n.type === "circle" && String(n.props?.class ?? "").includes("gw-quota-ring-arc"))[0];
      const innerArc = findNodes(innerLayer, n => n.type === "circle" && String(n.props?.class ?? "").includes("gw-quota-ring-arc"))[0];
      expect(Number(outerArc?.props?.r)).toBeGreaterThan(Number(innerArc?.props?.r));
      expect(outerArc?.props?.stroke).toBe("#2f7a4b");
      expect(innerArc?.props?.stroke).toBe("#a93f37");

      // Extra windows beyond 5h + weekly remain visible in detail with their own single rings (warn amber + ok green).
      expect(html).toContain("Monthly");
      expect(html).toContain("RPM budget");
      expect(html).toContain('stroke="#a46b10"');
      // Detail reset line keeps absolute timestamp without relative countdown or Expired.
      expect(html).toContain(`Resets ${new Date(soonReset).toLocaleString()}`);
      expect(html).toContain(`Resets ${new Date(pastReset).toLocaleString()}`);
      expect(html).not.toContain("in 2h");
      expect(html).not.toContain('data-expired="true"');
      expect(html).not.toContain("Expired");
      expect(collectText(rows[0])).not.toContain("in 2h");
      expect(collectText(rows[0])).not.toContain("Expired");

      // Switch to dark theme and confirm ring colors adapt harmoniously without changing global CSS tokens.
      theme.value = "dark";
      const darkHtml = renderer.renderToHtml(GatewayView(makeCallbacks()));
      expect(darkHtml).toContain('stroke="#6ebd89"');
      expect(darkHtml).toContain('stroke="#e07a6f"');
      expect(darkHtml).toContain('stroke="#e2b45a"');

      // Dual warn (outer amber) + ok (inner green) independently color each ring.
      theme.value = "light";
      rows[1]?.props?.onClick?.({} as MouseEvent);
      const warnOkTree = GatewayView(makeCallbacks());
      const warnOkSvg = findNodes(warnOkTree, n => n.type === "svg" && n.props?.width === "84")[0];
      const warnOuter = findNodes(warnOkSvg, n => n.type === "g" && n.props?.["data-ring"] === "outer")[0];
      const okInner = findNodes(warnOkSvg, n => n.type === "g" && n.props?.["data-ring"] === "inner")[0];
      expect(warnOuter?.props?.["data-tone"]).toBe("warn");
      expect(okInner?.props?.["data-tone"]).toBe("ok");

      // Single exhausted (0%) renders depleted red track with no progress arc and no "0% remaining".
      rows[2]?.props?.onClick?.({} as MouseEvent);
      const exhaustedTree = GatewayView(makeCallbacks());
      const exhaustedDetailSvg = findNodes(exhaustedTree, n => n.type === "svg" && n.props?.width === "56")[0];
      expect(findNodes(exhaustedDetailSvg, n => n.type === "circle" && String(n.props?.class ?? "").includes("gw-quota-ring-arc"))).toHaveLength(0);
      expect(collectText(exhaustedDetailSvg)).toContain("0%");
      const exhaustedHtml = renderer.renderToHtml(exhaustedTree);
      expect(exhaustedHtml).not.toContain("0% remaining");

      // Single stale/unknown renders dashed track with no progress arc and "—" center.
      rows[3]?.props?.onClick?.({} as MouseEvent);
      const unknownTree = GatewayView(makeCallbacks());
      const unknownDetailSvg = findNodes(unknownTree, n => n.type === "svg" && n.props?.width === "56")[0];
      expect(findNodes(unknownDetailSvg, n => n.type === "circle" && String(n.props?.class ?? "").includes("gw-quota-ring-arc"))).toHaveLength(0);
      const unknownTrack = findNodes(unknownDetailSvg, n => n.type === "circle" && String(n.props?.class ?? "").includes("gw-quota-ring-track"))[0];
      expect(unknownTrack?.props?.["stroke-dasharray"]).toBe("3 3");
      expect(collectText(unknownDetailSvg)).toContain("—");
    });
  } finally {
    theme.value = prevTheme;
  }
});

test("QuotaTrack list rows surface tighter/worse extra windows, preserve unknown window names, and count only unshown windows", () => {
  const prevTheme = theme.value;
  const resetAt = "2099-04-01T10:30:00Z";
  const resetLabel = new Date(resetAt).toLocaleString();
  const snapshot: GatewaySnapshot = {
    ...fresh,
    plans: [
      {
        id: "dual-extra-exhausted",
        name: "Dual Extra Exhausted",
        state: "ready",
        quotaFreshness: "fresh",
        quotaWindows: [
          { name: "5h rolling", remainingRatio: 0.72, state: "ok", source: "provider", resetAt },
          { name: "Weekly cap", remainingRatio: 0.8, state: "ok", source: "provider", resetAt },
          { name: "Monthly", remainingRatio: 0, state: "critical", source: "provider", resetAt },
          { name: "RPM budget", remainingRatio: 0.9, state: "ok", source: "local-tracker" },
        ],
      },
      {
        id: "dual-extra-warn-only",
        name: "Dual Extra Warn Only",
        state: "ready",
        quotaFreshness: "fresh",
        quotaWindows: [
          { name: "5h rolling", remainingRatio: 0.72, state: "ok", source: "provider" },
          { name: "Weekly cap", remainingRatio: 0.8, state: "ok", source: "provider" },
          { name: "Monthly", remainingRatio: 0.24, state: "warn", source: "provider" },
        ],
      },
      {
        id: "single-unknown",
        name: "Single Unknown",
        state: "ready",
        quotaFreshness: "stale",
        quotaWindows: [
          { name: "Daily tokens", remainingRatio: 0, state: "critical", source: "provider", resetAt },
        ],
      },
      {
        id: "multi-unknown",
        name: "Multi Unknown",
        state: "ready",
        quotaFreshness: "unknown",
        quotaWindows: [
          { name: "Alpha window", source: "provider" },
          { name: "Beta window", source: "provider" },
        ],
      },
    ],
  };

  try {
    theme.value = "light";
    withGatewayState(snapshot, () => {
      const tree = GatewayView(makeCallbacks());
      const rows = planRows(tree);
      expect(rows).toHaveLength(4);

      // (a1) Dual ring + exhausted 3rd window + 1 healthy extra: surfaces Monthly Exhausted (bad) and shows +1 more (only unshown).
      const exhaustedRow = rows[0];
      const exhaustedRowText = collectText(exhaustedRow);
      expect(exhaustedRowText).toContain("5h");
      expect(exhaustedRowText).toContain("72%");
      expect(exhaustedRowText).toContain("Weekly");
      expect(exhaustedRowText).toContain("80%");
      expect(exhaustedRowText).toContain("Monthly");
      expect(exhaustedRowText).toContain("Exhausted");
      expect(exhaustedRowText).toContain("+1 more");
      expect(exhaustedRowText).not.toContain("+2 more");
      const exhaustedAlert = findNodes(exhaustedRow, n => n.type === "span" && String(n.props?.class ?? "").includes("gw-quota-pair-alert"))[0];
      expect(exhaustedAlert?.props?.["data-tone"]).toBe("bad");
      expect(String(exhaustedAlert?.props?.class ?? "")).toContain("is-bad");

      // (a2) Dual ring + single warn extra: surfaces Monthly 24% (warn) and omits +N more since all extras are shown.
      const warnRow = rows[1];
      const warnRowText = collectText(warnRow);
      expect(warnRowText).toContain("Monthly");
      expect(warnRowText).toContain("24%");
      expect(warnRowText).not.toContain("more");
      const warnAlert = findNodes(warnRow, n => n.type === "span" && String(n.props?.class ?? "").includes("gw-quota-pair-alert"))[0];
      expect(warnAlert?.props?.["data-tone"]).toBe("warn");
      expect(String(warnAlert?.props?.class ?? "")).toContain("is-warn");

      // (b) Single unknown window preserves window name in row text + SVG aria-label and does NOT show +1 more.
      const singleUnknownRow = rows[2];
      const singleUnknownText = collectText(singleUnknownRow);
      expect(singleUnknownText).toContain("Daily tokens · Unknown");
      expect(singleUnknownText).not.toContain("more");
      const singleUnknownSvg = findNodes(singleUnknownRow, n => n.type === "svg" && String(n.props?.class ?? "").includes("gw-quota-svg"))[0];
      expect(singleUnknownSvg?.props?.["aria-label"]).toBe("Daily tokens: Unknown");

      // (c) All-unknown multi-window plan preserves first window name + Unknown and counts only unshown (+1 more).
      const multiUnknownRow = rows[3];
      const multiUnknownText = collectText(multiUnknownRow);
      expect(multiUnknownText).toContain("Alpha window · Unknown");
      expect(multiUnknownText).toContain("+1 more");
      expect(multiUnknownText).not.toContain("+2 more");
      const multiUnknownSvg = findNodes(multiUnknownRow, n => n.type === "svg" && String(n.props?.class ?? "").includes("gw-quota-svg"))[0];
      expect(multiUnknownSvg?.props?.["aria-label"]).toBe("Alpha window: Unknown");

      // (d) Detail reset line displays absolute timestamp with no relative countdown or Expired.
      const detailHtml = renderer.renderToHtml(tree);
      expect(detailHtml).toContain(`Resets ${resetLabel}`);
      expect(detailHtml).not.toContain("gw-quota-countdown");
      expect(detailHtml).not.toContain("data-expired");
    });
  } finally {
    theme.value = prevTheme;
  }
});

test("Gateway Plans distinguishes missing remote quota snapshot from 0 remaining coupons", () => {
  const snapshot: GatewaySnapshot = {
    ...fresh,
    plans: [
      {
        id: "unfetched", name: "Unfetched Plan", state: "ready",
        quotaWindows: [], quotaFreshness: "unknown",
        supportsReset: true, supportedResetScopes: ["fiveHour"],
        resetsRemaining: 0,
      },
      {
        id: "zero", name: "Zero Plan", state: "ready",
        quotaWindows: [], quotaFreshness: "fresh",
        supportsReset: true, supportedResetScopes: ["fiveHour"],
        resets: [], resetsRemaining: 0,
      },
    ],
  };

  withGatewayState(snapshot, () => {
    const unfetchedHtml = renderer.renderToHtml(GatewayView(makeCallbacks()));
    expect(unfetchedHtml).toContain('data-reset-state="unavailable"');
    expect(unfetchedHtml).toContain("Reset coupon count unavailable");
    expect(unfetchedHtml).not.toContain("Reset coupons remaining: 0");
    expect(unfetchedHtml).not.toContain("Quota reset unsupported");

    selectedPlanId.value = "zero";
    const zeroHtml = renderer.renderToHtml(GatewayView(makeCallbacks()));
    expect(zeroHtml).toContain('data-reset-state="empty"');
    expect(zeroHtml).toContain("Reset coupons remaining: 0");
    expect(zeroHtml).not.toContain("Reset coupon count unavailable");
  });
});

test("usage trend math prevents overshoot, validates payloads, and computes honest deltas", () => {
  // Sample cubic Bezier segments from a sharp peak-and-zero series.
  const pts = [
    { x: 0, y: 180 },
    { x: 50, y: 180 },
    { x: 100, y: 20 },
    { x: 150, y: 180 },
    { x: 200, y: 180 },
    { x: 250, y: 60 },
    { x: 300, y: 60 },
    { x: 350, y: 140 },
  ];
  const path = buildMonotonePath(pts);
  const segments = [...path.matchAll(/C\s*([\d.-]+)\s+([\d.-]+),\s*([\d.-]+)\s+([\d.-]+),\s*([\d.-]+)\s+([\d.-]+)/g)];
  expect(segments.length).toBe(pts.length - 1);
  for (let i = 0; i < segments.length; i += 1) {
    const p0 = pts[i];
    const p1 = pts[i + 1];
    const [, c1xs, c1ys, c2xs, c2ys, x1s, y1s] = segments[i];
    const c1y = Number(c1ys);
    const c2y = Number(c2ys);
    const y1 = Number(y1s);
    expect(Number(c1xs)).toBeGreaterThanOrEqual(p0.x);
    expect(Number(c2xs)).toBeLessThanOrEqual(p1.x);
    expect(Number(x1s)).toBeCloseTo(p1.x, 2);
    const minY = Math.min(p0.y, p1.y);
    const maxY = Math.max(p0.y, p1.y);
    for (let s = 0; s <= 20; s += 1) {
      const t = s / 20;
      const u = 1 - t;
      const y = u * u * u * p0.y + 3 * u * u * t * c1y + 3 * u * t * t * c2y + t * t * t * y1;
      expect(y).toBeGreaterThanOrEqual(minY - 0.01);
      expect(y).toBeLessThanOrEqual(maxY + 0.01);
    }
  }

  expect(buildMonotonePath([])).toBe("");
  expect(buildMonotonePath([{ x: 10, y: 20 }])).toBe("M 10 20");
  expect(buildMonotonePath([{ x: 0, y: 10 }, { x: 100, y: 40 }])).toBe("M 0 10 L 100 40");

  // Validation drops invalid payloads and mismatched previous arrays.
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

  // Delta calculations handle missing previous, zero previous, growth, decline, and flat.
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
    // 1. Full interactive trend with previous period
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

    expect(html).toContain('class="gw-trend-svg"');
    expect(html).toContain('class="gw-trend-line-curr"');
    expect(html).toContain('class="gw-trend-line-prev"');
    expect(html).toContain('class="gw-trend-endpoint-glow"');
    expect(html).toContain("var(--aqua)");
    expect(html).toContain("+25% vs prior");
    expect(html).toContain("Previous");
    expect(collectText(tree)).not.toContain("Hover chart or use");
    expect(html).toContain('aria-description="Hover chart or use left and right arrow keys to inspect buckets."');
    expect(html).not.toContain("Current (24h)");
    expect(html).toContain("gw-pane-title-link");

    // Keyboard navigation inspects specific buckets (current + previous + errors/retries)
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

    // Metric toggle switches between Requests and Tokens with accurate delta % & unit
    const tokensBtn = findNodes(GatewayView(callbacks), n => n.type === "button" && collectText(n).trim() === "Tokens")[0];
    tokensBtn?.props?.onClick?.({} as MouseEvent);
    expect(trendMetric.value).toBe("totalTokens");
    const tokensText = collectText(GatewayView(callbacks));
    expect(tokensText).toContain("5,000");
    expect(tokensText).toContain("tok");
    expect(tokensText).toContain("+25% vs prior");

    // Window switching never labels stale 24h data as 7d
    const sevenDayBtn = findNodes(GatewayView(callbacks), n => n.type === "button" && collectText(n).trim() === "7d")[0];
    sevenDayBtn?.props?.onClick?.({} as MouseEvent);
    expect(usageWindow.value).toBe("7d");
    expect(refreshes).toEqual(["7d"]);
    const transitionText = collectText(GatewayView(callbacks));
    expect(transitionText).toContain("Loading 7d · showing the confirmed 24h answer");
    expect(transitionText).toContain("Current");
    expect(transitionText).not.toContain("Current (24h)");
    expect(transitionText).not.toContain("Current (7d)");

    // 2. Omitted previous period omits dashed line and delta %
    usageWindow.value = "24h";
    setTrendMetric("requests");
    gatewaySnapshot.value = {
      ...gatewaySnapshot.value,
      usage: { ...gatewaySnapshot.value.usage, trend: { startMs: trend.startMs, stepMs: trend.stepMs, current: trend.current } },
    };
    const noPrevHtml = renderer.renderToHtml(GatewayView(callbacks));
    expect(noPrevHtml).not.toContain('class="gw-trend-line-prev"');
    expect(noPrevHtml).toContain("No prior period");

    // 3. Old daemon (missing trend) never draws fake SVG curve
    gatewaySnapshot.value = {
      ...gatewaySnapshot.value,
      usage: { ...gatewaySnapshot.value.usage, trend: undefined },
    };
    const oldDaemonHtml = renderer.renderToHtml(GatewayView(callbacks));
    expect(oldDaemonHtml).toContain("Trend series unavailable");
    expect(oldDaemonHtml).not.toContain('class="gw-trend-line-curr"');
    expect(oldDaemonHtml).toContain("50");

    // 4. Empty current trend buckets never draw fake SVG curve
    gatewaySnapshot.value = {
      ...gatewaySnapshot.value,
      usage: { ...gatewaySnapshot.value.usage, trend: { startMs: trend.startMs, stepMs: trend.stepMs, current: [] } },
    };
    const emptyTrendHtml = renderer.renderToHtml(GatewayView(callbacks));
    expect(emptyTrendHtml).toContain("No usage trend in this window");
    expect(emptyTrendHtml).not.toContain('class="gw-trend-line-curr"');

    // 5. All-zero buckets draw truthful zero baseline with no area fill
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
    expect(zeroHtml).toContain("No requests recorded in this 24h window");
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

test("Gateway Overview prioritizes attention plans and folds long lists cleanly", () => {
  const prevSnapshot = gatewaySnapshot.value;
  const prevSection = gatewaySection.value;
  gatewaySection.value = "overview";
  const healthy = (i: number) => ({
    id: `ok-${i}`,
    name: `Healthy ${i}`,
    state: "ready" as const,
    quotaWindows: [],
    quotaFreshness: "fresh" as const,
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
      id: `r-${i}`,
      name: `route-${i}`,
      family: "anthropic",
      priority: i * 10,
      enabled: i > 1,
      targets: [],
      fallback: false,
    })),
  };

  try {
    const html = renderer.renderToHtml(GatewayView(makeCallbacks()));
    expect(html.indexOf("Unhealthy Plan")).toBeGreaterThan(-1);
    expect(html.indexOf("Cooling Plan")).toBeGreaterThan(-1);
    expect(html.indexOf("Unhealthy Plan")).toBeLessThan(html.indexOf("Cooling Plan"));
    expect(html.indexOf("Cooling Plan")).toBeLessThan(html.indexOf("Healthy 1"));
    expect(html).toContain("+3 more plans");
    expect(html).toContain("+2 more routes");
    expect(html.indexOf("route-2")).toBeLessThan(html.indexOf("route-0") === -1 ? Number.MAX_SAFE_INTEGER : html.indexOf("route-0"));
  } finally {
    gatewaySnapshot.value = prevSnapshot;
    gatewaySection.value = prevSection;
  }
});

test("Gateway Plans & Overview render balances, window notes, local USD budgets, and quotaCredential", () => {
  const prevSnapshot = gatewaySnapshot.value;
  const prevSection = gatewaySection.value;
  const prevSelected = selectedPlanId.value;
  const plans = [
    {
      id: "deepseek",
      name: "deepseek",
      provider: "deepseek",
      state: "ready" as const,
      quotaBalance: "CNY 40.21",
      quotaWindows: [],
      quotaFreshness: "fresh" as const,
    },
    {
      id: "vercel",
      name: "vercel",
      provider: "vercel",
      state: "ready" as const,
      quotaBalance: "$0.00",
      quotaWindows: [{
        name: "Token Pass",
        remainingRatio: 0.781,
        state: "ok" as const,
        note: "$117.11 of $150.00 remaining",
        source: "provider",
      }],
      quotaFreshness: "fresh" as const,
    },
    {
      id: "openai",
      name: "openai",
      provider: "openai",
      state: "ready" as const,
      quotaCredential: "openai_admin_key",
      quotaWindows: [{
        name: "Monthly",
        remainingRatio: 0,
        state: "critical" as const,
        usedUsd: 100.46,
        maxUsd: 100,
        source: "ledger",
      }],
      quotaFreshness: "unknown" as const,
    },
  ];
  gatewaySnapshot.value = {
    ...fresh,
    plans,
  };

  try {
    gatewaySection.value = "overview";
    const overviewHtml = renderer.renderToHtml(GatewayView(makeCallbacks()));
    expect(overviewHtml).toContain("Balance · CNY 40.21");

    gatewaySection.value = "plans";
    selectedPlanId.value = "deepseek";
    const dsHtml = renderer.renderToHtml(GatewayView(makeCallbacks()));
    expect(dsHtml).toContain("Balance · CNY 40.21");
    expect(dsHtml).toContain("Metered balance reported by provider");
    expect(dsHtml).toContain("$117.11 of $150.00 remaining");
    expect(dsHtml).toContain("$100.46 / $100.00");

    selectedPlanId.value = "openai";
    const oaHtml = renderer.renderToHtml(GatewayView(makeCallbacks()));
    expect(oaHtml).toContain("openai_admin_key");
    expect(oaHtml).toContain("$100.46 / $100.00");
  } finally {
    gatewaySnapshot.value = prevSnapshot;
    gatewaySection.value = prevSection;
    selectedPlanId.value = prevSelected;
  }
});
