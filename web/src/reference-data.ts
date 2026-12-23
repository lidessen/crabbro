import type { Traffic } from "./traffic";
const requests: Traffic[] = [
    {
      id: 'req_01J9K4M8X2P7',
      time: '14:32:08',
      client: 'Claude Code',
      method: 'POST',
      path: '/v1/messages',
      icon: 'chat',
      source: 'offload',
      proxy: true,
      gateway: true,
      offload: true,
      route: 'coding-main',
      totalMs: 1240,
      finalCode: 200,
      verdict: 'Recovered',
      tone: 'recovered',
      heroNote: '2 attempts · failover',
      hops: [
        { name: 'Anthropic', detail: 'Primary rate limited', code: 429, ms: 180, ok: false },
        { name: 'Bedrock', detail: 'Failover succeeded', code: 200, ms: 1060, ok: true }
      ],
      summary: 'Anthropic throttled the first attempt; failover to Bedrock returned 200.',
      error: '429 rate_limit_error — Anthropic rate-limited the call; policy rerouted to Bedrock.',
      headers: [
        { k: 'route', v: 'coding-main' },
        { k: 'attempts', v: '2' },
        { k: 'upstream', v: 'bedrock' },
      ],
      focus: 'Please inspect the trace, failover policy, and rate limits. Explain the fallback and report the chosen model. Exclude headers and bodies.'
    },
    {
      id: 'req_01J9K3ZQ7A6V',
      time: '14:31:37',
      client: 'Storefront',
      method: 'GET',
      path: '/api/cart',
      icon: 'cart',
      source: 'proxy',
      proxy: true,
      gateway: false,
      offload: false,
      route: 'storefront',
      totalMs: 6000,
      finalCode: 502,
      verdict: 'Failed',
      tone: 'error',
      heroNote: '1 attempt · timed out',
      hops: [
        { name: 'Cart service', detail: 'Upstream cart API · timed out', code: 502, ms: 6000, ok: false }
      ],
      summary: 'Cart service timed out after 6.00 s; the proxy returned 502 with no fallback.',
      error: '502 upstream_timeout — no response headers within 6.00 s; no failover configured.',
      headers: [
        { k: 'route', v: 'storefront' },
        { k: 'attempts', v: '1' },
        { k: 'server', v: 'crabbro-proxy' },
      ],
      focus: 'Please inspect the proxy timeout settings, sanitized upstream response, and cart-service health around 14:31:37, then explain why the request timed out and whether a fallback path is appropriate.'
    },
    {
      id: 'req_01J9K3V2M5QD',
      time: '14:31:12',
      client: 'Cursor',
      method: 'POST',
      path: '/v1/chat/completions',
      icon: 'spark',
      source: 'gateway',
      proxy: false,
      gateway: true,
      offload: false,
      route: 'realtime-eu',
      totalMs: 640,
      finalCode: 200,
      verdict: 'Complete',
      tone: 'ok',
      heroNote: '1 attempt · direct',
      hops: [
        { name: 'OpenAI', detail: 'gpt-4.1-mini · streaming', code: 200, ms: 640, ok: true }
      ],
      summary: 'OpenAI returned 200 on the first attempt; no offload or failover was involved.',
      error: null,
      headers: [
        { k: 'route', v: 'realtime-eu' },
        { k: 'attempts', v: '1' },
        { k: 'cache', v: 'miss' },
      ],
      focus: 'Please inspect the realtime-eu routing decision, cache lookup, and token accounting for this direct gateway call, then confirm why it was sent to OpenAI.'
    },
    {
      id: 'req_01J9K3R8T1WC',
      time: '14:30:46',
      client: 'Claude Code',
      method: 'POST',
      path: '/v1/messages',
      icon: 'chat',
      source: 'offload',
      proxy: true,
      gateway: true,
      offload: true,
      route: 'coding-main',
      totalMs: 880,
      finalCode: 200,
      verdict: 'Recovered',
      tone: 'recovered',
      heroNote: '2 attempts · failover',
      hops: [
        { name: 'Anthropic', detail: 'Primary rate limited', code: 429, ms: 140, ok: false },
        { name: 'Vertex', detail: 'Failover succeeded', code: 200, ms: 740, ok: true }
      ],
      summary: 'Anthropic throttled the first attempt; failover to Vertex returned 200.',
      error: '429 rate_limit_error — Anthropic rate-limited the call; failover policy retried on Vertex.',
      headers: [
        { k: 'route', v: 'coding-main' },
        { k: 'attempts', v: '2' },
        { k: 'upstream', v: 'vertex' },
      ],
      focus: 'Please inspect the trace and failover policy for this shorter retry, then compare its 140 ms rate-limit response with the earlier Anthropic failure and confirm the Vertex response was complete.'
    },
    {
      id: 'req_01J9K3N4C9BF',
      time: '14:30:21',
      client: 'Storefront',
      method: 'POST',
      path: '/api/checkout',
      icon: 'bag',
      source: 'proxy',
      proxy: true,
      gateway: false,
      offload: false,
      route: 'storefront',
      totalMs: 412,
      finalCode: 200,
      verdict: 'Complete',
      tone: 'ok',
      heroNote: '1 attempt · proxy only',
      hops: [
        { name: 'Checkout API', detail: 'Order created · payment authorized', code: 200, ms: 412, ok: true }
      ],
      summary: 'Checkout succeeded on the first attempt; the call stayed at the proxy.',
      error: null,
      headers: [
        { k: 'route', v: 'storefront' },
        { k: 'attempts', v: '1' },
        { k: 'cache-control', v: 'no-store' },
      ],
      focus: 'Please inspect the proxy access log and sanitized response for this checkout call, then confirm the upstream latency breakdown and which proxy rule matched.'
    },
    {
      id: 'req_01J9K3H6B4SA',
      time: '14:29:57',
      client: '索引服务',
      method: 'POST',
      path: '/v1/responses',
      icon: 'layers',
      source: 'offload',
      proxy: true,
      gateway: true,
      offload: true,
      route: 'summary-fast',
      totalMs: 230,
      finalCode: 200,
      verdict: 'Complete',
      tone: 'ok',
      heroNote: '1 attempt · via Offload',
      hops: [
        { name: 'OpenAI', detail: 'gpt-4.1-mini · short summary', code: 200, ms: 230, ok: true }
      ],
      summary: 'OpenAI returned a summary on the first attempt.',
      error: null,
      headers: [
        { k: 'route', v: 'summary-fast' },
        { k: 'attempts', v: '1' },
        { k: 'upstream', v: 'openai' },
      ],
      focus: 'Please inspect the offload handoff, summary-fast routing decision, and token usage. Confirm whether the response completed.'
    },
    {
      id: 'req_01J9K3D2F8XK',
      time: '14:29:34',
      client: 'Pulse',
      method: 'POST',
      path: '/v1/responses',
      icon: 'spark',
      source: 'gateway',
      proxy: false,
      gateway: true,
      offload: false,
      route: 'realtime-us',
      totalMs: 508,
      finalCode: 200,
      verdict: 'Complete',
      tone: 'ok',
      heroNote: '1 attempt · direct',
      hops: [
        { name: 'Azure OpenAI', detail: 'gpt-4.1 · Responses API', code: 200, ms: 508, ok: true }
      ],
      summary: 'Responses call completed on the first attempt with no offload or failover.',
      error: null,
      headers: [
        { k: 'route', v: 'realtime-us' },
        { k: 'attempts', v: '1' },
        { k: 'cache', v: 'miss' },
      ],
      focus: 'Please inspect the realtime-us routing decision, cache lookup, and usage record for this Responses call, then confirm the upstream latency breakdown.'
    }
  ];
requests.push(
  Object.assign({}, requests[2], { id: "req_01J9K2X9L5FP", time: "14:29:06", client: "Cursor" }),
  Object.assign({}, requests[5], { id: "req_01J9K2T7A6YN", time: "14:28:44", client: "Notes" }),
);

const referenceRequests: Traffic[] = requests.map(req => ({
  ...req,
  proxyDetail: req.proxy ? `${req.client}${req.offload ? " · offload enabled" : " · handled at proxy"}` : undefined,
  offloadDetail: req.offload ? "Secrets redacted" : undefined,
  gatewayDetail: req.gateway ? `Route ${req.route}${req.hops.length > 1 ? " · failover" : ""}` : undefined,
  evidenceMeta: "Sanitized · secrets redacted",
  noErrorText: "None — upstream returned 200 on the first attempt.",
}));

export default referenceRequests;
