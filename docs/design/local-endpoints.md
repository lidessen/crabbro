# Local endpoint discovery and Portless integration

This is a proposal for Crabbro and Workcells maintainers. Phase 1 is the proposed first implementation. Phases 2 and 3 are later, explicitly opt-in milestones requiring separate decisions and acceptance.

## Motivation and current contracts

Crabbro remains one daemon with peer data planes. The forward proxy handles HTTP and CONNECT, including optional MITM. The LLM and Decision gateway serves an origin-style API. A machine client needs the actual listener address for each plane, including an OS-assigned port.

The [UI control API](ui-api.md) defines the owner-only Unix socket and additive `/v1` fields. The [gateway design](gateway.md) describes the gateway detail API. Today [daemon startup](../../cmd/crabbrod/main.go) binds both listeners before starting control. The [status type](../../pkg/api/api.go) and [handler](../../internal/api/handlers.go) already publish the proxy and gateway addresses in one response. The [gateway listener](../../internal/gateway/gateway.go) also exposes detail through `/v1/gateway/status`. The [launch command](../../cmd/crabbro/cmd_loop.go) checks the child PID but currently echoes the requested `proxyAddr`, so `:0` in that acknowledgement is unusable. The [desktop tray](../../cmd/crabbro-ui/tray.go) already reads the flat status fields.

Fixed-port probes are simple for daily defaults, yet independent probes can miss a custom listener or reach another service. A separate registry adds another authority and stale-state lifecycle. Bundling Portless adds a permanent reverse proxy and Node dependency for that integration, plus trust and lifecycle decisions, to a machine-client discovery problem. The existing control socket already identifies the daemon and can report both listeners. Portless has a distinct optional role for a stable developer-facing origin.

## Phase 1: Authoritative live snapshot

Reuse the existing `GET /v1/status` wire contract: `pid`, `proxyAddr`, `gatewayEnabled`, and `gatewayAddr` are flat fields alongside the existing status fields. `gatewayEnabled` is always a boolean; when disabled, `gatewayAddr` is absent. No new endpoint, status field, or nested object is proposed. For example, an enabled response includes:

```json
{"pid":1234,"proxyAddr":"127.0.0.1:49172","gatewayEnabled":true,"gatewayAddr":"127.0.0.1:49173"}
```

A disabled response includes:

```json
{"pid":1234,"proxyAddr":"127.0.0.1:49172","gatewayEnabled":false}
```

For older servers, a presence-sensitive decoder distinguishes an absent `gatewayEnabled` from `false`; absence is a legacy result, not an authoritative disabled result. Once the control API is ready, the snapshot contains the actual host:port strings from the bound listeners. Publish neither a requested `:0` nor a zero port. Use normal host:port formatting, including brackets for IPv6 literals. Listener bind failures surface as errors before readiness. The everyday defaults remain proxy port 23880 and gateway port 23881. An explicitly occupied port produces a bind error.

As a proposed CLI acknowledgement change, `daemon start` retains its current readiness keys (`pid`, `proxyAddr`, and `uds`), reports the ready daemon's actual `proxyAddr` instead of the requested `:0`, and includes the existing flat `gatewayEnabled` and `gatewayAddr` fields, omitting the address when disabled. It continues to verify that status `pid` matches the launched child before reporting success. A response from an unrelated daemon is an error. This acknowledgement change is separate from the already implemented control wire response. Readiness means the control API answers for that child after the required listeners bind. Existing restart behavior may stop the old daemon before a new bind fails, so this proposal makes no rollback promise.

Desktop work audits other copy and display paths and reuses the tray's existing flat-field behavior, including explicitly showing a disabled gateway. `gateway client-env` prefers an explicit `--base-url`, then the live snapshot, then the older `/v1/gateway/status` on the same socket when `gatewayEnabled` is absent. The existing `/v1/gateway/status` remains available for detail and legacy discovery. Retain existing wildcard-to-loopback rendering and explicit base URL behavior. Preserve deliberate offline/default output only when the default daemon is absent. A selected custom socket or an authoritative disabled result cannot produce a guessed URL. Discovery errors remain distinct from disabled and legacy results.

### Workcells discovery

Each caller retains its existing explicit endpoint precedence, including the Claude settings hint where already used. For automatic discovery, Go coord chat/dashboard and TypeScript auto-init issue a bounded HTTP request over the Unix socket directly, using the default Crabbro socket unless another is explicitly selected. They need neither a CLI subprocess nor a second registry. Existing final `/v1/models` probes validate availability where needed.

If `gatewayEnabled` is absent, query `/v1/gateway/status` on that same socket first. This supports an older daemon using a custom gateway port. If the default socket is absent or unavailable, or a legacy daemon supports neither discovery form, use the existing 23881 then 8081 probes. Treat explicit disabled status, invalid or non-loopback discovered addresses, and unauthorized control replies as distinct outcomes that stop fallback. When a custom Unix socket is explicitly selected, use only that socket for both status and the legacy endpoint check. Failure never triggers TCP control fallback or generic default-port probes, which could select the primary daemon. Explicit Workcells socket selection belongs to Phase 2, while the Phase 1 transport accepts a selected socket path so this boundary can be tested.

Discovery and automatic availability probes are credential-free and bounded by connection and request deadlines. Reject redirects and never forward control tokens. Validate a non-zero port and a literal loopback address or `localhost` before dialing a discovered endpoint. Normal caller credentials remain available for the eventual explicitly configured model path. Discovery does not edit third-party app settings.

### Phase 1 acceptance

- Default, custom, and independent dynamic binds yield one status response with both actual addresses and existing fields. IPv6 formatting is valid and no published port is zero.
- An occupied explicit port fails startup. Disabled gateway status omits its address. Startup acknowledgement checks the child PID and reports the ready snapshot.
- Legacy servers exercise same-socket gateway detail discovery. With the default socket, bounded fallback is allowed only when both discovery forms are unavailable. Authoritative disabled, legacy, malformed or non-loopback, and unauthorized results remain distinct. Disabled, unauthorized, malformed, and non-loopback results stop fallback. A selected custom socket never falls back to TCP control or generic port probes, including after a failed legacy check.
- Workcells reaches a gateway on a non-default port without discovery credentials. Explicit endpoint precedence, wildcard rendering, offline default behavior, and final model checks retain their stated boundaries.
- Unit and mock socket tests cover protocol and failure paths. Separately verify the real desktop and Workcells callers against a running local daemon before claiming app integration. Provider access is outside these discovery checks.

## Phase 2: Opt-in development instances

A later development mode binds proxy and gateway independently to `127.0.0.1:0`. Derive a short Unix socket and explicit instance state directory from canonical worktree identity, using a readable slug and short path digest. A branch label may be displayed, while renaming a branch leaves identity unchanged. Respect Unix socket path length limits and report an actionable error when a safe path cannot be formed.

The instance socket is authoritative and control TCP fallback is disabled. Lifecycle operations identify the owned instance, preserve live sockets, and never stop the primary daemon. Instance-owned PID, token, history, fixtures, gateway usage, rules, scope, and secrets require isolation. Current [`--uds-path` handling](../../cmd/crabbrod/main.go) scopes much state to its directory, while the fixture default and MITM CA remain global. Development instances start without MITM and skip CA generation and trust changes. Optional MITM requires an explicit instance-local CA path and separate opt-in. Do not copy real credentials or assume a fresh account.

The Phase 2 milestone must run two worktrees and the primary instance together, start and stop each independently, and exercise forwarding and the gateway with local fixtures or mocks instead of real providers. Validate socket ownership, path limits, and isolated state as part of that milestone.

## Phase 3: Optional external Portless adapter

For a developer who needs a stable HTTPS gateway origin across restarts, prefer a foreground adapter around an already installed `portless run`. Give it an explicit worktree-derived name and pass the documented `{PORT}` substitution only to `--gateway-addr`. The forward proxy takes `127.0.0.1:0`, and the daemon publishes both actual addresses through the instance socket. The adapter preserves the instance socket and state. The foreground supervisor owns its lifecycle.

The [Portless README](https://github.com/vercel-labs/portless#how-it-works) describes its stable named URLs, worktree naming, assigned port, argument substitution and reverse proxy. The [command documentation](https://portless.sh/commands) describes run, route lifecycle and aliases. The resulting origin is a developer-facing gateway URL. Discover the forward HTTP/CONNECT proxy through its actual socket address and keep it outside hostname routing. Static aliases persist through stale-route cleanup, so persistent alias registration is excluded until ownership, replacement, and crash cleanup are proven.

The Portless integration requires no Node or Portless installation by default; Crabbro has a separate optional Node plugin host. System DNS, CA trust, and network exposure changes require explicit developer opt-in and verification under the chosen local trust policy. Direct loopback operation is the normal development path when Portless is unavailable. Before shipping an adapter, verify SSE forwarding and streaming, authorization preservation, gateway hostname resolution and trust, and route release on exit. These checks belong to the Phase 3 milestone.
