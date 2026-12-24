import { afterEach, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { createRuntime, type VNode } from "meowjsx";
import { createWebRenderer } from "meowjsx/web";
import { DaemonView, formatUptime, resetDaemonViewState } from "../src/blocks/daemon-view";
import { emptySnapshot, snapshot, type Snapshot } from "../src/data";

const renderer = createWebRenderer(createRuntime());
const render = () => renderer.renderToHtml(DaemonView());

const live: Snapshot = {
  ...emptySnapshot,
  connected: true,
  udsPath: "~/.crabbro/proxy.sock",
  rulesAvailable: true,
  status: {
    version: "0.14.2",
    pid: 4218,
    executable: "/usr/local/bin/crabbrod",
    uptimeSeconds: 7540,
    proxyAddr: "127.0.0.1:23880",
    gatewayAddr: "127.0.0.1:23881",
    gatewayEnabled: true,
    requestCount: 184,
    ruleCount: 6,
    mitmEnabled: true,
    mitmCertInstalled: true,
  },
};

const originalWindow = globalThis.window;
const originalNavigator = globalThis.navigator;
const originalDocument = globalThis.document;

afterEach(() => {
  resetDaemonViewState();
  snapshot.value = emptySnapshot;
  if (originalWindow === undefined) Reflect.deleteProperty(globalThis, "window");
  else globalThis.window = originalWindow;
  if (originalNavigator === undefined) Reflect.deleteProperty(globalThis, "navigator");
  else Object.defineProperty(globalThis, "navigator", { value: originalNavigator, configurable: true });
  if (originalDocument === undefined) Reflect.deleteProperty(globalThis, "document");
  else globalThis.document = originalDocument;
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
    visitNodes((vnode.type as (props?: unknown) => unknown)(vnode.props ?? {}), visit);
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
    return collectText((vnode.type as (props?: unknown) => unknown)(vnode.props ?? {}));
  }
  return collectText(vnode.props?.children);
}

function findButtons(node: unknown): VNode[] {
  const results: VNode[] = [];
  visitNodes(node, vnode => {
    if (vnode.type === "button") results.push(vnode);
  });
  return results;
}

function findButtonByText(node: unknown, label: string): VNode | undefined {
  return findButtons(node).find(b => collectText(b).trim() === label);
}

function findButtonByAriaLabel(node: unknown, ariaLabel: string): VNode | undefined {
  return findButtons(node).find(b => b.props?.["aria-label"] === ariaLabel);
}

function mockBridge(call: (method: string, ...args: unknown[]) => Promise<unknown>) {
  Object.assign(globalThis, { window: { mygo: { call } } });
}

test("formatUptime formats zero and multi-unit durations deterministically", () => {
  expect(formatUptime(0)).toBe("0s");
  expect(formatUptime(42)).toBe("42s");
  expect(formatUptime(120)).toBe("2m");
  expect(formatUptime(125)).toBe("2m 5s");
  expect(formatUptime(7200)).toBe("2h");
  expect(formatUptime(7540)).toBe("2h 5m");
  expect(formatUptime(86400)).toBe("1d");
  expect(formatUptime(93600)).toBe("1d 2h");
});

test("disconnected state ignores stale status fields and never fabricates addresses or Off labels", () => {
  snapshot.value = {
    ...live,
    connected: false,
    udsPath: undefined,
    error: "Control socket unavailable",
  };
  const html = render();

  expect(html).toContain("#pearl-ico-server");
  expect(html).toContain("Disconnected");
  expect(html).toContain("Control socket unavailable");
  expect(html).toContain("Unknown");
  expect(html).toContain("Unavailable");

  // Must not leak stale status values when disconnected
  expect(html).not.toContain("0.14.2");
  expect(html).not.toContain("2h 5m");
  expect(html).not.toContain("127.0.0.1:23880");
  expect(html).not.toContain("127.0.0.1:23881");
  expect(html).not.toContain("4218");
  expect(html).not.toContain("/usr/local/bin/crabbrod");
  expect(html).not.toContain("Disabled");
  expect(html).not.toContain("Not installed");
  expect(html).not.toContain("Trusted");

  // No Copy buttons when disconnected and udsPath is absent
  expect(findButtonByAriaLabel(DaemonView(), "Copy proxy listen address")).toBeUndefined();
  expect(findButtonByAriaLabel(DaemonView(), "Copy gateway listen address")).toBeUndefined();
  expect(findButtonByAriaLabel(DaemonView(), "Copy control socket path")).toBeUndefined();
});

test("distinguishes unknown vs disabled/off vs active/enabled without fabricating defaults", () => {
  // 1. Connected but optional/missing booleans and addresses -> Unknown / Not reported (not Disabled/Off)
  snapshot.value = {
    ...emptySnapshot,
    connected: true,
    status: {
      version: "0.14.2-preview",
      proxyAddr: "127.0.0.1:23880",
      // uptimeSeconds, mitmEnabled, mitmCertInstalled, gatewayEnabled, gatewayAddr intentionally omitted
    },
  };
  const partialHtml = render();
  expect(partialHtml).toContain("Connected");
  expect(partialHtml).toContain("0.14.2-preview");
  expect(partialHtml).toContain("127.0.0.1:23880");
  expect(partialHtml).toContain('data-state="unknown"');
  expect(partialHtml).not.toContain("Disabled");
  expect(partialHtml).not.toContain("Not installed");
  expect(partialHtml).not.toContain(":23881");
  expect(partialHtml).not.toContain("0s");

  // 2. Connected with explicit disabled/off states and zero uptime
  snapshot.value = {
    ...emptySnapshot,
    connected: true,
    status: {
      version: "0.14.2",
      uptimeSeconds: 0,
      proxyAddr: "",
      gatewayEnabled: false,
      gatewayAddr: "127.0.0.1:23881", // should not appear as listening when gatewayEnabled is false
      mitmEnabled: false,
      mitmCertInstalled: false,
    },
  };
  const offHtml = render();
  expect(offHtml).toContain(">0s<");
  expect(offHtml).toContain("Not reported");
  expect(offHtml).toContain("Not listening");
  expect(offHtml).toContain('data-state="off"');
  expect(offHtml).toContain("Disabled");
  expect(offHtml).toContain("Not installed");
  expect(offHtml).not.toContain("127.0.0.1:23881");
  expect(offHtml).not.toContain(":23880");

  // 3. Connected with gatewayEnabled true but missing gatewayAddr -> Not reported, no fake :23881
  snapshot.value = {
    ...emptySnapshot,
    connected: true,
    status: {
      version: "0.14.2",
      uptimeSeconds: 15,
      proxyAddr: "127.0.0.1:23880",
      gatewayEnabled: true,
      mitmEnabled: true,
      mitmCertInstalled: true,
    },
  };
  const gwMissingAddr = render();
  expect(gwMissingAddr).toContain("Not reported");
  expect(gwMissingAddr).not.toContain(":23881");
});

test("connected view renders above-the-fold summary, Proxy, Gateway, and real runtime metadata", () => {
  snapshot.value = live;
  const html = render();

  const proxySection = html.split('aria-label="Proxy"')[1].split("</section>")[0];
  const gatewaySection = html.split('aria-label="Gateway"')[1].split("</section>")[0];

  expect(html).toContain("Connected");
  expect(html).toContain("2h 5m");
  expect(html).toContain("0.14.2");

  expect(proxySection).toContain("Active");
  expect(proxySection).toContain("127.0.0.1:23880");
  expect(proxySection).toContain("Enabled");
  expect(proxySection).toContain("Trusted");

  expect(gatewaySection).toContain("Active");
  expect(gatewaySection).toContain("127.0.0.1:23881");

  expect(html).toContain("~/.crabbro/proxy.sock");
  expect(html).toContain("4218");
  expect(html).toContain("/usr/local/bin/crabbrod");
  expect(html).toContain("184");
  expect(html).toContain("6");
});

test("copy address uses clipboard when available and shows honest feedback on fallback", async () => {
  snapshot.value = live;

  const copiedTexts: string[] = [];
  Object.defineProperty(globalThis, "navigator", {
    value: {
      clipboard: {
        writeText: async (text: string) => {
          copiedTexts.push(text);
        },
      },
    },
    configurable: true,
  });

  const tree = DaemonView();
  await findButtonByAriaLabel(tree, "Copy proxy listen address")!.props.onClick();
  expect(copiedTexts).toEqual(["127.0.0.1:23880"]);
  let html = render();
  expect(html).toContain('data-copied="true"');
  expect(html).toContain("Copied 127.0.0.1:23880 to clipboard.");

  await findButtonByAriaLabel(DaemonView(), "Copy gateway listen address")!.props.onClick();
  expect(copiedTexts).toEqual(["127.0.0.1:23880", "127.0.0.1:23881"]);
  html = render();
  expect(html).toContain("Copied 127.0.0.1:23881 to clipboard.");

  // Now simulate unavailable clipboard & execCommand failure -> honest fallback without claiming Copied
  Object.defineProperty(globalThis, "navigator", {
    value: {
      clipboard: {
        writeText: async () => {
          throw new Error("Permission denied");
        },
      },
    },
    configurable: true,
  });
  Reflect.deleteProperty(globalThis, "document");

  await findButtonByAriaLabel(DaemonView(), "Copy control socket path")!.props.onClick();
  html = render();
  expect(html).not.toContain('data-copied="true"');
  expect(html).toContain("Clipboard unavailable — select and copy manually.");
});

test("refresh guards against concurrent in-flight calls and transitions cleanly between states", async () => {
  snapshot.value = { ...emptySnapshot, connected: false, error: "Control connection unavailable" };

  let resolveSnapshot!: (value: Snapshot) => void;
  const calls: string[] = [];
  mockBridge(method => {
    calls.push(method);
    return new Promise<Snapshot>(resolve => {
      resolveSnapshot = resolve;
    });
  });

  const refreshBtn = findButtonByText(DaemonView(), "Refresh")!;
  const click = refreshBtn.props.onClick as () => Promise<void>;
  const pending = click();

  // Disabled while in-flight, duplicate click ignored
  expect(findButtonByText(DaemonView(), "Refresh")!.props.disabled).toBe(true);
  await click();
  expect(calls).toEqual(["Bridge.Snapshot"]);

  resolveSnapshot(live);
  await pending;

  expect(findButtonByText(DaemonView(), "Refresh")!.props.disabled).toBe(false);
  const refreshedHtml = render();
  expect(refreshedHtml).toContain("Connected");
  expect(refreshedHtml).toContain("127.0.0.1:23880");
  expect(refreshedHtml).not.toContain("Control connection unavailable");
});

test("partial status errors and legacy execCommand clipboard fallback are handled honestly", async () => {
  snapshot.value = { ...live, error: "rules: timed out" };
  expect(render()).toContain("Partial status · rules: timed out");

  Reflect.deleteProperty(globalThis, "navigator");
  let execCommandCalled = false;
  let removed = false;
  const fakeArea = {
    value: "",
    style: {} as Record<string, string>,
    setAttribute() {},
    focus() {},
    select() {},
    setSelectionRange() {},
    remove() { removed = true; },
  };
  Object.defineProperty(globalThis, "document", {
    value: {
      createElement: () => fakeArea,
      body: { appendChild() {} },
      execCommand: (cmd: string) => {
        execCommandCalled = cmd === "copy";
        return execCommandCalled;
      },
    },
    configurable: true,
  });

  await findButtonByAriaLabel(DaemonView(), "Copy proxy listen address")!.props.onClick();
  expect(execCommandCalled).toBe(true);
  expect(removed).toBe(true);
  expect(fakeArea.value).toBe("127.0.0.1:23880");
  expect(render()).toContain("Copied 127.0.0.1:23880 to clipboard.");
});

test("operations.css preserves Offload/Rules styles, scopes all selectors under #cb-pearl, and uses only allowed tokens", () => {
  const css = readFileSync(new URL("../src/blocks/operations.css", import.meta.url), "utf8");
  expect(css).toContain("#cb-pearl .ops-policy");
  expect(css).toContain('#cb-pearl .ops-rules-table[data-narrow="true"] td[data-label]');
  expect(css).toContain("#cb-pearl .ops-daemon-grid");

  const stripped = css.replace(/\/\*[\s\S]*?\*\//g, "");
  const headers = [...stripped.matchAll(/([^{}]+)\{/g)]
    .map(m => m[1].trim())
    .filter(h => !h.startsWith("@media"));

  expect(headers.length).toBeGreaterThan(30);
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
