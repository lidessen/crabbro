# Local endpoint discovery and Portless integration

This is a proposal for Crabbro and Workcells maintainers. Phase 1 is the proposed first implementation. Phases 2 and 3 are later, explicitly opt-in milestones requiring separate decisions and acceptance.

## Motivation and current contracts

Crabbro remains one daemon with peer data planes. The forward proxy handles HTTP and CONNECT, including optional MITM. The LLM and Decision gateway serves an origin-style API. A machine client needs the actual listener address for each plane, including an OS-assigned port.

The [UI control API](ui-api.md) defines the owner-only Unix socket and additive `/v1` fields. The [gateway design](gateway.md) describes the gateway detail API. Today [daemon startup](../../cmd/crabbrod/main.go) binds both listeners before starting control. The [status type](../../pkg/api/api.go) and [handler](../../internal/api/handlers.go) already publish the proxy and gateway addresses in one response. The [gateway listener](../../internal/gateway/gateway.go) also exposes detail through `/v1/gateway/status`. The [launch command](../../cmd/crabbro/cmd_loop.go) checks the child PID but currently echoes the requested `proxyAddr`, so `:0` in that acknowledgement is unusable. The [desktop tray](../../cmd/crabbro-ui/tray.go) already reads the flat status fields.

Fixed-port probes are simple for daily defaults, yet independent probes can miss a custom listener or reach another service. A separate registry adds another authority and stale-state lifecycle. Bundling Portless adds a permanent reverse proxy and Node dependency for that integration, plus trust and lifecycle decisions, to a machine-client discovery problem. The existing control socket already identifies the daemon and can report both listeners. Portless has a distinct optional role for a stable developer-facing origin.

## Phase 1. Authoritative endpoint discovery

Use the existing `GET /v1/status` fields to discover both endpoints. An enabled gateway returns `gatewayEnabled: true` and its bound address in `gatewayAddr`. The following example shows an excerpt from the response.

```json
{"pid":1234,"proxyAddr":"127.0.0.1:49172","gatewayEnabled":true,"gatewayAddr":"127.0.0.1:49173"}
```

When the gateway is disabled, the response carries `gatewayEnabled: false` and omits `gatewayAddr`.

```json
{"pid":1234,"proxyAddr":"127.0.0.1:49172","gatewayEnabled":false}
```

Clients check whether `gatewayEnabled` is present before interpreting its value. An absent field triggers legacy discovery. Once the control API is ready, the response contains the bound listener addresses with nonzero ports and brackets around IPv6 literals. The everyday defaults are proxy port 23880 and gateway port 23881. If either listener cannot bind, startup reports the bind error before readiness.

`daemon start` confirms that the status PID matches the launched child before it reports readiness. Its response keeps `pid`, `proxyAddr`, and `uds`, with `proxyAddr` taken from the ready daemon. It also includes `gatewayEnabled` and, when enabled, `gatewayAddr`. The restart command can stop the previous daemon before binding the new listeners, so a bind failure can leave the service stopped.

Use the tray's existing status handling for other desktop paths that show or copy addresses. `gateway client-env` prefers an explicit `--base-url`, then the live snapshot. If `gatewayEnabled` is absent, it reads `/v1/gateway/status` on the same socket. Keep wildcard-to-loopback rendering for generated client addresses and generate the offline default only when the default daemon is absent. An explicitly selected Unix socket is the sole control transport for both reads. Report an unreachable selected socket as a discovery error and an explicitly disabled gateway as disabled.

### Workcells discovery

Each caller keeps its explicit endpoint precedence, including the Claude settings hint where already used. For automatic discovery, Go coord chat and dashboard and TypeScript auto-init send a bounded HTTP request directly to the default Crabbro Unix socket. Existing `/v1/models` probes validate availability where needed.

If `gatewayEnabled` is absent, query `/v1/gateway/status` on that same socket first. This supports an older daemon using a custom gateway port. If the default socket is absent or unavailable, or a legacy daemon supports neither discovery form, use the existing 23881 then 8081 probes. Treat explicit disabled status, invalid or non-loopback discovered addresses, and unauthorized control replies as distinct outcomes that stop fallback. When a custom Unix socket is explicitly selected, use only that socket for both status and the legacy endpoint check. Failure never triggers TCP control fallback or generic default-port probes, which could select the primary daemon. Explicit Workcells socket selection belongs to Phase 2, while the Phase 1 transport accepts a selected socket path so this boundary can be tested.

Discovery and automatic availability probes are credential-free and bounded by connection and request deadlines. Reject redirects and never forward control tokens. Validate a non-zero port and a literal loopback address or `localhost` before dialing a discovered endpoint. Normal caller credentials remain available for the eventual explicitly configured model path. Discovery does not edit third-party app settings.

### Phase 1 acceptance

- Default, custom, and independent dynamic binds yield one status response with both actual addresses and existing fields. IPv6 formatting is valid and no published port is zero.
- An occupied explicit port fails startup. Disabled gateway status omits its address. Startup acknowledgement checks the child PID and reports the ready snapshot.
- Legacy servers exercise same-socket gateway detail discovery. With the default socket, bounded fallback is allowed only when both discovery forms are unavailable. Authoritative disabled, legacy, malformed or non-loopback, and unauthorized results remain distinct. Disabled, unauthorized, malformed, and non-loopback results stop fallback. A selected custom socket never falls back to TCP control or generic port probes, including after a failed legacy check.
- Workcells reaches a gateway on a non-default port without discovery credentials. Explicit endpoint precedence, wildcard rendering, offline default behavior, and final model checks retain their stated boundaries.
- Unit and mock socket tests cover protocol and failure paths. Separately verify the real desktop and Workcells callers against a running local daemon before claiming app integration. Provider access is outside these discovery checks.

## Phase 2. Opt-in development instances

A later development mode binds proxy and gateway independently to `127.0.0.1:0`. Derive a short Unix socket and explicit instance state directory from canonical worktree identity, using a readable slug and short path digest. A branch label may be displayed, while renaming a branch leaves identity unchanged. Respect Unix socket path length limits and report an actionable error when a safe path cannot be formed.

The instance socket is authoritative and control TCP fallback is disabled. Lifecycle operations identify the owned instance, preserve live sockets, and never stop the primary daemon. Instance-owned PID, token, history, fixtures, gateway usage, rules, scope, and secrets require isolation. Current [`--uds-path` handling](../../cmd/crabbrod/main.go) scopes much state to its directory, while the fixture default and MITM CA remain global. Development instances start without MITM and skip CA generation and trust changes. Optional MITM requires an explicit instance-local CA path and separate opt-in. Do not copy real credentials or assume a fresh account.

The Phase 2 milestone must run two worktrees and the primary instance together, start and stop each independently, and exercise forwarding and the gateway with local fixtures or mocks instead of real providers. Validate socket ownership, path limits, and isolated state as part of that milestone.

## Phase 3. Optional external Portless adapter

For a developer who needs a stable HTTPS gateway origin across restarts, prefer a foreground adapter around an already installed `portless run`. Give it an explicit worktree-derived name and pass the documented `{PORT}` substitution only to `--gateway-addr`. The forward proxy takes `127.0.0.1:0`, and the daemon publishes both actual addresses through the instance socket. The adapter preserves the instance socket and state. The foreground supervisor owns its lifecycle.

The [Portless README](https://github.com/vercel-labs/portless#how-it-works) describes its stable named URLs, worktree naming, assigned port, argument substitution and reverse proxy. The [command documentation](https://portless.sh/commands) describes run, route lifecycle and aliases. The resulting origin is a developer-facing gateway URL. Discover the forward HTTP/CONNECT proxy through its actual socket address and keep it outside hostname routing. Static aliases persist through stale-route cleanup, so persistent alias registration is excluded until ownership, replacement, and crash cleanup are proven.

Direct loopback operation is the default for development. The adapter uses the developer's existing Portless installation and requires explicit opt-in to any system DNS, CA trust, or network exposure changes. Before shipping an adapter, verify SSE forwarding and streaming, authorization preservation, gateway hostname resolution and trust, and route release on exit.
