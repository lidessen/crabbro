import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { createRuntime, type VNode } from "meowjsx";
import { createWebRenderer } from "meowjsx/web";
import { componentContent, snapshotVNode } from "./component-content";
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
  usageDetailPair,
  usageDrillGroup,
  usageDrillQuery,
  usageDrillSortDir,
  usageDrillSortKey,
  usagePerspective,
  usageQuery,
  usageSortDir,
  usageSortKey,
} from "../src/blocks/gateway/usage";
import {
  aggregateWeightedLatency,
  aggregateWeightedSpeed,
  buildUsageGroups,
  cacheHitRate,
  filterAndSortDrilldownPairs,
  formatCompactTokens,
  nonNegative,
  normalizeLabel,
  optionalNumber,
  resolvePlanDisplayName,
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
    plan: "Alpha", model: "claude-sonnet-4-5", requests: 100, errors: 4, retries: 2,
    inputTokens: 10_000, outputTokens: 5_000, totalTokens: 15_000,
    cacheReadTokens: 4_000, cacheWriteTokens: 1_000, reasoningTokens: 500,
    avgTokensPerSec: 40, avgTtftMs: 320, avgDurationMs: 1_400,
    ttftSamples: 100, durationSamples: 100, genTokens: 4_000, genMs: 100_000,
  },
  {
    plan: "Alpha", model: "claude-haiku-4-5", requests: 30, errors: 1, retries: 1,
    inputTokens: 3_000, outputTokens: 0, totalTokens: 3_000,
    cacheReadTokens: 3_000, cacheWriteTokens: 0,
    avgTokensPerSec: 85, avgTtftMs: 140, avgDurationMs: 620,
    ttftSamples: 30, durationSamples: 30, genTokens: 850, genMs: 10_000,
  },
  {
    plan: "Beta", model: "gpt-4.1-mini", requests: 20, errors: 0, retries: 0,
    inputTokens: 1_000, outputTokens: 1_000, totalTokens: 2_000,
    cacheReadTokens: 250,
    avgTokensPerSec: 120, avgTtftMs: 190, avgDurationMs: 410,
    ttftSamples: 20, durationSamples: 20, genTokens: 1_200, genMs: 10_000,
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
        inputTokens: 14_000, outputTokens: 6_000, totalTokens: 20_000,
        cacheReadTokens: 7_250, cacheHitRatio: 0.4,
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
  const prevPerspective = usagePerspective.value;
  const prevSortKey = usageSortKey.value;
  const prevSortDir = usageSortDir.value;
  const prevQuery = usageQuery.value;
  const prevDrillGroup = usageDrillGroup.value;
  const prevDrillQuery = usageDrillQuery.value;
  const prevDrillSortKey = usageDrillSortKey.value;
  const prevDrillSortDir = usageDrillSortDir.value;
  const prevDetailPair = usageDetailPair.value;
  gatewaySnapshot.value = snapshot;
  gatewaySection.value = "usage";
  gatewayBusy.value = false;
  usageWindow.value = "24h";
  usagePerspective.value = "plans";
  usageSortKey.value = "tokens";
  usageSortDir.value = "desc";
  usageQuery.value = "";
  usageDrillGroup.value = null;
  usageDrillQuery.value = "";
  usageDrillSortKey.value = "tokens";
  usageDrillSortDir.value = "desc";
  usageDetailPair.value = null;
  try {
    return run();
  } finally {
    gatewaySnapshot.value = prevSnapshot;
    gatewaySection.value = prevSection;
    gatewayBusy.value = prevBusy;
    usageWindow.value = prevWindow;
    usagePerspective.value = prevPerspective;
    usageSortKey.value = prevSortKey;
    usageSortDir.value = prevSortDir;
    usageQuery.value = prevQuery;
    usageDrillGroup.value = prevDrillGroup;
    usageDrillQuery.value = prevDrillQuery;
    usageDrillSortKey.value = prevDrillSortKey;
    usageDrillSortDir.value = prevDrillSortDir;
    usageDetailPair.value = prevDetailPair;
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
      const snap = snapshotVNode(vnode);
      if (match(snap)) results.push(snap);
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

function sortButton(tree: unknown, key: string): VNode | undefined {
  return findNodes(tree, n => n.type === "button" && n.props?.["data-sort-key"] === key)[0];
}

function breakdownRows(tree: unknown): VNode[] {
  return findNodes(tree, n => n.type === "button" && String(n.props?.class ?? "").includes("gw-usage-row"));
}

function crumbButtons(tree: unknown): VNode[] {
  return findNodes(tree, n => n.type === "button" && String(n.props?.class ?? "").includes("gw-usage-crumb-btn"));
}

function rowPrimary(row: VNode): string {
  const el = findNodes(row, n => String(n.props?.class ?? "").includes("gw-usage-identity-primary"))[0];
  return collectText(el).trim();
}

function rowSecondary(row: VNode): string {
  const el = findNodes(row, n => String(n.props?.class ?? "").includes("gw-usage-identity-meta"))[0];
  return collectText(el).trim();
}

function rowBarWidths(rows: VNode[]): string[] {
  return rows.map(row =>
    (findNodes(row, n => String(n.props?.class ?? "").includes("gw-usage-bar-fill"))[0]?.props?.style as { width?: string })?.width ?? "",
  );
}

function summaryText(tree: unknown): string {
  const dl = findNodes(tree, n => n.type === "dl" && String(n.props?.class ?? "").includes("gw-usage-totals"))[0];
  return collectText(dl).replace(/\s+/g, " ");
}

test("Gateway Usage breakdown aggregates by Plans/Models, sorts by every column, and toggles asc/desc", () => {
  withUsage(usageSnapshot(), () => {
    const initial = GatewayView(callbacks);
    const initialRows = breakdownRows(initial);
    // Default Plans perspective aggregates Alpha's 2 models into 1 row + Beta's 1 row.
    expect(initialRows).toHaveLength(2);
    expect(initialRows.map(rowPrimary)).toEqual(["Alpha", "Beta"]);
    expect(initialRows.map(rowSecondary)).toEqual(["2 models", "gpt-4.1-mini"]);
    expect(rowBarWidths(initialRows)).toEqual(["90%", "10%"]);
    expect(initialRows.every(row => findNodes(row, n => String(n.props?.class ?? "").includes("gw-usage-row-icon")).length === 1)).toBe(true);
    expect(collectText(sortButton(initial, "name")).trim()).toBe("Plan");

    const colHeads = findNodes(initial, n => n.props?.role === "columnheader");
    expect(colHeads[0]?.props?.["aria-sort"]).toBe("none");
    expect(colHeads[1]?.props?.["aria-sort"]).toBe("descending");

    // Clicking active sort column (Tokens) toggles to ascending.
    sortButton(initial, "tokens")?.props?.onClick?.({} as MouseEvent);
    const ascTokens = GatewayView(callbacks);
    expect(findNodes(ascTokens, n => n.props?.role === "columnheader")[1]?.props?.["aria-sort"]).toBe("ascending");
    expect(breakdownRows(ascTokens).map(rowPrimary)).toEqual(["Beta", "Alpha"]);

    // Clicking Speed sorts descending by weighted speed (Beta 120 > Alpha 44.1).
    sortButton(ascTokens, "speed")?.props?.onClick?.({} as MouseEvent);
    expect(breakdownRows(GatewayView(callbacks)).map(rowPrimary)).toEqual(["Beta", "Alpha"]);

    // Clicking Cache sorts descending by recomputed cache hit rate (Alpha 7000/20000=35% > Beta 250/1250=20%).
    sortButton(GatewayView(callbacks), "cache")?.props?.onClick?.({} as MouseEvent);
    expect(breakdownRows(GatewayView(callbacks)).map(rowPrimary)).toEqual(["Alpha", "Beta"]);

    // Clicking Est. Cost sorts descending by summed estimated USD (Alpha > Beta).
    sortButton(GatewayView(callbacks), "cost")?.props?.onClick?.({} as MouseEvent);
    expect(breakdownRows(GatewayView(callbacks)).map(rowPrimary)).toEqual(["Alpha", "Beta"]);

    // Clicking Requests sorts descending (Alpha 130 > Beta 20).
    sortButton(GatewayView(callbacks), "requests")?.props?.onClick?.({} as MouseEvent);
    expect(breakdownRows(GatewayView(callbacks)).map(rowPrimary)).toEqual(["Alpha", "Beta"]);

    // Switching to Models perspective aggregates by full model ID and shows 3 distinct models.
    buttonByText(GatewayView(callbacks), "Models", "gw-usage-seg-btn")?.props?.onClick?.({} as MouseEvent);
    const modelsTree = GatewayView(callbacks);
    expect(collectText(sortButton(modelsTree, "name")).trim()).toBe("Model");
    const modelRows = breakdownRows(modelsTree);
    expect(modelRows).toHaveLength(3);
    expect(modelRows.map(rowPrimary)).toEqual(["claude-sonnet-4-5", "claude-haiku-4-5", "gpt-4.1-mini"]);
    expect(modelRows.map(rowSecondary)).toEqual(["Alpha", "Alpha", "Beta"]);

    // Sorting by Name defaults to ascending and orders by model in Models perspective.
    sortButton(modelsTree, "name")?.props?.onClick?.({} as MouseEvent);
    const nameSorted = GatewayView(callbacks);
    expect(findNodes(nameSorted, n => n.props?.role === "columnheader")[0]?.props?.["aria-sort"]).toBe("ascending");
    expect(breakdownRows(nameSorted).map(rowPrimary)).toEqual([
      "claude-haiku-4-5", "claude-sonnet-4-5", "gpt-4.1-mini",
    ]);
  });
});

test("Gateway Usage search filters at sub-item level while preserving full-window share bars and clear actions", () => {
  withUsage(usageSnapshot(), () => {
    const initial = GatewayView(callbacks);
    expect(collectText(findNodes(initial, n => String(n.props?.class ?? "").includes("gw-usage-count"))[0]).trim()).toBe("2");
    expect(findNodes(initial, n => String(n.props?.class ?? "").includes("gw-usage-search-clear"))).toHaveLength(0);

    // Filter by plan name.
    const input = findNodes(initial, n => n.type === "input" && String(n.props?.class ?? "").includes("gw-usage-search-input"))[0];
    input?.props?.onInput?.({ currentTarget: { value: "beta" } } as unknown as Event);
    const betaTree = GatewayView(callbacks);
    expect(collectText(findNodes(betaTree, n => String(n.props?.class ?? "").includes("gw-usage-count"))[0]).trim()).toBe("1 / 2");
    const betaRows = breakdownRows(betaTree);
    expect(betaRows).toHaveLength(1);
    expect(rowPrimary(betaRows[0])).toBe("Beta");
    expect(rowSecondary(betaRows[0])).toBe("gpt-4.1-mini");
    // Share stays relative to the full window (2,000 / 20,000 = 10%), not 100%.
    expect(rowBarWidths(betaRows)).toEqual(["10%"]);

    // Clear button restores all rows.
    const clearBtn = findNodes(betaTree, n => String(n.props?.class ?? "").includes("gw-usage-search-clear"))[0];
    expect(clearBtn?.props?.["aria-label"]).toBe("Clear search");
    clearBtn?.props?.onClick?.({} as MouseEvent);
    expect(usageQuery.value).toBe("");
    expect(breakdownRows(GatewayView(callbacks))).toHaveLength(2);

    // Filter by model substring filters Alpha's children to just claude-haiku-4-5, keeping full-window share (15%).
    usageQuery.value = "haiku";
    const haikuRows = breakdownRows(GatewayView(callbacks));
    expect(haikuRows).toHaveLength(1);
    expect(rowPrimary(haikuRows[0])).toBe("Alpha");
    expect(rowSecondary(haikuRows[0])).toBe("claude-haiku-4-5");
    expect(rowBarWidths(haikuRows)).toEqual(["15%"]);

    // Non-matching query shows empty-filter message with Clear filter button.
    usageQuery.value = "nonexistent-model";
    const emptyFilter = GatewayView(callbacks);
    expect(breakdownRows(emptyFilter)).toHaveLength(0);
    expect(renderer.renderToHtml(emptyFilter)).toContain("No breakdown rows match “nonexistent-model”.");
    buttonByText(emptyFilter, "Clear filter")?.props?.onClick?.({} as MouseEvent);
    expect(usageQuery.value).toBe("");
    expect(breakdownRows(GatewayView(callbacks))).toHaveLength(2);
  });
});

test("Gateway Usage breakdown drills down in-place with breadcrumbs, skips single-pair level, preserves root state, and resets on window switch", () => {
  let refreshes = 0;
  const onRefresh = async () => { refreshes += 1; };
  withUsage(usageSnapshot(), () => {
    // Set custom root search and sort before drilling down to verify restoration.
    usageSortKey.value = "requests";
    usageSortDir.value = "desc";
    const initial = GatewayView({ ...callbacks, onRefresh });
    const rows = breakdownRows(initial);
    expect(findNodes(initial, n => String(n.props?.class ?? "").includes("gw-usage-detail"))).toHaveLength(0);
    // Single-line rows do not stack TTFT inline.
    expect(collectText(rows[0])).not.toContain("TTFT");

    // Click multi-model plan Alpha -> replaces table in-place with reverse-dimension Models table.
    rows[0]?.props?.onClick?.({} as MouseEvent);
    const drilled = GatewayView({ ...callbacks, onRefresh });
    expect(usageDrillGroup.value).toBe("plan:Alpha");
    expect(usageDetailPair.value).toBeNull();
    expect(collectText(sortButton(drilled, "name")).trim()).toBe("Model");
    const crumbs = crumbButtons(drilled);
    expect(crumbs.map(c => collectText(c).trim())).toEqual(["Plans"]);
    expect(collectText(findNodes(drilled, n => String(n.props?.class ?? "").includes("gw-usage-breadcrumb"))[0]).replace(/\s+/g, " "))
      .toContain("Plans › Alpha");

    const childRows = breakdownRows(drilled);
    expect(childRows).toHaveLength(2);
    expect(childRows.map(rowPrimary)).toEqual(["claude-sonnet-4-5", "claude-haiku-4-5"]);

    // Filter and sort within drilldown without mutating root sort/query.
    usageDrillQuery.value = "haiku";
    const filteredDrill = GatewayView({ ...callbacks, onRefresh });
    expect(breakdownRows(filteredDrill).map(rowPrimary)).toEqual(["claude-haiku-4-5"]);
    usageDrillQuery.value = "";

    // Click first child row to enter in-place pair detail.
    breakdownRows(GatewayView({ ...callbacks, onRefresh }))[0]?.props?.onClick?.({} as MouseEvent);
    const detailTree = GatewayView({ ...callbacks, onRefresh });
    const detail = findNodes(detailTree, n => String(n.props?.class ?? "").includes("gw-usage-detail"))[0];
    expect(detail?.props?.role).toBe("region");
    const detailText = collectText(detail).replace(/\s+/g, " ");
    expect(detailText).toContain("TTFT 320 ms");
    expect(detailText).toContain("Input 10,000");
    expect(detailText).toContain("Output 5,000");
    expect(detailText).toContain("Cache Read 4,000");
    expect(detailText).toContain("Cache Write 1,000");
    expect(detailText).toContain("Reasoning 500");
    expect(detailText).toContain("Retries 2");
    expect(detailText).toContain("Errors 4");
    expect(detailText).toContain("Avg Duration 1,400 ms");
    expect(detailText).toContain("Plan ID Alpha");
    expect(detailText).toContain("Pricing basis");
    expect(detailText).toContain("1.25× 5-min cache write");
    expect(crumbButtons(detailTree).map(c => collectText(c).trim())).toEqual(["Plans", "Alpha"]);

    // Errors > 0 receives is-error highlight.
    const errorDd = findNodes(detail, n => n.type === "dd" && String(n.props?.class ?? "").includes("is-error"));
    expect(errorDd).toHaveLength(1);
    expect(collectText(errorDd[0]).trim()).toBe("4");

    // Clicking parent crumb returns to drilldown; clicking root crumb returns to root with original sort preserved.
    crumbButtons(detailTree)[1]?.props?.onClick?.({} as MouseEvent);
    expect(usageDetailPair.value).toBeNull();
    expect(usageDrillGroup.value).toBe("plan:Alpha");
    crumbButtons(GatewayView({ ...callbacks, onRefresh }))[0]?.props?.onClick?.({} as MouseEvent);
    expect(usageDrillGroup.value).toBeNull();
    expect(usageSortKey.value).toBe("requests");
    expect(usageSortDir.value).toBe("desc");

    // Clicking single-model row Beta skips intermediate list and opens pair detail directly.
    breakdownRows(GatewayView({ ...callbacks, onRefresh }))[1]?.props?.onClick?.({} as MouseEvent);
    const directDetailTree = GatewayView({ ...callbacks, onRefresh });
    expect(usageDrillGroup.value).toBeNull();
    expect(usageDetailPair.value).toBe("Beta::gpt-4.1-mini");
    expect(crumbButtons(directDetailTree).map(c => collectText(c).trim())).toEqual(["Plans"]);
    const secondDetail = findNodes(directDetailTree, n => String(n.props?.class ?? "").includes("gw-usage-detail"))[0];
    expect(collectText(secondDetail).replace(/\s+/g, " ")).toContain("OpenAI · gpt-4.1-mini");

    // Returning from single-pair detail goes straight back to root.
    crumbButtons(directDetailTree)[0]?.props?.onClick?.({} as MouseEvent);
    expect(usageDetailPair.value).toBeNull();
    expect(usageDrillGroup.value).toBeNull();

    // Switching time window clears drilldown/detail state.
    breakdownRows(GatewayView({ ...callbacks, onRefresh }))[0]?.props?.onClick?.({} as MouseEvent);
    expect(usageDrillGroup.value).toBe("plan:Alpha");
    buttonByText(GatewayView({ ...callbacks, onRefresh }), "1h", "gw-usage-window")?.props?.onClick?.({} as MouseEvent);
    expect(usageWindow.value).toBe("1h");
    expect(refreshes).toBe(1);
    expect(usageDrillGroup.value).toBeNull();
    expect(usageDetailPair.value).toBeNull();
  });
});

test("Gateway Usage time-window switching updates all metrics and breakdown rows", () => {
  let refreshes = 0;
  const onRefresh = async () => { refreshes += 1; };
  withUsage(usageSnapshot(), () => {
    const initial = GatewayView({ ...callbacks, onRefresh });
    buttonByText(initial, "1h", "gw-usage-window")?.props?.onClick?.({} as MouseEvent);
    expect(usageWindow.value).toBe("1h");
    expect(refreshes).toBe(1);

    const pending = GatewayView({ ...callbacks, onRefresh });
    expect(collectText(pending)).toContain("Showing the 24h answer · 1h selected");
    expect(breakdownRows(pending)).toHaveLength(2);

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
    expect(summaryText(freshWindow)).toContain("Total Tokens 500");
    expect(summaryText(freshWindow)).not.toContain("20K");
    const health = findNodes(freshWindow, n => String(n.props?.class ?? "").includes("gw-usage-health"))[0];
    expect(collectText(health).replace(/\s+/g, " ")).toContain("Requests 5");
    const freshRows = breakdownRows(freshWindow);
    expect(freshRows).toHaveLength(1);
    expect(rowPrimary(freshRows[0])).toBe("Gamma");
    expect(rowSecondary(freshRows[0])).toBe("gpt-4o");
    expect(collectText(freshWindow)).not.toContain("Alpha");
  });
});

test("Gateway Usage handles empty data, legacy/missing fields, zero totals, and unknown plan/model", () => {
  withUsage(usageSnapshot({ buckets: [], totals: { ...usageSnapshot().usage.totals, requests: 0, retries: 0, errors: 0, totalTokens: 0 } }), () => {
    const tree = GatewayView(callbacks);
    expect(collectText(tree)).toContain(emptyAnswer("Usage buckets", "fresh", false));
    expect(breakdownRows(tree)).toHaveLength(0);
    expect(summaryText(tree)).toContain("—");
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
    const rows = breakdownRows(GatewayView(callbacks));
    expect(rows).toHaveLength(1);
    expect(rowPrimary(rows[0])).toBe("Unknown plan");
    expect(rowSecondary(rows[0])).toBe("2 models");
    expect(rowBarWidths(rows)).toEqual(["0%"]);
    expect(rowBarWidths(rows)[0]).toBe(shareWidth(0));
    expect(collectText(rows[0])).toContain("—");
  });

  expect(nonNegative(-4)).toBe(0);
  expect(nonNegative(Number.NaN)).toBe(0);
  expect(normalizeLabel("  ", "Unknown model")).toBe("Unknown model");
  expect(formatCompactTokens(null)).toBe("—");
  expect(formatCompactTokens(500)).toBe("500");
  expect(formatCompactTokens(19_500)).toBe("19.5K");
  expect(formatCompactTokens(3_620_000)).toBe("3.62M");
  expect(buildUsageGroups([], new Map(), "", "plans", "tokens", "desc")).toEqual({ groups: [], totalGroupCount: 0 });
});

test("Gateway Usage disables window and perspective controls when busy", () => {
  withUsage(usageSnapshot(), () => {
    gatewayBusy.value = true;
    const busyTree = GatewayView(callbacks);
    expect(findNodes(busyTree, n => n.type === "button" && String(n.props?.class ?? "").includes("gw-usage-window"))
      .every(b => b.props?.disabled === true)).toBe(true);
    expect(findNodes(busyTree, n => n.type === "button" && String(n.props?.class ?? "").includes("gw-usage-seg-btn"))
      .every(b => b.props?.disabled === true)).toBe(true);
  });
});

test("Gateway Usage CSS keeps single surface, 16px PlanIcon slot, tabular numerals, softened row hairlines, and narrow-viewport layout", () => {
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
  expect(css).toContain("#cb-pearl .gw-usage-row-icon {\n  display: inline-flex;\n  align-items: center;\n  justify-content: center;\n  width: 16px;");
  expect(css).toContain("font-variant-numeric: tabular-nums;");
  expect(css).toContain("font-style: normal;");
  expect(css).toContain("border-bottom: 1px solid color-mix(in srgb, var(--line) 70%, transparent);");
  expect(css).toContain("@media (max-width: 860px)");
  expect(css).toContain("@media (max-width: 640px)");
  expect(css).toContain("#cb-pearl .gw-usage.gw-usage-layout {\n  gap: 20px;\n}");
  expect(source).toContain("PlanIcon");
  expect(source).not.toContain("gw-card");
  expect(source).not.toMatch(/\p{Script=Han}/u);
});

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
    const tree = GatewayView(callbacks);
    const text = summaryText(tree);
    expect(text).toContain("Total Tokens 3.62M");
    expect(text).toContain("In / Out 2M / 400K");
    expect(text).toContain("Generation Speed 64.2 tok/s");
    expect(text).toContain("TTFT 415 ms");
    expect(text).toContain("Cache Hit Rate 33.3%");
    expect(text).toContain("Cache read 1M");
    expect(text).toContain("API-Equivalent $7.67");
    expect(text).toContain("Coverage 2 of 2 priced");
    expect(text).not.toContain("69.5 tok/s");
    expect(text).not.toContain("99%");

    const health = findNodes(tree, n => String(n.props?.class ?? "").includes("gw-usage-health"))[0];
    const healthText = collectText(health).replace(/\s+/g, " ");
    expect(healthText).toContain("Requests 100");
    expect(healthText).toContain("Retries 4");
    expect(healthText).toContain("Errors 2");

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
    expect(missing).toContain("Cache Hit Rate —");
    expect(missing).toContain("Cache read —");
    expect(missing).toContain("2 of 2 priced");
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

  // Backend-configured pricing overrides static table absence (e.g. chatgpt-oauth / gpt-6.2-sol).
  expect(estimateCost({
    plan: "chatgpt-oauth", model: "gpt-6.2-sol", requests: 10, errors: 0,
    inputTokens: 100_000, cacheReadTokens: 500_000, outputTokens: 20_000, totalTokens: 620_000,
    estCostUsd: 0.45, costBasis: "openai · gpt-6.2-sol · 2 / 0.1 / 10 per 1M",
  })).toEqual({
    usd: 0.45,
    card: null,
    status: "priced",
    basis: "openai · gpt-6.2-sol · 2 / 0.1 / 10 per 1M",
  });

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
  expect(costCoverage([{ usd: null, card: null, status: "unpriced", basis: "" }]).label).toBe("0 of 1 priced");
  expect(costCoverage([
    { usd: 0.77, card: null, status: "priced", basis: "" },
    { usd: null, card: null, status: "unpriced", basis: "" },
  ]).label).toBe("1 of 2 priced");
  expect(costCoverage([
    { usd: 0.77, card: null, status: "priced", basis: "" },
    { usd: 6.90, card: null, status: "priced", basis: "" },
  ]).label).toBe("2 of 2 priced");
});

test("Gateway Usage renders Partial and Unpriced coverage states with methodology disclosure and row pricing basis", () => {
  const unknown = {
    plan: "Beta", model: "future-model-unknown", requests: 5, errors: 0,
    inputTokens: 10_000, cacheReadTokens: 2_000, outputTokens: 1_000, totalTokens: 13_000,
  };
  withUsage(richSnapshot({ buckets: [...richBuckets, unknown] }), () => {
    const tree = GatewayView(callbacks);
    const text = summaryText(tree);
    // 6.90 + 0.77 = 7.67 across 3 rows (2 priced).
    expect(text).toContain("API-Equivalent $7.67");
    expect(text).toContain("Coverage 2 of 3 priced");
    const html = renderer.renderToHtml(tree);
    expect(html).toContain(pricingAsOf);
    expect(html).toContain("https://developers.openai.com/api/docs/models/");
    expect(html).toContain("https://platform.claude.com/docs/en/about-claude/pricing");
    expect(html).toContain("1.25×");
    expect(html).toContain("not actual billing");

    const rows = breakdownRows(tree);
    expect(rows).toHaveLength(2);
    // Alpha: single priced model ($6.90). Beta: 2 models (1 priced $0.77 + 1 unpriced -> partial 1/2).
    expect(collectText(rows[0])).toContain("$6.90");
    expect(collectText(rows[1])).toContain("$0.77");
    expect(collectText(rows[1])).toContain("1/2");

    // Clicking single-model Alpha directly opens its pair detail with exact pricing basis.
    rows[0]?.props?.onClick?.({} as MouseEvent);
    expect(collectText(findNodes(GatewayView(callbacks), n => String(n.props?.class ?? "").includes("gw-usage-detail-basis"))[0]))
      .toContain("1.25× 5-min cache write");

    // Returning and clicking multi-model Beta drills into its 2 models; clicking unpriced one shows its basis.
    crumbButtons(GatewayView(callbacks))[0]?.props?.onClick?.({} as MouseEvent);
    breakdownRows(GatewayView(callbacks))[1]?.props?.onClick?.({} as MouseEvent);
    const betaModels = breakdownRows(GatewayView(callbacks));
    expect(betaModels).toHaveLength(2);
    betaModels[1]?.props?.onClick?.({} as MouseEvent);
    expect(collectText(findNodes(GatewayView(callbacks), n => String(n.props?.class ?? "").includes("gw-usage-detail-basis"))[0]))
      .toContain("Unpriced · no exact rate");
  });

  withUsage(richSnapshot({ buckets: [unknown] }), () => {
    const text = summaryText(GatewayView(callbacks));
    expect(text).toContain("API-Equivalent —");
    expect(text).toContain("Coverage 0 of 1 priced");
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

test("Gateway Usage renders PlanIcon in Plans view and omits repeated generic icons in Models view", async () => {
  const gw = await getGateway("24h");
  withUsage(gw, () => {
    const plansTree = GatewayView(callbacks);
    const planHtml = breakdownRows(plansTree).map(row => renderer.renderToHtml(row)).join("\n");
    expect(planHtml).toContain('data-provider="anthropic"');
    expect(planHtml).toContain('data-provider="bedrock"');
    expect(planHtml).toContain('data-provider="openai"');
    expect(planHtml).toContain('data-provider="vertex"');

    buttonByText(plansTree, "Models", "gw-usage-seg-btn")?.props?.onClick?.({} as MouseEvent);
    const modelHtml = breakdownRows(GatewayView(callbacks)).map(row => renderer.renderToHtml(row)).join("\n");
    // Top-level Model rows never repeat generic icons or impersonate an arbitrary Plan's brand icon.
    expect(modelHtml).not.toContain('data-provider="anthropic"');
    expect(modelHtml).not.toContain('data-provider="openai"');
    expect(modelHtml).not.toContain("gw-usage-row-icon");
  });
});

test("Gateway Usage resolves official built-in plan names, multi-subscription suffixes, disambiguation, and aggregates weighted metrics accurately", () => {
  expect(resolvePlanDisplayName("commandcode", undefined)).toBe("CommandCode");
  expect(resolvePlanDisplayName("opencode-go", undefined)).toBe("OpenCode Go");
  expect(resolvePlanDisplayName("minimax-cn", undefined)).toBe("MiniMax China");
  expect(resolvePlanDisplayName("kimi-code-cn", undefined)).toBe("Kimi Code China");
  expect(resolvePlanDisplayName("commandcode-backup", undefined)).toBe("commandcode-backup");
  // Prototype-safe lookup: inherited Object.prototype keys never match.
  expect(resolvePlanDisplayName("constructor", undefined)).toBe("constructor");
  expect(resolvePlanDisplayName("toString", undefined)).toBe("toString");
  expect(resolvePlanDisplayName("__proto__", undefined)).toBe("__proto__");
  expect(resolvePlanDisplayName("hasOwnProperty", undefined)).toBe("hasOwnProperty");

  const mkPlan = (id: string, provider: string, name = id) => ({
    id, name, provider, state: "ready" as const, quotaWindows: [], quotaFreshness: "fresh" as const,
  });

  // Confirmed same-provider exact & boundary-suffixed IDs.
  expect(resolvePlanDisplayName("commandcode", mkPlan("commandcode", "commandcode"))).toBe("CommandCode");
  expect(resolvePlanDisplayName("commandcode-work", mkPlan("commandcode-work", "commandcode"))).toBe("CommandCode · work");
  expect(resolvePlanDisplayName("commandcode-personal", mkPlan("commandcode-personal", "commandcode"))).toBe("CommandCode · personal");
  expect(resolvePlanDisplayName("commandcode_Team-EU", mkPlan("commandcode_Team-EU", "commandcode"))).toBe("CommandCode · Team-EU");
  expect(resolvePlanDisplayName("opencode-go-team", mkPlan("opencode-go-team", "opencode"))).toBe("OpenCode Go · team");

  // Preserve explicit custom names, unrelated names, and non-boundary IDs.
  expect(resolvePlanDisplayName("commandcode-work", mkPlan("commandcode-work", "commandcode", "Work Primary"))).toBe("Work Primary");
  expect(resolvePlanDisplayName("work-primary", mkPlan("work-primary", "commandcode"))).toBe("work-primary");
  expect(resolvePlanDisplayName("commandcodework", mkPlan("commandcodework", "commandcode"))).toBe("commandcodework");
  expect(resolvePlanDisplayName("commandcode-", mkPlan("commandcode-", "commandcode"))).toBe("commandcode-");

  // Never guess when provider is explicitly empty or mismatched.
  expect(resolvePlanDisplayName("commandcode", mkPlan("commandcode", ""))).toBe("commandcode");
  expect(resolvePlanDisplayName("commandcode-work", mkPlan("commandcode-work", ""))).toBe("commandcode-work");
  expect(resolvePlanDisplayName("commandcode", mkPlan("commandcode", "openai"))).toBe("commandcode");
  expect(resolvePlanDisplayName("commandcode-work", mkPlan("commandcode-work", "openai"))).toBe("commandcode-work");

  const multiPlanBuckets: UsageBucketView[] = [
    // Same plan `commandcode` across 2 models (1 priced, 1 unpriced -> partial), uneven weights!
    {
      plan: "commandcode", model: "claude-sonnet-4-6", requests: 90, errors: 1, retries: 2,
      inputTokens: 900_000, outputTokens: 100_000, cacheReadTokens: 900_000, cacheWriteTokens: 100_000,
      totalTokens: 2_000_000,
      avgTokensPerSec: 50, avgTtftMs: 400, avgDurationMs: 2_000,
      ttftSamples: 90, durationSamples: 90, genTokens: 100_000, genMs: 2_000_000,
    },
    {
      plan: "commandcode", model: "kimi-k2.5", requests: 10, errors: 0, retries: 0,
      inputTokens: 100_000, outputTokens: 20_000, cacheReadTokens: 0, cacheWriteTokens: 0,
      totalTokens: 120_000,
      avgTokensPerSec: 200, avgTtftMs: 100, avgDurationMs: 500,
      ttftSamples: 10, durationSamples: 10, genTokens: 20_000, genMs: 100_000,
    },
    // Different custom plan of same brand (`commandcode-work`) sharing `claude-sonnet-4-6` -> MUST NOT merge with `commandcode`!
    {
      plan: "commandcode-work", model: "claude-sonnet-4-6", requests: 20, errors: 0, retries: 0,
      inputTokens: 200_000, outputTokens: 40_000, cacheReadTokens: 200_000, cacheWriteTokens: 0,
      totalTokens: 440_000,
      avgTokensPerSec: 80, avgTtftMs: 250, avgDurationMs: 1_200,
      ttftSamples: 20, durationSamples: 20, genTokens: 40_000, genMs: 500_000,
    },
    // Built-in `opencode-go`, `minimax-cn`, `kimi-code-cn`
    {
      plan: "opencode-go", model: "claude-sonnet-4-6", requests: 10, errors: 0, retries: 0,
      inputTokens: 100_000, outputTokens: 20_000, cacheReadTokens: 100_000, cacheWriteTokens: 0,
      totalTokens: 220_000,
      avgTokensPerSec: 100, avgTtftMs: 200, avgDurationMs: 800,
      ttftSamples: 10, durationSamples: 10, genTokens: 20_000, genMs: 200_000,
    },
    {
      plan: "minimax-cn", model: "MiniMax-M2.5", requests: 10, errors: 0, retries: 0,
      inputTokens: 100_000, outputTokens: 20_000, cacheReadTokens: 0,
      totalTokens: 120_000,
      avgTokensPerSec: 90, avgTtftMs: 180, avgDurationMs: 900,
      ttftSamples: 10, durationSamples: 10, genTokens: 20_000, genMs: 222_222,
    },
    {
      plan: "kimi-code-cn", model: "kimi-k2.5", requests: 10, errors: 0, retries: 0,
      inputTokens: 80_000, outputTokens: 20_000, cacheReadTokens: 0,
      totalTokens: 100_000,
      avgTokensPerSec: 70, avgTtftMs: 220, avgDurationMs: 1_000,
      ttftSamples: 10, durationSamples: 10, genTokens: 20_000, genMs: 285_714,
    },
  ];
  const plans = [
    { id: "commandcode", name: "commandcode", provider: "commandcode", state: "ready" as const, quotaWindows: [], quotaFreshness: "fresh" as const },
    { id: "commandcode-work", name: "commandcode-work", provider: "commandcode", state: "ready" as const, quotaWindows: [], quotaFreshness: "fresh" as const },
    { id: "opencode-go", name: "opencode-go", provider: "opencode", state: "ready" as const, quotaWindows: [], quotaFreshness: "fresh" as const },
    { id: "minimax-cn", name: "minimax-cn", provider: "minimax", state: "ready" as const, quotaWindows: [], quotaFreshness: "fresh" as const },
    { id: "kimi-code-cn", name: "kimi-code-cn", provider: "kimi", state: "ready" as const, quotaWindows: [], quotaFreshness: "fresh" as const },
  ];

  // Verify weighted math directly (total window tokens = 3,000,000).
  const planMap = new Map(plans.map(p => [p.id, p]));
  const plansRes = buildUsageGroups(multiPlanBuckets, planMap, "", "plans", "tokens", "desc");
  expect(plansRes.totalGroupCount).toBe(5);
  expect(plansRes.groups.map(g => g.primaryLabel)).toEqual([
    "CommandCode", "CommandCode · work", "OpenCode Go", "MiniMax China", "Kimi Code China",
  ]);
  const cc = plansRes.groups[0];
  expect(cc.rawIdHint).toBe("commandcode");
  expect(cc.secondaryLabel).toBe("2 models");
  // Weighted speed: (100_000 + 20_000) * 1000 / (2_000_000 + 100_000) = 57.1428... (NOT simple mean 125!)
  expect(cc.speed).toBeCloseTo(120_000_000 / 2_100_000, 6);
  // Weighted TTFT: (400*90 + 100*10) / 100 = 370 (NOT simple mean 250!)
  expect(cc.ttft).toBeCloseTo(370, 6);
  // Weighted Duration: (2000*90 + 500*10) / 100 = 1850 (NOT simple mean 1250!)
  expect(cc.duration).toBeCloseTo(1850, 6);
  // Cache hit recomputed from summed tokens: 900_000 / (1_000_000 + 900_000) = 47.368%
  expect(cc.cacheHit).toBeCloseTo(900_000 / 1_900_000, 6);
  // Partial pricing distinguished (claude-sonnet-4-6 priced, kimi-k2.5 unpriced).
  expect(cc.cost.status).toBe("partial");
  expect(cc.cost.pricedCount).toBe(1);
  expect(cc.cost.totalCount).toBe(2);

  // Models perspective aggregates `claude-sonnet-4-6` across 3 plans (`commandcode`, `commandcode-work`, `opencode-go`).
  const modelsRes = buildUsageGroups(multiPlanBuckets, planMap, "", "models", "tokens", "desc");
  expect(modelsRes.totalGroupCount).toBe(3);
  expect(modelsRes.groups.map(g => g.primaryLabel)).toEqual([
    "claude-sonnet-4-6", "kimi-k2.5", "MiniMax-M2.5",
  ]);
  expect(modelsRes.groups[0].secondaryLabel).toBe("3 plans");
  expect(modelsRes.groups[0].children.map(c => c.planLabel)).toEqual([
    "CommandCode", "CommandCode · work", "OpenCode Go",
  ]);
  expect(modelsRes.groups[1].secondaryLabel).toBe("2 plans");
  expect(modelsRes.groups[2].secondaryLabel).toBe("MiniMax China");
  // Weighted speed for claude-sonnet-4-6: (100k + 40k + 20k) * 1000 / (2000k + 500k + 200k) = 59.259...
  expect(modelsRes.groups[0].speed).toBeCloseTo(160_000_000 / 2_700_000, 6);
  expect(modelsRes.groups[0].cost.status).toBe("priced");

  // Search by raw plan ID `minimax-cn` matches MiniMax China while preserving full-window share (120k / 3M = 4%).
  const rawIdSearch = buildUsageGroups(multiPlanBuckets, planMap, "minimax-cn", "plans", "tokens", "desc");
  expect(rawIdSearch.groups).toHaveLength(1);
  expect(rawIdSearch.groups[0].primaryLabel).toBe("MiniMax China");
  expect(rawIdSearch.groups[0].share).toBeCloseTo(120_000 / 3_000_000, 6);

  // Legacy multi-bucket data lacking weight fields omits speed/TTFT/duration rather than averaging averages.
  const legacyNoWeights: UsageBucketView[] = [
    { plan: "legacy", model: "m1", requests: 90, errors: 0, inputTokens: 100, outputTokens: 50, totalTokens: 150, avgTokensPerSec: 40, avgTtftMs: 400, avgDurationMs: 2000 },
    { plan: "legacy", model: "m2", requests: 10, errors: 0, inputTokens: 100, outputTokens: 50, totalTokens: 150, avgTokensPerSec: 120, avgTtftMs: 100, avgDurationMs: 500 },
  ];
  expect(aggregateWeightedSpeed(legacyNoWeights)).toBeNull();
  expect(aggregateWeightedLatency(legacyNoWeights, "avgTtftMs", "ttftSamples")).toBeNull();
  expect(aggregateWeightedLatency(legacyNoWeights, "avgDurationMs", "durationSamples")).toBeNull();

  // Label ambiguity disambiguation: colliding labels stay separate and show raw ID to distinguish.
  const collidingPlans = new Map([
    ["commandcode-work", mkPlan("commandcode-work", "commandcode")],
    ["commandcode_work", mkPlan("commandcode_work", "commandcode")],
    ["commandcode", mkPlan("commandcode", "commandcode")],
    ["cc-alt", mkPlan("cc-alt", "commandcode", "CommandCode")],
  ]);
  const collidingBuckets: UsageBucketView[] = [
    { plan: "commandcode-work", model: "claude-sonnet-4-6", requests: 10, errors: 0, inputTokens: 1000, outputTokens: 200, totalTokens: 1200 },
    { plan: "commandcode_work", model: "claude-sonnet-4-6", requests: 8, errors: 0, inputTokens: 800, outputTokens: 200, totalTokens: 1000 },
    { plan: "commandcode", model: "claude-sonnet-4-6", requests: 6, errors: 0, inputTokens: 600, outputTokens: 100, totalTokens: 700 },
    { plan: "cc-alt", model: "claude-sonnet-4-6", requests: 4, errors: 0, inputTokens: 400, outputTokens: 100, totalTokens: 500 },
  ];
  const collidingPlansRes = buildUsageGroups(collidingBuckets, collidingPlans, "", "plans", "tokens", "desc");
  expect(collidingPlansRes.totalGroupCount).toBe(4);
  expect(collidingPlansRes.groups.map(g => g.primaryLabel)).toEqual([
    "CommandCode · work (commandcode-work)",
    "CommandCode · work (commandcode_work)",
    "CommandCode (commandcode)",
    "CommandCode (cc-alt)",
  ]);
  const collidingModelsRes = buildUsageGroups(collidingBuckets, collidingPlans, "", "models", "tokens", "desc");
  expect(collidingModelsRes.groups[0].children.map(c => c.planLabel)).toEqual([
    "CommandCode · work (commandcode-work)",
    "CommandCode · work (commandcode_work)",
    "CommandCode (commandcode)",
    "CommandCode (cc-alt)",
  ]);

  // Drilldown helper filters and sorts opposite dimension cleanly.
  const drillFiltered = filterAndSortDrilldownPairs(modelsRes.groups[0], "work", "tokens", "desc");
  expect(drillFiltered.totalPairCount).toBe(3);
  expect(drillFiltered.pairs.map(p => p.planLabel)).toEqual(["CommandCode · work"]);

  // Render check: flat single-line rows, in-place drilldown with breadcrumbs, raw ID in title and PairDetailView.
  withUsage(usageSnapshot({ buckets: multiPlanBuckets }, { plans }), () => {
    const planTree = GatewayView(callbacks);
    const planRows = breakdownRows(planTree);
    expect(planRows.map(rowPrimary)).toEqual([
      "CommandCode", "CommandCode · work", "OpenCode Go", "MiniMax China", "Kimi Code China",
    ]);
    const planHtml = renderer.renderToHtml(planTree);
    expect(planHtml).toContain('title="CommandCode (commandcode)"');
    expect(planHtml).toContain("1/2");
    expect(planHtml).not.toContain("gw-usage-subrow");

    // Drill into CommandCode -> shows reverse-dimension Models table (no repeated icons).
    planRows[0]?.props?.onClick?.({} as MouseEvent);
    const drillPlanTree = GatewayView(callbacks);
    const drillPlanHtml = renderer.renderToHtml(drillPlanTree);
    expect(drillPlanHtml).toContain("Plans");
    expect(drillPlanHtml).toContain("CommandCode");
    expect(breakdownRows(drillPlanTree).map(rowPrimary)).toEqual(["claude-sonnet-4-6", "kimi-k2.5"]);
    // Clicking a child model opens PairDetailView with raw Plan ID.
    breakdownRows(drillPlanTree)[0]?.props?.onClick?.({} as MouseEvent);
    const planPairDetailHtml = renderer.renderToHtml(GatewayView(callbacks));
    expect(planPairDetailHtml).toContain("Plan ID");
    expect(planPairDetailHtml).toContain("gw-usage-raw-id");
    expect(planPairDetailHtml).toContain("commandcode");

    // Switch to Models perspective and drill into claude-sonnet-4-6 -> shows separate Plans with PlanIcons.
    buttonByText(GatewayView(callbacks), "Models", "gw-usage-seg-btn")?.props?.onClick?.({} as MouseEvent);
    const modelTree = GatewayView(callbacks);
    expect(collectText(breakdownRows(modelTree)[0])).toContain("3 plans");
    breakdownRows(modelTree)[0]?.props?.onClick?.({} as MouseEvent);
    const drillModelTree = GatewayView(callbacks);
    const drillModelHtml = renderer.renderToHtml(drillModelTree);
    expect(drillModelHtml).toContain('data-provider="commandcode"');
    expect(drillModelHtml).toContain('data-provider="opencode"');
    expect(breakdownRows(drillModelTree).map(rowPrimary)).toEqual([
      "CommandCode", "CommandCode · work", "OpenCode Go",
    ]);
    expect(drillModelHtml).toContain('title="CommandCode · work (commandcode-work)"');
    // Clicking CommandCode · work opens PairDetailView with raw Plan ID.
    breakdownRows(drillModelTree)[1]?.props?.onClick?.({} as MouseEvent);
    const modelPairDetailHtml = renderer.renderToHtml(GatewayView(callbacks));
    expect(modelPairDetailHtml).toContain("Plan ID");
    expect(modelPairDetailHtml).toContain("commandcode-work");
  });
});

test("Gateway Usage Clients perspective groups by client, drills into plan/model pairs, and shows Client metadata", () => {
  const clientBuckets: UsageBucketView[] = [
    {
      plan: "openai", model: "gpt-6.2-sol", client: "claude-code", clientName: "Claude Code",
      requests: 80, errors: 1, inputTokens: 100_000, outputTokens: 20_000, cacheReadTokens: 500_000,
      totalTokens: 620_000, estCostUsd: 0.45, costBasis: "openai · gpt-6.2-sol · 2 / 0.1 / 10 per 1M",
    },
    {
      plan: "zcode", model: "glm-5.4", client: "claude-code", clientName: "Claude Code",
      requests: 20, errors: 0, inputTokens: 50_000, outputTokens: 10_000, cacheReadTokens: 100_000,
      totalTokens: 160_000,
    },
    {
      plan: "chatgpt-oauth", model: "gpt-6.2-sol", client: "pi", clientName: "Pi",
      requests: 15, errors: 0, inputTokens: 40_000, outputTokens: 5_000, cacheReadTokens: 80_000,
      totalTokens: 125_000, estCostUsd: 0.14, costBasis: "openai · gpt-6.2-sol · 2 / 0.1 / 10 per 1M",
    },
  ];

  withUsage(usageSnapshot({ clientBuckets }), () => {
    buttonByText(GatewayView(callbacks), "Clients", "gw-usage-seg-btn")?.props?.onClick?.({} as MouseEvent);
    const clientTree = GatewayView(callbacks);
    const rows = breakdownRows(clientTree);
    expect(rows.map(rowPrimary)).toEqual(["Claude Code", "Pi"]);
    expect(collectText(rows[0])).toContain("2 plans · 2 models");
    expect(collectText(rows[1])).toContain("chatgpt-oauth · gpt-6.2-sol");

    // Drill into Claude Code -> lists Plan · Model rows
    rows[0]?.props?.onClick?.({} as MouseEvent);
    const drillTree = GatewayView(callbacks);
    const drillRows = breakdownRows(drillTree);
    expect(drillRows.map(rowPrimary)).toEqual(["OpenAI · gpt-6.2-sol", "Zcode · glm-5.4"]);

    // Open detail view for first pair -> displays Client metadata
    drillRows[0]?.props?.onClick?.({} as MouseEvent);
    const detailHtml = renderer.renderToHtml(GatewayView(callbacks));
    expect(detailHtml).toContain("Client");
    expect(detailHtml).toContain("Claude Code (claude-code)");
    expect(detailHtml).toContain("$0.45");
  });
});
