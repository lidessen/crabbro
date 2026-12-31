# Offload Claude Code messages

This recipe intercepts Claude Code's Anthropic Messages requests at the local
proxy and sends them to a configured gateway route. The example is limited to
`POST api.anthropic.com/v1/messages`; adapt the host if your client uses a
different endpoint. By default, offloaded requests do not go to the subscription upstream,
including when the gateway returns an error; the explicit exceptions below can
forward selected requests or failures upstream.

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
   [HTTPS setup](../../README.md#https) and the README's agent workflow.
   `crabbro gateway offload setup-claude` configures Claude Code explicitly;
   `crabbro mitm setup-claude` is the legacy equivalent shortcut. Restart Claude
   Code. Use `crabbro gateway offload enable [rule-id]` or `disable [rule-id]`
   to toggle a rule; supply the ID when multiple offload rules exist.
4. Run `crabbro gateway offload status --pretty` and resolve reported issues.
   Send a Claude Code request, then inspect its capture and offload receipt
   (`offloadAttempts`), plus gateway status and usage to confirm the request
   reached the intended route. Recheck `crabbro gateway offload status --pretty`
   before relying on it.

For direct gateway access instead of proxy interception, `crabbro gateway
client-env <claude|codex>` prints client exports. It accepts `--model`,
`--base-url`, and `--json`; it never accepts a plaintext token on argv and
always references `$CRABBRO_GATEWAY_TOKEN`, which you set in the environment.

## Model selection and failover

Use `with.modelOverrides` to send groups of client model names to different
gateway routes. Each group has a `models` list and one `target`.

```yaml
modelOverrides:
  - models: [coding-fast, crabbro-worker]
    target: coding-fast-route
  - models: [coding-strong, crabbro-sonnet]
    target: coding-strong-route
```

An HTTP request whose model is outside the listed groups continues upstream
without this rule's request JSON edits. Model names are matched after
removing recognized client suffixes such as `[1m]`. Each normalized model may
appear once. Existing rules can still use `with.model`, `clientModels`,
`modelMap`, and `preserveClientModel` with their original behavior. Use
`modelOverrides` by itself for model selection.

Use a gateway route name for the target when failover is needed. The route
chooses among its targets according to its policy. A direct `plan/model`
address normally has one target and `maxAttempts=1`. A plan can explicitly opt
into a same-family `direct.fallbackRoute`; without that opt-in, a direct
address does not gain route failover.

## Token counting

The exact-path example leaves `POST /v1/messages/count_tokens` on the
subscription upstream. Use the `anthropic-count-tokens` adapter to offload it
to a gateway route with an Anthropic target that supports counting. Token
counts may differ between models.

## Request isolation and compatibility

Offload creates a new gateway request. It preserves compatible request fields,
including `metadata`, along with non-authentication headers and sanitized query
parameters. The selected gateway target replaces `model`; the original upstream
URL and transport are not forwarded. Authentication, account and hop-by-hop
headers are removed, including `OAuth-*` and `X-OAuth-*`. In
`anthropic-beta`, OAuth-prefixed tokens are removed while other tokens are
retained and redacted as needed. Nested sensitive keys are removed and identified secret
copies are redacted from the retained data. Preservation does not guarantee
that a bridged target supports every field.


The Anthropic bridge recognizes `thinking` with `type: enabled` and
`budget_tokens`; other shapes, such as adaptive thinking, are not equivalent
when converted to another protocol. Signed or redacted thinking history is
provider-specific and may be stripped when changing upstreams.

## Single-file custom gateway plan

A third-party gateway can keep its transforms and inline offload in one Plan
file, for example `plans/custom.yaml`. Store the credential separately under
`custom-key` in the secret store. Configure the endpoint and model to match the
provider before enabling the plan.

```yaml
version: 1
id: custom
credential: custom-key
requestTransform:
  bodyRewrites:
    - select: '$.messages[*]'
      where: {role: system}
      set: {role: user}
      remove: [cache_control]
endpoints:
  anthropic:
    baseUrl: https://gateway.example.com
models:
  custom-model:
    endpoints: [anthropic]
offload:
  - id: claude-code
    protocol: anthropic-messages
    model: custom-model
```

Each `bodyRewrites` entry selects objects using a JSONPath subset. `where`
optionally matches direct fields, `set` adds or replaces direct fields, and
`remove` deletes direct fields. Plan, Endpoint, then Model transforms run in
that order. Inline offloads are managed through the Plan YAML and appear
read-only in the UI. They default to `failureMode: fail-closed`; set
`failureMode: fail-open` to override it. Enable MITM and trust the local CA as described above.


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
    modelOverrides:
      - models: [crabbro-worker, llm-gateway/deepseek-v4.1-flash]
        target: coding-main
    webSearchUpstreamModel: claude-haiku-5-5
```

Choose a model available on your subscription, such as `claude-sonnet-5-5`.
Crabbro checks the original HTTPS Messages destination and reads the full JSON
body. Native search detection inspects both `tools` declarations and `messages`
history. For a native search declaration or history it changes the model and forwards the
request using the original Anthropic headers and cache settings. Other requests
continue to the configured gateway model. Omitting `webSearchUpstreamModel`
leaves native searches on the gateway route.

To handle `/v1/messages/count_tokens`, use a separate rule with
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
