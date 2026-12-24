import { mapSignal, signal } from "meowjsx/signal";
import { Icon } from "../workbench-icons";
import "./usage.css";
import {
  emptyAnswer,
  type GatewayCallbacks,
  type GatewaySnapshot,
  type PlanView,
  type UsagePoint,
  type UsageWindow,
} from "../../gateway-contract";
import { usageWindow } from "../../gateway-store";
import { PlanIcon } from "./plan-icon";
import {
  buildUsageRows,
  cacheHitRate,
  formatCompactTokens,
  formatCount,
  formatDuration,
  formatPercent,
  formatSpeed,
  nonNegative,
  optionalNumber,
  shareWidth,
  type UsagePerspective,
  type UsageRowItem,
  type UsageSortDir,
  type UsageSortKey,
} from "./usage-model";
import {
  costCoverage,
  estimateCost,
  formatUsd,
  pricingAsOf,
  pricingSources,
  type CostEstimate,
} from "./usage-pricing";

const windows: readonly UsageWindow[] = ["1h", "24h", "7d"];

/** Local view state survives refreshes; only explicit user interaction writes it. */
export const usagePerspective = signal<UsagePerspective>("plans");
export const usageSortKey = signal<UsageSortKey>("tokens");
export const usageSortDir = signal<UsageSortDir>("desc");
export const usageQuery = signal("");
export const usageExpandedRow = signal<string | null>(null);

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

function TokenSparkline({ points }: { points: readonly UsagePoint[] | undefined }) {
  if (!Array.isArray(points) || points.length < 2) return null;
  const values = points.map(p => nonNegative(p?.totalTokens));
  const max = Math.max(...values);
  if (max <= 0) return null;

  const width = 84;
  const height = 24;
  const padY = 2.5;
  const plotH = height - padY * 2;
  const stepX = width / (values.length - 1);

  const coords = values.map((v, i) => {
    const x = Math.round(i * stepX * 10) / 10;
    const y = Math.round((padY + plotH * (1 - v / max)) * 10) / 10;
    return `${x},${y}`;
  });

  const linePath = `M ${coords.join(" L ")}`;
  const areaPath = `${linePath} L ${width},${height} L 0,${height} Z`;

  return (
    <svg
      class="gw-usage-sparkline"
      viewBox={`0 0 ${width} ${height}`}
      width={width}
      height={height}
      aria-hidden="true"
      focusable="false"
    >
      <defs>
        <linearGradient id="gw-usage-spark-grad" x1="0" y1="0" x2="0" y2="1">
          <stop offset="0%" stop-color="var(--aqua)" stop-opacity="0.28" />
          <stop offset="100%" stop-color="var(--aqua)" stop-opacity="0" />
        </linearGradient>
      </defs>
      <path class="gw-usage-spark-area" d={areaPath} fill="url(#gw-usage-spark-grad)" />
      <path
        class="gw-usage-spark-line"
        d={linePath}
        fill="none"
        stroke="var(--aqua)"
        stroke-width="1.5"
        stroke-linecap="round"
        stroke-linejoin="round"
      />
    </svg>
  );
}

function SortButton({
  label,
  column,
  activeKey,
  dir,
  align = "end",
  onSort,
}: {
  label: string;
  column: UsageSortKey;
  activeKey: UsageSortKey;
  dir: UsageSortDir;
  align?: "start" | "end";
  onSort(key: UsageSortKey): void;
}) {
  const active = activeKey === column;
  return (
    <div
      class={`gw-usage-col-head${align === "end" ? " is-end" : ""}`}
      role="columnheader"
      aria-sort={active ? (dir === "asc" ? "ascending" : "descending") : "none"}
    >
      <button
        type="button"
        class={`gw-usage-sort-btn${active ? " is-active" : ""}`}
        data-sort-key={column}
        onClick={() => onSort(column)}
      >
        <span>{label}</span>
        {active ? (
          <span class="gw-usage-sort-arrow" aria-hidden="true">{dir === "asc" ? "↑" : "↓"}</span>
        ) : null}
      </button>
    </div>
  );
}

function BreakdownRow({
  row,
  perspective,
  expanded,
  onToggle,
}: {
  key?: string;
  row: UsageRowItem;
  perspective: UsagePerspective;
  expanded: boolean;
  onToggle(id: string): void;
}) {
  const primary = perspective === "models" ? row.modelLabel : row.planLabel;
  const secondary = perspective === "models" ? row.planLabel : row.modelLabel;
  const detailId = `gw-usage-detail-${row.id.replace(/[^a-zA-Z0-9_-]/g, "_")}`;
  const errors = optionalNumber(row.bucket?.errors);

  return (
    <div
      class={`gw-usage-row-wrap${expanded ? " is-expanded" : ""}`}
      role="rowgroup"
      data-row-id={row.id}
    >
      <button
        type="button"
        class="gw-usage-row"
        aria-expanded={expanded ? "true" : "false"}
        aria-controls={detailId}
        onClick={() => onToggle(row.id)}
      >
        <span class="gw-usage-cell gw-usage-cell-identity">
          <span class="gw-usage-row-chevron" aria-hidden="true">
            <Icon name={expanded ? "chevron" : "chevron-right"} />
          </span>
          <span class="gw-usage-row-icon" aria-hidden="true">
            <PlanIcon plan={row.plan} id={row.rawPlan || undefined} size={16} />
          </span>
          <span class="gw-usage-identity-text">
            <span class="gw-usage-identity-primary" title={primary}>{primary}</span>
            <span class="gw-usage-identity-secondary" title={secondary}>{secondary}</span>
          </span>
        </span>

        <span class="gw-usage-cell gw-usage-cell-tokens" title={formatCount(row.totalTokens)}>
          <span class="gw-usage-tokens-top">
            <span class="gw-usage-num-strong">{formatCompactTokens(row.totalTokens)}</span>
            <span class="gw-usage-num-muted">{formatPercent(row.share)}</span>
          </span>
          <span class="gw-usage-bar-track" aria-hidden="true">
            <span class="gw-usage-bar-fill" style={{ width: shareWidth(row.share) }} />
          </span>
        </span>

        <span class="gw-usage-cell gw-usage-cell-end">
          <span class="gw-usage-num">{formatCount(row.requests)}</span>
        </span>

        <span class="gw-usage-cell gw-usage-cell-end gw-usage-cell-speed">
          <span class="gw-usage-num">{formatSpeed(row.speed)}</span>
          <span class="gw-usage-num-sub">TTFT {formatDuration(row.ttft)}</span>
        </span>

        <span class="gw-usage-cell gw-usage-cell-end">
          <span class="gw-usage-num">{formatPercent(row.cacheHit)}</span>
        </span>

        <span class="gw-usage-cell gw-usage-cell-end">
          <span class={`gw-usage-num${row.cost.status === "priced" ? "" : " is-unpriced"}`}>
            {formatUsd(row.cost.usd)}
          </span>
        </span>
      </button>

      {expanded ? (
        <div class="gw-usage-row-detail" id={detailId} role="region" aria-label={`Details for ${row.planLabel} ${row.modelLabel}`}>
          <dl class="gw-usage-detail-grid">
            <div class="gw-usage-detail-item">
              <dt>Input</dt>
              <dd>{formatCount(row.bucket?.inputTokens)}</dd>
            </div>
            <div class="gw-usage-detail-item">
              <dt>Output</dt>
              <dd>{formatCount(row.bucket?.outputTokens)}</dd>
            </div>
            <div class="gw-usage-detail-item">
              <dt>Cache Read</dt>
              <dd>{formatCount(row.bucket?.cacheReadTokens)}</dd>
            </div>
            <div class="gw-usage-detail-item">
              <dt>Cache Write</dt>
              <dd>{formatCount(row.bucket?.cacheWriteTokens)}</dd>
            </div>
            <div class="gw-usage-detail-item">
              <dt>Reasoning</dt>
              <dd>{formatCount(row.bucket?.reasoningTokens)}</dd>
            </div>
            <div class="gw-usage-detail-item">
              <dt>Retries</dt>
              <dd>{formatCount(row.bucket?.retries)}</dd>
            </div>
            <div class="gw-usage-detail-item">
              <dt>Errors</dt>
              <dd class={errors !== null && errors > 0 ? "is-error" : undefined}>{formatCount(row.bucket?.errors)}</dd>
            </div>
            <div class="gw-usage-detail-item">
              <dt>Avg Duration</dt>
              <dd>{formatDuration(row.duration)}</dd>
            </div>
          </dl>
          <p class="gw-usage-detail-basis">
            <span class="gw-usage-detail-basis-label">Pricing basis</span>
            <span>{row.cost.basis}</span>
          </p>
        </div>
      ) : null}
    </div>
  );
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
  return mapSignal(usageWindow, selected =>
    mapSignal(usagePerspective, perspective =>
      mapSignal(usageSortKey, sortKey =>
        mapSignal(usageSortDir, sortDir => {
          const usage = data.usage;
          const window = usage?.window || "";
          const buckets = usage?.buckets ?? [];
          const totals = usage?.totals;
          const planById = new Map<string, PlanView>((data.plans ?? []).map(plan => [plan.id, plan]));
          const gatewayOff = data.statusFreshness === "fresh" && !data.status.enabled;

          const estimates: CostEstimate[] = buckets.map(estimateCost);
          const pricedSum = estimates.reduce((sum, e) => sum + (e.usd ?? 0), 0);
          const hasPriced = estimates.some(e => e.status === "priced");
          const coverage = costCoverage(estimates);

          const summaryTokens = optionalNumber(totals?.totalTokens);
          const summaryInput = optionalNumber(totals?.inputTokens);
          const summaryOutput = optionalNumber(totals?.outputTokens);
          const summaryRequests = optionalNumber(totals?.requests);
          const summaryRetries = optionalNumber(totals?.retries);
          const summaryErrors = optionalNumber(totals?.errors);
          const summarySpeed = optionalNumber(totals?.avgTokensPerSec);
          const summaryTtft = optionalNumber(totals?.avgTtftMs);
          const summaryCacheHit = cacheHitRate(optionalNumber(totals?.inputTokens), optionalNumber(totals?.cacheReadTokens));
          const summaryCacheRead = optionalNumber(totals?.cacheReadTokens);

          const handleSort = (key: UsageSortKey) => {
            if (usageSortKey.value === key) {
              usageSortDir.value = usageSortDir.value === "asc" ? "desc" : "asc";
            } else {
              usageSortKey.value = key;
              usageSortDir.value = key === "name" ? "asc" : "desc";
            }
          };

          const toggleRow = (id: string) => {
            usageExpandedRow.value = usageExpandedRow.value === id ? null : id;
          };

          const clearQuery = () => { usageQuery.value = ""; };
          const filteredRows = (query: string) =>
            buildUsageRows(buckets, planById, query, perspective, sortKey, sortDir);

          return (
                <div class="gw-usage gw-usage-layout">
                  <header class="gw-usage-header">
                    <div class="gw-usage-header-left">
                      <h2 class="gw-usage-title">Usage</h2>
                      <span class="gw-usage-health" aria-label="Requests, retries, and errors">
                        <span>Requests <strong>{formatCount(summaryRequests)}</strong></span>
                        <span class="gw-usage-health-sep" aria-hidden="true">·</span>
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
                            usageExpandedRow.value = null;
                            void actions.onRefresh();
                          }}
                        >{range}</button>
                      ))}
                    </div>
                  </header>

                  <UsageNotices data={data} selected={selected} />

                  {window ? (
                    <dl class="gw-usage-totals" aria-label="Usage totals">
                      <div class="gw-usage-total">
                        <dt class="gw-usage-total-label">Total Tokens</dt>
                        <dd class="gw-usage-total-primary" title={formatCount(summaryTokens)}>
                          <span class="gw-usage-total-value">{formatCompactTokens(summaryTokens)}</span>
                          <TokenSparkline points={usage?.trend?.current} />
                        </dd>
                        <dd class="gw-usage-total-sub">
                          <span class="gw-usage-sub-label">In / Out</span>
                          <span class="gw-usage-sub-value">
                            {formatCompactTokens(summaryInput)} / {formatCompactTokens(summaryOutput)}
                          </span>
                        </dd>
                      </div>

                      <div class="gw-usage-total">
                        <dt class="gw-usage-total-label">Generation Speed</dt>
                        <dd class="gw-usage-total-primary">
                          <span class="gw-usage-total-value">{formatSpeed(summarySpeed)}</span>
                        </dd>
                        <dd class="gw-usage-total-sub">
                          <span class="gw-usage-sub-label">TTFT</span>
                          <span class="gw-usage-sub-value">{formatDuration(summaryTtft)}</span>
                        </dd>
                      </div>

                      <div class="gw-usage-total">
                        <dt class="gw-usage-total-label">Cache Hit Rate</dt>
                        <dd class="gw-usage-total-primary">
                          <span class="gw-usage-total-value">{formatPercent(summaryCacheHit)}</span>
                        </dd>
                        <dd class="gw-usage-total-sub">
                          <span class="gw-usage-sub-label">Cache read</span>
                          <span class="gw-usage-sub-value" title={formatCount(summaryCacheRead)}>
                            {formatCompactTokens(summaryCacheRead)}
                          </span>
                        </dd>
                      </div>

                      <div class="gw-usage-total">
                        <dt class="gw-usage-total-label">API-Equivalent</dt>
                        <dd class="gw-usage-total-primary">
                          <span class="gw-usage-total-value">{hasPriced ? formatUsd(pricedSum) : "—"}</span>
                        </dd>
                        <dd class="gw-usage-total-sub">
                          <span class="gw-usage-sub-label">Coverage</span>
                          <span class="gw-usage-sub-value">{coverage.label}</span>
                        </dd>
                      </div>
                    </dl>
                  ) : null}

                  <section class="gw-usage-breakdown" aria-label="Usage breakdown">
                    <div class="gw-usage-breakdown-bar">
                      <div class="gw-usage-head-group">
                        <h3 class="gw-usage-section-title">Breakdown</h3>
                        <span class="gw-usage-count">
                          {mapSignal(usageQuery, query =>
                            query.trim() !== ""
                              ? `${filteredRows(query).length} / ${buckets.length}`
                              : `${buckets.length}`,
                          )}
                        </span>
                      </div>
                      <div class="gw-usage-head-controls">
                        <div class="gw-usage-search">
                          <input
                            type="search"
                            class="gw-usage-search-input"
                            aria-label="Filter plans or models"
                            placeholder="Filter plans or models…"
                            value={usageQuery.value}
                            ref={(input: HTMLInputElement) => {
                              if (input.value !== usageQuery.value) input.value = usageQuery.value;
                              return usageQuery.subscribe(next => {
                                if (input.value !== next) input.value = next;
                              });
                            }}
                            onInput={(e: Event) => {
                              usageQuery.value = (e.currentTarget as HTMLInputElement).value;
                            }}
                            onCompositionEnd={(e: CompositionEvent) => {
                              const next = (e.currentTarget as HTMLInputElement).value;
                              if (usageQuery.value !== next) usageQuery.value = next;
                            }}
                          />
                          {mapSignal(usageQuery, query =>
                            query.trim() !== "" ? (
                              <button
                                type="button"
                                class="gw-usage-search-clear"
                                aria-label="Clear search"
                                onClick={clearQuery}
                              >×</button>
                            ) : null,
                          )}
                        </div>
                        <div class="gw-usage-seg" role="group" aria-label="Primary dimension">
                          <button
                            type="button"
                            class={`gw-usage-seg-btn${perspective === "plans" ? " is-selected" : ""}`}
                            aria-pressed={perspective === "plans" ? "true" : "false"}
                            disabled={busy}
                            onClick={() => { usagePerspective.value = "plans"; }}
                          >Plans</button>
                          <button
                            type="button"
                            class={`gw-usage-seg-btn${perspective === "models" ? " is-selected" : ""}`}
                            aria-pressed={perspective === "models" ? "true" : "false"}
                            disabled={busy}
                            onClick={() => { usagePerspective.value = "models"; }}
                          >Models</button>
                        </div>
                      </div>
                    </div>

                    {buckets.length === 0 ? (
                      <p class="gw-empty">{emptyAnswer("Usage buckets", data.usageFreshness, gatewayOff)}</p>
                    ) : mapSignal(usageQuery, query => {
                      const rows = filteredRows(query);
                      if (rows.length === 0) {
                        return (
                          <p class="gw-usage-empty-filter">
                            No breakdown rows match “{query.trim()}”.{" "}
                            <button type="button" class="gw-usage-filter-clear" onClick={clearQuery}>Clear filter</button>
                          </p>
                        );
                      }
                      return (
                        <div class="gw-usage-list" role="table" aria-label="Usage breakdown">
                          <div class="gw-usage-list-head" role="row">
                            <SortButton
                              label={perspective === "models" ? "Model / Plan" : "Plan / Model"}
                              column="name"
                              activeKey={sortKey}
                              dir={sortDir}
                              align="start"
                              onSort={handleSort}
                            />
                            <SortButton label="Tokens" column="tokens" activeKey={sortKey} dir={sortDir} onSort={handleSort} />
                            <SortButton label="Requests" column="requests" activeKey={sortKey} dir={sortDir} onSort={handleSort} />
                            <SortButton label="Speed" column="speed" activeKey={sortKey} dir={sortDir} onSort={handleSort} />
                            <SortButton label="Cache" column="cache" activeKey={sortKey} dir={sortDir} onSort={handleSort} />
                            <SortButton label="Est. Cost" column="cost" activeKey={sortKey} dir={sortDir} onSort={handleSort} />
                          </div>
                          {mapSignal(usageExpandedRow, expandedId =>
                            rows.map(row => (
                              <BreakdownRow
                                key={row.id}
                                row={row}
                                perspective={perspective}
                                expanded={expandedId === row.id}
                                onToggle={toggleRow}
                              />
                            )),
                          )}
                        </div>
                      );
                    })}
                  </section>

                  <PricingDisclosure />
                </div>
              );
            }))));
}
