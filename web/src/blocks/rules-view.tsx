import { mapSignal, signal } from "meowjsx/signal";
import { setRuleEnabled } from "../bridge";
import { snapshot, type OffloadRule, type Rule } from "../data";
import {
  finishRuleMutation,
  pendingRuleIds,
  refreshSnapshot,
  tryStartRuleMutation,
} from "../snapshot-store";
import { Icon, ViewIcon } from "./workbench-icons";
import "./operations.css";

export type RuleStatusFilter = "all" | "enabled" | "disabled";

interface RuleRecord extends Rule {
  source?: string;
}

interface SourceInfo {
  raw: string;
  label: string;
  managed: boolean;
  readOnlyLabel: string;
}

const feedback = signal("");
const busy = signal(false);
const query = signal("");
const statusFilter = signal<RuleStatusFilter>("all");
let activeOp = 0;

export function resetRulesViewState() {
  activeOp += 1;
  feedback.value = "";
  busy.value = false;
  query.value = "";
  statusFilter.value = "all";
}

function resolveRuleSource(rule: RuleRecord, offloads: OffloadRule[]): SourceInfo {
  const raw = (rule.source ?? offloads.find(offload => offload.id === rule.id)?.source ?? "").trim();
  if (raw === "gateway-plan") {
    return { raw, label: "Gateway plan", managed: true, readOnlyLabel: "Read-only · Managed by plan" };
  }
  if (raw === "file") {
    return { raw, label: "File", managed: false, readOnlyLabel: "" };
  }
  if (raw) {
    return { raw, label: raw, managed: true, readOnlyLabel: "Read-only · Managed" };
  }
  return { raw: "", label: "Unspecified", managed: false, readOnlyLabel: "" };
}

function ruleTitle(rule: RuleRecord): string {
  const name = rule.name?.trim();
  return name || rule.id;
}

function filterRules(rules: RuleRecord[], offloads: OffloadRule[], search: string, status: RuleStatusFilter): RuleRecord[] {
  const needle = search.trim().toLowerCase();
  return [...rules]
    .sort((a, b) => a.priority - b.priority || a.id.localeCompare(b.id))
    .filter(rule => {
      if (status === "enabled" && !rule.enabled) return false;
      if (status === "disabled" && rule.enabled) return false;
      if (!needle) return true;
      const source = resolveRuleSource(rule, offloads);
      return `${rule.name ?? ""} ${rule.id} ${source.label} ${source.raw}`.toLowerCase().includes(needle);
    });
}

async function refreshRules(ruleToToggle?: RuleRecord) {
  if (busy.value) return;
  let ruleToken: number | null = null;
  if (ruleToToggle) {
    const current = snapshot.value;
    if (!current.connected || !current.rulesAvailable) return;
    if (resolveRuleSource(ruleToToggle, current.offloads).managed) return;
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
      feedback.value = ruleToToggle ? "Could not update the rule." : "Could not refresh rules.";
    }
  } catch {
    if (op === activeOp) {
      feedback.value = ruleToToggle ? "Could not update the rule." : "Could not refresh rules.";
    }
  } finally {
    if (ruleToToggle && ruleToken !== null) finishRuleMutation(ruleToToggle.id, ruleToken);
    if (op === activeOp) busy.value = false;
  }
}

export function RulesView() {
  return <section class="ops-page ops-rules" aria-label="Rules">
    <header class="ops-header">
      <div class="ops-heading">
        <h1 class="ops-title"><ViewIcon view="rules"/>Rules</h1>
        <p class="ops-subtitle">Priority order, ownership source, and active state for proxy rules.</p>
      </div>
      <div class="ops-actions">
        {mapSignal(busy, pending => <button type="button" class="ops-button" disabled={pending} onClick={() => refreshRules()}>
          <Icon name="replay"/>Refresh
        </button>)}
        <a class="ops-button" href="#offload"><ViewIcon view="offload"/>Offload</a>
      </div>
    </header>
    {mapSignal(feedback, message => message && <p class="ops-message ops-error" role="alert">{message}</p>)}
    {mapSignal(snapshot, data => {
      if (!data.connected) return <p class="ops-empty" role="status">Offline · Connect to crabbrod to see rules.</p>;
      if (!data.rulesAvailable) return <p class="ops-empty" role="status">Rules are unavailable. Refresh to try again.</p>;
      if (!data.rules.length) return <p class="ops-empty" role="status">No rules reported.</p>;

      const rules = data.rules as RuleRecord[];
      return <>
        <div class="ops-rules-toolbar">
          <input
            type="search"
            class="ops-rules-input"
            aria-label="Search rules"
            placeholder="Filter by rule name, ID, or source"
            value={query}
            onInput={(event: Event) => {
              query.value = (event.target as HTMLInputElement).value;
            }}
          />
          {mapSignal(statusFilter, currentStatus => (
            <div class="ops-rules-filters" role="group" aria-label="Rule status filter">
              {([
                ["all", "All"],
                ["enabled", "Enabled"],
                ["disabled", "Disabled"],
              ] as const).map(([value, label]) => (
                <button
                  type="button"
                  class="ops-rules-filter"
                  aria-pressed={currentStatus === value ? "true" : "false"}
                  onClick={() => { statusFilter.value = value; }}
                >{label}</button>
              ))}
            </div>
          ))}
          {mapSignal(query, q => mapSignal(statusFilter, currentStatus => {
            const visible = filterRules(rules, data.offloads, q, currentStatus);
            const isFiltered = q.trim() !== "" || currentStatus !== "all";
            const summary = isFiltered
              ? `${visible.length} of ${rules.length} rules`
              : `${rules.length} ${rules.length === 1 ? "rule" : "rules"}`;
            return <span class="ops-rules-count">{summary}</span>;
          }))}
        </div>
        {mapSignal(query, q => mapSignal(statusFilter, currentStatus => {
          const visible = filterRules(rules, data.offloads, q, currentStatus);
          if (!visible.length) {
            return <div class="ops-empty ops-rules-empty" role="status">
              <span>No rules match the current filter.</span>
              <button type="button" class="ops-button" onClick={() => {
                query.value = "";
                statusFilter.value = "all";
              }}>Clear filters</button>
            </div>;
          }
          return <div class="ops-rules-table-wrap">
            <table class="ops-rules-table" aria-label="Rules">
              <thead>
                <tr>
                  <th scope="col" class="ops-rules-col-rule">Rule</th>
                  <th scope="col" class="ops-rules-col-status">Status</th>
                  <th scope="col" class="ops-rules-col-priority">Priority</th>
                  <th scope="col" class="ops-rules-col-source">Source</th>
                  <th scope="col" class="ops-rules-col-action">Action</th>
                </tr>
              </thead>
              <tbody>
                {visible.map(rule => {
                  const title = ruleTitle(rule);
                  const showId = title !== rule.id;
                  const source = resolveRuleSource(rule, data.offloads);
                  return <tr data-rule-id={rule.id} data-managed={source.managed ? "true" : "false"}>
                    <td>
                      <span class="ops-rules-name">{title}</span>
                      {showId && <span class="ops-rules-id">{rule.id}</span>}
                    </td>
                    <td>
                      <span class="ops-state" data-enabled={String(rule.enabled)}>
                        {rule.enabled ? "Enabled" : "Disabled"}
                      </span>
                    </td>
                    <td class="ops-rules-priority">{String(rule.priority)}</td>
                    <td><span class="ops-rules-source">{source.label}</span></td>
                    <td>
                      <div class="ops-rules-action">
                        {source.managed
                          ? <span class="ops-rules-readonly">{source.readOnlyLabel}</span>
                          : mapSignal(busy, pending => mapSignal(pendingRuleIds, pendingIds => (
                              <button
                                type="button"
                                class="ops-button"
                                disabled={pending || pendingIds.has(rule.id)}
                                onClick={() => refreshRules(rule)}
                              >
                                <Icon name="switch"/>{rule.enabled ? "Disable" : "Enable"}
                              </button>
                            )))}
                      </div>
                    </td>
                  </tr>;
                })}
              </tbody>
            </table>
          </div>;
        }))}
      </>;
    })}
  </section>;
}
