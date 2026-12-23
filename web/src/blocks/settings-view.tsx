import { Icon } from "./workbench-icons";
import { mapSignal, signal } from "meowjsx/signal";
import { WorkbenchPanel } from "./workbench-panel";
import { deleteSecret, listSecrets, saveSecret, type SecretSummary } from "../bridge";
import { emptyAnswer, type Freshness } from "../gateway-contract";

const stored = signal<{ records: SecretSummary[]; freshness: Freshness }>({ records: [], freshness: "unknown" });
const busy = signal(false);
const feedback = signal("");
let revision = 0;

export async function refreshSettings() {
  const request = ++revision;
  try {
    const records = await listSecrets();
    if (request === revision) stored.value = { records: records ?? [], freshness: "fresh" };
  } catch {
    if (request === revision && stored.value.freshness !== "unknown") {
      stored.value = { ...stored.value, freshness: "stale" };
    }
  }
}

async function updateCredential(action: () => Promise<void>, success: string, failure: string) {
  if (busy.value) return;
  busy.value = true;
  feedback.value = "";
  try {
    await action();
    feedback.value = success;
  } catch {
    feedback.value = failure;
  } finally {
    await refreshSettings();
    busy.value = false;
  }
}

export function SettingsView() {
  return <WorkbenchPanel title="Stored credentials">
      {mapSignal(busy, pending => <form class="credential-form" onSubmit={(event: SubmitEvent) => {
        event.preventDefault();
        if (busy.value || !(event.currentTarget instanceof HTMLFormElement)) return;
        const form = event.currentTarget;
        const fields = new FormData(form);
        const name = String(fields.get("name") ?? "").trim();
        const value = String(fields.get("value") ?? "");
        form.reset();
        if (name && value) void updateCredential(() => saveSecret(name, value), "Credential saved.", "Could not save credential.");
      }}>
        <label>Credential name <input name="name" required disabled={pending}/></label>
        <label>API key value <input name="value" type="password" autocomplete="new-password" required disabled={pending}/></label>
        <button type="submit" disabled={pending}><Icon name="save"/>Save</button>
        <button type="button" disabled={pending} onClick={() => { void refreshSettings(); }}><Icon name="replay"/>Refresh</button>
      </form>)}
      {mapSignal(feedback, message => <p role="status">{message}</p>)}
      {mapSignal(stored, ({ records, freshness }) => mapSignal(busy, pending => <>
        {freshness === "stale" && <p class="gateway-stale">Last successful answer · latest refresh failed</p>}
        {records.length === 0 ? <p>{emptyAnswer("Credentials", freshness)}</p> :
          <ul class="gateway-list">{records.map(record => <li class="gateway-actions">
            <span>{record.name}</span>
            <span>{new Date(record.updatedAt).toLocaleString()}</span>
            <button disabled={freshness !== "fresh" || pending} onClick={() => {
              if (window.confirm(`Delete credential ${record.name}?`)) {
                void updateCredential(() => deleteSecret(record.name), "Credential deleted.", "Could not delete credential.");
              }
            }}><Icon name="trash"/>Delete</button>
          </li>)}</ul>}
      </>))}
    </WorkbenchPanel>;
}
