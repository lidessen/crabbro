import { Table, type TableColumn, type TableRow } from "meowtail/components";
import { Icon } from "../workbench-icons";
import { mapSignal, signal } from "meowjsx/signal";
import "./usage.css";
import {
  emptyAnswer,
  type GatewayCallbacks,
  type GatewaySnapshot,
  type PlanView,
  type UsageBucketView,
  type UsageWindow,
} from "../../gateway-contract";
import { usageWindow } from "../../gateway-store";
import { PlanIcon } from "./plan-icon";
import {
  buildRanking,
  cacheHitRate,
  filterBuckets,
  formatDuration,
  formatPercent,
  formatSpeed,
  normalizeLabel,
  optionalNumber,
  shareWidth,
  sumField,
  sumOptional,
  type RankingItem,
  type UsageRankingDimension,
  type UsageRankingFilter,
  type UsageRankingSort,
} from "./usage-model";
import {
  costCoverage,
  estimateCost,
  formatUsd,
  pricingAsOf,
  pricingSources,
  type CostEstimate,
} from "./usage-pricing";

export type UsageTableView = "usage" | "performance" | "cost";

const windows: readonly UsageWindow[] = ["1h", "24h", "7d"];
const tableViews: readonly UsageTableView[] = ["usage", "performance", "cost"];
const rankingLimit = 6;
const count = new Intl.NumberFormat();
const percent = new Intl.NumberFormat(undefined, { style: "percent", maximumFractionDigits: 1 });

/** Local view state survives refreshes; only explicit user interaction writes it. */
export const usageRankingDimension = signal<UsageRankingDimension>("plans");
export const usageRankingSort = signal<UsageRankingSort>("tokens");
export const usageFilter = signal<UsageRankingFilter | null>(null);
export const usageRankingExpanded = signal(false);
export const usageTableView = signal<UsageTableView>("usage");

// Column widths keep Plan and Model readable without truncating every row at 1040px.
const usageColumns: readonly TableColumn[] = [
  { id: "plan", header: "Plan", width: 144, resizable: false },
  { id: "model", header: "Model", width: 232, resizable: false },
  { id: "requests", header: "Requests", width: 62, align: "end", resizable: false },
  { id: "tokens", header: "Tokens", width: 78, align: "end", resizable: false },
  { id: "input", header: "Input", width: 74, align: "end", resizable: false },
  { id: "output", header: "Output", width: 70, align: "end", resizable: false },
  { id: "reasoning", header: "Reasoning", width: 72, align: "end", resizable: false },
  { id: "cacheRead", header: "Cache Read", width: 76, align: "end", resizable: false },
  { id: "cacheWrite", header: "Cache Write", width: 76, align: "end", resizable: false },
  { id: "retries", header: "Retries", width: 48, align: "end", resizable: false },
  { id: "errors", header: "Errors", width: 46, align: "end", resizable: false },
];

const performanceColumns: readonly TableColumn[] = [
  { id: "plan", header: "Plan", width: 165, resizable: false },
  { id: "model", header: "Model", width: 280, resizable: false },
  { id: "requests", header: "Requests", width: 95, align: "end", resizable: false },
  { id: "speed", header: "Speed (tok/s)", width: 145, align: "end", resizable: false },
  { id: "ttft", header: "TTFT", width: 120, align: "end", resizable: false },
  { id: "duration", header: "Avg duration", width: 150, align: "end", resizable: false },
];

const costColumns: readonly TableColumn[] = [
  { id: "plan", header: "Plan", width: 165, resizable: false },
  { id: "model", header: "Model", width: 260, resizable: false },
  { id: "usd", header: "API-Eq. USD", width: 125, align: "end", resizable: false },
  { id: "tokens", header: "Total tokens", width: 120, align: "end", resizable: false },
  { id: "basis", header: "Pricing basis", width: 280, resizable: false },
];

const columnsByView: Readonly<Record<UsageTableView, readonly TableColumn[]>> = {
  usage: usageColumns,
  performance: performanceColumns,
  cost: costColumns,
};

function formatCount(value: number | null | undefined): string {
  const num = optionalNumber(value);
  return num === null ? "—" : count.format(num);
}

function UsageNotices({ data, selected }: { data: GatewaySnapshot; selected: UsageWindow }) {
  const window = data.usage?.window;
  const gatewayOff = data.statusFreshness === "fresh" && !data.status.enabled;
  const notes: { text: string; stale?: boolean }[] = [];

  if (window && window !== selected) {
    notes.push({ text: `Showing the ${window} answer · ${selected} selected` });
  }
  if (data.usageFreshness === "stale") {
    notes.push({ text: "Last successful answer · latest refresh failed", stale: true });
  } else if (data.usageFreshness === "unknown") {
    notes.push({ text: "Usage is unavailable until crabbrod answers." });
  } else if (gatewayOff) {
    notes.push({ text: "The gateway is off. Crabbrod returns empty usage in this state." });
  }

  if (notes.length === 0) return null;
  return (
    <div class="gw-usage-notices">
      {notes.map(note => (
        <p class={`gw-usage-notice${note.stale ? " is-stale" : ""}`} key={note.text}>{note.text}</p>
      ))}
    </div>
  );
}

function UsageRanking({
  items, dimension, sort, filter, busy, expanded, planById,
  onDimension, onSort, onSelect, onToggleExpand,
}: {
  items: readonly RankingItem[];
  dimension: UsageRankingDimension;
  sort: UsageRankingSort;
  filter: UsageRankingFilter | null;
  busy: boolean;
  expanded: boolean;
  planById: ReadonlyMap<string, PlanView>;
  onDimension(dimension: UsageRankingDimension): void;
  onSort(sort: UsageRankingSort): void;
  onSelect(key: string): void;
  onToggleExpand(): void;
}) {
  const visible = expanded ? items : items.slice(0, rankingLimit);
  return (
    <section class="gw-usage-ranking" aria-label="Usage ranking">
      <div class="gw-usage-section-head">
        <div class="gw-usage-head-group">
          <span class="gw-usage-section-title">Usage ranking</span>
          <span class="gw-usage-count">{dimension === "plans" ? "Plans" : "Models"} · {items.length}</span>
        </div>
        <div class="gw-usage-head-controls">
          <div class="gw-usage-seg" role="group" aria-label="Ranking dimension">
            <button
              type="button"
              class={`gw-usage-seg-btn${dimension === "plans" ? " is-selected" : ""}`}
              aria-pressed={dimension === "plans" ? "true" : "false"}
              disabled={busy}
              onClick={() => onDimension("plans")}
            >Plans</button>
            <button
              type="button"
              class={`gw-usage-seg-btn${dimension === "models" ? " is-selected" : ""}`}
              aria-pressed={dimension === "models" ? "true" : "false"}
              disabled={busy}
              onClick={() => onDimension("models")}
            >Models</button>
          </div>
          <div class="gw-usage-seg" role="group" aria-label="Ranking sort">
            <button
              type="button"
              class={`gw-usage-seg-btn${sort === "requests" ? " is-selected" : ""}`}
              aria-pressed={sort === "requests" ? "true" : "false"}
              disabled={busy}
              onClick={() => onSort("requests")}
            >Requests</button>
            <button
              type="button"
              class={`gw-usage-seg-btn${sort === "tokens" ? " is-selected" : ""}`}
              aria-pressed={sort === "tokens" ? "true" : "false"}
              disabled={busy}
              onClick={() => onSort("tokens")}
            >Tokens</button>
          </div>
        </div>
      </div>
      <div class="gw-usage-rank-list" role="group" aria-label={`Ranked by ${sort}`}>
        {visible.map(item => {
          const active = filter?.dimension === dimension && filter.key === item.key;
          return (
            <button
              type="button"
              key={item.key}
              class={`gw-usage-rank-row${active ? " is-active" : ""}`}
              data-dimension={dimension}
              data-active={active ? "true" : "false"}
              aria-pressed={active ? "true" : "false"}
              disabled={busy}
              title={`${active ? "Clear filter: " : "Filter by "}${item.key}`}
              onClick={() => onSelect(item.key)}
            >
              {dimension === "plans" ? (
                <span class="gw-usage-rank-icon" aria-hidden="true">
                  <PlanIcon
                    plan={planById.get(item.key)}
                    id={item.key === "Unknown plan" ? undefined : item.key}
                    size={16}
                  />
                </span>
              ) : null}
              <span class="gw-usage-rank-name" title={item.key}>{item.key}</span>
              <span class="gw-usage-rank-track" aria-hidden="true">
                <span class="gw-usage-rank-fill" style={{ width: shareWidth(item.share) }} />
              </span>
              <span class="gw-usage-rank-value">{count.format(item.value)}</span>
              <span class="gw-usage-rank-pct">{percent.format(item.share)}</span>
            </button>
          );
        })}
      </div>
      {items.length > rankingLimit ? (
        <button
          type="button"
          class="gw-usage-rank-more"
          aria-expanded={expanded ? "true" : "false"}
          onClick={onToggleExpand}
        >{expanded ? "Show fewer" : `Show all ${items.length} ${dimension}`}</button>
      ) : null}
    </section>
  );
}

function detailTableRows(
  buckets: readonly UsageBucketView[],
  view: UsageTableView,
  planById: ReadonlyMap<string, PlanView>,
): TableRow[] {
  return buckets.map((bucket, index) => {
    const rawPlan = typeof bucket?.plan === "string" ? bucket.plan.trim() : "";
    const plan = normalizeLabel(bucket?.plan, "Unknown plan");
    const model = normalizeLabel(bucket?.model, "Unknown model");
    const id = `${plan}-${model}-${index}`;
    const planCell = (
      <span class="gw-usage-plan-cell" title={plan}>
        <PlanIcon plan={rawPlan ? planById.get(rawPlan) : undefined} id={rawPlan || undefined} size={15} />
        <span class="gw-usage-truncate gw-usage-plan">{plan}</span>
      </span>
    );
    if (view === "performance") {
      return {
        id,
        cells: [
          planCell,
          <code class="gw-usage-truncate gw-usage-model" title={model}>{model}</code>,
          <span class="gw-usage-cell-num">{formatCount(bucket?.requests)}</span>,
          <span class="gw-usage-cell-num">{formatSpeed(bucket?.avgTokensPerSec)}</span>,
          <span class="gw-usage-cell-num">{formatDuration(bucket?.avgTtftMs)}</span>,
          <span class="gw-usage-cell-num">{formatDuration(bucket?.avgDurationMs)}</span>,
        ],
      };
    }
    if (view === "cost") {
      const estimate = estimateCost(bucket);
      return {
        id,
        cells: [
          planCell,
          <code class="gw-usage-truncate gw-usage-model" title={model}>{model}</code>,
          <span class={`gw-usage-cell-num${estimate.status === "priced" ? "" : " is-unpriced"}`}>{formatUsd(estimate.usd)}</span>,
          <span class="gw-usage-cell-num">{formatCount(bucket?.totalTokens)}</span>,
          <span class="gw-usage-truncate gw-usage-basis" title={estimate.basis}>{estimate.basis}</span>,
        ],
      };
    }
    return {
      id,
      cells: [
        planCell,
        <code class="gw-usage-truncate gw-usage-model" title={model}>{model}</code>,
        <span class="gw-usage-cell-num">{formatCount(bucket?.requests)}</span>,
        <span class="gw-usage-cell-num">{formatCount(bucket?.totalTokens)}</span>,
        <span class="gw-usage-cell-num">{formatCount(bucket?.inputTokens)}</span>,
        <span class="gw-usage-cell-num">{formatCount(bucket?.outputTokens)}</span>,
        <span class="gw-usage-cell-num">{formatCount(bucket?.reasoningTokens)}</span>,
        <span class="gw-usage-cell-num">{formatCount(bucket?.cacheReadTokens)}</span>,
        <span class="gw-usage-cell-num">{formatCount(bucket?.cacheWriteTokens)}</span>,
        <span class="gw-usage-cell-num">{formatCount(bucket?.retries)}</span>,
        <span class="gw-usage-cell-num">{formatCount(bucket?.errors)}</span>,
      ],
    };
  });
}

function PricingDisclosure() {
  return (
    <details class="gw-usage-disclosure">
      <summary>API-equivalent methodology &amp; rate sources · as of {pricingAsOf}</summary>
      <p>
        Estimates use fixed public direct standard API rates (USD per 1M tokens) matched by exact model ID;
        unknown models are Unpriced. Subscription and token-pack plans are valued at API-equivalent rates,
        not actual billing. Excludes cloud provider markups, batch discounts, long-context surcharges, and tool fees.
        OpenAI inputTokens already excludes cached reads and outputTokens includes reasoning tokens;
        Claude output tokens include reasoning tokens; Claude 5-minute cache writes assume a 1.25× input price.
        Rates as of {pricingAsOf}.
      </p>
      <p>
        Sources: {pricingSources.map((source, index) => (
          <span key={source.label}>
            {index > 0 ? " · " : ""}
            <a href={source.href} target="_blank" rel="noreferrer">{source.label}</a>
          </span>
        ))}
      </p>
    </details>
  );
}

export function GatewayUsage({ data, actions, busy }: {
  data: GatewaySnapshot;
  actions: GatewayCallbacks;
  busy: boolean;
}) {
  return mapSignal(usageWindow, selected => mapSignal(usageRankingDimension, dimension =>
    mapSignal(usageRankingSort, sort => mapSignal(usageFilter, filter => mapSignal(usageRankingExpanded, expanded =>
      mapSignal(usageTableView, view => {
        const usage = data.usage;
        const window = usage?.window || "";
        const buckets = usage?.buckets ?? [];
        const totals = usage?.totals;
        const planById = new Map<string, PlanView>((data.plans ?? []).map(plan => [plan.id, plan]));
        const gatewayOff = data.statusFreshness === "fresh" && !data.status.enabled;
        const items = buildRanking(buckets, dimension, sort);
        const activeFilter = filter && filter.dimension === dimension && items.some(item => item.key === filter.key)
          ? filter
          : null;
        const detailBuckets = filterBuckets(buckets, activeFilter);

        // Summary numbers follow the active filter scope. Backend-weighted speed/TTFT
        // have no sample weights for a subset, so they are shown as "—" rather than
        // computing a mathematically invalid average of per-row averages.
        const scoped = activeFilter !== null;
        const scopeBuckets = scoped ? detailBuckets : buckets;
        const scopeEstimates: CostEstimate[] = scopeBuckets.map(estimateCost);
        const pricedSum = scopeEstimates.reduce((sum, e) => sum + (e.usd ?? 0), 0);
        const hasPriced = scopeEstimates.some(e => e.status === "priced");
        const coverage = costCoverage(scopeEstimates);

        const summaryTokens = scoped
          ? (detailBuckets.length > 0 ? sumField(detailBuckets, "totalTokens") : null)
          : optionalNumber(totals?.totalTokens);
        const summaryRequests = scoped
          ? (detailBuckets.length > 0 ? sumField(detailBuckets, "requests") : null)
          : optionalNumber(totals?.requests);
        const summaryRetries = scoped
          ? (detailBuckets.length > 0 ? sumField(detailBuckets, "retries") : null)
          : optionalNumber(totals?.retries);
        const summaryErrors = scoped
          ? (detailBuckets.length > 0 ? sumField(detailBuckets, "errors") : null)
          : optionalNumber(totals?.errors);
        const summarySpeed = scoped ? null : optionalNumber(totals?.avgTokensPerSec);
        const summaryTtft = scoped ? null : optionalNumber(totals?.avgTtftMs);
        const summaryCacheHit = scoped
          ? cacheHitRate(sumField(detailBuckets, "inputTokens"), sumOptional(detailBuckets, "cacheReadTokens"))
          : cacheHitRate(optionalNumber(totals?.inputTokens), optionalNumber(totals?.cacheReadTokens));
        const summaryCacheRead = scoped
          ? sumOptional(detailBuckets, "cacheReadTokens")
          : optionalNumber(totals?.cacheReadTokens);

        const clearFilter = () => { usageFilter.value = null; };
        const toggleFilter = (key: string) => {
          usageFilter.value = activeFilter?.key === key ? null : { dimension, key };
        };

        return (
          <div class="gw-usage gw-usage-layout">
            <div class="gw-section-bar gw-usage-bar">
              <div class="gw-section-title-group">
                <Icon name="chart" />
                <span class="gw-section-label">Usage</span>
                <span class="gw-pill">{window || "range unconfirmed"}</span>
                <span class="gw-usage-health" aria-label="Retries and errors">
                  <span>Retries <strong>{formatCount(summaryRetries)}</strong></span>
                  <span class="gw-usage-health-sep" aria-hidden="true">·</span>
                  <span class={summaryErrors !== null && summaryErrors > 0 ? "is-error" : undefined}>
                    Errors <strong>{formatCount(summaryErrors)}</strong>
                  </span>
                </span>
              </div>
              <div class="gw-usage-windows" role="group" aria-label="Usage window">
                {windows.map(range => (
                  <button
                    type="button"
                    class={`gw-usage-window${selected === range ? " is-selected" : ""}`}
                    aria-pressed={selected === range ? "true" : "false"}
                    disabled={busy}
                    key={range}
                    onClick={() => {
                      if (range === usageWindow.value) return;
                      usageWindow.value = range;
                      usageFilter.value = null;
                      void actions.onRefresh();
                    }}
                  >{range}</button>
                ))}
              </div>
            </div>

            <UsageNotices data={data} selected={selected} />

            {activeFilter ? (
              <div class="gw-usage-scope" role="status">
                <span class="gw-usage-scope-label">Filtered scope:</span>{" "}
                <strong>{activeFilter.dimension === "plans" ? "Plan" : "Model"} · {activeFilter.key}</strong>
                <button type="button" class="gw-usage-filter-clear" aria-label="Clear filter" onClick={clearFilter}>
                  Clear filter ×
                </button>
              </div>
            ) : null}

            {window ? (
              <dl class="gw-usage-totals" aria-label="Usage totals">
                <div class="gw-usage-total">
                  <dt class="gw-usage-total-label">Total Tokens</dt>
                  <dd class="gw-usage-total-value">{formatCount(summaryTokens)}</dd>
                  <dd class="gw-usage-total-sub"><span>Requests</span><span class="gw-usage-total-sub-value">{formatCount(summaryRequests)}</span></dd>
                </div>
                <div class="gw-usage-total">
                  <dt class="gw-usage-total-label">Generation Speed</dt>
                  <dd class="gw-usage-total-value">{formatSpeed(summarySpeed)}</dd>
                  <dd class="gw-usage-total-sub"><span>TTFT</span><span class="gw-usage-total-sub-value">{formatDuration(summaryTtft)}</span></dd>
                </div>
                <div class="gw-usage-total">
                  <dt class="gw-usage-total-label">Cache Read Hit Rate</dt>
                  <dd class="gw-usage-total-value">{formatPercent(summaryCacheHit)}</dd>
                  <dd class="gw-usage-total-sub"><span>Cache Read Tokens</span><span class="gw-usage-total-sub-value">{formatCount(summaryCacheRead)}</span></dd>
                </div>
                <div class="gw-usage-total">
                  <dt class="gw-usage-total-label">API-Equivalent Estimate</dt>
                  <dd class="gw-usage-total-value">{hasPriced ? formatUsd(pricedSum) : "—"}</dd>
                  <dd class="gw-usage-total-sub"><span>Coverage</span><span class="gw-usage-total-sub-value">{coverage.label}</span></dd>
                </div>
              </dl>
            ) : null}

            {buckets.length > 0 ? <UsageRanking
              items={items}
              dimension={dimension}
              sort={sort}
              filter={activeFilter}
              busy={busy}
              expanded={expanded}
              planById={planById}
              onDimension={next => {
                if (next === dimension) return;
                usageRankingDimension.value = next;
                usageFilter.value = null;
                usageRankingExpanded.value = false;
              }}
              onSort={next => { usageRankingSort.value = next; }}
              onSelect={toggleFilter}
              onToggleExpand={() => { usageRankingExpanded.value = !usageRankingExpanded.value; }}
            /> : null}

            <section class="gw-usage-detail" aria-label="Usage by plan and model">
              <div class="gw-usage-section-head">
                <div class="gw-usage-head-group">
                  <span class="gw-usage-section-title">Plan &amp; model breakdown</span>
                  <span class="gw-usage-count">{detailBuckets.length}</span>
                </div>
                <div class="gw-usage-head-right">
                  {activeFilter ? (
                    <div class="gw-usage-filter" role="status">
                      <span class="gw-usage-filter-label">
                        {activeFilter.dimension === "plans" ? "Plan" : "Model"}: <strong>{activeFilter.key}</strong>
                      </span>
                      <button
                        type="button"
                        class="gw-usage-filter-clear"
                        aria-label="Clear filter"
                        onClick={clearFilter}
                      >Clear filter ×</button>
                    </div>
                  ) : null}
                  <div class="gw-usage-seg" role="group" aria-label="Detail columns">
                    {tableViews.map(group => (
                      <button
                        type="button"
                        key={group}
                        class={`gw-usage-seg-btn${view === group ? " is-selected" : ""}`}
                        aria-pressed={view === group ? "true" : "false"}
                        disabled={busy}
                        onClick={() => { usageTableView.value = group; }}
                      >{group === "usage" ? "Usage" : group === "performance" ? "Performance" : "Cost"}</button>
                    ))}
                  </div>
                </div>
              </div>
              {buckets.length === 0
                ? <p class="gw-empty">{emptyAnswer("Usage buckets", data.usageFreshness, gatewayOff)}</p>
                : activeFilter && detailBuckets.length === 0
                  ? <p class="gw-usage-empty-filter">
                      No usage buckets for {activeFilter.key} in this window.{" "}
                      <button type="button" class="gw-usage-filter-clear" onClick={clearFilter}>Clear filter</button>
                    </p>
                  : <Table
                    className="gw-usage-table"
                    aria-label="Usage breakdown"
                    narrow="stack"
                    columns={columnsByView[view]}
                    rows={detailTableRows(detailBuckets, view, planById)}
                  />}
            </section>

            <PricingDisclosure />
          </div>
        );
      }))))));
}
