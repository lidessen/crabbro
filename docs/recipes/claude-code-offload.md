# Offload Claude Code messages

This recipe intercepts Claude Code's Anthropic Messages requests at the local
proxy and sends them to a configured gateway route. The example is limited to
`POST api.anthropic.com/v1/messages`; adapt the host if your client uses a
different endpoint. Offloaded requests do not go to the subscription upstream,
including when the gateway returns an error.

1. Configure an enabled generative gateway route named `coding-main` with
   appropriate targets and credentials. For multiple attempts, configure the
   route's `policy.maxAttempts` and multiple suitable targets. See the
   [gateway design](../design/gateway.md) and [README](../../README.md#llm--decision-gateway).
2. Check and install the [example rule](../../examples/rules/claude-code-offload.yaml):

   ```sh
   crabbro rules validate examples/rules/claude-code-offload.yaml
   crabbro rules create examples/rules/claude-code-offload.yaml --name claude-code-offload --priority 100
   ```

3. Enable HTTPS interception for the actual host, configure the client to trust
   the Crabbro CA, and point Claude Code at the local proxy. See
   [HTTPS setup](../../README.md#https) and the README's agent workflow. Verify
   a request and its rule trace and gateway status before relying on the route.

## Model selection and failover

The current offload action requires a single `with.model`. It replaces the
client model for every matching request, so the example sends both
`claude-haiku-*` and main-model requests to `coding-main`. This version does
not implement `with.modelMap` or `with.preserveClientModel`; adding them to a
rule does not provide per-model routing. Separate Haiku and main routes require
support for selecting on the client model that this action does not currently
provide. Check support before adopting a configuration that assumes those
options exist.

Use a gateway route name for `with.model` when failover is needed: the route
chooses among its targets according to its policy. A direct `plan/model`
address normally has one target and `maxAttempts=1`. A plan can explicitly opt
into a same-family `direct.fallbackRoute`; without that opt-in, a direct
address does not gain route failover.

## Token counting

The exact-path example leaves `POST /v1/messages/count_tokens` on the
subscription upstream. The gateway itself supports this endpoint only for
native Anthropic targets, but the proxy offload action does not currently offer
an `anthropic-count-tokens` adapter. Do not use `anthropic-messages` for that
path: it builds a `/v1/messages` request. Token counts from the subscription
may differ from the target model's tokenization.

## Request isolation and compatibility

For `anthropic-messages`, offload retains only these top-level fields:
`messages`, `system`, `max_tokens`, `tools`, `tool_choice`, `temperature`,
`top_p`, `top_k`, `stop_sequences`, `stream`, `thinking`, and `cache_control`. It sets `model`
to `with.model` and drops all other top-level fields, including `metadata`.
It creates a new gateway request rather than forwarding the subscription URL,
query, headers, or transport metadata. Nested sensitive keys and copies of
identified secrets are also removed or redacted. This whitelist limits
subscription and credential leakage; it can also remove fields a client or
provider needs. Retention at this boundary does not guarantee that a bridged
target supports every field.

The Anthropic bridge recognizes `thinking` with `type: enabled` and
`budget_tokens`; other shapes, such as adaptive thinking, are not equivalent
when converted to another protocol. Signed or redacted thinking history is
provider-specific and may be stripped when changing upstreams.

## Web Search

Claude Code declares `web_search_*` in the request. The Anthropic upstream
executes the search. Set `capabilities.webSearch: true` on a model after
verifying that its Anthropic endpoint and account accept the server tool.
Omitting the flag leaves the capability disabled. A custom search tool or an
MCP search tool uses the ordinary client tool path.

Claude Code can expose a client tool named `WebSearch` on the main request
and send a separate Messages request with `web_search_*` when the tool runs.
To send that search through the original Claude subscription, set
`webSearchUpstreamModel` on the offload action:

```yaml
- uses: crabbro.gateway-offload
  with:
    protocol: anthropic-messages
    model: coding-main
    clientModels: [crabbro-deepseek, llm-gateway/deepseek-v4.1-flash]
    webSearchUpstreamModel: claude-haiku-5-5
```

Choose a model available on your subscription, such as `claude-sonnet-5-5`.
Crabbro checks the original HTTPS Messages destination and reads the full JSON
body. For a native search declaration it changes the model and forwards the
request using the original Anthropic headers and cache settings. Other requests
continue to the configured gateway model. Omitting `webSearchUpstreamModel`
leaves native searches on the gateway route.

`clientModels` is optional. It matches model IDs in the full request JSON,
including IDs with recognized client suffixes such as `[1m]`. Requests
outside the list continue upstream without the JSON rewrites from that offload
rule. To handle `/v1/messages/count_tokens`, use a separate rule with
`protocol: anthropic-count-tokens` and point it at a route with
`match.operations: [count_tokens]` and an Anthropic target.

Enable subscription fallback explicitly with `fallbackToUpstreamOn` and
`fallbackUpstreamModel`. Allowed reasons are `gateway_unavailable` (the local
offloader could not run), `routing_unavailable` (the gateway could not select
an eligible target), and `upstream_unavailable` (the last gateway attempt
failed due to an unavailable upstream). Only the original Anthropic HTTPS
Messages or count endpoint can receive the request. Crabbro never switches after the
gateway has started streaming a successful response. The existing
`fallbackToUpstream: true` setting keeps its original behavior and cannot be
combined with the new reason list.

If the gateway should handle searches, include both models in the same route.
This example prefers the coding target
on cold requests without native search. The search-capable model named here
must be configured on the `native` plan.

```yaml
policy:
  preset: strict-failover
  preferNativeProtocol: false
targets:
  - plan: coding
    model: deepseek
    endpointProtocol: openai-chat
    priority: 10
  - plan: native
    model: claude-sonnet
    endpointProtocol: anthropic
    priority: 20
```

Crabbro evaluates the tool declaration before forwarding. Requests that declare
native search or carry its server tool blocks in history stay on eligible
Anthropic targets. If a client declares the server tool on every turn, every
turn needs a compatible target. A route without a search-capable target returns
a client error. Use `crabbro gateway preview --model coding-main --web-search`
to verify the capability filter.

Keep tool declarations stable to reuse the upstream prompt cache. Routing
tracks warm placements per Anthropic tool prefix, endpoint protocol and
credential. The native upstream receives the client's top-level
`cache_control` and cache breakpoints. Scope request rewrites to inputs that
work for every possible target, and use endpoint or model transforms for
provider-specific edits.
