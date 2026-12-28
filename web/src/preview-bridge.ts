import type {
  CaptureBrowserResult,
  NativePlugin,
  OpenCodeAccountStatus,
  OpenCodeAuthCompleteRequest,
  OpenCodeAuthCompleteResponse,
  OpenCodeAuthStartRequest,
  OpenCodeAuthStartResponse,
  OpenCodeInstallRequest,
  OpenCodeModelsResponse,
  OpenCodeProvider,
  PluginsSnapshot,
  RequestDetail,
  RecordingState,
  SecretSummary,
  UnifiedPluginRecord,
} from "./bridge";
import type { OffloadRule, Rule, Snapshot } from "./data";
import type {
  ExchangeView,
  GatewayActions,
  GatewaySnapshot,
  PlanView,
  ResetGuardView,
  ResetHistoryView,
  ResetQuotaResult,
  RouteView,
  UsageBucketView,
  UsagePoint,
  UsageTrend,
  UsageWindow,
} from "./gateway-contract";

const PREVIEW_UDS_PATH = "~/.crabbro/proxy.sock";

function hoursFromNow(hours: number): string {
  return new Date(Date.now() + hours * 3_600_000).toISOString();
}

function createInitialPlans(): PlanView[] {
  return [
    {
      id: "anthropic-pro",
      name: "Anthropic Claude",
      provider: "anthropic",
      description: "Primary Anthropic Messages API subscription",
      billing: { kind: "subscription", cycle: "monthly", allowance: "tiered" },
      billingSummary: "Subscription · Monthly · Tier 4",
      state: "ready",
      endpoints: ["anthropic"],
      keyState: { id: "key_anthropic_primary", state: "ready" },
      quotaWindows: [
        {
          name: "5h rolling",
          remainingRatio: 0.72,
          state: "ok",
          timeLeftRatio: 0.61,
          surplus: 0.11,
          mode: "rolling",
          resetAt: hoursFromNow(2),
          source: "provider",
        },
        {
          name: "Weekly cap",
          remainingRatio: 0.41,
          state: "ok",
          timeLeftRatio: 0.35,
          mode: "calendar",
          resetAt: hoursFromNow(72),
          source: "provider",
        },
      ],
      quotaFreshness: "fresh",
      supportsReset: true,
      supportedResetScopes: ["fiveHour", "weekly"],
      resets: [
        { scope: "fiveHour", expiresAt: hoursFromNow(18) },
        { scope: "fiveHour", expiresAt: hoursFromNow(96) },
        { scope: "weekly" },
      ],
      resetsRemaining: 3,
      soonestResetExpiry: hoursFromNow(18),
      reminders: [
        {
          planId: "anthropic-pro",
          kind: "expiring_coupon",
          scope: "fiveHour",
          message: "fiveHour reset coupon expires in 18 hours with 72% window remaining.",
          expiresAt: hoursFromNow(18),
          remainingPct: 72,
        },
      ],
      autoReset: {
        enabled: true,
        scopes: ["fiveHour"],
        expiringWithin: "12h",
        minInterval: "30m",
        safeguard: {
          enabled: true,
          leadTime: "6h",
          minUsedPercent: 90,
        },
      },
      quotaReminder: { leadTime: "24h" },
      resetScopes: ["fiveHour", "fiveHour", "weekly"],
    },
    {
      id: "bedrock-us-east",
      name: "AWS Bedrock",
      provider: "bedrock",
      description: "Cross-region Bedrock Claude failover capacity",
      billing: { kind: "payg", cycle: "monthly", allowance: "metered" },
      billingSummary: "Pay-as-you-go · Monthly · Metered",
      state: "ready",
      endpoints: ["anthropic"],
      keyState: { id: "key_bedrock_iam", state: "ready" },
      quotaWindows: [
        {
          name: "RPM budget",
          remainingRatio: 0.24,
          state: "warn",
          timeLeftRatio: 0.45,
          mode: "token-bucket",
          resetAt: hoursFromNow(0.25),
          source: "local-tracker",
        },
      ],
      quotaFreshness: "fresh",
      supportsReset: false,
      quotaReminder: { leadTime: "24h" },
    },
    {
      id: "openai-direct",
      name: "OpenAI Direct",
      provider: "openai",
      description: "GPT-4.1 & Responses API workhorse",
      billing: {
        kind: "token-pass",
        cycle: "one-time",
        allowance: "expiring",
        expiresAt: "2027-06-01T00:00:00Z",
      },
      billingSummary: "Token pass · One-time · Expiring",
      state: "cooling",
      endpoints: ["openai-chat", "openai-responses"],
      keyState: { id: "key_openai_org", state: "cooling" },
      quotaWindows: [
        {
          name: "Daily tokens",
          remainingRatio: 0.11,
          state: "critical",
          timeLeftRatio: 0.28,
          mode: "daily",
          resetAt: hoursFromNow(6),
          source: "provider",
        },
      ],
      quotaFreshness: "fresh",
      supportsReset: true,
      supportedResetScopes: ["fiveHour", "weekly"],
      resets: [],
      resetsRemaining: 0,
      autoReset: {
        enabled: false,
        safeguard: { enabled: false },
      },
      quotaReminder: { leadTime: "12h" },
    },
    {
      id: "vertex-eu",
      name: "Google Vertex AI",
      provider: "vertex",
      description: "EU regional Anthropic & Gemini fallback",
      state: "ready",
      endpoints: ["anthropic", "gemini"],
      keyState: { id: "key_vertex_sa", state: "ready" },
      quotaWindows: [
        {
          name: "Minute quota",
          remainingRatio: 0.89,
          state: "ok",
          mode: "sliding",
          resetAt: hoursFromNow(0.05),
          source: "provider",
        },
      ],
      quotaFreshness: "stale",
      lastQuotaError: "Provider quota endpoint returned HTTP 503 during background poll.",
      supportsReset: true,
      supportedResetScopes: ["weekly"],
      resets: [],
      resetsRemaining: 0,
      resetListError: "Provider coupon endpoint returned HTTP 503.",
      quotaReminder: { leadTime: "24h" },
    },
  ];
}

function createInitialRoutes(): RouteView[] {
  return [
    {
      id: "coding-main",
      name: "coding-main",
      family: "anthropic",
      preset: "quality-cache-quota",
      priority: 10,
      protocols: ["anthropic-messages", "openai-responses"],
      enabled: true,
      fallback: true,
      targets: [
        {
          plan: "anthropic-pro",
          model: "claude-sonnet-4-5",
          endpointProtocol: "anthropic-messages",
          priority: 100,
          whenTier: ["reasoning", "coding"],
          enabled: true,
        },
        {
          plan: "bedrock-us-east",
          model: "us.anthropic.claude-sonnet-4-5-v1",
          endpointProtocol: "bedrock-converse",
          priority: 80,
          whenTier: ["coding", "fallback"],
          enabled: true,
        },
        {
          plan: "vertex-eu",
          model: "claude-sonnet-4-5@20250929",
          endpointProtocol: "vertex-anthropic",
          priority: 60,
          enabled: true,
        },
      ],
    },
    {
      id: "realtime-eu",
      name: "realtime-eu",
      family: "openai",
      preset: "low-latency",
      priority: 20,
      protocols: ["openai-chat", "openai-responses"],
      enabled: true,
      fallback: true,
      targets: [
        {
          plan: "openai-direct",
          model: "gpt-4.1-mini",
          endpointProtocol: "openai-chat",
          priority: 100,
          whenTier: ["fast"],
          enabled: true,
        },
        {
          plan: "vertex-eu",
          model: "gemini-2.5-flash",
          endpointProtocol: "google-genai",
          priority: 70,
          enabled: true,
        },
      ],
    },
    {
      id: "summary-fast",
      name: "summary-fast",
      family: "openai",
      preset: "cost-optimized",
      priority: 30,
      protocols: ["openai-responses"],
      enabled: true,
      fallback: false,
      targets: [
        {
          plan: "openai-direct",
          model: "gpt-4.1-mini",
          endpointProtocol: "openai-responses",
          priority: 100,
          enabled: true,
        },
      ],
    },
    {
      id: "experimental-canary",
      name: "experimental-canary",
      family: "anthropic",
      preset: "canary",
      priority: 5,
      protocols: ["anthropic-messages"],
      enabled: false,
      fallback: false,
      targets: [
        {
          plan: "bedrock-us-east",
          model: "us.anthropic.claude-haiku-4-5-v1",
          endpointProtocol: "bedrock-converse",
          priority: 50,
          enabled: false,
        },
      ],
    },
  ];
}

const PREVIEW_TREND_END_MS = Date.UTC(2026, 11, 23, 14, 30, 0);

/** Largest-remainder apportionment so bucket integers always sum strictly to `total`. */
function apportionIntegers(total: number, weights: readonly number[]): number[] {
  const safeTotal = Math.max(0, Math.round(total));
  const count = weights.length;
  if (count === 0) return [];
  const weightSum = weights.reduce((sum, w) => sum + Math.max(0, w), 0);
  if (safeTotal === 0 || weightSum <= 0) return new Array(count).fill(0);

  const floors: number[] = new Array(count);
  const remainders: { index: number; frac: number }[] = new Array(count);
  let assigned = 0;

  for (let i = 0; i < count; i += 1) {
    const exact = (safeTotal * Math.max(0, weights[i])) / weightSum;
    const base = Math.floor(exact);
    floors[i] = base;
    assigned += base;
    remainders[i] = { index: i, frac: exact - base };
  }

  let left = safeTotal - assigned;
  remainders.sort((a, b) => (b.frac !== a.frac ? b.frac - a.frac : a.index - b.index));
  for (let i = 0; i < left; i += 1) {
    floors[remainders[i].index] += 1;
  }
  return floors;
}

function buildTrendWeights(count: number, phase: number, style: "1h" | "24h" | "7d"): number[] {
  const weights: number[] = new Array(count);
  for (let i = 0; i < count; i += 1) {
    const t = count <= 1 ? 0 : i / (count - 1);
    let shape: number;
    if (style === "1h") {
      const surge = 0.65 * Math.exp(-(((t - 0.72) / 0.16) ** 2));
      const shoulder = 0.42 * Math.exp(-(((t - 0.28) / 0.18) ** 2));
      const wave = 0.12 * Math.sin(t * Math.PI * 6 + phase) + 0.06 * Math.cos(t * Math.PI * 11 + phase * 1.3);
      shape = 0.34 + surge + shoulder + wave;
    } else if (style === "24h") {
      const morning = 0.72 * Math.exp(-(((t - 0.36) / 0.14) ** 2));
      const afternoon = 0.96 * Math.exp(-(((t - 0.74) / 0.16) ** 2));
      const late = 0.26 * Math.exp(-(((t - 0.95) / 0.09) ** 2));
      const wave = 0.1 * Math.sin(t * Math.PI * 8 + phase) + 0.05 * Math.cos(t * Math.PI * 14 + phase * 0.7);
      shape = 0.14 + morning + afternoon + late + wave;
    } else {
      const workday = 0.55 + 0.45 * Math.sin(t * Math.PI * 7 - Math.PI / 2 + phase * 0.4);
      const midweekPeak = 0.38 * Math.exp(-(((t - 0.56) / 0.22) ** 2));
      const ramp = 0.22 * t;
      const wave = 0.08 * Math.cos(t * Math.PI * 13 + phase);
      shape = 0.2 + workday * 0.55 + midweekPeak + ramp + wave;
    }
    weights[i] = Math.max(0.05, shape);
  }
  return weights;
}

function buildTrendSeries(
  totals: { requests: number; errors: number; totalTokens: number; retries: number },
  weights: readonly number[],
  tokenPhase: number,
  spikeIndices: readonly number[],
): UsagePoint[] {
  const tokenWeights = weights.map((w, i) => w * (0.9 + 0.2 * (0.5 + 0.5 * Math.sin(i * 0.47 + tokenPhase))));
  const spikeWeights = weights.map((w, i) => {
    const spike = spikeIndices.includes(i) ? 4.2 : 0.05;
    return spike + w * 0.25;
  });

  const requests = apportionIntegers(totals.requests, weights);
  const totalTokens = apportionIntegers(totals.totalTokens, tokenWeights);
  const errors = apportionIntegers(totals.errors, spikeWeights);
  const retries = apportionIntegers(totals.retries, spikeWeights.map((w, i) => w + (i % 7 === 0 ? 0.4 : 0)));

  return weights.map((_, i) => ({
    requests: requests[i],
    errors: errors[i],
    totalTokens: totalTokens[i],
    retries: retries[i],
  }));
}

function buildPreviewTrend(
  window: UsageWindow,
  totals: UsageBucketView,
  prevTotals: { requests: number; errors: number; totalTokens: number; retries: number },
): UsageTrend {
  const spec: Record<UsageWindow, { buckets: number; stepMs: number }> = {
    "1h": { buckets: 60, stepMs: 60_000 },
    "24h": { buckets: 48, stepMs: 30 * 60_000 },
    "7d": { buckets: 56, stepMs: 3 * 3_600_000 },
  };
  const { buckets, stepMs } = spec[window];
  const startMs = PREVIEW_TREND_END_MS - buckets * stepMs;
  const currentWeights = buildTrendWeights(buckets, 0.35, window);
  const previousWeights = buildTrendWeights(buckets, 1.9, window).map(
    (w, i) => w * (0.92 + 0.14 * Math.sin(i * 0.31 + 0.8)),
  );
  const current = buildTrendSeries(
    {
      requests: totals.requests,
      errors: totals.errors,
      totalTokens: totals.totalTokens,
      retries: totals.retries ?? 0,
    },
    currentWeights,
    0.6,
    window === "1h" ? [17, 43] : window === "24h" ? [16, 33, 35] : [12, 29, 44],
  );
  const previous = buildTrendSeries(
    prevTotals,
    previousWeights,
    1.7,
    window === "1h" ? [22, 48] : window === "24h" ? [14, 28, 39] : [9, 25, 41],
  );
  return { startMs, stepMs, current, previous };
}

type RawPreviewUsageBucket = Omit<UsageBucketView, "totalTokens" | "cacheHitRatio">;

function finalizeUsageBucket(raw: RawPreviewUsageBucket): UsageBucketView {
  const cacheRead = typeof raw.cacheReadTokens === "number" ? raw.cacheReadTokens : undefined;
  const cacheWrite = typeof raw.cacheWriteTokens === "number" ? raw.cacheWriteTokens : undefined;
  const reasoning = typeof raw.reasoningTokens === "number" ? raw.reasoningTokens : undefined;
  const totalTokens =
    raw.inputTokens +
    raw.outputTokens +
    (cacheRead ?? 0) +
    (cacheWrite ?? 0) +
    (reasoning ?? 0);
  const cacheDenom = cacheRead !== undefined ? raw.inputTokens + cacheRead : 0;
  const cacheHitRatio = cacheRead !== undefined && cacheDenom > 0 ? cacheRead / cacheDenom : undefined;
  return {
    ...raw,
    totalTokens,
    ...(cacheHitRatio !== undefined ? { cacheHitRatio } : {}),
  };
}

function summarizeUsage(
  window: UsageWindow,
  rawBuckets: RawPreviewUsageBucket[],
  prevTotals: { requests: number; errors: number; totalTokens: number; retries: number },
): GatewaySnapshot["usage"] {
  const buckets = rawBuckets.map(finalizeUsageBucket);
  const totals = buckets.reduce<UsageBucketView>(
    (acc, bucket) => ({
      plan: "",
      model: "",
      requests: acc.requests + bucket.requests,
      errors: acc.errors + bucket.errors,
      retries: (acc.retries ?? 0) + (bucket.retries ?? 0),
      inputTokens: acc.inputTokens + bucket.inputTokens,
      outputTokens: acc.outputTokens + bucket.outputTokens,
      totalTokens: acc.totalTokens + bucket.totalTokens,
    }),
    { plan: "", model: "", requests: 0, errors: 0, retries: 0, inputTokens: 0, outputTokens: 0, totalTokens: 0 },
  );
  // Offline sample: optional token breakdowns and request-weighted performance aggregates.
  const sumOptional = (field: "cacheReadTokens" | "cacheWriteTokens" | "reasoningTokens") => {
    let sum = 0;
    for (const b of buckets) {
      const value = b[field];
      if (typeof value !== "number") return undefined;
      sum += value;
    }
    return sum;
  };
  const weight = buckets.reduce((sum, b) => sum + b.requests, 0);
  const weighted = (field: "avgTtftMs" | "avgDurationMs" | "avgTokensPerSec") =>
    weight > 0 && buckets.every(b => typeof b[field] === "number")
      ? buckets.reduce((sum, b) => sum + (b[field] ?? 0) * b.requests, 0) / weight
      : undefined;
  const cacheReadTokens = sumOptional("cacheReadTokens");
  const cacheDenom = cacheReadTokens !== undefined ? totals.inputTokens + cacheReadTokens : 0;
  Object.assign(totals, {
    cacheReadTokens,
    cacheWriteTokens: sumOptional("cacheWriteTokens"),
    reasoningTokens: sumOptional("reasoningTokens"),
    cacheHitRatio: cacheReadTokens !== undefined && cacheDenom > 0 ? cacheReadTokens / cacheDenom : undefined,
    avgTtftMs: weighted("avgTtftMs"),
    avgDurationMs: weighted("avgDurationMs"),
    avgTokensPerSec: weighted("avgTokensPerSec"),
  });
  return { window, totals, buckets, trend: buildPreviewTrend(window, totals, prevTotals) };
}

const USAGE_BY_WINDOW: Record<UsageWindow, GatewaySnapshot["usage"]> = {
  "1h": summarizeUsage(
    "1h",
    [
      {
        plan: "anthropic-pro",
        model: "claude-sonnet-4-5",
        requests: 48,
        errors: 2,
        retries: 2,
        inputTokens: 142_000,
        outputTokens: 38_400,
        cacheReadTokens: 121_000,
        cacheWriteTokens: 18_000,
        reasoningTokens: 8_600,
        avgTtftMs: 420,
        avgDurationMs: 2_450,
        avgTokensPerSec: 56.8,
      },
      {
        plan: "bedrock-us-east",
        model: "us.anthropic.claude-sonnet-4-5-v1",
        requests: 12,
        errors: 0,
        retries: 0,
        inputTokens: 34_800,
        outputTokens: 9_600,
        cacheReadTokens: 15_600,
        cacheWriteTokens: 3_200,
        reasoningTokens: 2_100,
        avgTtftMs: 610,
        avgDurationMs: 3_120,
        avgTokensPerSec: 48.2,
      },
      {
        plan: "openai-direct",
        model: "gpt-4.1-mini",
        requests: 35,
        errors: 1,
        retries: 1,
        inputTokens: 58_200,
        outputTokens: 14_900,
        cacheReadTokens: 35_600,
        avgTtftMs: 260,
        avgDurationMs: 1_180,
        avgTokensPerSec: 92.5,
      },
    ],
    { requests: 82, errors: 4, totalTokens: 432_000, retries: 4 },
  ),
  "24h": summarizeUsage(
    "24h",
    [
      {
        plan: "anthropic-pro",
        model: "claude-sonnet-4-5",
        requests: 642,
        errors: 14,
        retries: 16,
        inputTokens: 1_940_000,
        outputTokens: 485_000,
        cacheReadTokens: 1_522_000,
        cacheWriteTokens: 214_000,
        reasoningTokens: 118_000,
        avgTtftMs: 435,
        avgDurationMs: 2_380,
        avgTokensPerSec: 58.4,
      },
      {
        plan: "bedrock-us-east",
        model: "us.anthropic.claude-sonnet-4-5-v1",
        requests: 128,
        errors: 2,
        retries: 1,
        inputTokens: 392_000,
        outputTokens: 108_000,
        cacheReadTokens: 193_000,
        cacheWriteTokens: 41_000,
        reasoningTokens: 24_000,
        avgTtftMs: 625,
        avgDurationMs: 3_050,
        avgTokensPerSec: 49.1,
      },
      {
        plan: "openai-direct",
        model: "gpt-4.1-mini",
        requests: 410,
        errors: 6,
        retries: 4,
        inputTokens: 690_000,
        outputTokens: 174_000,
        cacheReadTokens: 388_000,
        avgTtftMs: 255,
        avgDurationMs: 1_140,
        avgTokensPerSec: 94.6,
      },
      {
        plan: "vertex-eu",
        model: "claude-sonnet-4-5@20250929",
        requests: 64,
        errors: 1,
        retries: 0,
        inputTokens: 184_000,
        outputTokens: 46_000,
        cacheReadTokens: 75_000,
        cacheWriteTokens: 12_000,
        reasoningTokens: 10_500,
        avgTtftMs: 690,
        avgDurationMs: 3_340,
        avgTokensPerSec: 45.7,
      },
    ],
    { requests: 1_048, errors: 27, totalTokens: 5_680_000, retries: 24 },
  ),
  "7d": summarizeUsage(
    "7d",
    [
      {
        plan: "anthropic-pro",
        model: "claude-sonnet-4-5",
        requests: 4_120,
        errors: 62,
        retries: 78,
        inputTokens: 12_840_000,
        outputTokens: 3_210_000,
        cacheReadTokens: 9_285_000,
        cacheWriteTokens: 1_420_000,
        reasoningTokens: 780_000,
        avgTtftMs: 430,
        avgDurationMs: 2_410,
        avgTokensPerSec: 57.2,
      },
      {
        plan: "bedrock-us-east",
        model: "us.anthropic.claude-sonnet-4-5-v1",
        requests: 890,
        errors: 11,
        retries: 9,
        inputTokens: 2_610_000,
        outputTokens: 710_000,
        cacheReadTokens: 1_342_000,
        cacheWriteTokens: 286_000,
        reasoningTokens: 155_000,
        avgTtftMs: 620,
        avgDurationMs: 3_080,
        avgTokensPerSec: 48.5,
      },
      {
        plan: "openai-direct",
        model: "gpt-4.1-mini",
        requests: 2_740,
        errors: 28,
        retries: 19,
        inputTokens: 4_480_000,
        outputTokens: 1_190_000,
        cacheReadTokens: 2_412_000,
        avgTtftMs: 250,
        avgDurationMs: 1_150,
        avgTokensPerSec: 96.1,
      },
      {
        plan: "vertex-eu",
        model: "claude-sonnet-4-5@20250929",
        requests: 430,
        errors: 7,
        retries: 4,
        inputTokens: 1_240_000,
        outputTokens: 315_000,
        cacheReadTokens: 458_000,
        cacheWriteTokens: 79_000,
        reasoningTokens: 68_000,
        avgTtftMs: 675,
        avgDurationMs: 3_260,
        avgTokensPerSec: 46.8,
      },
    ],
    { requests: 7_490, errors: 121, totalTokens: 38_420_000, retries: 118 },
  ),
};

function createInitialRules(): Rule[] {
  return [
    { id: "offload-claude-code", name: "Claude Code gateway offload", enabled: true, priority: 100 },
    { id: "offload-cursor-chat", name: "Cursor chat offload", enabled: true, priority: 90 },
    { id: "offload-responses-dynamic", name: "Responses dynamic offload", enabled: false, priority: 80 },
    { id: "strip-tracking-headers", name: "Strip telemetry headers", enabled: true, priority: 50 },
    { id: "storefront-timeout-guard", name: "Storefront upstream guard", enabled: true, priority: 40 },
  ];
}

function createInitialOffloads(): OffloadRule[] {
  return [
    {
      id: "offload-claude-code",
      name: "Claude Code gateway offload",
      match: "POST api.anthropic.com/v1/messages",
      targets: ["coding-main", "claude-sonnet-4-5"],
      source: "gateway-plan",
      enabled: true,
    },
    {
      id: "offload-cursor-chat",
      name: "Cursor chat offload",
      match: "POST api.openai.com/v1/chat/completions",
      targets: ["realtime-eu", "gpt-4.1-mini"],
      source: "file",
      enabled: true,
    },
    {
      id: "offload-responses-dynamic",
      name: "Responses dynamic offload",
      match: "POST api.openai.com/v1/responses",
      targets: ["${{ vars.target }}", "summary-fast"],
      source: "file",
      enabled: false,
    },
  ];
}

function createInitialRequests(): ExchangeView[] {
  return [
    {
      id: "req_01J9K4M8X2P7",
      sourceId: "Claude Code",
      startedAt: "2026-12-23T14:32:08Z",
      method: "POST",
      url: "https://api.anthropic.com/v1/messages",
      status: 200,
      durationMs: 1240,
      kind: "proxy",
      gatewayRoute: "coding-main",
      gatewayPlan: "bedrock-us-east",
      gatewayModel: "us.anthropic.claude-sonnet-4-5-v1",
      offloadAttempts: [{ ruleId: "offload-claude-code", outcome: "forwarded" }],
      gatewayTrace: {
        routeId: "coding-main",
        chosenPlan: "bedrock-us-east",
        chosenModel: "us.anthropic.claude-sonnet-4-5-v1",
        attempts: [
          { plan: "anthropic-pro", model: "claude-sonnet-4-5", status: 429, errorKind: "rate_limit_error", latencyMs: 180 },
          { plan: "bedrock-us-east", model: "us.anthropic.claude-sonnet-4-5-v1", status: 200, latencyMs: 1060 },
        ],
      },
    },
    {
      id: "req_01J9K3ZQ7A6V",
      sourceId: "Storefront",
      startedAt: "2026-12-23T14:31:37Z",
      method: "GET",
      url: "https://shop.example.test/api/cart",
      status: 502,
      durationMs: 6000,
      kind: "proxy",
    },
    {
      id: "req_01J9K3V2M5QD",
      sourceId: "Cursor",
      startedAt: "2026-12-23T14:31:12Z",
      method: "POST",
      url: "https://api.openai.com/v1/chat/completions",
      status: 200,
      durationMs: 640,
      kind: "gateway",
      gatewayRoute: "realtime-eu",
      gatewayPlan: "openai-direct",
      gatewayModel: "gpt-4.1-mini",
      offloadAttempts: [{ ruleId: "offload-cursor-chat", outcome: "forwarded" }],
      gatewayTrace: {
        routeId: "realtime-eu",
        chosenPlan: "openai-direct",
        chosenModel: "gpt-4.1-mini",
        attempts: [{ plan: "openai-direct", model: "gpt-4.1-mini", status: 200, latencyMs: 640 }],
      },
    },
    {
      id: "req_01J9K3R8T1WC",
      sourceId: "Claude Code",
      startedAt: "2026-12-23T14:30:46Z",
      method: "POST",
      url: "https://api.anthropic.com/v1/messages",
      status: 200,
      durationMs: 880,
      kind: "proxy",
      gatewayRoute: "coding-main",
      gatewayPlan: "vertex-eu",
      gatewayModel: "claude-sonnet-4-5@20250929",
      offloadAttempts: [{ ruleId: "offload-claude-code", outcome: "forwarded" }],
      gatewayTrace: {
        routeId: "coding-main",
        chosenPlan: "vertex-eu",
        chosenModel: "claude-sonnet-4-5@20250929",
        attempts: [
          { plan: "anthropic-pro", model: "claude-sonnet-4-5", status: 429, errorKind: "rate_limit_error", latencyMs: 140 },
          { plan: "vertex-eu", model: "claude-sonnet-4-5@20250929", status: 200, latencyMs: 740 },
        ],
      },
    },
  ];
}

function createInitialSecrets(): SecretSummary[] {
  return [
    {
      name: "anthropic-primary",
      updatedAt: "2026-12-22T10:15:00Z",
      sizeBytes: 108,
      gatewayPlans: [
        { id: "anthropic-work", provider: "anthropic", role: "apiKey" },
        { id: "anthropic-personal", provider: "anthropic", role: "apiKey" },
      ],
    },
    {
      name: "openai-work",
      updatedAt: "2026-12-21T16:40:00Z",
      sizeBytes: 56,
      gatewayPlans: [
        { id: "openai-work", provider: "openai", role: "apiKey" },
      ],
    },
    {
      name: "openai-personal",
      updatedAt: "2026-12-20T09:05:00Z",
      sizeBytes: 56,
      gatewayPlans: [
        { id: "openai-personal", provider: "openai", role: "apiKey" },
      ],
    },
    {
      name: "kimi-code-session",
      updatedAt: "2026-12-19T18:22:00Z",
      sizeBytes: 142,
      gatewayPlans: [
        { id: "kimi-code-cn", provider: "kimi", role: "session" },
      ],
    },
    {
      name: "minimax-host-id",
      updatedAt: "2026-12-18T11:30:00Z",
      sizeBytes: 36,
      gatewayPlans: [
        { id: "minimax-cn", provider: "minimax", role: "hostId" },
      ],
    },
    {
      name: "shared-gateway-key",
      updatedAt: "2026-12-16T14:50:00Z",
      sizeBytes: 64,
      gatewayPlans: [
        { id: "deepseek", provider: "deepseek", role: "apiKey" },
        { id: "zenmux", provider: "zenmux", role: "apiKey" },
      ],
    },
    {
      name: "staging-webhook-token",
      updatedAt: "2026-12-14T08:12:00Z",
      sizeBytes: 48,
      gatewayPlans: [],
    },
    {
      name: "legacy-store-entry",
      updatedAt: "2026-12-10T19:45:00Z",
      sizeBytes: 72,
      gatewayPlans: null,
    },
  ];
}

function createInitialResetHistory(): ResetHistoryView[] {
  return [
    {
      id: 42,
      startedAt: hoursFromNow(-6),
      completedAt: hoursFromNow(-5.99),
      plan: "anthropic-pro",
      scope: "fiveHour",
      automatic: false,
      couponExpiresAt: hoursFromNow(12),
      outcome: "redeemed",
    },
    {
      id: 41,
      startedAt: hoursFromNow(-26),
      completedAt: hoursFromNow(-25.99),
      plan: "openai-direct",
      scope: "weekly",
      automatic: true,
      outcome: "unverified",
    },
  ];
}

function createInitialResetGuards(): ResetGuardView[] {
  return [
    {
      id: "guard/anthropic-pro-stale",
      plan: "anthropic-pro",
      scope: "fiveHour",
      active: false,
    },
    {
      id: "guard/openai-direct-live",
      plan: "openai-direct",
      scope: "weekly",
      active: true,
    },
  ];
}

interface PreviewState {
  gatewayEnabled: boolean;
  plans: PlanView[];
  routes: RouteView[];
  rules: Rule[];
  offloads: OffloadRule[];
  requests: ExchangeView[];
  secrets: SecretSummary[];
  nativePlugins: NativePlugin[];
  openCodeProviders: OpenCodeProvider[];
  openCodeAccounts: OpenCodeAccountStatus[];
  pendingAuthSessions: Map<string, { providerId: string; planId?: string; method: string }>;
  resetHistory: ResetHistoryView[];
  resetGuards: ResetGuardView[];
  nextHistoryId: number;
  recording: RecordingState;
}

function createInitialNativePlugins(): NativePlugin[] {
  return [
    {
      id: "crabbro-header-guard",
      name: "Header Guard",
      version: "1.2.0",
      path: "builtin://header-guard",
      entry: "index.js",
      api: "crabbro/plugin-v1",
      enabled: true,
      priority: 10,
      failureMode: "fail-closed",
      isolation: "worker-sandbox",
      permissions: ["request.headers.read", "request.headers.write"],
      activation: ["proxy.request"],
      digest: "sha256:9f4b3e7c218d4029a5e3c1b07d8e6f1234567890abcdef1234567890abcdef12",
      match: {
        hosts: ["api.anthropic.com", "api.openai.com"],
        methods: ["POST"],
        pathPrefix: "/v1/",
      },
    },
    {
      id: "local-cost-annotator",
      name: "Cost Annotator",
      version: "0.3.4",
      path: "./plugins/local-cost-annotator",
      entry: "dist/main.mjs",
      api: "crabbro/plugin-v1",
      enabled: false,
      priority: 40,
      failureMode: "fail-open",
      isolation: "worker-sandbox",
      permissions: ["response.metadata.write"],
      activation: ["proxy.response"],
      digest: "sha256:2b8d7a104f3c9920d1a6b3e4f5c678901234567890abcdefabcdef1234567890",
      match: {
        pathPrefix: "/v1/messages",
      },
    },
  ];
}

function createInitialOpenCodeProviders(): OpenCodeProvider[] {
  return [
    {
      id: "opencode-anthropic-oauth",
      packageName: "@opencode/provider-anthropic",
      version: "0.9.2",
      source: "@opencode/provider-anthropic@0.9.2",
      trusted: true,
      enabled: true,
      providerId: "anthropic-oauth",
      displayName: "Anthropic OAuth (OpenCode)",
      baseUrl: "https://api.anthropic.com",
      models: [
        {
          id: "claude-sonnet-4-5",
          name: "Claude Sonnet 4.5",
          contextWindow: 200_000,
          maxOutputTokens: 16_384,
          reasoning: true,
          toolCall: true,
        },
        {
          id: "claude-opus-4-1",
          name: "Claude Opus 4.1",
          contextWindow: 200_000,
          maxOutputTokens: 32_768,
          reasoning: true,
          toolCall: true,
        },
      ],
      authMethods: [
        { index: 0, type: "oauth", label: "Browser OAuth (auto callback)" },
        { index: 1, type: "oauth", label: "Paste redirect code" },
      ],
      hasUsage: true,
      hasModelFilter: true,
      installedAt: hoursFromNow(-168),
      trustedAt: hoursFromNow(-168),
    },
    {
      id: "opencode-local-lab",
      packageName: "lab-provider-preview",
      version: "0.1.0-local",
      source: "/Users/developer/src/lab-provider-preview",
      trusted: true,
      enabled: false,
      providerId: "lab-relay",
      displayName: "Lab Relay Provider",
      baseUrl: "https://relay.example.invalid",
      models: [
        {
          id: "lab-coder-1",
          name: "Lab Coder 1",
          contextWindow: 128_000,
          maxOutputTokens: 8_192,
          reasoning: false,
          toolCall: true,
        },
      ],
      authMethods: [
        { index: 0, type: "oauth", label: "Device / code authorization" },
      ],
      hasUsage: false,
      hasModelFilter: true,
      installedAt: hoursFromNow(-36),
      trustedAt: hoursFromNow(-36),
    },
  ];
}

function createInitialOpenCodeAccounts(): OpenCodeAccountStatus[] {
  return [
    {
      planId: "anthropic-oauth-work",
      providerId: "anthropic-oauth",
      credentialRef: "opencode-anthropic-oauth-work",
      signedIn: true,
      accountId: "acct_preview_work",
      expiresAt: hoursFromNow(14 * 24),
      expired: false,
      eligibleModels: ["claude-sonnet-4-5", "claude-opus-4-1"],
    },
    {
      planId: "lab-relay-dev",
      providerId: "lab-relay",
      credentialRef: "opencode-lab-relay-dev",
      signedIn: false,
      accountId: "acct_preview_expired",
      expiresAt: hoursFromNow(-48),
      expired: true,
      eligibleModels: ["lab-coder-1"],
    },
  ];
}

function createPreviewState(): PreviewState {
  return {
    gatewayEnabled: true,
    plans: createInitialPlans(),
    routes: createInitialRoutes(),
    rules: createInitialRules(),
    offloads: createInitialOffloads(),
    requests: createInitialRequests(),
    secrets: createInitialSecrets(),
    nativePlugins: createInitialNativePlugins(),
    openCodeProviders: createInitialOpenCodeProviders(),
    openCodeAccounts: createInitialOpenCodeAccounts(),
    pendingAuthSessions: new Map(),
    resetHistory: createInitialResetHistory(),
    resetGuards: createInitialResetGuards(),
    nextHistoryId: 43,
    recording: { recording: true, id: "preview-rec-01" },
  };
}

let state: PreviewState = createPreviewState();

export function resetPreviewBridgeState() {
  state = createPreviewState();
}

export async function loadSnapshot(): Promise<Snapshot> {
  return {
    connected: true,
    udsPath: PREVIEW_UDS_PATH,
    rulesAvailable: true,
    status: {
      version: "0.14.2-preview",
      proxyAddr: "127.0.0.1:23880",
      gatewayAddr: "127.0.0.1:23881",
      mitmCertInstalled: true,
      gatewayEnabled: state.gatewayEnabled,
    },
    offloads: state.offloads.map(rule => ({ ...rule, targets: [...rule.targets] })),
    requests: state.requests.map(req => ({ ...req })),
    rules: state.rules.map(rule => ({ ...rule })),
  };
}

export async function getRequest(id: string): Promise<RequestDetail> {
  const match = state.requests.find(req => req.id === id);
  return {
    request: {
      gateway: match?.gatewayTrace,
      attribution: { app: match?.sourceId ?? "Preview client" },
      failureStage: match && match.status >= 400 ? "upstream_timeout" : undefined,
      requestHeaders: { "content-type": "application/json", "x-crabbro-preview": "redacted" },
      responseHeaders: { "content-type": "application/json" },
    },
    headers: { "x-crabbro-preview": "redacted" },
    body: JSON.stringify({ preview: true, redacted: true }),
    responseBody: JSON.stringify({ preview: true, status: match?.status ?? 200 }),
  };
}

export async function setRuleEnabled(id: string, enabled: boolean): Promise<Rule> {
  let updated: Rule | undefined;
  state.rules = state.rules.map(rule => {
    if (rule.id !== id) return rule;
    updated = { ...rule, enabled };
    return updated;
  });
  state.offloads = state.offloads.map(offload => {
    if (offload.id !== id) return offload;
    if (!updated) {
      updated = { id: offload.id, name: offload.name, enabled, priority: 50 };
    }
    return { ...offload, enabled };
  });
  if (!updated) {
    throw new Error(`Unknown preview rule: ${id}`);
  }
  return { ...updated };
}

export async function replayRequest(id: string): Promise<unknown> {
  return { requestId: id, status: 200, durationMs: 420, simulated: true };
}

export async function getGateway(window: UsageWindow): Promise<GatewaySnapshot> {
  const enabled = state.gatewayEnabled;
  const healthyPlans = state.plans.filter(plan => plan.state === "ready").length;
  return {
    status: {
      enabled,
      listenAddr: "127.0.0.1:23881",
      planCount: state.plans.length,
      healthyPlans,
      routeCount: state.routes.length,
    },
    statusFreshness: "fresh",
    plans: enabled ? state.plans.map(plan => ({ ...plan })) : [],
    plansFreshness: "fresh",
    routes: enabled ? state.routes.map(route => ({ ...route })) : [],
    routesFreshness: "fresh",
    usage: USAGE_BY_WINDOW[window],
    usageFreshness: "fresh",
    resetHistory: enabled ? state.resetHistory.map(entry => ({ ...entry })) : [],
    resetHistoryFreshness: "fresh",
    resetGuards: enabled ? state.resetGuards.map(guard => ({ ...guard })) : [],
    resetGuardsFreshness: "fresh",
  };
}

function soonestExpiryOf(resets: readonly { scope: string; expiresAt?: string }[]): string | undefined {
  let best: string | undefined;
  let bestMs = Infinity;
  for (const coupon of resets) {
    if (!coupon.expiresAt) continue;
    const ms = new Date(coupon.expiresAt).getTime();
    if (Number.isFinite(ms) && ms < bestMs) {
      bestMs = ms;
      best = coupon.expiresAt;
    }
  }
  return best;
}

function pickCouponIndex(resets: readonly { scope: string; expiresAt?: string }[], scope: string): number {
  let bestIndex = -1;
  let bestMs = Infinity;
  for (let i = 0; i < resets.length; i += 1) {
    const coupon = resets[i];
    if (scope && coupon.scope !== scope) continue;
    const ms = coupon.expiresAt ? new Date(coupon.expiresAt).getTime() : Infinity;
    if (bestIndex === -1 || ms < bestMs) {
      bestIndex = i;
      bestMs = ms;
    }
  }
  return bestIndex;
}

export async function resetQuota(planId: string, scope: string, dryRun: boolean): Promise<ResetQuotaResult> {
  const plan = state.plans.find(item => item.id === planId);
  if (!plan) {
    return { plan: planId, scope, dryRun, redeemed: false, couponsAvailable: 0, error: `Unknown plan: ${planId}` };
  }
  if (!plan.supportsReset) {
    return { plan: planId, scope, dryRun, redeemed: false, couponsAvailable: 0, error: "This plan does not support quota resets." };
  }
  const resets = [...(plan.resets ?? [])];
  const matchingCount = scope ? resets.filter(c => c.scope === scope).length : resets.length;
  const pickIndex = pickCouponIndex(resets, scope);
  if (pickIndex === -1) {
    return {
      plan: planId,
      scope,
      dryRun,
      redeemed: false,
      couponsAvailable: 0,
      error: scope ? `No ${scope} reset coupon available.` : "No reset coupon available.",
    };
  }
  const chosen = resets[pickIndex];
  if (dryRun) {
    return {
      plan: planId,
      scope: chosen.scope,
      dryRun: true,
      redeemed: false,
      couponsAvailable: matchingCount,
      couponExpiresAt: chosen.expiresAt,
    };
  }
  resets.splice(pickIndex, 1);
  state.plans = state.plans.map(item => {
    if (item.id !== planId) return item;
    return {
      ...item,
      quotaWindows: item.quotaWindows.map(win => ({
        ...win,
        remainingRatio: 1,
        state: "ok",
      })),
      resets,
      resetsRemaining: resets.length,
      soonestResetExpiry: soonestExpiryOf(resets),
      resetScopes: resets.map(c => c.scope),
    };
  });
  const nowIso = new Date().toISOString();
  state.resetHistory = [
    {
      id: state.nextHistoryId++,
      startedAt: nowIso,
      completedAt: nowIso,
      plan: planId,
      scope: chosen.scope,
      automatic: false,
      couponExpiresAt: chosen.expiresAt,
      outcome: "redeemed",
    },
    ...state.resetHistory,
  ];
  return {
    plan: planId,
    scope: chosen.scope,
    dryRun: false,
    redeemed: true,
    couponsAvailable: Math.max(0, matchingCount - 1),
    couponExpiresAt: chosen.expiresAt,
  };
}

export async function gatewayAction<K extends keyof GatewayActions>(
  kind: K,
  payload: GatewayActions[K],
): Promise<void> {
  switch (kind) {
    case "start":
      state.gatewayEnabled = true;
      return;
    case "stop":
      state.gatewayEnabled = false;
      return;
    case "reload":
      return;
    case "refreshQuotas":
      state.plans = state.plans.map(plan => ({
        ...plan,
        quotaFreshness: "fresh",
        lastQuotaError: undefined,
      }));
      return;
    case "resetPlanCooldown": {
      const target = payload as GatewayActions["resetPlanCooldown"];
      state.plans = state.plans.map(plan =>
        plan.id === target.plan ? { ...plan, state: "ready" } : plan,
      );
      return;
    }
    case "resetKeyCooldown": {
      const target = payload as GatewayActions["resetKeyCooldown"];
      state.plans = state.plans.map(plan =>
        plan.id === target.plan && plan.keyState?.id === target.key
          ? { ...plan, keyState: { ...plan.keyState, state: "ready" } }
          : plan,
      );
      return;
    }
    case "setKeyDisabled": {
      const target = payload as GatewayActions["setKeyDisabled"];
      state.plans = state.plans.map(plan =>
        plan.id === target.plan && plan.keyState?.id === target.key
          ? { ...plan, keyState: { ...plan.keyState, state: target.disabled ? "disabled" : "ready" } }
          : plan,
      );
      return;
    }
    case "resetQuota": {
      const target = payload as GatewayActions["resetQuota"];
      const result = await resetQuota(target.plan, target.scope, Boolean(target.dryRun));
      if (result.error) {
        throw new Error(result.error);
      }
      return;
    }
    case "clearResetGuard": {
      const target = payload as GatewayActions["clearResetGuard"];
      const guard = state.resetGuards.find(item => item.id === target.id);
      if (!guard) {
        throw new Error(`Reset guard not found: ${target.id}`);
      }
      if (guard.active) {
        throw new Error("Guard is active: reset in progress");
      }
      state.resetGuards = state.resetGuards.filter(item => item.id !== target.id);
      return;
    }
  }
}

export async function listSecrets(): Promise<SecretSummary[]> {
  return state.secrets.map(secret => ({
    ...secret,
    gatewayPlans: Array.isArray(secret.gatewayPlans)
      ? secret.gatewayPlans.map(plan => ({ ...plan }))
      : secret.gatewayPlans,
  }));
}

export async function saveSecret(_name: string, _value: string): Promise<void> {
  // Preview mode intentionally discards credential/API key inputs without storing or persisting them.
}

export async function deleteSecret(name: string): Promise<void> {
  state.secrets = state.secrets.filter(secret => secret.name !== name);
}

function cloneNativePlugin(plugin: NativePlugin): NativePlugin {
  return {
    ...plugin,
    permissions: plugin.permissions ? [...plugin.permissions] : [],
    activation: plugin.activation ? [...plugin.activation] : [],
    match: plugin.match
      ? {
          hosts: plugin.match.hosts ? [...plugin.match.hosts] : undefined,
          methods: plugin.match.methods ? [...plugin.match.methods] : undefined,
          pathPrefix: plugin.match.pathPrefix,
        }
      : undefined,
  };
}

function cloneOpenCodeProvider(provider: OpenCodeProvider): OpenCodeProvider {
  return {
    ...provider,
    models: provider.models.map(model => ({ ...model })),
    authMethods: provider.authMethods.map(method => ({ ...method })),
  };
}

function cloneOpenCodeAccount(account: OpenCodeAccountStatus): OpenCodeAccountStatus {
  return {
    ...account,
    eligibleModels: [...account.eligibleModels],
  };
}

function previewClassifySource(rawInput: string): { kind: string; label: string; raw: string } {
  const raw = rawInput.trim();
  if (!raw) return { kind: "unknown", label: "Unspecified", raw: "" };
  const lower = raw.toLowerCase();
  if (lower === "builtin" || lower === "built-in" || lower.startsWith("builtin:") || lower.startsWith("builtin://")) {
    return { kind: "builtin", label: "Built-in", raw };
  }
  if (lower.startsWith("github:") || lower.startsWith("git+https://github.com/") || /^https?:\/\/github\.com\//i.test(raw)) {
    return { kind: "github", label: "GitHub", raw };
  }
  if (/^(?:https?|git\+https?):\/\//i.test(raw)) {
    return { kind: "url", label: "URL", raw };
  }
  if (
    lower.startsWith("file:") ||
    raw.startsWith("/") ||
    raw.startsWith("./") ||
    raw.startsWith("../") ||
    raw.startsWith("~/") ||
    /^[a-zA-Z]:[\\/]/.test(raw)
  ) {
    return { kind: "local", label: "Local path", raw };
  }
  return { kind: "npm", label: "npm package", raw };
}

function buildPreviewUnifiedItems(
  nativePlugins: readonly NativePlugin[],
  openCodeProviders: readonly OpenCodeProvider[],
): UnifiedPluginRecord[] {
  const items: UnifiedPluginRecord[] = [];
  for (const plugin of nativePlugins) {
    const permissions = plugin.permissions ? [...plugin.permissions].filter(Boolean) : [];
    const hasSecrets = permissions.includes("secrets:read");
    const norm = permissions.map(p => p.trim().toLowerCase());
    const hasHistory = norm.includes("history:read");
    const hasQuotaFetch = norm.includes("quota:fetch");
    const hasNativeAddon = norm.includes("native");
    const netDecls = permissions.filter(p => {
      const lower = p.trim().toLowerCase();
      return lower === "net" || lower.startsWith("net:");
    });
    const networkParts: string[] = [];
    if (hasQuotaFetch) {
      networkParts.push("SSRF-validated Go-brokered quota HTTP fetches (quota:fetch)");
    }
    if (netDecls.length > 0) {
      networkParts.push(`manifest declaration only (${netDecls.join(", ")}); broker denies net.fetch`);
    }
    let networkAccess = networkParts.length > 0
      ? networkParts.join("; ")
      : "Direct outbound network blocked by plugin broker";
    let requestContentAccess = hasHistory
      ? "Declared history:read permission (can read captured history)."
      : permissions.length > 0
        ? `Scoped to declared permissions: ${permissions.join(", ")}.`
        : "No request or response content permissions declared.";
    if (hasNativeAddon) {
      const nativeNote = "native addon executes outside the JS worker sandbox (process isolation)";
      requestContentAccess = `${requestContentAccess}; ${nativeNote}`;
      networkAccess = `${networkAccess}; ${nativeNote}`;
    }
    const isolation = plugin.isolation?.trim() ?? "";
    items.push({
      key: `native:${plugin.id}`,
      id: plugin.id,
      name: plugin.name || plugin.id,
      subtitle: plugin.api ? `API ${plugin.api}` : plugin.id,
      version: plugin.version || "Unspecified",
      enabled: Boolean(plugin.enabled),
      interface: "native",
      interfaceLabel: "Crabbro native",
      source: previewClassifySource(plugin.path || ""),
      trust: {
        status: hasNativeAddon ? "native-addon" : isolation ? "isolated" : "undeclared",
        label: hasNativeAddon
          ? "Native addon (outside JS worker sandbox)"
          : isolation
            ? `Isolated (${isolation})`
            : "Not declared",
        detail: hasNativeAddon
          ? "native permission declared: native addons execute outside the JS worker sandbox (process isolation)"
          : plugin.failureMode
            ? `Failure mode: ${plugin.failureMode}`
            : isolation
              ? "Isolation declared in plugin manifest"
              : "No isolation policy declared in manifest",
        explicitTrustRequired: false,
        trusted: Boolean(isolation) && !hasNativeAddon,
      },
      access: {
        summary: permissions.length === 0
          ? "No declared permissions"
          : permissions.length === 1
            ? permissions[0]
            : `${permissions.length} declared permissions`,
        permissions,
        accountAccess: hasSecrets
          ? "Declared secrets:read permission (scoped via broker)."
          : "No account or secret access declared in manifest.",
        requestContentAccess,
        networkAccess,
      },
      native: cloneNativePlugin(plugin),
    });
  }
  for (const provider of openCodeProviders) {
    items.push({
      key: `opencode:${provider.id}`,
      id: provider.id,
      name: provider.displayName || provider.packageName || provider.id,
      subtitle: provider.providerId || provider.packageName || provider.id,
      version: provider.version || "Unspecified",
      enabled: Boolean(provider.enabled),
      interface: "opencode",
      interfaceLabel: "OpenCode compatible",
      source: previewClassifySource(provider.source || provider.packageName || ""),
      trust: {
        status: provider.trusted ? "trusted" : "untrusted",
        label: provider.trusted ? "Trusted" : "Not trusted",
        detail: provider.trusted
          ? provider.trustedAt
            ? `Trusted ${provider.trustedAt}`
            : "Explicitly trusted"
          : "Explicit trust required before running",
        explicitTrustRequired: true,
        trusted: Boolean(provider.trusted),
        trustedAt: provider.trustedAt || undefined,
      },
      access: {
        summary: "Bound plan OAuth credentials (runs as Crabbro's OS user), routed request content, and direct outbound network access",
        permissions: ["account:bound-plan-secret", "requests:routed-plan-content", "network:direct-outbound"],
        accountAccess: "Crabbro supplies only the bound plan's OAuth credentials (1 plan = 1 account) via a scoped local callback and does not write external configs; however, the dedicated Bun subprocess runs as Crabbro's OS user, so trusted provider code can also access files readable by that OS user",
        requestContentAccess: "Full prompts, tool calls, and model responses for requests routed to plans using this provider",
        networkAccess: "Arbitrary direct outbound network connections from its dedicated trusted Bun subprocess (OAuth, usage, and upstream model traffic)",
      },
      openCode: cloneOpenCodeProvider(provider),
    });
  }
  return items.sort((a, b) => a.name.localeCompare(b.name) || a.key.localeCompare(b.key));
}

export async function listPluginsSnapshot(): Promise<PluginsSnapshot> {
  const nativePlugins = state.nativePlugins.map(cloneNativePlugin);
  const openCodeProviders = state.openCodeProviders.map(cloneOpenCodeProvider);
  return {
    nativeAvailable: true,
    nativePlugins,
    unifiedItems: buildPreviewUnifiedItems(nativePlugins, openCodeProviders),
    openCodeAvailable: true,
    openCodeStatus: "available",
    openCodeProviders,
    accountsAvailable: true,
    openCodeAccounts: state.openCodeAccounts.map(cloneOpenCodeAccount),
  };
}

export async function getOpenCodeProvider(id: string): Promise<OpenCodeProvider> {
  const found = state.openCodeProviders.find(item => item.id === id);
  if (!found) throw new Error(`OpenCode provider not found: ${id}`);
  return cloneOpenCodeProvider(found);
}

export async function installOpenCodeProvider(req: OpenCodeInstallRequest): Promise<OpenCodeProvider> {
  const source = req.source.trim();
  if (!source) throw new Error("OpenCode provider source is required.");
  if (!req.trust) {
    throw new Error("Installing an OpenCode compatible plugin requires explicit trust confirmation.");
  }
  const cleanName = source.replace(/^github:/i, "").replace(/[@/\\:]+/g, "-").replace(/^-+|-+$/g, "") || "custom-provider";
  const now = new Date().toISOString();
  const provider: OpenCodeProvider = {
    id: `opencode-${cleanName}`.slice(0, 64),
    packageName: source.split("@").filter(Boolean)[0] || source,
    version: "0.1.0-preview",
    source,
    trusted: true,
    enabled: req.enable ?? true,
    providerId: cleanName.toLowerCase().slice(0, 32),
    displayName: `${cleanName} (OpenCode)`,
    baseUrl: "https://provider.example.invalid",
    models: [
      {
        id: `${cleanName.toLowerCase()}-chat`,
        name: "Default Model",
        contextWindow: 128_000,
        maxOutputTokens: 8_192,
        reasoning: false,
        toolCall: true,
      },
    ],
    authMethods: [
      { index: 0, type: "oauth", label: "Browser OAuth (auto callback)" },
      { index: 1, type: "oauth", label: "Paste redirect code" },
    ],
    hasUsage: true,
    hasModelFilter: false,
    installedAt: now,
    trustedAt: now,
  };
  state.openCodeProviders = [
    ...state.openCodeProviders.filter(item => item.id !== provider.id),
    provider,
  ];
  return cloneOpenCodeProvider(provider);
}

export async function setOpenCodeProviderEnabled(id: string, enabled: boolean): Promise<void> {
  const target = state.openCodeProviders.find(item => item.id === id);
  if (!target) throw new Error(`OpenCode provider not found: ${id}`);
  target.enabled = enabled;
}

export async function uninstallOpenCodeProvider(id: string): Promise<void> {
  const target = state.openCodeProviders.find(item => item.id === id);
  if (!target) throw new Error(`OpenCode provider not found: ${id}`);
  state.openCodeProviders = state.openCodeProviders.filter(item => item.id !== id);
  state.openCodeAccounts = state.openCodeAccounts.filter(account => account.providerId !== target.providerId);
}

export async function startOpenCodeAuth(id: string, req: OpenCodeAuthStartRequest): Promise<OpenCodeAuthStartResponse> {
  const provider = state.openCodeProviders.find(item => item.id === id);
  if (!provider) throw new Error(`OpenCode provider not found: ${id}`);
  const methodSpec = provider.authMethods.find(m => m.index === req.methodIndex);
  const flow: "auto" | "code" = methodSpec && /code|paste|device/i.test(methodSpec.label) ? "code" : "auto";
  const sessionId = `preview-auth-${Date.now()}`;
  const planId = req.planId?.trim() || `${provider.providerId}-default`;
  state.pendingAuthSessions.set(sessionId, { providerId: provider.providerId, planId, method: flow });
  return {
    sessionId,
    providerId: provider.providerId,
    planId,
    url: `https://auth.example.invalid/oauth/authorize?provider=${encodeURIComponent(provider.providerId)}&session=${encodeURIComponent(sessionId)}`,
    instructions: flow === "code"
      ? "Open the link, complete authorization, then paste the redirect URL or code below."
      : "Open the link in your browser to finish authorization automatically.",
    method: flow,
  };
}

export async function completeOpenCodeAuth(id: string, req: OpenCodeAuthCompleteRequest): Promise<OpenCodeAuthCompleteResponse> {
  const provider = state.openCodeProviders.find(item => item.id === id);
  if (!provider) throw new Error(`OpenCode provider not found: ${id}`);
  const session = state.pendingAuthSessions.get(req.sessionId);
  if (!session) throw new Error("Authorization session not found or already cancelled.");
  if (session.method === "code" && !req.input?.trim()) {
    throw new Error("Paste the redirect URL or authorization code to complete sign-in.");
  }
  state.pendingAuthSessions.delete(req.sessionId);
  const planId = req.planId?.trim() || session.planId || `${provider.providerId}-default`;
  const credentialRef = `opencode-${planId}`;
  const expiresAt = hoursFromNow(30 * 24);
  const eligibleModels = provider.models.map(model => model.id);
  const nextAccount: OpenCodeAccountStatus = {
    planId,
    providerId: provider.providerId,
    credentialRef,
    signedIn: true,
    accountId: "acct_preview_signed_in",
    expiresAt,
    expired: false,
    eligibleModels,
  };
  state.openCodeAccounts = [
    ...state.openCodeAccounts.filter(account => !(account.providerId === provider.providerId && account.planId === planId)),
    nextAccount,
  ];
  return {
    providerId: provider.providerId,
    planId,
    credentialRef,
    accountId: nextAccount.accountId,
    expiresAt,
    eligibleModels: [...eligibleModels],
    planProvisioned: true,
  };
}

export async function cancelOpenCodeAuth(_id: string, sessionId: string): Promise<void> {
  state.pendingAuthSessions.delete(sessionId);
}

export async function logoutOpenCodeAuth(id: string, planId: string): Promise<void> {
  const provider = state.openCodeProviders.find(item => item.id === id);
  if (!provider) throw new Error(`OpenCode provider not found: ${id}`);
  state.openCodeAccounts = state.openCodeAccounts.filter(
    account => !(account.providerId === provider.providerId && account.planId === planId),
  );
}

export async function getOpenCodeModels(id: string, planId: string, _refresh: boolean): Promise<OpenCodeModelsResponse> {
  const provider = state.openCodeProviders.find(item => item.id === id);
  if (!provider) throw new Error(`OpenCode provider not found: ${id}`);
  return {
    providerId: provider.providerId,
    planId: planId || undefined,
    models: provider.models.map(model => model.id),
  };
}

export async function listOpenCodeAccounts(): Promise<OpenCodeAccountStatus[]> {
  return state.openCodeAccounts.map(cloneOpenCodeAccount);
}

export async function recordingState(): Promise<RecordingState> {
  return { ...state.recording };
}

export async function startRecording(): Promise<RecordingState> {
  state.recording = { recording: true, id: "preview-rec-01" };
  return { ...state.recording };
}

export async function stopRecording(_id: string): Promise<RecordingState> {
  state.recording = { recording: false, id: "" };
  return { ...state.recording };
}

export async function openCaptureBrowser(_url = ""): Promise<CaptureBrowserResult> {
  throw new Error("Capture Browser requires the Crabbro desktop app");
}
