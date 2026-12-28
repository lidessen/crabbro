import { afterEach, expect, test } from "bun:test";
import { createRuntime, type VNode } from "meowjsx";
import { createWebRenderer } from "meowjsx/web";
import type { NativePlugin, OpenCodeAccountStatus, OpenCodeProvider, PluginsSnapshot } from "../src/bridge";
import { activeView, parseView, settingsSection, syncView } from "../src/navigation";
import {
  buildUnifiedPlugins,
  classifyPluginSource,
  filterUnifiedPlugins,
  PluginsView,
  refreshPlugins,
  resetPluginsViewState,
  safeExternalAuthURL,
  setPluginsFilter,
  setPluginsSearch,
} from "../src/blocks/plugins-view";
import { SettingsView } from "../src/blocks/settings-view";
import { componentContent } from "./component-content";

const renderer = createWebRenderer(createRuntime());
const render = () => renderer.renderToHtml(PluginsView());

const nativeSample: NativePlugin = {
  id: "header-guard",
  name: "Header Guard",
  version: "1.2.0",
  path: "builtin://header-guard",
  entry: "index.js",
  api: "crabbro/plugin-v1",
  enabled: true,
  priority: 10,
  failureMode: "fail-closed",
  isolation: "worker-sandbox",
  permissions: ["request.headers.read", "request.headers.write"],
  activation: ["proxy.request"],
  digest: "sha256:abcdef0123456789",
  match: { hosts: ["api.anthropic.com"], methods: ["POST"], pathPrefix: "/v1/" },
};

const openCodeSample: OpenCodeProvider = {
  id: "oc-acme",
  packageName: "@acme/opencode-provider",
  version: "0.4.2",
  source: "@acme/opencode-provider@0.4.2",
  trusted: true,
  enabled: true,
  providerId: "acme",
  displayName: "Acme Cloud",
  baseUrl: "https://api.acme.test",
  models: [
    {
      id: "acme-pro",
      name: "Acme Pro",
      contextWindow: 128000,
      maxOutputTokens: 8192,
      reasoning: true,
      toolCall: true,
    },
  ],
  authMethods: [
    { index: 0, type: "oauth", label: "Browser OAuth" },
    { index: 1, type: "oauth", label: "Paste code" },
  ],
  hasUsage: true,
  hasModelFilter: false,
  installedAt: "2026-12-10T10:00:00Z",
  trustedAt: "2026-12-10T10:00:00Z",
};

const accountSample: OpenCodeAccountStatus = {
  planId: "acme-work",
  providerId: "acme",
  credentialRef: "opencode-acme-work",
  signedIn: true,
  accountId: "acct_work_1",
  expiresAt: "2027-02-01T00:00:00Z",
  expired: false,
  eligibleModels: ["acme-pro"],
};

const originals = { window: globalThis.window };

afterEach(() => {
  resetPluginsViewState();
  activeView.value = "requests";
  settingsSection.value = "credentials";
  if (originals.window === undefined) Reflect.deleteProperty(globalThis, "window");
  else Object.assign(globalThis, { window: originals.window });
});

function mockBridge(handler: (method: string, ...args: unknown[]) => Promise<unknown>) {
  Object.assign(globalThis, { window: { mygo: { call: handler } } });
}

function findNode(predicate: (vnode: VNode) => boolean): VNode {
  function visit(node: unknown): VNode | undefined {
    if (!node || typeof node !== "object") return;
    if (Array.isArray(node)) {
      for (const child of node) {
        const match = visit(child);
        if (match) return match;
      }
      return;
    }
    if ("value" in node) return visit((node as { value: unknown }).value);
    const vnode = node as VNode;
    if (predicate(vnode)) return vnode;
    const children = typeof vnode.type === "function" ? componentContent(vnode) : vnode.props?.children;
    return visit(children);
  }
  const result = visit(PluginsView());
  if (!result) throw new Error("Missing matching VNode");
  return result;
}

function textOf(node: unknown): string {
  if (node == null || typeof node === "boolean") return "";
  if (typeof node === "string" || typeof node === "number") return String(node);
  if (Array.isArray(node)) return node.map(textOf).join("");
  if (typeof node === "object" && "value" in node) return textOf((node as { value: unknown }).value);
  if (typeof node === "object" && "props" in node) return textOf((node as VNode).props?.children);
  return "";
}

function findButton(label: string) {
  return findNode(vnode => vnode.type === "button" && textOf(vnode.props?.children).includes(label));
}

function findInput(name: string) {
  return findNode(vnode => vnode.type === "input" && vnode.props?.name === name);
}

function click(label: string) {
  return findButton(label).props?.onClick?.({ preventDefault() {} });
}

function isDisabled(vnode: VNode): boolean {
  const value = vnode.props?.disabled;
  return Boolean(value && typeof value === "object" && "value" in value ? (value as { value: unknown }).value : value);
}

test("classifies plugin sources orthogonally from interface and validates auth URLs", () => {
  expect(classifyPluginSource("builtin://header-guard").label).toBe("Built-in");
  expect(classifyPluginSource("./plugins/local").label).toBe("Local path");
  expect(classifyPluginSource("/opt/plugins/demo").label).toBe("Local path");
  expect(classifyPluginSource("@scope/provider@1.0.0").label).toBe("npm package");
  expect(classifyPluginSource("github:org/repo").label).toBe("GitHub");
  expect(classifyPluginSource("https://example.com/plugin.tgz").label).toBe("URL");
  expect(classifyPluginSource("").label).toBe("Unspecified");

  expect(safeExternalAuthURL("https://auth.acme.test/login")).toBe("https://auth.acme.test/login");
  expect(safeExternalAuthURL("http://127.0.0.1:4321/cb")).toBe("http://127.0.0.1:4321/cb");
  expect(safeExternalAuthURL("javascript:alert(1)")).toBeNull();
  expect(safeExternalAuthURL("not-a-url")).toBeNull();
});

test("navigation routes #settings/plugins without breaking #gateway/credentials", () => {
  expect(parseView("#settings/plugins")).toEqual({ view: "settings", settingsSection: "plugins" });
  expect(parseView("#gateway/credentials")).toEqual({ view: "settings" });

  syncView("#settings/plugins");
  expect(activeView.value).toBe("settings");
  expect(settingsSection.value).toBe("plugins");

  const html = renderer.renderToHtml(SettingsView());
  expect(html).toContain('aria-label="Settings sections"');
  expect(html).toContain('href="#settings/plugins"');
  expect(html).toContain("Plugins");

  syncView("#settings");
  expect(settingsSection.value).toBe("credentials");
});

test("shows native and OpenCode-compatible plugins as peers with filtering and separate dimensions", async () => {
  const unified = buildUnifiedPlugins([nativeSample], [openCodeSample]);
  expect(unified).toHaveLength(2);
  expect(filterUnifiedPlugins(unified, "all", "")).toHaveLength(2);
  expect(filterUnifiedPlugins(unified, "native", "").map(i => i.key)).toEqual(["native:header-guard"]);
  expect(filterUnifiedPlugins(unified, "opencode", "").map(i => i.key)).toEqual(["opencode:oc-acme"]);
  expect(filterUnifiedPlugins(unified, "all", "npm package").map(i => i.key)).toEqual(["opencode:oc-acme"]);

  const snap: PluginsSnapshot = {
    nativeAvailable: true,
    nativePlugins: [nativeSample],
    openCodeAvailable: true,
    openCodeStatus: "available",
    openCodeProviders: [openCodeSample],
    accountsAvailable: true,
    openCodeAccounts: [accountSample],
  };
  mockBridge(async () => snap);
  await refreshPlugins();

  const html = render();
  expect(html).toContain("Header Guard");
  expect(html).toContain("Acme Cloud");
  expect(html).toContain("Crabbro Native");
  expect(html).toContain("OpenCode-compatible");
  expect(html).toContain("Built-in");
  expect(html).toContain("npm package");
  expect(html).toContain("opencode-acme-work");
  expect(html).toContain("Usage reporting: Yes");
  expect(html).toContain("Model filter: No");

  setPluginsFilter("native");
  expect(render()).toContain("1 of 2");
  expect(render()).not.toContain('data-plugin-key="opencode:oc-acme"');

  setPluginsFilter("all");
  setPluginsSearch("acme");
  expect(render()).toContain("1 of 2");
  expect(render()).not.toContain('data-plugin-key="native:header-guard"');
});

test("degrades gracefully when OpenCode endpoints are unavailable on the daemon", async () => {
  const snap: PluginsSnapshot = {
    nativeAvailable: true,
    nativePlugins: [nativeSample],
    openCodeAvailable: false,
    openCodeStatus: "unavailable",
    openCodeError: "OpenCode compatibility is not supported by this daemon.",
    openCodeProviders: [],
    accountsAvailable: false,
    openCodeAccounts: [],
  };
  mockBridge(async () => snap);
  await refreshPlugins();

  const html = render();
  expect(html).toContain("OpenCode compatibility unavailable");
  expect(html).toContain("OpenCode compatibility is not supported by this daemon.");
  expect(html).toContain("Header Guard");
  expect(html).toContain("request.headers.read");
  expect(isDisabled(findButton("Install"))).toBe(true);
});

test("enforces risk disclosure and trust checkbox before installing an OpenCode plugin", async () => {
  const calls: Array<{ method: string; args: unknown[] }> = [];
  const snap: PluginsSnapshot = {
    nativeAvailable: true,
    nativePlugins: [nativeSample],
    openCodeAvailable: true,
    openCodeStatus: "available",
    openCodeProviders: [openCodeSample],
    accountsAvailable: true,
    openCodeAccounts: [],
  };
  mockBridge(async (method, ...args) => {
    calls.push({ method, args });
    if (method === "Bridge.ListPluginsSnapshot") return snap;
    if (method === "Bridge.InstallOpenCodeProvider") return openCodeSample;
    throw new Error(`unexpected ${method}`);
  });
  await refreshPlugins();

  click("Install");
  const installHtml = render();
  expect(installHtml).toContain('data-risk-disclosure="install"');
  expect(installHtml).toContain("Account credentials:");
  expect(installHtml).toContain("Requests:");
  expect(installHtml).toContain("Outbound network:");
  expect(isDisabled(findButton("Install & trust"))).toBe(true);

  findInput("source").props?.onInput?.({ target: { value: "@acme/opencode-provider@0.4.2" } });
  // Still disabled until explicit trust confirmation checkbox is checked.
  expect(isDisabled(findButton("Install & trust"))).toBe(true);

  findInput("trustConfirm").props?.onChange?.({ target: { checked: true } });
  expect(isDisabled(findButton("Install & trust"))).toBe(false);

  const form = findNode(vnode => vnode.type === "form" && vnode.props?.["aria-label"] === "Install OpenCode-compatible plugin");
  await form.props?.onSubmit?.({ preventDefault() {} });

  const installCall = calls.find(c => c.method === "Bridge.InstallOpenCodeProvider");
  expect(installCall).toBeDefined();
  expect(installCall?.args[0]).toEqual({
    source: "@acme/opencode-provider@0.4.2",
    trust: true,
    enable: true,
  });
});

test("requires pre-authorization risk disclosure before starting OAuth code flow and handles logout", async () => {
  const calls: Array<{ method: string; args: unknown[] }> = [];
  const snap: PluginsSnapshot = {
    nativeAvailable: true,
    nativePlugins: [],
    openCodeAvailable: true,
    openCodeStatus: "available",
    openCodeProviders: [openCodeSample],
    accountsAvailable: true,
    openCodeAccounts: [accountSample],
  };
  mockBridge(async (method, ...args) => {
    calls.push({ method, args });
    if (method === "Bridge.ListPluginsSnapshot") return snap;
    if (method === "Bridge.StartOpenCodeAuth") {
      return {
        sessionId: "sess-code-1",
        providerId: "acme",
        planId: "acme-work",
        url: "https://auth.acme.test/code",
        instructions: "Paste your redirect URL.",
        method: "code",
      };
    }
    if (method === "Bridge.CompleteOpenCodeAuth") {
      return {
        providerId: "acme",
        planId: "acme-work",
        credentialRef: "opencode-acme-work",
        accountId: "acct_work_1",
        eligibleModels: ["acme-pro"],
        planProvisioned: true,
      };
    }
    if (method === "Bridge.LogoutOpenCodeAuth") return undefined;
    throw new Error(`unexpected ${method}`);
  });
  await refreshPlugins();

  // Start authorization disclosure for "Paste code" method
  click("Paste code");
  expect(calls.some(c => c.method === "Bridge.StartOpenCodeAuth")).toBe(false);
  const disclosureHtml = render();
  expect(disclosureHtml).toContain('data-risk-disclosure="auth"');
  expect(disclosureHtml).toContain("Account credentials:");
  expect(disclosureHtml).toContain("Outbound network:");
  expect(isDisabled(findButton("Start authorization"))).toBe(true);

  findInput("authRiskConfirm").props?.onChange?.({ target: { checked: true } });
  expect(isDisabled(findButton("Start authorization"))).toBe(false);

  await click("Start authorization");
  expect(calls.some(c => c.method === "Bridge.StartOpenCodeAuth")).toBe(true);
  expect(render()).toContain("https://auth.acme.test/code");

  findInput("authCode").props?.onInput?.({ target: { value: "code-xyz-123" } });
  const completeForm = findNode(vnode => vnode.type === "form" && vnode.props?.["aria-label"] === "Complete authorization code");
  await completeForm.props?.onSubmit?.({ preventDefault() {} });

  expect(render()).toContain("Raw OAuth tokens remain inside crabbrod.");
  expect(calls.find(c => c.method === "Bridge.CompleteOpenCodeAuth")?.args[1]).toEqual({
    sessionId: "sess-code-1",
    planId: "acme-work",
    input: "code-xyz-123",
  });

  // Sign out linked account with inline confirm
  click("Sign out");
  await click("Confirm sign out");
  expect(calls.find(c => c.method === "Bridge.LogoutOpenCodeAuth")?.args).toEqual(["oc-acme", "acme-work"]);
});

test("supports auto browser callback flow and cancels active authorization session", async () => {
  const calls: Array<{ method: string; args: unknown[] }> = [];
  let resolveComplete!: (value: unknown) => void;
  const completePromise = new Promise(resolve => { resolveComplete = resolve; });

  const snap: PluginsSnapshot = {
    nativeAvailable: true,
    nativePlugins: [],
    openCodeAvailable: true,
    openCodeStatus: "available",
    openCodeProviders: [openCodeSample],
    accountsAvailable: true,
    openCodeAccounts: [],
  };
  mockBridge(async (method, ...args) => {
    calls.push({ method, args });
    if (method === "Bridge.ListPluginsSnapshot") return snap;
    if (method === "Bridge.StartOpenCodeAuth") {
      return {
        sessionId: "sess-auto-1",
        providerId: "acme",
        planId: "acme-default",
        url: "https://auth.acme.test/auto",
        method: "auto",
      };
    }
    if (method === "Bridge.CompleteOpenCodeAuth") return completePromise;
    if (method === "Bridge.CancelOpenCodeAuth") return undefined;
    throw new Error(`unexpected ${method}`);
  });
  await refreshPlugins();

  click("Browser OAuth");
  findInput("authRiskConfirm").props?.onChange?.({ target: { checked: true } });
  await click("Start authorization");

  const pendingHtml = render();
  expect(pendingHtml).toContain("Waiting for browser callback…");
  expect(pendingHtml).toContain("https://auth.acme.test/auto");
  expect(calls.some(c => c.method === "Bridge.CompleteOpenCodeAuth")).toBe(true);

  await click("Cancel authorization");
  expect(calls.find(c => c.method === "Bridge.CancelOpenCodeAuth")?.args).toEqual(["oc-acme", "sess-auto-1"]);
  expect(render()).toContain("Authorization cancelled.");

  // Resolving stale completion after cancellation must not overwrite cancelled state.
  resolveComplete({
    providerId: "acme",
    credentialRef: "stale-ref",
    eligibleModels: [],
    planProvisioned: false,
  });
  await Promise.resolve();
  expect(render()).not.toContain("stale-ref");
});
