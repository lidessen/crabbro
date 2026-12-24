import type { PlanView, UsageBucketView } from "../../gateway-contract";
import { estimateCost, type CostEstimate } from "./usage-pricing";

export type UsagePerspective = "plans" | "models";
export type UsageSortKey = "name" | "tokens" | "requests" | "speed" | "cache" | "cost";
export type UsageSortDir = "asc" | "desc";

export interface UsageRowItem {
  readonly id: string;
  readonly bucket: UsageBucketView;
  readonly rawPlan: string;
  readonly plan: PlanView | undefined;
  readonly planLabel: string;
  readonly modelLabel: string;
  readonly requests: number | null;
  readonly totalTokens: number | null;
  readonly share: number;
  readonly speed: number | null;
  readonly ttft: number | null;
  readonly duration: number | null;
  readonly cacheHit: number | null;
  readonly cost: CostEstimate;
}

export function nonNegative(value: number | null | undefined): number {
  return typeof value === "number" && Number.isFinite(value) ? Math.max(0, value) : 0;
}

/** Preserve absence: never coerce missing, null, negative, or non-finite values to zero. */
export function optionalNumber(value: number | null | undefined): number | null {
  return typeof value === "number" && Number.isFinite(value) && value >= 0 ? value : null;
}

/** Cache hit rate uses cacheReadTokens / (inputTokens + cacheReadTokens). */
export function cacheHitRate(
  inputTokens: number | null | undefined,
  cacheReadTokens: number | null | undefined,
): number | null {
  const input = optionalNumber(inputTokens);
  const cacheRead = optionalNumber(cacheReadTokens);
  if (input === null || cacheRead === null || input < 0 || cacheRead < 0) return null;
  const denom = input + cacheRead;
  return denom > 0 ? cacheRead / denom : null;
}

/** Sum a required numeric field across buckets. */
export function sumField(
  buckets: readonly UsageBucketView[],
  field: "requests" | "errors" | "retries" | "inputTokens" | "outputTokens" | "totalTokens",
): number {
  return buckets.reduce((sum, bucket) => sum + nonNegative(bucket?.[field]), 0);
}

/** Sum an optional numeric field; returns null if any bucket is missing it. */
export function sumOptional(
  buckets: readonly UsageBucketView[],
  field: "cacheReadTokens" | "cacheWriteTokens" | "reasoningTokens",
): number | null {
  if (buckets.length === 0) return null;
  let sum = 0;
  for (const bucket of buckets) {
    const value = optionalNumber(bucket?.[field]);
    if (value === null || value < 0) return null;
    sum += value;
  }
  return sum;
}

const countFormatter = new Intl.NumberFormat("en-US");
const speedFormatter = new Intl.NumberFormat("en-US", { maximumFractionDigits: 1 });
const durationFormatter = new Intl.NumberFormat("en-US", { maximumFractionDigits: 0 });
const percentFormatter = new Intl.NumberFormat("en-US", { style: "percent", maximumFractionDigits: 1 });

export function formatCount(value: number | null | undefined): string {
  const num = optionalNumber(value);
  return num === null ? "—" : countFormatter.format(num);
}

/** Format large token counts compactly (e.g. 6.62M, 19.5K, 500) while preserving absence. */
export function formatCompactTokens(value: number | null | undefined): string {
  const num = optionalNumber(value);
  if (num === null) return "—";
  if (num < 1_000) return countFormatter.format(Math.round(num));
  const units = [
    { threshold: 1_000_000_000, suffix: "B" },
    { threshold: 1_000_000, suffix: "M" },
    { threshold: 1_000, suffix: "K" },
  ] as const;
  for (const { threshold, suffix } of units) {
    if (num >= threshold) {
      const scaled = num / threshold;
      const decimals = scaled >= 100 ? 0 : scaled >= 10 ? 1 : 2;
      const formatted = scaled.toFixed(decimals).replace(/\.0+$/, "").replace(/(\.\d*[1-9])0+$/, "$1");
      return `${formatted}${suffix}`;
    }
  }
  return countFormatter.format(Math.round(num));
}

export function formatSpeed(value: number | null | undefined): string {
  const speed = optionalNumber(value);
  return speed === null ? "—" : `${speedFormatter.format(speed)} tok/s`;
}

export function formatDuration(value: number | null | undefined): string {
  const ms = optionalNumber(value);
  return ms === null ? "—" : `${durationFormatter.format(ms)} ms`;
}

export function formatPercent(value: number | null | undefined): string {
  const ratio = optionalNumber(value);
  return ratio === null ? "—" : percentFormatter.format(ratio);
}

export function normalizeLabel(value: string | null | undefined, fallback: string): string {
  return typeof value === "string" && value.trim() !== "" ? value.trim() : fallback;
}

export function shareWidth(share: number): string {
  return `${Math.round(Math.min(1, nonNegative(share)) * 1000) / 10}%`;
}

function compareNullableNumbers(a: number | null, b: number | null, dir: UsageSortDir): number {
  if (a === null && b === null) return 0;
  if (a === null) return 1;
  if (b === null) return -1;
  return dir === "asc" ? a - b : b - a;
}

/**
 * Build, filter, and sort plan×model breakdown rows.
 * Share always uses the full window's token sum as a unified denominator
 * so horizontal bars stay directly comparable even when filtered.
 */
export function buildUsageRows(
  buckets: readonly UsageBucketView[],
  planById: ReadonlyMap<string, PlanView>,
  query: string,
  perspective: UsagePerspective,
  sortKey: UsageSortKey,
  sortDir: UsageSortDir,
): UsageRowItem[] {
  const totalWindowTokens = sumField(buckets, "totalTokens");
  const normalizedQuery = query.trim().toLowerCase();

  const items: UsageRowItem[] = buckets.map((bucket, index) => {
    const rawPlan = typeof bucket?.plan === "string" ? bucket.plan.trim() : "";
    const plan = rawPlan ? planById.get(rawPlan) : undefined;
    const planLabel = normalizeLabel(bucket?.plan, "Unknown plan");
    const modelLabel = normalizeLabel(bucket?.model, "Unknown model");
    const totalTokens = optionalNumber(bucket?.totalTokens);
    const share = totalWindowTokens > 0 && totalTokens !== null ? totalTokens / totalWindowTokens : 0;

    return {
      id: `${rawPlan || "unknown-plan"}::${modelLabel}::${index}`,
      bucket,
      rawPlan,
      plan,
      planLabel,
      modelLabel,
      requests: optionalNumber(bucket?.requests),
      totalTokens,
      share,
      speed: optionalNumber(bucket?.avgTokensPerSec),
      ttft: optionalNumber(bucket?.avgTtftMs),
      duration: optionalNumber(bucket?.avgDurationMs),
      cacheHit: cacheHitRate(bucket?.inputTokens, bucket?.cacheReadTokens),
      cost: estimateCost(bucket),
    };
  });

  const filtered = normalizedQuery === ""
    ? items
    : items.filter(item =>
      item.planLabel.toLowerCase().includes(normalizedQuery) ||
      (item.plan?.name?.toLowerCase().includes(normalizedQuery) ?? false) ||
      item.modelLabel.toLowerCase().includes(normalizedQuery),
    );

  return filtered.sort((a, b) => {
    let cmp = 0;
    switch (sortKey) {
      case "name": {
        const aPrimary = perspective === "models" ? a.modelLabel : a.planLabel;
        const bPrimary = perspective === "models" ? b.modelLabel : b.planLabel;
        const aSecondary = perspective === "models" ? a.planLabel : a.modelLabel;
        const bSecondary = perspective === "models" ? b.planLabel : b.modelLabel;
        cmp = aPrimary.localeCompare(bPrimary) || aSecondary.localeCompare(bSecondary);
        if (sortDir === "desc") cmp = -cmp;
        break;
      }
      case "tokens":
        cmp = compareNullableNumbers(a.totalTokens, b.totalTokens, sortDir);
        break;
      case "requests":
        cmp = compareNullableNumbers(a.requests, b.requests, sortDir);
        break;
      case "speed":
        cmp = compareNullableNumbers(a.speed, b.speed, sortDir);
        break;
      case "cache":
        cmp = compareNullableNumbers(a.cacheHit, b.cacheHit, sortDir);
        break;
      case "cost":
        cmp = compareNullableNumbers(a.cost.usd, b.cost.usd, sortDir);
        break;
    }
    if (cmp !== 0) return cmp;
    const tokenTie = compareNullableNumbers(a.totalTokens, b.totalTokens, "desc");
    if (tokenTie !== 0) return tokenTie;
    return a.planLabel.localeCompare(b.planLabel) || a.modelLabel.localeCompare(b.modelLabel);
  });
}
