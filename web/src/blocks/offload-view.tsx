import { mapSignal, signal } from "meowjsx/signal";
import { setRuleEnabled } from "../bridge";
import { snapshot, type OffloadRule, type Request } from "../data";
import {
  finishRuleMutation,
  pendingRuleIds,
  refreshSnapshot,
  tryStartRuleMutation,
} from "../snapshot-store";
import { Icon, ViewIcon } from "./workbench-icons";
import "./operations.css";

const feedback = signal("");
const busy = signal(false);
let activeOp = 0;

export function resetOffloadViewState() {
  activeOp += 1;
  feedback.value = "";
  busy.value = false;
}

async function refreshOffload(ruleToToggle?: OffloadRule) {
  if (busy.value) return;
  let ruleToken: number | null = null;
  if (ruleToToggle) {
    const current = snapshot.value;
    if (!current.connected || !current.rulesAvailable) return;
    if (ruleToToggle.source === "gateway-plan") return;
    ruleToken = tryStartRuleMutation(ruleToToggle.id);
    if (ruleToken === null) return;
  }
  const op = ++activeOp;
  busy.value = true;
  feedback.value = "";
  try {
    if (ruleToToggle) await setRuleEnabled(ruleToToggle.id, !ruleToToggle.enabled);
    const result = await refreshSnapshot();
    if (op === activeOp && result.status === "error") {
      feedback.value = ruleToToggle ? "Could not update the offload rule." : "Could not refresh offload rules.";
    }
  } catch {
    if (op === activeOp) {
      feedback.value = ruleToToggle ? "Could not update the offload rule." : "Could not refresh offload rules.";
    }
  } finally {
    if (ruleToToggle && ruleToken !== null) finishRuleMutation(ruleToToggle.id, ruleToken);
    if (op === activeOp) busy.value = false;
  }
}

function latestHits(requests: Request[]) {
  const hits = new Map<string, { time: number; status: number; outcome: string }>();
  for (const request of requests) {
    if (!request.offloadAttempts?.length) continue;
    const time = Date.parse(request.startedAt);
    for (const { ruleId, outcome } of request.offloadAttempts) {
      const previous = hits.get(ruleId);
      if (previous && Number.isFinite(previous.time) && (Number.isNaN(time) || time < previous.time)) continue;
      hits.set(ruleId, { time, status: request.status, outcome });
    }
  }
  return hits;
}

export function OffloadView() {
  return <section class="ops-page" aria-label="Offload">
    <header class="ops-header">
      <h1 class="ops-title"><ViewIcon view="offload"/>Offload</h1>
      {mapSignal(busy, pending => <button class="ops-button" disabled={pending} onClick={() => refreshOffload()}>
        <Icon name="replay"/>Refresh
      </button>)}
      <a class="ops-button" href="#rules"><ViewIcon view="rules"/>Rules</a>
    </header>
    {mapSignal(feedback, message => message && <p class="ops-message ops-error" role="alert">{message}</p>)}
    {mapSignal(snapshot, data => {
      if (!data.connected) return <p class="ops-message" role="status">Offline · Connect to crabbrod to see offload rules.</p>;
      if (!data.rulesAvailable) return <p class="ops-message" role="status">Offload rules are unavailable. Refresh to try again.</p>;
      if (!data.offloads.length) return <p class="ops-message" role="status">No offload rules reported.</p>;

      const hits = latestHits(data.requests);
      return data.offloads.map(rule => {
        const managedByPlan = rule.source === "gateway-plan";
        const hit = hits.get(rule.id);
        const targets = rule.targets.map(target => !target || target.includes("${{") ? "Dynamic target" : target);
        return <article class="ops-policy" aria-label={rule.name}>
          <div class="ops-policy-heading">
            <h2 class="ops-name">{rule.name}</h2>
            <span class="ops-state" data-enabled={String(rule.enabled)}>
              {rule.enabled ? "Enabled" : "Disabled"}{managedByPlan ? " · Managed by plan" : ""}
            </span>
            {!managedByPlan && mapSignal(busy, pending => mapSignal(pendingRuleIds, pendingIds => (
              <button class="ops-button" disabled={pending || pendingIds.has(rule.id)} onClick={() => refreshOffload(rule)}>
                <Icon name="switch"/>{rule.enabled ? "Disable rule" : "Enable rule"}
              </button>
            )))}
          </div>
          <dl class="ops-flow">
            <div><dt>Proxy match</dt><dd>{rule.match}</dd></div>
            <div class="ops-target"><dt>Gateway target</dt><dd>{targets.join(" · ") || "Unavailable"}</dd></div>
            <div class="ops-hit"><dt>Last captured hit</dt><dd>
              {hit ? <>
                <span class={hit.status >= 400 ? "ops-error" : ""}>
                  {[hit.outcome, hit.status > 0 ? `HTTP ${hit.status}` : ""].filter(Boolean).join(" · ") || "Result unavailable"}
                </span>
                <span class="ops-time">{Number.isFinite(hit.time) ? new Date(hit.time).toLocaleString() : "Time unavailable"}</span>
              </> : "No hits yet"}
            </dd></div>
          </dl>
        </article>;
      });
    })}
  </section>;
}
