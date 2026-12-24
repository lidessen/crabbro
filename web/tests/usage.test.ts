import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { createRuntime, type VNode } from "meowjsx";
import { createWebRenderer } from "meowjsx/web";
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
  usageExpandedRow,
  usagePerspective,
  usageQuery,
  usageSortDir,
  usageSortKey,
} from "../src/blocks/gateway/usage";
import {
  buildUsageRows,
  cacheHitRate,
  formatCompactTokens,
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
    plan: "Alpha", model: "claude-sonnet-4-5", requests: 100, errors: 4, retries: 2,
    inputTokens: 10_000, outputTokens: 5_000, totalTokens: 15_000,
    cacheReadTokens: 4_000, cacheWriteTokens: 1_000, reasoningTokens: 500,
    avgTokensPerSec: 40, avgTtftMs: 320, avgDurationMs: 1_400,
  },
  {
    plan: "Alpha", model: "claude-haiku-4-5", requests: 30, errors: 1, retries: 1,
    inputTokens: 3_000, outputTokens: 0, totalTokens: 3_000,
    cacheReadTokens: 3_000, cacheWriteTokens: 0,
    avgTokensPerSec: 85, avgTtftMs: 140, avgDurationMs: 620,
  },
  {
    plan: "Beta", model: "gpt-4.1-mini", requests: 20, errors: 0, retries: 0,
    inputTokens: 1_000, outputTokens: 1_000, totalTokens: 2_000,
    cacheReadTokens: 250,
    avgTokensPerSec: 120, avgTtftMs: 190, avgDurationMs: 410,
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
  const prevExpanded = usageExpandedRow.value;
  gatewaySnapshot.value = snapshot;
  gatewaySection.value = "usage";
  gatewayBusy.value = false;
  usageWindow.value = "24h";
  usagePerspective.value = "plans";
  usageSortKey.value = "tokens";
  usageSortDir.value = "desc";
  usageQuery.value = "";
  usageExpandedRow.value = null;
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
    usageExpandedRow.value = prevExpanded;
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

function sortButton(tree: unknown, key: string): VNode | undefined {
  return findNodes(tree, n => n.type === "button" && n.props?.["data-sort-key"] === key)[0];
}

function breakdownRowWraps(tree: unknown): VNode[] {
  return findNodes(tree, n => n.type === "div" && String(n.props?.class ?? "").includes("gw-usage-row-wrap"));
}

function breakdownRows(tree: unknown): VNode[] {
  return findNodes(tree, n => n.type === "button" && String(n.props?.class ?? "").includes("gw-usage-row"));
}

function rowPrimary(row: VNode): string {
  const el = findNodes(row, n => String(n.props?.class ?? "").includes("gw-usage-identity-primary"))[0];
  return collectText(el).trim();
}

function rowSecondary(row: VNode): string {
  const el = findNodes(row, n => String(n.props?.class ?? "").includes("gw-usage-identity-secondary"))[0];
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

test("Gateway Usage breakdown sorts by every column, toggles asc/desc, and switches Plans/Models perspective", () => {
  withUsage(usageSnapshot(), () => {
    const initial = GatewayView(callbacks);
    const initialRows = breakdownRows(initial);
    expect(initialRows).toHaveLength(3);
    // Default: Plans perspective, sorted by tokens descending.
    expect(initialRows.map(rowPrimary)).toEqual(["Alpha", "Alpha", "Beta"]);
    expect(initialRows.map(rowSecondary)).toEqual(["claude-sonnet-4-5", "claude-haiku-4-5", "gpt-4.1-mini"]);
    expect(rowBarWidths(initialRows)).toEqual(["75%", "15%", "10%"]);
    expect(initialRows.every(row => findNodes(row, n => String(n.props?.class ?? "").includes("gw-usage-row-icon")).length === 1)).toBe(true);

    const colHeads = findNodes(initial, n => n.props?.role === "columnheader");
    expect(colHeads[0]?.props?.["aria-sort"]).toBe("none");
    expect(colHeads[1]?.props?.["aria-sort"]).toBe("descending");

    // Clicking active sort column (Tokens) toggles to ascending.
    sortButton(initial, "tokens")?.props?.onClick?.({} as MouseEvent);
    const ascTokens = GatewayView(callbacks);
    expect(findNodes(ascTokens, n => n.props?.role === "columnheader")[1]?.props?.["aria-sort"]).toBe("ascending");
    expect(breakdownRows(ascTokens).map(rowSecondary)).toEqual(["gpt-4.1-mini", "claude-haiku-4-5", "claude-sonnet-4-5"]);

    // Clicking Speed sorts descending by avgTokensPerSec (120, 85, 40).
    sortButton(ascTokens, "speed")?.props?.onClick?.({} as MouseEvent);
    expect(breakdownRows(GatewayView(callbacks)).map(rowSecondary)).toEqual([
      "gpt-4.1-mini", "claude-haiku-4-5", "claude-sonnet-4-5",
    ]);

    // Clicking Cache sorts descending by cacheHitRate (50%, 28.6%, 20%).
    sortButton(GatewayView(callbacks), "cache")?.props?.onClick?.({} as MouseEvent);
    expect(breakdownRows(GatewayView(callbacks)).map(rowSecondary)).toEqual([
      "claude-haiku-4-5", "claude-sonnet-4-5", "gpt-4.1-mini",
    ]);

    // Clicking Est. Cost sorts descending by estimated USD ($0.11, $0.0033, $0.002025).
    sortButton(GatewayView(callbacks), "cost")?.props?.onClick?.({} as MouseEvent);
    expect(breakdownRows(GatewayView(callbacks)).map(rowSecondary)).toEqual([
      "claude-sonnet-4-5", "claude-haiku-4-5", "gpt-4.1-mini",
    ]);

    // Clicking Requests sorts descending (100, 30, 20).
    sortButton(GatewayView(callbacks), "requests")?.props?.onClick?.({} as MouseEvent);
    expect(breakdownRows(GatewayView(callbacks)).map(rowSecondary)).toEqual([
      "claude-sonnet-4-5", "claude-haiku-4-5", "gpt-4.1-mini",
    ]);

    // Switching to Models perspective swaps primary/secondary identity and header label.
    buttonByText(GatewayView(callbacks), "Models", "gw-usage-seg-btn")?.props?.onClick?.({} as MouseEvent);
    const modelsTree = GatewayView(callbacks);
    expect(collectText(sortButton(modelsTree, "name")).trim()).toBe("Model / Plan");
    const modelRows = breakdownRows(modelsTree);
    expect(modelRows.map(rowPrimary)).toEqual(["claude-sonnet-4-5", "claude-haiku-4-5", "gpt-4.1-mini"]);
    expect(modelRows.map(rowSecondary)).toEqual(["Alpha", "Alpha", "Beta"]);

    // Sorting by Name defaults to ascending and orders by primary label (model in Models perspective).
    sortButton(modelsTree, "name")?.props?.onClick?.({} as MouseEvent);
    const nameSorted = GatewayView(callbacks);
    expect(findNodes(nameSorted, n => n.props?.role === "columnheader")[0]?.props?.["aria-sort"]).toBe("ascending");
    expect(breakdownRows(nameSorted).map(rowPrimary)).toEqual([
      "claude-haiku-4-5", "claude-sonnet-4-5", "gpt-4.1-mini",
    ]);
  });
});

test("Gateway Usage search filters plans and models while preserving full-window share bars and clear actions", () => {
  withUsage(usageSnapshot(), () => {
    const initial = GatewayView(callbacks);
    expect(collectText(findNodes(initial, n => String(n.props?.class ?? "").includes("gw-usage-count"))[0]).trim()).toBe("3");
    expect(findNodes(initial, n => String(n.props?.class ?? "").includes("gw-usage-search-clear"))).toHaveLength(0);

    // Filter by plan name.
    const input = findNodes(initial, n => n.type === "input" && String(n.props?.class ?? "").includes("gw-usage-search-input"))[0];
    input?.props?.onInput?.({ currentTarget: { value: "beta" } } as unknown as Event);
    const betaTree = GatewayView(callbacks);
    expect(collectText(findNodes(betaTree, n => String(n.props?.class ?? "").includes("gw-usage-count"))[0]).trim()).toBe("1 / 3");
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
    expect(breakdownRows(GatewayView(callbacks))).toHaveLength(3);

    // Filter by model substring.
    usageQuery.value = "haiku";
    const haikuRows = breakdownRows(GatewayView(callbacks));
    expect(haikuRows).toHaveLength(1);
    expect(rowSecondary(haikuRows[0])).toBe("claude-haiku-4-5");
    expect(rowBarWidths(haikuRows)).toEqual(["15%"]);

    // Non-matching query shows empty-filter message with Clear filter button.
    usageQuery.value = "nonexistent-model";
    const emptyFilter = GatewayView(callbacks);
    expect(breakdownRows(emptyFilter)).toHaveLength(0);
    expect(renderer.renderToHtml(emptyFilter)).toContain("No breakdown rows match “nonexistent-model”.");
    buttonByText(emptyFilter, "Clear filter")?.props?.onClick?.({} as MouseEvent);
    expect(usageQuery.value).toBe("");
    expect(breakdownRows(GatewayView(callbacks))).toHaveLength(3);
  });
});

test("Gateway Usage breakdown row expands inline details, toggles accordion state, and resets on window switch", () => {
  let refreshes = 0;
  const onRefresh = async () => { refreshes += 1; };
  withUsage(usageSnapshot(), () => {
    const initial = GatewayView({ ...callbacks, onRefresh });
    const rows = breakdownRows(initial);
    expect(rows.every(r => r.props?.["aria-expanded"] === "false")).toBe(true);
    expect(findNodes(initial, n => String(n.props?.class ?? "").includes("gw-usage-row-detail"))).toHaveLength(0);

    // Expand first row (Alpha / claude-sonnet-4-5).
    rows[0]?.props?.onClick?.({} as MouseEvent);
    const expanded = GatewayView({ ...callbacks, onRefresh });
    const wraps = breakdownRowWraps(expanded);
    expect(String(wraps[0]?.props?.class)).toContain("is-expanded");
    expect(breakdownRows(expanded)[0]?.props?.["aria-expanded"]).toBe("true");
    expect(breakdownRows(expanded)[1]?.props?.["aria-expanded"]).toBe("false");

    const detail = findNodes(expanded, n => String(n.props?.class ?? "").includes("gw-usage-row-detail"))[0];
    expect(detail?.props?.role).toBe("region");
    const detailText = collectText(detail).replace(/\s+/g, " ");
    expect(detailText).toContain("Input 10,000");
    expect(detailText).toContain("Output 5,000");
    expect(detailText).toContain("Cache Read 4,000");
    expect(detailText).toContain("Cache Write 1,000");
    expect(detailText).toContain("Reasoning 500");
    expect(detailText).toContain("Retries 2");
    expect(detailText).toContain("Errors 4");
    expect(detailText).toContain("Avg Duration 1,400 ms");
    expect(detailText).toContain("Pricing basis");
    expect(detailText).toContain("1.25× 5-min cache write");

    // Errors > 0 receives is-error highlight.
    const errorDd = findNodes(detail, n => n.type === "dd" && String(n.props?.class ?? "").includes("is-error"));
    expect(errorDd).toHaveLength(1);
    expect(collectText(errorDd[0]).trim()).toBe("4");

    // Clicking another row switches expansion (single-row accordion).
    breakdownRows(expanded)[2]?.props?.onClick?.({} as MouseEvent);
    const secondExpanded = GatewayView({ ...callbacks, onRefresh });
    expect(breakdownRows(secondExpanded)[0]?.props?.["aria-expanded"]).toBe("false");
    expect(breakdownRows(secondExpanded)[2]?.props?.["aria-expanded"]).toBe("true");
    const secondDetail = findNodes(secondExpanded, n => String(n.props?.class ?? "").includes("gw-usage-row-detail"))[0];
    expect(collectText(secondDetail).replace(/\s+/g, " ")).toContain("OpenAI · gpt-4.1-mini");

    // Clicking the expanded row again collapses it.
    breakdownRows(secondExpanded)[2]?.props?.onClick?.({} as MouseEvent);
    expect(usageExpandedRow.value).toBeNull();
    expect(findNodes(GatewayView({ ...callbacks, onRefresh }), n => String(n.props?.class ?? "").includes("gw-usage-row-detail"))).toHaveLength(0);

    // Switching time window clears any open row expansion.
    breakdownRows(GatewayView({ ...callbacks, onRefresh }))[0]?.props?.onClick?.({} as MouseEvent);
    expect(usageExpandedRow.value).not.toBeNull();
    buttonByText(GatewayView({ ...callbacks, onRefresh }), "1h", "gw-usage-window")?.props?.onClick?.({} as MouseEvent);
    expect(usageWindow.value).toBe("1h");
    expect(refreshes).toBe(1);
    expect(usageExpandedRow.value).toBeNull();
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
    expect(breakdownRows(pending)).toHaveLength(3);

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
    expect(rows).toHaveLength(2);
    expect(rowPrimary(rows[0])).toBe("Unknown plan");
    expect(rowSecondary(rows[0])).toBe("Unknown model");
    expect(rowBarWidths(rows)).toEqual(["0%", "0%"]);
    expect(rowBarWidths(rows)[0]).toBe(shareWidth(0));
    expect(collectText(rows[1])).toContain("—");
  });

  expect(nonNegative(-4)).toBe(0);
  expect(nonNegative(Number.NaN)).toBe(0);
  expect(normalizeLabel("  ", "Unknown model")).toBe("Unknown model");
  expect(formatCompactTokens(null)).toBe("—");
  expect(formatCompactTokens(500)).toBe("500");
  expect(formatCompactTokens(19_500)).toBe("19.5K");
  expect(formatCompactTokens(3_620_000)).toBe("3.62M");
  expect(buildUsageRows([], new Map(), "", "plans", "tokens", "desc")).toEqual([]);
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
    expect(rows).toHaveLength(3);
    expect(collectText(rows[0])).toContain("$6.90");
    expect(collectText(rows[1])).toContain("$0.77");
    expect(collectText(rows[2])).toContain("—");

    // Expanding each row surfaces exact pricing basis.
    rows[0]?.props?.onClick?.({} as MouseEvent);
    expect(collectText(findNodes(GatewayView(callbacks), n => String(n.props?.class ?? "").includes("gw-usage-detail-basis"))[0]))
      .toContain("1.25× 5-min cache write");

    breakdownRows(GatewayView(callbacks))[2]?.props?.onClick?.({} as MouseEvent);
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

test("Gateway Usage renders PlanIcon from matched plan objects in Breakdown rows across Plans and Models perspectives", async () => {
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
    expect(modelHtml).toContain('data-provider="anthropic"');
    expect(modelHtml).toContain('data-provider="bedrock"');
    expect(modelHtml).toContain('data-provider="openai"');
    expect(modelHtml).toContain('data-provider="vertex"');
  });
});
