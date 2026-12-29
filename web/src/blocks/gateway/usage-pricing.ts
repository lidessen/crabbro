import type { UsageBucketView } from "../../gateway-contract";

/** Fixed public direct standard API-equivalent rates as of 2026-12-24 (USD per 1M tokens). */
export const pricingAsOf = "2026-12-24";
export const pricingSources = [
  { label: "OpenAI Models", href: "https://developers.openai.com/api/docs/models/" },
  { label: "Anthropic Claude Pricing", href: "https://platform.claude.com/docs/en/about-claude/pricing" },
] as const;

export interface RateCard {
  readonly provider: "OpenAI" | "Anthropic";
  readonly label: string;
  readonly inputPerM: number;
  readonly cacheReadPerM: number;
  readonly outputPerM: number;
  /** Claude 5-minute cache write is billed at 1.25x standard input price. */
  readonly cacheWriteMultiplier?: number;
}

function openaiRate(label: string, inputPerM: number, cacheReadPerM: number, outputPerM: number): RateCard {
  return { provider: "OpenAI", label, inputPerM, cacheReadPerM, outputPerM };
}

function anthropicRate(label: string, inputPerM: number, cacheReadPerM: number, outputPerM: number): RateCard {
  return { provider: "Anthropic", label, inputPerM, cacheReadPerM, outputPerM, cacheWriteMultiplier: 1.25 };
}

const sonnet45 = anthropicRate("Claude Sonnet 4.5", 3, 0.3, 15);
const sonnet46 = anthropicRate("Claude Sonnet 4.6", 3, 0.3, 15);
const haiku45 = anthropicRate("Claude Haiku 4.5", 1, 0.1, 5);

/** Exact model IDs only; no prefix, substring, or case-insensitive guessing. */
const rates: Readonly<Record<string, RateCard>> = {
  // OpenAI — inputTokens excludes cached reads; outputTokens includes reasoning tokens.
  "gpt-4.1-mini": openaiRate("gpt-4.1-mini", 0.40, 0.10, 1.60),
  "gpt-5.4": openaiRate("gpt-5.4", 2.50, 0.25, 15),
  "gpt-5.4-mini": openaiRate("gpt-5.4-mini", 0.75, 0.075, 4.50),
  "gpt-5-mini": openaiRate("gpt-5-mini", 0.25, 0.025, 2),
  "gpt-5.2": openaiRate("gpt-5.2", 1.75, 0.175, 14),

  // Anthropic direct API.
  "claude-sonnet-4-5": sonnet45,
  "claude-sonnet-4-6": sonnet46,
  "claude-haiku-4-5": haiku45,
  "claude-opus-4-6": anthropicRate("Claude Opus 4.6", 5, 0.5, 25),

  // Bedrock and Vertex Sonnet 4.5 IDs used in this repository's reference/config.
  "us.anthropic.claude-sonnet-4-5-v1": sonnet45,
  "anthropic.claude-sonnet-4-5-20250929-v1:0": sonnet45,
  "us.anthropic.claude-sonnet-4-5-20250929-v1:0": sonnet45,
  "eu.anthropic.claude-sonnet-4-5-20250929-v1:0": sonnet45,
  "apac.anthropic.claude-sonnet-4-5-20250929-v1:0": sonnet45,
  "claude-sonnet-4-5@20250929": sonnet45,
  "us.anthropic.claude-haiku-4-5-v1": haiku45,
};

/** Only explicitly listed canonical aliases are mapped; everything else stays exact. */
const aliases: Readonly<Record<string, string>> = {
  "claude-sonnet-4-5-20250929": "claude-sonnet-4-5",
};

export interface CostEstimate {
  readonly usd: number | null;
  readonly card: RateCard | null;
  readonly status: "priced" | "unpriced";
  readonly basis: string;
}

function optionalTokens(value: number | null | undefined): number | null {
  return typeof value === "number" && Number.isFinite(value) && value >= 0 ? value : null;
}

export function rateForModel(model: string | null | undefined): RateCard | null {
  if (typeof model !== "string") return null;
  const key = model.trim();
  return rates[aliases[key] ?? key] ?? null;
}

export function formatBasis(card: RateCard): string {
  const numbers = `${card.inputPerM} / ${card.cacheReadPerM} / ${card.outputPerM} per 1M`;
  return card.provider === "Anthropic"
    ? `Anthropic · ${card.label} · ${numbers} · 1.25× 5-min cache write`
    : `OpenAI · ${card.label} · ${numbers}`;
}

/**
 * API-equivalent USD estimate. Prefers backend-computed cost from explicit
 * plan/model pricing config when present, then falls back to the built-in
 * public rate card. Missing token fields are never coerced to zero: a matched
 * model with missing data is reported as Unpriced.
 */
export function estimateCost(bucket: UsageBucketView | null | undefined): CostEstimate {
  if (typeof bucket?.estCostUsd === "number" && Number.isFinite(bucket.estCostUsd) && bucket.estCostUsd >= 0) {
    const basis = typeof bucket.costBasis === "string" && bucket.costBasis.trim()
      ? bucket.costBasis.trim()
      : "Configured model pricing";
    return { usd: bucket.estCostUsd, card: null, status: "priced", basis };
  }
  const card = rateForModel(bucket?.model);
  if (!card) return { usd: null, card: null, status: "unpriced", basis: "Unpriced · no exact rate" };

  const input = optionalTokens(bucket?.inputTokens);
  const cacheRead = optionalTokens(bucket?.cacheReadTokens);
  const output = optionalTokens(bucket?.outputTokens);
  const cacheWrite = card.provider === "Anthropic" ? optionalTokens(bucket?.cacheWriteTokens) : null;
  if (input === null || cacheRead === null || output === null || (card.provider === "Anthropic" && cacheWrite === null)) {
    return { usd: null, card, status: "unpriced", basis: "Unpriced · missing token fields" };
  }

  // OpenAI inputTokens already excludes cached reads and outputTokens already
  // includes reasoning tokens, so neither is added or subtracted again.
  const cacheWritePerM = card.cacheWriteMultiplier ? card.inputPerM * card.cacheWriteMultiplier : 0;
  const usd = (
    input * card.inputPerM +
    cacheRead * card.cacheReadPerM +
    (cacheWrite ?? 0) * cacheWritePerM +
    output * card.outputPerM
  ) / 1_000_000;
  return { usd, card, status: "priced", basis: formatBasis(card) };
}

const usdFormatter = new Intl.NumberFormat("en-US", {
  style: "currency", currency: "USD", minimumFractionDigits: 2, maximumFractionDigits: 2,
});

export function formatUsd(usd: number | null | undefined): string {
  if (typeof usd !== "number" || !Number.isFinite(usd) || usd < 0) return "—";
  if (usd === 0) return "$0.00";
  if (usd < 0.01) return "<$0.01";
  return usdFormatter.format(usd);
}

export interface CostCoverage {
  readonly priced: number;
  readonly total: number;
  readonly state: "full" | "partial" | "unpriced" | "empty";
  readonly label: string;
}

export function costCoverage(estimates: readonly CostEstimate[]): CostCoverage {
  const total = estimates.length;
  const priced = estimates.filter(e => e.status === "priced").length;
  if (total === 0) return { priced, total, state: "empty", label: "—" };
  const state = priced === 0 ? "unpriced" : priced === total ? "full" : "partial";
  return { priced, total, state, label: `${priced} of ${total} priced` };
}
