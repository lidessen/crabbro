import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { createRuntime } from "meowjsx";
import { createWebRenderer } from "meowjsx/web";
import {
  PLAN_PROVIDERS,
  PlanIcon,
  matchEndpointHost,
  matchPlanIdFallback,
  matchProviderId,
  parseEndpointHost,
  resolvePlanProvider,
  type PlanProviderId,
} from "../src/blocks/gateway/plan-icon";
import { PLAN_ICON_GLYPHS } from "../src/blocks/gateway/plan-icon-paths";
import { GatewayOverview } from "../src/blocks/gateway/overview";
import { GatewayPlans, selectedPlanId } from "../src/blocks/gateway/plans";
import { GatewayUsage } from "../src/blocks/gateway/usage";
import type { GatewayCallbacks, GatewaySnapshot, PlanView } from "../src/gateway-contract";

const renderer = createWebRenderer(createRuntime());

function makePlan(overrides: Partial<PlanView> = {}): PlanView {
  return {
    id: "custom-plan",
    name: "Custom Plan",
    state: "ready",
    quotaWindows: [],
    quotaFreshness: "unknown",
    ...overrides,
  };
}

function makeSnapshot(plans: PlanView[]): GatewaySnapshot {
  return {
    status: { enabled: true, listenAddr: ":23881", planCount: plans.length, healthyPlans: plans.length, routeCount: 0 },
    statusFreshness: "fresh",
    plans,
    plansFreshness: "fresh",
    routes: [],
    routesFreshness: "fresh",
    usage: {
      window: "24h",
      buckets: [],
      totals: { plan: "", model: "", requests: 0, errors: 0, inputTokens: 0, outputTokens: 0, totalTokens: 0 },
    },
    usageFreshness: "fresh",
  };
}

const noopCallbacks: GatewayCallbacks = {
  onSelect: () => {},
  onAction: async () => {},
  onResetQuota: async (plan, scope, dryRun) => ({ plan, scope, dryRun, redeemed: false, couponsAvailable: 0 }),
  onRefresh: async () => {},
};

test("parseEndpointHost normalizes valid HTTPS URLs and handles port/trailing dot/IP safely", () => {
  expect(parseEndpointHost("https://api.anthropic.com")).toBe("api.anthropic.com");
  expect(parseEndpointHost("  https://API.ANTHROPIC.COM/v1/messages?foo=bar  ")).toBe("api.anthropic.com");
  expect(parseEndpointHost("https://api.openai.com:443/v1")).toBe("api.openai.com");
  expect(parseEndpointHost("https://api.openai.com:8443/v1")).toBe("api.openai.com");
  expect(parseEndpointHost("https://api.anthropic.com./v1")).toBe("api.anthropic.com");

  // Reject invalid, non-HTTPS, credentialed, IP, backslash, and malformed hosts.
  const rejected = [
    "",
    "   ",
    "api.anthropic.com",
    "//api.anthropic.com",
    "http://api.anthropic.com",
    "http://api.openai.com:80/v1",
    "ftp://api.anthropic.com",
    "javascript:alert(1)",
    "https://api.anthropic.com@evil.com/v1",
    "https://user:pass@api.openai.com/v1",
    "https://api.anthropic.com\\@evil.com/v1",
    "https://127.0.0.1:23881/v1",
    "https://10.0.0.1/v1",
    "https://[::1]:8080/v1",
    "https://api.anthropic.com../v1",
    "https://.api.anthropic.com/v1",
    "https://api..anthropic.com/v1",
    "not a url",
    "anthropic",
    "openai-chat",
  ];
  for (const raw of rejected) {
    expect(parseEndpointHost(raw)).toBeNull();
  }
});

test("matchEndpointHost matches exact official hosts and strict regional patterns", () => {
  const cases: readonly (readonly [string, PlanProviderId])[] = [
    ["api.anthropic.com", "anthropic"],
    ["api.openai.com", "openai"],
    ["bedrock-runtime.us-east-1.amazonaws.com", "bedrock"],
    ["bedrock-runtime.us-west-2.amazonaws.com", "bedrock"],
    ["bedrock-runtime.eu-central-1.amazonaws.com", "bedrock"],
    ["bedrock-runtime.ap-northeast-1.amazonaws.com", "bedrock"],
    ["bedrock-runtime.ap-southeast-2.amazonaws.com", "bedrock"],
    ["bedrock-runtime.sa-east-1.amazonaws.com", "bedrock"],
    ["bedrock-runtime.us-gov-west-1.amazonaws.com", "bedrock"],
    ["bedrock-runtime-fips.us-east-1.amazonaws.com", "bedrock"],
    ["bedrock-runtime.cn-north-1.amazonaws.com.cn", "bedrock"],
    ["bedrock-runtime.cn-northwest-1.amazonaws.com.cn", "bedrock"],
    ["aiplatform.googleapis.com", "vertex"],
    ["us-central1-aiplatform.googleapis.com", "vertex"],
    ["us-east5-aiplatform.googleapis.com", "vertex"],
    ["europe-west4-aiplatform.googleapis.com", "vertex"],
    ["asia-southeast1-aiplatform.googleapis.com", "vertex"],
    ["northamerica-northeast1-aiplatform.googleapis.com", "vertex"],
    ["generativelanguage.googleapis.com", "google"],
    ["api.deepseek.com", "deepseek"],
    ["ai-gateway.vercel.sh", "vercel"],
    ["api.kimi.com", "kimi"],
    ["api.minimaxi.com", "minimax"],
    ["api.minimax.io", "minimax"],
    ["open.bigmodel.cn", "zhipu"],
    ["token-plan-cn.xiaomimimo.com", "xiaomi"],
    ["token-plan-sg.xiaomimimo.com", "xiaomi"],
    ["token-plan-ams.xiaomimimo.com", "xiaomi"],
    ["opencode.ai", "opencode"],
    ["api.commandcode.ai", "commandcode"],
    ["zenmux.ai", "zenmux"],
    ["api.typesafe.ai", "typesafe"],
  ];

  for (const [host, expected] of cases) {
    expect(matchEndpointHost(host)).toBe(expected);
  }
});

test("matchEndpointHost rejects lookalikes, spoofed domains, and loose subdomains", () => {
  const spoofed = [
    "evil-api.anthropic.com",
    "api.anthropic.com.evil.com",
    "anthropic.evil.com",
    "sub.api.anthropic.com",
    "api.openai.com.evil.com",
    "evil-api.openai.com",
    "openai.evil.com",
    "my-openai.com",
    "fake-deepseek.com",
    "api.deepseek.com.attacker.test",
    "evil-bedrock-runtime.us-east-1.amazonaws.com",
    "bedrock-runtime.evil.amazonaws.com",
    "bedrock-runtime.us-east-1.amazonaws.com.evil.com",
    "bedrock-runtime.us-east-1.amazonaws.com.cn",
    "bedrock-runtime.us-east-0.amazonaws.com",
    "bedrock-runtime.a.b.amazonaws.com",
    "s3.us-east-1.amazonaws.com",
    "evil-aiplatform.googleapis.com",
    "evil.us-central1-aiplatform.googleapis.com",
    "us-central1-aiplatform.googleapis.com.evil.com",
    "us-central1-evil.googleapis.com",
    "storage.googleapis.com",
    "evil-generativelanguage.googleapis.com",
    "token-plan-.xiaomimimo.com",
    "token-plan-evil-host.xiaomimimo.com",
    "token-plan-a.b.xiaomimimo.com",
    "evil-token-plan-cn.xiaomimimo.com",
    "token-plan-cn.xiaomimimo.com.evil.com",
    "api.minimaxi.com.evil.com",
    "fake.opencode.ai",
    "evil.zenmux.ai",
  ];

  for (const host of spoofed) {
    expect(matchEndpointHost(host)).toBeNull();
  }
});

test("resolvePlanProvider enforces endpoint agreement and blocks conflicts or mixed hosts", () => {
  // Same provider across multiple official endpoints is allowed.
  expect(resolvePlanProvider({
    plan: makePlan({
      id: "minimax-cn",
      endpoints: ["https://api.minimaxi.com/anthropic", "https://api.minimax.io/v1"],
    }),
  })).toBe("minimax");

  expect(resolvePlanProvider({
    plan: makePlan({
      id: "deepseek-direct",
      endpoints: ["https://api.deepseek.com/anthropic", "https://api.deepseek.com/v1"],
    }),
  })).toBe("deepseek");

  // Multi-provider conflict must return null even if ID matches one provider.
  expect(resolvePlanProvider({
    plan: makePlan({
      id: "anthropic-pro",
      endpoints: ["https://api.anthropic.com", "https://api.openai.com"],
    }),
  })).toBeNull();

  // Mixing an official endpoint with a custom/unknown endpoint must return null.
  expect(resolvePlanProvider({
    plan: makePlan({
      id: "anthropic-pro",
      endpoints: ["https://api.anthropic.com", "https://proxy.example.com/v1"],
    }),
  })).toBeNull();

  // Mixing an official endpoint with an invalid/non-HTTPS entry must return null.
  expect(resolvePlanProvider({
    plan: makePlan({
      id: "openai-direct",
      endpoints: ["https://api.openai.com/v1", "http://api.openai.com/v1"],
    }),
  })).toBeNull();
});

test("authoritative plan.provider metadata is reused before endpoints or ID fallback", () => {
  expect(matchProviderId("deepseek")).toBe("deepseek");
  expect(matchProviderId("zcode")).toBe("zhipu");
  expect(matchProviderId("kimi-code-cn")).toBe("kimi");
  expect(matchProviderId("minimax-cn")).toBe("minimax");
  expect(matchProviderId("opencode-go")).toBe("opencode");
  expect(matchProviderId("unknown-plugin")).toBeNull();

  // Explicit provider metadata works even when plan ID is custom and endpoints are wire protocols.
  expect(resolvePlanProvider({
    plan: makePlan({ id: "team-primary", provider: "deepseek", endpoints: ["anthropic", "openai-chat"] }),
  })).toBe("deepseek");
  expect(resolvePlanProvider({
    plan: makePlan({ id: "cn-coding", provider: "zcode", endpoints: ["anthropic", "openai-chat"] }),
  })).toBe("zhipu");

  // Unknown explicit provider metadata returns null (never overridden by plan ID).
  expect(resolvePlanProvider({
    plan: makePlan({ id: "anthropic-pro", provider: "custom-plugin", endpoints: ["anthropic"] }),
  })).toBeNull();

  // Explicit empty string (or whitespace) from new backend means endpoints were already checked
  // and no official brand was confirmed: MUST NOT fall back to plan ID even for deceptive names.
  expect(resolvePlanProvider({
    plan: makePlan({ id: "deepseek-relay", provider: "", endpoints: ["openai-chat"] }),
  })).toBeNull();
  expect(resolvePlanProvider({
    plan: makePlan({ id: "anthropic-pro", provider: "", endpoints: ["anthropic", "openai-chat"] }),
  })).toBeNull();
  expect(resolvePlanProvider({
    plan: makePlan({ id: "openai-direct", provider: "   ", endpoints: ["openai-chat"] }),
  })).toBeNull();
  expect(resolvePlanProvider({
    plan: makePlan({ id: "deepseek-relay", provider: "" }),
    id: "deepseek-relay",
  })).toBeNull();
});

test("conservative ID fallback runs when endpoints are missing, empty, or real wire protocol lists", () => {
  // Missing / empty / whitespace-only endpoints allow conservative ID fallback.
  expect(resolvePlanProvider({ plan: makePlan({ id: "anthropic-pro" }) })).toBe("anthropic");
  expect(resolvePlanProvider({ plan: makePlan({ id: "bedrock-us-east", endpoints: [] }) })).toBe("bedrock");
  expect(resolvePlanProvider({ plan: makePlan({ id: "openai-direct", endpoints: ["", "   "] }) })).toBe("openai");
  expect(resolvePlanProvider({ id: "vertex-eu" })).toBe("vertex");
  expect(resolvePlanProvider({ id: "kimi-code-cn" })).toBe("kimi");
  expect(resolvePlanProvider({ id: "minimax-cn" })).toBe("minimax");
  expect(resolvePlanProvider({ id: "opencode-go" })).toBe("opencode");
  expect(resolvePlanProvider({ id: "zcode" })).toBe("zhipu");
  expect(resolvePlanProvider({ id: "xiaomi-sg" })).toBe("xiaomi");
  expect(resolvePlanProvider({ id: "vercel" })).toBe("vercel");
  expect(resolvePlanProvider({ id: "commandcode" })).toBe("commandcode");
  expect(resolvePlanProvider({ id: "zenmux" })).toBe("zenmux");
  expect(resolvePlanProvider({ id: "typesafe-prod" })).toBe("typesafe");

  // Real GatewayPlanStatus.Endpoints wire protocol lists allow conservative plan ID recognition
  // (protocols themselves NEVER infer a brand).
  expect(resolvePlanProvider({
    plan: makePlan({ id: "deepseek", endpoints: ["anthropic", "openai-chat"] }),
  })).toBe("deepseek");
  expect(resolvePlanProvider({
    plan: makePlan({ id: "deepseek-pro", endpoints: ["openai-chat", "openai-responses"] }),
  })).toBe("deepseek");
  expect(resolvePlanProvider({
    plan: makePlan({ id: "anthropic-pro", endpoints: ["anthropic"] }),
  })).toBe("anthropic");
  expect(resolvePlanProvider({
    plan: makePlan({ id: "openai-direct", endpoints: ["openai-chat", "openai-responses"] }),
  })).toBe("openai");
  expect(resolvePlanProvider({
    plan: makePlan({ id: "zcode-main", endpoints: ["anthropic", "openai-chat"] }),
  })).toBe("zhipu");

  // Wire protocol names alone MUST NOT infer a brand for an unknown plan ID.
  expect(resolvePlanProvider({
    plan: makePlan({ id: "custom-relay", endpoints: ["anthropic"] }),
  })).toBeNull();
  expect(resolvePlanProvider({
    plan: makePlan({ id: "my-proxy", endpoints: ["openai-chat", "openai-responses"] }),
  })).toBeNull();
  expect(resolvePlanProvider({
    plan: makePlan({ id: "internal-gw", endpoints: ["gemini", "gemini-decisions"] }),
  })).toBeNull();
  expect(resolvePlanProvider({
    plan: makePlan({ id: "decision-box", endpoints: ["typesafe-jev", "openai-decisions"] }),
  })).toBeNull();

  // Unknown, spoofed, custom, or mixed protocol+URL endpoints MUST NOT fall back to ID.
  expect(resolvePlanProvider({
    plan: makePlan({ id: "anthropic-pro", endpoints: ["https://custom-proxy.example.com"] }),
  })).toBeNull();
  expect(resolvePlanProvider({
    plan: makePlan({ id: "openai-direct", endpoints: ["https://api.openai.com.evil.com"] }),
  })).toBeNull();
  expect(resolvePlanProvider({
    plan: makePlan({ id: "bedrock-us-east", endpoints: ["https://127.0.0.1:8080"] }),
  })).toBeNull();
  expect(resolvePlanProvider({
    plan: makePlan({ id: "deepseek", endpoints: ["openai-chat", "https://proxy.example.com/v1"] }),
  })).toBeNull();
  expect(resolvePlanProvider({
    plan: makePlan({ id: "deepseek", endpoints: ["unknown-protocol"] }),
  })).toBeNull();

  // No inference from model names, protocols, substrings, or excluded relays.
  const nonMatches = [
    "claude",
    "claude-sonnet-4",
    "gpt-4o",
    "gemini",
    "gemini-2.5-flash",
    "anthropic-messages",
    "openai-chat",
    "openai-responses",
    "openai-decisions",
    "gemini-decisions",
    "typesafe-jev",
    "my-anthropic-mirror",
    "fake-openai",
    "not-bedrock",
    "zenmux-jev",
    "custom-relay",
    "",
  ];
  for (const id of nonMatches) {
    expect(matchPlanIdFallback(id)).toBeNull();
  }
});

test("every official glyph carries direct provenance, MIT notice, exact SVG attrs, and renders offline monochrome SVG", () => {
  const pathsSource = readFileSync(new URL("../src/blocks/gateway/plan-icon-paths.ts", import.meta.url), "utf8");
  expect(pathsSource).toContain("Copyright (c) 2023 LobeHub");
  expect(pathsSource).toContain("Permission is hereby granted, free of charge");
  expect(pathsSource).toContain("THE SOFTWARE IS PROVIDED \"AS IS\", WITHOUT WARRANTY OF ANY KIND");

  const lobeProviders: readonly PlanProviderId[] = [
    "openai",
    "bedrock",
    "deepseek",
    "kimi",
    "minimax",
    "zhipu",
    "opencode",
    "commandcode",
    "zenmux",
  ];
  const simpleIconProviders: readonly PlanProviderId[] = [
    "anthropic",
    "vertex",
    "google",
    "vercel",
    "xiaomi",
  ];
  const officialBrandMarkProviders: readonly PlanProviderId[] = ["typesafe"];

  const allProviders = Object.keys(PLAN_PROVIDERS) as PlanProviderId[];
  const glyphEntries = Object.entries(PLAN_ICON_GLYPHS) as [PlanProviderId, NonNullable<(typeof PLAN_ICON_GLYPHS)[PlanProviderId]>][];
  expect(glyphEntries.length).toBe(allProviders.length);
  expect(glyphEntries.length).toBe(
    lobeProviders.length + simpleIconProviders.length + officialBrandMarkProviders.length,
  );
  for (const provider of allProviders) {
    expect(PLAN_ICON_GLYPHS[provider]).toBeDefined();
  }

  for (const [provider, glyph] of glyphEntries) {
    expect(PLAN_PROVIDERS[provider]).toBeDefined();
    expect(glyph.viewBox).toBe("0 0 24 24");
    expect(glyph.paths.length).toBeGreaterThan(0);

    const html = renderer.renderToHtml(PlanIcon({ id: provider, title: PLAN_PROVIDERS[provider].label }));
    expect(html).toContain(`data-provider="${provider}"`);
    expect(html).toContain(`class="gw-plan-icon is-${provider}"`);
    expect(html).toContain('width="16"');
    expect(html).toContain('height="16"');
    expect(html).toContain('viewBox="0 0 24 24"');
    expect(html).toContain('fill="currentColor"');
    expect(html).toContain('role="img"');
    expect(html).toContain(`<title>${PLAN_PROVIDERS[provider].label}</title>`);
    expect(html).not.toContain("#pearl-ico-server");

    if (lobeProviders.includes(provider)) {
      expect(glyph.license).toBe("MIT");
      expect(glyph.source).toMatch(/^https:\/\/github\.com\/lobehub\/lobe-icons\/blob\/master\/packages\/static-svg\/icons\/[a-z0-9-]+\.svg$/);
      expect(glyph.fillRule).toBe("evenodd");
      expect(html).toContain('fill-rule="evenodd"');
    } else if (simpleIconProviders.includes(provider)) {
      expect(glyph.license).toBe("CC0-1.0");
      expect(glyph.source).toMatch(/^https:\/\/github\.com\/simple-icons\/simple-icons\/blob\/develop\/icons\/[a-z0-9-]+\.svg$/);
    } else {
      expect(officialBrandMarkProviders).toContain(provider);
      expect(glyph.source).toBe("https://typesafe.ai/");
      expect(glyph.license).not.toMatch(/\bMIT\b|\bCC0\b/i);
      expect(glyph.license).toMatch(/TypeSafe/i);
      expect(glyph.fillRule).toBe("evenodd");
      expect(html).toContain('fill-rule="evenodd"');
    }

    // Strictly offline and monochrome (no URLs, embedded images, hex/rgb/hsl colors, or plate backgrounds).
    expect(html).not.toMatch(/https?:\/\//i);
    expect(html).not.toMatch(/<img|<image|<feImage|xlink:href=/i);
    expect(html).not.toMatch(/#[0-9a-f]{3,8}\b/i);
    expect(html).not.toMatch(/rgba?\(|hsla?\(/i);
    expect(html).not.toMatch(/background\s*:/i);
  }

  // Verify exact preserved per-path attributes on Lobe Icons entries with clip-rule / transform.
  const commandcodeHtml = renderer.renderToHtml(PlanIcon({ id: "commandcode" }));
  expect(commandcodeHtml).toContain('clip-rule="evenodd"');
  const zenmuxHtml = renderer.renderToHtml(PlanIcon({ id: "zenmux" }));
  expect(zenmuxHtml).toContain('clip-rule="evenodd"');
  expect(zenmuxHtml).toContain('transform="scale(0.15)"');
  const kimiHtml = renderer.renderToHtml(PlanIcon({ id: "kimi" }));
  expect((kimiHtml.match(/<path /g) ?? []).length).toBe(2);
  expect(kimiHtml).not.toContain("<circle");
  const typesafeHtml = renderer.renderToHtml(PlanIcon({ id: "typesafe" }));
  expect(typesafeHtml).toContain('class="gw-plan-icon is-typesafe"');
  expect(typesafeHtml).toContain('data-provider="typesafe"');
  expect(typesafeHtml).toContain('clip-rule="evenodd"');
  expect(typesafeHtml).toContain('transform="translate(3.7565 0)"');
  expect(typesafeHtml).not.toContain("#pearl-ico-server");
});

test("PlanIcon supports custom size/className, decorative defaults, and neutral fallback", () => {
  const decorative = renderer.renderToHtml(PlanIcon({
    plan: makePlan({ id: "anthropic-pro", endpoints: ["https://api.anthropic.com"] }),
    size: 18,
    className: "extra-cls",
  }));
  expect(decorative).toContain('class="gw-plan-icon is-anthropic extra-cls"');
  expect(decorative).toContain('width="18"');
  expect(decorative).toContain('height="18"');
  expect(decorative).toContain('aria-hidden="true"');
  expect(decorative).not.toContain("role=");

  const unknownFallback = renderer.renderToHtml(PlanIcon({
    plan: makePlan({ id: "anthropic-pro", endpoints: ["https://custom.example.com"] }),
    size: 18,
  }));
  expect(unknownFallback).toContain('class="gw-plan-icon is-fallback"');
  expect(unknownFallback).toContain('data-provider="unknown"');
  expect(unknownFallback).toContain('href="#pearl-ico-server"');
  expect(unknownFallback).toContain('stroke="currentColor"');
  expect(unknownFallback).toContain('width="18"');
  expect(unknownFallback).toContain('height="18"');

  // TypeSafe now renders its official monochrome brand glyph rather than the neutral fallback.
  const typesafeIcon = renderer.renderToHtml(
    PlanIcon({ plan: makePlan({ id: "typesafe-prod", endpoints: ["https://api.typesafe.ai"] }) }),
  );
  expect(typesafeIcon).toContain('class="gw-plan-icon is-typesafe"');
  expect(typesafeIcon).toContain('data-provider="typesafe"');
  expect(typesafeIcon).toContain('fill="currentColor"');
  expect(typesafeIcon).not.toContain("#pearl-ico-server");

  // Truly unrecognized plans still render the neutral fallback icon.
  const trulyUnknown = renderer.renderToHtml(PlanIcon({ id: "custom-relay-prod" }));
  expect(trulyUnknown).toContain('class="gw-plan-icon is-fallback"');
  expect(trulyUnknown).toContain('data-provider="unknown"');
  expect(trulyUnknown).toContain('href="#pearl-ico-server"');
});

test("GatewayPlans renders PlanIcon in list rows (16px) and detail header (18px) with safe fallbacks", () => {
  const plans: PlanView[] = [
    makePlan({ id: "anthropic-pro", name: "Anthropic Claude", endpoints: ["https://api.anthropic.com"] }),
    makePlan({ id: "bedrock-us-east", name: "AWS Bedrock", endpoints: ["https://bedrock-runtime.us-east-1.amazonaws.com"] }),
    makePlan({ id: "openai-direct", name: "OpenAI Direct", endpoints: ["https://api.openai.com"] }),
    makePlan({ id: "vertex-eu", name: "Google Vertex AI", endpoints: ["https://europe-west4-aiplatform.googleapis.com"] }),
    makePlan({ id: "anthropic-spoof", name: "Spoofed Proxy", endpoints: ["https://api.anthropic.com.evil.com"] }),
    makePlan({ id: "openai-custom", name: "Custom Relay", endpoints: ["https://relay.internal.example/v1"] }),
  ];

  const prev = selectedPlanId.value;
  selectedPlanId.value = "anthropic-pro";
  try {
    const html = renderer.renderToHtml(GatewayPlans({
      data: makeSnapshot(plans),
      actions: noopCallbacks,
      busy: false,
    }));

    // List rows render 16px brand icons for official endpoints and fallback for spoofed/custom.
    expect(html).toContain('class="gw-plan-icon is-anthropic" data-provider="anthropic" width="16" height="16"');
    expect(html).toContain('class="gw-plan-icon is-bedrock" data-provider="bedrock" width="16" height="16"');
    expect(html).toContain('class="gw-plan-icon is-openai" data-provider="openai" width="16" height="16"');
    expect(html).toContain('class="gw-plan-icon is-vertex" data-provider="vertex" width="16" height="16"');

    // Detail header renders 18px icon for the selected plan.
    expect(html).toContain('class="gw-plan-icon is-anthropic" data-provider="anthropic" width="18" height="18"');

    // Spoofed and custom plans render the neutral fallback icon (never overridden by ID).
    const fallbackMatches = html.match(/class="gw-plan-icon is-fallback" data-provider="unknown" width="16" height="16"/g) ?? [];
    expect(fallbackMatches.length).toBe(2);

    // Selecting the spoofed plan shows the neutral fallback at 18px in the detail pane too.
    selectedPlanId.value = "anthropic-spoof";
    const spoofHtml = renderer.renderToHtml(GatewayPlans({
      data: makeSnapshot(plans),
      actions: noopCallbacks,
      busy: false,
    }));
    expect(spoofHtml).toContain('class="gw-plan-icon is-fallback" data-provider="unknown" width="18" height="18"');
    expect(spoofHtml).not.toContain('data-provider="anthropic" width="18"');
  } finally {
    selectedPlanId.value = prev;
  }
});

test("Overview, Plans, and Usage use identical PlanIcon recognition with real protocol-shaped plans", () => {
  const plans: PlanView[] = [
    makePlan({ id: "deepseek-legacy", name: "deepseek-legacy", endpoints: ["anthropic", "openai-chat"] }),
    makePlan({ id: "work-coding", name: "work-coding", provider: "zcode", endpoints: ["anthropic", "openai-chat"] }),
    makePlan({ id: "deepseek-relay", name: "deepseek-relay", provider: "", endpoints: ["openai-chat"] }),
  ];
  const snapshot: GatewaySnapshot = {
    ...makeSnapshot(plans),
    usage: {
      window: "24h",
      buckets: [
        { plan: "deepseek-legacy", model: "deepseek-chat", requests: 12, errors: 0, inputTokens: 1000, outputTokens: 500, totalTokens: 1500 },
        { plan: "work-coding", model: "glm-5", requests: 8, errors: 0, inputTokens: 800, outputTokens: 400, totalTokens: 1200 },
        { plan: "deepseek-relay", model: "deepseek-chat", requests: 4, errors: 0, inputTokens: 400, outputTokens: 200, totalTokens: 600 },
        { plan: "openai-retired", model: "gpt-4o", requests: 2, errors: 0, inputTokens: 200, outputTokens: 100, totalTokens: 300 },
      ],
      totals: { plan: "", model: "", requests: 26, errors: 0, inputTokens: 2400, outputTokens: 1200, totalTokens: 3600 },
    },
  };

  const overviewHtml = renderer.renderToHtml(GatewayOverview({ data: snapshot, actions: noopCallbacks, busy: false }));
  const plansHtml = renderer.renderToHtml(GatewayPlans({ data: snapshot, actions: noopCallbacks, busy: false }));
  const usageHtml = renderer.renderToHtml(GatewayUsage({ data: snapshot, actions: noopCallbacks, busy: false }));

  for (const html of [overviewHtml, plansHtml, usageHtml]) {
    expect(html).toContain('class="gw-plan-icon is-deepseek');
    expect(html).toContain('data-provider="deepseek"');
    expect(html).toContain('class="gw-plan-icon is-zhipu');
    expect(html).toContain('data-provider="zhipu"');
    // Checked-unknown plan named "deepseek-relay" (provider: "") renders neutral fallback, not DeepSeek.
    expect(html).toContain('class="gw-plan-icon is-fallback');
    expect(html).toContain('data-provider="unknown"');
  }

  // Historical Usage-only bucket (no matching PlanView) still retains conservative ID fallback.
  expect(usageHtml).toContain('class="gw-plan-icon is-openai');
  expect(usageHtml).toContain('data-provider="openai"');
});
