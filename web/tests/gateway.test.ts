import { expect, test } from "bun:test";
import type { ReadableSignal, VNode } from "meowjsx";
import { Icon } from "../src/blocks/workbench-icons";
import { GatewayView } from "../src/blocks/gateway-view";
import { OffloadView } from "../src/blocks/offload-view";
import { emptySnapshot, snapshot } from "../src/data";
import { emptyAnswer, mergeGateway, type GatewaySnapshot } from "../src/gateway-contract";
import { gatewaySnapshot } from "../src/gateway-store";
import { gatewaySection, parseView } from "../src/navigation";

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
    const [, , offloadList] = OffloadView().props.children as [VNode, unknown, ReadableSignal<ReadableSignal<VNode>>];
    const [plan, file, legacy] = offloadList.value.value.props.children as VNode[];
    const controls = (panel: VNode) => {
      const [, status, , toggle] = panel.props.children as [VNode, VNode, unknown, VNode | false];
      return { label: (status.props.children as string[]).join(""), toggle };
    };

    expect(controls(plan)).toEqual({ label: "Enabled · Managed by plan", toggle: false });
    expect(controls(file)).toMatchObject({
      label: "Disabled", toggle: { type: "button", props: { disabled: false, children: [{ type: Icon, props: { name: "switch" } }, "Enable rule"] } },
    });
    expect(controls(legacy)).toMatchObject({
      label: "Enabled", toggle: { type: "button", props: { disabled: false, children: [{ type: Icon, props: { name: "switch" } }, "Disable rule"] } },
    });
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
    const vnode = node as { type: (props?: unknown) => unknown; props?: unknown };
    return collectText(vnode.type(vnode.props ?? {}));
  }
  if ("props" in node) {
    const props = (node as { props?: { children?: unknown; title?: unknown } }).props;
    return [collectText(props?.title), collectText(props?.children)].join(" ");
  }
  return "";
}

test("Gateway plans view renders billing summary and honest Unspecified fallback", () => {
  const previousSnapshot = gatewaySnapshot.value;
  const previousSection = gatewaySection.value;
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
    const view = GatewayView({ onSelect: () => {}, onAction: async () => {}, onRefresh: async () => {} });
    const text = collectText(view);
    expect(text).toContain("Billing: Unspecified");
    expect(text).toContain("One-month coding pass");
    expect(text).toContain("Token pass · One-time · Expiring");
    expect(text).toContain("Expires");
  } finally {
    gatewaySnapshot.value = previousSnapshot;
    gatewaySection.value = previousSection;
  }
});
