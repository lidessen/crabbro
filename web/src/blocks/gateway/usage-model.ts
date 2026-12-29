import type { PlanView, UsageBucketView } from "../../gateway-contract";
import { matchProviderId, type PlanProviderId } from "./plan-provider";
import { estimateCost, type CostEstimate } from "./usage-pricing";

export type UsagePerspective = "plans" | "models" | "clients";
export type UsageSortKey = "name" | "tokens" | "requests" | "speed" | "cache" | "cost";
export type UsageSortDir = "asc" | "desc";

interface BuiltinPlanMeta {
  readonly label: string;
  readonly provider: PlanProviderId;
}

/**
 * Official display names and owning providers for Crabbro built-in plan IDs.
 * Uses a Map to avoid inherited Object.prototype keys (e.g. `constructor`, `toString`).
 * Custom plan IDs are never merged with built-in or sibling plans of the same brand.
 */
const BUILTIN_PLAN_LABELS: ReadonlyMap<string, BuiltinPlanMeta> = new Map<string, BuiltinPlanMeta>([
  ["commandcode", { label: "CommandCode", provider: "commandcode" }],
  ["opencode-go", { label: "OpenCode Go", provider: "opencode" }],
  ["minimax-cn", { label: "MiniMax China", provider: "minimax" }],
  ["kimi-code-cn", { label: "Kimi Code China", provider: "kimi" }],
  ["zcode", { label: "Zcode", provider: "zhipu" }],
  ["zenmux", { label: "ZenMux", provider: "zenmux" }],
  ["xiaomi", { label: "Xiaomi", provider: "xiaomi" }],
  ["openai", { label: "OpenAI", provider: "openai" }],
  ["anthropic", { label: "Anthropic", provider: "anthropic" }],
  ["google", { label: "Google", provider: "google" }],
  ["deepseek", { label: "DeepSeek", provider: "deepseek" }],
  ["vercel", { label: "Vercel", provider: "vercel" }],
  ["typesafe", { label: "TypeSafe", provider: "typesafe" }],
  ["bedrock", { label: "Amazon Bedrock", provider: "bedrock" }],
  ["vertex", { label: "Google Vertex AI", provider: "vertex" }],
]);

export interface UsagePairItem {
  readonly id: string;
  readonly bucket: UsageBucketView;
  readonly rawPlan: string;
  readonly plan: PlanView | undefined;
  readonly planLabel: string;
  readonly hasDistinctRawPlan: boolean;
  readonly modelLabel: string;
  readonly clientId: string;
  readonly clientLabel: string;
  readonly requests: number | null;
  readonly retries: number | null;
  readonly errors: number | null;
  readonly inputTokens: number | null;
  readonly outputTokens: number | null;
  readonly cacheReadTokens: number | null;
  readonly cacheWriteTokens: number | null;
  readonly reasoningTokens: number | null;
  readonly totalTokens: number | null;
  readonly share: number;
  readonly speed: number | null;
  readonly ttft: number | null;
  readonly duration: number | null;
  readonly cacheHit: number | null;
  readonly cost: CostEstimate;
}

export interface GroupCostSummary {
  readonly usd: number | null;
  readonly status: "priced" | "partial" | "unpriced";
  readonly pricedCount: number;
  readonly totalCount: number;
  readonly basis: string;
}

export interface UsageGroupItem {
  readonly id: string;
  readonly perspective: UsagePerspective;
  readonly rawPlan: string;
  readonly plan: PlanView | undefined;
  readonly primaryLabel: string;
  readonly secondaryLabel: string;
  readonly rawIdHint: string | null;
  readonly requests: number | null;
  readonly totalTokens: number | null;
  readonly share: number;
  readonly speed: number | null;
  readonly ttft: number | null;
  readonly duration: number | null;
  readonly cacheHit: number | null;
  readonly cost: GroupCostSummary;
  readonly children: readonly UsagePairItem[];
}

export interface UsageGroupsResult {
  readonly groups: readonly UsageGroupItem[];
  readonly totalGroupCount: number;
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

function sumOptionalValues(values: readonly (number | null)[]): number | null {
  if (values.length === 0) return null;
  let sum = 0;
  for (const value of values) {
    if (value === null) return null;
    sum += value;
  }
  return sum;
}

/**
 * Resolve the official display name for a plan while preserving custom plan names
 * and multi-subscription suffixes.
 * Priority:
 * 1. Explicit `PlanView.name` (when distinct from raw ID).
 * 2. Exact built-in official DisplayName (when provider metadata is absent or confirms the same provider).
 * 3. Boundary-suffixed built-in prefix (`<builtin>-<suffix>` or `<builtin>_<suffix>`)
 *    formatted as `<Official> · <suffix>` ONLY when `plan.provider` confirms the same provider,
 *    preserving the suffix verbatim.
 * 4. Raw plan ID verbatim -> "Unknown plan".
 */
export function resolvePlanDisplayName(rawPlan: string, plan: PlanView | undefined): string {
  const trimmedRaw = rawPlan.trim();
  if (!trimmedRaw) return "Unknown plan";

  const explicitName = typeof plan?.name === "string" ? plan.name.trim() : "";
  if (explicitName && explicitName !== trimmedRaw) {
    return explicitName;
  }

  const lowerRaw = trimmedRaw.toLowerCase();
  const hasProviderField = typeof plan?.provider === "string";
  const confirmedProvider = hasProviderField ? matchProviderId(plan.provider!) : null;

  const exact = BUILTIN_PLAN_LABELS.get(lowerRaw);
  if (exact) {
    if (!hasProviderField || confirmedProvider === exact.provider) {
      return exact.label;
    }
    return trimmedRaw;
  }

  if (confirmedProvider !== null) {
    for (const [prefix, meta] of BUILTIN_PLAN_LABELS) {
      if (meta.provider !== confirmedProvider) continue;
      if (
        lowerRaw.length > prefix.length + 1 &&
        lowerRaw.startsWith(prefix) &&
        (lowerRaw[prefix.length] === "-" || lowerRaw[prefix.length] === "_")
      ) {
        const suffix = trimmedRaw.slice(prefix.length + 1);
        if (suffix.trim() !== "") {
          return `${meta.label} · ${suffix}`;
        }
      }
    }
  }

  return trimmedRaw;
}

/**
 * Aggregate generation speed across buckets using actual generation weights
 * (`sum(genTokens) * 1000 / sum(genMs)`). Never averages per-bucket averages:
 * when legacy multi-bucket data lacks generation weights, returns null.
 */
export function aggregateWeightedSpeed(buckets: readonly UsageBucketView[]): number | null {
  if (buckets.length === 0) return null;
  if (buckets.length === 1) return optionalNumber(buckets[0]?.avgTokensPerSec);

  let sumTokens = 0;
  let sumMs = 0;
  for (const bucket of buckets) {
    const genTokens = optionalNumber(bucket?.genTokens);
    const genMs = optionalNumber(bucket?.genMs);
    if (genTokens !== null && genMs !== null && genMs > 0) {
      sumTokens += genTokens;
      sumMs += genMs;
      continue;
    }
    const avgSpeed = optionalNumber(bucket?.avgTokensPerSec);
    if (avgSpeed !== null && avgSpeed > 0 && (genTokens === null || genMs === null)) {
      return null;
    }
  }
  return sumMs > 0 ? (sumTokens * 1000) / sumMs : null;
}

/**
 * Aggregate latency (TTFT or duration) across buckets weighted by actual sample counts.
 * Never averages per-bucket averages: when legacy multi-bucket data lacks sample counts,
 * returns null.
 */
export function aggregateWeightedLatency(
  buckets: readonly UsageBucketView[],
  avgField: "avgTtftMs" | "avgDurationMs",
  sampleField: "ttftSamples" | "durationSamples",
): number | null {
  if (buckets.length === 0) return null;
  if (buckets.length === 1) return optionalNumber(buckets[0]?.[avgField]);

  let weightedSum = 0;
  let totalSamples = 0;
  for (const bucket of buckets) {
    const avg = optionalNumber(bucket?.[avgField]);
    const samples = optionalNumber(bucket?.[sampleField]);
    if (avg !== null && samples !== null && samples > 0) {
      weightedSum += avg * samples;
      totalSamples += samples;
      continue;
    }
    if (avg !== null && avg > 0 && samples === null) {
      return null;
    }
  }
  return totalSamples > 0 ? weightedSum / totalSamples : null;
}

export function aggregateGroupCost(estimates: readonly CostEstimate[]): GroupCostSummary {
  const totalCount = estimates.length;
  if (totalCount === 0) {
    return { usd: null, status: "unpriced", pricedCount: 0, totalCount: 0, basis: "Unpriced" };
  }
  if (totalCount === 1) {
    const single = estimates[0];
    return {
      usd: single.usd,
      status: single.status,
      pricedCount: single.status === "priced" ? 1 : 0,
      totalCount: 1,
      basis: single.basis,
    };
  }
  let sum = 0;
  let pricedCount = 0;
  for (const estimate of estimates) {
    if (estimate.status === "priced" && estimate.usd !== null) {
      sum += estimate.usd;
      pricedCount += 1;
    }
  }
  if (pricedCount === 0) {
    return { usd: null, status: "unpriced", pricedCount: 0, totalCount, basis: `0 of ${totalCount} priced` };
  }
  if (pricedCount === totalCount) {
    return { usd: sum, status: "priced", pricedCount, totalCount, basis: `${pricedCount} of ${totalCount} priced` };
  }
  return {
    usd: sum,
    status: "partial",
    pricedCount,
    totalCount,
    basis: `${pricedCount} of ${totalCount} priced · partial estimate`,
  };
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

function compareSortableItems(
  a: {
    readonly name: string;
    readonly secondaryName: string;
    readonly id: string;
    readonly totalTokens: number | null;
    readonly requests: number | null;
    readonly speed: number | null;
    readonly cacheHit: number | null;
    readonly costUsd: number | null;
  },
  b: {
    readonly name: string;
    readonly secondaryName: string;
    readonly id: string;
    readonly totalTokens: number | null;
    readonly requests: number | null;
    readonly speed: number | null;
    readonly cacheHit: number | null;
    readonly costUsd: number | null;
  },
  sortKey: UsageSortKey,
  sortDir: UsageSortDir,
): number {
  let cmp = 0;
  switch (sortKey) {
    case "name":
      cmp = a.name.localeCompare(b.name) || a.secondaryName.localeCompare(b.secondaryName) || a.id.localeCompare(b.id);
      if (sortDir === "desc") cmp = -cmp;
      break;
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
      cmp = compareNullableNumbers(a.costUsd, b.costUsd, sortDir);
      break;
  }
  if (cmp !== 0) return cmp;
  const tokenTie = compareNullableNumbers(a.totalTokens, b.totalTokens, "desc");
  if (tokenTie !== 0) return tokenTie;
  return a.name.localeCompare(b.name) || a.secondaryName.localeCompare(b.secondaryName) || a.id.localeCompare(b.id);
}

/**
 * Build, filter (at the child pair level), aggregate by perspective (`plans` by raw
 * plan ID; `models` by exact model ID), and sort breakdown groups.
 * Share always uses the full window's token sum as a unified denominator so bars
 * stay comparable under filtering.
 */
export function buildUsageGroups(
  buckets: readonly UsageBucketView[],
  planById: ReadonlyMap<string, PlanView>,
  query: string,
  perspective: UsagePerspective,
  sortKey: UsageSortKey,
  sortDir: UsageSortDir,
): UsageGroupsResult {
  const totalWindowTokens = sumField(buckets, "totalTokens");
  const normalizedQuery = query.trim().toLowerCase();
  const seenPairCounts = new Map<string, number>();

  const baseLabelByRawPlan = new Map<string, string>();
  const rawPlansByLowerLabel = new Map<string, Set<string>>();
  for (const bucket of buckets) {
    const rawPlan = typeof bucket?.plan === "string" ? bucket.plan.trim() : "";
    if (baseLabelByRawPlan.has(rawPlan)) continue;
    const plan = rawPlan ? planById.get(rawPlan) : undefined;
    const baseLabel = resolvePlanDisplayName(rawPlan, plan);
    baseLabelByRawPlan.set(rawPlan, baseLabel);
    const labelKey = baseLabel.toLowerCase();
    const existing = rawPlansByLowerLabel.get(labelKey);
    if (existing) {
      existing.add(rawPlan);
    } else {
      rawPlansByLowerLabel.set(labelKey, new Set([rawPlan]));
    }
  }

  const disambiguatedLabelFor = (rawPlan: string): string => {
    const baseLabel = baseLabelByRawPlan.get(rawPlan) ?? "Unknown plan";
    const colliding = rawPlansByLowerLabel.get(baseLabel.toLowerCase());
    if (colliding && colliding.size > 1 && rawPlan !== "" && rawPlan !== baseLabel) {
      return `${baseLabel} (${rawPlan})`;
    }
    return baseLabel;
  };

  const pairs: UsagePairItem[] = buckets.map(bucket => {
    const rawPlan = typeof bucket?.plan === "string" ? bucket.plan.trim() : "";
    const plan = rawPlan ? planById.get(rawPlan) : undefined;
    const planLabel = disambiguatedLabelFor(rawPlan);
    const modelLabel = normalizeLabel(bucket?.model, "Unknown model");
    const rawClient = typeof bucket?.client === "string" ? bucket.client.trim() : "";
    const clientId = rawClient || "unknown";
    const clientLabel = normalizeLabel(bucket?.clientName, rawClient ? rawClient : "Unknown");
    const baseId = rawClient
      ? `${clientId}::${rawPlan || "unknown-plan"}::${modelLabel}`
      : `${rawPlan || "unknown-plan"}::${modelLabel}`;
    const seen = seenPairCounts.get(baseId) ?? 0;
    seenPairCounts.set(baseId, seen + 1);
    const id = seen === 0 ? baseId : `${baseId}::${seen}`;
    const totalTokens = optionalNumber(bucket?.totalTokens);
    const share = totalWindowTokens > 0 && totalTokens !== null ? totalTokens / totalWindowTokens : 0;

    return {
      id,
      bucket,
      rawPlan,
      plan,
      planLabel,
      hasDistinctRawPlan: rawPlan !== "" && rawPlan !== planLabel,
      modelLabel,
      clientId,
      clientLabel,
      requests: optionalNumber(bucket?.requests),
      retries: optionalNumber(bucket?.retries),
      errors: optionalNumber(bucket?.errors),
      inputTokens: optionalNumber(bucket?.inputTokens),
      outputTokens: optionalNumber(bucket?.outputTokens),
      cacheReadTokens: optionalNumber(bucket?.cacheReadTokens),
      cacheWriteTokens: optionalNumber(bucket?.cacheWriteTokens),
      reasoningTokens: optionalNumber(bucket?.reasoningTokens),
      totalTokens,
      share,
      speed: optionalNumber(bucket?.avgTokensPerSec),
      ttft: optionalNumber(bucket?.avgTtftMs),
      duration: optionalNumber(bucket?.avgDurationMs),
      cacheHit: cacheHitRate(bucket?.inputTokens, bucket?.cacheReadTokens),
      cost: estimateCost(bucket),
    };
  });

  const groupKeyFor = (pair: UsagePairItem) =>
    perspective === "plans"
      ? pair.rawPlan
      : perspective === "models"
        ? pair.modelLabel
        : pair.clientId;

  const allGroupKeys = new Set<string>(pairs.map(groupKeyFor));
  const totalGroupCount = allGroupKeys.size;

  const matchingPairs = normalizedQuery === ""
    ? pairs
    : pairs.filter(pair =>
      pair.rawPlan.toLowerCase().includes(normalizedQuery) ||
      pair.planLabel.toLowerCase().includes(normalizedQuery) ||
      (pair.plan?.name?.toLowerCase().includes(normalizedQuery) ?? false) ||
      pair.modelLabel.toLowerCase().includes(normalizedQuery) ||
      pair.clientId.toLowerCase().includes(normalizedQuery) ||
      pair.clientLabel.toLowerCase().includes(normalizedQuery),
    );

  const grouped = new Map<string, UsagePairItem[]>();
  for (const pair of matchingPairs) {
    const key = groupKeyFor(pair);
    const existing = grouped.get(key);
    if (existing) {
      existing.push(pair);
    } else {
      grouped.set(key, [pair]);
    }
  }

  const groups: UsageGroupItem[] = [];
  for (const [key, children] of grouped) {
    const sortedChildren = [...children].sort((a, b) =>
      compareSortableItems(
        {
          name: perspective === "plans" ? a.modelLabel : perspective === "models" ? a.planLabel : `${a.planLabel} · ${a.modelLabel}`,
          secondaryName: perspective === "plans" ? a.rawPlan : a.modelLabel,
          id: a.id,
          totalTokens: a.totalTokens,
          requests: a.requests,
          speed: a.speed,
          cacheHit: a.cacheHit,
          costUsd: a.cost.usd,
        },
        {
          name: perspective === "plans" ? b.modelLabel : perspective === "models" ? b.planLabel : `${b.planLabel} · ${b.modelLabel}`,
          secondaryName: perspective === "plans" ? b.rawPlan : b.modelLabel,
          id: b.id,
          totalTokens: b.totalTokens,
          requests: b.requests,
          speed: b.speed,
          cacheHit: b.cacheHit,
          costUsd: b.cost.usd,
        },
        sortKey,
        sortDir,
      ),
    );

    const groupBuckets = sortedChildren.map(c => c.bucket);
    const first = sortedChildren[0];
    const totalTokens = sumOptionalValues(sortedChildren.map(c => c.totalTokens));
    const requests = sumOptionalValues(sortedChildren.map(c => c.requests));
    const inputTokens = sumOptionalValues(sortedChildren.map(c => c.inputTokens));
    const cacheReadTokens = sumOptionalValues(sortedChildren.map(c => c.cacheReadTokens));
    const share = totalWindowTokens > 0 && totalTokens !== null ? totalTokens / totalWindowTokens : 0;

    let primaryLabel: string;
    let secondaryLabel: string;
    let groupId: string;
    let rawIdHint: string | null = null;
    if (perspective === "plans") {
      primaryLabel = first.planLabel;
      secondaryLabel = sortedChildren.length === 1 ? first.modelLabel : `${sortedChildren.length} models`;
      groupId = `plan:${key || "unknown-plan"}`;
      rawIdHint = first.hasDistinctRawPlan ? first.rawPlan : null;
    } else if (perspective === "models") {
      primaryLabel = first.modelLabel;
      secondaryLabel = sortedChildren.length === 1 ? first.planLabel : `${sortedChildren.length} plans`;
      groupId = `model:${key}`;
    } else {
      primaryLabel = first.clientLabel;
      const distinctPlans = new Set(sortedChildren.map(c => c.rawPlan || c.planLabel)).size;
      const distinctModels = new Set(sortedChildren.map(c => c.modelLabel)).size;
      if (sortedChildren.length === 1) {
        secondaryLabel = `${first.planLabel} · ${first.modelLabel}`;
      } else {
        const planPart = `${distinctPlans} ${distinctPlans === 1 ? "plan" : "plans"}`;
        const modelPart = `${distinctModels} ${distinctModels === 1 ? "model" : "models"}`;
        secondaryLabel = `${planPart} · ${modelPart}`;
      }
      groupId = `client:${key || "unknown"}`;
      if (first.clientId && first.clientId !== "unknown" && first.clientId.toLowerCase() !== first.clientLabel.toLowerCase()) {
        rawIdHint = first.clientId;
      }
    }

    groups.push({
      id: groupId,
      perspective,
      rawPlan: perspective === "plans" ? first.rawPlan : "",
      plan: perspective === "plans" ? first.plan : undefined,
      primaryLabel,
      secondaryLabel,
      rawIdHint,
      requests,
      totalTokens,
      share,
      speed: aggregateWeightedSpeed(groupBuckets),
      ttft: aggregateWeightedLatency(groupBuckets, "avgTtftMs", "ttftSamples"),
      duration: aggregateWeightedLatency(groupBuckets, "avgDurationMs", "durationSamples"),
      cacheHit: cacheHitRate(inputTokens, cacheReadTokens),
      cost: aggregateGroupCost(sortedChildren.map(c => c.cost)),
      children: sortedChildren,
    });
  }

  groups.sort((a, b) =>
    compareSortableItems(
      {
        name: a.primaryLabel,
        secondaryName: a.rawPlan || a.secondaryLabel,
        id: a.id,
        totalTokens: a.totalTokens,
        requests: a.requests,
        speed: a.speed,
        cacheHit: a.cacheHit,
        costUsd: a.cost.usd,
      },
      {
        name: b.primaryLabel,
        secondaryName: b.rawPlan || b.secondaryLabel,
        id: b.id,
        totalTokens: b.totalTokens,
        requests: b.requests,
        speed: b.speed,
        cacheHit: b.cacheHit,
        costUsd: b.cost.usd,
      },
      sortKey,
      sortDir,
    ),
  );

  return { groups, totalGroupCount };
}

export interface UsageDrilldownResult {
  readonly group: UsageGroupItem;
  readonly pairs: readonly UsagePairItem[];
  readonly totalPairCount: number;
}

/**
 * Filter and sort a drilled-down group's opposite-dimension pairs in place while
 * preserving full-window token shares.
 */
export function filterAndSortDrilldownPairs(
  group: UsageGroupItem,
  query: string,
  sortKey: UsageSortKey,
  sortDir: UsageSortDir,
): UsageDrilldownResult {
  const normalizedQuery = query.trim().toLowerCase();
  const perspective = group.perspective;
  const matching = normalizedQuery === ""
    ? group.children
    : group.children.filter(pair =>
      perspective === "plans"
        ? pair.modelLabel.toLowerCase().includes(normalizedQuery)
        : perspective === "models"
          ? (
            pair.rawPlan.toLowerCase().includes(normalizedQuery) ||
            pair.planLabel.toLowerCase().includes(normalizedQuery) ||
            (pair.plan?.name?.toLowerCase().includes(normalizedQuery) ?? false)
          )
          : (
            pair.rawPlan.toLowerCase().includes(normalizedQuery) ||
            pair.planLabel.toLowerCase().includes(normalizedQuery) ||
            (pair.plan?.name?.toLowerCase().includes(normalizedQuery) ?? false) ||
            pair.modelLabel.toLowerCase().includes(normalizedQuery)
          ),
    );

  const pairs = [...matching].sort((a, b) =>
    compareSortableItems(
      {
        name: perspective === "plans" ? a.modelLabel : perspective === "models" ? a.planLabel : `${a.planLabel} · ${a.modelLabel}`,
        secondaryName: perspective === "plans" ? a.rawPlan : a.modelLabel,
        id: a.id,
        totalTokens: a.totalTokens,
        requests: a.requests,
        speed: a.speed,
        cacheHit: a.cacheHit,
        costUsd: a.cost.usd,
      },
      {
        name: perspective === "plans" ? b.modelLabel : perspective === "models" ? b.planLabel : `${b.planLabel} · ${b.modelLabel}`,
        secondaryName: perspective === "plans" ? b.rawPlan : b.modelLabel,
        id: b.id,
        totalTokens: b.totalTokens,
        requests: b.requests,
        speed: b.speed,
        cacheHit: b.cacheHit,
        costUsd: b.cost.usd,
      },
      sortKey,
      sortDir,
    ),
  );

  return {
    group,
    pairs,
    totalPairCount: group.children.length,
  };
}
