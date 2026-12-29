import { mapSignal, signal } from "meowjsx/signal";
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
  buildUsageGroups,
  cacheHitRate,
  filterAndSortDrilldownPairs,
  formatCompactTokens,
  formatCount,
  formatDuration,
  formatPercent,
  formatSpeed,
  nonNegative,
  optionalNumber,
  shareWidth,
  type UsageGroupItem,
  type UsagePairItem,
  type UsagePerspective,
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
export const usageDrillGroup = signal<string | null>(null);
export const usageDrillQuery = signal("");
export const usageDrillSortKey = signal<UsageSortKey>("tokens");
export const usageDrillSortDir = signal<UsageSortDir>("desc");
export const usageDetailPair = signal<string | null>(null);

interface SavedScrollState {
  container: HTMLElement | null;
  top: number;
}

let lastRootRowId: string | null = null;
let lastDrillPairId: string | null = null;
let savedRootScroll: SavedScrollState | null = null;

function findScrollParent(el: HTMLElement | null): HTMLElement | null {
  let cur = el?.parentElement ?? null;
  while (cur) {
    if (typeof getComputedStyle === "function") {
      const style = getComputedStyle(cur);
      if (/(auto|scroll)/.test(style.overflowY) && cur.scrollHeight > cur.clientHeight) {
        return cur;
      }
    }
    cur = cur.parentElement;
  }
  return null;
}

function captureRootScroll(sourceEl: HTMLElement | null) {
  if (typeof window === "undefined") return;
  const container = findScrollParent(sourceEl);
  savedRootScroll = {
    container,
    top: container ? container.scrollTop : window.scrollY,
  };
}

function restoreRowFocus(attr: "data-row-id" | "data-pair-id", targetId: string | null, scroll: SavedScrollState | null) {
  if (typeof document === "undefined") return;
  queueMicrotask(() => {
    if (scroll) {
      if (scroll.container && scroll.container.isConnected) {
        scroll.container.scrollTop = scroll.top;
      } else if (typeof window !== "undefined") {
        window.scrollTo({ top: scroll.top, behavior: "instant" as ScrollBehavior });
      }
    }
    if (!targetId) return;
    const candidates = document.querySelectorAll<HTMLElement>(`button[${attr}]`);
    for (const el of candidates) {
      if (el.getAttribute(attr) === targetId) {
        el.focus({ preventScroll: scroll !== null });
        if (scroll === null && typeof el.scrollIntoView === "function") {
          el.scrollIntoView({ block: "nearest" });
        }
        break;
      }
    }
  });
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

function formatPlanTitle(label: string, rawPlan: string | null): string {
  if (!rawPlan || rawPlan === label || label.endsWith(`(${rawPlan})`)) {
    return label;
  }
  return `${label} (${rawPlan})`;
}

function BreakdownTableHead({
  firstColumnLabel,
  sortKey,
  sortDir,
  onSort,
}: {
  firstColumnLabel: string;
  sortKey: UsageSortKey;
  sortDir: UsageSortDir;
  onSort(key: UsageSortKey): void;
}) {
  return (
    <div class="gw-usage-list-head" role="row">
      <SortButton
        label={firstColumnLabel}
        column="name"
        activeKey={sortKey}
        dir={sortDir}
        align="start"
        onSort={onSort}
      />
      <SortButton label="Tokens" column="tokens" activeKey={sortKey} dir={sortDir} onSort={onSort} />
      <SortButton label="Requests" column="requests" activeKey={sortKey} dir={sortDir} onSort={onSort} />
      <SortButton label="Speed" column="speed" activeKey={sortKey} dir={sortDir} onSort={onSort} />
      <SortButton label="Cache" column="cache" activeKey={sortKey} dir={sortDir} onSort={onSort} />
      <SortButton label="Est. Cost" column="cost" activeKey={sortKey} dir={sortDir} onSort={onSort} />
    </div>
  );
}

function BreakdownGroupRow({
  group,
  perspective,
  onSelect,
}: {
  key?: string;
  group: UsageGroupItem;
  perspective: UsagePerspective;
  onSelect(group: UsageGroupItem, e: MouseEvent): void;
}) {
  const singleChild = group.children.length === 1 ? group.children[0] : null;
  const primaryTitle = formatPlanTitle(group.primaryLabel, group.rawIdHint);
  const secondaryTitle = perspective === "models" && singleChild && singleChild.hasDistinctRawPlan
    ? formatPlanTitle(singleChild.planLabel, singleChild.rawPlan)
    : group.secondaryLabel;
  const costTitle = group.cost.status === "partial"
    ? `Partial estimate: ${group.cost.pricedCount} of ${group.cost.totalCount} priced`
    : group.cost.status === "unpriced"
      ? group.cost.basis
      : undefined;

  return (
    <div class="gw-usage-row-wrap" role="row">
      <button
        type="button"
        class="gw-usage-row"
        data-row-id={group.id}
        onClick={(e: MouseEvent) => onSelect(group, e)}
      >
        <span class="gw-usage-cell gw-usage-cell-identity">
          {perspective === "plans" ? (
            <span class="gw-usage-row-icon" aria-hidden="true">
              <PlanIcon plan={group.plan} id={group.rawPlan || undefined} size={16} />
            </span>
          ) : null}
          <span class="gw-usage-identity-line">
            <span class="gw-usage-identity-primary" title={primaryTitle}>{group.primaryLabel}</span>
            <span class="gw-usage-identity-meta" title={secondaryTitle}>{group.secondaryLabel}</span>
          </span>
        </span>

        <span class="gw-usage-cell gw-usage-cell-tokens" title={formatCount(group.totalTokens)}>
          <span class="gw-usage-bar-track" aria-hidden="true">
            <span class="gw-usage-bar-fill" style={{ width: shareWidth(group.share) }} />
          </span>
          <span class="gw-usage-num-strong">{formatCompactTokens(group.totalTokens)}</span>
          <span class="gw-usage-num-muted">{formatPercent(group.share)}</span>
        </span>

        <span class="gw-usage-cell gw-usage-cell-end">
          <span class="gw-usage-num">{formatCount(group.requests)}</span>
        </span>

        <span class="gw-usage-cell gw-usage-cell-end">
          <span class="gw-usage-num">{formatSpeed(group.speed)}</span>
        </span>

        <span class="gw-usage-cell gw-usage-cell-end">
          <span class="gw-usage-num">{formatPercent(group.cacheHit)}</span>
        </span>

        <span class="gw-usage-cell gw-usage-cell-end gw-usage-cell-cost" title={costTitle}>
          <span class={`gw-usage-num${group.cost.status === "unpriced" ? " is-unpriced" : ""}`}>
            {formatUsd(group.cost.usd)}
          </span>
          {group.cost.status === "partial" ? (
            <span class="gw-usage-cost-partial">{`${group.cost.pricedCount}/${group.cost.totalCount}`}</span>
          ) : null}
        </span>
      </button>
    </div>
  );
}

function BreakdownPairRow({
  pair,
  perspective,
  onSelect,
}: {
  key?: string;
  pair: UsagePairItem;
  perspective: UsagePerspective;
  onSelect(pair: UsagePairItem): void;
}) {
  const showPlan = perspective === "models" || perspective === "clients";
  const label = perspective === "clients"
    ? `${pair.planLabel} · ${pair.modelLabel}`
    : showPlan
      ? pair.planLabel
      : pair.modelLabel;
  const labelTitle = showPlan && pair.hasDistinctRawPlan
    ? formatPlanTitle(label, pair.rawPlan)
    : label;
  const costTitle = pair.cost.status === "unpriced" ? pair.cost.basis : undefined;

  return (
    <div class="gw-usage-row-wrap" role="row">
      <button
        type="button"
        class="gw-usage-row"
        data-pair-id={pair.id}
        onClick={() => onSelect(pair)}
      >
        <span class="gw-usage-cell gw-usage-cell-identity">
          {showPlan ? (
            <span class="gw-usage-row-icon" aria-hidden="true">
              <PlanIcon plan={pair.plan} id={pair.rawPlan || undefined} size={16} />
            </span>
          ) : null}
          <span class="gw-usage-identity-line">
            <span class="gw-usage-identity-primary" title={labelTitle}>{label}</span>
          </span>
        </span>

        <span class="gw-usage-cell gw-usage-cell-tokens" title={formatCount(pair.totalTokens)}>
          <span class="gw-usage-bar-track" aria-hidden="true">
            <span class="gw-usage-bar-fill" style={{ width: shareWidth(pair.share) }} />
          </span>
          <span class="gw-usage-num-strong">{formatCompactTokens(pair.totalTokens)}</span>
          <span class="gw-usage-num-muted">{formatPercent(pair.share)}</span>
        </span>

        <span class="gw-usage-cell gw-usage-cell-end">
          <span class="gw-usage-num">{formatCount(pair.requests)}</span>
        </span>

        <span class="gw-usage-cell gw-usage-cell-end">
          <span class="gw-usage-num">{formatSpeed(pair.speed)}</span>
        </span>

        <span class="gw-usage-cell gw-usage-cell-end">
          <span class="gw-usage-num">{formatPercent(pair.cacheHit)}</span>
        </span>

        <span class="gw-usage-cell gw-usage-cell-end gw-usage-cell-cost" title={costTitle}>
          <span class={`gw-usage-num${pair.cost.status === "priced" ? "" : " is-unpriced"}`}>
            {formatUsd(pair.cost.usd)}
          </span>
        </span>
      </button>
    </div>
  );
}

function PairDetailView({ pair }: { pair: UsagePairItem }) {
  const errors = pair.errors;
  const planTitle = formatPlanTitle(pair.planLabel, pair.hasDistinctRawPlan ? pair.rawPlan : null);

  return (
    <div
      class="gw-usage-detail"
      role="region"
      aria-label={`Details for ${pair.planLabel} ${pair.modelLabel}`}
    >
      <div class="gw-usage-detail-head">
        <div class="gw-usage-detail-identity">
          <span class="gw-usage-row-icon" aria-hidden="true">
            <PlanIcon plan={pair.plan} id={pair.rawPlan || undefined} size={16} />
          </span>
          <span class="gw-usage-detail-plan" title={planTitle}>{pair.planLabel}</span>
          <span class="gw-usage-crumb-sep" aria-hidden="true">·</span>
          <span class="gw-usage-detail-model" title={pair.modelLabel}>{pair.modelLabel}</span>
        </div>
        <span class="gw-usage-detail-share">{formatPercent(pair.share)} of window</span>
      </div>

      <dl class="gw-usage-detail-summary">
        <div class="gw-usage-detail-kpi">
          <dt>Total Tokens</dt>
          <dd title={formatCount(pair.totalTokens)}>{formatCompactTokens(pair.totalTokens)}</dd>
        </div>
        <div class="gw-usage-detail-kpi">
          <dt>Requests</dt>
          <dd>{formatCount(pair.requests)}</dd>
        </div>
        <div class="gw-usage-detail-kpi">
          <dt>Speed</dt>
          <dd>{formatSpeed(pair.speed)}</dd>
        </div>
        <div class="gw-usage-detail-kpi">
          <dt>TTFT</dt>
          <dd>{formatDuration(pair.ttft)}</dd>
        </div>
        <div class="gw-usage-detail-kpi">
          <dt>Cache Hit</dt>
          <dd>{formatPercent(pair.cacheHit)}</dd>
        </div>
        <div class="gw-usage-detail-kpi">
          <dt>Est. Cost</dt>
          <dd class={pair.cost.status === "priced" ? undefined : "is-unpriced"}>{formatUsd(pair.cost.usd)}</dd>
        </div>
      </dl>

      <dl class="gw-usage-detail-grid">
        <div class="gw-usage-detail-item">
          <dt>Input</dt>
          <dd>{formatCount(pair.inputTokens)}</dd>
        </div>
        <div class="gw-usage-detail-item">
          <dt>Output</dt>
          <dd>{formatCount(pair.outputTokens)}</dd>
        </div>
        <div class="gw-usage-detail-item">
          <dt>Cache Read</dt>
          <dd>{formatCount(pair.cacheReadTokens)}</dd>
        </div>
        <div class="gw-usage-detail-item">
          <dt>Cache Write</dt>
          <dd>{formatCount(pair.cacheWriteTokens)}</dd>
        </div>
        <div class="gw-usage-detail-item">
          <dt>Reasoning</dt>
          <dd>{formatCount(pair.reasoningTokens)}</dd>
        </div>
        <div class="gw-usage-detail-item">
          <dt>Retries</dt>
          <dd>{formatCount(pair.retries)}</dd>
        </div>
        <div class="gw-usage-detail-item">
          <dt>Errors</dt>
          <dd class={errors !== null && errors > 0 ? "is-error" : undefined}>{formatCount(errors)}</dd>
        </div>
        <div class="gw-usage-detail-item">
          <dt>Avg Duration</dt>
          <dd>{formatDuration(pair.duration)}</dd>
        </div>
      </dl>

      <div class="gw-usage-detail-basis">
        {pair.bucket.client ? (
          <span class="gw-usage-detail-meta">
            <span class="gw-usage-detail-basis-label">Client</span>
            <code class="gw-usage-raw-id">{pair.clientLabel}{pair.clientId !== "unknown" && pair.clientId.toLowerCase() !== pair.clientLabel.toLowerCase() ? ` (${pair.clientId})` : ""}</code>
          </span>
        ) : null}
        {pair.rawPlan ? (
          <span class="gw-usage-detail-meta">
            <span class="gw-usage-detail-basis-label">Plan ID</span>
            <code class="gw-usage-raw-id">{pair.rawPlan}</code>
          </span>
        ) : null}
        <span class="gw-usage-detail-meta">
          <span class="gw-usage-detail-basis-label">Model</span>
          <code class="gw-usage-raw-id">{pair.modelLabel}</code>
        </span>
        <span class="gw-usage-detail-meta">
          <span class="gw-usage-detail-basis-label">Pricing basis</span>
          <span>{pair.cost.basis}</span>
        </span>
      </div>
    </div>
  );
}

function PricingDisclosure() {
  return (
    <details class="gw-usage-disclosure">
      <summary>API-equivalent methodology &amp; rate sources · as of {pricingAsOf}</summary>
      <p>
        Estimates use explicitly configured model pricing from gateway config when present, falling back to
        fixed public direct standard API rates (USD per 1M tokens) matched by exact model ID;
        unknown models are Unpriced. Subscription and token-pack plans are valued at API-equivalent rates,
        not actual billing. Excludes cloud provider markups, batch discounts, long-context surcharges, and tool fees.
        OpenAI inputTokens already excludes cached reads and outputTokens includes reasoning tokens;
        Claude output tokens include reasoning tokens; Claude 5-minute cache writes assume a 1.25× input price.
        Public reference rates as of {pricingAsOf}.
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

function SearchBox({
  querySignal,
  placeholder,
  ariaLabel,
}: {
  querySignal: typeof usageQuery;
  placeholder: string;
  ariaLabel: string;
}) {
  return (
    <div class="gw-usage-search">
      <input
        type="search"
        class="gw-usage-search-input"
        aria-label={ariaLabel}
        placeholder={placeholder}
        value={querySignal.value}
        ref={(input: HTMLInputElement) => {
          if (input.value !== querySignal.value) input.value = querySignal.value;
          return querySignal.subscribe(next => {
            if (input.value !== next) input.value = next;
          });
        }}
        onInput={(e: Event) => {
          querySignal.value = (e.currentTarget as HTMLInputElement).value;
        }}
        onCompositionEnd={(e: CompositionEvent) => {
          const next = (e.currentTarget as HTMLInputElement).value;
          if (querySignal.value !== next) querySignal.value = next;
        }}
      />
      {mapSignal(querySignal, query =>
        query.trim() !== "" ? (
          <button
            type="button"
            class="gw-usage-search-clear"
            aria-label="Clear search"
            onClick={() => { querySignal.value = ""; }}
          >×</button>
        ) : null,
      )}
    </div>
  );
}

export function GatewayUsage({ data, actions, busy }: {
  data: GatewaySnapshot;
  actions: GatewayCallbacks;
  busy: boolean;
}) {
  return mapSignal(usageWindow, selected =>
    mapSignal(usagePerspective, perspective =>
      mapSignal(usageDrillGroup, drillGroupId =>
        mapSignal(usageDetailPair, detailPairId => {
          const usage = data.usage;
          const window = usage?.window || "";
          const buckets = usage?.buckets ?? [];
          const activeBuckets = perspective === "clients"
            ? (Array.isArray(usage?.clientBuckets) && usage.clientBuckets.length > 0 ? usage.clientBuckets : buckets)
            : buckets;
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

          const allUnfilteredGroups = buildUsageGroups(activeBuckets, planById, "", perspective, "tokens", "desc").groups;
          const activeDrillGroup = drillGroupId
            ? (allUnfilteredGroups.find(g => g.id === drillGroupId) ?? null)
            : null;
          const activeDetailPair = detailPairId
            ? (allUnfilteredGroups.flatMap(g => g.children).find(p => p.id === detailPairId) ?? null)
            : null;

          const rootLabel = perspective === "plans" ? "Plans" : perspective === "models" ? "Models" : "Clients";

          const handleRootSort = (key: UsageSortKey) => {
            if (usageSortKey.value === key) {
              usageSortDir.value = usageSortDir.value === "asc" ? "desc" : "asc";
            } else {
              usageSortKey.value = key;
              usageSortDir.value = key === "name" ? "asc" : "desc";
            }
          };

          const handleDrillSort = (key: UsageSortKey) => {
            if (usageDrillSortKey.value === key) {
              usageDrillSortDir.value = usageDrillSortDir.value === "asc" ? "desc" : "asc";
            } else {
              usageDrillSortKey.value = key;
              usageDrillSortDir.value = key === "name" ? "asc" : "desc";
            }
          };

          const openGroup = (group: UsageGroupItem, e: MouseEvent) => {
            lastRootRowId = group.id;
            captureRootScroll((e?.currentTarget as HTMLElement | null) ?? null);
            if (group.children.length === 1) {
              usageDrillGroup.value = null;
              usageDetailPair.value = group.children[0].id;
              return;
            }
            usageDetailPair.value = null;
            usageDrillQuery.value = "";
            usageDrillSortKey.value = usageSortKey.value;
            usageDrillSortDir.value = usageSortDir.value;
            usageDrillGroup.value = group.id;
          };

          const openPair = (pair: UsagePairItem) => {
            lastDrillPairId = pair.id;
            usageDetailPair.value = pair.id;
          };

          const goRoot = () => {
            const focusId = lastRootRowId;
            const scroll = savedRootScroll;
            usageDetailPair.value = null;
            usageDrillGroup.value = null;
            usageDrillQuery.value = "";
            restoreRowFocus("data-row-id", focusId, scroll);
          };

          const goDrilldown = () => {
            const focusId = lastDrillPairId;
            usageDetailPair.value = null;
            restoreRowFocus("data-pair-id", focusId, null);
          };

          const stepBack = () => {
            if (usageDetailPair.value !== null) {
              if (usageDrillGroup.value !== null) {
                goDrilldown();
              } else {
                goRoot();
              }
              return;
            }
            if (usageDrillGroup.value !== null) {
              goRoot();
            }
          };

          const switchPerspective = (next: UsagePerspective) => {
            if (usagePerspective.value === next) return;
            usagePerspective.value = next;
            usageDrillGroup.value = null;
            usageDrillQuery.value = "";
            usageDetailPair.value = null;
            lastRootRowId = null;
            lastDrillPairId = null;
            savedRootScroll = null;
          };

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
                        usageDrillGroup.value = null;
                        usageDrillQuery.value = "";
                        usageDetailPair.value = null;
                        lastRootRowId = null;
                        lastDrillPairId = null;
                        savedRootScroll = null;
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

              <section
                class="gw-usage-breakdown"
                aria-label="Usage breakdown"
                ref={() => {
                  if (typeof globalThis.addEventListener !== "function") return;
                  const onKeyDown = (e: KeyboardEvent) => {
                    if (e.key !== "Escape") return;
                    if (usageDetailPair.value === null && usageDrillGroup.value === null) return;
                    const active = typeof document !== "undefined" ? document.activeElement : null;
                    if (active instanceof HTMLInputElement && active.value !== "") return;
                    e.preventDefault();
                    stepBack();
                  };
                  globalThis.addEventListener("keydown", onKeyDown);
                  return () => globalThis.removeEventListener("keydown", onKeyDown);
                }}
              >
                <div class="gw-usage-breakdown-bar">
                  <div class="gw-usage-head-group">
                    {activeDetailPair ? (
                      <nav class="gw-usage-breadcrumb" aria-label="Breakdown navigation">
                        <button type="button" class="gw-usage-crumb-btn" data-crumb="root" onClick={goRoot}>
                          {rootLabel}
                        </button>
                        <span class="gw-usage-crumb-sep" aria-hidden="true">›</span>
                        {activeDrillGroup ? (
                          <>
                            <button type="button" class="gw-usage-crumb-btn" data-crumb="group" onClick={goDrilldown}>
                              {activeDrillGroup.primaryLabel}
                            </button>
                            <span class="gw-usage-crumb-sep" aria-hidden="true">›</span>
                            <span class="gw-usage-crumb-current">
                              {perspective === "plans"
                                ? activeDetailPair.modelLabel
                                : perspective === "models"
                                  ? activeDetailPair.planLabel
                                  : `${activeDetailPair.planLabel} · ${activeDetailPair.modelLabel}`}
                            </span>
                          </>
                        ) : (
                          <span class="gw-usage-crumb-current">
                            {perspective === "plans"
                              ? activeDetailPair.planLabel
                              : perspective === "models"
                                ? activeDetailPair.modelLabel
                                : activeDetailPair.clientLabel}
                          </span>
                        )}
                      </nav>
                    ) : activeDrillGroup ? (
                      <>
                        <nav class="gw-usage-breadcrumb" aria-label="Breakdown navigation">
                          <button type="button" class="gw-usage-crumb-btn" data-crumb="root" onClick={goRoot}>
                            {rootLabel}
                          </button>
                          <span class="gw-usage-crumb-sep" aria-hidden="true">›</span>
                          <span
                            class="gw-usage-crumb-current"
                            title={formatPlanTitle(activeDrillGroup.primaryLabel, activeDrillGroup.rawIdHint)}
                          >
                            {perspective === "plans" ? (
                              <span class="gw-usage-crumb-icon" aria-hidden="true">
                                <PlanIcon plan={activeDrillGroup.plan} id={activeDrillGroup.rawPlan || undefined} size={15} />
                              </span>
                            ) : null}
                            <span>{activeDrillGroup.primaryLabel}</span>
                          </span>
                        </nav>
                        <span class="gw-usage-count">
                          {mapSignal(usageDrillQuery, query => {
                            const res = filterAndSortDrilldownPairs(
                              activeDrillGroup,
                              query,
                              usageDrillSortKey.value,
                              usageDrillSortDir.value,
                            );
                            return query.trim() !== ""
                              ? `${res.pairs.length} / ${res.totalPairCount}`
                              : `${res.totalPairCount}`;
                          })}
                        </span>
                      </>
                    ) : (
                      <>
                        <h3 class="gw-usage-section-title">Breakdown</h3>
                        <span class="gw-usage-count">
                          {mapSignal(usageQuery, query => {
                            const res = buildUsageGroups(
                              activeBuckets,
                              planById,
                              query,
                              perspective,
                              usageSortKey.value,
                              usageSortDir.value,
                            );
                            return query.trim() !== ""
                              ? `${res.groups.length} / ${res.totalGroupCount}`
                              : `${res.totalGroupCount}`;
                          })}
                        </span>
                      </>
                    )}
                  </div>

                  <div class="gw-usage-head-controls">
                    {activeDetailPair ? null : activeDrillGroup ? (
                      <SearchBox
                        querySignal={usageDrillQuery}
                        placeholder={perspective === "plans" ? "Filter models…" : perspective === "models" ? "Filter plans…" : "Filter plans or models…"}
                        ariaLabel={perspective === "plans" ? "Filter models" : perspective === "models" ? "Filter plans" : "Filter plans or models"}
                      />
                    ) : (
                      <SearchBox
                        querySignal={usageQuery}
                        placeholder={perspective === "clients" ? "Filter clients…" : "Filter plans or models…"}
                        ariaLabel={perspective === "clients" ? "Filter clients" : "Filter plans or models"}
                      />
                    )}
                    <div class="gw-usage-seg" role="group" aria-label="Primary dimension">
                      <button
                        type="button"
                        class={`gw-usage-seg-btn${perspective === "plans" ? " is-selected" : ""}`}
                        aria-pressed={perspective === "plans" ? "true" : "false"}
                        disabled={busy}
                        onClick={() => switchPerspective("plans")}
                      >Plans</button>
                      <button
                        type="button"
                        class={`gw-usage-seg-btn${perspective === "models" ? " is-selected" : ""}`}
                        aria-pressed={perspective === "models" ? "true" : "false"}
                        disabled={busy}
                        onClick={() => switchPerspective("models")}
                      >Models</button>
                      <button
                        type="button"
                        class={`gw-usage-seg-btn${perspective === "clients" ? " is-selected" : ""}`}
                        aria-pressed={perspective === "clients" ? "true" : "false"}
                        disabled={busy}
                        onClick={() => switchPerspective("clients")}
                      >Clients</button>
                    </div>
                  </div>
                </div>

                {activeBuckets.length === 0 ? (
                  <p class="gw-empty">{emptyAnswer("Usage buckets", data.usageFreshness, gatewayOff)}</p>
                ) : activeDetailPair ? (
                  <PairDetailView pair={activeDetailPair} />
                ) : activeDrillGroup ? (
                  mapSignal(usageDrillSortKey, drillSortKey =>
                    mapSignal(usageDrillSortDir, drillSortDir =>
                      mapSignal(usageDrillQuery, query => {
                        const { pairs } = filterAndSortDrilldownPairs(
                          activeDrillGroup,
                          query,
                          drillSortKey,
                          drillSortDir,
                        );
                        if (pairs.length === 0) {
                          return (
                            <p class="gw-usage-empty-filter">
                              No breakdown rows match “{query.trim()}”.{" "}
                              <button
                                type="button"
                                class="gw-usage-filter-clear"
                                onClick={() => { usageDrillQuery.value = ""; }}
                              >Clear filter</button>
                            </p>
                          );
                        }
                        return (
                          <div
                            class="gw-usage-list"
                            role="table"
                            aria-label={perspective === "plans"
                              ? `Models for ${activeDrillGroup.primaryLabel}`
                              : perspective === "models"
                                ? `Plans for ${activeDrillGroup.primaryLabel}`
                                : `Usage for ${activeDrillGroup.primaryLabel}`}
                          >
                            <BreakdownTableHead
                              firstColumnLabel={perspective === "plans" ? "Model" : perspective === "models" ? "Plan" : "Plan · Model"}
                              sortKey={drillSortKey}
                              sortDir={drillSortDir}
                              onSort={handleDrillSort}
                            />
                            {pairs.map(pair => (
                              <BreakdownPairRow
                                key={pair.id}
                                pair={pair}
                                perspective={perspective}
                                onSelect={openPair}
                              />
                            ))}
                          </div>
                        );
                      }),
                    ),
                  )
                ) : (
                  mapSignal(usageSortKey, sortKey =>
                    mapSignal(usageSortDir, sortDir =>
                      mapSignal(usageQuery, query => {
                        const { groups } = buildUsageGroups(
                          activeBuckets,
                          planById,
                          query,
                          perspective,
                          sortKey,
                          sortDir,
                        );
                        if (groups.length === 0) {
                          return (
                            <p class="gw-usage-empty-filter">
                              No breakdown rows match “{query.trim()}”.{" "}
                              <button
                                type="button"
                                class="gw-usage-filter-clear"
                                onClick={() => { usageQuery.value = ""; }}
                              >Clear filter</button>
                            </p>
                          );
                        }
                        return (
                          <div class="gw-usage-list" role="table" aria-label="Usage breakdown">
                            <BreakdownTableHead
                              firstColumnLabel={perspective === "models" ? "Model" : perspective === "clients" ? "Client" : "Plan"}
                              sortKey={sortKey}
                              sortDir={sortDir}
                              onSort={handleRootSort}
                            />
                            {groups.map(group => (
                              <BreakdownGroupRow
                                key={group.id}
                                group={group}
                                perspective={perspective}
                                onSelect={openGroup}
                              />
                            ))}
                          </div>
                        );
                      }),
                    ),
                  )
                )}
              </section>

              <PricingDisclosure />
            </div>
          );
        }))));
}
