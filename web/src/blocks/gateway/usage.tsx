import { Table, type TableColumn } from "meowtail/components";
import { Icon } from "../workbench-icons";
import { mapSignal, signal } from "meowjsx/signal";
import "./usage.css";
import {
  emptyAnswer,
  type GatewayCallbacks,
  type GatewaySnapshot,
  type UsageBucketView,
  type UsageWindow,
} from "../../gateway-contract";
import { usageWindow } from "../../gateway-store";
import {
  buildRanking,
  filterBuckets,
  metricValue,
  nonNegative,
  normalizeLabel,
  shareWidth,
  type RankingItem,
  type UsageRankingDimension,
  type UsageRankingFilter,
  type UsageRankingSort,
} from "./usage-model";

const windows: readonly UsageWindow[] = ["1h", "24h", "7d"];
const rankingLimit = 6;
const count = new Intl.NumberFormat();
const percent = new Intl.NumberFormat(undefined, { style: "percent", maximumFractionDigits: 1 });
const zeroTotals: UsageBucketView = {
  plan: "", model: "", requests: 0, errors: 0, retries: 0,
  inputTokens: 0, outputTokens: 0, totalTokens: 0,
};

/** Local view state survives refreshes; only explicit user interaction writes it. */
export const usageRankingDimension = signal<UsageRankingDimension>("plans");
export const usageRankingSort = signal<UsageRankingSort>("tokens");
export const usageFilter = signal<UsageRankingFilter | null>(null);
export const usageRankingExpanded = signal(false);

const usageColumns: readonly TableColumn[] = [
  { id: "plan", header: "Plan", width: 160, resizable: false },
  { id: "model", header: "Model", width: 240, resizable: false },
  { id: "requests", header: "Requests", width: 90, align: "end", resizable: false },
  { id: "errors", header: "Errors", width: 76, align: "end", resizable: false },
  { id: "tokens", header: "Tokens", width: 136, align: "end", resizable: false },
  { id: "share", header: "Share", width: 148, resizable: false },
];

function ShareBar({ share }: { share: number }) {
  return (
    <span class="gw-usage-cell-share">
      <span class="gw-usage-share-bar" aria-hidden="true">
        <span class="gw-usage-share-fill" style={{ width: shareWidth(share) }} />
      </span>
      <span class="gw-usage-share-pct">{percent.format(share)}</span>
    </span>
  );
}

function UsageTotals({ totals }: { totals: UsageBucketView }) {
  const totalTokens = nonNegative(totals.totalTokens);
  return (
    <dl class="gw-usage-totals" aria-label="Usage totals">
      <div class="gw-usage-total"><dt>Requests</dt><dd>{count.format(nonNegative(totals.requests))}</dd></div>
      <div class="gw-usage-total"><dt>Retries</dt><dd>{count.format(nonNegative(totals.retries))}</dd></div>
      <div class="gw-usage-total"><dt>Errors</dt><dd class={nonNegative(totals.errors) > 0 ? "is-error" : undefined}>{count.format(nonNegative(totals.errors))}</dd></div>
      <div class="gw-usage-total"><dt>Tokens</dt><dd>{count.format(totalTokens)}</dd></div>
      <div class="gw-usage-total"><dt>Cache hit rate</dt><dd>{totalTokens > 0 ? percent.format(nonNegative(totals.cacheHitRatio)) : "—"}</dd></div>
    </dl>
  );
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
  items, dimension, sort, filter, busy, expanded,
  onDimension, onSort, onSelect, onToggleExpand,
}: {
  items: readonly RankingItem[];
  dimension: UsageRankingDimension;
  sort: UsageRankingSort;
  filter: UsageRankingFilter | null;
  busy: boolean;
  expanded: boolean;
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
              {/* 16px leading slot reserved for the upcoming plan icon component. */}
              <span class="gw-usage-rank-icon" aria-hidden="true" />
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

export function GatewayUsage({ data, actions, busy }: {
  data: GatewaySnapshot;
  actions: GatewayCallbacks;
  busy: boolean;
}) {
  return mapSignal(usageWindow, selected => mapSignal(usageRankingDimension, dimension =>
    mapSignal(usageRankingSort, sort => mapSignal(usageFilter, filter => mapSignal(usageRankingExpanded, expanded => {
      const usage = data.usage;
      const window = usage?.window || "";
      const buckets = usage?.buckets ?? [];
      const totals = usage?.totals ?? zeroTotals;
      const tokenTotal = buckets.reduce((sum, bucket) => sum + nonNegative(bucket?.totalTokens), 0);
      const requestTotal = buckets.reduce((sum, bucket) => sum + nonNegative(bucket?.requests), 0);
      const shareBasis = tokenTotal > 0 ? "tokens" : "requests";
      const shareTotal = tokenTotal > 0 ? tokenTotal : requestTotal;
      const gatewayOff = data.statusFreshness === "fresh" && !data.status.enabled;
      const items = buildRanking(buckets, dimension, sort);
      const activeFilter = filter && filter.dimension === dimension && items.some(item => item.key === filter.key)
        ? filter
        : null;
      const detailBuckets = filterBuckets(buckets, activeFilter);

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

          {window ? <UsageTotals totals={totals} /> : null}

          {buckets.length > 0 ? <UsageRanking
            items={items}
            dimension={dimension}
            sort={sort}
            filter={activeFilter}
            busy={busy}
            expanded={expanded}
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
                <span class="gw-usage-detail-meta">Share of {shareBasis}</span>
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
                  columns={usageColumns}
                  rows={detailBuckets.map((bucket, index) => {
                    const plan = normalizeLabel(bucket?.plan, "Unknown plan");
                    const model = normalizeLabel(bucket?.model, "Unknown model");
                    const shareValue = shareTotal > 0 ? metricValue(bucket, shareBasis) / shareTotal : 0;
                    return {
                      id: `${plan}-${model}-${index}`,
                      cells: [
                        <span class="gw-usage-truncate gw-usage-plan" title={plan}>{plan}</span>,
                        <code class="gw-usage-truncate gw-usage-model" title={model}>{model}</code>,
                        <span class="gw-usage-cell-num">{count.format(nonNegative(bucket?.requests))}</span>,
                        <span class="gw-usage-cell-num">{count.format(nonNegative(bucket?.errors))}</span>,
                        <span class="gw-usage-cell-num">{count.format(nonNegative(bucket?.totalTokens))}</span>,
                        <ShareBar share={Math.min(1, shareValue)} />,
                      ],
                    };
                  })}
                />}
          </section>
        </div>
      );
    })))));
}
