import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { mergeGateway, type GatewayCallbacks, type GatewaySnapshot } from "../src/gateway-contract";
import { gatewayBusy, gatewayLoading, gatewaySnapshot, usageWindow } from "../src/gateway-store";
import { gatewaySection } from "../src/navigation";
import { GatewayView } from "../src/blocks/gateway-view";
import { UsageTrendChart, activeTrendIndex, resetTrendInspection } from "../src/blocks/gateway/usage-trend";
import { GatewayPlans, selectedPlanId } from "../src/blocks/gateway/plans";
import { GatewayRoutes, selectedRouteId } from "../src/blocks/gateway/routes";
import { usageDetailPair, usageDrillGroup, usageDrillQuery, usagePerspective, usageQuery } from "../src/blocks/gateway/usage";
import { RulesView, resetRulesViewState } from "../src/blocks/rules-view";
import { PluginsView, refreshPlugins, resetPluginsViewState } from "../src/blocks/plugins-view";
import { emptySnapshot, snapshot } from "../src/data";
import { refreshSnapshot, resetSnapshotStoreState } from "../src/snapshot-store";
import { collectTestText, createDomPerfHarness, findTestNodes, hasClass } from "./dom-perf-harness";

const noopCallbacks: GatewayCallbacks = {
  onSelect: () => {},
  onRefresh: async () => {},
  onAction: async () => {},
  onResetQuota: async () => ({
    plan: "",
    scope: "",
    dryRun: true,
    redeemed: false,
    couponsAvailable: 0,
  }),
};

function makeGatewaySnapshot(totalTokens: number): GatewaySnapshot {
  return {
    status: { enabled: true, listenAddr: "127.0.0.1:23881", planCount: 2, healthyPlans: 2, routeCount: 2 },
    statusFreshness: "fresh",
    plans: [
      {
        id: "plan-a",
        name: "Plan A",
        provider: "openai",
        state: "ready",
        quotaFreshness: "fresh",
        quotaWindows: [],
      },
      {
        id: "plan-b",
        name: "Plan B",
        provider: "anthropic",
        state: "ready",
        quotaFreshness: "fresh",
        quotaWindows: [],
      },
    ],
    plansFreshness: "fresh",
    routes: [
      {
        id: "route-a",
        name: "Route A",
        enabled: true,
        priority: 1,
        family: "openai",
        fallback: false,
        targets: [{ plan: "plan-a", model: "gpt-5", priority: 1, enabled: true }],
      },
      {
        id: "route-b",
        name: "Route B",
        enabled: true,
        priority: 2,
        family: "anthropic",
        fallback: false,
        targets: [{ plan: "plan-b", model: "claude-sonnet", priority: 1, enabled: true }],
      },
    ],
    routesFreshness: "fresh",
    usage: {
      window: "24h",
      totals: {
        plan: "",
        model: "",
        requests: 42,
        errors: 0,
        inputTokens: Math.floor(totalTokens * 0.7),
        outputTokens: Math.floor(totalTokens * 0.3),
        totalTokens,
      },
      buckets: [
        {
          plan: "plan-a",
          model: "gpt-5",
          requests: 30,
          errors: 0,
          inputTokens: Math.floor(totalTokens * 0.5),
          outputTokens: Math.floor(totalTokens * 0.2),
          totalTokens: Math.floor(totalTokens * 0.7),
        },
        {
          plan: "plan-b",
          model: "claude-sonnet",
          requests: 12,
          errors: 0,
          inputTokens: Math.floor(totalTokens * 0.2),
          outputTokens: Math.floor(totalTokens * 0.1),
          totalTokens: Math.floor(totalTokens * 0.3),
        },
      ],
      trend: {
        startMs: 1_700_000_000_000,
        stepMs: 3_600_000,
        current: [
          { requests: 5, errors: 0, totalTokens: 1000 },
          { requests: 10, errors: 0, totalTokens: 2000 },
          { requests: 8, errors: 1, totalTokens: 1500 },
          { requests: 12, errors: 0, totalTokens: 2500 },
          { requests: 7, errors: 0, totalTokens: 1200 },
        ],
      },
    },
    usageFreshness: "fresh",
    resetHistory: [],
    resetHistoryFreshness: "fresh",
    resetGuards: [],
    resetGuardsFreshness: "fresh",
  };
}

describe("Crabbro frontend performance invariants", () => {
  test("main.tsx disables unused runtime Tailwind, uses opt-in theme assembly, and gates polling on visibility", () => {
    const main = readFileSync(new URL("../src/main.tsx", import.meta.url), "utf8");
    expect(main).toContain("tailwind: false");
    expect(main).toContain("assembleMeowtailTheme");
    expect(main).not.toContain("defineMeowtailTheme");
    expect(main).toContain("document.hidden");
    expect(main).toContain("visibilitychange");
  });

  test("identical poll snapshots preserve object identity and trigger zero DOM mutations", async () => {
    const initial = makeGatewaySnapshot(10_000);
    const identical = makeGatewaySnapshot(10_000);
    expect(mergeGateway(initial, identical)).toBe(initial);

    resetSnapshotStoreState();
    const base = {
      ...emptySnapshot,
      connected: true,
      rulesAvailable: true,
      rules: [{ id: "r1", name: "Rule 1", enabled: true, priority: 10 }],
    };
    snapshot.value = base;
    await refreshSnapshot(async () => ({
      ...emptySnapshot,
      connected: true,
      rulesAvailable: true,
      rules: [{ id: "r1", name: "Rule 1", enabled: true, priority: 10 }],
    }));
    expect(snapshot.value).toBe(base);
  });

  test("GatewayView preserves nav, refresh button, and Usage search input across 5s snapshot polls", async () => {
    usagePerspective.value = "plans";
    usageQuery.value = "";
    usageDrillGroup.value = null;
    usageDrillQuery.value = "";
    usageDetailPair.value = null;
    usageWindow.value = "24h";
    gatewaySection.value = "usage";
    gatewayBusy.value = false;
    gatewayLoading.value = false;
    gatewaySnapshot.value = makeGatewaySnapshot(10_000);

    const { renderer, counts, resetCounts, createRoot } = createDomPerfHarness();
    const root = createRoot();
    const mounted = renderer.render(GatewayView(noopCallbacks), root);
    try {
      const navBefore = findTestNodes(root, n => n.tag === "nav" && hasClass(n, "gw-nav"))[0];
      const refreshBtnBefore = findTestNodes(root, n => n.tag === "button" && hasClass(n, "gw-btn"))[0];
      const searchInputBefore = findTestNodes(root, n => n.tag === "input" && n.props.type === "search")[0];
      expect(navBefore).toBeDefined();
      expect(refreshBtnBefore).toBeDefined();
      expect(searchInputBefore).toBeDefined();

      // Simulate an identical poll -> 0 DOM work.
      resetCounts();
      gatewaySnapshot.value = mergeGateway(gatewaySnapshot.value, makeGatewaySnapshot(10_000));
      await Promise.resolve();
      expect(counts.creates).toBe(0);
      expect(counts.removes).toBe(0);

      // Simulate an incremental 5s poll with updated token count -> search input & nav stay mounted!
      gatewayLoading.value = true;
      await Promise.resolve();
      gatewaySnapshot.value = mergeGateway(gatewaySnapshot.value, makeGatewaySnapshot(12_500));
      gatewayLoading.value = false;
      await Promise.resolve();

      const navAfter = findTestNodes(root, n => n.tag === "nav" && hasClass(n, "gw-nav"))[0];
      const refreshBtnAfter = findTestNodes(root, n => n.tag === "button" && hasClass(n, "gw-btn"))[0];
      const searchInputAfter = findTestNodes(root, n => n.tag === "input" && n.props.type === "search")[0];
      expect(navAfter).toBe(navBefore);
      expect(refreshBtnAfter).toBe(refreshBtnBefore);
      expect(searchInputAfter).toBe(searchInputBefore);
      expect(collectTestText(root)).toContain("12.5K");
    } finally {
      mounted.unmount();
    }
  });

  test("UsageTrendChart preserves slider surface and SVG across bucket hover and omits duplicate onMouseMove", async () => {
    resetTrendInspection();
    const snap = makeGatewaySnapshot(10_000);
    const { renderer, counts, resetCounts, createRoot } = createDomPerfHarness();
    const root = createRoot();
    const mounted = renderer.render(
      UsageTrendChart({ window: "24h", trend: snap.usage.trend, usageFreshness: "fresh" }),
      root,
    );
    try {
      const surfaceBefore = findTestNodes(root, n => hasClass(n, "gw-trend-surface"))[0];
      const svgBefore = findTestNodes(root, n => n.tag === "svg")[0];
      expect(surfaceBefore).toBeDefined();
      expect(svgBefore).toBeDefined();
      expect(surfaceBefore.props.onPointerMove).toBeTypeOf("function");
      expect(surfaceBefore.props.onMouseMove).toBeUndefined();

      resetCounts();
      for (const idx of [0, 1, 2, 3, 4, null]) {
        activeTrendIndex.value = idx;
        await Promise.resolve();
      }

      const surfaceAfter = findTestNodes(root, n => hasClass(n, "gw-trend-surface"))[0];
      const svgAfter = findTestNodes(root, n => n.tag === "svg")[0];
      expect(surfaceAfter).toBe(surfaceBefore);
      expect(svgAfter).toBe(svgBefore);
      // Sweeping across all 5 buckets updates only the tiny readout spans, never the SVG or slider.
      expect(counts.creates).toBeLessThanOrEqual(15);
    } finally {
      mounted.unmount();
      resetTrendInspection();
    }
  });

  test("GatewayPlans and GatewayRoutes keep master list rows mounted when changing selection", async () => {
    const snap = makeGatewaySnapshot(10_000);
    const { renderer, createRoot } = createDomPerfHarness();

    selectedPlanId.value = "plan-a";
    const plansRoot = createRoot();
    const mountedPlans = renderer.render(
      GatewayPlans({ data: snap, actions: noopCallbacks, busy: false }),
      plansRoot,
    );
    try {
      const rowsBefore = findTestNodes(plansRoot, n => hasClass(n, "gw-plan-row"));
      expect(rowsBefore).toHaveLength(2);
      selectedPlanId.value = "plan-b";
      await Promise.resolve();
      const rowsAfter = findTestNodes(plansRoot, n => hasClass(n, "gw-plan-row"));
      expect(rowsAfter).toHaveLength(2);
      expect(rowsAfter[0]).toBe(rowsBefore[0]);
      expect(rowsAfter[1]).toBe(rowsBefore[1]);
      expect(rowsAfter[1].props["aria-pressed"]).toBe("true");
    } finally {
      mountedPlans.unmount();
    }

    selectedRouteId.value = "route-a";
    const routesRoot = createRoot();
    const mountedRoutes = renderer.render(GatewayRoutes({ data: snap }), routesRoot);
    try {
      const rowsBefore = findTestNodes(routesRoot, n => hasClass(n, "gw-route-row"));
      expect(rowsBefore).toHaveLength(2);
      selectedRouteId.value = "route-b";
      await Promise.resolve();
      const rowsAfter = findTestNodes(routesRoot, n => hasClass(n, "gw-route-row"));
      expect(rowsAfter).toHaveLength(2);
      expect(rowsAfter[0]).toBe(rowsBefore[0]);
      expect(rowsAfter[1]).toBe(rowsBefore[1]);
      expect(rowsAfter[1].props["aria-expanded"]).toBe("true");
    } finally {
      mountedRoutes.unmount();
    }
  });

  test("RulesView keeps search input and Table mounted while typing filters and refreshing snapshot", async () => {
    resetRulesViewState();
    snapshot.value = {
      ...emptySnapshot,
      connected: true,
      rulesAvailable: true,
      rules: [
        { id: "rule-1", name: "Alpha", enabled: true, priority: 1 },
        { id: "rule-2", name: "Beta", enabled: false, priority: 2 },
      ],
      offloads: [{ id: "rule-1", source: "gateway-plan" }],
    };

    const { renderer, createRoot } = createDomPerfHarness();
    const root = createRoot();
    const mounted = renderer.render(RulesView(), root);
    try {
      const inputBefore = findTestNodes(root, n => hasClass(n, "ops-rules-input"))[0];
      const tableBefore = findTestNodes(root, n => n.tag === "table")[0];
      expect(inputBefore).toBeDefined();
      expect(tableBefore).toBeDefined();

      // Type a search query into the rules input.
      const onInput = inputBefore.props.onInput as (event: { target: { value: string } }) => void;
      onInput({ target: { value: "Alpha" } });
      await Promise.resolve();

      expect(findTestNodes(root, n => hasClass(n, "ops-rules-input"))[0]).toBe(inputBefore);
      expect(findTestNodes(root, n => n.tag === "table")[0]).toBe(tableBefore);

      // Refresh snapshot with updated priority -> input and table remain mounted.
      snapshot.value = {
        ...snapshot.value,
        rules: [
          { id: "rule-1", name: "Alpha", enabled: true, priority: 5 },
          { id: "rule-2", name: "Beta", enabled: false, priority: 2 },
        ],
      };
      await Promise.resolve();

      expect(findTestNodes(root, n => hasClass(n, "ops-rules-input"))[0]).toBe(inputBefore);
      expect(findTestNodes(root, n => n.tag === "table")[0]).toBe(tableBefore);
    } finally {
      mounted.unmount();
      resetRulesViewState();
    }
  });

  test("PluginsView keeps OAuth disclosure and code inputs mounted while typing", async () => {
    resetPluginsViewState();
    const prevWindow = (globalThis as { window?: unknown }).window;
    const snap = {
      nativeAvailable: true,
      nativePlugins: [],
      openCodeAvailable: true,
      openCodeStatus: "available",
      openCodeProviders: [
        {
          id: "test-auth",
          providerId: "test-provider",
          name: "Test Auth Plugin",
          spec: "@acme/test-auth@1.0.0",
          enabled: true,
          models: [],
          authMethods: [{ index: 0, label: "OAuth code", type: "oauth" }],
        },
      ],
      accountsAvailable: true,
      openCodeAccounts: [],
    };
    (globalThis as { window?: unknown }).window = {
      mygo: {
        call: async (method: string) => {
          if (method === "Bridge.ListPluginsSnapshot") return snap;
          if (method === "Bridge.StartOpenCodeAuth") {
            return {
              sessionId: "sess-1",
              method: "code",
              url: "https://example.com/oauth",
              instructions: "Paste code",
            };
          }
          if (method === "Bridge.CancelOpenCodeAuth") return {};
          throw new Error(`unexpected ${method}`);
        },
      },
    };
    try {
      await refreshPlugins("opencode:test-auth");
      const { renderer, createRoot } = createDomPerfHarness();
      const root = createRoot();
      const mounted = renderer.render(PluginsView(), root);
      try {
        // Click the OAuth method button to enter disclosure stage.
        const methodBtn = findTestNodes(
          root,
          n => n.tag === "button" && collectTestText(n).includes("OAuth code"),
        )[0];
        expect(methodBtn).toBeDefined();
        (methodBtn.props.onClick as () => void)();
        await Promise.resolve();

        const planInputBefore = findTestNodes(root, n => n.tag === "input" && n.props.name === "authPlanId")[0];
        expect(planInputBefore).toBeDefined();
        const onPlanInput = planInputBefore.props.onInput as (event: { target: { value: string } }) => void;
        onPlanInput({ target: { value: "my" } });
        await Promise.resolve();
        onPlanInput({ target: { value: "my-plan" } });
        await Promise.resolve();

        const planInputAfter = findTestNodes(root, n => n.tag === "input" && n.props.name === "authPlanId")[0];
        expect(planInputAfter).toBe(planInputBefore);

        // Confirm risk checkbox and start OAuth code flow.
        const riskCheck = findTestNodes(root, n => n.tag === "input" && n.props.name === "authRiskConfirm")[0];
        expect(riskCheck).toBeDefined();
        (riskCheck.props.onChange as (event: { target: { checked: boolean } }) => void)({
          target: { checked: true },
        });
        await Promise.resolve();

        const startBtn = findTestNodes(
          root,
          n => n.tag === "button" && collectTestText(n).includes("Start authorization"),
        )[0];
        expect(startBtn).toBeDefined();
        await (startBtn.props.onClick as () => Promise<void>)();
        await Promise.resolve();

        const codeInputBefore = findTestNodes(root, n => n.tag === "input" && n.props.name === "authCode")[0];
        expect(codeInputBefore).toBeDefined();
        const onCodeInput = codeInputBefore.props.onInput as (event: { target: { value: string } }) => void;
        onCodeInput({ target: { value: "abc" } });
        await Promise.resolve();
        onCodeInput({ target: { value: "abcdef" } });
        await Promise.resolve();

        const codeInputAfter = findTestNodes(root, n => n.tag === "input" && n.props.name === "authCode")[0];
        expect(codeInputAfter).toBe(codeInputBefore);
      } finally {
        mounted.unmount();
      }
    } finally {
      resetPluginsViewState();
      (globalThis as { window?: unknown }).window = prevWindow;
    }
  });
});
