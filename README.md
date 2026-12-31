# Crabbro

Crabbro is a local HTTP proxy that an agent drives and a person can inspect.
The daemon owns capture, rules, and MITM. The CLI is a client of that daemon,
and the desktop UI attaches to the same control API.

The loop the CLI is built for:

1. Record traffic.
2. Inspect the request you care about.
3. Write a rule.
4. Apply it.
5. Verify the next attempt did what you wanted.

## CLI specification level

Crabbro targets the **Advanced** CLI contract in `standards/cli.md` on top of
the Baseline rules. This repository explicitly matches these Advanced triggers
(cli.md §2.2):

- **Long-term compatibility and multiple exits:** one shared core serves the
  `crabbro` CLI, the `crabbrod` daemon, the desktop host, and the local web
  console.
- **Security-sensitive behavior:** credentials are held in `0600` files or
  `CRABBRO_*` environment variables, never printed in argv; human and TSV
  output redacts credential patterns and strips terminal escape sequences.
- **Long-running and streaming:** `crabbro listen` is an NDJSON event stream
  with `type: "event"` records and a single terminal `type: "result"` or
  `type: "error"` record.
- **High-integration automation:** stable `help --json` command metadata,
  `version --json`, structured pagination/truncation fields (`truncated`,
  `next_cursor`), NDJSON streaming, and a typed settings/config transaction
  layer (`config draft|validate|commit|discard`).

### Environment and path contract

`CRABBRO_HOME` is the single base-directory override for Crabbro state. It
derives the default paths for `config.yaml`, `proxy.sock`, `api.token`,
`secrets/`, `rules/`, `plugins/`, `gateway/`, `certs/`, and `fixtures/`. When
unset or blank, the documented platform default is `~/.crabbro` (on macOS the
managed LaunchAgent logs remain in the platform-native `~/Library/Logs/crabbro`
directory). Do not mix `CRABBRO_HOME` with XDG overrides in one run.

Settings precedence is consistently **explicit CLI flag > `CRABBRO_*`
environment variable > `config.yaml` > legacy fallback > built-in default**.
An explicitly provided higher-precedence value, including an empty string or
`false`, is never silently replaced by a lower-precedence source; invalid
values fail closed. Setting environment overrides include
`CRABBRO_PROXY_ADDR`, `CRABBRO_API_TCP_ADDR`, `CRABBRO_RING_BUFFER_SIZE`,
`CRABBRO_HISTORY_ENABLED`, `CRABBRO_HISTORY_RETENTION`,
`CRABBRO_HISTORY_MAX_ROWS`, `CRABBRO_MITM_ENABLED`, `CRABBRO_MITM_ALLOW`,
`CRABBRO_MITM_DENY`, `CRABBRO_GATEWAY_LISTEN_ADDR`,
`CRABBRO_GATEWAY_TRUSTED_PROXIES`, `CRABBRO_GATEWAY_NO_AUTH_CIDRS`,
`CRABBRO_GATEWAY_CAPTURE_MODE`, `CRABBRO_GATEWAY_MAX_REQUEST_BODY`, and
`CRABBRO_GATEWAY_USAGE_RETENTION`. `CRABBRO_API_TOKEN` and
`CRABBRO_NO_PROMPT` follow the same precedence conventions.

### Bounded output and terminal safety

`crabbro requests list` defaults to a bounded page of **100** requests
(`--limit`, documented constant `DefaultRequestsListLimit`). Use `--cursor`
(or the equivalent `--since` cursor) to fetch the next page. Truncation is
never silent: with `--pretty` the receipt is written to `stderr` (for example
`output truncated: showing 100 requests; next: --cursor <token>`), while JSON
output carries structured `truncated` and `next_cursor` fields in the response
document and never appends text to `stdout`. Non-TTY tabular output degrades to stable TSV
with field escaping for backslash, tab, newline, and carriage return. External
values are redacted and stripped/escaped for ANSI/OSC/control characters
before terminal display.

## Install

Requires Go 1.27.3 or newer, plus Bun (or Docker as a fallback) to build the default macOS desktop host. Plugins do not require system Node.js, npm, or system Bun: Crabbro uses its own private Bun runtime. From a checkout, one command builds the binaries and installs them:

```sh
./scripts/install.sh
```

On macOS that replaces `/Applications/Crabbro.app` — the MyGo window is the app's executable, with the CLI and daemon beside it — and links `crabbro` onto `PATH`. On Linux it installs the CLI into `~/.local/bin` or `/usr/local/bin`. It does not trust the MITM CA or change the system proxy. After it finishes:

```sh
crabbro daemon start
crabbro mitm install-ca
```

Useful flags: `--app-dir ~/Applications`, `--prefix ~/.local/bin`, `--no-cli-link`, `--no-restart`, `--dry-run`, `--uninstall`.

`go install` still works if you only want the binaries on `PATH`:

```sh
go install github.com/lidessen/crabbro/cmd/crabbro@latest
go install github.com/lidessen/crabbro/cmd/crabbrod@latest
```

`crabbro daemon start` looks for `crabbrod` beside the CLI binary, then on `PATH`.

## Agent workflow

JSON is the default output. Add `--pretty` where a command supports it for a short text view.

```sh
# 1. Record. The daemon proxies on localhost:23880.
crabbro daemon start --proxy-addr localhost:23880
crabbro record start --name login-hunt

# Point the client under test at the proxy, then reproduce the call.
export HTTP_PROXY=http://localhost:23880 HTTPS_PROXY=http://localhost:23880

# 2. Inspect. IDs are stable (`req_1`, …). A unique prefix works.
crabbro requests search --method POST --path /v1/login
crabbro requests show req_1 --include body,headers,rule-trace

# Optional: ask a configured decision model which flow matches a sentence.
crabbro find "the login request that returns the user token"

# 3–4. Write a rule from that capture and apply it (create enables it).
crabbro rules from req_1 --action mock --name mock-login

# 5. Replay the captured request through the proxy and check the outcome.
crabbro verify replay req_1 --expect-status 200 --expect-body-contains ok

crabbro record stop
crabbro daemon stop
```

`rules from` scaffolds a YAML pipeline from the captured host, method, and
path. `rules draft` asks the decision API to pick or write a rule. Both are
optional relative to hand-writing a file:

```sh
crabbro rules create ./mock-login.yaml --name mock-login --priority 100
crabbro rules test ./mock-login.yaml --fixture login-ok
```

## HTTPS

MITM is off until you enable it. Use **Daemon → MITM → Enable HTTPS interception**
in the desktop app or run `crabbro mitm enable`. An empty allowlist intercepts
nothing; add a pattern with `crabbro mitm allow add <host>` (a bare `*` is explicit).

For a policy that survives closing and reopening the desktop app, save
`mitm.yaml` beside the daemon's control socket (normally `~/.crabbro/mitm.yaml` or `$CRABBRO_HOME/mitm.yaml`):

```yaml
version: 1
enabled: true
allow:
  - api.example.com
```

The daemon reads the file at startup. An optional `deny` list takes precedence
over `allow`. Explicit `--mitm`, `--mitm-allow`, and `--mitm-deny` flags
override their respective saved fields for the current launch. Runtime
`crabbro mitm` commands change the running policy. To keep those changes
across restarts, update the file.

```sh
crabbro daemon start --mitm --mitm-allow '*.example.com'
crabbro mitm status
crabbro mitm cert --output ~/.crabbro/certs/rootCA.pem
crabbro mitm install-ca
```

`install-ca` prints the OS command, asks for confirmation, and installs the
root CA (`crabbro root CA`) into the system trust store on macOS or Linux.
Domains on the denylist stay opaque TCP tunnels. A failed MITM handshake is
not downgraded to a tunnel.

Decrypted TLS advertises `h2` and `http/1.1`. When the client negotiates
HTTP/2, that tunnel is served as HTTP/2 and each stream still goes through the
same exchange pipeline. Clients that do not offer `h2` stay on HTTP/1.1.
WebSocket upgrades (`ws://` and `wss://`) are relayed after the 101. Optional
frame rules receive complete reassembled text or binary messages, so `ctx.frame.fin`
is always true even if the message arrived in fragments. Replace and drop actions
apply to the whole message; ping, pong, and close bypass the rules. WebSocket over
HTTP/2 (extended CONNECT) is not implemented.

### Claude Code proxy setup

Inspect readiness with `crabbro gateway offload status [--pretty]`, and use
`crabbro gateway offload enable [rule-id]` or `disable [rule-id]` to toggle a
rule; the ID is required when multiple offload rules exist. For direct gateway
client configuration, `crabbro gateway client-env <claude|codex>` prints shell
exports (or JSON with `--json`); see the [offload recipe](docs/recipes/claude-code-offload.md).

With the local daemon running, use **Gateway → Offload → Install / Update / Uninstall Claude Code proxy** in the desktop UI
or run `crabbro gateway offload setup-claude` (`crabbro mitm setup-claude` is the legacy equivalent shortcut). This updates Claude Code user settings,
preserves certificates from its existing `NODE_EXTRA_CA_CERTS` bundle, and enables
MITM for `api.anthropic.com` now and on subsequent default daemon launches.
Setup adds **Crabbro Worker** to Claude Code's `modelPicker.options` and sets
`crabbro-worker` as the default model in user settings. Restart Claude Code to
load the settings. Routing requires an enabled offload rule that matches the
selected model and valid gateway credentials.

Setup sets `CLAUDE_CODE_AUTO_MODE_SERVER=0` in Claude Code user settings.
On supported clients this selects separate classifier requests for Auto mode.
Claude Code chooses the classifier model and enforces the verdict. Keep that
model outside the Worker rule's model list so its requests use the original
upstream. The setting applies across Claude Code sessions for this user.

When the enabled Worker rule explicitly names one messages route with a single
configured gateway Advisor model, setup adds that model to Claude Code and
enables Advisor for the custom Worker ID. Existing Advisor settings take precedence.

Local tools still execute in Claude Code. Native Advisor runs inside an
Anthropic Messages request. To use native Advisor, select a native Claude
model outside the offload rule. A Worker route with an explicit Advisor
policy delegates consultations to the gateway's configured advisor route;
see [gateway-managed Advisor](docs/design/gateway.md#local-anthropic-advisor).

## LLM & Decision Gateway

`crabbrod` embeds an LLM & Decision Gateway on `127.0.0.1:23881` (`--gateway-addr`, or `off` to disable) alongside the forward HTTP proxy. It exposes six wire protocols (with optional `/p/{profile}` path scoping):

- **Generative (`family: generative`)**:
  - `openai-chat`: `POST /v1/chat/completions`
  - `openai-responses`: `POST /v1/responses`
  - `anthropic`: `POST /v1/messages`, `POST /v1/messages/count_tokens`
  - `gemini`: `POST /v1beta/models/{model}:generateContent`, `:streamGenerateContent`
- **Decision (`family: decision`)**:
  - `typesafe-jev`: `POST /v1/systemone` (`noul`, `choice`, `score` — routed natively to TypeSafe backends or emulated with `allowEmulation: true` over `openai-chat`, `openai-responses`, `gemini`, or `anthropic` via structured output)
  - `openai-decisions`: `POST /v1/decisions`
- **Model listing**: `GET /v1/models`

`gemini-decisions` is available as a route/upstream protocol; it has no ingress endpoint.

Run `crabbro gateway auth login [provider-or-plan]` in a terminal. Omit the
argument to choose a provider by number or ID. If you supply `--method`, the
picker lists only providers that support that method. Supply a provider or plan
ID when running without a terminal or with `--stdin`.

Run `crabbro gateway auth login openai` to choose OAuth (Sign in with
ChatGPT) or an API key. Use `crabbro gateway auth login openai --method oauth` to
select OAuth directly, or use `--method api-key --stdin` to read an API key from
standard input. OAuth uses a browser for sign-in. Add `--no-browser` to open the
printed authorization URL yourself.

New OpenAI OAuth plans default to `openai-oauth`. Supply `--plan <plan-id>` to
choose the exact local plan ID. If that plan already exists, the provider and
authentication method must match. To sign in again, pass the existing Plan ID
to `crabbro gateway auth login <plan-id> --method oauth`.

An OpenAI OAuth Plan stores its session and host ID references under `siwc`.
An API-key Plan declares one secret reference under `credential`. To pool
accounts or keys, create one Plan per login and add each Plan to the Route
as a target.

Credentials live mode `0600` in `~/.crabbro/secrets/`. YAML Plans under
`~/.crabbro/gateway/plans/` refer to those secrets by name. Plans and Routes
are validated with Draft 2020-12 schemas and staged and committed with
`crabbro config`.

```sh
# Store credentials safely (never written into YAML files or captured history)
crabbro secrets set glm_key --from-env GLM_API_KEY
crabbro secrets set typesafe_key --from-env TYPESAFE_API_KEY

# Stage, validate, and atomically commit gateway plans & routes
crabbro config draft ./glm-plan.yaml --gateway-plan
crabbro config validate glm-plan --gateway-plan
crabbro config commit glm-plan --gateway-plan
crabbro config draft ./coding-route.yaml --gateway-route
crabbro config commit coding-route --gateway-route

# Inspect runtime status, rolling quota windows, dry-run routing, and usage ledger
crabbro gateway status --pretty
crabbro gateway plans --pretty
crabbro gateway routes --pretty
crabbro gateway preview --protocol anthropic --model coding-main --tools --pretty
crabbro gateway preview --protocol anthropic --model coding-main --web-search --pretty
crabbro gateway usage --window 24h --pretty

# Redeem a provider reset coupon (opt-in autoReset policy lives on the plan)
crabbro gateway quotas refresh
crabbro gateway quotas reset glm-coding --scope fiveHour --dry-run
```

For Claude Code's built-in Web Search, set `capabilities.webSearch: true` on a
verified Anthropic model and include it in the same route as the regular coding
model. Crabbro requires both that flag and the Anthropic endpoint for requests
with a native web search declaration or search history.
See [the Claude Code offload recipe](docs/recipes/claude-code-offload.md#web-search).

Plan, endpoint, and model specs can normalize requests and responses for custom gateways. For example:

```yaml
requestTransform:
  bodyRewrites:
    - select: '$.messages[*]'
      where: {role: system}
      set: {role: user}
      remove: [cache_control]
responseTransform:
  stripHeaders: [x-internal]
offload:
  - protocol: anthropic-messages
    model: example-model
endpoints:
  anthropic:
    baseUrl: https://gateway.example.com
    requestTransform:
      stripHeaders: [anthropic-beta, 'x-stainless-*', User-Agent]
      path: /custom/messages
      query: {compat: '1', obsolete: null}
      dropBodyFields: [metadata.trace]
      renameBodyFields: {max_tokens: max_output_tokens}
models:
  example-model:
    requestTransform:
      setBodyFields: {vendor.mode: compatible}
```

Request transforms run after protocol encoding in Plan → Endpoint → Model order,
before credential injection. Response transforms run in the same Plan → Endpoint
→ Model order on buffered responses. `bodyRewrites` selects JSON objects with a
JSONPath subset; optional `where` matches fields, `set` replaces or adds fields,
and `remove` deletes fields. The inline `offload:` list declares proxy offloads
in the same Plan file. Inline offloads default to `failureMode: fail-closed`;
set `failureMode: fail-open` to override it. See the [recipe](docs/recipes/claude-code-offload.md#single-file-custom-gateway-plan). `setHeaders` overrides ordinary headers; authentication
and HTTP framing headers are protected. `path` replaces the decoded path and
`pathPrefix` prepends to it; query values replace individual keys and `null`
removes a key. Body field paths address JSON objects using dots; drops precede
renames, then explicit sets. These sets override values, unlike `extraBody`,
which supplies missing top-level defaults. Renames with multiple sources run in
lexical source order. Keep credentials in the secret store, not transforms.

Remote quota availability depends on provider credentials and APIs. Xiaomi MiMo Token Plan quota is read from `GET /v1/platform/token_plan` (`Authorization: Bearer <xiaomi_api_key>`), which reports the monthly credit allowance (`quota.total_credits` / `quota.used_credits`) and its `period.end_at` reset; a plan pinned to another `token-plan-*.xiaomimimo.com` host reuses that scheme and host. Google and OpenAI API-key plans likewise have no supported account quota endpoint here (N/A). ZenMux subscription details require a management API key, which may differ from an inference key. MiniMax quota counters and Kimi usage endpoints may change or report inconsistent values; unknown responses are not treated as fresh quota.

The `find`, `rules draft`, and plugin `decision.ask` helpers use the gateway's enabled `decision` route automatically (returning `decision API is not configured` when none is configured). See [docs/design/gateway.md](docs/design/gateway.md) for the full schema, `Quality × Cache × Quota` scoring, TTL-decay cache gravity, semantic tiering, and failover model.

## CLI reference

Global flags, before the command:

| Flag | Default | Purpose |
|---|---|---|
| `--uds-path` | `$CRABBRO_HOME/proxy.sock` (default `~/.crabbro/proxy.sock`) | Control API Unix socket (only overrides the socket, not the config home) |
| `--tcp-addr` | `localhost:16379` | Control API TCP fallback |
| `--api-token-file` | `CRABBRO_API_TOKEN` or `api.token` next to the socket | Mode-`0600` file containing the bearer token for TCP |

The Unix socket is mode `0600`. TCP requires `Authorization: Bearer`. Plaintext
`--api-token` on argv is rejected; set `CRABBRO_API_TOKEN` or pass
`--api-token-file`. Token files with group/other permissions fail closed with a
`chmod 600` hint.

| Command | Purpose |
|---|---|
| `daemon start [--mitm] [--mitm-allow PAT] [--proxy-addr ADDR] [--gateway-addr ADDR] [--gateway-token-file PATH]` | Start `crabbrod` in the background. Plaintext `--gateway-token` is rejected; the token is passed to the daemon through a controlled environment variable. |
| `daemon stop` | Stop the background daemon |
| `status` | Daemon status |
| `doctor [--fix] [--pretty]` | Setup checks |
| `listen` | Live NDJSON events (`type: "event"`) with a terminal `type: "result"` or `type: "error"` record |
| `record start [--name N]` / `stop` / `status` | Recording session |
| `requests list\|search [--kind proxy\|gateway] [--limit N] [--cursor TOKEN]` | Filter captured flows (default limit: 100; JSON includes `truncated`/`next_cursor`) |
| `requests get\|show ID [--include headers,body,rule-trace] [--pretty]` | One flow. ID may be a unique prefix |
| `find "QUERY" [--pretty]` | Decision-route natural-language search |
| `verify replay ID [--expect-status N] [--expect-body-contains TEXT]` | Replay through the proxy |
| `secrets list\|set\|delete` | Manage mode-`0600` credentials in `~/.crabbro/secrets/` |
| `gateway status\|plans\|routes\|usage\|quotas\|preview\|cooldown-clear\|reload` | Gateway status, quotas, dry-run routing, and reload |
| `gateway quotas refresh` / `gateway quotas reset <plan> [--scope fiveHour\|weekly] [--dry-run]` | Refresh provider quota snapshots; redeem at most one reset coupon (opt-in `autoReset` policy per plan) |
| `config status\|draft\|validate\|commit\|discard` | Safe staging for rules, scope, `--gateway-plan`, and `--gateway-route` |
| `rules list\|get\|create\|enable\|disable\|delete\|test` | Rule CRUD and fixture test |
| `rules from ID [--action mock\|block\|header\|rewrite\|tag] [--name N] [--apply=false]` | Scaffold from a capture and create it |
| `rules draft "TEXT" [--from ID] [--apply]` | Decision-route draft |
| `rules fixture save\|list\|delete` | Saved fixtures |
| `decision status` | Whether an enabled `decision` route is configured |
| `history status` | SQLite history path, count, retention |
| `history prune` | Delete expired or overflow rows |
| `mitm status\|enable\|disable\|cert\|install-ca\|uninstall-ca\|setup-claude` | MITM and CA |
| `mitm allow\|deny list\|add\|remove` | Domain patterns |
| `plugin install\|list\|inspect\|tools\|enable\|disable\|uninstall\|invoke\|instance\|host` | Manage native and OpenCode-compatible plugins (`--format native\|opencode`; `list` also accepts `all`, default: `all`) |
| `opencode install <source> --trust\|list\|inspect\|enable\|disable\|uninstall\|models\|accounts` | Manage explicitly trusted OpenCode-compatible provider packages (including `models` and `accounts`) |
| `gateway auth providers\|login\|status\|logout` | Gateway and trusted OpenCode provider authentication |

`requests list` filters: `--cursor`/`--since` (request id, RFC3339, or a duration
like `5m`), `--limit` (positive integer, default **100**), `--method`, `--host`,
`--path`, `--status`, `--query`, `--tag`, `--session`, `--kind`, `--type`, and
`--initiator`. A truncated pretty listing reports the next cursor on `stderr`;
JSON includes `truncated: boolean` and `next_cursor: string | null`.

`crabbrod` flags: `--proxy-addr`, `--uds-path`, `--tcp-addr`, `--ring-buffer-size`,
`--fixture-dir`, `--mitm`, `--mitm-allow`, `--mitm-deny`, `--history`, `--history-retention`,
`--history-max-rows`. The API key stays in the environment.

## Rule format

`crabbro sources list` shows apps and pages. `crabbro scope pick`, `omit`, `off`, `on`, `reset`, and `bypass` narrow the current recording session. If none is recording, the first scope command opens one and says so. Omit hides rows from `requests list` (`hiddenCount`, `hiddenReason`) without stopping forwarding or rules. `requests list --all` shows the hidden rows. `requests list --type xhr --initiator <url>` and the same flags on `find` filter further. Durable lists are `$CRABBRO_HOME/scope/allow.yaml` and `deny.yaml` (default `~/.crabbro/scope/...`), edited with `config draft/validate/commit/discard --scope`. An empty allow list does not narrow.

Every rule is a YAML document — one file per rule in `rules/`, with a
`pipeline` of `uses` stages. There is no JavaScript rule format anymore: a
script that does not parse as a rule document is rejected at creation, and
`crabbro rules migrate <file.js>` wraps an older script as a literal `run`
stage (`runtime: goja`) inside the YAML. The schema is
`schemas/rule.v1.json`. The full format, including `if`, `select`, and
observe-only `parallel`, is [docs/design/rules.md](docs/design/rules.md).

Crabbro has two distinct extension interfaces. **Native plugins** are npm-shaped packages with a `crabbro` manifest block; they run on Crabbro's Bun plugin host and can add proxy hooks, middleware, `uses` capabilities, tools, and provider declarations. **OpenCode-compatible provider packages** are explicitly trusted packages that implement the supported OpenCode v1 provider/auth interface (for example `opencode-gemini-app`) and provide gateway transport, OAuth login, model discovery/filtering, and quota usage hooks. See [docs/design/plugins.md](docs/design/plugins.md) for the full model, trust boundaries, and storage layout.

Stages run in a fresh Goja VM only when a stage is a literal `run` — the
escape hatch inside an otherwise declarative pipeline. A `run` script has no
filesystem, network, process, or environment access, each execution has a
500ms timeout, and the whole result must validate or none of its actions
apply. Everything else is a `crabbro.*` builtin, compiled to Go. Enabled
rules run in ascending priority, then rule id. A later rule sees request
patches from earlier rules. The original URL is kept on the capture.

The login mock from the JS days, as the pipeline that replaces it:

```yaml
version: 1
id: mock-login
description: Synthetic login response
enabled: true
on:
  request:
    method: POST
    host: api.example.com
    path: /v1/login
request:
  pipeline:
    - id: mock
      uses: crabbro.mock-response
      with:
        status: 200
        headers:
          content-type: application/json
        body: '{"ok":true,"token":"mocked"}'
```

| Stage `uses` | `with` | Effect |
|---|---|---|
| `crabbro.tag` | `tags: string[]` | Add tags on the capture |
| `crabbro.set-request-header` | `name`, `value` | Set a request header |
| `crabbro.remove-request-header` | `name` | Remove a request header |
| `crabbro.rewrite-url` | `url` (http/https, no userinfo) | Change URL, dial host, TLS name, and Host together |
| `crabbro.rewrite-request-json` | `edits` with `select`, optional `where`, and `set` or `remove` | Apply ordered field changes to selected JSON objects |
| `crabbro.gateway-offload` | `protocol: responses` or `anthropic-messages`, `model: plan/model` or a gateway route model | Send a sanitized request to the local gateway and skip the subscription upstream |
| `crabbro.mock-response` | `status`, optional `headers`, optional `body` | Skip upstream |
| `crabbro.block` | `status`, optional `body` | Skip upstream with that status |
| `crabbro.abort` | none | Reject with HTTP 403 |
| `crabbro.set-response-header` | `name`, `value` | Set a response header on the way back |
| `crabbro.remove-response-header` | `name` | Remove a response header |
| `crabbro.set-response-status` | `status` | Change the response status |
| `crabbro.rewrite-response-body` | `body`, or `find` + `replace` | Replace the body, or substitute within it. Bodies over 256 KiB are left unchanged |
| `crabbro.delay` | `milliseconds` (max 30000) | Wait before the response is written |
| `crabbro.throttle` | `bytesPerSecond` | Limit how fast the response body is copied |
| `crabbro.replace-frame` | `payload` or `payloadBase64` | Replace a WebSocket text/binary message |
| `crabbro.drop-frame` | none | Drop a WebSocket text/binary message |

A pipeline cannot produce more than one of `crabbro.mock-response`,
`crabbro.block`, `crabbro.abort`, and `crabbro.gateway-offload`. `failureMode` on the stored rule is
`fail-open` (default) or `fail-closed` (plan-managed inline offloads default to `fail-closed`). fail-open skips a rule that errors.
fail-closed answers 403. Gateway offload requires an enabled local gateway;
invalid input or an unavailable gateway returns an error without forwarding to
the original upstream. Compatible request fields (including `metadata`),
non-authentication headers, and sanitized query parameters are preserved;
authentication, `oauth-*`/`x-oauth-*`, `X-Crabbro-*`, and account headers or
fields (plus `oauth-*` tokens in `anthropic-beta`) are stripped, and credential
copies are redacted. Streaming gateway responses pass through without
response rule rewrites.

A `run` stage returns `{match, actions}` against the same `ctx` the old
script rules saw (`ctx.request`, `ctx.response` with `status`, `headers`,
`body`, `bodyTruncated`, and `ctx.frame` for WebSocket data messages). The
frame phase of a document does what the JS upgrade-match dance did:

```yaml
version: 1
id: ws-rewrite
on:
  request:
    path: /ws
frame:
  pipeline:
    - id: rewrite-client-text
      if: "frame.direction == 'client' && frame.opcode == 'text'"
      uses: crabbro.replace-frame
      with:
        payload: "rewritten"
```

`ctx.frame` is `{direction, opcode, payload, fin}`. `direction` is `client` or
`server`. Control frames (ping, pong, close) are relayed unchanged. Frame
stages see each data frame on its own, not a reassembled message.

Create from a file:

```sh
crabbro rules create ./mock-login.yaml --name mock-login --priority 100
```

A `.js` file is refused with a pointer at the converter:

```sh
crabbro rules migrate ./old-rule.js --id old-rule
```

`POST /v1/rules` body: `{"name","priority","script","failureMode"}`.

## Plugins and providers

### Runtime and storage

Plugins and OpenCode provider packages run on Bun without requiring system
Node.js or npm. Both native plugins and OpenCode-compatible provider packages
use Crabbro's private, checksum-verified Bun runtime through `bunruntime.Ensure`
(`internal/bunruntime`, pinned `1.5.0`):

- Default root: `$CRABBRO_HOME/runtime/bun` (default `~/.crabbro/runtime/bun`); override with `CRABBRO_BUN_DIR`.
- Executable override: `CRABBRO_BUN` (validated directly, no silent fallback).
- State: `current.json` (mode `0600`); binaries under
  `versions/<version>/<target>/<sha256-prefix>/bun`.
- The runtime has no automatic background updates; updates and rollbacks are
  explicit trial-verified operations.

OpenCode provider installation and host execution use the same managed runtime
and honor the same `CRABBRO_BUN` and `CRABBRO_BUN_DIR` overrides.

Storage is independent per subsystem:

| Subsystem | Directories and state |
|---|---|
| Private Bun runtime | `$CRABBRO_HOME/runtime/bun/` (default `~/.crabbro/...`; `current.json`, `versions/...`) |
| Native plugins | `~/.crabbro/plugins/` (`installed.json` mode `0600`, `packages/<id>/`, `data/<id>/`, `bun-cache/`, `bun-home/`, `runtime/`) |
| OpenCode-compatible providers | `~/.crabbro/opencode-providers/` (`trusted.json` mode `0600`, `packages/<id>-rev-<12-hex>/`); install staging uses ephemeral isolated Bun home/cache dirs; the host uses a private temporary runtime directory |
| Shared credentials | `~/.crabbro/secrets/<ref>` (directory `0700`, files `0600`); OpenCode refs use `opencode-<provider>-<plan>-<8-hex-sha256>` |

Native plugin install requires a package directory with `bun.lock`,
`bun.lockb`, or `package-lock.json` and runs Bun with `--ignore-scripts` in a
staged atomic swap. Lifecycle scripts never run; symlinks and native `.node`
addons are rejected (addons require the `native` permission, which forces
`isolation: process`). Unified plugin commands use `--format`:

```sh
crabbro plugin list [--format all|native|opencode] [--pretty]
crabbro plugin inspect <id> [--format native|opencode] [--pretty]
crabbro plugin install <source> [--format native|opencode] [--trust] [--enable=true] [--pretty]
crabbro plugin enable <id> | disable <id> | uninstall <id> [--format native|opencode] [--pretty]
crabbro plugin tools <id> | host
crabbro plugin instance add <plugin> <instance> [--config <file>]
crabbro plugin instance list|enable|disable|remove ...
crabbro plugin invoke <plugin> <instance> <tool> [--arguments <json>]
```

Default rules: `list` defaults to all formats; `install` defaults to `native`
(OpenCode-compatible install uses `--format opencode --trust`); operations by ID
(`inspect`, `enable`, `disable`, `uninstall`) auto-match across formats and ask
for `--format native` or `--format opencode` if an ID is ambiguous. Pretty
output uses the `Format:` header.

OpenCode-compatible provider packages must be explicitly trusted:

```sh
crabbro plugin install <source> --format opencode --trust [--enable=true]
crabbro opencode install <source> --trust [--enable=true]
crabbro opencode list | inspect <id> | models <provider-or-id> [--plan <plan-id>] [--refresh] | accounts
crabbro opencode enable <id> | disable <id> | uninstall <id>
crabbro gateway auth login <provider-or-plan> [--method oauth] [--plan <plan-id>] [--no-browser]
crabbro gateway auth status
crabbro gateway auth logout <plan-id>
```

Installation accepts a local directory, local `.tgz` tarball, or npm package
specifier, runs Bun with `--ignore-scripts` in an isolated staging tree, and
requires `--trust` because the package owns provider traffic and OAuth
credentials. Signing in uses `gateway auth login` (or the desktop
**Settings -> Plugins** page); on completion the daemon stores the credential
under `~/.crabbro/secrets/opencode-<provider>-<plan>-<8-hex-sha256>` and
provisions/updates the gateway plan for that `--plan` ID with the provider's
models. `gateway auth logout <plan-id>` deletes the stored credential,
invalidates caches/host handles, and reloads the gateway; `opencode uninstall`
and `plugin uninstall` do not delete files from `~/.crabbro/secrets/` or
the gateway plan, so log out or remove the credential separately before
removing a package.

### Trust boundaries and warnings

An explicitly trusted OpenCode provider package receives its non-secret
`options`, the gateway requests routed to that provider (target URL, method,
headers after stripping `authorization`, `proxy-authorization`, `x-crabbro-*`,
and request body), and its account-scoped OAuth/API credential through an
authenticated private callback bound to an opaque account handle. It does not
receive other providers' credentials, gateway admin tokens, or the operator's
general environment variables; the host environment is rebuilt with isolated
HOME/XDG directories and proxy variables, and errors/responses are scrubbed for
credential values. **Do not** put other providers' API keys, gateway admin
secrets, or unrelated environment secrets into plugin options, config, headers,
or the host environment. Crabbro's scoping and scrubbing are not OS sandboxing:
OpenCode packages run as a full Bun subprocess under the same OS user and can
read files and make network requests available to that user. Trust only code
you would run yourself.

Native plugins run in a Bun worker with a sandbox preload (module allowlist,
realm lockdown, no `Bun`/`fetch`/`WebSocket`/`eval`/`Function`), per-plugin
memory limits (64 MB default, 25 ms monitor), a 512 MB host RSS backstop, and
500 ms call deadlines; `history:*` and `net.fetch` remain refused by the broker.
This is operational containment, not a kernel/VM security boundary.

**Consumer Google/Gemini providers (`opencode-gemini-app`):** prompts and
responses sent through a consumer Google/Gemini web/app OAuth session may be
logged in the user's Google/Gemini activity or chat history depending on
account settings, and are subject to consumer Google terms, rate limits, abuse
enforcement, and account risk. The package is unofficial third-party code and
may change or break. Do not route sensitive data through it unless you accept
that risk.

### Verified boundaries

Repository tests cover unit/integration behavior (including race-detector runs
for affected packages), Node/npm-free PATH execution with a private Bun, native
sandbox escape/timeout/memory-limit tests, OpenCode explicit-trust/tarball
safety/OAuth/transport/logout flows, and CLI/gateway-auth behavior. An opt-in
offline container check audits the pinned `opencode-gemini-app@0.1.33` tarball
and exercises install/trust/discovery/gateway registration/OAuth mechanics in a
`--network none` container without a live login. Not verified or guaranteed:
automatic background updates (none exist), strong untrusted-code isolation,
full OpenCode ecosystem compatibility (only the supported OpenCode v1
provider/auth subset is implemented), live consumer Google account longevity or
ToS compliance, or blanket audits of third-party packages. See
[docs/design/plugins.md](docs/design/plugins.md) for details.

## Control API

`crabbrod` serves `/v1` on the Unix socket and on localhost TCP.

| Method | Path | Purpose |
|---|---|---|
| `GET` | `/v1/status` | Version, proxy address, counts |
| `GET` | `/v1/events` | Server-sent events. `id` lines, resume with `after` or `Last-Event-ID` |
| `GET` | `/v1/requests` | List. Query: `since`, `sinceTime`, `limit`, `method`, `host`, `path`, `status`, `q`, `tag`, `session` |
| `GET` | `/v1/requests/{id}` | Detail. `include=headers,body,rule-trace`. `body` is the request body, `responseBody` is the response body |
| `GET` `POST` | `/v1/sessions` | List or start a recording |
| `GET` | `/v1/sessions/current` | Active recording |
| `POST` | `/v1/sessions/{id}/stop` | Stop a recording |
| `GET` | `/v1/activity` | Trajectory tail (`session`, `limit`) |
| `GET` | `/v1/trajectory` | Oldest-first pages (`session`, `cursor`, `limit`) |
| `POST` | `/v1/verify/replay` | Replay a capture |
| `POST` | `/v1/find` | Decision search. `{query, limit}` |
| `GET` | `/v1/decision` | Provider status, no secret |
| `GET` | `/v1/history` | History status |
| `POST` | `/v1/history/prune` | Apply retention |
| `POST` | `/v1/rules/draft` | Decision draft. `{description, requestId, apply}` |
| CRUD | `/v1/rules`, `/v1/fixtures`, `/v1/mitm/...` | Rules, fixtures, MITM |

Errors:

```json
{"error":{"code":"NOT_FOUND","message":"request not found","details":[{"field":"id","message":"..."}]}}
```

Events are best-effort. Slow subscribers can miss them. The request list is
the source for recent traffic. Bodies are previews (64 KiB each, 10 MiB
shared). Forwarding is not truncated to that cap.

Completed exchanges are also written to SQLite (`history.db` next to the
control socket, unless `--history off`). `crabbro requests list` and
`requests show` read that store, so a restart keeps them. Retention defaults
to 7 days and 10000 rows. `crabbro history status` and `crabbro history prune`
report and apply that policy.

## The desktop UI

The default desktop host is `cmd/crabbro-web`, which embeds the `web/` meowtail UI
in a MyGo window. Both desktop implementations use the same control API as
the CLI, through UI-free `pkg/api` and `pkg/client`.

### Design reference and comparison preview

See the [Desktop design reference](docs/design/desktop-ui-reference.md) for
page previews and design acceptance criteria. The standalone
[HTML reference](docs/design/desktop-ui-reference.html) preserves the original
traffic inspector in both Porcelain (Light) and Night Sail (Dark).

To compare the running workbench against the reference's request dataset, start the
Vite development preview:

```sh
cd web
bun install --frozen-lockfile
bun run dev
```

Open `http://localhost:5173/?reference` for the side-by-side comparison preview, or
`http://localhost:5173/` for the normal disconnected preview. The reference dataset
is imported only in Vite development and is not embedded in the desktop binary.

```sh
./scripts/dev-desktop.sh
./scripts/dev-desktop.sh --open-view gateway/plans
```

The development script builds and validates the frontend in a temporary package,
builds the desktop host and daemon, and forwards arguments to the host.
The desktop host accepts `--uds-path`, `--tcp-addr`, `--api-token-file`, `--open-view`, and `--generate-ts` (write TypeScript bindings and exit). It uses the same `CRABBRO_API_TOKEN` / `api.token` fallback as the CLI and rejects plaintext `--api-token`.

The native window has these pages:

- **Requests** — the live table (newest first, search, hidden rows) and, below it, the detail of
  the request chosen: headers, bodies, and the rule trace. A replay button sends it back through
  the proxy.
- **Rules** — the list, with enable, disable, delete, and an editor that switches between a visual form
  (match, description, priority, and the builtin stages with their parameters) and the raw YAML code; rules
  the form cannot express — hooks, `vars`, `select`, `parallel`, plugin stages — open in code. Saving goes
  through `PUT /v1/rules/{id}`.
- **Gateway** — inspect gateway status, plans (with read-only transform and inline offload summaries),
  quota state, routes, and usage.
- **Offload** — inspect offload rules, including read-only plan-managed entries, and manage the
  Claude Code proxy integration.
- **Settings** — manage stored credentials used by the proxy and gateway, and the unified
  **Plugins** page for native plugins and trusted OpenCode-compatible provider packages (install,
  trust confirmation, inspect, enable/disable, uninstall, OAuth login/logout, accounts).
- **Trajectory** — the timeline tail, newest first; a step's request id opens it in Requests.
- **Daemon** — status, the recording session, history, MITM, and the scope.

A goroutine keeps the state fresh: ensure the daemon (`EnsureDaemon` starts `crabbrod` when
`/v1/status` does not answer), take a snapshot, follow the event stream, and start over when the
stream drops. The frame function only reads that state and calls client methods for clicks.
On macOS, the Crabbro menu bar icon opens a compact panel with the proxy
address, HTTPS interception and gateway status, and recording controls. Closing
the window keeps the Dock icon and menu bar panel available. Quitting from the
Dock or pressing Cmd+Q hides the window and Dock icon while the tray and daemon
keep running. Open Crabbro from the tray to restore the Dock icon and window.
Choose Quit in the tray to stop the local detached daemon and exit the desktop
app. A daemon run by a service manager keeps running under that manager.

The desktop host starts the daemon once on launch and keeps it running
when the window is hidden or the UI exits. On macOS its tray menu opens the
window, quits the UI, or stops the detached daemon and quits.

`scripts/install.sh` builds `cmd/crabbro-web` and assembles the app bundle
with the original icon and established executable name (`Contents/MacOS/crabbro-ui`)
for Finder and upgrade compatibility.
The build uses a fresh frontend and fails if the frontend build,
embed validation, or host compilation fails. Installation leaves the prior
bundle in place if any build step fails. `scripts/build-web.sh` uses host Bun
when it is available; otherwise it builds in the pinned `oven/bun:1.5.0`
container from a temporary staged copy of `web/`, leaving host `node_modules`
untouched and replacing the output only after a successful build. Linux
installation remains CLI-only.

`examples/ui-client` prints the same feed as the window, from the same packages, without a UI
toolkit:

```sh
go run ./examples/ui-client
```

## What is still not in this tree

- Tab and initiator attribution from a browser extension or Chrome DevTools Protocol. Header-derived pages and `Sec-Fetch-*` resource types are implemented. See [docs/design/inspect.md](docs/design/inspect.md).
- A separate per-exchange memory budget beyond the capture and 256 KiB transform caps.
- Trust-store detection. `mitmCertInstalled` is still whatever the CLI reports after install.
- WebSocket over HTTP/2 (extended CONNECT).
- Response rewrites of bodies larger than 256 KiB. Those responses are forwarded unchanged and the rule records an error.

## Layout

| Path | Role |
|---|---|
| `cmd/crabbrod` | Daemon |
| `cmd/crabbro` | CLI |
| `cmd/crabbro-web`, `web/` | MyGo-embedded meowtail UI (`Crabbro.app` window) |
| `pkg/api` | `/v1` JSON types shared by the daemon and clients |
| `pkg/client` | Typed control-socket client (`Subscribe`, trajectory, scope, rules) |
| `examples/ui-client` | Prints the trajectory and the live event stream |
| `docs/design/ui-api.md` | Methods, events, pagination, and how a native view consumes them |
| `scripts/install.sh` | Local install: `Crabbro.app` on macOS, CLI on Linux |
| `internal/proxy` | Listener, exchange pipeline, CONNECT, replay |
| `internal/gateway` | Multi-protocol LLM & Decision gateway, codecs, router, executor, quotas |
| `internal/transform` | Request/response transforms and `bodyRewrites` (`select`/`where`/`set`/`remove`) |
| `internal/claudecfg` | Explicit Claude Code proxy install, update, and uninstall helpers |
| `internal/mitm` | CA and client-facing TLS |
| `internal/rule` | YAML pipelines, Goja `run` stages, rule files |
| `internal/bunruntime` | Private checksum-verified Bun runtime manager |
| `internal/plugin` | Bun native plugin host and store |
| `internal/opencodeprovider` | Trusted OpenCode v1 provider store, isolated Bun host, gateway modules |
| `sdk/plugin` | TypeScript types for plugin authors |
| `cmd/crabbro-plugin-host` | Bun plugin host entry |
| `internal/decision` | Jev and OpenAI-compatible decision calls |
| `internal/api` | `/v1` control API |
| `internal/session` | Recording sessions and trajectory |
| `internal/history` | SQLite exchange log |
| `internal/ring` | Recent flows |
| `docs/design/rules.md` | YAML rule format (`pipeline`, `if`, `select`, observe-only `parallel`) |
| `docs/design/inspect.md` | Traffic sources, session scope, durable allow/deny |
| `internal/inspect` | Attribution, scope matching, Linux process lookup |
| `schemas/rule.v1.json` | Proposed JSON Schema for that format |
| `docs/design/plugins.md` | Native plugins, managed Bun runtime, trusted OpenCode provider packages, trust boundaries |
