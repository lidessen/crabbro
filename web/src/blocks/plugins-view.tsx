import { Callout, CalloutBody, CalloutTitle } from "meowtail/components";
import { derived, mapSignal, signal } from "meowjsx/signal";
import {
  cancelOpenCodeAuth,
  completeOpenCodeAuth,
  getOpenCodeModels,
  installOpenCodeProvider,
  listPluginsSnapshot,
  logoutOpenCodeAuth,
  setOpenCodeProviderEnabled,
  startOpenCodeAuth,
  uninstallOpenCodeProvider,
  type NativePlugin,
  type OpenCodeAccountStatus,
  type OpenCodeAuthCompleteResponse,
  type OpenCodeProvider,
  type PluginsSnapshot,
} from "../bridge";
import { activeView, settingsSection } from "../navigation";
import { Icon } from "./workbench-icons";
import "./operations.css";

export type PluginInterfaceFilter = "all" | "native" | "opencode";
export type PluginSourceKind = "builtin" | "local" | "github" | "url" | "npm" | "unknown";

export interface PluginSourceInfo {
  readonly raw: string;
  readonly kind: PluginSourceKind;
  readonly label: string;
}

export type UnifiedPluginItem =
  | {
      readonly key: string;
      readonly interfaceKind: "native";
      readonly interfaceLabel: "Crabbro Native";
      readonly displayName: string;
      readonly subtitle: string;
      readonly version: string;
      readonly sourceInfo: PluginSourceInfo;
      readonly enabled: boolean;
      readonly trustLabel: string;
      readonly trustDetail: string;
      readonly accessLabel: string;
      readonly raw: NativePlugin;
    }
  | {
      readonly key: string;
      readonly interfaceKind: "opencode";
      readonly interfaceLabel: "OpenCode-compatible";
      readonly displayName: string;
      readonly subtitle: string;
      readonly version: string;
      readonly sourceInfo: PluginSourceInfo;
      readonly enabled: boolean;
      readonly trustLabel: string;
      readonly trustDetail: string;
      readonly accessLabel: string;
      readonly raw: OpenCodeProvider;
    };

type PluginsPaneMode =
  | { kind: "inspect" }
  | { kind: "install" }
  | { kind: "confirmUninstall"; id: string; name: string }
  | { kind: "confirmLogout"; id: string; name: string; planId: string };

type AuthFlowState =
  | {
      stage: "disclosure";
      providerId: string;
      methodIndex: number;
      planId: string;
      riskConfirmed: boolean;
      starting?: boolean;
    }
  | {
      stage: "pending";
      providerId: string;
      sessionId: string;
      planId: string;
      url: string;
      instructions: string;
      method: "auto" | "code";
      codeInput: string;
      waiting: boolean;
      cancelling?: boolean;
    }
  | {
      stage: "completed";
      providerId: string;
      result: OpenCodeAuthCompleteResponse;
    };

interface LiveModelsState {
  planId: string;
  models: readonly string[];
  loading: boolean;
  error?: string;
}

interface Feedback {
  message: string;
  error: boolean;
  inline?: boolean;
}

const shortDateFormatter = new Intl.DateTimeFormat(undefined, {
  month: "short",
  day: "numeric",
  year: "numeric",
});

const detailTimeFormatter = new Intl.DateTimeFormat(undefined, {
  month: "short",
  day: "numeric",
  year: "numeric",
  hour: "numeric",
  minute: "2-digit",
});

export function classifyPluginSource(rawInput: string): PluginSourceInfo {
  const raw = rawInput.trim();
  if (!raw) {
    return { raw: "", kind: "unknown", label: "Unspecified" };
  }
  const lower = raw.toLowerCase();
  if (lower === "builtin" || lower === "built-in" || lower.startsWith("builtin:") || lower.startsWith("builtin://")) {
    return { raw, kind: "builtin", label: "Built-in" };
  }
  if (lower.startsWith("github:") || lower.startsWith("git+https://github.com/") || /^https?:\/\/github\.com\//i.test(raw)) {
    return { raw, kind: "github", label: "GitHub" };
  }
  if (/^(?:https?|git\+https?):\/\//i.test(raw)) {
    return { raw, kind: "url", label: "URL" };
  }
  if (
    lower.startsWith("file:") ||
    raw.startsWith("/") ||
    raw.startsWith("./") ||
    raw.startsWith("../") ||
    raw.startsWith("~/") ||
    /^[a-zA-Z]:[\\/]/.test(raw)
  ) {
    return { raw, kind: "local", label: "Local path" };
  }
  return { raw, kind: "npm", label: "npm package" };
}

export function safeExternalAuthURL(rawInput: string): string | null {
  try {
    const parsed = new URL(rawInput.trim());
    if (parsed.protocol === "https:" || parsed.protocol === "http:") {
      return parsed.toString();
    }
    return null;
  } catch {
    return null;
  }
}

function formatDate(timestamp?: string, detailed = false): string {
  if (!timestamp) return "Not recorded";
  const parsed = new Date(timestamp);
  if (!Number.isFinite(parsed.getTime())) return "Unavailable";
  return (detailed ? detailTimeFormatter : shortDateFormatter).format(parsed);
}

function nativeAccessSummary(plugin: NativePlugin): string {
  const perms = plugin.permissions?.filter(Boolean) ?? [];
  if (perms.length === 0) return "No declared permissions";
  if (perms.length === 1) return perms[0];
  return `${perms.length} declared permissions`;
}

export function buildUnifiedPlugins(
  nativePlugins: readonly NativePlugin[] | null | undefined,
  openCodeProviders: readonly OpenCodeProvider[] | null | undefined,
): UnifiedPluginItem[] {
  const items: UnifiedPluginItem[] = [];
  for (const plugin of nativePlugins ?? []) {
    const sourceInfo = classifyPluginSource(plugin.path ?? "");
    const displayName = plugin.name?.trim() || plugin.id;
    items.push({
      key: `native:${plugin.id}`,
      interfaceKind: "native",
      interfaceLabel: "Crabbro Native",
      displayName,
      subtitle: plugin.api ? `API ${plugin.api}` : plugin.id,
      version: plugin.version || "Unspecified",
      sourceInfo,
      enabled: Boolean(plugin.enabled),
      trustLabel: plugin.isolation ? `Isolated (${plugin.isolation})` : "Native manifest",
      trustDetail: plugin.failureMode ? `Failure mode: ${plugin.failureMode}` : "Manifest-governed runtime",
      accessLabel: nativeAccessSummary(plugin),
      raw: plugin,
    });
  }
  for (const provider of openCodeProviders ?? []) {
    const sourceInfo = classifyPluginSource(provider.source || provider.packageName || "");
    const displayName = provider.displayName?.trim() || provider.packageName?.trim() || provider.id;
    items.push({
      key: `opencode:${provider.id}`,
      interfaceKind: "opencode",
      interfaceLabel: "OpenCode-compatible",
      displayName,
      subtitle: provider.providerId || provider.packageName || provider.id,
      version: provider.version || "Unspecified",
      sourceInfo,
      enabled: Boolean(provider.enabled),
      trustLabel: provider.trusted ? "Trusted" : "Not trusted",
      trustDetail: provider.trusted
        ? provider.trustedAt ? `Trusted ${formatDate(provider.trustedAt)}` : "Explicitly trusted"
        : "Explicit trust required before running",
      accessLabel: "Credentials, requests & network",
      raw: provider,
    });
  }
  return items.sort((a, b) => a.displayName.localeCompare(b.displayName) || a.key.localeCompare(b.key));
}

export function filterUnifiedPlugins(
  items: readonly UnifiedPluginItem[],
  interfaceFilter: PluginInterfaceFilter,
  query: string,
): UnifiedPluginItem[] {
  const needle = query.trim().toLowerCase();
  return items.filter(item => {
    if (interfaceFilter !== "all" && item.interfaceKind !== interfaceFilter) return false;
    if (!needle) return true;
    const haystack = item.interfaceKind === "native"
      ? `${item.displayName} ${item.raw.id} ${item.raw.path} ${item.raw.api} ${item.version} ${item.interfaceLabel} ${item.sourceInfo.label}`
      : `${item.displayName} ${item.raw.id} ${item.raw.providerId} ${item.raw.packageName} ${item.raw.source} ${item.version} ${item.interfaceLabel} ${item.sourceInfo.label}`;
    return haystack.toLowerCase().includes(needle);
  });
}

const emptySnapshot: PluginsSnapshot = {
  nativeAvailable: false,
  nativePlugins: [],
  openCodeAvailable: false,
  openCodeStatus: "unavailable",
  openCodeProviders: [],
  accountsAvailable: false,
  openCodeAccounts: [],
};

const snapshotSignal = signal<PluginsSnapshot>(emptySnapshot);
const loadedSignal = signal(false);
const busySignal = signal(false);
const feedbackSignal = signal<Feedback | undefined>(undefined);
const interfaceFilterSignal = signal<PluginInterfaceFilter>("all");
const searchQuerySignal = signal("");
const selectedKeySignal = signal<string | undefined>(undefined);
const paneModeSignal = signal<PluginsPaneMode>({ kind: "inspect" });
const mobilePaneSignal = signal<"list" | "detail">("list");

const installSourceSignal = signal("");
const installEnableSignal = signal(true);
const installConfirmedSourceSignal = signal<string | null>(null);

const authFlowSignal = signal<AuthFlowState | undefined>(undefined);
const liveModelsSignal = signal<Record<string, LiveModelsState>>({});

let refreshRevision = 0;
let authFlowGeneration = 0;

const unifiedItems = derived(() =>
  buildUnifiedPlugins(snapshotSignal.value.nativePlugins, snapshotSignal.value.openCodeProviders),
);

const selectedItem = derived(() => {
  const key = selectedKeySignal.value;
  if (!key) return undefined;
  return unifiedItems.value.find(item => item.key === key);
});

const openCodeInstallAvailable = derived(() => snapshotSignal.value.openCodeAvailable);

const countLabel = derived(() => {
  if (!loadedSignal.value) return "";
  const all = unifiedItems.value;
  const visible = filterUnifiedPlugins(all, interfaceFilterSignal.value, searchQuerySignal.value);
  const filtered = interfaceFilterSignal.value !== "all" || searchQuerySignal.value.trim() !== "";
  return filtered ? `${visible.length} of ${all.length}` : String(all.length);
});

const installPreviewSource = derived(() => classifyPluginSource(installSourceSignal.value));

const installTrustConfirmed = derived(() => {
  const trimmed = installSourceSignal.value.trim();
  return trimmed !== "" && installConfirmedSourceSignal.value === trimmed;
});

const installDisabled = derived(
  () =>
    busySignal.value ||
    !openCodeInstallAvailable.value ||
    installSourceSignal.value.trim() === "" ||
    !installTrustConfirmed.value,
);

function resetInstallForm() {
  installSourceSignal.value = "";
  installEnableSignal.value = true;
  installConfirmedSourceSignal.value = null;
}

function scrubAuthInputs() {
  if (typeof document === "undefined") return;
  for (const input of document.querySelectorAll<HTMLInputElement>(".ops-plugins input[name='authCode']")) {
    input.value = "";
  }
}

function isAuthSessionGoneError(err: unknown): boolean {
  const msg = errorMessage(err, "").toLowerCase();
  return (
    msg.includes("session not found") ||
    msg.includes("already cancelled") ||
    msg.includes("already canceled") ||
    msg.includes("control api status 404")
  );
}

function cancelOrphanedAuthSession(providerId: string, sessionId: string) {
  void cancelOpenCodeAuth(providerId, sessionId).catch(() => {
    // Best-effort cleanup when the user already left or superseded the flow.
  });
}

export function clearPluginsTransientState() {
  const currentFlow = authFlowSignal.value;
  authFlowGeneration += 1;
  scrubAuthInputs();
  resetInstallForm();
  authFlowSignal.value = undefined;
  feedbackSignal.value = undefined;
  if (currentFlow?.stage === "pending") {
    cancelOrphanedAuthSession(currentFlow.providerId, currentFlow.sessionId);
  }
  if (paneModeSignal.value.kind !== "inspect") paneModeSignal.value = { kind: "inspect" };
  if (mobilePaneSignal.value !== "list") mobilePaneSignal.value = "list";
}

export function resetPluginsViewState() {
  refreshRevision += 1;
  clearPluginsTransientState();
  snapshotSignal.value = emptySnapshot;
  loadedSignal.value = false;
  busySignal.value = false;
  interfaceFilterSignal.value = "all";
  searchQuerySignal.value = "";
  selectedKeySignal.value = undefined;
  liveModelsSignal.value = {};
}

export function setPluginsFilter(filter: PluginInterfaceFilter) {
  interfaceFilterSignal.value = filter;
}

export function setPluginsSearch(query: string) {
  searchQuerySignal.value = query;
}

activeView.subscribe(view => {
  if (view !== "settings") clearPluginsTransientState();
});

settingsSection.subscribe(section => {
  if (section !== "plugins") clearPluginsTransientState();
});

if (typeof window !== "undefined") {
  window.addEventListener("pagehide", clearPluginsTransientState);
  window.addEventListener("beforeunload", scrubAuthInputs);
}

function focusLater(selector: string) {
  if (typeof document === "undefined") return;
  queueMicrotask(() => {
    document.querySelector<HTMLElement>(selector)?.focus();
  });
}

function errorMessage(err: unknown, fallback: string): string {
  if (err instanceof Error && err.message.trim()) return err.message.trim();
  return fallback;
}

function accountsForProvider(providerId: string): OpenCodeAccountStatus[] {
  return (snapshotSignal.value.openCodeAccounts ?? []).filter(account => account.providerId === providerId);
}

async function fetchPlugins(preferredKey?: string) {
  const rev = ++refreshRevision;
  try {
    const next = await listPluginsSnapshot();
    if (rev !== refreshRevision) return;
    snapshotSignal.value = {
      nativeAvailable: Boolean(next.nativeAvailable),
      nativeError: next.nativeError,
      nativePlugins: next.nativePlugins ?? [],
      openCodeAvailable: Boolean(next.openCodeAvailable),
      openCodeStatus: next.openCodeStatus ?? "unavailable",
      openCodeError: next.openCodeError,
      openCodeProviders: next.openCodeProviders ?? [],
      accountsAvailable: Boolean(next.accountsAvailable),
      accountsError: next.accountsError,
      openCodeAccounts: next.openCodeAccounts ?? [],
    };
    loadedSignal.value = true;

    const all = buildUnifiedPlugins(snapshotSignal.value.nativePlugins, snapshotSignal.value.openCodeProviders);
    if (preferredKey && all.some(item => item.key === preferredKey)) {
      selectedKeySignal.value = preferredKey;
    } else if (!selectedKeySignal.value || !all.some(item => item.key === selectedKeySignal.value)) {
      selectedKeySignal.value = all[0]?.key;
    }
  } catch (err) {
    if (rev !== refreshRevision) return;
    feedbackSignal.value = {
      message: errorMessage(err, "Could not load plugins."),
      error: true,
    };
    loadedSignal.value = true;
  }
}

export async function refreshPlugins(preferredKey?: string) {
  if (busySignal.value) return;
  busySignal.value = true;
  try {
    await fetchPlugins(preferredKey);
  } finally {
    busySignal.value = false;
  }
}

async function cancelPendingFlowForNavigation(): Promise<boolean> {
  const current = authFlowSignal.value;
  if (!current) return true;
  if (current.stage !== "pending") {
    authFlowGeneration += 1;
    scrubAuthInputs();
    authFlowSignal.value = undefined;
    return true;
  }
  if (current.cancelling) return false;
  const { providerId, sessionId } = current;
  authFlowSignal.value = { ...current, cancelling: true };
  feedbackSignal.value = { message: "Cancelling authorization…", error: false };
  try {
    await cancelOpenCodeAuth(providerId, sessionId);
  } catch (err) {
    if (!isAuthSessionGoneError(err)) {
      const latest = authFlowSignal.value;
      if (latest?.stage === "pending" && latest.sessionId === sessionId) {
        authFlowSignal.value = { ...latest, cancelling: false };
      }
      feedbackSignal.value = {
        message: errorMessage(err, "Could not cancel the active authorization session."),
        error: true,
        inline: true,
      };
      return false;
    }
  }
  authFlowGeneration += 1;
  scrubAuthInputs();
  authFlowSignal.value = undefined;
  feedbackSignal.value = { message: "Authorization cancelled.", error: false };
  return true;
}

function selectPlugin(key: string): void | Promise<void> {
  const switching = selectedKeySignal.value !== key || paneModeSignal.value.kind === "install";
  if (switching && selectedKeySignal.value !== key) {
    if (authFlowSignal.value?.stage === "pending") {
      return cancelPendingFlowForNavigation().then(ok => {
        if (!ok) return;
        scrubAuthInputs();
        paneModeSignal.value = { kind: "inspect" };
        selectedKeySignal.value = key;
        mobilePaneSignal.value = "detail";
      });
    }
    authFlowGeneration += 1;
    scrubAuthInputs();
    paneModeSignal.value = { kind: "inspect" };
    authFlowSignal.value = undefined;
    feedbackSignal.value = undefined;
  } else if (switching) {
    scrubAuthInputs();
    paneModeSignal.value = { kind: "inspect" };
    feedbackSignal.value = undefined;
  }
  selectedKeySignal.value = key;
  mobilePaneSignal.value = "detail";
}

function openInstallPane(): void | Promise<void> {
  if (!openCodeInstallAvailable.value) return;
  const finish = () => {
    scrubAuthInputs();
    resetInstallForm();
    authFlowSignal.value = undefined;
    feedbackSignal.value = undefined;
    paneModeSignal.value = { kind: "install" };
    mobilePaneSignal.value = "detail";
    focusLater(".ops-plugins-install-form input[name='source']");
  };
  if (authFlowSignal.value?.stage === "pending") {
    return cancelPendingFlowForNavigation().then(ok => {
      if (!ok) return;
      finish();
    });
  }
  authFlowGeneration += 1;
  finish();
}

async function submitInstall() {
  const source = installSourceSignal.value.trim();
  if (!source) {
    feedbackSignal.value = { message: "Enter a plugin package, local path, or GitHub URL.", error: true, inline: true };
    return;
  }
  if (installConfirmedSourceSignal.value !== source) {
    installConfirmedSourceSignal.value = null;
    feedbackSignal.value = {
      message: "Confirm the trust and access disclosure for this exact plugin source before installing.",
      error: true,
      inline: true,
    };
    return;
  }
  if (busySignal.value) return;
  busySignal.value = true;
  feedbackSignal.value = undefined;
  try {
    const installed = await installOpenCodeProvider({
      source,
      trust: true,
      enable: installEnableSignal.value,
    });
    resetInstallForm();
    paneModeSignal.value = { kind: "inspect" };
    await fetchPlugins(`opencode:${installed.id}`);
    feedbackSignal.value = {
      message: `Installed ${installed.displayName || installed.packageName || installed.id}.`,
      error: false,
    };
  } catch (err) {
    feedbackSignal.value = {
      message: errorMessage(err, "Could not install OpenCode-compatible plugin."),
      error: true,
      inline: true,
    };
  } finally {
    busySignal.value = false;
  }
}

async function toggleOpenCodeEnabled(provider: OpenCodeProvider) {
  if (busySignal.value) return;
  busySignal.value = true;
  feedbackSignal.value = undefined;
  const nextEnabled = !provider.enabled;
  try {
    await setOpenCodeProviderEnabled(provider.id, nextEnabled);
    await fetchPlugins(`opencode:${provider.id}`);
    feedbackSignal.value = {
      message: `${provider.displayName || provider.id} ${nextEnabled ? "enabled" : "disabled"}.`,
      error: false,
    };
  } catch (err) {
    feedbackSignal.value = {
      message: errorMessage(err, `Could not ${nextEnabled ? "enable" : "disable"} plugin.`),
      error: true,
    };
  } finally {
    busySignal.value = false;
  }
}

async function confirmUninstall(id: string, name: string) {
  if (busySignal.value) return;
  busySignal.value = true;
  feedbackSignal.value = undefined;
  paneModeSignal.value = { kind: "inspect" };
  try {
    await uninstallOpenCodeProvider(id);
    if (authFlowSignal.value?.providerId === id) {
      authFlowGeneration += 1;
      scrubAuthInputs();
      authFlowSignal.value = undefined;
    }
    await fetchPlugins();
    feedbackSignal.value = { message: `Uninstalled ${name}.`, error: false };
    if (unifiedItems.value.length === 0) mobilePaneSignal.value = "list";
  } catch (err) {
    feedbackSignal.value = {
      message: errorMessage(err, "Could not uninstall plugin."),
      error: true,
    };
  } finally {
    busySignal.value = false;
  }
}

function beginAuthDisclosure(provider: OpenCodeProvider, methodIndex: number) {
  scrubAuthInputs();
  feedbackSignal.value = undefined;
  const existing = accountsForProvider(provider.providerId)[0];
  authFlowSignal.value = {
    stage: "disclosure",
    providerId: provider.id,
    methodIndex,
    planId: existing?.planId ?? "",
    riskConfirmed: false,
  };
}

async function startAuthorizedFlow(provider: OpenCodeProvider) {
  const flow = authFlowSignal.value;
  if (!flow || flow.stage !== "disclosure" || flow.providerId !== provider.id) return;
  if (flow.starting) return;
  if (!flow.riskConfirmed) {
    feedbackSignal.value = {
      message: "Confirm the credential, request, and network access notice before starting authorization.",
      error: true,
      inline: true,
    };
    return;
  }
  const gen = ++authFlowGeneration;
  const planId = flow.planId.trim();
  authFlowSignal.value = { ...flow, starting: true };
  feedbackSignal.value = undefined;
  try {
    const startResp = await startOpenCodeAuth(provider.id, {
      methodIndex: flow.methodIndex,
      planId: planId || undefined,
    });
    if (gen !== authFlowGeneration) {
      cancelOrphanedAuthSession(provider.id, startResp.sessionId);
      return;
    }
    const method: "auto" | "code" = startResp.method === "code" ? "code" : "auto";
    const resolvedPlanId = startResp.planId ?? planId;
    authFlowSignal.value = {
      stage: "pending",
      providerId: provider.id,
      sessionId: startResp.sessionId,
      planId: resolvedPlanId,
      url: startResp.url,
      instructions: startResp.instructions ?? "",
      method,
      codeInput: "",
      waiting: method === "auto",
      cancelling: false,
    };
    if (method === "auto") {
      void runCompleteAuth(provider, startResp.sessionId, resolvedPlanId, undefined, gen);
    }
  } catch (err) {
    if (gen !== authFlowGeneration) return;
    const latest = authFlowSignal.value;
    if (latest?.stage === "disclosure" && latest.providerId === provider.id) {
      authFlowSignal.value = { ...latest, starting: false };
    }
    feedbackSignal.value = {
      message: errorMessage(err, "Could not start authorization."),
      error: true,
      inline: true,
    };
  }
}

async function runCompleteAuth(
  provider: OpenCodeProvider,
  sessionId: string,
  planId: string,
  input: string | undefined,
  expectedGen = authFlowGeneration,
) {
  const current = authFlowSignal.value;
  if (
    expectedGen !== authFlowGeneration ||
    !current ||
    current.stage !== "pending" ||
    current.providerId !== provider.id ||
    current.sessionId !== sessionId ||
    current.cancelling
  ) {
    return;
  }
  if (current.method === "code" && !input?.trim()) {
    feedbackSignal.value = {
      message: "Paste the redirect URL or authorization code to complete sign-in.",
      error: true,
      inline: true,
    };
    return;
  }
  authFlowSignal.value = { ...current, waiting: true };
  feedbackSignal.value = undefined;
  try {
    const result = await completeOpenCodeAuth(provider.id, {
      sessionId,
      planId: planId.trim() || undefined,
      input: input?.trim() || undefined,
    });
    const after = authFlowSignal.value;
    if (
      expectedGen !== authFlowGeneration ||
      !after ||
      after.stage !== "pending" ||
      after.providerId !== provider.id ||
      after.sessionId !== sessionId ||
      after.cancelling
    ) {
      return;
    }
    authFlowGeneration += 1;
    scrubAuthInputs();
    authFlowSignal.value = { stage: "completed", providerId: provider.id, result };
    await fetchPlugins(`opencode:${provider.id}`);
    feedbackSignal.value = { message: "Account authorization completed.", error: false };
  } catch (err) {
    const after = authFlowSignal.value;
    if (
      expectedGen !== authFlowGeneration ||
      !after ||
      after.stage !== "pending" ||
      after.providerId !== provider.id ||
      after.sessionId !== sessionId ||
      after.cancelling
    ) {
      return;
    }
    authFlowSignal.value = { ...after, waiting: false };
    feedbackSignal.value = {
      message: errorMessage(err, "Authorization did not complete."),
      error: true,
      inline: true,
    };
  }
}

async function cancelActiveAuth(provider: OpenCodeProvider) {
  const current = authFlowSignal.value;
  if (!current || current.providerId !== provider.id) return;
  if (current.stage === "pending") {
    if (current.cancelling) return;
    const sessionId = current.sessionId;
    authFlowSignal.value = { ...current, cancelling: true };
    feedbackSignal.value = { message: "Cancelling authorization…", error: false };
    try {
      await cancelOpenCodeAuth(provider.id, sessionId);
    } catch (err) {
      if (!isAuthSessionGoneError(err)) {
        const latest = authFlowSignal.value;
        if (latest?.stage === "pending" && latest.sessionId === sessionId) {
          authFlowSignal.value = { ...latest, cancelling: false };
        }
        feedbackSignal.value = {
          message: errorMessage(err, "Could not cancel authorization."),
          error: true,
          inline: true,
        };
        return;
      }
    }
    authFlowGeneration += 1;
    scrubAuthInputs();
    authFlowSignal.value = undefined;
    feedbackSignal.value = { message: "Authorization cancelled.", error: false };
    return;
  }
  authFlowGeneration += 1;
  scrubAuthInputs();
  authFlowSignal.value = undefined;
  feedbackSignal.value = undefined;
}

async function confirmLogoutAccount(providerId: string, name: string, planId: string) {
  if (busySignal.value) return;
  busySignal.value = true;
  paneModeSignal.value = { kind: "inspect" };
  feedbackSignal.value = undefined;
  try {
    await logoutOpenCodeAuth(providerId, planId);
    await fetchPlugins(`opencode:${providerId}`);
    feedbackSignal.value = { message: `Signed out ${planId} from ${name}.`, error: false };
  } catch (err) {
    feedbackSignal.value = {
      message: errorMessage(err, "Could not sign out account."),
      error: true,
    };
  } finally {
    busySignal.value = false;
  }
}

async function refreshLiveModels(provider: OpenCodeProvider, planId: string) {
  const prev = liveModelsSignal.value[provider.id];
  liveModelsSignal.value = {
    ...liveModelsSignal.value,
    [provider.id]: {
      planId,
      models: prev?.models ?? [],
      loading: true,
    },
  };
  try {
    const resp = await getOpenCodeModels(provider.id, planId, true);
    liveModelsSignal.value = {
      ...liveModelsSignal.value,
      [provider.id]: {
        planId: resp.planId ?? planId,
        models: resp.models ?? [],
        loading: false,
      },
    };
  } catch (err) {
    liveModelsSignal.value = {
      ...liveModelsSignal.value,
      [provider.id]: {
        planId,
        models: prev?.models ?? [],
        loading: false,
        error: errorMessage(err, "Could not refresh eligible models."),
      },
    };
  }
}

function RiskDisclosureNotice({ context, scope }: { context: "install" | "auth"; scope: "install" | "auth" }) {
  return (
    <div class="ops-plugins-risk" role="note" data-risk-disclosure={scope}>
      <div class="ops-plugins-risk-head">
        <Icon name="shield" />
        <strong>
          {context === "install"
            ? "Security & access notice before installing"
            : "Security & access notice before authorizing"}
        </strong>
      </div>
      <p class="ops-plugins-risk-lead">
        {context === "install"
          ? "OpenCode-compatible plugins execute outside Crabbro's native manifest sandbox. Trusting and installing this plugin grants it:"
          : "Authorizing an account connects your provider session to this OpenCode-compatible plugin, which can:"}
      </p>
      <ul class="ops-plugins-risk-list">
        <li>
          <strong>Account credentials:</strong> see and use linked account credentials for this provider.
        </li>
        <li>
          <strong>Requests:</strong> inspect and route requests sent through this provider.
        </li>
        <li>
          <strong>Outbound network:</strong> make outbound network calls to external endpoints.
        </li>
      </ul>
    </div>
  );
}

function DimensionPill({ kind, label }: { kind: "native" | "opencode" | "source" | "trusted" | "untrusted" | "enabled" | "disabled"; label: string }) {
  return <span class="ops-plugins-pill" data-kind={kind}>{label}</span>;
}

function InstallOpenCodePane() {
  return (
    <div class="ops-settings-inspector ops-plugins-install-view">
      <button type="button" class="ops-settings-back" onClick={() => {
        resetInstallForm();
        paneModeSignal.value = { kind: "inspect" };
        mobilePaneSignal.value = "list";
      }}>
        <Icon name="chevron-right" class="ops-settings-back-ico" />
        <span>Plugins</span>
      </button>

      <header class="ops-settings-detail-head">
        <div class="ops-settings-hero-mark is-neutral" aria-hidden="true">
          <Icon name="globe" />
        </div>
        <div class="ops-settings-detail-ident">
          <h2 class="ops-settings-detail-title ops-plugins-title-sans">Install OpenCode-compatible plugin</h2>
          <p class="ops-settings-detail-meta">
            Add an OpenCode v1 provider package by npm spec, local path, or GitHub URL.
          </p>
        </div>
      </header>

      <dl class="ops-plugins-dimensions" aria-label="Install plugin classification">
        <div>
          <dt>Interface</dt>
          <dd><DimensionPill kind="opencode" label="OpenCode-compatible" /></dd>
        </div>
        <div>
          <dt>Source</dt>
          <dd>{mapSignal(installPreviewSource, info => info.label)}</dd>
        </div>
        <div>
          <dt>Trust</dt>
          <dd>{mapSignal(installTrustConfirmed, confirmed =>
            confirmed ? <DimensionPill kind="trusted" label="Confirmed" /> : <DimensionPill kind="untrusted" label="Confirmation required" />
          )}</dd>
        </div>
      </dl>

      <RiskDisclosureNotice context="install" scope="install" />

      <form
        class="ops-settings-form ops-plugins-install-form"
        aria-label="Install OpenCode-compatible plugin"
        onSubmit={(event: SubmitEvent) => {
          event.preventDefault();
          return submitInstall();
        }}
      >
        <label class="ops-settings-field">
          <span class="ops-settings-field-label">Plugin source</span>
          <input
            name="source"
            type="text"
            autocomplete="off"
            spellcheck={false}
            placeholder="@opencode/provider-example, ./path/to/plugin, or github:org/repo"
            value={installSourceSignal}
            onInput={(event: Event) => {
              const value = (event.target as HTMLInputElement).value;
              installSourceSignal.value = value;
              if (installConfirmedSourceSignal.value !== value.trim()) {
                installConfirmedSourceSignal.value = null;
              }
            }}
            required
          />
          <span class="ops-settings-field-hint">
            Source indicates where the package comes from and is separate from its OpenCode-compatible interface.
          </span>
        </label>

        <label class="ops-plugins-check">
          <input
            name="enableAfterInstall"
            type="checkbox"
            checked={installEnableSignal}
            onChange={(event: Event) => {
              installEnableSignal.value = (event.target as HTMLInputElement).checked;
            }}
          />
          <span>Enable this plugin immediately after installation</span>
        </label>

        <label class="ops-plugins-check ops-plugins-trust-check">
          <input
            name="trustConfirm"
            type="checkbox"
            checked={installTrustConfirmed}
            onChange={(event: Event) => {
              const checked = (event.target as HTMLInputElement).checked;
              const trimmed = installSourceSignal.value.trim();
              installConfirmedSourceSignal.value = checked && trimmed !== "" ? trimmed : null;
            }}
          />
          <span>
            I trust this plugin source and understand it can access account credentials, inspect/route requests, and make outbound network calls.
          </span>
        </label>

        {mapSignal(feedbackSignal, fb =>
          fb?.inline && fb.error ? <p class="ops-settings-inline-error" role="alert">{fb.message}</p> : null,
        )}

        <div class="ops-settings-form-actions">
          <button
            type="button"
            class="ops-button"
            onClick={() => {
              resetInstallForm();
              paneModeSignal.value = { kind: "inspect" };
              feedbackSignal.value = undefined;
            }}
          >
            Cancel
          </button>
          <button
            type="submit"
            class="ops-button ops-button-primary"
            disabled={installDisabled}
          >
            <Icon name="shield" />Install &amp; trust
          </button>
        </div>
      </form>
    </div>
  );
}

function NativePluginInspector({ item }: { item: Extract<UnifiedPluginItem, { interfaceKind: "native" }> }) {
  const plugin = item.raw;
  const permissions = plugin.permissions?.filter(Boolean) ?? [];
  const activation = plugin.activation?.filter(Boolean) ?? [];
  const match = plugin.match;
  const hasMatch = Boolean(match && ((match.hosts?.length ?? 0) > 0 || (match.methods?.length ?? 0) > 0 || match.pathPrefix));

  return (
    <div class="ops-settings-inspector">
      <button type="button" class="ops-settings-back" onClick={() => { mobilePaneSignal.value = "list"; }}>
        <Icon name="chevron-right" class="ops-settings-back-ico" />
        <span>Plugins</span>
      </button>

      <header class="ops-settings-detail-head">
        <div class="ops-settings-hero-mark is-neutral" aria-hidden="true">
          <Icon name="layers" />
        </div>
        <div class="ops-settings-detail-ident">
          <h2 class="ops-settings-detail-title ops-plugins-title-sans">{item.displayName}</h2>
          <div class="ops-plugins-head-pills">
            <DimensionPill kind="native" label="Crabbro Native" />
            <DimensionPill kind="source" label={item.sourceInfo.label} />
            <DimensionPill kind={item.enabled ? "enabled" : "disabled"} label={item.enabled ? "Enabled" : "Disabled"} />
          </div>
        </div>
      </header>

      <section class="ops-settings-section ops-plugins-section" aria-label="Interface and source">
        <div class="ops-settings-section-head">
          <h3 class="ops-settings-section-title">Interface &amp; source</h3>
        </div>
        <dl class="ops-daemon-facts">
          <div class="ops-daemon-row">
            <dt class="ops-daemon-label">Interface</dt>
            <dd class="ops-daemon-value">Crabbro Native{plugin.api ? ` · ${plugin.api}` : ""}</dd>
          </div>
          <div class="ops-daemon-row">
            <dt class="ops-daemon-label">Plugin ID</dt>
            <dd class="ops-daemon-value"><code class="ops-daemon-code">{plugin.id}</code></dd>
          </div>
          <div class="ops-daemon-row">
            <dt class="ops-daemon-label">Source</dt>
            <dd class="ops-daemon-value">
              <span>{item.sourceInfo.label}</span>
              {item.sourceInfo.raw && <code class="ops-daemon-code">{item.sourceInfo.raw}</code>}
            </dd>
          </div>
          <div class="ops-daemon-row">
            <dt class="ops-daemon-label">Version</dt>
            <dd class="ops-daemon-value"><code class="ops-daemon-code">{item.version}</code></dd>
          </div>
          {plugin.entry && (
            <div class="ops-daemon-row">
              <dt class="ops-daemon-label">Entry</dt>
              <dd class="ops-daemon-value"><code class="ops-daemon-code">{plugin.entry}</code></dd>
            </div>
          )}
          {plugin.digest && (
            <div class="ops-daemon-row">
              <dt class="ops-daemon-label">Digest</dt>
              <dd class="ops-daemon-value">
                <code class="ops-daemon-code ops-plugins-digest" title={plugin.digest}>{plugin.digest}</code>
              </dd>
            </div>
          )}
        </dl>
      </section>

      <section class="ops-settings-section ops-plugins-section" aria-label="Trust, permissions, and access">
        <div class="ops-settings-section-head">
          <h3 class="ops-settings-section-title">Trust, permissions &amp; access</h3>
        </div>
        <dl class="ops-daemon-facts">
          <div class="ops-daemon-row">
            <dt class="ops-daemon-label">Isolation</dt>
            <dd class="ops-daemon-value">{plugin.isolation || "Not reported"}</dd>
          </div>
          <div class="ops-daemon-row">
            <dt class="ops-daemon-label">Failure mode</dt>
            <dd class="ops-daemon-value">{plugin.failureMode || "Not reported"}</dd>
          </div>
          <div class="ops-daemon-row">
            <dt class="ops-daemon-label">Priority</dt>
            <dd class="ops-daemon-value"><code class="ops-daemon-code">{String(plugin.priority)}</code></dd>
          </div>
          <div class="ops-daemon-row">
            <dt class="ops-daemon-label">Permissions</dt>
            <dd class="ops-daemon-value">
              {permissions.length > 0 ? (
                <div class="ops-plugins-tags">
                  {permissions.map(perm => <code class="ops-plugins-tag" key={perm}>{perm}</code>)}
                </div>
              ) : (
                <span class="ops-daemon-muted">None declared</span>
              )}
            </dd>
          </div>
          <div class="ops-daemon-row">
            <dt class="ops-daemon-label">Activation hooks</dt>
            <dd class="ops-daemon-value">
              {activation.length > 0 ? (
                <div class="ops-plugins-tags">
                  {activation.map(hook => <code class="ops-plugins-tag" key={hook}>{hook}</code>)}
                </div>
              ) : (
                <span class="ops-daemon-muted">None declared</span>
              )}
            </dd>
          </div>
          {hasMatch && (
            <div class="ops-daemon-row">
              <dt class="ops-daemon-label">Request scope</dt>
              <dd class="ops-daemon-value">
                <div class="ops-plugins-tags">
                  {(match?.hosts ?? []).map(host => <code class="ops-plugins-tag" key={`h:${host}`}>host:{host}</code>)}
                  {(match?.methods ?? []).map(method => <code class="ops-plugins-tag" key={`m:${method}`}>{method}</code>)}
                  {match?.pathPrefix && <code class="ops-plugins-tag">path:{match.pathPrefix}</code>}
                </div>
              </dd>
            </div>
          )}
        </dl>
        <p class="ops-plugins-footnote">
          Native plugins follow the Crabbro manifest contract and are managed via daemon configuration or the CLI.
        </p>
      </section>
    </div>
  );
}

function OpenCodeAuthSection({ provider, accounts }: { provider: OpenCodeProvider; accounts: readonly OpenCodeAccountStatus[] }) {
  const methods = provider.authMethods ?? [];
  return (
    <section class="ops-settings-section ops-plugins-section" aria-label="Accounts and authorization">
      <div class="ops-settings-section-head">
        <h3 class="ops-settings-section-title">Linked accounts</h3>
        {accounts.length > 0 && <span class="ops-settings-section-count">{accounts.length}</span>}
      </div>

      {!snapshotSignal.value.accountsAvailable && snapshotSignal.value.accountsError ? (
        <p class="ops-settings-inline-error" role="alert">{snapshotSignal.value.accountsError}</p>
      ) : accounts.length === 0 ? (
        <p class="ops-settings-section-empty">No linked OpenCode accounts for this provider.</p>
      ) : (
        <ul class="ops-plugins-accounts" aria-label="Linked OpenCode accounts">
          {accounts.map(account => (
            <li class="ops-plugins-account" key={`${account.providerId}:${account.planId}`}>
              <div class="ops-plugins-account-head">
                <div class="ops-plugins-account-ident">
                  <span class="ops-plugins-account-plan">{account.planId || account.providerId}</span>
                  <DimensionPill
                    kind={account.expired ? "untrusted" : account.signedIn ? "enabled" : "disabled"}
                    label={account.expired ? "Expired" : account.signedIn ? "Signed in" : "Signed out"}
                  />
                </div>
                {mapSignal(paneModeSignal, mode => {
                  if (mode.kind === "confirmLogout" && mode.id === provider.id && mode.planId === account.planId) {
                    return (
                      <div class="ops-plugins-inline-confirm">
                        <button
                          type="button"
                          class="ops-button"
                          onClick={() => { paneModeSignal.value = { kind: "inspect" }; }}
                        >
                          Cancel
                        </button>
                        <button
                          type="button"
                          class="ops-button ops-settings-danger"
                          disabled={busySignal}
                          onClick={() => confirmLogoutAccount(provider.id, provider.displayName || provider.id, account.planId)}
                        >
                          Confirm sign out
                        </button>
                      </div>
                    );
                  }
                  return (
                    <button
                      type="button"
                      class="ops-button"
                      disabled={busySignal}
                      onClick={() => {
                        paneModeSignal.value = {
                          kind: "confirmLogout",
                          id: provider.id,
                          name: provider.displayName || provider.id,
                          planId: account.planId,
                        };
                      }}
                    >
                      Sign out
                    </button>
                  );
                })}
              </div>
              <dl class="ops-plugins-account-meta">
                <div>
                  <dt>Credential ref</dt>
                  <dd><code class="ops-daemon-code">{account.credentialRef || "None"}</code></dd>
                </div>
                {account.accountId && (
                  <div>
                    <dt>Account ID</dt>
                    <dd><code class="ops-daemon-code">{account.accountId}</code></dd>
                  </div>
                )}
                <div>
                  <dt>Expires</dt>
                  <dd>{account.expiresAt ? formatDate(account.expiresAt, true) : "Not reported"}</dd>
                </div>
                <div>
                  <dt>Eligible models</dt>
                  <dd>
                    {account.eligibleModels.length > 0 ? (
                      <div class="ops-plugins-tags">
                        {account.eligibleModels.map(model => <code class="ops-plugins-tag" key={model}>{model}</code>)}
                      </div>
                    ) : (
                      <span class="ops-daemon-muted">None reported</span>
                    )}
                  </dd>
                </div>
              </dl>
            </li>
          ))}
        </ul>
      )}

      {methods.length > 0 && (
        <div class="ops-plugins-auth-block">
          <div class="ops-settings-section-head">
            <h4 class="ops-settings-section-title">Authorize account</h4>
          </div>

          {mapSignal(authFlowSignal, flow => {
            const active = flow && flow.providerId === provider.id ? flow : undefined;

            if (active?.stage === "disclosure") {
              const selectedMethod = methods.find(method => method.index === active.methodIndex) ?? methods[0];
              return (
                <div class="ops-plugins-auth-panel" role="region" aria-label="Authorization risk disclosure">
                  <p class="ops-plugins-auth-summary">
                    Method: <strong>{selectedMethod?.label || `Method #${active.methodIndex}`}</strong>
                    {" · "}Interface: <strong>OpenCode-compatible</strong>
                    {" · "}Source: <strong>{classifyPluginSource(provider.source || provider.packageName).label}</strong>
                    {" · "}Trust: <strong>{provider.trusted ? "Trusted" : "Not trusted"}</strong>
                  </p>
                  <RiskDisclosureNotice context="auth" scope="auth" />
                  <label class="ops-settings-field">
                    <span class="ops-settings-field-label">Plan ID (optional)</span>
                    <input
                      name="authPlanId"
                      type="text"
                      autocomplete="off"
                      spellcheck={false}
                      placeholder={`e.g. ${provider.providerId || "provider"}-work`}
                      value={active.planId}
                      onInput={(event: Event) => {
                        const value = (event.target as HTMLInputElement).value;
                        const cur = authFlowSignal.value;
                        if (cur?.stage === "disclosure" && cur.providerId === provider.id) {
                          authFlowSignal.value = { ...cur, planId: value };
                        }
                      }}
                    />
                  </label>
                  <label class="ops-plugins-check ops-plugins-trust-check">
                    <input
                      name="authRiskConfirm"
                      type="checkbox"
                      checked={active.riskConfirmed}
                      onChange={(event: Event) => {
                        const checked = (event.target as HTMLInputElement).checked;
                        const cur = authFlowSignal.value;
                        if (cur?.stage === "disclosure" && cur.providerId === provider.id) {
                          authFlowSignal.value = { ...cur, riskConfirmed: checked };
                        }
                      }}
                    />
                    <span>
                      I understand authorizing grants this plugin access to account credentials, requests, and outbound network calls.
                    </span>
                  </label>
                  {mapSignal(feedbackSignal, fb =>
                    fb?.inline && fb.error ? <p class="ops-settings-inline-error" role="alert">{fb.message}</p> : null,
                  )}
                  <div class="ops-settings-form-actions">
                    <button
                      type="button"
                      class="ops-button"
                      onClick={() => cancelActiveAuth(provider)}
                    >
                      Cancel
                    </button>
                    <button
                      type="button"
                      class="ops-button ops-button-primary"
                      disabled={derived(() => busySignal.value || !active.riskConfirmed || Boolean(active.starting))}
                      onClick={() => startAuthorizedFlow(provider)}
                    >
                      {active.starting ? "Starting…" : "Start authorization"}
                    </button>
                  </div>
                </div>
              );
            }

            if (active?.stage === "pending") {
              const safeUrl = safeExternalAuthURL(active.url);
              return (
                <div class="ops-plugins-auth-panel" role="region" aria-label="Active authorization session">
                  <p class="ops-plugins-auth-summary">
                    {active.instructions || (active.method === "code"
                      ? "Open the authorization URL and paste the redirect URL or code below."
                      : "Open the authorization URL in your browser to finish signing in.")}
                  </p>
                  {safeUrl ? (
                    <a
                      class="ops-plugins-auth-url"
                      href={safeUrl}
                      target="_blank"
                      rel="noopener noreferrer"
                    >
                      <Icon name="globe" />{safeUrl}
                    </a>
                  ) : active.url ? (
                    <code class="ops-daemon-code">{active.url}</code>
                  ) : null}

                  {active.method === "code" ? (
                    <form
                      class="ops-settings-form"
                      aria-label="Complete authorization code"
                      onSubmit={(event: SubmitEvent) => {
                        event.preventDefault();
                        return runCompleteAuth(provider, active.sessionId, active.planId, active.codeInput);
                      }}
                    >
                      <label class="ops-settings-field">
                        <span class="ops-settings-field-label">Redirect URL or authorization code</span>
                        <input
                          name="authCode"
                          type="text"
                          autocomplete="off"
                          spellcheck={false}
                          placeholder="Paste redirect URL or code"
                          value={active.codeInput}
                          onInput={(event: Event) => {
                            const value = (event.target as HTMLInputElement).value;
                            const cur = authFlowSignal.value;
                            if (cur?.stage === "pending" && cur.sessionId === active.sessionId) {
                              authFlowSignal.value = { ...cur, codeInput: value };
                            }
                          }}
                        />
                      </label>
                      {mapSignal(feedbackSignal, fb =>
                        fb?.inline && fb.error ? <p class="ops-settings-inline-error" role="alert">{fb.message}</p> : null,
                      )}
                      <div class="ops-settings-form-actions">
                        <button
                          type="button"
                          class="ops-button"
                          disabled={Boolean(active.cancelling)}
                          onClick={() => cancelActiveAuth(provider)}
                        >
                          {active.cancelling ? "Cancelling…" : "Cancel authorization"}
                        </button>
                        <button
                          type="submit"
                          class="ops-button ops-button-primary"
                          disabled={active.waiting || Boolean(active.cancelling)}
                        >
                          {active.waiting ? "Completing…" : "Complete authorization"}
                        </button>
                      </div>
                    </form>
                  ) : (
                    <>
                      <p class="ops-plugins-waiting" role="status">
                        {active.cancelling
                          ? "Cancelling authorization…"
                          : active.waiting
                            ? "Waiting for browser callback…"
                            : "Browser authorization paused."}
                      </p>
                      {mapSignal(feedbackSignal, fb =>
                        fb?.inline && fb.error ? <p class="ops-settings-inline-error" role="alert">{fb.message}</p> : null,
                      )}
                      <div class="ops-settings-form-actions">
                        <button
                          type="button"
                          class="ops-button"
                          disabled={Boolean(active.cancelling)}
                          onClick={() => cancelActiveAuth(provider)}
                        >
                          {active.cancelling ? "Cancelling…" : "Cancel authorization"}
                        </button>
                        {!active.waiting && !active.cancelling && (
                          <button
                            type="button"
                            class="ops-button ops-button-primary"
                            onClick={() => runCompleteAuth(provider, active.sessionId, active.planId, undefined)}
                          >
                            Retry waiting
                          </button>
                        )}
                      </div>
                    </>
                  )}
                </div>
              );
            }

            if (active?.stage === "completed") {
              const res = active.result;
              return (
                <div class="ops-plugins-auth-panel" role="status" aria-label="Authorization completed">
                  <p class="ops-plugins-auth-summary">
                    <strong>Authorized.</strong> Raw OAuth tokens remain inside crabbrod.
                  </p>
                  <dl class="ops-plugins-account-meta">
                    <div>
                      <dt>Credential ref</dt>
                      <dd><code class="ops-daemon-code">{res.credentialRef}</code></dd>
                    </div>
                    {res.planId && (
                      <div>
                        <dt>Plan ID</dt>
                        <dd><code class="ops-daemon-code">{res.planId}</code></dd>
                      </div>
                    )}
                    {res.accountId && (
                      <div>
                        <dt>Account ID</dt>
                        <dd><code class="ops-daemon-code">{res.accountId}</code></dd>
                      </div>
                    )}
                    <div>
                      <dt>Plan provisioned</dt>
                      <dd>{res.planProvisioned ? "Yes" : "No"}</dd>
                    </div>
                    {res.eligibleModels.length > 0 && (
                      <div>
                        <dt>Eligible models</dt>
                        <dd>
                          <div class="ops-plugins-tags">
                            {res.eligibleModels.map(model => <code class="ops-plugins-tag" key={model}>{model}</code>)}
                          </div>
                        </dd>
                      </div>
                    )}
                  </dl>
                  <div class="ops-settings-form-actions">
                    <button
                      type="button"
                      class="ops-button"
                      onClick={() => { authFlowSignal.value = undefined; }}
                    >
                      Done
                    </button>
                  </div>
                </div>
              );
            }

            return (
              <div class="ops-plugins-auth-methods">
                {methods.map(method => (
                  <button
                    type="button"
                    class="ops-button"
                    key={`${method.index}:${method.label}`}
                    disabled={derived(() => busySignal.value || !provider.enabled)}
                    onClick={() => beginAuthDisclosure(provider, method.index)}
                  >
                    <Icon name="lock" />
                    {method.label || `Authorize (${method.type || `method ${method.index}`})`}
                  </button>
                ))}
                {!provider.enabled && (
                  <span class="ops-plugins-footnote">Enable this plugin before authorizing an account.</span>
                )}
              </div>
            );
          })}
        </div>
      )}
    </section>
  );
}

function OpenCodePluginInspector({ item }: { item: Extract<UnifiedPluginItem, { interfaceKind: "opencode" }> }) {
  const provider = item.raw;
  const accounts = accountsForProvider(provider.providerId);
  const defaultPlanId = accounts[0]?.planId ?? "";

  return (
    <div class="ops-settings-inspector">
      <button type="button" class="ops-settings-back" onClick={() => { mobilePaneSignal.value = "list"; }}>
        <Icon name="chevron-right" class="ops-settings-back-ico" />
        <span>Plugins</span>
      </button>

      <header class="ops-settings-detail-head">
        <div class="ops-settings-hero-mark is-brand" aria-hidden="true">
          <Icon name="globe" />
        </div>
        <div class="ops-settings-detail-ident">
          <h2 class="ops-settings-detail-title ops-plugins-title-sans">{item.displayName}</h2>
          <div class="ops-plugins-head-pills">
            <DimensionPill kind="opencode" label="OpenCode-compatible" />
            <DimensionPill kind="source" label={item.sourceInfo.label} />
            <DimensionPill kind={provider.trusted ? "trusted" : "untrusted"} label={provider.trusted ? "Trusted" : "Not trusted"} />
            <DimensionPill kind={provider.enabled ? "enabled" : "disabled"} label={provider.enabled ? "Enabled" : "Disabled"} />
          </div>
        </div>
      </header>

      <section class="ops-settings-section ops-plugins-section" aria-label="Interface and source">
        <div class="ops-settings-section-head">
          <h3 class="ops-settings-section-title">Interface &amp; source</h3>
        </div>
        <dl class="ops-daemon-facts">
          <div class="ops-daemon-row">
            <dt class="ops-daemon-label">Interface</dt>
            <dd class="ops-daemon-value">OpenCode-compatible</dd>
          </div>
          <div class="ops-daemon-row">
            <dt class="ops-daemon-label">Provider ID</dt>
            <dd class="ops-daemon-value"><code class="ops-daemon-code">{provider.providerId || provider.id}</code></dd>
          </div>
          <div class="ops-daemon-row">
            <dt class="ops-daemon-label">Package</dt>
            <dd class="ops-daemon-value"><code class="ops-daemon-code">{provider.packageName || "Unspecified"}</code></dd>
          </div>
          <div class="ops-daemon-row">
            <dt class="ops-daemon-label">Version</dt>
            <dd class="ops-daemon-value"><code class="ops-daemon-code">{item.version}</code></dd>
          </div>
          <div class="ops-daemon-row">
            <dt class="ops-daemon-label">Source</dt>
            <dd class="ops-daemon-value">
              <span>{item.sourceInfo.label}</span>
              {item.sourceInfo.raw && <code class="ops-daemon-code">{item.sourceInfo.raw}</code>}
            </dd>
          </div>
          {provider.baseUrl && (
            <div class="ops-daemon-row">
              <dt class="ops-daemon-label">Base URL</dt>
              <dd class="ops-daemon-value"><code class="ops-daemon-code">{provider.baseUrl}</code></dd>
            </div>
          )}
          <div class="ops-daemon-row">
            <dt class="ops-daemon-label">Installed</dt>
            <dd class="ops-daemon-value">{formatDate(provider.installedAt, true)}</dd>
          </div>
        </dl>
      </section>

      <section class="ops-settings-section ops-plugins-section" aria-label="Trust, capabilities, and access">
        <div class="ops-settings-section-head">
          <h3 class="ops-settings-section-title">Trust, capabilities &amp; access</h3>
        </div>
        <dl class="ops-daemon-facts">
          <div class="ops-daemon-row">
            <dt class="ops-daemon-label">Trust status</dt>
            <dd class="ops-daemon-value">
              <DimensionPill kind={provider.trusted ? "trusted" : "untrusted"} label={provider.trusted ? "Trusted" : "Not trusted"} />
            </dd>
          </div>
          <div class="ops-daemon-row">
            <dt class="ops-daemon-label">Trusted at</dt>
            <dd class="ops-daemon-value">{provider.trustedAt ? formatDate(provider.trustedAt, true) : "Not recorded"}</dd>
          </div>
          <div class="ops-daemon-row">
            <dt class="ops-daemon-label">Access granted</dt>
            <dd class="ops-daemon-value">Account credentials, requests, and outbound network</dd>
          </div>
          <div class="ops-daemon-row">
            <dt class="ops-daemon-label">Capabilities</dt>
            <dd class="ops-daemon-value">
              <div class="ops-plugins-tags">
                <code class="ops-plugins-tag">Usage reporting: {provider.hasUsage ? "Yes" : "No"}</code>
                <code class="ops-plugins-tag">Model filter: {provider.hasModelFilter ? "Yes" : "No"}</code>
              </div>
            </dd>
          </div>
        </dl>
      </section>

      <section class="ops-settings-section ops-plugins-section" aria-label="Models">
        <div class="ops-settings-section-head">
          <h3 class="ops-settings-section-title">Models</h3>
          <span class="ops-settings-section-count">{provider.models.length}</span>
          <button
            type="button"
            class="ops-settings-text-btn ops-plugins-models-refresh"
            onClick={() => void refreshLiveModels(provider, defaultPlanId)}
          >
            <Icon name="replay" />Refresh eligible models
          </button>
        </div>

        {provider.models.length === 0 ? (
          <p class="ops-settings-section-empty">No catalog models declared.</p>
        ) : (
          <ul class="ops-plugins-models">
            {provider.models.map(model => (
              <li class="ops-plugins-model-row" key={model.id}>
                <div class="ops-plugins-model-ident">
                  <span class="ops-plugins-model-name">{model.name || model.id}</span>
                  {model.name && model.name !== model.id && <code class="ops-daemon-code">{model.id}</code>}
                </div>
                <div class="ops-plugins-tags">
                  {model.contextWindow > 0 && <code class="ops-plugins-tag">{Math.round(model.contextWindow / 1000)}k ctx</code>}
                  {model.maxOutputTokens > 0 && <code class="ops-plugins-tag">{Math.round(model.maxOutputTokens / 1000)}k out</code>}
                  {model.reasoning && <code class="ops-plugins-tag">Reasoning</code>}
                  {model.toolCall && <code class="ops-plugins-tag">Tool call</code>}
                </div>
              </li>
            ))}
          </ul>
        )}

        {mapSignal(liveModelsSignal, allLive => {
          const live = allLive[provider.id];
          if (!live) return null;
          if (live.loading) {
            return <p class="ops-plugins-footnote" role="status">Refreshing eligible models…</p>;
          }
          if (live.error) {
            return <p class="ops-settings-inline-error" role="alert">{live.error}</p>;
          }
          return (
            <div class="ops-plugins-live-models" role="status">
              <span class="ops-daemon-label">
                Eligible models{live.planId ? ` (${live.planId})` : ""}:
              </span>
              {live.models.length > 0 ? (
                <div class="ops-plugins-tags">
                  {live.models.map(model => <code class="ops-plugins-tag" key={model}>{model}</code>)}
                </div>
              ) : (
                <span class="ops-daemon-muted">None reported</span>
              )}
            </div>
          );
        })}
      </section>

      {mapSignal(snapshotSignal, snap => (
        <OpenCodeAuthSection
          provider={provider}
          accounts={(snap.openCodeAccounts ?? []).filter(account => account.providerId === provider.providerId)}
        />
      ))}

      <section class="ops-settings-section ops-settings-actions-section" aria-label="Plugin actions">
        {mapSignal(paneModeSignal, mode => {
          if (mode.kind === "confirmUninstall" && mode.id === provider.id) {
            return (
              <div class="ops-settings-confirm" role="region" aria-label={`Confirm uninstall ${mode.name}`}>
                <p class="ops-settings-confirm-title">Uninstall “{mode.name}”?</p>
                <p class="ops-settings-confirm-note">
                  This removes the OpenCode-compatible provider package from crabbrod.
                </p>
                <div class="ops-settings-form-actions">
                  <button
                    type="button"
                    class="ops-button"
                    onClick={() => { paneModeSignal.value = { kind: "inspect" }; }}
                  >
                    Cancel
                  </button>
                  <button
                    type="button"
                    class="ops-button ops-settings-danger"
                    disabled={busySignal}
                    onClick={() => confirmUninstall(provider.id, mode.name)}
                  >
                    <Icon name="trash" />Confirm uninstall
                  </button>
                </div>
              </div>
            );
          }

          return (
            <div class="ops-settings-action-rest">
              <div class="ops-settings-primary-row">
                <div class="ops-settings-value-copy">
                  <span class="ops-settings-section-title">Plugin state</span>
                  <span class="ops-settings-value-note">
                    {provider.enabled
                      ? "Active and available for gateway routing and authorization."
                      : "Disabled. Enable to authorize accounts or route requests."}
                  </span>
                </div>
                <button
                  type="button"
                  class="ops-button ops-button-primary"
                  disabled={busySignal}
                  onClick={() => void toggleOpenCodeEnabled(provider)}
                >
                  <Icon name="switch" />{provider.enabled ? "Disable" : "Enable"}
                </button>
              </div>
              <div class="ops-settings-danger-row">
                <button
                  type="button"
                  class="ops-settings-delete-trigger"
                  disabled={busySignal}
                  onClick={() => {
                    paneModeSignal.value = {
                      kind: "confirmUninstall",
                      id: provider.id,
                      name: provider.displayName || provider.id,
                    };
                  }}
                >
                  <Icon name="trash" />Uninstall plugin…
                </button>
              </div>
            </div>
          );
        })}
      </section>
    </div>
  );
}

const rightPaneKey = derived(() => {
  const mode = paneModeSignal.value;
  if (mode.kind === "install") return "install";
  return selectedKeySignal.value ?? "empty";
});

export function PluginsView() {
  return (
    <div class="ops-plugins" data-mobile-pane={mobilePaneSignal}>
      <div class="ops-settings-shell">
        <div class="ops-settings-list-pane">
          <header class="ops-settings-head">
            <div class="ops-settings-title-row">
              <h1 class="ops-settings-title">Plugins</h1>
              {mapSignal(countLabel, label => label ? <span class="ops-settings-count">{label}</span> : null)}
            </div>
            <div class="ops-settings-head-actions">
              <button
                type="button"
                class="ops-settings-text-btn ops-settings-refresh"
                disabled={busySignal}
                aria-label="Refresh plugins"
                title="Refresh"
                onClick={() => void refreshPlugins()}
              >
                <Icon name="replay" />
              </button>
              {mapSignal(openCodeInstallAvailable, available => (
                <button
                  type="button"
                  class="ops-settings-text-btn ops-settings-add-btn"
                  disabled={derived(() => busySignal.value || !available)}
                  aria-pressed={derived(() => (paneModeSignal.value.kind === "install" ? "true" : "false"))}
                  title={available ? "Install OpenCode-compatible plugin" : "OpenCode compatibility is unavailable on this daemon"}
                  onClick={() => {
                    if (paneModeSignal.value.kind === "install") {
                      resetInstallForm();
                      paneModeSignal.value = { kind: "inspect" };
                    } else {
                      return openInstallPane();
                    }
                  }}
                >
                  Install
                </button>
              ))}
            </div>
          </header>

          {mapSignal(snapshotSignal, snap => {
            if (!loadedSignal.value) return null;
            if (snap.openCodeStatus === "unavailable") {
              return (
                <Callout className="ops-plugins-notice">
                  <CalloutTitle>OpenCode compatibility unavailable</CalloutTitle>
                  <CalloutBody>
                    {snap.openCodeError || "This daemon does not expose OpenCode-compatible plugins."}
                    {" "}Crabbro native plugins remain available.
                  </CalloutBody>
                </Callout>
              );
            }
            if (snap.openCodeStatus === "error" && snap.openCodeError) {
              return <p class="ops-settings-feedback ops-error" role="alert">{snap.openCodeError}</p>;
            }
            return null;
          })}

          {mapSignal(snapshotSignal, snap =>
            loadedSignal.value && !snap.nativeAvailable && snap.nativeError ? (
              <p class="ops-settings-feedback ops-error" role="alert">{snap.nativeError}</p>
            ) : null,
          )}

          {mapSignal(interfaceFilterSignal, currentFilter => (
            <div class="ops-rules-filters ops-plugins-filters" role="group" aria-label="Plugin interface filter">
              {([
                ["all", "All"],
                ["native", "Crabbro Native"],
                ["opencode", "OpenCode-compatible"],
              ] as const).map(([value, label]) => (
                <button
                  type="button"
                  class="ops-rules-filter ops-plugins-filter"
                  aria-pressed={currentFilter === value ? "true" : "false"}
                  onClick={() => { interfaceFilterSignal.value = value; }}
                >
                  {label}
                </button>
              ))}
            </div>
          ))}

          <div class="ops-settings-search">
            <svg
              class="ico ops-settings-search-ico"
              viewBox="0 0 24 24"
              fill="none"
              stroke="currentColor"
              stroke-width="2"
              stroke-linecap="round"
              stroke-linejoin="round"
              aria-hidden="true"
              focusable="false"
            >
              <circle cx="11" cy="11" r="7" />
              <path d="m20 20-3.5-3.5" />
            </svg>
            <input
              type="search"
              class="ops-settings-search-input"
              aria-label="Filter plugins"
              placeholder="Filter by name, source, or package…"
              autocomplete="off"
              spellcheck={false}
              value={searchQuerySignal}
              onInput={(event: Event) => {
                searchQuerySignal.value = (event.target as HTMLInputElement).value;
              }}
            />
            {mapSignal(searchQuerySignal, query =>
              query ? (
                <button
                  type="button"
                  class="ops-settings-search-clear"
                  aria-label="Clear filter"
                  onClick={() => {
                    searchQuerySignal.value = "";
                    focusLater(".ops-plugins .ops-settings-search-input");
                  }}
                >
                  ×
                </button>
              ) : null,
            )}
          </div>

          {mapSignal(feedbackSignal, fb =>
            fb && !fb.inline ? (
              <p class={fb.error ? "ops-settings-feedback ops-error" : "ops-settings-feedback"} role="status">
                {fb.message}
              </p>
            ) : null,
          )}

          {mapSignal(unifiedItems, all => mapSignal(interfaceFilterSignal, filter => mapSignal(searchQuerySignal, query => {
            if (!loadedSignal.value && all.length === 0) {
              return <p class="ops-settings-empty">Loading plugins…</p>;
            }
            if (all.length === 0) {
              return <p class="ops-settings-empty">No plugins reported.</p>;
            }
            const visible = filterUnifiedPlugins(all, filter, query);
            if (visible.length === 0) {
              return (
                <div class="ops-settings-empty ops-settings-no-match">
                  <span>No plugins match the current filter.</span>
                  <button
                    type="button"
                    class="ops-settings-text-btn"
                    onClick={() => {
                      interfaceFilterSignal.value = "all";
                      searchQuerySignal.value = "";
                    }}
                  >
                    Clear filters
                  </button>
                </div>
              );
            }
            return (
              <ul class="ops-settings-list ops-plugins-list" aria-label="Installed plugins">
                {visible.map(item => {
                  const isSelected = derived(
                    () => paneModeSignal.value.kind !== "install" && selectedKeySignal.value === item.key,
                  );
                  return (
                    <li class="ops-settings-item" key={item.key}>
                      <button
                        type="button"
                        class={derived(() => isSelected.value ? "ops-plugins-row is-selected" : "ops-plugins-row")}
                        data-plugin-key={item.key}
                        data-interface={item.interfaceKind}
                        aria-pressed={derived(() => (isSelected.value ? "true" : "false"))}
                        onClick={() => selectPlugin(item.key)}
                      >
                        <span class="ops-plugins-row-head">
                          <span class="ops-plugins-row-ico" aria-hidden="true">
                            <Icon name={item.interfaceKind === "native" ? "layers" : "globe"} />
                          </span>
                          <span class="ops-plugins-row-name" title={item.displayName}>{item.displayName}</span>
                          <DimensionPill
                            kind={item.enabled ? "enabled" : "disabled"}
                            label={item.enabled ? "Enabled" : "Disabled"}
                          />
                        </span>
                        <span class="ops-plugins-row-dims">
                          <DimensionPill kind={item.interfaceKind} label={item.interfaceLabel} />
                          <span class="ops-plugins-row-meta">{item.sourceInfo.label}</span>
                          <span class="ops-plugins-row-sep" aria-hidden="true">·</span>
                          <span class="ops-plugins-row-meta">{item.trustLabel}</span>
                        </span>
                      </button>
                    </li>
                  );
                })}
              </ul>
            );
          })))}
        </div>

        <div class="ops-settings-detail-pane">
          {mapSignal(rightPaneKey, key => {
            if (key === "install") {
              return <InstallOpenCodePane />;
            }
            return mapSignal(selectedItem, item => {
              if (!item) {
                return (
                  <div class="ops-settings-detail-empty">
                    <span class="ops-settings-detail-empty-ico" aria-hidden="true">
                      <Icon name="layers" />
                    </span>
                    <p>Select a plugin to inspect its interface, source, trust status, and access permissions.</p>
                  </div>
                );
              }
              return item.interfaceKind === "native"
                ? <NativePluginInspector item={item} />
                : <OpenCodePluginInspector item={item} />;
            });
          })}
        </div>
      </div>
    </div>
  );
}
