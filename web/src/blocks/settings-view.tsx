import { derived, mapSignal, signal } from "meowjsx/signal";
import {
  deleteSecret,
  listSecrets,
  saveSecret,
  type SecretGatewayPlan,
  type SecretSummary,
} from "../bridge";
import { emptyAnswer, type Freshness, type PlanView } from "../gateway-contract";
import { activeView, selectSettingsSection, settingsSection } from "../navigation";
import { PlanIcon, resolvePlanProvider, type PlanProviderId } from "./gateway/plan-icon";
import { resolvePlanDisplayName } from "./gateway/usage-model";
import { PluginsView, refreshPlugins } from "./plugins-view";
import { Icon } from "./workbench-icons";
import "./operations.css";

type PaneMode =
  | { kind: "inspect" }
  | { kind: "replace"; name: string }
  | { kind: "confirmDelete"; name: string }
  | { kind: "add" };

interface Feedback {
  message: string;
  error: boolean;
  inline?: boolean;
}

const CREDENTIAL_NAME_RE = /^[a-z0-9][a-z0-9._-]{0,63}$/;

const ROLE_LABELS: Record<SecretGatewayPlan["role"], string> = {
  apiKey: "API key",
  quotaApiKey: "Quota API key",
  session: "Session",
  hostId: "Host ID",
};

const shortDateSameYear = new Intl.DateTimeFormat(undefined, {
  month: "short",
  day: "numeric",
});

const shortDateWithYear = new Intl.DateTimeFormat(undefined, {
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

const recordsSignal = signal<SecretSummary[]>([]);
const freshnessSignal = signal<Freshness>("unknown");
const pendingSignal = signal<"save" | "delete" | "refresh" | undefined>(undefined);
const feedbackSignal = signal<Feedback | undefined>(undefined);
const searchQuery = signal("");
const selectedName = signal<string | undefined>(undefined);
const paneMode = signal<PaneMode>({ kind: "inspect" });
const mobilePane = signal<"list" | "detail">("list");

let revision = 0;

const writesDisabled = derived(
  () => freshnessSignal.value !== "fresh" || pendingSignal.value !== undefined,
);

const refreshDisabled = derived(
  () => pendingSignal.value !== undefined,
);

const hasRecords = derived(() => recordsSignal.value.length > 0);

const selectedRecord = derived(() => {
  const name = selectedName.value;
  if (!name) return undefined;
  return recordsSignal.value.find(record => record.name === name);
});

const countLabel = derived(() => {
  const records = recordsSignal.value;
  if (freshnessSignal.value === "unknown" && records.length === 0) return "";
  const query = searchQuery.value.trim();
  if (!query) return String(records.length);
  return `${filterCredentials(records, query).length} of ${records.length}`;
});

const emptyListMessage = derived(() => {
  if (pendingSignal.value === "refresh") return "";
  const freshness = freshnessSignal.value;
  return freshness === "unknown"
    ? "Credentials are unavailable until crabbrod answers."
    : emptyAnswer("Credentials", freshness);
});

const statusBanner = derived(() => {
  const feedback = feedbackSignal.value;
  if (feedback && !feedback.inline) {
    return { text: feedback.message, error: feedback.error };
  }
  const pending = pendingSignal.value;
  if (pending === "save") return { text: "Saving…", error: false };
  if (pending === "delete") return { text: "Deleting…", error: false };
  if (pending === "refresh") return { text: "Refreshing…", error: false };
  return { text: "", error: false };
});

const inlineError = derived(() => {
  const feedback = feedbackSignal.value;
  return feedback?.inline && feedback.error ? feedback.message : "";
});

export function isValidCredentialName(name: string): boolean {
  return CREDENTIAL_NAME_RE.test(name) && !name.includes("..");
}

function normalizeSecretPlanProvider(provider: string | undefined): string {
  return typeof provider === "string" ? provider.trim() : "";
}

export function resolveSecretPlanProvider(ref: SecretGatewayPlan): PlanProviderId | null {
  const explicitProvider = normalizeSecretPlanProvider(ref.provider);
  if (!explicitProvider) return null;
  return resolvePlanProvider({
    plan: { id: ref.id, provider: explicitProvider, endpoints: [] },
  });
}

export function resolveCredentialProvider(record: SecretSummary): PlanProviderId | null {
  const plans = record.gatewayPlans;
  if (!Array.isArray(plans) || plans.length === 0) return null;
  let agreed: PlanProviderId | null = null;
  for (const ref of plans) {
    const provider = resolveSecretPlanProvider(ref);
    if (!provider) return null;
    if (agreed === null) agreed = provider;
    else if (agreed !== provider) return null;
  }
  return agreed;
}

function scrubSensitiveInputs() {
  if (typeof document === "undefined") return;
  for (const input of document.querySelectorAll<HTMLInputElement>(".ops-settings input[type='password']")) {
    input.value = "";
  }
  for (const form of document.querySelectorAll<HTMLFormElement>(".ops-settings form")) {
    form.reset();
  }
}

export function clearSettingsTransientState() {
  scrubSensitiveInputs();
  if (searchQuery.value) searchQuery.value = "";
  if (paneMode.value.kind !== "inspect") paneMode.value = { kind: "inspect" };
  if (feedbackSignal.value) feedbackSignal.value = undefined;
  if (mobilePane.value !== "list") mobilePane.value = "list";
}

activeView.subscribe(view => {
  if (view !== "settings") {
    clearSettingsTransientState();
  }
});

if (typeof window !== "undefined") {
  window.addEventListener("pagehide", clearSettingsTransientState);
  window.addEventListener("beforeunload", scrubSensitiveInputs);
}

function focusLater(selector: string) {
  if (typeof document === "undefined") return;
  queueMicrotask(() => {
    const target = document.querySelector<HTMLElement>(selector);
    target?.focus();
  });
}

function focusRow(name: string) {
  if (typeof document === "undefined") return;
  queueMicrotask(() => {
    for (const button of document.querySelectorAll<HTMLButtonElement>(".ops-settings-row")) {
      if (button.dataset.credential === name) {
        button.focus();
        break;
      }
    }
  });
}

function formatListDate(timestamp: string): string {
  const date = new Date(timestamp);
  if (!Number.isFinite(date.getTime())) return "Unavailable";
  const sameYear = date.getFullYear() === new Date().getFullYear();
  return sameYear ? shortDateSameYear.format(date) : shortDateWithYear.format(date);
}

function formatDetailTime(timestamp: string): string {
  const date = new Date(timestamp);
  return Number.isFinite(date.getTime()) ? detailTimeFormatter.format(date) : "Unavailable";
}

function formatFullTime(timestamp: string): string {
  const date = new Date(timestamp);
  return Number.isFinite(date.getTime()) ? date.toLocaleString() : "Unavailable";
}

function formatRole(role: SecretGatewayPlan["role"]): string {
  return ROLE_LABELS[role] ?? String(role);
}

function formatPlanName(ref: SecretGatewayPlan): string {
  return resolvePlanDisplayName(ref.id, {
    id: ref.id,
    provider: normalizeSecretPlanProvider(ref.provider),
  } as PlanView);
}

function matchesCredential(record: SecretSummary, query: string): boolean {
  const needle = query.trim().toLowerCase();
  if (!needle) return true;
  if (record.name.toLowerCase().includes(needle)) return true;
  if (Array.isArray(record.gatewayPlans)) {
    for (const ref of record.gatewayPlans) {
      if (ref.id.toLowerCase().includes(needle)) return true;
      if (formatPlanName(ref).toLowerCase().includes(needle)) return true;
    }
  }
  return false;
}

function filterCredentials(records: readonly SecretSummary[], query: string): SecretSummary[] {
  const needle = query.trim().toLowerCase();
  if (!needle) return [...records];
  return records.filter(record => matchesCredential(record, needle));
}

async function loadCredentials(preferredSelection?: string) {
  const request = ++revision;
  try {
    const records = await listSecrets();
    if (request !== revision) return;
    const nextRecords = records ?? [];
    recordsSignal.value = nextRecords;
    freshnessSignal.value = "fresh";
    pendingSignal.value = undefined;

    const currentMode = paneMode.value;
    if (
      (currentMode.kind === "replace" || currentMode.kind === "confirmDelete") &&
      !nextRecords.some(record => record.name === currentMode.name)
    ) {
      scrubSensitiveInputs();
      paneMode.value = { kind: "inspect" };
    }

    if (preferredSelection && nextRecords.some(record => record.name === preferredSelection)) {
      selectedName.value = preferredSelection;
    } else if (!selectedName.value || !nextRecords.some(record => record.name === selectedName.value)) {
      selectedName.value = nextRecords[0]?.name;
    }
  } catch {
    if (request !== revision) return;
    const nextFreshness = freshnessSignal.value === "unknown" ? "unknown" : "stale";
    freshnessSignal.value = nextFreshness;
    pendingSignal.value = undefined;
  }
}

export async function refreshSettings() {
  if (pendingSignal.value === "save" || pendingSignal.value === "delete") return;
  pendingSignal.value = "refresh";
  if (feedbackSignal.value && !feedbackSignal.value.inline) {
    feedbackSignal.value = undefined;
  }
  await loadCredentials();
}

export function setSettingsSearch(value: string) {
  searchQuery.value = value;
}

function selectCredential(name: string, opts?: { focus?: boolean }) {
  const mode = paneMode.value;
  const switching = selectedName.value !== name || mode.kind === "add";
  if (switching) {
    scrubSensitiveInputs();
    paneMode.value = { kind: "inspect" };
    feedbackSignal.value = undefined;
  }
  selectedName.value = name;
  mobilePane.value = "detail";
  if (opts?.focus) focusRow(name);
}

function enterMode(next: PaneMode, restoreFocus?: "add" | "replace" | "delete" | string) {
  if (pendingSignal.value) return;
  if (next.kind !== "inspect" && freshnessSignal.value !== "fresh") return;
  scrubSensitiveInputs();
  paneMode.value = next;
  feedbackSignal.value = undefined;
  if (next.kind === "add") {
    mobilePane.value = "detail";
    focusLater(".ops-settings-add-form input[name='name']");
    return;
  }
  if (next.kind === "replace") {
    focusLater(".ops-settings-replace-form input[name='value']");
    return;
  }
  if (next.kind === "confirmDelete") {
    focusLater(".ops-settings-confirm-cancel");
    return;
  }
  if (restoreFocus === "add") focusLater(".ops-settings-add-btn");
  else if (restoreFocus === "replace") focusLater(".ops-settings-replace-btn");
  else if (restoreFocus === "delete") focusLater(".ops-settings-delete-trigger");
  else if (restoreFocus) focusRow(restoreFocus);
}

function returnToList() {
  scrubSensitiveInputs();
  if (paneMode.value.kind !== "inspect") {
    paneMode.value = { kind: "inspect" };
  }
  feedbackSignal.value = undefined;
  mobilePane.value = "list";
  const current = selectedName.value;
  if (current) focusRow(current);
  else focusLater(".ops-settings-add-btn");
}

async function mutate(
  expectedMode: PaneMode,
  kind: "save" | "delete",
  action: () => Promise<void>,
  targetName?: string,
) {
  if (pendingSignal.value || paneMode.value !== expectedMode || freshnessSignal.value !== "fresh") return;
  const deleting = kind === "delete";
  scrubSensitiveInputs();
  paneMode.value = { kind: "inspect" };
  pendingSignal.value = kind;
  feedbackSignal.value = undefined;
  try {
    await action();
    feedbackSignal.value = {
      message: deleting ? "Credential deleted." : "Credential saved.",
      error: false,
    };
  } catch {
    feedbackSignal.value = {
      message: deleting ? "Could not delete credential." : "Could not save credential.",
      error: true,
    };
  } finally {
    await loadCredentials(deleting ? undefined : targetName);
    if (deleting && recordsSignal.value.length === 0) {
      mobilePane.value = "list";
    }
    if (typeof document !== "undefined" && (!document.activeElement || document.activeElement === document.body)) {
      if (!deleting && targetName) focusRow(targetName);
      else focusLater(".ops-settings-add-btn");
    }
  }
}

function handleListKeyDown(currentName: string, event: KeyboardEvent) {
  if (
    event.key !== "ArrowDown" &&
    event.key !== "ArrowUp" &&
    event.key !== "Home" &&
    event.key !== "End"
  ) {
    return;
  }
  const visible = filterCredentials(recordsSignal.value, searchQuery.value);
  if (visible.length === 0) return;
  const index = visible.findIndex(item => item.name === currentName);
  if (index === -1) return;

  let nextIndex = index;
  if (event.key === "ArrowDown") nextIndex = Math.min(visible.length - 1, index + 1);
  else if (event.key === "ArrowUp") nextIndex = Math.max(0, index - 1);
  else if (event.key === "Home") nextIndex = 0;
  else if (event.key === "End") nextIndex = visible.length - 1;

  if (nextIndex !== index) {
    event.preventDefault();
    selectCredential(visible[nextIndex].name, { focus: true });
  }
}

function CredentialGlyph({ record, size, className }: { record: SecretSummary; size: number; className?: string }) {
  const provider = resolveCredentialProvider(record);
  if (provider && record.gatewayPlans?.[0]) {
    const first = record.gatewayPlans[0];
    return (
      <PlanIcon
        plan={{ id: first.id, provider }}
        size={size}
        className={className ? `ops-settings-brand-ico ${className}` : "ops-settings-brand-ico"}
      />
    );
  }
  return (
    <span
      class={className ? `ops-settings-lock-ico ${className}` : "ops-settings-lock-ico"}
      style={{ width: `${size}px`, height: `${size}px` }}
      aria-hidden="true"
    >
      <Icon name="lock" />
    </span>
  );
}

function GatewayPlansSection({ record }: { record: SecretSummary }) {
  const plans = record.gatewayPlans;
  const knownList = Array.isArray(plans);

  return (
    <section class="ops-settings-section" aria-label="Gateway plans">
      <div class="ops-settings-section-head">
        <h3 class="ops-settings-section-title">Gateway plans</h3>
        {knownList && plans.length > 0 && (
          <span class="ops-settings-section-count">{plans.length}</span>
        )}
      </div>
      {!knownList ? (
        <p class="ops-settings-section-empty">
          Plan references are unavailable for this credential.
        </p>
      ) : plans.length === 0 ? (
        <p class="ops-settings-section-empty">
          No Gateway plans reference this credential.
        </p>
      ) : (
        <ul class="ops-settings-plans">
          {plans.map((ref, idx) => {
            const label = formatPlanName(ref);
            const roleLabel = formatRole(ref.role);
            return (
              <li class="ops-settings-plan-row" key={`${ref.id}:${ref.role}:${idx}`}>
                <PlanIcon
                  plan={{ id: ref.id, provider: normalizeSecretPlanProvider(ref.provider) }}
                  size={16}
                  className="ops-settings-plan-ico"
                />
                <span class="ops-settings-plan-name" title={ref.id}>{label}</span>
                <span class="ops-settings-plan-role">{roleLabel}</span>
              </li>
            );
          })}
        </ul>
      )}
    </section>
  );
}

function AddCredentialView(mode: Extract<PaneMode, { kind: "add" }>) {
  return (
    <div class="ops-settings-inspector ops-settings-add-view">
      <button type="button" class="ops-settings-back" onClick={returnToList}>
        <Icon name="chevron-right" class="ops-settings-back-ico" />
        <span>Credentials</span>
      </button>

      <header class="ops-settings-detail-head">
        <div class="ops-settings-hero-mark is-neutral" aria-hidden="true">
          <Icon name="lock" />
        </div>
        <div class="ops-settings-detail-ident">
          <h2 class="ops-settings-detail-title">New credential</h2>
          <p class="ops-settings-detail-meta">Stored locally. You can replace this value later.</p>
        </div>
      </header>

      <form
        class="ops-settings-form ops-settings-add-form"
        aria-label="Add credential"
        onKeyDown={(event: KeyboardEvent) => {
          if (event.key === "Escape") {
            event.preventDefault();
            enterMode({ kind: "inspect" }, "add");
          }
        }}
        onSubmit={(event: SubmitEvent) => {
          event.preventDefault();
          if (!(event.currentTarget instanceof HTMLFormElement)) return;
          const form = event.currentTarget;
          const fields = new FormData(form);
          const name = String(fields.get("name") ?? "").trim();
          const value = String(fields.get("value") ?? "");
          form.reset();
          if (paneMode.value !== mode || pendingSignal.value || freshnessSignal.value !== "fresh") return;

          if (!name) {
            feedbackSignal.value = { message: "Enter a credential name.", error: true, inline: true };
            focusLater(".ops-settings-add-form input[name='name']");
            return;
          }
          if (!isValidCredentialName(name)) {
            feedbackSignal.value = {
              message: "Use 1–64 lowercase letters, digits, '.', '_', or '-' starting with a letter or digit (no '..' or '/').",
              error: true,
              inline: true,
            };
            focusLater(".ops-settings-add-form input[name='name']");
            return;
          }
          if (recordsSignal.value.some(record => record.name === name)) {
            feedbackSignal.value = {
              message: "This credential already exists. Select it from the list to replace its value.",
              error: true,
              inline: true,
            };
            focusLater(".ops-settings-add-form input[name='name']");
            return;
          }
          if (!value.trim()) {
            feedbackSignal.value = { message: "Enter a secret value.", error: true, inline: true };
            focusLater(".ops-settings-add-form input[name='value']");
            return;
          }
          return mutate(mode, "save", () => saveSecret(name, value), name);
        }}
      >
        <label class="ops-settings-field">
          <span class="ops-settings-field-label">Credential name</span>
          <input
            name="name"
            type="text"
            autocomplete="off"
            spellcheck={false}
            placeholder="e.g. anthropic-work"
            required
          />
          <span class="ops-settings-field-hint">
            Lowercase letters, digits, <code>.</code>, <code>_</code>, or <code>-</code> (max 64 chars).
          </span>
        </label>
        <label class="ops-settings-field">
          <span class="ops-settings-field-label">Secret value</span>
          <input
            name="value"
            type="password"
            autocomplete="new-password"
            placeholder="Paste API key or token"
            required
          />
        </label>
        {mapSignal(inlineError, msg =>
          msg ? <p class="ops-settings-inline-error" role="alert">{msg}</p> : null,
        )}
        <div class="ops-settings-form-actions">
          <button
            type="button"
            class="ops-button"
            onClick={() => enterMode({ kind: "inspect" }, "add")}
          >
            Cancel
          </button>
          <button
            type="submit"
            class="ops-button ops-button-primary"
            disabled={writesDisabled}
          >
            <Icon name="save" />Save
          </button>
        </div>
      </form>
    </div>
  );
}

function CredentialWriteSection({ name }: { name: string }) {
  return (
    <section class="ops-settings-section ops-settings-actions-section" aria-label="Credential actions">
      {mapSignal(paneMode, mode => {
        if (mode.kind === "replace" && mode.name === name) {
          return (
            <form
              class="ops-settings-form ops-settings-replace-form"
              aria-label={`Replace value for ${name}`}
              onKeyDown={(event: KeyboardEvent) => {
                if (event.key === "Escape") {
                  event.preventDefault();
                  enterMode({ kind: "inspect" }, "replace");
                }
              }}
              onSubmit={(event: SubmitEvent) => {
                event.preventDefault();
                if (!(event.currentTarget instanceof HTMLFormElement)) return;
                const form = event.currentTarget;
                const fields = new FormData(form);
                const value = String(fields.get("value") ?? "");
                form.reset();
                if (paneMode.value !== mode || pendingSignal.value || freshnessSignal.value !== "fresh") return;
                if (!value.trim()) {
                  feedbackSignal.value = {
                    message: "Enter a replacement secret value.",
                    error: true,
                    inline: true,
                  };
                  focusLater(".ops-settings-replace-form input[name='value']");
                  return;
                }
                return mutate(mode, "save", () => saveSecret(name, value), name);
              }}
            >
              <label class="ops-settings-field">
                <span class="ops-settings-field-label">New secret value</span>
                <input
                  name="value"
                  type="password"
                  autocomplete="new-password"
                  placeholder="Enter replacement secret"
                  required
                />
              </label>
              {mapSignal(inlineError, msg =>
                msg ? <p class="ops-settings-inline-error" role="alert">{msg}</p> : null,
              )}
              <div class="ops-settings-form-actions">
                <button
                  type="button"
                  class="ops-button"
                  onClick={() => enterMode({ kind: "inspect" }, "replace")}
                >
                  Cancel
                </button>
                <button
                  type="submit"
                  class="ops-button ops-button-primary"
                  disabled={writesDisabled}
                >
                  <Icon name="save" />Save
                </button>
              </div>
            </form>
          );
        }

        if (mode.kind === "confirmDelete" && mode.name === name) {
          return (
            <div
              class="ops-settings-confirm"
              role="region"
              aria-label={`Confirm delete ${name}`}
              onKeyDown={(event: KeyboardEvent) => {
                if (event.key === "Escape") {
                  event.preventDefault();
                  enterMode({ kind: "inspect" }, "delete");
                }
              }}
            >
              <p class="ops-settings-confirm-title">Delete “{name}”?</p>
              <p class="ops-settings-confirm-note">
                This permanently removes the stored value from crabbrod.
              </p>
              {mapSignal(selectedRecord, record => {
                const plans = record?.gatewayPlans;
                if (Array.isArray(plans) && plans.length > 0) {
                  return (
                    <div class="ops-settings-confirm-impact">
                      <span class="ops-settings-confirm-impact-label">Affected Gateway plans</span>
                      <ul class="ops-settings-confirm-plans">
                        {plans.map((ref, idx) => (
                          <li key={`${ref.id}:${ref.role}:${idx}`}>
                            <span>{formatPlanName(ref)}</span>
                            <span class="ops-settings-confirm-role">{formatRole(ref.role)}</span>
                          </li>
                        ))}
                      </ul>
                    </div>
                  );
                }
                if (Array.isArray(plans) && plans.length === 0) {
                  return (
                    <p class="ops-settings-confirm-impact-note">
                      No Gateway plans reference this credential.
                    </p>
                  );
                }
                return (
                  <p class="ops-settings-confirm-impact-note">
                    Gateway plan impact is unknown.
                  </p>
                );
              })}
              <div class="ops-settings-form-actions">
                <button
                  type="button"
                  class="ops-button ops-settings-confirm-cancel"
                  onClick={() => enterMode({ kind: "inspect" }, "delete")}
                >
                  Cancel
                </button>
                <button
                  type="button"
                  class="ops-button ops-settings-danger"
                  disabled={writesDisabled}
                  onClick={() => mutate(mode, "delete", () => deleteSecret(name))}
                >
                  <Icon name="trash" />Confirm delete
                </button>
              </div>
            </div>
          );
        }

        return (
          <div class="ops-settings-action-rest">
            <div class="ops-settings-primary-row">
              <div class="ops-settings-value-copy">
                <span class="ops-settings-section-title">Secret value</span>
                <span class="ops-settings-value-note">
                  The current value is hidden. You can replace it here.
                </span>
              </div>
              <button
                type="button"
                class="ops-button ops-button-primary ops-settings-replace-btn"
                disabled={writesDisabled}
                onClick={() => enterMode({ kind: "replace", name })}
              >
                Replace value
              </button>
            </div>
            <div class="ops-settings-danger-row">
              <button
                type="button"
                class="ops-settings-delete-trigger"
                disabled={writesDisabled}
                onClick={() => enterMode({ kind: "confirmDelete", name })}
              >
                <Icon name="trash" />Delete credential…
              </button>
            </div>
          </div>
        );
      })}
    </section>
  );
}

function CredentialInspector({ name }: { name: string }) {
  return (
    <div class="ops-settings-inspector">
      <button type="button" class="ops-settings-back" onClick={returnToList}>
        <Icon name="chevron-right" class="ops-settings-back-ico" />
        <span>Credentials</span>
      </button>

      {mapSignal(selectedRecord, record => {
        if (!record || record.name !== name) return null;
        const provider = resolveCredentialProvider(record);
        const detailTime = formatDetailTime(record.updatedAt);
        const fullTime = formatFullTime(record.updatedAt);
        return (
          <>
            <header class="ops-settings-detail-head">
              <div
                class={provider ? "ops-settings-hero-mark is-brand" : "ops-settings-hero-mark is-neutral"}
                aria-hidden="true"
              >
                <CredentialGlyph record={record} size={32} />
              </div>
              <div class="ops-settings-detail-ident">
                <h2 class="ops-settings-detail-title" title={record.name}>{record.name}</h2>
                <p class="ops-settings-detail-meta" title={fullTime}>
                  Updated {detailTime}
                </p>
              </div>
            </header>

            <GatewayPlansSection record={record} />
          </>
        );
      })}

      <CredentialWriteSection name={name} />
    </div>
  );
}

const rightPaneKey = derived(() => {
  const mode = paneMode.value;
  if (mode.kind === "add") return "add";
  const name = selectedName.value;
  if (name) return `credential:${name}`;
  return "empty";
});

function SettingsSubnav() {
  return (
    <div class="ops-settings-subnav" role="navigation" aria-label="Settings sections">
      {mapSignal(settingsSection, section => (
        <div class="ops-rules-filters ops-settings-tabs">
          <a
            href="#settings"
            class="ops-rules-filter ops-settings-tab"
            aria-current={section === "credentials" ? "page" : undefined}
            onClick={(event: MouseEvent) => {
              event.preventDefault();
              selectSettingsSection("credentials");
              void refreshSettings();
            }}
          >
            Credentials
          </a>
          <a
            href="#settings/plugins"
            class="ops-rules-filter ops-settings-tab"
            aria-current={section === "plugins" ? "page" : undefined}
            onClick={(event: MouseEvent) => {
              event.preventDefault();
              selectSettingsSection("plugins");
              void refreshPlugins();
            }}
          >
            Plugins
          </a>
        </div>
      ))}
    </div>
  );
}

export function SettingsView() {
  return (
    <section
      class="ops-page ops-settings"
      aria-label="Settings"
      data-mobile-pane={mobilePane}
    >
      <SettingsSubnav />
      {mapSignal(settingsSection, section => section === "plugins" ? <PluginsView /> : (
      <div class="ops-settings-shell">
        <div class="ops-settings-list-pane">
          <header class="ops-settings-head">
            <div class="ops-settings-title-row">
              <h1 class="ops-settings-title">Credentials</h1>
              {mapSignal(countLabel, label =>
                label ? <span class="ops-settings-count">{label}</span> : null,
              )}
            </div>
            <div class="ops-settings-head-actions">
              <button
                type="button"
                class="ops-settings-text-btn ops-settings-refresh"
                disabled={refreshDisabled}
                aria-label="Refresh credentials"
                title="Refresh"
                onClick={() => refreshSettings()}
              >
                <Icon name="replay" />
              </button>
              <button
                type="button"
                class="ops-settings-text-btn ops-settings-add-btn"
                disabled={writesDisabled}
                aria-pressed={derived(() => (paneMode.value.kind === "add" ? "true" : "false"))}
                onClick={() =>
                  enterMode(
                    paneMode.value.kind === "add" ? { kind: "inspect" } : { kind: "add" },
                    "add",
                  )
                }
              >
                Add
              </button>
            </div>
          </header>

          <div
            class="ops-settings-search"
            hidden={derived(() => !hasRecords.value)}
          >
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
              aria-label="Filter credentials"
              placeholder="Filter credentials…"
              autocomplete="off"
              spellcheck={false}
              value={searchQuery}
              onInput={(event: Event) => {
                searchQuery.value = (event.target as HTMLInputElement).value;
              }}
              onKeyDown={(event: KeyboardEvent) => {
                if (event.key === "Escape" && searchQuery.value) {
                  event.preventDefault();
                  searchQuery.value = "";
                } else if (event.key === "ArrowDown") {
                  const visible = filterCredentials(recordsSignal.value, searchQuery.value);
                  if (visible.length > 0) {
                    event.preventDefault();
                    selectCredential(visible[0].name, { focus: true });
                  }
                }
              }}
            />
            {mapSignal(searchQuery, query =>
              query ? (
                <button
                  type="button"
                  class="ops-settings-search-clear"
                  aria-label="Clear filter"
                  onClick={() => {
                    searchQuery.value = "";
                    focusLater(".ops-settings-search-input");
                  }}
                >
                  ×
                </button>
              ) : null,
            )}
          </div>

          {mapSignal(freshnessSignal, freshness =>
            freshness === "stale" ? (
              <p class="ops-settings-feedback ops-error" role="alert">
                Refresh failed. Showing the last successful list.
              </p>
            ) : null,
          )}

          {mapSignal(statusBanner, banner => (
            <div
              role="status"
              class={banner.error ? "ops-settings-feedback ops-error" : "ops-settings-feedback"}
            >
              {banner.text}
            </div>
          ))}

          {mapSignal(recordsSignal, records => {
            if (records.length === 0) {
              return mapSignal(emptyListMessage, msg =>
                msg ? <p class="ops-settings-empty">{msg}</p> : null,
              );
            }

            return (
              <>
                <ul
                  class="ops-settings-list"
                  aria-label="Stored credentials"
                  hidden={derived(() => filterCredentials(records, searchQuery.value).length === 0)}
                >
                  {records.map(record => {
                    const listDate = formatListDate(record.updatedAt);
                    const fullTime = formatFullTime(record.updatedAt);
                    const isSelected = derived(
                      () => paneMode.value.kind !== "add" && selectedName.value === record.name,
                    );
                    return (
                      <li
                        key={record.name}
                        class="ops-settings-item"
                        hidden={derived(() => !matchesCredential(record, searchQuery.value))}
                      >
                        <button
                          type="button"
                          class={derived(() =>
                            isSelected.value ? "ops-settings-row is-selected" : "ops-settings-row",
                          )}
                          data-credential={record.name}
                          aria-pressed={derived(() => (isSelected.value ? "true" : "false"))}
                          onClick={() => selectCredential(record.name)}
                          onKeyDown={(event: KeyboardEvent) => handleListKeyDown(record.name, event)}
                        >
                          <CredentialGlyph record={record} size={15} className="ops-settings-row-ico" />
                          <span class="ops-settings-name" title={record.name}>{record.name}</span>
                          <span class="ops-settings-updated" title={fullTime}>{listDate}</span>
                        </button>
                      </li>
                    );
                  })}
                </ul>
                {mapSignal(searchQuery, query =>
                  filterCredentials(records, query).length === 0 ? (
                    <div class="ops-settings-empty ops-settings-no-match">
                      <span>No credentials match “{query.trim()}”.</span>
                      <button
                        type="button"
                        class="ops-settings-text-btn"
                        onClick={() => {
                          searchQuery.value = "";
                          focusLater(".ops-settings-search-input");
                        }}
                      >
                        Clear filter
                      </button>
                    </div>
                  ) : null,
                )}
              </>
            );
          })}
        </div>

        <div class="ops-settings-detail-pane">
          {mapSignal(rightPaneKey, key => {
            if (key === "add" && paneMode.value.kind === "add") {
              return AddCredentialView(paneMode.value);
            }
            if (key.startsWith("credential:")) {
              return <CredentialInspector name={key.slice("credential:".length)} />;
            }
            return mapSignal(freshnessSignal, freshness => (
              <div class="ops-settings-detail-empty">
                <span class="ops-settings-detail-empty-ico" aria-hidden="true">
                  <Icon name="lock" />
                </span>
                <p>
                  {freshness === "unknown"
                    ? "Connect to crabbrod to inspect stored credentials."
                    : "Select a credential to inspect its Gateway plan references, or add a new one."}
                </p>
              </div>
            ));
          })}
        </div>
      </div>
      ))}
    </section>
  );
}
