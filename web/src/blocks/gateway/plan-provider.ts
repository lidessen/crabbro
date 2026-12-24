import type { PlanView } from "../../gateway-contract";

export type PlanProviderId =
  | "anthropic"
  | "openai"
  | "bedrock"
  | "vertex"
  | "google"
  | "deepseek"
  | "vercel"
  | "kimi"
  | "minimax"
  | "xiaomi"
  | "zhipu"
  | "opencode"
  | "commandcode"
  | "zenmux"
  | "typesafe";

export interface PlanProviderMeta {
  readonly id: PlanProviderId;
  readonly label: string;
}

export const PLAN_PROVIDERS: Record<PlanProviderId, PlanProviderMeta> = {
  anthropic: { id: "anthropic", label: "Anthropic" },
  openai: { id: "openai", label: "OpenAI" },
  bedrock: { id: "bedrock", label: "Amazon Bedrock" },
  vertex: { id: "vertex", label: "Google Vertex AI" },
  google: { id: "google", label: "Google Gemini" },
  deepseek: { id: "deepseek", label: "DeepSeek" },
  vercel: { id: "vercel", label: "Vercel AI Gateway" },
  kimi: { id: "kimi", label: "Kimi" },
  minimax: { id: "minimax", label: "MiniMax" },
  xiaomi: { id: "xiaomi", label: "Xiaomi MiMo" },
  zhipu: { id: "zhipu", label: "Zhipu AI" },
  opencode: { id: "opencode", label: "OpenCode Go" },
  commandcode: { id: "commandcode", label: "CommandCode" },
  zenmux: { id: "zenmux", label: "ZenMux" },
  typesafe: { id: "typesafe", label: "TypeSafe" },
};

/**
 * Exact official hostnames mapped from Crabbro built-in provider modules
 * (`internal/gateway/provider/builtin_*.go`) and official cloud APIs.
 */
const EXACT_HOST_MAP: ReadonlyMap<string, PlanProviderId> = new Map<string, PlanProviderId>([
  ["api.anthropic.com", "anthropic"],
  ["api.openai.com", "openai"],
  ["generativelanguage.googleapis.com", "google"],
  ["aiplatform.googleapis.com", "vertex"],
  ["api.deepseek.com", "deepseek"],
  ["ai-gateway.vercel.sh", "vercel"],
  ["api.kimi.com", "kimi"],
  ["api.minimaxi.com", "minimax"],
  ["api.minimax.io", "minimax"],
  ["open.bigmodel.cn", "zhipu"],
  ["opencode.ai", "opencode"],
  ["api.commandcode.ai", "commandcode"],
  ["zenmux.ai", "zenmux"],
  ["api.typesafe.ai", "typesafe"],
]);

// Strict regional host matchers (no loose wildcards or arbitrary subdomains).
const AWS_COMMERCIAL_REGION =
  "(?:us|eu|ap|sa|ca|me|af|il|mx)-(?:(?:north|south)(?:east|west)|north|south|east|west|central)-[1-9]";
const AWS_GOV_REGION = "us-gov-(?:east|west)-[1-9]";
const AWS_CN_REGION = "cn-(?:north|northwest)-[1-9]";
const BEDROCK_HOST_RE = new RegExp(
  `^(?:bedrock-runtime(?:-fips)?\\.(?:${AWS_COMMERCIAL_REGION}|${AWS_GOV_REGION})\\.amazonaws\\.com|bedrock-runtime\\.(?:${AWS_CN_REGION})\\.amazonaws\\.com\\.cn)$`,
);

const GCP_REGION =
  "(?:us|europe|asia|australia|southamerica|northamerica|me|africa)-(?:(?:north|south)(?:east|west)|north|south|east|west|central)[1-9][0-9]?";
const VERTEX_HOST_RE = new RegExp(`^${GCP_REGION}-aiplatform\\.googleapis\\.com$`);

// Matches `builtin_xiaomi.go` regional hosts such as token-plan-cn / token-plan-sg.
const XIAOMI_TOKEN_PLAN_HOST_RE = /^token-plan-[a-z]{2,4}\.xiaomimimo\.com$/;

const IPV4_RE = /^\d{1,3}(?:\.\d{1,3}){3}$/;
const DNS_HOST_RE = /^[a-z0-9.-]+$/;

/**
 * Real Crabbro gateway wire protocol identifiers (`internal/gateway/protocol/protocol.go`).
 * `GatewayPlanStatus.Endpoints` sends sorted protocol keys rather than raw upstream URLs.
 * Protocol names themselves NEVER infer a provider brand.
 */
const WIRE_PROTOCOL_IDS: ReadonlySet<string> = new Set([
  "openai-chat",
  "openai-responses",
  "anthropic",
  "gemini",
  "typesafe-jev",
  "openai-decisions",
  "gemini-decisions",
]);

/**
 * Bare protocol labels that must never trigger a provider fallback when passed
 * as a plan ID (keeps icon matching strictly independent of protocol names).
 */
const PROTOCOL_IDS: ReadonlySet<string> = new Set([
  "anthropic-messages",
  "openai-chat",
  "openai-responses",
  "openai-decisions",
  "gemini",
  "gemini-decisions",
  "typesafe-jev",
]);

/**
 * Built-in Crabbro provider IDs and canonical aliases mapped to `PlanProviderId`.
 */
const PROVIDER_ID_MAP: ReadonlyMap<string, PlanProviderId> = new Map<string, PlanProviderId>([
  ["anthropic", "anthropic"],
  ["openai", "openai"],
  ["bedrock", "bedrock"],
  ["aws-bedrock", "bedrock"],
  ["vertex", "vertex"],
  ["vertex-ai", "vertex"],
  ["gcp-vertex", "vertex"],
  ["google", "google"],
  ["deepseek", "deepseek"],
  ["vercel", "vercel"],
  ["kimi", "kimi"],
  ["kimi-code-cn", "kimi"],
  ["minimax", "minimax"],
  ["minimax-cn", "minimax"],
  ["xiaomi", "xiaomi"],
  ["xiaomimimo", "xiaomi"],
  ["zhipu", "zhipu"],
  ["zcode", "zhipu"],
  ["bigmodel", "zhipu"],
  ["opencode", "opencode"],
  ["opencode-go", "opencode"],
  ["commandcode", "commandcode"],
  ["zenmux", "zenmux"],
  ["typesafe", "typesafe"],
]);

/**
 * Exact plan IDs explicitly excluded by Crabbro's own provider matcher
 * (`zenmux-jev` is a Jev-protocol relay, not a ZenMux tenant).
 */
const EXCLUDED_PLAN_IDS: ReadonlySet<string> = new Set([
  "zenmux-jev",
]);

interface IdFallbackRule {
  readonly provider: PlanProviderId;
  readonly tokens: readonly string[];
}

/**
 * Conservative ID prefix/exact fallback rules used ONLY when a plan has no
 * endpoints at all. Never uses substring/fuzzy matching, and never includes
 * model-family names (e.g. `claude`, `gpt`, `gemini`).
 */
const ID_FALLBACK_RULES: readonly IdFallbackRule[] = [
  { provider: "anthropic", tokens: ["anthropic"] },
  { provider: "openai", tokens: ["openai"] },
  { provider: "bedrock", tokens: ["bedrock", "aws-bedrock"] },
  { provider: "vertex", tokens: ["vertex", "vertex-ai", "gcp-vertex"] },
  { provider: "google", tokens: ["google"] },
  { provider: "deepseek", tokens: ["deepseek"] },
  { provider: "vercel", tokens: ["vercel"] },
  { provider: "kimi", tokens: ["kimi"] },
  { provider: "minimax", tokens: ["minimax"] },
  { provider: "zhipu", tokens: ["zcode", "zhipu", "bigmodel"] },
  { provider: "xiaomi", tokens: ["xiaomi", "xiaomimimo"] },
  { provider: "opencode", tokens: ["opencode"] },
  { provider: "commandcode", tokens: ["commandcode"] },
  { provider: "zenmux", tokens: ["zenmux"] },
  { provider: "typesafe", tokens: ["typesafe"] },
];

/**
 * Parse and normalize the hostname from a trusted HTTPS endpoint URL.
 * Returns null for invalid URLs, non-HTTPS schemes, userinfo credentials,
 * backslashes, IPv4/IPv6 literals, and malformed hostnames (including double dots).
 * Strips port numbers via WHATWG `URL.hostname` and normalizes at most one trailing dot.
 */
export function parseEndpointHost(raw: string): string | null {
  const trimmed = raw.trim();
  if (!trimmed || trimmed.includes("\\")) return null;

  let parsed: URL;
  try {
    parsed = new URL(trimmed);
  } catch {
    return null;
  }

  if (parsed.protocol !== "https:") return null;
  if (parsed.username !== "" || parsed.password !== "") return null;

  const rawHost = parsed.hostname.toLowerCase();
  if (!rawHost || rawHost.includes("[") || rawHost.includes(":") || rawHost.includes("..")) {
    return null;
  }

  const host = rawHost.endsWith(".") ? rawHost.slice(0, -1) : rawHost;
  if (!host || host.startsWith(".") || host.endsWith(".")) return null;
  if (IPV4_RE.test(host)) return null;
  if (!DNS_HOST_RE.test(host)) return null;

  return host;
}

/**
 * Match a normalized DNS hostname against exact official provider hosts and
 * strict regional official host patterns.
 */
export function matchEndpointHost(host: string): PlanProviderId | null {
  const normalized = host.trim().toLowerCase();
  if (!normalized) return null;

  const exact = EXACT_HOST_MAP.get(normalized);
  if (exact) return exact;

  if (BEDROCK_HOST_RE.test(normalized)) return "bedrock";
  if (VERTEX_HOST_RE.test(normalized)) return "vertex";
  if (XIAOMI_TOKEN_PLAN_HOST_RE.test(normalized)) return "xiaomi";

  return null;
}

/**
 * Match a sanitized backend provider identifier (e.g. `plan.provider`) against
 * Crabbro's known provider set and built-in module IDs.
 */
export function matchProviderId(raw: string): PlanProviderId | null {
  const normalized = raw.trim().toLowerCase();
  if (!normalized) return null;
  return PROVIDER_ID_MAP.get(normalized) ?? null;
}

/**
 * Conservative exact-or-delimited-prefix plan ID fallback.
 * Callers must ONLY invoke this when no authoritative provider metadata or
 * non-protocol endpoint URLs are present.
 */
export function matchPlanIdFallback(id: string): PlanProviderId | null {
  const normalized = id.trim().toLowerCase();
  if (!normalized) return null;
  if (PROTOCOL_IDS.has(normalized) || EXCLUDED_PLAN_IDS.has(normalized)) return null;

  for (const rule of ID_FALLBACK_RULES) {
    for (const token of rule.tokens) {
      if (
        normalized === token ||
        normalized.startsWith(`${token}-`) ||
        normalized.startsWith(`${token}_`)
      ) {
        return rule.provider;
      }
    }
  }

  return null;
}

export interface ResolvePlanProviderInput {
  plan?: Pick<PlanView, "id" | "provider" | "endpoints">;
  id?: string;
}

/**
 * Resolve a provider brand for a plan:
 * 1. Reuse authoritative sanitized `plan.provider` metadata whenever the field
 *    is present (`typeof plan.provider === "string"`).
 *    - Known provider/alias resolves to its brand.
 *    - Unknown custom provider or explicit `""` (new backend checked endpoints
 *      and could not confirm an official brand) returns `null` and NEVER falls
 *      back to plan ID.
 * 2. When `plan.provider` is absent (`undefined`, e.g. legacy gateway API or
 *    historical Usage-only ID), check `plan.endpoints`: if it contains
 *    non-protocol entries (such as URLs), require every entry to parse as a
 *    valid HTTPS URL and resolve to the exact same known provider; unknown,
 *    spoofed, invalid, or mixed endpoints return `null`.
 * 3. When `plan.provider` is absent and `plan.endpoints` is absent, empty, or
 *    contains only real Crabbro wire protocol names (`openai-chat`,
 *    `openai-responses`, `anthropic`, `gemini`, `typesafe-jev`,
 *    `openai-decisions`, `gemini-decisions`), protocols never infer a brand —
 *    fall back conservatively to exact/boundary plan ID matching.
 */
export function resolvePlanProvider({ plan, id }: ResolvePlanProviderInput): PlanProviderId | null {
  if (typeof plan?.provider === "string") {
    const explicitProvider = plan.provider.trim();
    return explicitProvider.length > 0 ? matchProviderId(explicitProvider) : null;
  }

  const endpoints = (plan?.endpoints ?? [])
    .map(entry => (typeof entry === "string" ? entry.trim() : ""))
    .filter(entry => entry.length > 0);

  if (endpoints.length > 0) {
    const allWireProtocols = endpoints.every(entry => WIRE_PROTOCOL_IDS.has(entry.toLowerCase()));
    if (!allWireProtocols) {
      let agreed: PlanProviderId | null = null;
      for (const raw of endpoints) {
        const host = parseEndpointHost(raw);
        if (!host) return null;
        const provider = matchEndpointHost(host);
        if (!provider) return null;
        if (agreed === null) {
          agreed = provider;
        } else if (agreed !== provider) {
          return null;
        }
      }
      return agreed;
    }
  }

  const candidateId = plan?.id ?? id ?? "";
  return matchPlanIdFallback(candidateId);
}
