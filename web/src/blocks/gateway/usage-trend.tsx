import { derived, signal, unwrap, type MaybeSignal } from "meowjsx/signal";
import type { Freshness, UsagePoint, UsageTrend } from "../../gateway-contract";

export type TrendMetric = "requests" | "totalTokens";

export interface PlotPoint {
  readonly x: number;
  readonly y: number;
}

export interface ValidatedTrend {
  readonly startMs: number;
  readonly stepMs: number;
  readonly current: readonly UsagePoint[];
  readonly previous?: readonly UsagePoint[];
}

export interface TrendDelta {
  readonly kind: "percent" | "new" | "none";
  readonly ratio: number | null;
  readonly label: string;
}

/** Selected trend series metric on Gateway Overview. */
export const trendMetric = signal<TrendMetric>("requests");

/** Active inspected bucket index (pointer hover or keyboard focus), or null when idle. */
export const activeTrendIndex = signal<number | null>(null);

export function setTrendMetric(metric: TrendMetric) {
  if (trendMetric.value === metric) return;
  trendMetric.value = metric;
}

export function resetTrendInspection() {
  activeTrendIndex.value = null;
}

const fullCount = new Intl.NumberFormat();
const compactCount = new Intl.NumberFormat(undefined, { notation: "compact", maximumFractionDigits: 1 });
const deltaPercent = new Intl.NumberFormat(undefined, {
  style: "percent",
  minimumFractionDigits: 0,
  maximumFractionDigits: 1,
});
const timeFmt = new Intl.DateTimeFormat(undefined, { hour: "2-digit", minute: "2-digit", hour12: false });
const dateFmt = new Intl.DateTimeFormat(undefined, { month: "short", day: "numeric" });
const dateTimeFmt = new Intl.DateTimeFormat(undefined, {
  month: "short",
  day: "numeric",
  hour: "2-digit",
  minute: "2-digit",
  hour12: false,
});

function safeCount(value: number | undefined): number {
  return typeof value === "number" && Number.isFinite(value) && value > 0 ? value : 0;
}

function sanitizePoint(point: UsagePoint | undefined): UsagePoint {
  return {
    requests: safeCount(point?.requests),
    errors: safeCount(point?.errors),
    totalTokens: safeCount(point?.totalTokens),
    retries: safeCount(point?.retries),
  };
}

/** Validate an incoming trend payload so invalid or incomplete data never renders a fake chart. */
export function validateUsageTrend(trend: UsageTrend | undefined): ValidatedTrend | null {
  if (!trend) return null;
  if (!Number.isFinite(trend.startMs) || !Number.isFinite(trend.stepMs) || trend.stepMs <= 0) {
    return null;
  }
  if (!Array.isArray(trend.current) || trend.current.length === 0) {
    return null;
  }
  const current = trend.current.map(sanitizePoint);
  const hasUsablePrevious =
    Array.isArray(trend.previous) &&
    trend.previous.length === current.length &&
    trend.previous.length > 0;
  const previous = hasUsablePrevious ? trend.previous!.map(sanitizePoint) : undefined;
  return { startMs: trend.startMs, stepMs: trend.stepMs, current, previous };
}

export function sumTrendMetric(points: readonly UsagePoint[], metric: TrendMetric): number {
  let total = 0;
  for (const point of points) {
    total += safeCount(point[metric]);
  }
  return total;
}

export function computeTrendDelta(
  currentTotal: number,
  previousTotal: number,
  hasPrevious: boolean,
): TrendDelta {
  if (!hasPrevious) {
    return { kind: "none", ratio: null, label: "" };
  }
  const current = safeCount(currentTotal);
  const previous = safeCount(previousTotal);
  if (previous <= 0) {
    if (current > 0) {
      return { kind: "new", ratio: null, label: "New vs prior" };
    }
    return { kind: "percent", ratio: 0, label: "0% vs prior" };
  }
  const ratio = (current - previous) / previous;
  const abs = Math.abs(ratio);
  if (abs < 0.0005) {
    return { kind: "percent", ratio: 0, label: "0% vs prior" };
  }
  const sign = ratio > 0 ? "+" : "−";
  return { kind: "percent", ratio, label: `${sign}${deltaPercent.format(abs)} vs prior` };
}

/** Pick a calm, readable ceiling value for Y-axis ticks. */
export function niceChartCeiling(maxValue: number): number {
  const safeMax = safeCount(maxValue);
  if (safeMax <= 0) return 1;
  const exponent = Math.floor(Math.log10(safeMax));
  const magnitude = 10 ** exponent;
  const fraction = safeMax / magnitude;
  let nice: number;
  if (fraction <= 1) nice = 1;
  else if (fraction <= 1.5) nice = 1.5;
  else if (fraction <= 2) nice = 2;
  else if (fraction <= 2.5) nice = 2.5;
  else if (fraction <= 3) nice = 3;
  else if (fraction <= 4) nice = 4;
  else if (fraction <= 5) nice = 5;
  else if (fraction <= 6) nice = 6;
  else if (fraction <= 8) nice = 8;
  else nice = 10;
  return nice * magnitude;
}

/**
 * Build a Fritsch-Carlson monotone cubic Hermite SVG path.
 * Strictly preserves monotonicity on every interval so the curve never dips
 * below 0 or overshoots adjacent peaks or valleys.
 */
export function buildMonotonePath(points: readonly PlotPoint[]): string {
  const n = points.length;
  if (n === 0) return "";
  const fmt = (v: number) => (Math.round(v * 100) / 100).toString();
  if (n === 1) {
    return `M ${fmt(points[0].x)} ${fmt(points[0].y)}`;
  }
  if (n === 2) {
    return `M ${fmt(points[0].x)} ${fmt(points[0].y)} L ${fmt(points[1].x)} ${fmt(points[1].y)}`;
  }

  const dx: number[] = new Array(n - 1);
  const dy: number[] = new Array(n - 1);
  const slopes: number[] = new Array(n - 1);
  for (let i = 0; i < n - 1; i += 1) {
    dx[i] = points[i + 1].x - points[i].x;
    dy[i] = points[i + 1].y - points[i].y;
    slopes[i] = dx[i] !== 0 ? dy[i] / dx[i] : 0;
  }

  const tangents: number[] = new Array(n);
  tangents[0] = slopes[0];
  tangents[n - 1] = slopes[n - 2];
  for (let i = 1; i < n - 1; i += 1) {
    if (slopes[i - 1] === 0 || slopes[i] === 0 || (slopes[i - 1] > 0) !== (slopes[i] > 0)) {
      tangents[i] = 0;
    } else {
      tangents[i] = (slopes[i - 1] + slopes[i]) / 2;
    }
  }

  for (let i = 0; i < n - 1; i += 1) {
    if (slopes[i] === 0) {
      tangents[i] = 0;
      tangents[i + 1] = 0;
      continue;
    }
    const alpha = tangents[i] / slopes[i];
    const beta = tangents[i + 1] / slopes[i];
    const sumSq = alpha * alpha + beta * beta;
    if (sumSq > 9) {
      const tau = 3 / Math.sqrt(sumSq);
      tangents[i] = tau * alpha * slopes[i];
      tangents[i + 1] = tau * beta * slopes[i];
    }
  }

  const segments: string[] = [`M ${fmt(points[0].x)} ${fmt(points[0].y)}`];
  for (let i = 0; i < n - 1; i += 1) {
    const p0 = points[i];
    const p1 = points[i + 1];
    const step = dx[i] / 3;
    const minY = Math.min(p0.y, p1.y);
    const maxY = Math.max(p0.y, p1.y);
    const c1x = p0.x + step;
    const c1y = Math.max(minY, Math.min(maxY, p0.y + tangents[i] * step));
    const c2x = p1.x - step;
    const c2y = Math.max(minY, Math.min(maxY, p1.y - tangents[i + 1] * step));
    segments.push(
      `C ${fmt(c1x)} ${fmt(c1y)}, ${fmt(c2x)} ${fmt(c2y)}, ${fmt(p1.x)} ${fmt(p1.y)}`,
    );
  }
  return segments.join(" ");
}

export function buildAreaPath(
  points: readonly PlotPoint[],
  linePath: string,
  baselineY: number,
): string {
  if (points.length === 0 || !linePath) return "";
  const fmt = (v: number) => (Math.round(v * 100) / 100).toString();
  const first = points[0];
  const last = points[points.length - 1];
  return `${linePath} L ${fmt(last.x)} ${fmt(baselineY)} L ${fmt(first.x)} ${fmt(baselineY)} Z`;
}

export function formatBucketTick(startMs: number, stepMs: number, index: number, window: string): string {
  const ts = new Date(startMs + index * stepMs);
  if (window === "7d") return dateFmt.format(ts);
  return timeFmt.format(ts);
}

export function formatBucketRange(startMs: number, stepMs: number, index: number, window: string): string {
  const begin = new Date(startMs + index * stepMs);
  const end = new Date(startMs + (index + 1) * stepMs);
  if (window === "7d") {
    return `${dateTimeFmt.format(begin)}–${timeFmt.format(end)}`;
  }
  return `${timeFmt.format(begin)}–${timeFmt.format(end)}`;
}

function formatMetricCompact(value: number, metric: TrendMetric): string {
  if (metric === "totalTokens") return compactCount.format(safeCount(value));
  return safeCount(value) >= 10_000 ? compactCount.format(safeCount(value)) : fullCount.format(safeCount(value));
}

function formatMetricFull(value: number, metric: TrendMetric): string {
  return metric === "totalTokens"
    ? `${fullCount.format(safeCount(value))} tok`
    : `${fullCount.format(safeCount(value))} req`;
}

function pickTickIndices(count: number, maxTicks = 5): number[] {
  if (count <= 0) return [];
  if (count === 1) return [0];
  const desired = Math.min(maxTicks, count);
  const indices: number[] = [];
  for (let i = 0; i < desired; i += 1) {
    const raw = Math.round((i * (count - 1)) / (desired - 1));
    if (indices.length === 0 || indices[indices.length - 1] !== raw) {
      indices.push(raw);
    }
  }
  return indices;
}

const CHART_WIDTH = 680;
const CHART_HEIGHT = 216;
const PAD_LEFT = 46;
const PAD_RIGHT = 14;
const PAD_TOP = 16;
const PAD_BOTTOM = 28;
const PLOT_WIDTH = CHART_WIDTH - PAD_LEFT - PAD_RIGHT;
const PLOT_HEIGHT = CHART_HEIGHT - PAD_TOP - PAD_BOTTOM;
const BASELINE_Y = PAD_TOP + PLOT_HEIGHT;

export function MetricToggle() {
  return (
    <div class="gw-trend-metrics" role="group" aria-label="Trend metric">
      <button
        type="button"
        class={derived(() => `gw-trend-metric-btn${trendMetric.value === "requests" ? " is-selected" : ""}`)}
        aria-pressed={derived(() => (trendMetric.value === "requests" ? "true" : "false"))}
        onClick={() => setTrendMetric("requests")}
      >
        Requests
      </button>
      <button
        type="button"
        class={derived(() => `gw-trend-metric-btn${trendMetric.value === "totalTokens" ? " is-selected" : ""}`)}
        aria-pressed={derived(() => (trendMetric.value === "totalTokens" ? "true" : "false"))}
        onClick={() => setTrendMetric("totalTokens")}
      >
        Tokens
      </button>
    </div>
  );
}

export function UsageTrendChart({
  window: windowInput,
  trend: trendInput,
  usageFreshness: freshnessInput,
}: {
  window: MaybeSignal<string>;
  trend?: MaybeSignal<UsageTrend | undefined>;
  usageFreshness: MaybeSignal<Freshness>;
}) {
  return derived(() => {
    const metric = trendMetric.value;
    const window = unwrap(windowInput);
    const trend = unwrap(trendInput);
    const usageFreshness = unwrap(freshnessInput);
    const validated = validateUsageTrend(trend);
    const metricLabel = metric === "totalTokens" ? "tokens" : "requests";
    const metricUnit = metric === "totalTokens" ? "tok" : "req";

    if (!trend) {
      return (
        <div class="gw-trend-fallback" role="status">
          <p class="gw-trend-fallback-title">Trend series unavailable</p>
          <p class="gw-trend-fallback-note">
            This crabbrod response did not include time-series trend buckets. Totals above reflect the confirmed {window} answer.
          </p>
        </div>
      );
    }

    if (!validated) {
      return (
        <div class="gw-trend-fallback" role="status">
          <p class="gw-trend-fallback-title">No usage trend in this window</p>
          <p class="gw-trend-fallback-note">
            No time-series buckets were recorded for the confirmed {window} window.
          </p>
        </div>
      );
    }

    const { startMs, stepMs, current, previous } = validated;
    const currentTotal = sumTrendMetric(current, metric);
    const previousTotal = previous ? sumTrendMetric(previous, metric) : 0;
    const delta = computeTrendDelta(currentTotal, previousTotal, Boolean(previous));
    const maxCurrent = Math.max(0, ...current.map(p => p[metric]));
    const maxPrevious = previous ? Math.max(0, ...previous.map(p => p[metric])) : 0;
    const rawMax = Math.max(maxCurrent, maxPrevious);
    const allZero = rawMax <= 0;
    const ceiling = allZero ? 1 : niceChartCeiling(rawMax);
    const gridTicks = allZero ? [0] : [0, ceiling / 3, (ceiling * 2) / 3, ceiling];

    const pointCount = current.length;
    const xAt = (index: number): number =>
      pointCount <= 1
        ? PAD_LEFT + PLOT_WIDTH / 2
        : PAD_LEFT + (index / (pointCount - 1)) * PLOT_WIDTH;
    const yAt = (value: number): number => {
      const clamped = Math.max(0, Math.min(ceiling, value));
      return BASELINE_Y - (clamped / ceiling) * PLOT_HEIGHT;
    };

    const currentPoints: PlotPoint[] = current.map((point, index) => ({
      x: xAt(index),
      y: yAt(point[metric]),
    }));
    const previousPoints: PlotPoint[] | null = previous
      ? previous.map((point, index) => ({ x: xAt(index), y: yAt(point[metric]) }))
      : null;

    const currentLinePath = buildMonotonePath(currentPoints);
    const currentAreaPath = buildAreaPath(currentPoints, currentLinePath, BASELINE_Y);
    const previousLinePath = previousPoints ? buildMonotonePath(previousPoints) : "";
    const endpoint = currentPoints[currentPoints.length - 1];
    const tickIndices = pickTickIndices(pointCount, 5);
    const gradientId = `gw-trend-fill-${metric}-${window}`;

    let svgEl: Element | null = null;
    const setIndexFromClientX = (clientX: number, target: EventTarget | null) => {
      const svg = svgEl ?? (target instanceof Element ? (target.querySelector("svg") ?? target.closest("svg")) : null);
      if (!svg) return;
      const rect = svg.getBoundingClientRect();
      if (rect.width <= 0) return;
      const viewX = ((clientX - rect.left) / rect.width) * CHART_WIDTH;
      const ratio = Math.max(0, Math.min(1, (viewX - PAD_LEFT) / PLOT_WIDTH));
      const nearest = pointCount <= 1 ? 0 : Math.round(ratio * (pointCount - 1));
      activeTrendIndex.value = nearest;
    };

    const handleKeyDown = (event: KeyboardEvent) => {
      if (pointCount <= 0) return;
      const currentIdx = activeTrendIndex.value;
      const pageStep = Math.max(2, Math.round(pointCount / 10));
      let nextIdx: number | null = null;
      switch (event.key) {
        case "ArrowLeft":
          nextIdx = currentIdx === null ? pointCount - 1 : Math.max(0, currentIdx - 1);
          break;
        case "ArrowRight":
          nextIdx = currentIdx === null ? 0 : Math.min(pointCount - 1, currentIdx + 1);
          break;
        case "PageDown":
          nextIdx = currentIdx === null ? 0 : Math.min(pointCount - 1, currentIdx + pageStep);
          break;
        case "PageUp":
          nextIdx = currentIdx === null ? pointCount - 1 : Math.max(0, currentIdx - pageStep);
          break;
        case "Home":
          nextIdx = 0;
          break;
        case "End":
          nextIdx = pointCount - 1;
          break;
        case "Escape":
          activeTrendIndex.value = null;
          return;
        default:
          return;
      }
      event.preventDefault();
      activeTrendIndex.value = nextIdx;
    };

    const activeIdx = derived(() => {
      const rawIdx = activeTrendIndex.value;
      return rawIdx !== null && rawIdx >= 0 && rawIdx < pointCount ? rawIdx : null;
    });
    const activePlot = derived(() => {
      const idx = activeIdx.value;
      return idx !== null ? currentPoints[idx] : null;
    });
    const activePrevPlot = derived(() => {
      const idx = activeIdx.value;
      return idx !== null && previousPoints ? previousPoints[idx] : null;
    });
    const ariaValueNow = derived(() => activeIdx.value ?? Math.max(0, pointCount - 1));
    const ariaValueText = derived(() => {
      const idx = activeIdx.value;
      const activePoint = idx !== null ? current[idx] : null;
      const activePrev = idx !== null && previous ? previous[idx] : null;
      return activePoint
        ? `${formatBucketRange(startMs, stepMs, idx!, window)}: ${formatMetricFull(activePoint[metric], metric)}${activePrev ? `, previous ${formatMetricFull(activePrev[metric], metric)}` : ""}`
        : `Showing ${pointCount} buckets for ${window}. Use left and right arrow keys to inspect.`;
    });

    return (
      <div class={`gw-trend${usageFreshness === "stale" ? " is-stale" : ""}`}>
        <div class="gw-trend-summary">
          <div class="gw-trend-headline">
            <span class="gw-trend-figure">
              {fullCount.format(currentTotal)}
            </span>
            <span class="gw-trend-unit">{metricUnit}</span>
            {delta.label ? (
              <span
                class={`gw-trend-delta${delta.ratio !== null && delta.ratio < 0 ? " is-down" : delta.ratio !== null && delta.ratio > 0 ? " is-up" : ""}`}
              >
                {delta.label}
              </span>
            ) : (
              <span class="gw-trend-delta is-muted">No prior period</span>
            )}
          </div>
          <div class="gw-trend-legend" aria-hidden="true">
            <span class="gw-trend-legend-item">
              <span class="gw-trend-swatch is-current" />
              <span>Current</span>
            </span>
            {previous ? (
              <span class="gw-trend-legend-item">
                <span class="gw-trend-swatch is-previous" />
                <span>Previous</span>
              </span>
            ) : null}
          </div>
        </div>

        <div class="gw-trend-plot-wrap">
          <div class="gw-trend-readout" aria-live="polite">
            {derived(() => {
              const idx = activeIdx.value;
              const activePoint = idx !== null ? current[idx] : null;
              const activePrev = idx !== null && previous ? previous[idx] : null;
              if (activePoint && idx !== null) {
                return (
                  <>
                    <span class="gw-trend-readout-time">
                      {formatBucketRange(startMs, stepMs, idx, window)}
                    </span>
                    <span class="gw-trend-readout-val">
                      {formatMetricFull(activePoint[metric], metric)}
                    </span>
                    {activePrev ? (
                      <span class="gw-trend-readout-prev">
                        prev {formatMetricFull(activePrev[metric], metric)}
                      </span>
                    ) : null}
                    {activePoint.errors > 0 ? (
                      <span class="gw-trend-readout-err">
                        {fullCount.format(activePoint.errors)} err
                      </span>
                    ) : null}
                    {activePoint.retries > 0 ? (
                      <span class="gw-trend-readout-meta">
                        {fullCount.format(activePoint.retries)} {activePoint.retries === 1 ? "retry" : "retries"}
                      </span>
                    ) : null}
                  </>
                );
              }
              return allZero ? (
                <span class="gw-trend-readout-hint">
                  {`No ${metricLabel} recorded in this ${window} window`}
                </span>
              ) : null;
            })}
          </div>

          <div
            class="gw-trend-surface"
            role="slider"
            tabIndex={0}
            aria-label={`${metric === "totalTokens" ? "Tokens" : "Requests"} trend for ${window}`}
            aria-description="Hover chart or use left and right arrow keys to inspect buckets."
            aria-valuemin={0}
            aria-valuemax={Math.max(0, pointCount - 1)}
            aria-valuenow={ariaValueNow}
            aria-valuetext={ariaValueText}
            onKeyDown={handleKeyDown}
            onPointerMove={(event: PointerEvent) => setIndexFromClientX(event.clientX, event.currentTarget)}
            onPointerLeave={() => { activeTrendIndex.value = null; }}
            onBlur={() => { activeTrendIndex.value = null; }}
          >
            <svg
              class="gw-trend-svg"
              viewBox={`0 0 ${CHART_WIDTH} ${CHART_HEIGHT}`}
              width="100%"
              role="presentation"
              ref={(el: Element) => {
                svgEl = el;
                return () => {
                  if (svgEl === el) svgEl = null;
                };
              }}
            >
              <defs>
                <linearGradient id={gradientId} x1="0" y1="0" x2="0" y2="1">
                  <stop offset="0%" stop-color="var(--aqua)" stop-opacity="0.2" />
                  <stop offset="100%" stop-color="var(--aqua)" stop-opacity="0" />
                </linearGradient>
              </defs>

              {gridTicks.map(tick => {
                const y = Math.round(yAt(tick) * 10) / 10;
                const isBase = tick === 0;
                return (
                  <g key={tick}>
                    <line
                      class={`gw-trend-gridline${isBase ? " is-base" : ""}`}
                      x1={PAD_LEFT}
                      x2={CHART_WIDTH - PAD_RIGHT}
                      y1={y}
                      y2={y}
                      vector-effect="non-scaling-stroke"
                    />
                    <text
                      class="gw-trend-axis-label"
                      x={PAD_LEFT - 10}
                      y={y + 3.5}
                      text-anchor="end"
                    >
                      {formatMetricCompact(Math.round(tick), metric)}
                    </text>
                  </g>
                );
              })}

              {tickIndices.map(tickIdx => {
                const x = Math.round(xAt(tickIdx) * 10) / 10;
                const anchor =
                  tickIdx === 0
                    ? "start"
                    : tickIdx === pointCount - 1
                      ? "end"
                      : "middle";
                return (
                  <text
                    class="gw-trend-axis-label is-x"
                    key={tickIdx}
                    x={x}
                    y={CHART_HEIGHT - 8}
                    text-anchor={anchor}
                  >
                    {formatBucketTick(startMs, stepMs, tickIdx, window)}
                  </text>
                );
              })}

              {!allZero && currentAreaPath ? (
                <path
                  class="gw-trend-area"
                  d={currentAreaPath}
                  fill={`url(#${gradientId})`}
                />
              ) : null}

              {previousLinePath ? (
                <path
                  class="gw-trend-line-prev"
                  d={previousLinePath}
                  fill="none"
                  vector-effect="non-scaling-stroke"
                />
              ) : null}

              {currentLinePath ? (
                <path
                  class="gw-trend-line-curr"
                  d={currentLinePath}
                  fill="none"
                  vector-effect="non-scaling-stroke"
                />
              ) : null}

              <line
                class="gw-trend-cursor"
                style={derived(() => (activePlot.value ? undefined : "display:none"))}
                x1={derived(() => activePlot.value?.x ?? 0)}
                x2={derived(() => activePlot.value?.x ?? 0)}
                y1={PAD_TOP}
                y2={BASELINE_Y}
                vector-effect="non-scaling-stroke"
              />

              {previousPoints ? (
                <circle
                  class="gw-trend-dot-prev"
                  style={derived(() => (activePrevPlot.value ? undefined : "display:none"))}
                  cx={derived(() => activePrevPlot.value?.x ?? 0)}
                  cy={derived(() => activePrevPlot.value?.y ?? 0)}
                  r="3"
                />
              ) : null}

              {endpoint && !allZero ? (
                <g class="gw-trend-endpoint" aria-hidden="true">
                  <circle
                    class="gw-trend-endpoint-glow"
                    cx={endpoint.x}
                    cy={endpoint.y}
                    r="7.5"
                  />
                  <circle
                    class="gw-trend-endpoint-core"
                    cx={endpoint.x}
                    cy={endpoint.y}
                    r="2.75"
                  />
                </g>
              ) : null}

              <g
                class="gw-trend-active"
                aria-hidden="true"
                style={derived(() => (activePlot.value ? undefined : "display:none"))}
              >
                <circle
                  class="gw-trend-active-halo"
                  cx={derived(() => activePlot.value?.x ?? 0)}
                  cy={derived(() => activePlot.value?.y ?? 0)}
                  r="6.5"
                />
                <circle
                  class="gw-trend-active-core"
                  cx={derived(() => activePlot.value?.x ?? 0)}
                  cy={derived(() => activePlot.value?.y ?? 0)}
                  r="3"
                />
              </g>
            </svg>
          </div>
        </div>
      </div>
    );
  });
}
