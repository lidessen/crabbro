# HTTPS, MITM & WebSockets

## Enable HTTPS interception

MITM is off by default. Enable it in the desktop app's Daemon page or run `crabbro mitm enable`. An empty allowlist intercepts nothing; use `crabbro mitm allow add <host>` to add a domain pattern.

> [!WARNING] Installing the root CA changes system trust
> Install the root CA with `crabbro mitm install-ca`, which asks for confirmation before changing the system trust store.

To persist the policy, save `~/.crabbro/mitm.yaml` beside the control socket:

```yaml
version: 1
enabled: true
allow:
  - api.example.com
deny:
  - private.example.com
```

> [!NOTE]
> The daemon reads `~/.crabbro/mitm.yaml` at startup. Deny takes precedence over allow; runtime MITM commands change the running policy, so update the file to retain those changes. Denied domains remain opaque tunnels. A failed MITM handshake is not downgraded to a tunnel.

## HTTP/2 and WebSockets

Decrypted TLS supports HTTP/2 and HTTP/1.1. Each decrypted HTTP/2 stream passes through the exchange pipeline. WebSocket upgrades for `ws://` and `wss://` are relayed after the 101 response. Frame rules receive reassembled text or binary messages, so `ctx.frame.fin` is always true; replace and drop apply to the whole message. Ping, pong, and close bypass the rules. WebSocket over HTTP/2 is not implemented.

## Claude Code offload

Run `crabbro gateway offload setup-claude` to configure Claude Code explicitly;
`crabbro mitm setup-claude` is the legacy equivalent shortcut. Restart Claude
Code, then use `crabbro gateway offload status [--pretty]` to check readiness.
Use `crabbro gateway offload enable [rule-id]` or `crabbro gateway offload
disable [rule-id]` to toggle a rule; specify an ID when multiple rules exist.
For direct gateway access, `crabbro gateway client-env <claude|codex>` prints
client environment exports. See the [offload recipe](../../../docs/recipes/claude-code-offload.md)
for routing, sanitization, and verification.
