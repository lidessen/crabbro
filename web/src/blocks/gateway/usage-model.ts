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
