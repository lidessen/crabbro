import type { UsageBucketView } from "../../gateway-contract";

export type UsageRankingDimension = "plans" | "models";
export type UsageRankingSort = "requests" | "tokens";

export interface UsageRankingFilter {
  readonly dimension: UsageRankingDimension;
  readonly key: string;
}

export interface RankingItem {
  readonly key: string;
  readonly requests: number;
  readonly errors: number;
  readonly retries: number;
  readonly totalTokens: number;
  readonly value: number;
  readonly share: number;
}

export function nonNegative(value: number | null | undefined): number {
  return typeof value === "number" && Number.isFinite(value) ? Math.max(0, value) : 0;
}

/** Preserve absence: never coerce missing, null, negative, or non-finite values to zero. */
export function optionalNumber(value: number | null | undefined): number | null {
  return typeof value === "number" && Number.isFinite(value) && value >= 0 ? value : null;
}

/** Cache hit rate uses cacheReadTokens / (inputTokens + cacheReadTokens). */
export function cacheHitRate(inputTokens: number | null | undefined, cacheReadTokens: number | null | undefined): number | null {
  const input = optionalNumber(inputTokens);
  const cacheRead = optionalNumber(cacheReadTokens);
  if (input === null || cacheRead === null || input < 0 || cacheRead < 0) return null;
  const denom = input + cacheRead;
  return denom > 0 ? cacheRead / denom : null;
}

/** Sum a required numeric field across buckets. */
export function sumField(buckets: readonly UsageBucketView[], field: "requests" | "errors" | "retries" | "inputTokens" | "outputTokens" | "totalTokens"): number {
  return buckets.reduce((sum, bucket) => sum + nonNegative(bucket?.[field]), 0);
}

/** Sum an optional numeric field; returns null if any bucket is missing it. */
export function sumOptional(buckets: readonly UsageBucketView[], field: "cacheReadTokens" | "cacheWriteTokens" | "reasoningTokens"): number | null {
  if (buckets.length === 0) return null;
  let sum = 0;
  for (const bucket of buckets) {
    const value = optionalNumber(bucket?.[field]);
    if (value === null || value < 0) return null;
    sum += value;
  }
  return sum;
}

const speedFormatter = new Intl.NumberFormat(undefined, { maximumFractionDigits: 1 });
const durationFormatter = new Intl.NumberFormat(undefined, { maximumFractionDigits: 0 });
const percentFormatter = new Intl.NumberFormat(undefined, { style: "percent", maximumFractionDigits: 1 });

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

export function metricValue(bucket: UsageBucketView | null | undefined, sort: UsageRankingSort): number {
  return nonNegative(sort === "tokens" ? bucket?.totalTokens : bucket?.requests);
}

export function shareWidth(share: number): string {
  return `${Math.round(Math.min(1, nonNegative(share)) * 1000) / 10}%`;
}

/** Aggregate buckets by plan or model and size shares against the selected metric. */
export function buildRanking(
  buckets: readonly UsageBucketView[],
  dimension: UsageRankingDimension,
  sort: UsageRankingSort,
): RankingItem[] {
  const groups = new Map<string, { requests: number; errors: number; retries: number; totalTokens: number }>();
  for (const bucket of buckets) {
    const key = normalizeLabel(
      dimension === "plans" ? bucket?.plan : bucket?.model,
      dimension === "plans" ? "Unknown plan" : "Unknown model",
    );
    const entry = groups.get(key) ?? { requests: 0, errors: 0, retries: 0, totalTokens: 0 };
    entry.requests += nonNegative(bucket?.requests);
    entry.errors += nonNegative(bucket?.errors);
    entry.retries += nonNegative(bucket?.retries);
    entry.totalTokens += nonNegative(bucket?.totalTokens);
    groups.set(key, entry);
  }
  const items = [...groups].map(([key, sums]) => ({
    ...sums,
    key,
    value: sort === "tokens" ? sums.totalTokens : sums.requests,
  }));
  const total = items.reduce((sum, item) => sum + item.value, 0);
  return items
    .map(item => ({ ...item, share: total > 0 ? item.value / total : 0 }))
    .sort((a, b) => b.value - a.value || a.key.localeCompare(b.key));
}

export function filterBuckets(
  buckets: readonly UsageBucketView[],
  filter: UsageRankingFilter | null,
): readonly UsageBucketView[] {
  if (!filter) return buckets;
  const fallback = filter.dimension === "plans" ? "Unknown plan" : "Unknown model";
  return buckets.filter(bucket =>
    normalizeLabel(filter.dimension === "plans" ? bucket?.plan : bucket?.model, fallback) === filter.key,
  );
}
