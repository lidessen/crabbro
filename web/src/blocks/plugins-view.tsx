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
  type UnifiedPluginRecord,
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

export interface PluginTrustInfo {
  readonly status: string;
  readonly label: string;
  readonly detail: string;
  readonly explicitTrustRequired: boolean;
  readonly trusted: boolean;
  readonly trustedAt?: string;
}

export interface PluginAccessInfo {
  readonly summary: string;
  readonly permissions: readonly string[];
  readonly accountAccess: string;
  readonly requestContentAccess: string;
  readonly networkAccess: string;
}

export type UnifiedPluginItem =
  | {
      readonly key: string;
      readonly interfaceKind: "native";
      readonly interfaceLabel: "Crabbro native";
      readonly displayName: string;
      readonly subtitle: string;
      readonly version: string;
      readonly sourceInfo: PluginSourceInfo;
      readonly trustInfo: PluginTrustInfo;
      readonly accessInfo: PluginAccessInfo;
      readonly enabled: boolean;
      readonly raw: NativePlugin;
    }
  | {
      readonly key: string;
      readonly interfaceKind: "opencode";
      readonly interfaceLabel: "OpenCode compatible";
      readonly displayName: string;
      readonly subtitle: string;
      readonly version: string;
      readonly sourceInfo: PluginSourceInfo;
      readonly trustInfo: PluginTrustInfo;
      readonly accessInfo: PluginAccessInfo;
      readonly enabled: boolean;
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

function normalizeSourceKind(rawKind: string | undefined): PluginSourceKind {
  switch ((rawKind ?? "").trim().toLowerCase()) {
    case "builtin":
    case "built-in":
      return "builtin";
    case "local":
      return "local";
    case "github":
      return "github";
    case "url":
      return "url";
    case "npm":
      return "npm";
    default:
      return "unknown";
  }
}

function nativeAccessInfo(plugin: NativePlugin): PluginAccessInfo {
  const permissions = plugin.permissions?.filter(Boolean) ?? [];
  const norm = permissions.map(p => p.trim().toLowerCase());
  const hasSecrets = norm.includes("secrets:read");
  const hasHistory = norm.includes("history:read");
  const hasQuotaFetch = norm.includes("quota:fetch");
  const hasNativeAddon = norm.includes("native");
  const netDecls = permissions.filter(p => {
    const lower = p.trim().toLowerCase();
    return lower === "net" || lower.startsWith("net:");
  });
  const networkParts: string[] = [];
  if (hasQuotaFetch) {
    networkParts.push("SSRF-validated Go-brokered quota HTTP fetches (quota:fetch)");
  }
  if (netDecls.length > 0) {
    networkParts.push(`manifest declaration only (${netDecls.join(", ")}); broker denies net.fetch`);
  }
  let networkAccess = networkParts.length > 0
    ? networkParts.join("; ")
    : "Direct outbound network blocked by plugin broker";
  let requestContentAccess = hasHistory
    ? "Declared history:read permission (can read captured history)."
    : permissions.length > 0
      ? `Scoped to declared permissions: ${permissions.join(", ")}.`
      : "No request or response content permissions declared.";
  if (hasNativeAddon) {
    const nativeNote = "native addon executes outside the JS worker sandbox (process isolation)";
    requestContentAccess = `${requestContentAccess}; ${nativeNote}`;
    networkAccess = `${networkAccess}; ${nativeNote}`;
  }
  return {
    summary: nativeAccessSummary(plugin),
    permissions,
    accountAccess: hasSecrets
      ? "Declared secrets:read permission (scoped via broker)."
      : "No account or secret access declared in manifest.",
    requestContentAccess,
    networkAccess,
  };
}

function openCodeAccessInfo(): PluginAccessInfo {
  return {
    summary: "Bound plan OAuth credentials (runs as Crabbro's OS user), routed request content, and direct outbound network access",
    permissions: ["account:bound-plan-secret", "requests:routed-plan-content", "network:direct-outbound"],
    accountAccess: "Crabbro supplies only the bound plan's OAuth credentials (1 plan = 1 account) via a scoped local callback and does not write external configs; however, the dedicated Bun subprocess runs as Crabbro's OS user, so trusted provider code can also access files readable by that OS user",
    requestContentAccess: "Full prompts, tool calls, and model responses for requests routed to plans using this provider",
    networkAccess: "Arbitrary direct outbound network connections from its dedicated trusted Bun subprocess (OAuth, usage, and upstream model traffic)",
  };
}

function minimalNativeFallback(record: UnifiedPluginRecord): NativePlugin {
  return {
    id: record.id,
    name: record.name,
    version: record.version,
    path: record.source?.raw ?? "",
    entry: "",
    api: "",
    enabled: Boolean(record.enabled),
    priority: 0,
    failureMode: "",
    isolation: "",
    permissions: record.access?.permissions ? [...record.access.permissions] : [],
    activation: [],
    digest: "",
  };
}

function minimalOpenCodeFallback(record: UnifiedPluginRecord): OpenCodeProvider {
  return {
    id: record.id,
    packageName: record.source?.raw || record.id,
    version: record.version,
    source: record.source?.raw ?? "",
    trusted: Boolean(record.trust?.trusted),
    enabled: Boolean(record.enabled),
    providerId: record.subtitle || record.id,
    displayName: record.name || record.id,
    baseUrl: "",
    models: [],
    authMethods: [],
    hasUsage: false,
    hasModelFilter: false,
    installedAt: "",
    trustedAt: record.trust?.trustedAt ?? "",
  };
}

function buildItemFromUnifiedRecord(
  record: UnifiedPluginRecord,
  nativeById: ReadonlyMap<string, NativePlugin>,
  openCodeById: ReadonlyMap<string, OpenCodeProvider>,
): UnifiedPluginItem {
  const sourceInfo: PluginSourceInfo = {
    raw: record.source?.raw ?? "",
    kind: normalizeSourceKind(record.source?.kind),
    label: record.source?.label?.trim() || "Unspecified",
  };
  const trustInfo: PluginTrustInfo = {
    status: record.trust?.status ?? "",
    label: record.trust?.label?.trim() || (record.trust?.explicitTrustRequired ? "Explicit trust required" : "Not declared"),
    detail: record.trust?.detail?.trim() || "",
    explicitTrustRequired: Boolean(record.trust?.explicitTrustRequired),
    trusted: Boolean(record.trust?.trusted),
    trustedAt: record.trust?.trustedAt || undefined,
  };
  const perms = (record.access?.permissions ?? []).filter(Boolean);
  const accessInfo: PluginAccessInfo = {
    summary: record.access?.summary?.trim() || (perms.length > 0 ? perms.join(", ") : "No declared permissions"),
    permissions: perms,
    accountAccess: record.access?.accountAccess?.trim() || "Not reported",
    requestContentAccess: record.access?.requestContentAccess?.trim() || "Not reported",
    networkAccess: record.access?.networkAccess?.trim() || "Not reported",
  };
  const displayName = record.name?.trim() || record.id;
  const version = record.version || "Unspecified";

  if (record.interface === "opencode") {
    const raw = record.openCode ?? openCodeById.get(record.id) ?? minimalOpenCodeFallback(record);
    return {
      key: record.key || `opencode:${record.id}`,
      interfaceKind: "opencode",
      interfaceLabel: "OpenCode compatible",
      displayName,
      subtitle: record.subtitle || raw.providerId || raw.packageName || record.id,
      version,
      sourceInfo,
      trustInfo,
      accessInfo,
      enabled: Boolean(record.enabled),
      raw,
    };
  }
  const raw = record.native ?? nativeById.get(record.id) ?? minimalNativeFallback(record);
  return {
    key: record.key || `native:${record.id}`,
    interfaceKind: "native",
    interfaceLabel: "Crabbro native",
    displayName,
    subtitle: record.subtitle || (raw.api ? `API ${raw.api}` : record.id),
    version,
    sourceInfo,
    trustInfo,
    accessInfo,
    enabled: Boolean(record.enabled),
    raw,
  };
}

export function buildUnifiedPlugins(
  nativePlugins: readonly NativePlugin[] | null | undefined,
  openCodeProviders: readonly OpenCodeProvider[] | null | undefined,
  unifiedRecords?: readonly UnifiedPluginRecord[] | null,
): UnifiedPluginItem[] {
  if (unifiedRecords && unifiedRecords.length > 0) {
    const nativeById = new Map((nativePlugins ?? []).map(p => [p.id, p]));
    const openCodeById = new Map((openCodeProviders ?? []).map(p => [p.id, p]));
    return unifiedRecords
      .map(record => buildItemFromUnifiedRecord(record, nativeById, openCodeById))
      .sort((a, b) => a.displayName.localeCompare(b.displayName) || a.key.localeCompare(b.key));
  }

  const items: UnifiedPluginItem[] = [];
  for (const plugin of nativePlugins ?? []) {
    const sourceInfo = classifyPluginSource(plugin.path ?? "");
    const displayName = plugin.name?.trim() || plugin.id;
    const isolation = plugin.isolation?.trim() ?? "";
    const hasNativeAddon = (plugin.permissions ?? []).some(p => p.trim().toLowerCase() === "native");
    items.push({
      key: `native:${plugin.id}`,
      interfaceKind: "native",
      interfaceLabel: "Crabbro native",
      displayName,
      subtitle: plugin.api ? `API ${plugin.api}` : plugin.id,
      version: plugin.version || "Unspecified",
      sourceInfo,
      trustInfo: {
        status: hasNativeAddon ? "native-addon" : isolation ? "isolated" : "undeclared",
        label: hasNativeAddon
          ? "Native addon (outside JS worker sandbox)"
          : isolation
            ? `Isolated (${isolation})`
            : "Not declared",
        detail: hasNativeAddon
          ? "native permission declared: native addons execute outside the JS worker sandbox (process isolation)"
          : plugin.failureMode
            ? `Failure mode: ${plugin.failureMode}`
            : isolation
              ? "Isolation declared in plugin manifest"
              : "No isolation policy declared in manifest",
        explicitTrustRequired: false,
        trusted: Boolean(isolation) && !hasNativeAddon,
      },
      accessInfo: nativeAccessInfo(plugin),
      enabled: Boolean(plugin.enabled),
      raw: plugin,
    });
  }
  for (const provider of openCodeProviders ?? []) {
    const sourceInfo = classifyPluginSource(provider.source || provider.packageName || "");
    const displayName = provider.displayName?.trim() || provider.packageName?.trim() || provider.id;
    items.push({
      key: `opencode:${provider.id}`,
      interfaceKind: "opencode",
      interfaceLabel: "OpenCode compatible",
      displayName,
      subtitle: provider.providerId || provider.packageName || provider.id,
      version: provider.version || "Unspecified",
      sourceInfo,
      trustInfo: {
        status: provider.trusted ? "trusted" : "untrusted",
        label: provider.trusted ? "Trusted" : "Not trusted",
        detail: provider.trusted
          ? provider.trustedAt ? `Trusted ${formatDate(provider.trustedAt)}` : "Explicitly trusted"
          : "Explicit trust required before running",
        explicitTrustRequired: true,
        trusted: Boolean(provider.trusted),
        trustedAt: provider.trustedAt || undefined,
      },
      accessInfo: openCodeAccessInfo(),
      enabled: Boolean(provider.enabled),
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
    const base = `${item.displayName} ${item.version} ${item.interfaceLabel} ${item.sourceInfo.label} ${item.trustInfo.label} ${item.accessInfo.summary}`;
    const haystack = item.interfaceKind === "native"
      ? `${base} ${item.raw.id} ${item.raw.path} ${item.raw.api}`
      : `${base} ${item.raw.id} ${item.raw.providerId} ${item.raw.packageName} ${item.raw.source}`;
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
  buildUnifiedPlugins(
    snapshotSignal.value.nativePlugins,
    snapshotSignal.value.openCodeProviders,
    snapshotSignal.value.unifiedItems,
  ),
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
      unifiedItems: next.unifiedItems ?? undefined,
      openCodeAvailable: Boolean(next.openCodeAvailable),
      openCodeStatus: next.openCodeStatus ?? "unavailable",
      openCodeError: next.openCodeError,
      openCodeProviders: next.openCodeProviders ?? [],
      accountsAvailable: Boolean(next.accountsAvailable),
      accountsError: next.accountsError,
      openCodeAccounts: next.openCodeAccounts ?? [],
    };
    loadedSignal.value = true;

    const all = buildUnifiedPlugins(
      snapshotSignal.value.nativePlugins,
      snapshotSignal.value.openCodeProviders,
      snapshotSignal.value.unifiedItems,
    );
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
      message: errorMessage(err, "Could not install OpenCode compatible plugin."),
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

function RiskDisclosureNotice({
  context,
  scope,
  isFirstAuth = true,
}: {
  context: "install" | "auth";
  scope: "install" | "auth";
  isFirstAuth?: boolean;
}) {
  const title = context === "install"
    ? "Security & access notice before installing"
    : isFirstAuth
      ? "Security & access notice before first authorization"
      : "Security & access notice before re-authorizing";
  const lead = context === "install"
    ? "OpenCode compatible plugins execute in a dedicated trusted Bun host outside Crabbro's native manifest sandbox. Trusting and installing this plugin grants it:"
    : isFirstAuth
      ? "Authorizing this OpenCode compatible plugin for the first time binds your provider account to a dedicated trusted Bun host, granting it:"
      : "Re-authorizing refreshes credentials for this bound plan on the dedicated trusted Bun host. This OpenCode compatible plugin continues to have:";
  return (
    <div
      class="ops-plugins-risk"
      role="note"
      data-risk-disclosure={scope}
      data-auth-kind={context === "auth" ? (isFirstAuth ? "first" : "reauth") : undefined}
    >
      <div class="ops-plugins-risk-head">
        <Icon name="shield" />
        <strong>{title}</strong>
      </div>
      <p class="ops-plugins-risk-lead">{lead}</p>
      <ul class="ops-plugins-risk-list">
        <li>
          <strong>Account &amp; credentials:</strong> Crabbro supplies only the bound plan&apos;s OAuth credentials (1 plan = 1 account) via a scoped local callback and does not write external configs; however, the dedicated Bun subprocess runs as Crabbro&apos;s OS user, so trusted provider code can also access files readable by that OS user.
        </li>
        <li>
          <strong>Request &amp; response content:</strong> sees full prompts, tool calls, and model responses for requests routed to plans using this provider.
        </li>
        <li>
          <strong>Outbound network:</strong> can make arbitrary direct outbound network connections from its dedicated trusted Bun subprocess (OAuth, usage, and upstream model traffic).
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
          <h2 class="ops-settings-detail-title ops-plugins-title-sans">Install OpenCode compatible plugin</h2>
          <p class="ops-settings-detail-meta">
            Add an OpenCode v1 provider package by npm spec, local path, or GitHub URL.
          </p>
        </div>
      </header>

      <dl class="ops-plugins-dimensions" aria-label="Install plugin classification">
        <div>
          <dt>Interface</dt>
          <dd><DimensionPill kind="opencode" label="OpenCode compatible" /></dd>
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
        <div>
          <dt>Access</dt>
          <dd>Account credentials, request/response content &amp; outbound network</dd>
        </div>
      </dl>

      <RiskDisclosureNotice context="install" scope="install" />

      <form
        class="ops-settings-form ops-plugins-install-form"
        aria-label="Install OpenCode compatible plugin"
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
            Source indicates where the package comes from and is separate from its OpenCode compatible interface.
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
            I trust this plugin source and understand Crabbro supplies only the bound plan&apos;s OAuth credentials (1 plan = 1 account) without writing external configs, but the dedicated Bun subprocess runs as Crabbro&apos;s OS user (so trusted code can access files readable by that OS user), sees full prompts/tool calls/model responses for routed plans, and can make arbitrary direct outbound network connections.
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
  const permissions = item.accessInfo.permissions;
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
            <DimensionPill kind="native" label="Crabbro native" />
            <DimensionPill kind="source" label={item.sourceInfo.label} />
            <DimensionPill kind={item.trustInfo.trusted ? "trusted" : "untrusted"} label={item.trustInfo.label} />
            <DimensionPill kind={item.enabled ? "enabled" : "disabled"} label={item.enabled ? "Enabled" : "Disabled"} />
          </div>
        </div>
      </header>

      <section class="ops-settings-section ops-plugins-section" aria-label="Interface">
        <div class="ops-settings-section-head">
          <h3 class="ops-settings-section-title">Interface</h3>
        </div>
        <dl class="ops-daemon-facts">
          <div class="ops-daemon-row">
            <dt class="ops-daemon-label">Interface</dt>
            <dd class="ops-daemon-value">Crabbro native{plugin.api ? ` · ${plugin.api}` : ""}</dd>
          </div>
          <div class="ops-daemon-row">
            <dt class="ops-daemon-label">Plugin ID</dt>
            <dd class="ops-daemon-value"><code class="ops-daemon-code">{plugin.id}</code></dd>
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

      <section class="ops-settings-section ops-plugins-section" aria-label="Source">
        <div class="ops-settings-section-head">
          <h3 class="ops-settings-section-title">Source</h3>
        </div>
        <dl class="ops-daemon-facts">
          <div class="ops-daemon-row">
            <dt class="ops-daemon-label">Source kind</dt>
            <dd class="ops-daemon-value">{item.sourceInfo.label}</dd>
          </div>
          <div class="ops-daemon-row">
            <dt class="ops-daemon-label">Origin</dt>
            <dd class="ops-daemon-value">
              {item.sourceInfo.raw
                ? <code class="ops-daemon-code">{item.sourceInfo.raw}</code>
                : <span class="ops-daemon-muted">Unspecified</span>}
            </dd>
          </div>
        </dl>
      </section>

      <section class="ops-settings-section ops-plugins-section" aria-label="Trust">
        <div class="ops-settings-section-head">
          <h3 class="ops-settings-section-title">Trust</h3>
        </div>
        <dl class="ops-daemon-facts">
          <div class="ops-daemon-row">
            <dt class="ops-daemon-label">Trust status</dt>
            <dd class="ops-daemon-value">
              <DimensionPill kind={item.trustInfo.trusted ? "trusted" : "untrusted"} label={item.trustInfo.label} />
            </dd>
          </div>
          {item.trustInfo.detail && (
            <div class="ops-daemon-row">
              <dt class="ops-daemon-label">Detail</dt>
              <dd class="ops-daemon-value">{item.trustInfo.detail}</dd>
            </div>
          )}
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
        </dl>
      </section>

      <section class="ops-settings-section ops-plugins-section" aria-label="Permissions and access">
        <div class="ops-settings-section-head">
          <h3 class="ops-settings-section-title">Permissions &amp; access</h3>
        </div>
        <dl class="ops-daemon-facts">
          <div class="ops-daemon-row">
            <dt class="ops-daemon-label">Account access</dt>
            <dd class="ops-daemon-value">{item.accessInfo.accountAccess}</dd>
          </div>
          <div class="ops-daemon-row">
            <dt class="ops-daemon-label">Request content access</dt>
            <dd class="ops-daemon-value">{item.accessInfo.requestContentAccess}</dd>
          </div>
          <div class="ops-daemon-row">
            <dt class="ops-daemon-label">Outbound network</dt>
            <dd class="ops-daemon-value">{item.accessInfo.networkAccess}</dd>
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

function OpenCodeAuthSection({
  item,
  accounts,
}: {
  item: Extract<UnifiedPluginItem, { interfaceKind: "opencode" }>;
  accounts: readonly OpenCodeAccountStatus[];
}) {
  const provider = item.raw;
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

          {(() => {
            let latestAuthFlow: AuthFlowState | undefined;
            const authPanelKey = derived(() => {
              const flow = authFlowSignal.value;
              latestAuthFlow = flow;
              if (!flow || flow.providerId !== provider.id) return "idle";
              if (flow.stage === "disclosure") return `disclosure:${flow.methodIndex}`;
              if (flow.stage === "pending") return `pending:${flow.sessionId}:${flow.method}`;
              return `completed:${flow.result.planId ?? ""}:${flow.result.accountId ?? ""}`;
            });

            return derived(() => {
              const key = authPanelKey.value;
              const active = latestAuthFlow && latestAuthFlow.providerId === provider.id
                ? latestAuthFlow
                : undefined;

              if (key.startsWith("disclosure:") && active?.stage === "disclosure") {
                const selectedMethod = methods.find(method => method.index === active.methodIndex) ?? methods[0];
                const isFirstAuthSig = derived(() => {
                  const cur = authFlowSignal.value;
                  const trimmedPlan = cur?.stage === "disclosure" ? cur.planId.trim() : "";
                  const hasExistingCredential = trimmedPlan
                    ? accounts.some(account => account.planId === trimmedPlan && (account.signedIn || Boolean(account.credentialRef)))
                    : accounts.some(account => account.signedIn || Boolean(account.credentialRef));
                  return !hasExistingCredential;
                });
                const planIdSig = derived(() => {
                  const cur = authFlowSignal.value;
                  return cur?.stage === "disclosure" ? cur.planId : "";
                });
                const riskConfirmedSig = derived(() => {
                  const cur = authFlowSignal.value;
                  return cur?.stage === "disclosure" ? cur.riskConfirmed : false;
                });
                const startingSig = derived(() => {
                  const cur = authFlowSignal.value;
                  return cur?.stage === "disclosure" ? Boolean(cur.starting) : false;
                });
                return (
                  <div class="ops-plugins-auth-panel" role="region" aria-label="Authorization risk disclosure">
                    <p class="ops-plugins-auth-summary">
                      Method: <strong>{selectedMethod?.label || `Method #${active.methodIndex}`}</strong>
                      {" · "}Interface: <strong>{item.interfaceLabel}</strong>
                      {" · "}Source: <strong>{item.sourceInfo.label}</strong>
                      {" · "}Trust: <strong>{item.trustInfo.label}</strong>
                    </p>
                    {derived(() => <RiskDisclosureNotice context="auth" scope="auth" isFirstAuth={isFirstAuthSig.value} />)}
                    <label class="ops-settings-field">
                      <span class="ops-settings-field-label">Plan ID (optional)</span>
                      <input
                        name="authPlanId"
                        type="text"
                        autocomplete="off"
                        spellcheck={false}
                        placeholder={`e.g. ${provider.providerId || "provider"}-work`}
                        value={planIdSig}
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
                        checked={riskConfirmedSig}
                        onChange={(event: Event) => {
                          const checked = (event.target as HTMLInputElement).checked;
                          const cur = authFlowSignal.value;
                          if (cur?.stage === "disclosure" && cur.providerId === provider.id) {
                            authFlowSignal.value = { ...cur, riskConfirmed: checked };
                          }
                        }}
                      />
                      <span>
                        I understand Crabbro supplies only the bound plan&apos;s OAuth credentials (1 plan = 1 account) without writing external configs, but the dedicated Bun subprocess runs as Crabbro&apos;s OS user (so trusted code can access files readable by that OS user), sees full prompts/tool calls/model responses for routed plans, and can make arbitrary direct outbound network connections.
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
                        disabled={derived(() => busySignal.value || !riskConfirmedSig.value || startingSig.value)}
                        onClick={() => startAuthorizedFlow(provider)}
                      >
                        {derived(() => (startingSig.value ? "Starting…" : "Start authorization"))}
                      </button>
                    </div>
                  </div>
                );
              }

              if (key.startsWith("pending:") && active?.stage === "pending") {
                const safeUrl = safeExternalAuthURL(active.url);
                const codeInputSig = derived(() => {
                  const cur = authFlowSignal.value;
                  return cur?.stage === "pending" && cur.sessionId === active.sessionId ? cur.codeInput : "";
                });
                const waitingSig = derived(() => {
                  const cur = authFlowSignal.value;
                  return cur?.stage === "pending" && cur.sessionId === active.sessionId ? cur.waiting : false;
                });
                const cancellingSig = derived(() => {
                  const cur = authFlowSignal.value;
                  return cur?.stage === "pending" && cur.sessionId === active.sessionId ? Boolean(cur.cancelling) : false;
                });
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
                          const cur = authFlowSignal.value;
                          const latestPlan = cur?.stage === "pending" ? cur.planId : active.planId;
                          const latestCode = cur?.stage === "pending" ? cur.codeInput : active.codeInput;
                          return runCompleteAuth(provider, active.sessionId, latestPlan, latestCode);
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
                            value={codeInputSig}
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
                            disabled={cancellingSig}
                            onClick={() => cancelActiveAuth(provider)}
                          >
                            {derived(() => (cancellingSig.value ? "Cancelling…" : "Cancel authorization"))}
                          </button>
                          <button
                            type="submit"
                            class="ops-button ops-button-primary"
                            disabled={derived(() => waitingSig.value || cancellingSig.value)}
                          >
                            {derived(() => (waitingSig.value ? "Completing…" : "Complete authorization"))}
                          </button>
                        </div>
                      </form>
                    ) : (
                      <>
                        <p class="ops-plugins-waiting" role="status">
                          {derived(() => (
                            cancellingSig.value
                              ? "Cancelling authorization…"
                              : waitingSig.value
                                ? "Waiting for browser callback…"
                                : "Browser authorization paused."
                          ))}
                        </p>
                        {mapSignal(feedbackSignal, fb =>
                          fb?.inline && fb.error ? <p class="ops-settings-inline-error" role="alert">{fb.message}</p> : null,
                        )}
                        <div class="ops-settings-form-actions">
                          <button
                            type="button"
                            class="ops-button"
                            disabled={cancellingSig}
                            onClick={() => cancelActiveAuth(provider)}
                          >
                            {derived(() => (cancellingSig.value ? "Cancelling…" : "Cancel authorization"))}
                          </button>
                          {derived(() => (!waitingSig.value && !cancellingSig.value ? (
                            <button
                              type="button"
                              class="ops-button ops-button-primary"
                              onClick={() => runCompleteAuth(provider, active.sessionId, active.planId, undefined)}
                            >
                              Retry waiting
                            </button>
                          ) : null))}
                        </div>
                      </>
                    )}
                  </div>
                );
              }

              if (key.startsWith("completed:") && active?.stage === "completed") {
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
            });
          })()}
        </div>
      )}
    </section>
  );
}

function OpenCodePluginInspector({ item }: { item: Extract<UnifiedPluginItem, { interfaceKind: "opencode" }> }) {
  const provider = item.raw;
  const accounts = accountsForProvider(provider.providerId);
  const defaultPlanId = accounts[0]?.planId ?? "";
  const permissions = item.accessInfo.permissions;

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
            <DimensionPill kind="opencode" label="OpenCode compatible" />
            <DimensionPill kind="source" label={item.sourceInfo.label} />
            <DimensionPill kind={item.trustInfo.trusted ? "trusted" : "untrusted"} label={item.trustInfo.label} />
            <DimensionPill kind={item.enabled ? "enabled" : "disabled"} label={item.enabled ? "Enabled" : "Disabled"} />
          </div>
        </div>
      </header>

      <section class="ops-settings-section ops-plugins-section" aria-label="Interface">
        <div class="ops-settings-section-head">
          <h3 class="ops-settings-section-title">Interface</h3>
        </div>
        <dl class="ops-daemon-facts">
          <div class="ops-daemon-row">
            <dt class="ops-daemon-label">Interface</dt>
            <dd class="ops-daemon-value">OpenCode compatible</dd>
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

      <section class="ops-settings-section ops-plugins-section" aria-label="Source">
        <div class="ops-settings-section-head">
          <h3 class="ops-settings-section-title">Source</h3>
        </div>
        <dl class="ops-daemon-facts">
          <div class="ops-daemon-row">
            <dt class="ops-daemon-label">Source kind</dt>
            <dd class="ops-daemon-value">{item.sourceInfo.label}</dd>
          </div>
          <div class="ops-daemon-row">
            <dt class="ops-daemon-label">Origin</dt>
            <dd class="ops-daemon-value">
              {item.sourceInfo.raw
                ? <code class="ops-daemon-code">{item.sourceInfo.raw}</code>
                : <span class="ops-daemon-muted">Unspecified</span>}
            </dd>
          </div>
        </dl>
      </section>

      <section class="ops-settings-section ops-plugins-section" aria-label="Trust">
        <div class="ops-settings-section-head">
          <h3 class="ops-settings-section-title">Trust</h3>
        </div>
        <dl class="ops-daemon-facts">
          <div class="ops-daemon-row">
            <dt class="ops-daemon-label">Trust status</dt>
            <dd class="ops-daemon-value">
              <DimensionPill kind={item.trustInfo.trusted ? "trusted" : "untrusted"} label={item.trustInfo.label} />
            </dd>
          </div>
          {item.trustInfo.detail && (
            <div class="ops-daemon-row">
              <dt class="ops-daemon-label">Detail</dt>
              <dd class="ops-daemon-value">{item.trustInfo.detail}</dd>
            </div>
          )}
          <div class="ops-daemon-row">
            <dt class="ops-daemon-label">Explicit trust required</dt>
            <dd class="ops-daemon-value">{item.trustInfo.explicitTrustRequired ? "Yes" : "No"}</dd>
          </div>
          <div class="ops-daemon-row">
            <dt class="ops-daemon-label">Trusted at</dt>
            <dd class="ops-daemon-value">{item.trustInfo.trustedAt ? formatDate(item.trustInfo.trustedAt, true) : "Not recorded"}</dd>
          </div>
        </dl>
      </section>

      <section class="ops-settings-section ops-plugins-section" aria-label="Permissions and access">
        <div class="ops-settings-section-head">
          <h3 class="ops-settings-section-title">Permissions &amp; access</h3>
        </div>
        <dl class="ops-daemon-facts">
          <div class="ops-daemon-row">
            <dt class="ops-daemon-label">Account access</dt>
            <dd class="ops-daemon-value">{item.accessInfo.accountAccess}</dd>
          </div>
          <div class="ops-daemon-row">
            <dt class="ops-daemon-label">Request content access</dt>
            <dd class="ops-daemon-value">{item.accessInfo.requestContentAccess}</dd>
          </div>
          <div class="ops-daemon-row">
            <dt class="ops-daemon-label">Outbound network</dt>
            <dd class="ops-daemon-value">{item.accessInfo.networkAccess}</dd>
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
          item={item}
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
                  This removes the OpenCode compatible provider package from crabbrod.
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
                  title={available ? "Install OpenCode compatible plugin" : "OpenCode compatibility is unavailable on this daemon"}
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
                    {snap.openCodeError || "This daemon does not expose OpenCode compatible plugins."}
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
                ["native", "Crabbro native"],
                ["opencode", "OpenCode compatible"],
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
                          <span class="ops-plugins-row-meta" data-dim="source">Source: {item.sourceInfo.label}</span>
                          <span class="ops-plugins-row-sep" aria-hidden="true">·</span>
                          <span class="ops-plugins-row-meta" data-dim="trust">Trust: {item.trustInfo.label}</span>
                        </span>
                        <span class="ops-plugins-row-dims">
                          <span class="ops-plugins-row-meta" data-dim="access">Access: {item.accessInfo.summary}</span>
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
