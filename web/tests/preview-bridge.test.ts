import { afterEach, describe, expect, test } from "bun:test";
import { createRuntime } from "meowjsx";
import { createWebRenderer } from "meowjsx/web";
import {
  cancelOpenCodeAuth,
  completeOpenCodeAuth,
  deleteSecret,
  gatewayAction,
  getGateway,
  getOpenCodeModels,
  getRequest,
  installOpenCodeProvider,
  listOpenCodeAccounts,
  listPluginsSnapshot,
  listSecrets,
  loadSnapshot,
  logoutOpenCodeAuth,
  recordingState,
  replayRequest,
  resetQuota,
  saveSecret,
  setOpenCodeProviderEnabled,
  setRuleEnabled,
  startOpenCodeAuth,
  startRecording,
  stopRecording,
  uninstallOpenCodeProvider,
} from "../src/bridge";
import { DaemonView } from "../src/blocks/daemon-view";
import { GatewayView } from "../src/blocks/gateway-view";
import { OffloadView } from "../src/blocks/offload-view";
import { RequestsView, resetWorkbenchState, setReferenceMode } from "../src/blocks/requests-view";
import { RulesView } from "../src/blocks/rules-view";
import { SettingsView, refreshSettings } from "../src/blocks/settings-view";
import { emptySnapshot, snapshot } from "../src/data";
import { gatewaySnapshot, refreshGateway, runGatewayAction, runResetQuota } from "../src/gateway-store";
import { gatewaySection, selectGatewaySection } from "../src/navigation";
import { resetPreviewBridgeState } from "../src/preview-bridge";
import referenceData from "../src/reference-data";

const renderer = createWebRenderer(createRuntime());
const originalWindow = (globalThis as { window?: unknown }).window;
const originalLocation = (globalThis as { location?: unknown }).location;
const originalDev = (import.meta.env as Record<string, unknown>).DEV;
const initialGatewaySnapshot = gatewaySnapshot.value;

function installPreviewEnv(search = "?reference", dev: unknown = true) {
  (import.meta.env as Record<string, unknown>).DEV = dev;
  (globalThis as { location?: unknown }).location = { search };
}

function installMyGoSpy(handler?: (method: string, ...args: unknown[]) => Promise<unknown>) {
  const calls: { method: string; args: unknown[] }[] = [];
  (globalThis as { window?: unknown }).window = {
    mygo: {
      call: async <T,>(method: string, ...args: unknown[]): Promise<T> => {
        calls.push({ method, args });
        if (!handler) {
          throw new Error(`Unexpected MyGo RPC call: ${method}`);
        }
        return (await handler(method, ...args)) as T;
      },
    },
  };
  return calls;
}

afterEach(() => {
  resetPreviewBridgeState();
  resetWorkbenchState();
  snapshot.value = emptySnapshot;
  gatewaySnapshot.value = initialGatewaySnapshot;
  gatewaySection.value = "overview";
  (import.meta.env as Record<string, unknown>).DEV = originalDev;
  if (originalWindow === undefined) {
    delete (globalThis as { window?: unknown }).window;
  } else {
    (globalThis as { window?: unknown }).window = originalWindow;
  }
  if (originalLocation === undefined) {
    delete (globalThis as { location?: unknown }).location;
  } else {
    (globalThis as { location?: unknown }).location = originalLocation;
  }
});

describe("DEV ?reference preview bridge completeness across all workspaces", () => {
  test("provides connected snapshot and renders Daemon, Offload, Rules, and Requests cleanly", async () => {
    installPreviewEnv("?reference", true);
    const mygoCalls = installMyGoSpy();

    const data = await loadSnapshot();
    expect(data.connected).toBe(true);
    expect(data.rulesAvailable).toBe(true);
    expect(data.udsPath).toBe("~/.crabbro/proxy.sock");
    expect(data.status.version).toBe("0.14.2-preview");
    expect(data.status.proxyAddr).toBe("127.0.0.1:23880");
    expect(data.status.gatewayAddr).toBe("127.0.0.1:23881");
    expect(data.status.mitmCertInstalled).toBe(true);
    expect(data.offloads.length).toBeGreaterThanOrEqual(3);
    expect(data.rules.length).toBeGreaterThanOrEqual(5);
    expect(data.requests.length).toBeGreaterThanOrEqual(4);

    snapshot.value = data;

    // Daemon workspace
    const daemonHtml = renderer.renderToHtml(DaemonView());
    expect(daemonHtml).toContain("Connected");
    expect(daemonHtml).toContain("0.14.2-preview");
    expect(daemonHtml).toContain("127.0.0.1:23880");
    expect(daemonHtml).toContain("127.0.0.1:23881");
    expect(daemonHtml).toContain("Trusted");
    expect(daemonHtml).toContain("~/.crabbro/proxy.sock");

    // Offload workspace (plan-managed read-only + file-backed toggle + dynamic target + captured hit)
    const offloadHtml = renderer.renderToHtml(OffloadView());
    expect(offloadHtml).toContain("Claude Code gateway offload");
    expect(offloadHtml).toContain("Enabled · Managed by plan");
    expect(offloadHtml).toContain("Cursor chat offload");
    expect(offloadHtml).toContain("Disable rule");
    expect(offloadHtml).toContain("Dynamic target");
    expect(offloadHtml).toContain("Last captured hit");

    // Rules workspace
    const rulesHtml = renderer.renderToHtml(RulesView());
    expect(rulesHtml).toContain("Claude Code gateway offload");
    expect(rulesHtml).toContain("Strip telemetry headers");
    expect(rulesHtml).toContain("Storefront upstream guard");

    // Existing DEV ?reference Requests dataset remains preserved
    setReferenceMode(referenceData);
    const requestsHtml = renderer.renderToHtml(RequestsView({ chrome: { desktop: false, hiddenMacTitlebar: false } }));
    expect(requestsHtml).toContain("req_01J9K4M8X2P7");
    expect(requestsHtml).toContain("Claude Code · offload enabled");

    // Toggling a rule updates both rules and offloads in preview state
    const toggled = await setRuleEnabled("offload-cursor-chat", false);
    expect(toggled).toMatchObject({ id: "offload-cursor-chat", enabled: false });
    const refreshed = await loadSnapshot();
    expect(refreshed.rules.find(r => r.id === "offload-cursor-chat")?.enabled).toBe(false);
    expect(refreshed.offloads.find(o => o.id === "offload-cursor-chat")?.enabled).toBe(false);

    expect(mygoCalls).toEqual([]);
  });

  test("provides realistic Gateway overview, plans, routes, and usage windows with interactive actions", async () => {
    installPreviewEnv("?reference", true);
    const mygoCalls = installMyGoSpy();
    const callbacks = { onSelect: selectGatewaySection, onAction: runGatewayAction, onResetQuota: runResetQuota, onRefresh: refreshGateway };

    await refreshGateway();
    const gw24 = gatewaySnapshot.value;
    expect(gw24.statusFreshness).toBe("fresh");
    expect(gw24.plansFreshness).toBe("fresh");
    expect(gw24.routesFreshness).toBe("fresh");
    expect(gw24.usageFreshness).toBe("fresh");
    expect(gw24.status.enabled).toBe(true);
    expect(gw24.status.planCount).toBe(4);
    expect(gw24.status.healthyPlans).toBe(3);
    expect(gw24.status.routeCount).toBe(4);

    // Overview
    gatewaySection.value = "overview";
    const overviewHtml = renderer.renderToHtml(GatewayView(callbacks));
    expect(overviewHtml).toContain("Enabled");
    expect(overviewHtml).toContain("127.0.0.1:23881");
    expect(overviewHtml).toContain("3 of 4 plans healthy · 4 routes");
    expect(overviewHtml).toContain("1,244");

    // Plans & Quotas
    gatewaySection.value = "plans";
    const plansHtml = renderer.renderToHtml(GatewayView(callbacks));
    expect(plansHtml).toContain("Anthropic Claude");
    expect(plansHtml).toContain("AWS Bedrock");
    expect(plansHtml).toContain("OpenAI Direct");
    expect(plansHtml).toContain("Google Vertex AI");
    expect(plansHtml).toContain("Billing: Unspecified");
    expect(plansHtml).toContain("Cooling");
    expect(plansHtml).toContain("Provider quota is stale");
    expect(plansHtml).toContain("Redeem quota reset · fiveHour");
    expect(plansHtml).not.toContain("5h-burst");
    expect(plansHtml).toContain("Reset coupons remaining: 3 · fiveHour: 2 · weekly: 1");
    expect(plansHtml).toContain("guard/anthropic-pro-stale");
    expect(plansHtml).toContain("fiveHour · redeemed");
    expect(JSON.stringify(gw24)).not.toContain("5h-burst");

    // Routes
    gatewaySection.value = "routes";
    const routesHtml = renderer.renderToHtml(GatewayView(callbacks));
    expect(routesHtml).toContain("coding-main");
    expect(routesHtml).toContain("realtime-eu");
    expect(routesHtml).toContain("summary-fast");
    expect(routesHtml).toContain("Fallback candidates configured");
    expect(gw24.routes?.find(r => r.id === "coding-main")?.targets?.length).toBe(3);

    // Usage windows scale consistently across 1h, 24h, 7d
    const gw1h = await getGateway("1h");
    const gw7d = await getGateway("7d");
    expect(gw1h.usage.window).toBe("1h");
    expect(gw7d.usage.window).toBe("7d");
    expect(gw1h.usage.totals.requests).toBeLessThan(gw24.usage.totals.requests);
    expect(gw24.usage.totals.requests).toBeLessThan(gw7d.usage.totals.requests);
    expect(gw7d.usage.totals.totalTokens).toBe(
      (gw7d.usage.buckets ?? []).reduce(
        (sum, b) =>
          sum +
          b.inputTokens +
          b.outputTokens +
          (b.cacheReadTokens ?? 0) +
          (b.cacheWriteTokens ?? 0) +
          (b.reasoningTokens ?? 0),
        0,
      ),
    );
    expect(gw7d.usage.totals.cacheHitRatio).toBeCloseTo(
      (gw7d.usage.totals.cacheReadTokens ?? 0) /
        (gw7d.usage.totals.inputTokens + (gw7d.usage.totals.cacheReadTokens ?? 0)),
      6,
    );

    // Trend series are deterministic, have exact bucket counts, natural variation, and sum strictly to totals
    const expectedTrendSpecs = [
      ["1h", gw1h, 60, 60_000],
      ["24h", gw24, 48, 30 * 60_000],
      ["7d", gw7d, 56, 3 * 3_600_000],
    ] as const;
    for (const [win, snap, bucketCount, stepMs] of expectedTrendSpecs) {
      const trend = snap.usage.trend!;
      expect(trend).toBeDefined();
      expect(trend.stepMs).toBe(stepMs);
      expect(trend.current).toHaveLength(bucketCount);
      expect(trend.previous).toHaveLength(bucketCount);

      const repeat = await getGateway(win);
      expect(repeat.usage.trend).toEqual(trend);

      const sumField = (points: readonly { requests: number; errors: number; totalTokens: number; retries: number }[], key: "requests" | "errors" | "totalTokens" | "retries") =>
        points.reduce((acc, p) => acc + p[key], 0);

      expect(sumField(trend.current, "requests")).toBe(snap.usage.totals.requests);
      expect(sumField(trend.current, "errors")).toBe(snap.usage.totals.errors);
      expect(sumField(trend.current, "totalTokens")).toBe(snap.usage.totals.totalTokens);
      expect(sumField(trend.current, "retries")).toBe(snap.usage.totals.retries ?? 0);

      const reqValues = trend.current.map(p => p.requests);
      expect(Math.max(...reqValues)).toBeGreaterThan(Math.min(...reqValues));
      expect(Math.min(...reqValues)).toBeGreaterThanOrEqual(0);
      expect(trend.previous!.every(p => p.requests >= 0 && p.errors >= 0 && p.totalTokens >= 0 && p.retries >= 0)).toBe(true);
    }

    gatewaySection.value = "usage";
    const usageHtml = renderer.renderToHtml(GatewayView(callbacks));
    expect(usageHtml).toContain("anthropic-pro");
    expect(usageHtml).toContain("claude-sonnet-4-5");
    expect(usageHtml).toContain("gpt-4.1-mini");

    // Gateway actions mutate only in-memory preview state
    await gatewayAction("resetPlanCooldown", { plan: "openai-direct" });
    await gatewayAction("resetKeyCooldown", { plan: "openai-direct", key: "key_openai_org" });
    await gatewayAction("refreshQuotas", undefined);
    const preview = await resetQuota("anthropic-pro", "fiveHour", true);
    expect(preview.dryRun).toBe(true);
    expect(preview.redeemed).toBe(false);
    expect(preview.couponsAvailable).toBe(2);
    expect(preview.couponExpiresAt).toBeTruthy();
    const redeemed = await resetQuota("anthropic-pro", "fiveHour", false);
    expect(redeemed.redeemed).toBe(true);
    expect(redeemed.couponsAvailable).toBe(1);
    await expect(gatewayAction("clearResetGuard", { id: "guard/openai-direct-live" })).rejects.toThrow("reset in progress");
    await gatewayAction("clearResetGuard", { id: "guard/anthropic-pro-stale" });
    const afterActions = await getGateway("24h");
    expect(afterActions.status.healthyPlans).toBe(4);
    expect(afterActions.plans?.find(p => p.id === "openai-direct")?.keyState?.state).toBe("ready");
    expect(afterActions.plans?.find(p => p.id === "vertex-eu")?.quotaFreshness).toBe("fresh");
    expect(afterActions.plans?.find(p => p.id === "anthropic-pro")?.resetsRemaining).toBe(2);
    expect(afterActions.plans?.find(p => p.id === "anthropic-pro")?.resetScopes).toEqual(["fiveHour", "weekly"]);
    expect(afterActions.resetGuards?.map(g => g.id)).toEqual(["guard/openai-direct-live"]);
    expect(afterActions.resetHistory?.[0]?.outcome).toBe("redeemed");
    expect(afterActions.resetHistory?.[0]?.scope).toBe("fiveHour");

    await gatewayAction("setKeyDisabled", { plan: "openai-direct", key: "key_openai_org", disabled: true });
    expect((await getGateway("24h")).plans?.find(p => p.id === "openai-direct")?.keyState?.state).toBe("disabled");

    await gatewayAction("stop", undefined);
    const stopped = await getGateway("24h");
    expect(stopped.status.enabled).toBe(false);
    expect(stopped.plans).toEqual([]);
    expect(stopped.routes).toEqual([]);

    await gatewayAction("start", undefined);
    expect((await getGateway("24h")).status.enabled).toBe(true);

    expect(mygoCalls).toEqual([]);
  });

  test("Settings renders simulated credential summaries without real access or persisting key inputs", async () => {
    installPreviewEnv("?reference", true);
    const mygoCalls = installMyGoSpy();

    const storageWrites: string[] = [];
    const mockStorage = {
      setItem: (k: string, v: string) => storageWrites.push(`${k}=${v}`),
      getItem: () => null,
      removeItem: () => {},
    };
    const prevLocalStorage = (globalThis as { localStorage?: unknown }).localStorage;
    const prevSessionStorage = (globalThis as { sessionStorage?: unknown }).sessionStorage;
    (globalThis as { localStorage?: unknown }).localStorage = mockStorage;
    (globalThis as { sessionStorage?: unknown }).sessionStorage = mockStorage;

    try {
      const before = await listSecrets();
      expect(before?.map(s => s.name)).toEqual([
        "anthropic-primary",
        "openai-work",
        "openai-personal",
        "kimi-code-session",
        "minimax-host-id",
        "shared-gateway-key",
        "staging-webhook-token",
        "legacy-store-entry",
      ]);
      expect(before?.[0]?.gatewayPlans?.length).toBe(2);

      await refreshSettings();
      const settingsHtml = renderer.renderToHtml(SettingsView());
      expect(settingsHtml).toContain("Stored credentials");
      expect(settingsHtml).toContain("anthropic-primary");
      expect(settingsHtml).toContain("Anthropic · work");
      expect(settingsHtml).toContain("Anthropic · personal");

      // Secret/API key inputs MUST NOT be saved or persisted anywhere
      const sensitiveValue = "sk-ant-api03-very-secret-test-value-never-persist";
      await saveSecret("user-entered-key", sensitiveValue);
      const afterSave = await listSecrets();
      expect(afterSave).toEqual(before);
      expect(JSON.stringify(afterSave)).not.toContain(sensitiveValue);
      expect(JSON.stringify(afterSave)).not.toContain("user-entered-key");
      expect(storageWrites).toEqual([]);

      await deleteSecret("openai-work");
      const afterDelete = await listSecrets();
      expect(afterDelete?.some(s => s.name === "openai-work")).toBe(false);
    } finally {
      if (prevLocalStorage === undefined) delete (globalThis as { localStorage?: unknown }).localStorage;
      else (globalThis as { localStorage?: unknown }).localStorage = prevLocalStorage;
      if (prevSessionStorage === undefined) delete (globalThis as { sessionStorage?: unknown }).sessionStorage;
      else (globalThis as { sessionStorage?: unknown }).sessionStorage = prevSessionStorage;
    }

    expect(mygoCalls).toEqual([]);
  });

  test("executes zero MyGo RPC calls across request detail, replay, and recording bridge methods", async () => {
    installPreviewEnv("?reference", true);
    const mygoCalls = installMyGoSpy();

    const detail = await getRequest("req_01J9K4M8X2P7");
    expect(detail.request.attribution?.app).toBe("Claude Code");
    expect(detail.request.gateway?.chosenPlan).toBe("bedrock-us-east");

    const replay = await replayRequest("req_01J9K4M8X2P7");
    expect(replay).toMatchObject({ requestId: "req_01J9K4M8X2P7", simulated: true });

    expect(await recordingState()).toEqual({ recording: true, id: "preview-rec-01" });
    expect(await stopRecording("preview-rec-01")).toEqual({ recording: false, id: "" });
    expect(await startRecording()).toEqual({ recording: true, id: "preview-rec-01" });

    expect(mygoCalls).toEqual([]);
  });

  test("serves native and OpenCode compatible plugins in preview with unifiedItems, trust enforcement, and zero MyGo RPC calls", async () => {
    installPreviewEnv("?reference", true);
    const mygoCalls = installMyGoSpy();

    const snap = await listPluginsSnapshot();
    expect(snap.nativeAvailable).toBe(true);
    expect(snap.openCodeAvailable).toBe(true);
    expect(snap.openCodeStatus).toBe("available");
    expect((snap.nativePlugins ?? []).length).toBeGreaterThanOrEqual(2);
    expect((snap.openCodeProviders ?? []).length).toBeGreaterThanOrEqual(2);
    expect((snap.openCodeAccounts ?? []).length).toBeGreaterThanOrEqual(2);

    const unified = snap.unifiedItems ?? [];
    expect(unified.length).toBe((snap.nativePlugins ?? []).length + (snap.openCodeProviders ?? []).length);
    const nativeItem = unified.find(item => item.interface === "native");
    const openCodeItem = unified.find(item => item.interface === "opencode");
    expect(nativeItem?.interfaceLabel).toBe("Crabbro native");
    expect(nativeItem?.source.label).toBeTruthy();
    expect(nativeItem?.trust.label).toBeTruthy();
    expect(nativeItem?.access.accountAccess).toBeTruthy();
    expect(nativeItem?.access.requestContentAccess).toBeTruthy();
    expect(nativeItem?.access.networkAccess).toBeTruthy();
    expect(openCodeItem?.interfaceLabel).toBe("OpenCode compatible");
    expect(openCodeItem?.source.label).toBeTruthy();
    expect(openCodeItem?.trust.explicitTrustRequired).toBe(true);
    expect(openCodeItem?.access.accountAccess).toContain("bound plan's OAuth credentials");
    expect(openCodeItem?.access.accountAccess).toContain("OS user");
    expect(openCodeItem?.access.requestContentAccess).toContain("prompts, tool calls, and model responses");
    expect(openCodeItem?.access.networkAccess).toContain("Bun subprocess");
    expect(openCodeItem?.access.permissions.length).toBeGreaterThanOrEqual(3);

    await expect(installOpenCodeProvider({ source: "@acme/preview", trust: false })).rejects.toThrow(/trust/i);

    const installed = await installOpenCodeProvider({ source: "@acme/preview", trust: true, enable: true });
    expect(installed.trusted).toBe(true);
    expect(installed.enabled).toBe(true);

    await setOpenCodeProviderEnabled(installed.id, false);
    const afterDisable = await listPluginsSnapshot();
    expect(afterDisable.openCodeProviders?.find(p => p.id === installed.id)?.enabled).toBe(false);

    const started = await startOpenCodeAuth(installed.id, { methodIndex: 1, planId: "acme-preview" });
    expect(started.method).toBe("code");
    const completed = await completeOpenCodeAuth(installed.id, {
      sessionId: started.sessionId,
      planId: "acme-preview",
      input: "code-123",
    });
    expect(completed.credentialRef).toBe("opencode-acme-preview");

    const cancelStart = await startOpenCodeAuth(installed.id, { methodIndex: 0 });
    await cancelOpenCodeAuth(installed.id, cancelStart.sessionId);

    const models = await getOpenCodeModels(installed.id, "acme-preview", true);
    expect(models.models.length).toBeGreaterThan(0);

    const accounts = await listOpenCodeAccounts();
    expect(accounts?.some(a => a.planId === "acme-preview")).toBe(true);

    await logoutOpenCodeAuth(installed.id, "acme-preview");
    await uninstallOpenCodeProvider(installed.id);

    const afterUninstall = await listPluginsSnapshot();
    expect(afterUninstall.openCodeProviders?.some(p => p.id === installed.id)).toBe(false);
    expect(mygoCalls).toEqual([]);
  });
});

describe("production & non-?reference isolation", () => {
  test("when import.meta.env.DEV is false, ?reference falls through to real bridge and authentic offline state", async () => {
    installPreviewEnv("?reference", false);

    // Without window.mygo -> authentic offline disconnected state
    (globalThis as { window?: unknown }).window = {};
    expect(await loadSnapshot()).toEqual({ ...emptySnapshot, error: "Control connection unavailable" });
    await expect(getGateway("24h")).rejects.toThrow("MyGo runtime unavailable");
    await expect(listSecrets()).rejects.toThrow("MyGo runtime unavailable");

    // With window.mygo -> calls real Bridge RPCs
    const calls = installMyGoSpy(async method => {
      if (method === "Bridge.Snapshot") {
        return { ...emptySnapshot, connected: false, error: "daemon offline" };
      }
      if (method === "Bridge.RecordingState") {
        return JSON.stringify({ recording: false, id: "" });
      }
      return null;
    });

    const snap = await loadSnapshot();
    expect(snap).toEqual({ ...emptySnapshot, error: "daemon offline" });
    expect(await recordingState()).toEqual({ recording: false, id: "" });
    expect(calls.map(c => c.method)).toEqual(["Bridge.Snapshot", "Bridge.RecordingState"]);
  });

  test("when in DEV without ?reference, falls through to real bridge and authentic offline state", async () => {
    installPreviewEnv("", true);

    delete (globalThis as { window?: unknown }).window;
    expect(await loadSnapshot()).toEqual({ ...emptySnapshot, error: "Control connection unavailable" });

    const calls = installMyGoSpy(async method => {
      if (method === "Bridge.ListSecrets") return [];
      throw new Error(`unexpected ${method}`);
    });

    expect(await listSecrets()).toEqual([]);
    expect(calls).toEqual([{ method: "Bridge.ListSecrets", args: [] }]);
  });
});
