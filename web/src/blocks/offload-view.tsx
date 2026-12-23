import { Icon } from "./workbench-icons";
import { mapSignal, signal } from "meowjsx/signal";
import { WorkbenchPanel } from "./workbench-panel";
import { loadSnapshot, setRuleEnabled } from "../bridge";
import { snapshot } from "../data";
import { emptyAnswer } from "../gateway-contract";

const feedback = signal("");
const busy = signal(false);

async function refreshOffload() {
  snapshot.value = await loadSnapshot();
}

export function OffloadView() {
  return <div>
    <div class="gateway-actions">
      <a href="#rules">Open Rules</a>
      <button onClick={() => { void refreshOffload(); }}><Icon name="replay"/>Refresh</button>
    </div>
    {mapSignal(feedback, message => <p role="status">{message}</p>)}
    {mapSignal(snapshot, data => mapSignal(busy, pending => {
      const known = data.connected && data.rulesAvailable;
      if (!known || data.offloads.length === 0) return <p>{emptyAnswer("Offload rules", known ? "fresh" : "unknown")}</p>;
      return <div class="gateway-list">{data.offloads.map(rule => {
        const managedByPlan = rule.source === "gateway-plan";
        const recent = data.requests.reduce<(typeof data.requests)[number] | undefined>((latest, request) => {
          if (!request.offloadAttempts?.some(attempt => attempt.ruleId === rule.id)) return latest;
          return !latest || Date.parse(request.startedAt) >= Date.parse(latest.startedAt) ? request : latest;
        }, undefined);
        return <WorkbenchPanel title={rule.name}>
            <p>{rule.match} → {rule.targets.map(target => !target || target.includes("${{") ? "Dynamic target" : target).join(" · ")}</p>
            <p>{rule.enabled ? "Enabled" : "Disabled"}{managedByPlan ? " · Managed by plan" : ""}</p>
            {recent && <p>Last captured hit · {new Date(recent.startedAt).toLocaleString()} · HTTP {recent.status}</p>}
            {!managedByPlan && <button disabled={pending} onClick={async () => {
              if (busy.value) return;
              busy.value = true;
              feedback.value = "";
              try {
                await setRuleEnabled(rule.id, !rule.enabled);
                await refreshOffload();
              } catch {
                feedback.value = "Could not update the offload rule.";
              } finally {
                busy.value = false;
              }
            }}><Icon name="switch"/>{rule.enabled ? "Disable rule" : "Enable rule"}</button>}
          </WorkbenchPanel>;
      })}</div>;
    }))}
  </div>;
}
