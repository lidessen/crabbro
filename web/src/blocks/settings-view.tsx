import { mapSignal, signal } from "meowjsx/signal";
import { deleteSecret, listSecrets, saveSecret, type SecretSummary } from "../bridge";
import { emptyAnswer, type Freshness } from "../gateway-contract";
import { Icon, ViewIcon } from "./workbench-icons";
import "./operations.css";

type Editor = { kind: "add" } | { kind: "update" | "delete"; name: string };
interface SettingsState {
  records: SecretSummary[];
  freshness: Freshness;
  editor?: Editor;
  pending?: "save" | "delete" | "refresh";
  message?: string;
  error?: boolean;
}

const state = signal<SettingsState>({ records: [], freshness: "unknown" });
let revision = 0;

async function loadCredentials() {
  const request = ++revision;
  try {
    const records = await listSecrets();
    if (request === revision) state.value = { ...state.value, records: records ?? [], freshness: "fresh", pending: undefined };
  } catch {
    if (request === revision) {
      const freshness = state.value.freshness === "unknown" ? "unknown" : "stale";
      state.value = { ...state.value, freshness, pending: undefined };
    }
  }
}

export async function refreshSettings() {
  if (state.value.pending === "save" || state.value.pending === "delete") return;
  state.value = { ...state.value, pending: "refresh", editor: undefined, message: undefined, error: false };
  await loadCredentials();
}

function edit(editor?: Editor) {
  if (state.value.pending || state.value.freshness !== "fresh") return;
  state.value = { ...state.value, editor, message: undefined, error: false };
}

async function mutate(editor: Editor, action: () => Promise<void>) {
  if (state.value.pending || state.value.editor !== editor || state.value.freshness !== "fresh") return;
  const deleting = editor.kind === "delete";
  state.value = { ...state.value, editor: undefined, pending: deleting ? "delete" : "save", message: undefined };
  try {
    await action();
    state.value = { ...state.value, message: deleting ? "Credential deleted." : "Credential saved." };
  } catch {
    state.value = { ...state.value, error: true, message: deleting ? "Could not delete credential." : "Could not save credential." };
  } finally {
    await loadCredentials();
  }
}

function credentialEditor(editor: Editor) {
  const cancel = <button class="ops-button" type="button" onClick={() => edit()}>Cancel</button>;
  if (editor.kind === "delete") {
    return <div class="ops-settings-editor">
      <strong>Delete credential “{editor.name}”?</strong>
      <div class="ops-settings-actions">{cancel}
        <button type="button" class="ops-button ops-settings-danger" onClick={() => mutate(editor, () => deleteSecret(editor.name))}>
          <Icon name="trash"/>Confirm delete
        </button>
      </div>
    </div>;
  }

  return <form class="ops-settings-editor" onSubmit={(event: SubmitEvent) => {
    event.preventDefault();
    if (!(event.currentTarget instanceof HTMLFormElement)) return;
    const form = event.currentTarget;
    const fields = new FormData(form);
    const name = editor.kind === "update" ? editor.name : String(fields.get("name") ?? "").trim();
    const value = String(fields.get("value") ?? "");
    form.reset();
    if (state.value.editor !== editor || state.value.pending) return;
    if (!name || !value || (editor.kind === "add" && state.value.records.some(record => record.name === name))) {
      const message = !name || !value ? "Enter a credential name and value." : "This name already exists. Choose Update to replace its value.";
      state.value = { ...state.value, message, error: true };
      return;
    }
    return mutate(editor, () => saveSecret(name, value));
  }}>
    {editor.kind === "add"
      ? <label>Credential name<input name="name" autocomplete="off" required/></label>
      : <strong>Update “{editor.name}”</strong>}
    <label>New API key value<input name="value" type="password" autocomplete="new-password" required/></label>
    <div class="ops-settings-actions">{cancel}
      <button type="submit" class="ops-button ops-button-primary"><Icon name="save"/>Save</button>
    </div>
  </form>;
}

function updatedAt(timestamp: string) {
  const date = new Date(timestamp);
  return Number.isFinite(date.getTime()) ? date.toLocaleString() : "Unavailable";
}

export function SettingsView() {
  return <section class="ops-page ops-settings" aria-label="Settings">
    {mapSignal(state, ({ records, freshness, pending, editor, message, error }) => {
      const disabled = freshness !== "fresh" || !!pending;
      return <>
        <header class="ops-header">
          <div class="ops-heading">
            <h1 class="ops-title"><ViewIcon view="settings"/>Stored credentials</h1>
            <p class="ops-subtitle">API keys stored securely by crabbrod. Secret values are never displayed.</p>
          </div>
          <div class="ops-actions">
            <button type="button" class="ops-button ops-button-primary" disabled={disabled || !!editor} onClick={() => edit({ kind: "add" })}>Add credential</button>
            <button type="button" class="ops-button" disabled={!!pending || !!editor} onClick={() => refreshSettings()}><Icon name="replay"/>Refresh</button>
          </div>
        </header>
        {editor && credentialEditor(editor)}
        <div role="status" class={error ? "ops-settings-status ops-error" : "ops-settings-status"}>
          {message || (pending === "save" ? "Saving…" : pending === "delete" ? "Deleting…" : pending ? "Refreshing…" : "")}
        </div>
        {freshness === "stale" && <p class="ops-message ops-error">Refresh failed. Showing the last successful result.</p>}
        {records.length === 0
          ? !pending && <p class="ops-empty">{freshness === "unknown" ? "Credentials are unavailable until crabbrod answers." : emptyAnswer("Credentials", freshness)}</p>
          : <div class="ops-table-wrap"><table class="ops-settings-table">
            <thead><tr><th>Credential name</th><th>Updated</th><th>Actions</th></tr></thead>
            <tbody>{records.map(record => <tr>
              <th scope="row">{record.name}</th>
              <td>{updatedAt(record.updatedAt)}</td>
              <td><div class="ops-settings-actions">
                <button type="button" class="ops-button" disabled={disabled || !!editor} onClick={() => edit({ kind: "update", name: record.name })}>Update</button>
                <button type="button" class="ops-button" disabled={disabled || !!editor} onClick={() => edit({ kind: "delete", name: record.name })}><Icon name="trash"/>Delete</button>
              </div></td>
            </tr>)}</tbody>
          </table></div>}
      </>;
    })}
  </section>;
}
