import { expect, test } from "bun:test";
import { emptyAnswer, mergeGateway, type GatewaySnapshot } from "../src/gateway-contract";
import { parseView } from "../src/navigation";

const fresh: GatewaySnapshot = {
  status: { enabled: true, planCount: 1, healthyPlans: 1, routeCount: 1 },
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

test("empty answers distinguish unknown, stale, off and fresh reads", () => {
  expect(emptyAnswer("Plans", "unknown", true)).toContain("until crabbrod answers");
  expect(emptyAnswer("Plans", "stale", true)).toContain("last successful answer");
  expect(emptyAnswer("Plans", "fresh", true)).toContain("gateway is off");
  expect(emptyAnswer("Plans", "fresh", false, "~/.crabbro/gateway/plans/")).toContain("Check ~/.crabbro/gateway/plans/");
});
