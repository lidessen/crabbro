import { Callout, CalloutBody, CalloutTitle, Table, type TableColumn } from "meowtail/components";
import { derived, signal } from "meowjsx/signal";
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

const ruleColumns: readonly TableColumn[] = [
  { id: "rule", header: "Rule", width: 176, resizable: false },
  { id: "status", header: "Status", width: 96, resizable: false },
  { id: "priority", header: "Priority", width: 76, align: "end", resizable: false },
  { id: "source", header: "Source", width: 132, resizable: false },
  { id: "action", header: "Action", minWidth: 164, align: "end", resizable: false },
];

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

function resolveRuleSource(
  rule: RuleRecord,
  offloadById: ReadonlyMap<string, OffloadRule>,
): SourceInfo {
  const raw = (rule.source ?? offloadById.get(rule.id)?.source ?? "").trim();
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

function filterRules(
  rules: readonly RuleRecord[],
  offloadById: ReadonlyMap<string, OffloadRule>,
  search: string,
  status: RuleStatusFilter,
): RuleRecord[] {
  const needle = search.trim().toLowerCase();
  return [...rules]
    .sort((a, b) => a.priority - b.priority || a.id.localeCompare(b.id))
    .filter(rule => {
      if (status === "enabled" && !rule.enabled) return false;
      if (status === "disabled" && rule.enabled) return false;
      if (!needle) return true;
      const source = resolveRuleSource(rule, offloadById);
      return `${rule.name ?? ""} ${rule.id} ${source.label} ${source.raw}`.toLowerCase().includes(needle);
    });
}

async function refreshRules(ruleToToggle?: RuleRecord) {
  if (busy.value) return;
  let ruleToken: number | null = null;
  if (ruleToToggle) {
    const current = snapshot.value;
    if (!current.connected || !current.rulesAvailable) return;
    const offloadById = new Map(current.offloads.map(o => [o.id, o]));
    if (resolveRuleSource(ruleToToggle, offloadById).managed) return;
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
  const viewMode = derived(() => {
    const data = snapshot.value;
    if (!data.connected) return "offline";
    if (!data.rulesAvailable) return "unavailable";
    if (!data.rules.length) return "empty";
    return "ready";
  });

  const indexed = derived(() => {
    const data = snapshot.value;
    const rules = data.rules as RuleRecord[];
    const offloadById = new Map(data.offloads.map(o => [o.id, o]));
    return { rules, offloadById };
  });

  const visibleRules = derived(() => {
    const { rules, offloadById } = indexed.value;
    return filterRules(rules, offloadById, query.value, statusFilter.value);
  });

  const hasVisibleRules = derived(() => visibleRules.value.length > 0);

  const tableRows = derived(() => {
    const { offloadById } = indexed.value;
    return visibleRules.value.map(rule => {
      const title = ruleTitle(rule);
      const source = resolveRuleSource(rule, offloadById);
      return {
        id: rule.id,
        cells: [
          <div>
            <span class="ops-rules-name">{title}</span>
            {title !== rule.id && <span class="ops-rules-id">{rule.id}</span>}
          </div>,
          <span class="ops-state" data-enabled={String(rule.enabled)}>
            {rule.enabled ? "Enabled" : "Disabled"}
          </span>,
          <span class="ops-rules-priority">{String(rule.priority)}</span>,
          <span class="ops-rules-source">{source.label}</span>,
          <div class="ops-rules-action">
            {source.managed
              ? <span class="ops-rules-readonly">{source.readOnlyLabel}</span>
              : <button
                  type="button"
                  class="ops-button"
                  disabled={derived(() => busy.value || pendingRuleIds.value.has(rule.id))}
                  onClick={() => refreshRules(rule)}
                >
                  <Icon name="switch"/>{rule.enabled ? "Disable" : "Enable"}
                </button>}
          </div>,
        ],
      };
    });
  });

  const countSummary = derived(() => {
    const total = indexed.value.rules.length;
    const visible = visibleRules.value.length;
    const isFiltered = query.value.trim() !== "" || statusFilter.value !== "all";
    return isFiltered
      ? `${visible} of ${total} rules`
      : `${total} ${total === 1 ? "rule" : "rules"}`;
  });

  return <section class="ops-page ops-rules" aria-label="Rules">
    <header class="ops-header">
      <div class="ops-heading">
        <h1 class="ops-title"><ViewIcon view="rules"/>Rules</h1>
      </div>
      <div class="ops-actions">
        <button type="button" class="ops-button" disabled={busy} onClick={() => refreshRules()}>
          <Icon name="replay"/>Refresh
        </button>
        <a class="ops-button" href="#offload"><ViewIcon view="offload"/>Offload</a>
      </div>
    </header>
    <Callout className="ops-callout">
      <CalloutTitle>Rule evaluation</CalloutTitle>
      <CalloutBody>Priority order, ownership source, and active state for proxy rules.</CalloutBody>
    </Callout>
    {derived(() => (feedback.value ? <p class="ops-message ops-error" role="alert">{feedback.value}</p> : null))}
    {derived(() => {
      const mode = viewMode.value;
      if (mode === "offline") return <p class="ops-empty" role="status">Offline · Connect to crabbrod to see rules.</p>;
      if (mode === "unavailable") return <p class="ops-empty" role="status">Rules are unavailable. Refresh to try again.</p>;
      if (mode === "empty") return <p class="ops-empty" role="status">No rules reported.</p>;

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
          <div class="ops-rules-filters" role="group" aria-label="Rule status filter">
            {([
              ["all", "All"],
              ["enabled", "Enabled"],
              ["disabled", "Disabled"],
            ] as const).map(([value, label]) => (
              <button
                type="button"
                class="ops-rules-filter"
                aria-pressed={derived(() => (statusFilter.value === value ? "true" : "false"))}
                onClick={() => { statusFilter.value = value; }}
              >{label}</button>
            ))}
          </div>
          <span class="ops-rules-count">{countSummary}</span>
        </div>
        {derived(() => {
          if (!hasVisibleRules.value) {
            return <div class="ops-empty ops-rules-empty" role="status">
              <span>No rules match the current filter.</span>
              <button type="button" class="ops-button" onClick={() => {
                query.value = "";
                statusFilter.value = "all";
              }}>Clear filters</button>
            </div>;
          }
          return <Table
            className="ops-rules-table"
            aria-label="Rules"
            narrow="stack"
            columns={ruleColumns}
            rows={tableRows}
          />;
        })}
      </>;
    })}
  </section>;
}
