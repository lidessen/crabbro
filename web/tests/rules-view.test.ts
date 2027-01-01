import { afterEach, expect, test } from "bun:test";
import { createRuntime, type VNode } from "meowjsx";
import { createWebRenderer } from "meowjsx/web";
import { componentContent, snapshotVNode } from "./component-content";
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
  if (typeof vnode.type === "function") return collectText(componentContent(vnode));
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
  expect(offline).toContain('href="#offload"');
  expect(offline).toContain("Refresh");
  expect(offline).toMatch(/role="status"[^>]*>Offline/);
  expect(offline).not.toContain(fileRule.name!);
  expect(offline).not.toContain("<table");

  snapshot.value = { ...live, rulesAvailable: false };
  const unavailable = render();
  expect(unavailable).toMatch(/role="status"/);
  expect(unavailable).not.toContain("Disable");
  expect(unavailable).not.toContain("<table");

  snapshot.value = { ...live, rules: [] };
  const empty = render();
  expect(empty).toMatch(/role="status"/);
  expect(empty).not.toContain("<table");
});

test("Rules renders a compact sorted table without raw scripts", () => {
  snapshot.value = live;
  const html = render();

  expect(html).not.toContain("removeRequestHeader");
  expect(html).not.toContain("version: 1");
  expect(html).toContain("Strip telemetry headers");
  expect(html).toContain("strip-telemetry");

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

  for (const id of ["offload-claude", "partner-policy"]) {
    expect(row(id)).toContain("Read-only");
    expect(row(id)).not.toContain("<button");
  }
  expect(row("strip-telemetry")).toContain(">Disable</button>");
  expect(row("timeout-guard")).toContain(">Enable</button>");
});

test("Rules search and enabled-status filter narrow rows and support clearing filters", () => {
  snapshot.value = live;
  const tree = RulesView();
  const searchInput = findNodes(tree, n => n.type === "input")[0];
  const onInput = searchInput.props.onInput as (e: Event) => void;

  findButton(tree, "Disabled")!.props.onClick();
  let html = render();
  expect(html).toContain("timeout-guard");
  expect(html).toContain("partner-policy");
  expect(html).not.toContain("strip-telemetry");
  expect(html).not.toContain("offload-claude");

  onInput({ target: { value: "partner" } } as unknown as Event);
  html = render();
  expect(html).toContain("partner-policy");
  expect(html).not.toContain("timeout-guard");

  onInput({ target: { value: "nonexistent-rule-xyz" } } as unknown as Event);
  html = render();
  expect(html).not.toContain("<table");
  expect(html).toContain("Clear filters");

  findButton(RulesView(), "Clear filters")!.props.onClick();
  html = render();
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

  const disableBtn = findButton(RulesView(), "Disable")!;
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
  expect(updatedRow).toContain(">Enable</button>");
});

test("failed updates leave rules unchanged and a manual refresh clears the error", async () => {
  snapshot.value = live;
  mockBridge(async method => {
    if (method === "Bridge.Snapshot") return { ...live, rules: [] };
    throw new Error("Update rejected");
  });

  await findButton(RulesView(), "Disable")!.props.onClick();
  expect(render()).toMatch(/role="alert"/);
  expect(findButton(RulesView(), "Disable")!.props.disabled).toBe(false);

  await findButton(RulesView(), "Refresh")!.props.onClick();
  const refreshed = render();
  expect(refreshed).not.toMatch(/role="alert"/);
  expect(refreshed).not.toContain("<table");
});
