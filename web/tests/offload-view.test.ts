import { afterEach, expect, test } from "bun:test";
import { createRuntime, type VNode } from "meowjsx";
import { createWebRenderer } from "meowjsx/web";
import { OffloadView } from "../src/blocks/offload-view";
import { emptySnapshot, snapshot, type Request } from "../src/data";

const renderer = createWebRenderer(createRuntime());
const render = () => renderer.renderToHtml(OffloadView());
const rule = {
  id: "proxy", name: "Editor", match: "POST example.test/chat",
  targets: ["primary", "${{ vars.target }}", ""], enabled: true, source: "file",
};
const live = { ...emptySnapshot, connected: true, rulesAvailable: true, offloads: [rule] };
const originalWindow = globalThis.window;

afterEach(() => {
  snapshot.value = emptySnapshot;
  if (originalWindow === undefined) Reflect.deleteProperty(globalThis, "window");
  else globalThis.window = originalWindow;
});

test("Offload keeps navigation available and hides stale controls when rules cannot be read", () => {
  snapshot.value = { ...live, connected: false };
  const offline = render();
  expect(offline).toContain("#pearl-ico-route");
  expect(offline).toContain('href="#rules"');
  expect(offline).toContain("Refresh");
  expect(offline).toMatch(/<aside[^>]+aria-labelledby="[^"]+"[^>]*>.*Gateway routing.*Routes matching proxy requests.*<\/aside>/);
  expect(offline).toMatch(/<p[^>]+role="status"[^>]*>Offline/);
  expect(offline).not.toContain(rule.name);
  snapshot.value = { ...live, rulesAvailable: false };
  expect(render()).toContain("rules are unavailable");
  expect(render()).not.toContain("Disable rule");
  snapshot.value = { ...live, offloads: [] };
  expect(render()).toContain("No offload rules reported");
});

function request(startedAt: string, ruleId: string, status: number, outcome: string): Request {
  return {
    id: startedAt, startedAt, status, method: "POST", url: "https://example.test/chat", durationMs: 1,
    offloadAttempts: [{ ruleId, outcome }],
  };
}

test("policies show the latest matching capture regardless of order and mask dynamic targets", () => {
  const latest = request("2026-05-04T01:02:03Z", rule.id, 502, "failed");
  snapshot.value = { ...live, requests: [
    request("2026-05-05T01:02:03Z", "other", 404, "unrelated"),
    latest,
    request("2026-05-01T01:02:03Z", rule.id, 200, "forwarded"),
  ] };
  const html = render();
  expect(html).toContain(rule.match);
  expect(html).toContain("primary · Dynamic target · Dynamic target");
  expect(html).not.toContain("vars.target");
  expect(html).toContain("failed · HTTP 502");
  expect(html).toContain(new Date(latest.startedAt).toLocaleString());
  expect(html).not.toContain("HTTP 200");
  expect(html).not.toContain("unrelated");
  snapshot.value = live;
  expect(render()).toContain("No hits yet");
});

function button(node: unknown, label: string): VNode | undefined {
  if (!node || typeof node !== "object") return;
  if (Array.isArray(node)) return node.map(child => button(child, label)).find(Boolean);
  if ("value" in node) return button(node.value, label);
  const vnode = node as VNode;
  const children = vnode.props?.children;
  if (vnode.type === "button" && Array.isArray(children) && children.includes(label)) return vnode;
  return button(children, label);
}

function mockBridge(call: (method: string, ...args: unknown[]) => Promise<unknown>) {
  Object.assign(globalThis, { window: { mygo: { call } } });
}

test("a pending toggle blocks duplicate writes and refreshes the rule from the bridge", async () => {
  snapshot.value = live;
  const calls: unknown[][] = [];
  mockBridge(async (method, ...args) => {
    calls.push([method, ...args]);
    if (method === "Bridge.Snapshot") return { ...live, offloads: [{ ...rule, enabled: false }] };
  });
  const click = button(OffloadView(), "Disable rule")!.props.onClick as () => Promise<void>;
  const pending = click();
  expect(button(OffloadView(), "Disable rule")!.props.disabled).toBe(true);
  expect(button(OffloadView(), "Refresh")!.props.disabled).toBe(true);
  await click();
  await pending;
  expect(calls).toEqual([["Bridge.SetRuleEnabled", rule.id, false], ["Bridge.Snapshot"]]);
  expect(render()).toContain("Enable rule");
});

test("failed updates leave the rule unchanged and a manual refresh clears the error", async () => {
  snapshot.value = live;
  mockBridge(async method => {
    if (method === "Bridge.Snapshot") return { ...live, offloads: [] };
    throw new Error("Update rejected");
  });
  await button(OffloadView(), "Disable rule")!.props.onClick();
  expect(render()).toContain("Could not update the offload rule.");
  expect(button(OffloadView(), "Disable rule")!.props.disabled).toBe(false);
  await button(OffloadView(), "Refresh")!.props.onClick();
  expect(render()).not.toContain("Could not update");
  expect(render()).toContain("No offload rules reported");
});
