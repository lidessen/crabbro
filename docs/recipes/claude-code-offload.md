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
`top_p`, `top_k`, `stop_sequences`, `stream`, and `thinking`. It sets `model`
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
provider-specific and may be stripped when changing upstreams. Anthropic
server tools such as `web_search_*` are not portable client tool declarations:
the bridge does not preserve their server-side semantics on non-Anthropic
targets. Test the actual target and workload, or keep requests requiring those
features on a compatible native upstream.
