import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { createRuntime, type VNode } from "meowjsx";
import { createWebRenderer } from "meowjsx/web";
import { Table, type TableRow } from "meowtail/components";
import { componentContent } from "./component-content";
import { GatewayView } from "../src/blocks/gateway-view";
import {
  emptyAnswer,
  type GatewayCallbacks,
  type GatewaySnapshot,
  type UsageBucketView,
} from "../src/gateway-contract";
import { gatewayBusy, gatewaySnapshot, usageWindow } from "../src/gateway-store";
import { gatewaySection } from "../src/navigation";
import {
  usageFilter,
  usageRankingDimension,
  usageRankingExpanded,
  usageRankingSort,
  usageTableView,
} from "../src/blocks/gateway/usage";
import {
  buildRanking,
  cacheHitRate,
  filterBuckets,
  nonNegative,
  normalizeLabel,
  optionalNumber,
  shareWidth,
  sumOptional,
} from "../src/blocks/gateway/usage-model";
import { costCoverage, estimateCost, formatUsd, pricingAsOf, rateForModel } from "../src/blocks/gateway/usage-pricing";
import { getGateway } from "../src/preview-bridge";

const renderer = createWebRenderer(createRuntime());
const callbacks: GatewayCallbacks = {
  onSelect: () => {},
  onAction: async () => {},
  onResetQuota: async (plan, scope, dryRun) => ({ plan, scope, dryRun, redeemed: false, couponsAvailable: 0 }),
  onRefresh: async () => {},
};

const buckets: UsageBucketView[] = [
  {
    plan: "Alpha", model: "claude-sonnet", requests: 100, errors: 4, retries: 2,
    inputTokens: 10000, outputTokens: 5000, totalTokens: 15000, cacheHitRatio: 0.44,
  },
  {
    plan: "Alpha", model: "claude-haiku", requests: 30, errors: 1, retries: 1,
    inputTokens: 3000, outputTokens: 0, totalTokens: 3000, cacheHitRatio: 0.33,
  },
  {
    plan: "Beta", model: "claude-sonnet", requests: 20, errors: 0, retries: 0,
    inputTokens: 1000, outputTokens: 1000, totalTokens: 2000, cacheHitRatio: 0.2,
  },
];

function usageSnapshot(overrides: Partial<GatewaySnapshot["usage"]> = {}, snapshotOverrides: Partial<GatewaySnapshot> = {}): GatewaySnapshot {
  return {
    status: { enabled: true, listenAddr: ":23881", planCount: 2, healthyPlans: 2, routeCount: 1 },
    statusFreshness: "fresh",
    plans: [], plansFreshness: "fresh",
    routes: [], routesFreshness: "fresh",
    usage: {
      window: "24h",
      totals: {
        plan: "", model: "", requests: 150, retries: 3, errors: 5,
        inputTokens: 14000, outputTokens: 6000, totalTokens: 20000, cacheHitRatio: 0.4,
      },
      buckets,
      ...overrides,
    },
    usageFreshness: "fresh",
    ...snapshotOverrides,
  };
}

function withUsage<T>(snapshot: GatewaySnapshot, run: () => T): T {
  const prevSnapshot = gatewaySnapshot.value;
  const prevSection = gatewaySection.value;
  const prevBusy = gatewayBusy.value;
  const prevWindow = usageWindow.value;
  const prevDimension = usageRankingDimension.value;
  const prevSort = usageRankingSort.value;
  const prevFilter = usageFilter.value;
  const prevExpanded = usageRankingExpanded.value;
  const prevView = usageTableView.value;
  gatewaySnapshot.value = snapshot;
  gatewaySection.value = "usage";
  gatewayBusy.value = false;
  usageWindow.value = "24h";
  usageRankingDimension.value = "plans";
  usageRankingSort.value = "tokens";
  usageFilter.value = null;
  usageRankingExpanded.value = false;
  usageTableView.value = "usage";
  try {
    return run();
  } finally {
    gatewaySnapshot.value = prevSnapshot;
    gatewaySection.value = prevSection;
    gatewayBusy.value = prevBusy;
    usageWindow.value = prevWindow;
    usageRankingDimension.value = prevDimension;
    usageRankingSort.value = prevSort;
    usageFilter.value = prevFilter;
    usageRankingExpanded.value = prevExpanded;
    usageTableView.value = prevView;
  }
}

function collectText(node: unknown): string {
  if (typeof node === "string" || typeof node === "number") return String(node);
  if (!node || typeof node !== "object") return "";
  if (Array.isArray(node)) return node.map(collectText).join(" ");
  if ("value" in node) return collectText((node as { value: unknown }).value);
  if ("type" in node && typeof (node as { type?: unknown }).type === "function") {
    return collectText(componentContent(node as VNode));
  }
  if ("props" in node) {
    const props = (node as { props?: { children?: unknown } }).props;
    return collectText(props?.children);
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
      if (match(vnode)) results.push(vnode);
      visit(vnode.props?.children);
    }
  };
  visit(node);
  return results;
}

function buttonByText(tree: unknown, label: string, group?: string): VNode | undefined {
  return findNodes(tree, n => n.type === "button" &&
    collectText(n).trim() === label &&
    (!group || String(n.props?.class ?? "").includes(group)))[0];
}

function rankRows(tree: unknown): VNode[] {
  return findNodes(tree, n => n.type === "button" && String(n.props?.class ?? "").includes("gw-usage-rank-row"));
}

function rankCell(rows: VNode[], index: number, className: string): string {
  const cell = findNodes(rows[index], n => String(n.props?.class ?? "").includes(className))[0];
  return collectText(cell).trim();
}

function rankWidths(rows: VNode[]): string[] {
  return rows.map(row =>
    (findNodes(row, n => String(n.props?.class ?? "").includes("gw-usage-rank-fill"))[0]?.props?.style as { width?: string })?.width ?? "",
  );
}

function detailRows(tree: unknown): TableRow[] {
  const [table] = findNodes(tree, n => n.type === Table);
  return (table?.props?.rows as TableRow[] | undefined) ?? [];
}

function cellText(row: TableRow, index: number): string {
  return collectText(row.cells[index]).trim();
}

test("Gateway Usage ranking switches Plans/Models and Requests/Tokens with proportional values and percentages", () => {
  withUsage(usageSnapshot(), () => {
    const initial = GatewayView(callbacks);
    const initialRows = rankRows(initial);
    expect(initialRows).toHaveLength(2);
    expect(initialRows.map((_, i) => rankCell(initialRows, i, "gw-usage-rank-name")))
      .toEqual(["Alpha", "Beta"]);
    expect(initialRows.map((_, i) => rankCell(initialRows, i, "gw-usage-rank-value")))
      .toEqual(["18,000", "2,000"]);
    expect(initialRows.map((_, i) => rankCell(initialRows, i, "gw-usage-rank-pct")))
      .toEqual(["90%", "10%"]);
    expect(rankWidths(initialRows)).toEqual(["90%", "10%"]);
    expect(initialRows.every(row => row.props?.["data-dimension"] === "plans")).toBe(true);
    expect(initialRows.every(row => findNodes(row, n => String(n.props?.class ?? "").includes("gw-usage-rank-icon")).length === 1)).toBe(true);

    // Sorting by Requests uses request totals and request shares.
    buttonByText(initial, "Requests", "gw-usage-seg-btn")?.props?.onClick?.({} as MouseEvent);
    const byRequests = rankRows(GatewayView(callbacks));
    expect(byRequests.map((_, i) => rankCell(byRequests, i, "gw-usage-rank-value")))
      .toEqual(["130", "20"]);
    expect(byRequests.map((_, i) => rankCell(byRequests, i, "gw-usage-rank-pct")))
      .toEqual(["86.7%", "13.3%"]);
    expect(rankWidths(byRequests)).toEqual(["86.7%", "13.3%"]);

    // Switching to Models aggregates the same model across plans and keeps the sort choice.
    buttonByText(GatewayView(callbacks), "Models", "gw-usage-seg-btn")?.props?.onClick?.({} as MouseEvent);
    const modelsByRequests = rankRows(GatewayView(callbacks));
    expect(modelsByRequests.map((_, i) => rankCell(modelsByRequests, i, "gw-usage-rank-name")))
      .toEqual(["claude-sonnet", "claude-haiku"]);
    expect(modelsByRequests.map((_, i) => rankCell(modelsByRequests, i, "gw-usage-rank-value")))
      .toEqual(["120", "30"]);
    expect(rankWidths(modelsByRequests)).toEqual(["80%", "20%"]);
    expect(modelsByRequests.every(row => row.props?.["data-dimension"] === "models")).toBe(true);
    expect(modelsByRequests.every(row => findNodes(row, n => String(n.props?.class ?? "").includes("gw-usage-rank-icon")).length === 0)).toBe(true);
    expect(modelsByRequests.every(row => findNodes(row, n => String(n.props?.class ?? "").includes("gw-plan-icon")).length === 0)).toBe(true);

    buttonByText(GatewayView(callbacks), "Tokens", "gw-usage-seg-btn")?.props?.onClick?.({} as MouseEvent);
    const modelsByTokens = rankRows(GatewayView(callbacks));
    expect(modelsByTokens.map((_, i) => rankCell(modelsByTokens, i, "gw-usage-rank-value")))
      .toEqual(["17,000", "3,000"]);
    expect(modelsByTokens.map((_, i) => rankCell(modelsByTokens, i, "gw-usage-rank-pct")))
      .toEqual(["85%", "15%"]);
    expect(rankWidths(modelsByTokens)).toEqual(["85%", "15%"]);
  });
});

test("Gateway Usage ranking click filters the detail table with active state, chip clearing, and toggle-off", () => {
  withUsage(usageSnapshot(), () => {
    const initial = GatewayView(callbacks);
    expect(detailRows(initial)).toHaveLength(3);
    expect(buttonByText(initial, "Clear filter")).toBeUndefined();

    // Filter by Plan (aggregated Alpha rows) and surface an explicit clear action.
    rankRows(initial)[0]?.props?.onClick?.({} as MouseEvent);
    expect(usageFilter.value).toEqual({ dimension: "plans", key: "Alpha" });
    const filtered = GatewayView(callbacks);
    const activeRows = rankRows(filtered);
    expect(activeRows[0]?.props?.["aria-pressed"]).toBe("true");
    expect(activeRows[0]?.props?.["data-active"]).toBe("true");
    expect(String(activeRows[0]?.props?.class)).toContain("is-active");
    expect(activeRows[1]?.props?.["aria-pressed"]).toBe("false");
    expect(detailRows(filtered).map(row => cellText(row, 0))).toEqual(["Alpha", "Alpha"]);
    const chipLabel = findNodes(filtered, n => String(n.props?.class ?? "").includes("gw-usage-filter-label"))[0];
    expect(collectText(chipLabel).replace(/\s+/g, "")).toContain("Plan:Alpha");
    const clearBtn = buttonByText(filtered, "Clear filter ×");
    expect(clearBtn?.props?.["aria-label"]).toBe("Clear filter");
    const detailSection = findNodes(filtered, n => n.type === "section" && String(n.props?.class ?? "").includes("gw-usage-detail"))[0];
    expect(collectText(detailSection)).not.toContain("Beta");

    clearBtn?.props?.onClick?.({} as MouseEvent);
    expect(usageFilter.value).toBeNull();
    expect(detailRows(GatewayView(callbacks))).toHaveLength(3);

    // Clicking the active row again toggles the filter off.
    rankRows(GatewayView(callbacks))[1]?.props?.onClick?.({} as MouseEvent);
    expect(usageFilter.value).toEqual({ dimension: "plans", key: "Beta" });
    expect(detailRows(GatewayView(callbacks)).map(row => cellText(row, 0))).toEqual(["Beta"]);
    rankRows(GatewayView(callbacks))[1]?.props?.onClick?.({} as MouseEvent);
    expect(usageFilter.value).toBeNull();
    expect(detailRows(GatewayView(callbacks))).toHaveLength(3);

    // Switching dimension clears a filter that belongs to the previous dimension.
    rankRows(GatewayView(callbacks))[0]?.props?.onClick?.({} as MouseEvent);
    buttonByText(GatewayView(callbacks), "Models", "gw-usage-seg-btn")?.props?.onClick?.({} as MouseEvent);
    expect(usageFilter.value).toBeNull();
    const models = GatewayView(callbacks);
    expect(detailRows(models)).toHaveLength(3);
    expect(rankRows(models).every(row => row.props?.["aria-pressed"] === "false")).toBe(true);

    // Filtering by Model matches both plans using that model.
    rankRows(models)[0]?.props?.onClick?.({} as MouseEvent);
    expect(usageFilter.value).toEqual({ dimension: "models", key: "claude-sonnet" });
    const modelFiltered = GatewayView(callbacks);
    expect(detailRows(modelFiltered).map(row => cellText(row, 1))).toEqual(["claude-sonnet", "claude-sonnet"]);
    const modelChip = findNodes(modelFiltered, n => String(n.props?.class ?? "").includes("gw-usage-filter-label"))[0];
    expect(collectText(modelChip).replace(/\s+/g, "")).toContain("Model:claude-sonnet");
  });
});

test("Gateway Usage time-window switching updates all metrics, ranking, and detail table, and clears stale filters", () => {
  let refreshes = 0;
  const onRefresh = async () => { refreshes += 1; };
  withUsage(usageSnapshot(), () => {
    const initial = GatewayView({ ...callbacks, onRefresh });
    rankRows(initial)[0]?.props?.onClick?.({} as MouseEvent);
    expect(usageFilter.value?.key).toBe("Alpha");

    buttonByText(initial, "1h", "gw-usage-window")?.props?.onClick?.({} as MouseEvent);
    expect(usageWindow.value).toBe("1h");
    expect(refreshes).toBe(1);
    expect(usageFilter.value).toBeNull();

    const pending = GatewayView({ ...callbacks, onRefresh });
    expect(collectText(pending)).toContain("Showing the 24h answer · 1h selected");
    expect(detailRows(pending)).toHaveLength(3);

    gatewaySnapshot.value = usageSnapshot({
      window: "1h",
      totals: {
        plan: "", model: "", requests: 5, retries: 1, errors: 1,
        inputTokens: 300, outputTokens: 200, totalTokens: 500, cacheHitRatio: 0.1,
      },
      buckets: [{
        plan: "Gamma", model: "gpt-4o", requests: 5, errors: 1, retries: 1,
        inputTokens: 300, outputTokens: 200, totalTokens: 500,
      }],
    });
    const freshWindow = GatewayView({ ...callbacks, onRefresh });
    const totals = findNodes(freshWindow, n => n.type === "dl" && String(n.props?.class ?? "").includes("gw-usage-totals"))[0];
    expect(collectText(totals)).toContain("5");
    expect(collectText(totals)).toContain("500");
    expect(collectText(totals)).not.toContain("20,000");
    const freshRankRows = rankRows(freshWindow);
    expect(freshRankRows.map((_, i) => rankCell(freshRankRows, i, "gw-usage-rank-name")))
      .toEqual(["Gamma"]);
    expect(detailRows(freshWindow)).toHaveLength(1);
    expect(cellText(detailRows(freshWindow)[0], 0)).toBe("Gamma");
    expect(cellText(detailRows(freshWindow)[0], 1)).toBe("gpt-4o");
    expect(collectText(freshWindow)).not.toContain("Alpha");

    // If a stale filter is injected (e.g. by an external refresh), it does not hide live data.
    usageFilter.value = { dimension: "plans", key: "Alpha" };
    const reconciled = GatewayView(callbacks);
    expect(detailRows(reconciled)).toHaveLength(1);
    expect(buttonByText(reconciled, "Clear filter ×")).toBeUndefined();
  });
});

test("Gateway Usage handles empty data, legacy/missing fields, zero totals, and unknown plan/model", () => {
  withUsage(usageSnapshot({ buckets: [], totals: { ...usageSnapshot().usage.totals, requests: 0, retries: 0, errors: 0, totalTokens: 0 } }), () => {
    const tree = GatewayView(callbacks);
    expect(collectText(tree)).toContain(emptyAnswer("Usage buckets", "fresh", false));
    expect(rankRows(tree)).toHaveLength(0);
    expect(findNodes(tree, n => n.type === Table)).toHaveLength(0);
    const totals = findNodes(tree, n => n.type === "dl")[0];
    expect(collectText(totals)).toContain("—");
  });

  const legacy = [
    { plan: null, model: undefined, requests: 0, errors: 0, totalTokens: 0 },
    { plan: "", model: "   ", requests: -3, errors: Number.NaN, inputTokens: 0, outputTokens: 0, totalTokens: Number.POSITIVE_INFINITY },
  ] as unknown as UsageBucketView[];
  withUsage(usageSnapshot({ buckets: legacy, totals: { ...usageSnapshot().usage.totals, requests: 0, totalTokens: 0 } }), () => {
    const html = renderer.renderToHtml(GatewayView(callbacks));
    expect(html).not.toContain("undefined");
    expect(html).not.toContain("NaN");
    expect(html).not.toContain("Infinity");
    const rows = rankRows(GatewayView(callbacks));
    expect(rows).toHaveLength(1);
    expect(rankCell(rows, 0, "gw-usage-rank-name")).toBe("Unknown plan");
    expect(rankCell(rows, 0, "gw-usage-rank-value")).toBe("0");
    expect(rankCell(rows, 0, "gw-usage-rank-pct")).toBe("0%");
    expect(rankWidths(rows)).toEqual(["0%"]);
    expect(rankWidths(rows)[0]).toBe(shareWidth(0));
    expect(detailRows(GatewayView(callbacks))).toHaveLength(2);
    expect(cellText(detailRows(GatewayView(callbacks))[0], 0)).toBe("Unknown plan");
    expect(cellText(detailRows(GatewayView(callbacks))[0], 1)).toBe("Unknown model");
    expect(cellText(detailRows(GatewayView(callbacks))[1], 2)).toBe("—");
  });

  expect(nonNegative(-4)).toBe(0);
  expect(nonNegative(Number.NaN)).toBe(0);
  expect(normalizeLabel("  ", "Unknown model")).toBe("Unknown model");
  expect(buildRanking([], "plans", "tokens")).toEqual([]);
  expect(filterBuckets(buckets, null)).toHaveLength(3);
});

test("Gateway Usage caps long rankings for the 1040x660 fold, supports Show all, and disables controls when busy", () => {
  const many: UsageBucketView[] = Array.from({ length: 9 }, (_, index) => ({
    plan: `Plan-${index + 1}`, model: `model-${index + 1}`, requests: 20 - index,
    errors: 0, retries: 0, inputTokens: 0, outputTokens: 0, totalTokens: (20 - index) * 100,
  }));
  withUsage(usageSnapshot({ buckets: many }), () => {
    expect(rankRows(GatewayView(callbacks))).toHaveLength(6);
    const showAll = buttonByText(GatewayView(callbacks), "Show all 9 plans");
    expect(showAll?.props?.["aria-expanded"]).toBe("false");
    showAll?.props?.onClick?.({} as MouseEvent);
    expect(rankRows(GatewayView(callbacks))).toHaveLength(9);
    buttonByText(GatewayView(callbacks), "Show fewer")?.props?.onClick?.({} as MouseEvent);
    expect(rankRows(GatewayView(callbacks))).toHaveLength(6);

    gatewayBusy.value = true;
    const busyTree = GatewayView(callbacks);
    expect(findNodes(busyTree, n => n.type === "button" && String(n.props?.class ?? "").includes("gw-usage-window"))
      .every(b => b.props?.disabled === true)).toBe(true);
    expect(findNodes(busyTree, n => n.type === "button" && String(n.props?.class ?? "").includes("gw-usage-seg-btn"))
      .every(b => b.props?.disabled === true)).toBe(true);
    expect(rankRows(busyTree).every(b => b.props?.disabled === true)).toBe(true);
  });
});

test("Gateway Usage CSS keeps the single surface, 16px PlanIcon slot, tabular numerals, and narrow-viewport layout", () => {
  const css = readFileSync(new URL("../src/blocks/gateway/usage.css", import.meta.url), "utf8");
  const source = readFileSync(new URL("../src/blocks/gateway/usage.tsx", import.meta.url), "utf8");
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
  expect(css).toContain("#cb-pearl .gw-usage-rank-icon {\n  display: inline-flex;\n  align-items: center;\n  justify-content: center;\n  width: 16px;");
  expect(css).toContain("font-variant-numeric: tabular-nums;");
  expect(css).toContain("font-style: normal;");
  expect(css).toContain("minmax(110px, 25%)");
  expect(css).toContain("@media (max-width: 640px)");
  expect(css).toContain("color-mix(in srgb, var(--aqua) 55%, var(--mark))");
  expect(css).toContain("#cb-pearl .gw-usage.gw-usage-layout {\n  gap: 22px;\n}");
  expect(css).toContain("#cb-pearl .gw-usage .gw-section-bar.gw-usage-bar {");
  expect(source).toContain("PlanIcon");
  expect(source).not.toContain("gw-card");
  expect(source).not.toMatch(/\p{Script=Han}/u);
});

function summaryText(tree: unknown): string {
  const dl = findNodes(tree, n => n.type === "dl" && String(n.props?.class ?? "").includes("gw-usage-totals"))[0];
  return collectText(dl).replace(/\s+/g, " ");
}

function detailColumns(tree: unknown): readonly { id: string; header: string; align?: string; width?: number }[] {
  const [table] = findNodes(tree, n => n.type === Table);
  return (table?.props?.columns as readonly { id: string; header: string; align?: string; width?: number }[]) ?? [];
}

const richBuckets: UsageBucketView[] = [
  {
    plan: "Alpha", model: "claude-sonnet-4-5", requests: 80, errors: 2, retries: 3,
    inputTokens: 1_000_000, outputTokens: 200_000, totalTokens: 1_920_000,
    cacheReadTokens: 500_000, cacheWriteTokens: 200_000, reasoningTokens: 40_000,
    avgTtftMs: 320, avgDurationMs: 1_840, avgTokensPerSec: 42.5,
  },
  {
    plan: "Beta", model: "gpt-4.1-mini", requests: 20, errors: 0, retries: 1,
    inputTokens: 1_000_000, outputTokens: 200_000, totalTokens: 1_700_000,
    cacheReadTokens: 500_000, reasoningTokens: 50_000,
    avgTtftMs: 210, avgDurationMs: 980, avgTokensPerSec: 96.4,
  },
];

function richSnapshot(overrides: Partial<GatewaySnapshot["usage"]> = {}): GatewaySnapshot {
  return usageSnapshot({
    window: "24h",
    totals: {
      plan: "", model: "", requests: 100, retries: 4, errors: 2,
      inputTokens: 2_000_000, outputTokens: 400_000, totalTokens: 3_620_000,
      cacheReadTokens: 1_000_000, cacheHitRatio: 0.99,
      // Backend sample-weighted aggregates: NOT the simple mean (42.5 + 96.4) / 2 = 69.45.
      avgTokensPerSec: 64.2, avgTtftMs: 415, avgDurationMs: 1_670,
    },
    buckets: richBuckets,
    ...overrides,
  });
}

test("Gateway Usage 4-group summary uses backend-weighted speed, cache hit denominator, and — for absent fields", () => {
  withUsage(richSnapshot(), () => {
    const text = summaryText(GatewayView(callbacks));
    expect(text).toContain("Total Tokens 3,620,000");
    expect(text).toContain("Requests 100");
    expect(text).toContain("Generation Speed 64.2 tok/s");
    expect(text).toContain("TTFT 415 ms");
    expect(text).toContain("Cache Read Hit Rate 33.3%");
    expect(text).toContain("Cache Read Tokens 1,000,000");
    expect(text).toContain("API-Equivalent Estimate $7.67");
    expect(text).toContain("Coverage 2 / 2 · Priced");
    expect(text).not.toContain("69.5 tok/s");
    expect(text).not.toContain("99%");
    const health = findNodes(GatewayView(callbacks), n => String(n.props?.class ?? "").includes("gw-usage-health"))[0];
    expect(collectText(health).replace(/\s+/g, " ")).toContain("Retries 4");
    expect(collectText(health).replace(/\s+/g, " ")).toContain("Errors 2");

    // Missing/null optional fields are never coerced to zero.
    gatewaySnapshot.value = richSnapshot({
      totals: {
        ...richSnapshot().usage.totals,
        avgTokensPerSec: undefined,
        avgTtftMs: null as unknown as number,
        cacheReadTokens: undefined,
      },
    });
    const missing = summaryText(GatewayView(callbacks));
    expect(missing).toContain("Generation Speed —");
    expect(missing).toContain("TTFT —");
    expect(missing).toContain("Cache Read Hit Rate —");
    expect(missing).toContain("Cache Read Tokens —");
    expect(missing).toContain("2 / 2 · Priced");
    expect(missing).not.toContain("0 tok/s");
    expect(missing).not.toContain("0 ms");
  });

  // Cache hit rate formula: cacheReadTokens / (inputTokens + cacheReadTokens).
  expect(cacheHitRate(100, 300)).toBe(0.75);
  expect(cacheHitRate(0, 0)).toBeNull();
  expect(cacheHitRate(100, undefined)).toBeNull();
  expect(cacheHitRate(null, 300)).toBeNull();
  expect(cacheHitRate(100, -1)).toBeNull();
  expect(optionalNumber(undefined)).toBeNull();
  expect(optionalNumber(null)).toBeNull();
  expect(optionalNumber(Number.NaN)).toBeNull();
  expect(optionalNumber(-5)).toBeNull();
  expect(optionalNumber(0)).toBe(0);
  expect(sumOptional(richBuckets, "cacheWriteTokens")).toBeNull();
});

test("Gateway Usage pricing uses exact public rates, 1.25x Claude cache write, and no double-counting", () => {
  // OpenAI: inputTokens excludes cached reads and outputTokens includes reasoning tokens.
  expect(estimateCost({
    plan: "p", model: "gpt-4.1-mini", requests: 1, errors: 0,
    inputTokens: 1_000_000, cacheReadTokens: 500_000, outputTokens: 200_000,
    reasoningTokens: 50_000, totalTokens: 1_750_000,
  }).usd).toBeCloseTo(0.77, 8);

  expect(rateForModel("gpt-5.4")?.inputPerM).toBe(2.5);
  expect(rateForModel("gpt-5.4")?.cacheReadPerM).toBe(0.25);
  expect(rateForModel("gpt-5.4")?.outputPerM).toBe(15);
  expect(rateForModel("gpt-5.4-mini")?.outputPerM).toBe(4.5);
  expect(rateForModel("gpt-5-mini")?.inputPerM).toBe(0.25);
  expect(rateForModel("gpt-5.2")?.outputPerM).toBe(14);

  // Anthropic Claude: 5-min cache write = 1.25 * $3 = $3.75 per 1M; reasoning stays in output.
  const claude = estimateCost({
    plan: "p", model: "claude-sonnet-4-5", requests: 1, errors: 0,
    inputTokens: 1_000_000, cacheReadTokens: 500_000, cacheWriteTokens: 200_000,
    outputTokens: 200_000, reasoningTokens: 40_000, totalTokens: 1_940_000,
  });
  expect(claude.usd).toBeCloseTo(6.90, 8);
  expect(claude.basis).toContain("1.25× 5-min cache write");
  expect(rateForModel("claude-sonnet-4-6")?.inputPerM).toBe(3);
  expect(rateForModel("claude-haiku-4-5")?.outputPerM).toBe(5);
  expect(rateForModel("claude-opus-4-6")?.inputPerM).toBe(5);

  // Exact Bedrock / Vertex Sonnet 4.5 aliases found in this repo.
  for (const alias of ["us.anthropic.claude-sonnet-4-5-v1", "claude-sonnet-4-5@20250929", "anthropic.claude-sonnet-4-5-20250929-v1:0"]) {
    const estimate = estimateCost({
      plan: "p", model: alias, requests: 1, errors: 0,
      inputTokens: 100_000, cacheReadTokens: 20_000, cacheWriteTokens: 10_000,
      outputTokens: 10_000, totalTokens: 140_000,
    });
    expect(estimate.usd).toBeCloseTo(0.4935, 8);
    expect(estimate.status).toBe("priced");
  }

  // Unknown models and missing token fields are never guessed or coerced to zero.
  expect(rateForModel("gpt-5.4-turbo-preview")).toBeNull();
  expect(estimateCost({ plan: "p", model: "mystery-model-v9", requests: 1, errors: 0,
    inputTokens: 1000, cacheReadTokens: 100, outputTokens: 100, totalTokens: 1200 }).status).toBe("unpriced");
  expect(estimateCost({ plan: "p", model: "gpt-4.1-mini", requests: 1, errors: 0,
    inputTokens: 1000, outputTokens: 100, totalTokens: 1100 })).toMatchObject({
    status: "unpriced", usd: null, basis: "Unpriced · missing token fields",
  });

  expect(formatUsd(null)).toBe("—");
  expect(formatUsd(undefined)).toBe("—");
  expect(formatUsd(0)).toBe("$0.00");
  expect(formatUsd(0.0099)).toBe("<$0.01");
  expect(formatUsd(0.01)).toBe("$0.01");
  expect(formatUsd(8.67)).toBe("$8.67");
  expect(costCoverage([]).label).toBe("—");
  expect(costCoverage([{ usd: null, card: null, status: "unpriced", basis: "" }]).label).toBe("0 / 1 · Unpriced");
  expect(costCoverage([
    { usd: 0.77, card: null, status: "priced", basis: "" },
    { usd: null, card: null, status: "unpriced", basis: "" },
  ]).label).toBe("1 / 2 · Partial");
});

test("Gateway Usage renders Partial and Unpriced coverage states with methodology disclosure", () => {
  const unknown = {
    plan: "Beta", model: "future-model-unknown", requests: 5, errors: 0,
    inputTokens: 10_000, cacheReadTokens: 2_000, outputTokens: 1_000, totalTokens: 13_000,
  };
  withUsage(richSnapshot({ buckets: [...richBuckets, unknown] }), () => {
    const tree = GatewayView(callbacks);
    const text = summaryText(tree);
    // 6.90 + 0.77 = 7.67 across 3 rows (2 priced).
    expect(text).toContain("API-Equivalent Estimate $7.67");
    expect(text).toContain("Coverage 2 / 3 · Partial");
    const html = renderer.renderToHtml(tree);
    expect(html).toContain(pricingAsOf);
    expect(html).toContain("https://developers.openai.com/api/docs/models/");
    expect(html).toContain("https://platform.claude.com/docs/en/about-claude/pricing");
    expect(html).toContain("1.25×");
    expect(html).toContain("not actual billing");
    buttonByText(tree, "Cost", "gw-usage-seg-btn")?.props?.onClick?.({} as MouseEvent);
    const costRows = detailRows(GatewayView(callbacks));
    expect(costRows).toHaveLength(3);
    expect(cellText(costRows[0], 2)).toBe("$6.90");
    expect(cellText(costRows[0], 4)).toContain("1.25× 5-min cache write");
    expect(cellText(costRows[1], 2)).toBe("$0.77");
    expect(cellText(costRows[2], 2)).toBe("—");
    expect(cellText(costRows[2], 4)).toBe("Unpriced · no exact rate");
  });

  withUsage(richSnapshot({ buckets: [unknown] }), () => {
    const text = summaryText(GatewayView(callbacks));
    expect(text).toContain("API-Equivalent Estimate —");
    expect(text).toContain("Coverage 0 / 1 · Unpriced");
  });
});

test("Gateway Usage detail column groups switch Usage, Performance, and Cost without crowding at 1040px", () => {
  withUsage(richSnapshot(), () => {
    const initial = GatewayView(callbacks);
    expect(detailColumns(initial).map(c => c.header)).toEqual([
      "Plan", "Model", "Requests", "Tokens", "Input", "Output", "Reasoning",
      "Cache Read", "Cache Write", "Retries", "Errors",
    ]);
    expect(detailColumns(initial).reduce((s, c) => s + (c.width ?? 0), 0)).toBeLessThanOrEqual(978);
    expect(detailColumns(initial).filter(c => c.align === "end").length).toBe(9);
    const usageRows = detailRows(initial);
    expect(cellText(usageRows[0], 6)).toBe("40,000");
    expect(cellText(usageRows[0], 7)).toBe("500,000");
    expect(cellText(usageRows[0], 8)).toBe("200,000");
    expect(cellText(usageRows[0], 9)).toBe("3");
    expect(cellText(usageRows[0], 10)).toBe("2");

    buttonByText(initial, "Performance", "gw-usage-seg-btn")?.props?.onClick?.({} as MouseEvent);
    const perf = GatewayView(callbacks);
    expect(detailColumns(perf).map(c => c.header)).toEqual([
      "Plan", "Model", "Requests", "Speed (tok/s)", "TTFT", "Avg duration",
    ]);
    expect(detailColumns(perf).reduce((s, c) => s + (c.width ?? 0), 0)).toBeLessThanOrEqual(978);
    const perfRows = detailRows(perf);
    expect(cellText(perfRows[0], 3)).toBe("42.5 tok/s");
    expect(cellText(perfRows[0], 4)).toBe("320 ms");
    expect(cellText(perfRows[0], 5)).toBe("1,840 ms");
    expect(cellText(perfRows[1], 3)).toBe("96.4 tok/s");

    buttonByText(perf, "Cost", "gw-usage-seg-btn")?.props?.onClick?.({} as MouseEvent);
    const cost = GatewayView(callbacks);
    expect(detailColumns(cost).map(c => c.header)).toEqual([
      "Plan", "Model", "API-Eq. USD", "Total tokens", "Pricing basis",
    ]);
    expect(detailColumns(cost).reduce((s, c) => s + (c.width ?? 0), 0)).toBeLessThanOrEqual(978);
    expect(cellText(detailRows(cost)[0], 2)).toBe("$6.90");
    expect(cellText(detailRows(cost)[1], 2)).toBe("$0.77");
  });
});

test("Gateway Usage filter scope labels scoped numbers and never averages per-row averages", () => {
  withUsage(richSnapshot(), () => {
    const initial = GatewayView(callbacks);
    expect(summaryText(initial)).toContain("Generation Speed 64.2 tok/s");
    expect(summaryText(initial)).toContain("TTFT 415 ms");

    rankRows(initial)[0]?.props?.onClick?.({} as MouseEvent);
    const scoped = GatewayView(callbacks);
    const text = collectText(scoped).replace(/\s+/g, " ");
    expect(text).toContain("Filtered scope: Plan · Alpha");
    expect(summaryText(scoped)).toContain("Total Tokens 1,920,000");
    expect(summaryText(scoped)).toContain("Requests 80");
    expect(summaryText(scoped)).toContain("Generation Speed —");
    expect(summaryText(scoped)).toContain("TTFT —");
    expect(summaryText(scoped)).toContain("Cache Read Hit Rate 33.3%");
    expect(summaryText(scoped)).toContain("API-Equivalent Estimate $6.90");
    expect(summaryText(scoped)).toContain("Coverage 1 / 1 · Priced");
    expect(text).not.toContain("69.5 tok/s");
    expect(detailRows(scoped).map(row => cellText(row, 0))).toEqual(["Alpha"]);

    const scopeBanner = findNodes(scoped, n => String(n.props?.class ?? "").includes("gw-usage-scope"))[0];
    const scopeClear = findNodes(scopeBanner, n => n.type === "button")[0];
    scopeClear?.props?.onClick?.({} as MouseEvent);
    expect(usageFilter.value).toBeNull();
    expect(summaryText(GatewayView(callbacks))).toContain("Generation Speed 64.2 tok/s");
  });
});

test("Preview bridge usage fixture carries optional performance/token fields while preserving counts and totals", async () => {
  const gw = await getGateway("24h");
  expect(gw.usage.buckets).toHaveLength(4);
  const sum = (field: "requests" | "totalTokens" | "inputTokens" | "outputTokens" | "cacheReadTokens") =>
    gw.usage.buckets.reduce((total, bucket) => total + (bucket[field] ?? 0), 0);
  expect(gw.usage.totals.requests).toBe(sum("requests"));
  expect(gw.usage.totals.totalTokens).toBe(sum("totalTokens"));
  expect(gw.usage.totals.inputTokens).toBe(sum("inputTokens"));
  expect(gw.usage.totals.cacheReadTokens).toBe(sum("cacheReadTokens"));
  expect(gw.usage.buckets.every(b => typeof b.avgTtftMs === "number" &&
    typeof b.avgDurationMs === "number" && typeof b.avgTokensPerSec === "number" &&
    typeof b.cacheReadTokens === "number")).toBe(true);
  const weightedTtft = gw.usage.buckets.reduce((acc, b) => acc + (b.avgTtftMs ?? 0) * b.requests, 0) / sum("requests");
  expect(gw.usage.totals.avgTtftMs).toBeCloseTo(weightedTtft, 6);
  expect(gw.usage.totals.avgTokensPerSec).toBeGreaterThan(0);
  const expectedRatio = (gw.usage.totals.cacheReadTokens ?? 0) /
    (gw.usage.totals.inputTokens + (gw.usage.totals.cacheReadTokens ?? 0));
  expect(cacheHitRate(gw.usage.totals.inputTokens, gw.usage.totals.cacheReadTokens)).toBeCloseTo(expectedRatio, 6);
  expect(gw.usage.totals.cacheHitRatio).toBeCloseTo(expectedRatio, 6);
  for (const bucket of gw.usage.buckets) {
    const expectedBucketTotal =
      bucket.inputTokens +
      bucket.outputTokens +
      (bucket.cacheReadTokens ?? 0) +
      (bucket.cacheWriteTokens ?? 0) +
      (bucket.reasoningTokens ?? 0);
    expect(bucket.totalTokens).toBe(expectedBucketTotal);
    expect(bucket.cacheHitRatio).toBeCloseTo(
      (bucket.cacheReadTokens ?? 0) / (bucket.inputTokens + (bucket.cacheReadTokens ?? 0)),
      6,
    );
  }
});

test("Gateway Usage renders PlanIcon from matched plan objects in Plans ranking and detail breakdown, never in Models ranking", async () => {
  const gw = await getGateway("24h");
  withUsage(gw, () => {
    const plansTree = GatewayView(callbacks);
    const planRankingHtml = rankRows(plansTree).map(row => renderer.renderToHtml(row)).join("\n");
    expect(planRankingHtml).toContain('data-provider="anthropic"');
    expect(planRankingHtml).toContain('data-provider="bedrock"');
    expect(planRankingHtml).toContain('data-provider="openai"');
    expect(planRankingHtml).toContain('data-provider="vertex"');

    const detailHtml = renderer.renderToHtml(plansTree);
    expect(detailHtml).toContain("gw-usage-plan-cell");

    buttonByText(plansTree, "Models", "gw-usage-seg-btn")?.props?.onClick?.({} as MouseEvent);
    const modelRankingHtml = rankRows(GatewayView(callbacks)).map(row => renderer.renderToHtml(row)).join("\n");
    expect(modelRankingHtml).not.toContain("gw-plan-icon");
    expect(modelRankingHtml).not.toContain("gw-usage-rank-icon");
  });
});
