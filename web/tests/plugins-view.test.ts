import { afterEach, expect, test } from "bun:test";
import { createRuntime, type VNode } from "meowjsx";
import { createWebRenderer } from "meowjsx/web";
import type {
  NativePlugin,
  OpenCodeAccountStatus,
  OpenCodeProvider,
  PluginsSnapshot,
  UnifiedPluginRecord,
} from "../src/bridge";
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

test("shows native and OpenCode compatible plugins as peers with filtering and separate dimensions", async () => {
  const unified = buildUnifiedPlugins([nativeSample], [openCodeSample]);
  expect(unified).toHaveLength(2);
  expect(unified.find(i => i.key === "native:header-guard")?.interfaceLabel).toBe("Crabbro native");
  expect(unified.find(i => i.key === "opencode:oc-acme")?.interfaceLabel).toBe("OpenCode compatible");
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
  expect(html).toContain("Crabbro native");
  expect(html).toContain("OpenCode compatible");
  expect(html).not.toContain("Crabbro Native");
  expect(html).not.toContain("OpenCode-compatible");
  expect(html).toContain("Source: Built-in");
  expect(html).toContain("Source: npm package");
  expect(html).toContain("Trust: Trusted");
  expect(html).toContain("Access: Bound plan OAuth credentials (runs as Crabbro&#39;s OS user), routed request content, and direct outbound network access");
  expect(html).toContain('aria-label="Interface"');
  expect(html).toContain('aria-label="Source"');
  expect(html).toContain('aria-label="Trust"');
  expect(html).toContain('aria-label="Permissions and access"');
  expect(html).toContain("Account access");
  expect(html).toContain("Request content access");
  expect(html).toContain("Outbound network");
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

test("prefers backend unifiedItems source, trust, and access fields over local fallback inference", async () => {
  const backendItems: UnifiedPluginRecord[] = [
    {
      key: "opencode:oc-acme",
      id: "oc-acme",
      name: "Acme Cloud",
      subtitle: "acme",
      version: "0.4.2",
      enabled: true,
      interface: "opencode",
      interfaceLabel: "OpenCode compatible",
      source: { kind: "github", label: "GitHub release", raw: "github:acme/opencode-provider" },
      trust: {
        status: "review-required",
        label: "Pending review",
        detail: "Pinned digest does not match prior approval.",
        explicitTrustRequired: true,
        trusted: false,
      },
      access: {
        summary: "Scoped credential & egress",
        permissions: ["plan:creds", "egress:https"],
        accountAccess: "Read-only token scoped to acme-work plan.",
        requestContentAccess: "Only model payloads routed to acme-work.",
        networkAccess: "Restricted to api.acme.test via Bun host.",
      },
      openCode: { ...openCodeSample, trusted: true },
    },
    {
      key: "native:unisolated",
      id: "unisolated",
      name: "Unisolated Helper",
      subtitle: "API 1.0",
      version: "0.1.0",
      enabled: true,
      interface: "native",
      interfaceLabel: "Crabbro native",
      source: { kind: "local", label: "Local path", raw: "/tmp/helper" },
      trust: {
        status: "untrusted",
        label: "Unverified local",
        detail: "No isolation policy declared in manifest.",
        explicitTrustRequired: true,
        trusted: false,
      },
      access: {
        summary: "Secrets & private network",
        permissions: ["secrets:read", "net:private"],
        accountAccess: "Can read configured secrets via secrets:read.",
        requestContentAccess: "No request body permission declared.",
        networkAccess: "Public and private outbound network via net:private.",
      },
    },
  ];

  const snap: PluginsSnapshot = {
    nativeAvailable: true,
    nativePlugins: [],
    unifiedItems: backendItems,
    openCodeAvailable: true,
    openCodeStatus: "available",
    openCodeProviders: [openCodeSample],
    accountsAvailable: true,
    openCodeAccounts: [],
  };
  mockBridge(async () => snap);
  await refreshPlugins("opencode:oc-acme");

  const ocHtml = render();
  expect(ocHtml).toContain("OpenCode compatible");
  expect(ocHtml).toContain("GitHub release");
  expect(ocHtml).toContain("Pending review");
  expect(ocHtml).toContain("Pinned digest does not match prior approval.");
  expect(ocHtml).toContain("Read-only token scoped to acme-work plan.");
  expect(ocHtml).toContain("Only model payloads routed to acme-work.");
  expect(ocHtml).toContain("Restricted to api.acme.test via Bun host.");
  expect(ocHtml).toContain("plan:creds");
  expect(ocHtml).toContain("egress:https");

  // Switch to the native plugin and confirm trust is NOT inferred as trusted from "Crabbro native".
  await findNode(vnode => vnode.type === "button" && vnode.props?.["data-plugin-key"] === "native:unisolated")
    .props?.onClick?.({ preventDefault() {} });
  const nativeHtml = render();
  expect(nativeHtml).toContain("Crabbro native");
  expect(nativeHtml).toContain("Unverified local");
  expect(nativeHtml).toContain("Can read configured secrets via secrets:read.");
  expect(nativeHtml).toContain("Public and private outbound network via net:private.");
});

test("legacy fallback builds structured native access from manifest permissions without trusting from interface", () => {
  const bareNative: NativePlugin = {
    ...nativeSample,
    id: "bare-net",
    name: "Bare Net",
    isolation: "",
    failureMode: "",
    permissions: ["net", "secrets:read", "history:read"],
  };
  const items = buildUnifiedPlugins([bareNative], []);
  expect(items).toHaveLength(1);
  expect(items[0].interfaceLabel).toBe("Crabbro native");
  expect(items[0].trustInfo.trusted).toBe(false);
  expect(items[0].trustInfo.label).toBe("Not declared");
  expect(items[0].accessInfo.accountAccess).toContain("secrets:read");
  expect(items[0].accessInfo.requestContentAccess).toContain("history:read");
  expect(items[0].accessInfo.networkAccess).toContain("manifest declaration only (net); broker denies net.fetch");

  const quotaAndAddon = buildUnifiedPlugins([
    {
      ...nativeSample,
      id: "quota-addon",
      name: "Quota Addon",
      isolation: "worker",
      permissions: ["quota:fetch", "native"],
    },
  ], []);
  expect(quotaAndAddon[0].trustInfo.status).toBe("native-addon");
  expect(quotaAndAddon[0].trustInfo.label).toContain("outside JS worker sandbox");
  expect(quotaAndAddon[0].accessInfo.networkAccess).toContain("SSRF-validated Go-brokered quota HTTP fetches (quota:fetch)");
  expect(quotaAndAddon[0].accessInfo.networkAccess).toContain("outside the JS worker sandbox (process isolation)");
  expect(quotaAndAddon[0].accessInfo.requestContentAccess).toContain("outside the JS worker sandbox (process isolation)");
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
  expect(installHtml).toContain("Account &amp; credentials:");
  expect(installHtml).toContain("bound plan&#39;s OAuth credentials");
  expect(installHtml).toContain("OS user");
  expect(installHtml).toContain("Request &amp; response content:");
  expect(installHtml).toContain("full prompts, tool calls, and model responses for requests routed to plans using this provider");
  expect(installHtml).toContain("Outbound network:");
  expect(installHtml).toContain("arbitrary direct outbound network connections");
  expect(isDisabled(findButton("Install & trust"))).toBe(true);

  findInput("source").props?.onInput?.({ target: { value: "@acme/opencode-provider@0.4.2" } });
  // Still disabled until explicit trust confirmation checkbox is checked.
  expect(isDisabled(findButton("Install & trust"))).toBe(true);

  findInput("trustConfirm").props?.onChange?.({ target: { checked: true } });
  expect(isDisabled(findButton("Install & trust"))).toBe(false);

  const form = findNode(vnode => vnode.type === "form" && vnode.props?.["aria-label"] === "Install OpenCode compatible plugin");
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

  // Start authorization disclosure for "Paste code" method (existing acme-work account -> re-authorization)
  click("Paste code");
  expect(calls.some(c => c.method === "Bridge.StartOpenCodeAuth")).toBe(false);
  const disclosureHtml = render();
  expect(disclosureHtml).toContain('data-risk-disclosure="auth"');
  expect(disclosureHtml).toContain('data-auth-kind="reauth"');
  expect(disclosureHtml).toContain("before re-authorizing");
  expect(disclosureHtml).toContain("Account &amp; credentials:");
  expect(disclosureHtml).toContain("OS user");
  expect(disclosureHtml).toContain("Request &amp; response content:");
  expect(disclosureHtml).toContain("Outbound network:");
  expect(disclosureHtml).toContain("arbitrary direct outbound network connections");
  expect(isDisabled(findButton("Start authorization"))).toBe(true);

  // Entering a new plan ID switches copy to first-time authorization disclosure.
  findInput("authPlanId").props?.onInput?.({ target: { value: "acme-personal" } });
  const firstPlanHtml = render();
  expect(firstPlanHtml).toContain('data-auth-kind="first"');
  expect(firstPlanHtml).toContain("before first authorization");
  findInput("authPlanId").props?.onInput?.({ target: { value: "acme-work" } });
  expect(render()).toContain('data-auth-kind="reauth"');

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
  expect(render()).toContain('data-auth-kind="first"');
  expect(render()).toContain("before first authorization");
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

test("updates selected plugin inspector immediately on refresh without switching selection", async () => {
  let currentProvider: OpenCodeProvider = { ...openCodeSample, enabled: true };
  let currentAccounts: OpenCodeAccountStatus[] = [];

  mockBridge(async method => {
    if (method === "Bridge.ListPluginsSnapshot") {
      return {
        nativeAvailable: true,
        nativePlugins: [nativeSample],
        openCodeAvailable: true,
        openCodeStatus: "available",
        openCodeProviders: [currentProvider],
        accountsAvailable: true,
        openCodeAccounts: currentAccounts,
      } satisfies PluginsSnapshot;
    }
    throw new Error(`unexpected ${method}`);
  });

  await refreshPlugins("opencode:oc-acme");
  const before = render();
  expect(before).toContain("Acme Cloud");
  expect(before).toContain("Active and available for gateway routing and authorization.");
  expect(before).toContain("No linked OpenCode accounts for this provider.");

  // Mutate daemon state and refresh while keeping the same selected plugin key.
  currentProvider = { ...openCodeSample, enabled: false };
  currentAccounts = [accountSample];
  await refreshPlugins();

  const after = render();
  expect(after).toContain("Disabled. Enable to authorize accounts or route requests.");
  expect(after).toContain("opencode-acme-work");
  expect(after).toContain("acct_work_1");
  expect(after).not.toContain("No linked OpenCode accounts for this provider.");
});

test("cancels orphaned session and skips complete when leaving Plugins during /auth/start", async () => {
  const calls: Array<{ method: string; args: unknown[] }> = [];
  let resolveStart!: (value: unknown) => void;
  const startPromise = new Promise(resolve => { resolveStart = resolve; });

  mockBridge(async (method, ...args) => {
    calls.push({ method, args });
    if (method === "Bridge.ListPluginsSnapshot") {
      return {
        nativeAvailable: true,
        nativePlugins: [],
        openCodeAvailable: true,
        openCodeStatus: "available",
        openCodeProviders: [openCodeSample],
        accountsAvailable: true,
        openCodeAccounts: [],
      } satisfies PluginsSnapshot;
    }
    if (method === "Bridge.StartOpenCodeAuth") return startPromise;
    if (method === "Bridge.CancelOpenCodeAuth") return undefined;
    if (method === "Bridge.CompleteOpenCodeAuth") {
      throw new Error("CompleteOpenCodeAuth must not be called after leaving Plugins");
    }
    throw new Error(`unexpected ${method}`);
  });

  activeView.value = "settings";
  settingsSection.value = "plugins";
  await refreshPlugins("opencode:oc-acme");

  click("Browser OAuth");
  expect(render()).toContain('data-auth-kind="first"');
  expect(render()).toContain("before first authorization");
  findInput("authRiskConfirm").props?.onChange?.({ target: { checked: true } });
  const startTask = click("Start authorization");

  // User leaves Plugins while /auth/start is still in flight.
  settingsSection.value = "credentials";
  await Promise.resolve();

  resolveStart({
    sessionId: "sess-orphan-1",
    providerId: "acme",
    planId: "acme-default",
    url: "https://auth.acme.test/orphan",
    method: "auto",
  });
  await startTask;
  await Promise.resolve();

  expect(calls.some(c => c.method === "Bridge.CompleteOpenCodeAuth")).toBe(false);
  expect(calls.find(c => c.method === "Bridge.CancelOpenCodeAuth")?.args).toEqual(["oc-acme", "sess-orphan-1"]);
});

test("cancels active OAuth session when leaving Plugins or switching plugins", async () => {
  const calls: Array<{ method: string; args: unknown[] }> = [];
  let failCancel = true;

  mockBridge(async (method, ...args) => {
    calls.push({ method, args });
    if (method === "Bridge.ListPluginsSnapshot") {
      return {
        nativeAvailable: true,
        nativePlugins: [nativeSample],
        openCodeAvailable: true,
        openCodeStatus: "available",
        openCodeProviders: [openCodeSample],
        accountsAvailable: true,
        openCodeAccounts: [],
      } satisfies PluginsSnapshot;
    }
    if (method === "Bridge.StartOpenCodeAuth") {
      return {
        sessionId: "sess-switch-1",
        providerId: "acme",
        planId: "acme-default",
        url: "https://auth.acme.test/switch",
        method: "code",
      };
    }
    if (method === "Bridge.CancelOpenCodeAuth") {
      if (failCancel) throw new Error("cancel failed temporarily");
      return undefined;
    }
    throw new Error(`unexpected ${method}`);
  });

  activeView.value = "settings";
  settingsSection.value = "plugins";
  await refreshPlugins("opencode:oc-acme");

  click("Paste code");
  findInput("authRiskConfirm").props?.onChange?.({ target: { checked: true } });
  await click("Start authorization");
  expect(render()).toContain("https://auth.acme.test/switch");

  // Switching plugin when cancel fails must keep the active session and surface the error.
  await findNode(vnode => vnode.type === "button" && vnode.props?.["data-plugin-key"] === "native:header-guard")
    .props?.onClick?.({ preventDefault() {} });
  const failHtml = render();
  expect(failHtml).toContain("cancel failed temporarily");
  expect(failHtml).toContain("https://auth.acme.test/switch");
  expect(failHtml).not.toContain("Authorization cancelled.");

  // Retrying plugin switch after cancel succeeds cancels the session and switches cleanly.
  failCancel = false;
  await findNode(vnode => vnode.type === "button" && vnode.props?.["data-plugin-key"] === "native:header-guard")
    .props?.onClick?.({ preventDefault() {} });
  const switchedHtml = render();
  expect(switchedHtml).toContain("Authorization cancelled.");
  expect(switchedHtml).toContain("request.headers.read");

  // Leaving Plugins during an active pending session also triggers backend cancellation.
  await findNode(vnode => vnode.type === "button" && vnode.props?.["data-plugin-key"] === "opencode:oc-acme")
    .props?.onClick?.({ preventDefault() {} });
  click("Paste code");
  findInput("authRiskConfirm").props?.onChange?.({ target: { checked: true } });
  await click("Start authorization");
  settingsSection.value = "credentials";
  await new Promise(resolve => setTimeout(resolve, 0));

  expect(calls.filter(c => c.method === "Bridge.CancelOpenCodeAuth").length).toBeGreaterThanOrEqual(3);
});

test("explicit Cancel surfaces daemon errors, allows retry, and only confirms on success", async () => {
  const calls: Array<{ method: string; args: unknown[] }> = [];
  let shouldFailCancel = true;

  mockBridge(async (method, ...args) => {
    calls.push({ method, args });
    if (method === "Bridge.ListPluginsSnapshot") {
      return {
        nativeAvailable: true,
        nativePlugins: [],
        openCodeAvailable: true,
        openCodeStatus: "available",
        openCodeProviders: [openCodeSample],
        accountsAvailable: true,
        openCodeAccounts: [],
      } satisfies PluginsSnapshot;
    }
    if (method === "Bridge.StartOpenCodeAuth") {
      return {
        sessionId: "sess-cancel-retry",
        providerId: "acme",
        planId: "acme-default",
        url: "https://auth.acme.test/retry",
        method: "code",
      };
    }
    if (method === "Bridge.CancelOpenCodeAuth") {
      if (shouldFailCancel) throw new Error("daemon unreachable");
      return undefined;
    }
    throw new Error(`unexpected ${method}`);
  });

  await refreshPlugins("opencode:oc-acme");
  click("Paste code");
  findInput("authRiskConfirm").props?.onChange?.({ target: { checked: true } });
  await click("Start authorization");

  // First Cancel fails: keep pending session visible and show error.
  await click("Cancel authorization");
  const afterFail = render();
  expect(afterFail).toContain("daemon unreachable");
  expect(afterFail).toContain("https://auth.acme.test/retry");
  expect(afterFail).not.toContain("Authorization cancelled.");
  expect(isDisabled(findButton("Cancel authorization"))).toBe(false);

  // Retry succeeds: clear session and confirm cancellation.
  shouldFailCancel = false;
  await click("Cancel authorization");
  const afterSuccess = render();
  expect(afterSuccess).toContain("Authorization cancelled.");
  expect(afterSuccess).not.toContain("https://auth.acme.test/retry");
});

test("editing install source invalidates prior trust confirmation until re-confirmed", async () => {
  const calls: Array<{ method: string; args: unknown[] }> = [];
  mockBridge(async (method, ...args) => {
    calls.push({ method, args });
    if (method === "Bridge.ListPluginsSnapshot") {
      return {
        nativeAvailable: true,
        nativePlugins: [],
        openCodeAvailable: true,
        openCodeStatus: "available",
        openCodeProviders: [],
        accountsAvailable: true,
        openCodeAccounts: [],
      } satisfies PluginsSnapshot;
    }
    if (method === "Bridge.InstallOpenCodeProvider") return openCodeSample;
    throw new Error(`unexpected ${method}`);
  });

  await refreshPlugins();
  click("Install");

  findInput("source").props?.onInput?.({ target: { value: "@acme/pkg-a" } });
  findInput("trustConfirm").props?.onChange?.({ target: { checked: true } });
  expect(isDisabled(findButton("Install & trust"))).toBe(false);

  // Change the source after checking trust: confirmation must reset immediately.
  findInput("source").props?.onInput?.({ target: { value: "@evil/pkg-b" } });
  expect(isDisabled(findButton("Install & trust"))).toBe(true);
  const trustCheckbox = findInput("trustConfirm");
  const checkedVal = trustCheckbox.props?.checked && typeof trustCheckbox.props.checked === "object" && "value" in trustCheckbox.props.checked
    ? (trustCheckbox.props.checked as { value: unknown }).value
    : trustCheckbox.props?.checked;
  expect(checkedVal).toBe(false);

  // Attempting to submit without re-confirming must NOT call Bridge.InstallOpenCodeProvider.
  const form = findNode(vnode => vnode.type === "form" && vnode.props?.["aria-label"] === "Install OpenCode compatible plugin");
  await form.props?.onSubmit?.({ preventDefault() {} });
  expect(calls.some(c => c.method === "Bridge.InstallOpenCodeProvider")).toBe(false);

  // Switching back to the previous string also requires explicit re-confirmation.
  findInput("source").props?.onInput?.({ target: { value: "@acme/pkg-a" } });
  expect(isDisabled(findButton("Install & trust"))).toBe(true);

  // Re-confirming the new source enables Install and submits that exact source.
  findInput("trustConfirm").props?.onChange?.({ target: { checked: true } });
  expect(isDisabled(findButton("Install & trust"))).toBe(false);
  await form.props?.onSubmit?.({ preventDefault() {} });
  expect(calls.find(c => c.method === "Bridge.InstallOpenCodeProvider")?.args[0]).toEqual({
    source: "@acme/pkg-a",
    trust: true,
    enable: true,
  });
});
