import { Table, type TableProps } from "meowtail/components";
import { componentContent, snapshotVNode } from "./component-content";
import { afterEach, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { createRuntime, type VNode } from "meowjsx";
import { createWebRenderer } from "meowjsx/web";
import { resetRulesViewState, RulesView } from "../src/blocks/rules-view";
import { emptySnapshot, snapshot, type OffloadRule, type Rule } from "../src/data";

type RuleWithExtras = Rule & { source?: string; script?: string };

const renderer = createWebRenderer(createRuntime());
const render = () => renderer.renderToHtml(RulesView());

const planRule: RuleWithExtras = {
  id: "offload-claude",
  name: "Claude Code gateway offload",
  enabled: true,
  priority: 100,
  script: "version: 1\nmatch:\n  host: api.anthropic.com\n",
};
const fileRule: RuleWithExtras = {
  id: "strip-telemetry",
  name: "Strip telemetry headers",
  enabled: true,
  priority: 50,
  source: "file",
  script: "version: 1\nonRequest:\n  - uses: removeRequestHeader\n",
};
const customManagedRule: RuleWithExtras = {
  id: "partner-policy",
  name: "Partner policy",
  enabled: false,
  priority: 75,
  source: "partner-sync",
};
const apiRule: RuleWithExtras = {
  id: "timeout-guard",
  enabled: false,
  priority: 40,
};

const planOffload: OffloadRule = {
  id: "offload-claude",
  name: "Claude Code gateway offload",
  match: "POST api.anthropic.com/v1/messages",
  targets: ["coding-main"],
  source: "gateway-plan",
  enabled: true,
};

const live = {
  ...emptySnapshot,
  connected: true,
  rulesAvailable: true,
  rules: [planRule, fileRule, customManagedRule, apiRule],
  offloads: [planOffload],
};

const originalWindow = globalThis.window;

afterEach(() => {
  resetRulesViewState();
  snapshot.value = emptySnapshot;
  if (originalWindow === undefined) Reflect.deleteProperty(globalThis, "window");
  else globalThis.window = originalWindow;
});

function visitNodes(node: unknown, visit: (vnode: VNode) => void) {
  if (!node || typeof node !== "object") return;
  if (Array.isArray(node)) {
    node.forEach(child => visitNodes(child, visit));
    return;
  }
  if ("value" in node) {
    visitNodes((node as { value: unknown }).value, visit);
    return;
  }
  const vnode = node as VNode & { type?: unknown; props?: Record<string, unknown> };
  if (typeof vnode.type === "function") {
    visit(vnode);
    visitNodes(componentContent(vnode), visit);
    return;
  }
  if (typeof vnode.type === "string") {
    visit(vnode);
    visitNodes(vnode.props?.children, visit);
  }
}

function collectText(node: unknown): string {
  if (typeof node === "string" || typeof node === "number") return String(node);
  if (!node || typeof node !== "object") return "";
  if (Array.isArray(node)) return node.map(collectText).join("");
  if ("value" in node) return collectText((node as { value: unknown }).value);
  const vnode = node as VNode & { type?: unknown; props?: Record<string, unknown> };
  if (typeof vnode.type === "function") {
    return collectText(componentContent(vnode));
  }
  return collectText(vnode.props?.children);
}

function findNodes(node: unknown, match: (vnode: VNode) => boolean): VNode[] {
  const results: VNode[] = [];
  visitNodes(node, vnode => {
    const snap = typeof vnode.type === "string" ? snapshotVNode(vnode) : vnode;
    if (match(snap)) results.push(snap);
  });
  return results;
}

function findButton(node: unknown, label: string): VNode | undefined {
  return findNodes(node, n => n.type === "button" && collectText(n).trim() === label)[0];
}

function mockBridge(call: (method: string, ...args: unknown[]) => Promise<unknown>) {
  Object.assign(globalThis, { window: { mygo: { call } } });
}

test("Rules keeps navigation available and hides stale controls when offline or unavailable", () => {
  snapshot.value = { ...live, connected: false };
  const offline = render();
  expect(offline).toContain("#pearl-ico-sliders");
  expect(offline).toContain('href="#offload"');
  expect(offline).toContain("Refresh");
  expect(offline).toContain("Offline");
  expect(offline).not.toContain(fileRule.name!);
  expect(offline).not.toContain("<table");

  snapshot.value = { ...live, rulesAvailable: false };
  const unavailable = render();
  expect(unavailable).toContain("Rules are unavailable");
  expect(unavailable).not.toContain("Disable");
  expect(unavailable).not.toContain("<table");

  snapshot.value = { ...live, rules: [] };
  const empty = render();
  expect(empty).toContain("No rules reported");
  expect(empty).not.toContain("ops-rules-toolbar");
});

test("Rules renders compact table without fake match scope or raw scripts, and sorts deterministically", () => {
  snapshot.value = live;
  const html = render();

  const table = findNodes(RulesView(), n => n.type === Table)[0].props as TableProps;
  expect(table.narrow).toBe("stack");
  expect(table.columns.every(column => column.resizable === false)).toBe(true);
  expect(html).toContain('<table aria-label="Rules"');
  expect([...html.matchAll(/data-label="([^"]+)"/g)].slice(0, 5).map(([, label]) => label))
    .toEqual(["Rule", "Status", "Priority", "Source", "Action"]);
  expect(html).toMatch(/<aside[^>]+aria-labelledby="[^"]+"[^>]*>.*Rule evaluation.*Priority order.*<\/aside>/);
  expect(html).toContain(">Rule<");
  expect(html).toContain(">Status<");
  expect(html).toContain(">Priority<");
  expect(html).toContain(">Source<");
  expect(html).toContain(">Action<");

  expect(html).not.toContain("Match scope");
  expect(html).not.toContain("Configured");
  expect(html).not.toContain("Staging preview");
  expect(html).not.toContain("removeRequestHeader");
  expect(html).not.toContain("version: 1");

  expect(html).toContain("timeout-guard");
  expect(html).toContain("Unspecified");
  expect(html).toContain("Strip telemetry headers");
  expect(html).toContain("strip-telemetry");
  expect(html).toContain("File");

  // Deterministic ascending priority order: 40, 50, 75, 100
  const rows = html.split("<tr data-row-id=").slice(1);
  expect(rows.map(row => row.split('"')[1])).toEqual([
    "timeout-guard",
    "strip-telemetry",
    "partner-policy",
    "offload-claude",
  ]);
});

test("Rules renders plan-managed and other managed rules read-only while non-managed rules can be toggled", () => {
  snapshot.value = live;
  const html = render();
  const rows = html.split("<tr data-row-id=").slice(1).map(part => part.split("</tr>")[0]);
  const row = (id: string) => rows.find(part => part.startsWith(`"${id}"`))!;

  const planRow = row("offload-claude");
  expect(planRow).toContain(">Gateway plan<");
  expect(planRow).toContain(">Read-only · Managed by plan<");
  expect(planRow).not.toContain("<button");

  const customRow = row("partner-policy");
  expect(customRow).toContain(">partner-sync<");
  expect(customRow).toContain(">Read-only · Managed<");
  expect(customRow).not.toContain("<button");

  const fileRow = row("strip-telemetry");
  expect(fileRow).toContain(">File<");
  expect(fileRow).toContain("#pearl-ico-switch");
  expect(fileRow).toContain(">Disable</button>");

  const apiRow = row("timeout-guard");
  expect(apiRow).toContain(">Unspecified<");
  expect(apiRow).toContain(">Enable</button>");
});

test("Rules search and enabled-status filter narrow rows and support clearing filters", () => {
  snapshot.value = live;
  const tree = RulesView();

  const searchInput = findNodes(tree, n => n.type === "input")[0];
  expect(searchInput).toBeDefined();
  const onInput = searchInput.props.onInput as (e: Event) => void;

  // Filter by status: Disabled
  findButton(tree, "Disabled")!.props.onClick();
  let html = render();
  expect(html).toContain("2 of 4 rules");
  expect(html).toContain("timeout-guard");
  expect(html).toContain("partner-policy");
  expect(html).not.toContain("strip-telemetry");
  expect(html).not.toContain("offload-claude");

  // Combine with search query by source/name
  onInput({ target: { value: "partner" } } as unknown as Event);
  html = render();
  expect(html).toContain("1 of 4 rules");
  expect(html).toContain("partner-policy");
  expect(html).not.toContain("timeout-guard");

  // Search with no match renders filtered-empty state with Clear filters button
  onInput({ target: { value: "nonexistent-rule-xyz" } } as unknown as Event);
  html = render();
  expect(html).toContain("0 of 4 rules");
  expect(html).toContain("No rules match the current filter.");
  expect(html).not.toContain("<table");

  findButton(RulesView(), "Clear filters")!.props.onClick();
  html = render();
  expect(html).toContain("4 rules");
  expect(html).toContain("offload-claude");
  expect(html).toContain("strip-telemetry");
});

test("a pending toggle blocks duplicate writes and refreshes rules from the bridge", async () => {
  snapshot.value = live;
  const calls: unknown[][] = [];
  mockBridge(async (method, ...args) => {
    calls.push([method, ...args]);
    if (method === "Bridge.Snapshot") {
      return {
        ...live,
        rules: live.rules.map(r => (r.id === fileRule.id ? { ...r, enabled: false } : r)),
      };
    }
  });

  const tree = RulesView();
  const disableBtn = findButton(tree, "Disable")!;
  const click = disableBtn.props.onClick as () => Promise<void>;
  const pending = click();

  const duringTree = RulesView();
  expect(findButton(duringTree, "Disable")!.props.disabled).toBe(true);
  expect(findButton(duringTree, "Enable")!.props.disabled).toBe(true);
  expect(findButton(duringTree, "Refresh")!.props.disabled).toBe(true);

  await click();
  await pending;

  expect(calls).toEqual([["Bridge.SetRuleEnabled", fileRule.id, false], ["Bridge.Snapshot"]]);
  const updatedRow = render().split('<tr data-row-id="strip-telemetry"')[1].split("</tr>")[0];
  expect(updatedRow).toContain(">Disabled<");
  expect(updatedRow).toContain(">Enable</button>");
});

test("failed updates leave rules unchanged and a manual refresh clears the error", async () => {
  snapshot.value = live;
  mockBridge(async method => {
    if (method === "Bridge.Snapshot") return { ...live, rules: [] };
    throw new Error("Update rejected");
  });

  await findButton(RulesView(), "Disable")!.props.onClick();
  expect(render()).toContain("Could not update the rule.");
  expect(findButton(RulesView(), "Disable")!.props.disabled).toBe(false);

  await findButton(RulesView(), "Refresh")!.props.onClick();
  const refreshed = render();
  expect(refreshed).not.toContain("Could not update");
  expect(refreshed).toContain("No rules reported");
});

test("operations.css scopes all selectors under #cb-pearl and uses only allowed tokens", () => {
  const css = readFileSync(new URL("../src/blocks/operations.css", import.meta.url), "utf8");
  const stripped = css.replace(/\/\*[\s\S]*?\*\//g, "");
  const headers = [...stripped.matchAll(/([^{}]+)\{/g)]
    .map(m => m[1].trim())
    .filter(h => !h.startsWith("@media"));

  expect(headers.length).toBeGreaterThan(15);
  for (const header of headers) {
    for (const selector of header.split(",").map(s => s.trim()).filter(Boolean)) {
      expect(selector.startsWith("#cb-pearl")).toBe(true);
    }
  }
  const allowedVars = new Set([
    "--ink", "--muted", "--soft", "--ink-disabled",
    "--glass", "--glass-quiet", "--glass-disabled", "--highlight",
    "--accent-soft", "--accent-hover", "--shadow-rest", "--shadow-active",
    "--line", "--mark", "--aqua", "--bad", "--focus",
    "--gutter", "--font", "--mono",
  ]);
  for (const [, name] of stripped.matchAll(/var\((--[a-z0-9-]+)\)/g)) {
    expect(allowedVars.has(name)).toBe(true);
  }
  expect(stripped.replace(/#cb-pearl/g, "")).not.toMatch(/#[0-9a-fA-F]{3,8}\b|rgb\(|rgba\(|hsl\(|light-dark\(/);
});
