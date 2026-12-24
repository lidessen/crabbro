import { mapSignal, signal } from "meowjsx/signal";
import { deleteSecret, listSecrets, saveSecret, type SecretSummary } from "../bridge";
import { emptyAnswer, type Freshness } from "../gateway-contract";
import { activeView } from "../navigation";
import { Icon } from "./workbench-icons";
import "./operations.css";

type Editor =
  | { kind: "add" }
  | { kind: "update"; name: string; confirmDelete?: boolean };

interface SettingsState {
  records: SecretSummary[];
  freshness: Freshness;
  editor?: Editor;
  pending?: "save" | "delete" | "refresh";
  message?: string;
  error?: boolean;
}

const state = signal<SettingsState>({ records: [], freshness: "unknown" });
const searchQuery = signal("");
let revision = 0;

const compactTimeFormatter = new Intl.DateTimeFormat(undefined, {
  month: "short",
  day: "numeric",
  year: "numeric",
  hour: "numeric",
  minute: "2-digit",
});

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
  if (state.value.editor || state.value.message || state.value.error) {
    state.value = { ...state.value, editor: undefined, message: undefined, error: false };
  }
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

async function loadCredentials() {
  const request = ++revision;
  try {
    const records = await listSecrets();
    if (request === revision) {
      const nextRecords = records ?? [];
      const editor = state.value.editor;
      const keepEditor =
        editor && (editor.kind === "add" || nextRecords.some(record => record.name === editor.name))
          ? editor
          : undefined;
      if (!keepEditor) scrubSensitiveInputs();
      state.value = {
        ...state.value,
        records: nextRecords,
        freshness: "fresh",
        pending: undefined,
        editor: keepEditor,
      };
    }
  } catch {
    if (request === revision) {
      scrubSensitiveInputs();
      const freshness = state.value.freshness === "unknown" ? "unknown" : "stale";
      state.value = { ...state.value, freshness, pending: undefined, editor: undefined };
    }
  }
}

export async function refreshSettings() {
  if (state.value.pending === "save" || state.value.pending === "delete") return;
  scrubSensitiveInputs();
  state.value = { ...state.value, pending: "refresh", editor: undefined, message: undefined, error: false };
  await loadCredentials();
}

export function setSettingsSearch(value: string) {
  searchQuery.value = value;
}

function openEditor(editor?: Editor, restoreFocus?: "add" | string) {
  if (state.value.pending) return;
  if (editor && state.value.freshness !== "fresh") return;
  scrubSensitiveInputs();
  state.value = { ...state.value, editor, message: undefined, error: false };
  if (!editor) {
    if (restoreFocus === "add") focusLater(".ops-settings-add-btn");
    else if (restoreFocus) focusRow(restoreFocus);
    return;
  }
  if (editor.kind === "add") {
    focusLater(".ops-settings-add-panel input[name='name']");
  } else if (editor.confirmDelete) {
    focusLater(".ops-settings-confirm-cancel");
  } else {
    focusLater(".ops-settings-inline-editor input[name='value']");
  }
}

function toggleRow(name: string) {
  const current = state.value.editor;
  if (current?.kind === "update" && current.name === name) {
    openEditor(undefined, name);
  } else {
    openEditor({ kind: "update", name });
  }
}

async function mutate(editor: Editor, kind: "save" | "delete", action: () => Promise<void>) {
  if (state.value.pending || state.value.editor !== editor || state.value.freshness !== "fresh") return;
  const deleting = kind === "delete";
  scrubSensitiveInputs();
  state.value = { ...state.value, editor: undefined, pending: kind, message: undefined, error: false };
  try {
    await action();
    state.value = {
      ...state.value,
      message: deleting ? "Credential deleted." : "Credential saved.",
      error: false,
    };
  } catch {
    state.value = {
      ...state.value,
      error: true,
      message: deleting ? "Could not delete credential." : "Could not save credential.",
    };
  } finally {
    await loadCredentials();
    if (typeof document !== "undefined" && (!document.activeElement || document.activeElement === document.body)) {
      if (!deleting && editor.kind === "update") focusRow(editor.name);
      else focusLater(".ops-settings-add-btn");
    }
  }
}

function splitCredentialName(name: string): { prefix: string; leaf: string } {
  const slash = name.lastIndexOf("/");
  if (slash > 0 && slash < name.length - 1) {
    return { prefix: name.slice(0, slash + 1), leaf: name.slice(slash + 1) };
  }
  return { prefix: "", leaf: name };
}

function formatCompactTime(timestamp: string): string {
  const date = new Date(timestamp);
  return Number.isFinite(date.getTime()) ? compactTimeFormatter.format(date) : "Unavailable";
}

function formatFullTime(timestamp: string): string {
  const date = new Date(timestamp);
  return Number.isFinite(date.getTime()) ? date.toLocaleString() : "Unavailable";
}

function matchesCredential(record: SecretSummary, query: string): boolean {
  const needle = query.trim().toLowerCase();
  return !needle || record.name.toLowerCase().includes(needle);
}

function filterCredentials(records: SecretSummary[], query: string): SecretSummary[] {
  const needle = query.trim().toLowerCase();
  if (!needle) return records;
  return records.filter(record => record.name.toLowerCase().includes(needle));
}

function addCredentialPanel(editor: Extract<Editor, { kind: "add" }>, errorMessage?: string) {
  return (
    <form
      class="ops-settings-panel ops-settings-add-panel"
      aria-label="Add credential"
      onKeyDown={(event: KeyboardEvent) => {
        if (event.key === "Escape") {
          event.preventDefault();
          openEditor(undefined, "add");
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
        if (state.value.editor !== editor || state.value.pending) return;
        if (!name || !value || state.value.records.some(record => record.name === name)) {
          const message = !name || !value
            ? "Enter a credential name and value."
            : "This name already exists. Select it below to replace its value.";
          state.value = { ...state.value, message, error: true };
          focusLater(".ops-settings-add-panel input[name='name']");
          return;
        }
        return mutate(editor, "save", () => saveSecret(name, value));
      }}
    >
      <div class="ops-settings-panel-head">
        <strong class="ops-settings-panel-title">New credential</strong>
        <span class="ops-settings-panel-meta">Stored encrypted by crabbrod</span>
      </div>
      <div class="ops-settings-fields">
        <label class="ops-settings-field">
          <span>Credential name</span>
          <input
            name="name"
            type="text"
            autocomplete="off"
            spellcheck={false}
            placeholder="e.g. provider/primary"
            required
          />
        </label>
        <label class="ops-settings-field">
          <span>Secret value</span>
          <input
            name="value"
            type="password"
            autocomplete="new-password"
            placeholder="Paste API key or token"
            required
          />
        </label>
      </div>
      {errorMessage && <p class="ops-settings-inline-error" role="alert">{errorMessage}</p>}
      <div class="ops-settings-editor-bar">
        <div class="ops-settings-editor-actions">
          <button type="button" class="ops-button" onClick={() => openEditor(undefined, "add")}>Cancel</button>
          <button type="submit" class="ops-button ops-button-primary">
            <Icon name="save" />Save
          </button>
        </div>
      </div>
    </form>
  );
}

function inlineRowEditor(
  record: SecretSummary,
  editor: Extract<Editor, { kind: "update" }>,
  errorMessage?: string,
) {
  const fullUpdated = formatFullTime(record.updatedAt);

  if (editor.confirmDelete) {
    return (
      <div
        class="ops-settings-panel ops-settings-inline-editor ops-settings-confirm"
        role="region"
        aria-label={`Confirm delete ${record.name}`}
        onKeyDown={(event: KeyboardEvent) => {
          if (event.key === "Escape") {
            event.preventDefault();
            openEditor({ kind: "update", name: record.name });
          }
        }}
      >
        <div class="ops-settings-confirm-copy">
          <strong class="ops-settings-panel-title">Delete “{record.name}”?</strong>
          <p class="ops-settings-confirm-note">
            This permanently removes the stored value from crabbrod.
          </p>
        </div>
        <div class="ops-settings-editor-bar">
          <div class="ops-settings-editor-actions">
            <button
              type="button"
              class="ops-button ops-settings-confirm-cancel"
              onClick={() => openEditor({ kind: "update", name: record.name })}
            >
              Cancel
            </button>
            <button
              type="button"
              class="ops-button ops-settings-danger"
              onClick={() => mutate(editor, "delete", () => deleteSecret(record.name))}
            >
              <Icon name="trash" />Confirm delete
            </button>
          </div>
        </div>
      </div>
    );
  }

  return (
    <form
      class="ops-settings-panel ops-settings-inline-editor"
      aria-label={`Update ${record.name}`}
      onKeyDown={(event: KeyboardEvent) => {
        if (event.key === "Escape") {
          event.preventDefault();
          openEditor(undefined, record.name);
        }
      }}
      onSubmit={(event: SubmitEvent) => {
        event.preventDefault();
        if (!(event.currentTarget instanceof HTMLFormElement)) return;
        const form = event.currentTarget;
        const fields = new FormData(form);
        const value = String(fields.get("value") ?? "");
        form.reset();
        if (state.value.editor !== editor || state.value.pending) return;
        if (!value) {
          state.value = { ...state.value, message: "Enter a new credential value.", error: true };
          focusLater(".ops-settings-inline-editor input[name='value']");
          return;
        }
        return mutate(editor, "save", () => saveSecret(record.name, value));
      }}
    >
      <div class="ops-settings-panel-head">
        <code class="ops-settings-target" title={record.name}>{record.name}</code>
        <span class="ops-settings-panel-meta">Updated {fullUpdated}</span>
      </div>
      <label class="ops-settings-field">
        <span>New value</span>
        <input
          name="value"
          type="password"
          autocomplete="new-password"
          placeholder="Enter replacement secret"
          required
        />
      </label>
      {errorMessage && <p class="ops-settings-inline-error" role="alert">{errorMessage}</p>}
      <div class="ops-settings-editor-bar">
        <button
          type="button"
          class="ops-settings-delete-trigger"
          onClick={() => openEditor({ kind: "update", name: record.name, confirmDelete: true })}
        >
          <Icon name="trash" />Delete…
        </button>
        <div class="ops-settings-editor-actions">
          <button type="button" class="ops-button" onClick={() => openEditor(undefined, record.name)}>Cancel</button>
          <button type="submit" class="ops-button ops-button-primary">
            <Icon name="save" />Save
          </button>
        </div>
      </div>
    </form>
  );
}

export function SettingsView() {
  return (
    <section class="ops-page ops-settings" aria-label="Settings">
      <div class="ops-settings-sheet">
        {mapSignal(state, ({ records, freshness, pending, editor, message, error }) => {
          const disabled = freshness !== "fresh" || !!pending;
          const inlineError = editor && error ? message : undefined;
          const statusText = !inlineError
            ? message || (pending === "save" ? "Saving…" : pending === "delete" ? "Deleting…" : pending ? "Refreshing…" : "")
            : "";

          return (
            <>
              <header class="ops-settings-head">
                <div class="ops-settings-heading">
                  <div class="ops-settings-title-row">
                    <h1 class="ops-settings-title">Credentials</h1>
                    {mapSignal(searchQuery, query => {
                      if (freshness === "unknown" && records.length === 0) return null;
                      const filteredCount = filterCredentials(records, query).length;
                      const label = query.trim()
                        ? `${filteredCount} of ${records.length}`
                        : String(records.length);
                      return <span class="ops-settings-count">{label}</span>;
                    })}
                  </div>
                  <p class="ops-settings-note">
                    Stored by crabbrod · Secret values are never displayed.
                  </p>
                </div>
                <div class="ops-settings-head-actions">
                  <button
                    type="button"
                    class="ops-button ops-settings-refresh"
                    disabled={!!pending}
                    onClick={() => refreshSettings()}
                  >
                    <Icon name="replay" />Refresh
                  </button>
                  <button
                    type="button"
                    class="ops-button ops-button-primary ops-settings-add-btn"
                    disabled={disabled}
                    aria-expanded={editor?.kind === "add" ? "true" : "false"}
                    onClick={() => openEditor(editor?.kind === "add" ? undefined : { kind: "add" }, "add")}
                  >
                    Add credential
                  </button>
                </div>
              </header>

              {records.length > 0 && (
                <div class="ops-settings-toolbar">
                  <div class="ops-settings-search">
                    <svg class="ico ops-settings-search-ico" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true" focusable="false">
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
                </div>
              )}

              {freshness === "stale" && (
                <p class="ops-settings-feedback ops-error" role="alert">
                  Refresh failed. Showing the last successful list.
                </p>
              )}

              <div role="status" class={error && !inlineError ? "ops-settings-feedback ops-error" : "ops-settings-feedback"}>
                {statusText}
              </div>

              {editor?.kind === "add" && addCredentialPanel(editor, inlineError)}

              {records.length === 0 ? (
                !pending && (
                  <p class="ops-settings-empty">
                    {freshness === "unknown"
                      ? "Credentials are unavailable until crabbrod answers."
                      : emptyAnswer("Credentials", freshness)}
                  </p>
                )
              ) : (
                <>
                  <ul
                    class="ops-settings-list"
                    aria-label="Stored credentials"
                    hidden={mapSignal(searchQuery, query => filterCredentials(records, query).length === 0)}
                  >
                    {records.map(record => {
                      const isExpanded = editor?.kind === "update" && editor.name === record.name;
                      const { prefix, leaf } = splitCredentialName(record.name);
                      const compactTime = formatCompactTime(record.updatedAt);
                      const fullTime = formatFullTime(record.updatedAt);
                      return (
                        <li
                          class={isExpanded ? "ops-settings-item is-expanded" : "ops-settings-item"}
                          hidden={mapSignal(searchQuery, query => !matchesCredential(record, query))}
                        >
                          <button
                            type="button"
                            class="ops-settings-row"
                            data-credential={record.name}
                            disabled={disabled}
                            aria-expanded={isExpanded ? "true" : "false"}
                            onClick={() => toggleRow(record.name)}
                          >
                            <span class="ops-settings-name" title={record.name}>
                              {prefix && <span class="ops-settings-prefix">{prefix}</span>}
                              <span class="ops-settings-leaf">{leaf}</span>
                            </span>
                            <span class="ops-settings-updated" title={fullTime}>{compactTime}</span>
                            <Icon name="chevron-right" class="ops-settings-chevron" />
                          </button>
                          {isExpanded && editor?.kind === "update" && inlineRowEditor(record, editor, inlineError)}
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
                          class="ops-button"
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
              )}
            </>
          );
        })}
      </div>
    </section>
  );
}
