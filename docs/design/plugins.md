# Crabbro Plugins and Provider Packages

Status: Implemented. Revised 2026-12-28 for the managed Bun runtime, the Bun
plugin host, trusted OpenCode v1 provider packages, and explicit trust
boundaries.

Scope: Two distinct third-party extension interfaces:

1. **Crabbro native plugins** - npm-shaped packages with a `crabbro` manifest
   block that run on Crabbro's Bun plugin host and extend the proxy pipeline,
   tools, and declared provider integrations.
2. **OpenCode-compatible provider packages** - explicitly trusted packages that
   implement the supported OpenCode v1 provider/auth interface and run in a
   separate Bun subprocess to provide gateway transport, OAuth login, model
   discovery/filtering, and quota usage hooks.

Rules remain YAML pipelines ([rules.md](./rules.md)). Goja remains only for an
optional `run` pipeline stage. Built-in names under `crabbro.*` are reserved.

## 1. Choosing an interface

| Question | Crabbro native plugin | OpenCode-compatible provider package |
|---|---|---|
| What does it extend? | Proxy hooks, middleware, `uses` capabilities, tools, and declared gateway provider specs | Gateway provider connectivity: base URL, models, auth/OAuth loader, request transport, optional model filter and usage hook |
| Manifest shape | `package.json` with a `crabbro` block (`api`, `entry`, permissions, isolation, activation, match, optional provider declarations) | OpenCode v1 provider module (factory with `auth`, `config`, `provider` hooks as implemented by the supported subset) |
| How is it managed? | `crabbro plugin ...` (default `native` on `install`, `all` on `list`, auto-match by ID) and `GET /v1/plugins` | `crabbro plugin ... --format opencode`, `crabbro opencode ...` (`models`/`accounts`), `crabbro gateway auth ...`, and `/v1/opencode-providers` |
| Runtime and isolation | One lazy Bun host; each active plugin runs in a worker with the sandbox preload, or a child process when `isolation: process` or `native` is set | One isolated Bun subprocess per provider host; requests are forwarded through the plugin's fetch loader and account-scoped credential callbacks |
| Trust model | Operator installs a package; manifest permissions are brokered by the daemon. Installing a package is a trust decision | Install requires explicit `--trust` / `trust: true`; the package may own OAuth access and provider traffic, so trust is explicit and non-default |
| Installation source | Local package directory with a lockfile (`bun.lock`, `bun.lockb`, or `package-lock.json`) | Local directory, local `.tgz` tarball, or npm package specifier |
| Storage | `~/.crabbro/plugins/` | OpenCode provider store (`trusted.json`, `packages/`) and shared `~/.crabbro/secrets/` |
| Lifecycle scripts | Never run | Never run (`--ignore-scripts`) |

Use a **native plugin** when Crabbro itself needs a hook, middleware, pipeline
capability, tool, or a provider spec declared from Crabbro's manifest format.
Use an **OpenCode-compatible provider package** when integrating a provider that
already ships an OpenCode v1 provider/auth module (for example
`opencode-gemini-app`) and the goal is gateway transport and account login.

The built-in gateway provider `opencode-go` (API key) is unrelated to
OpenCode-compatible provider packages. It is compiled into Crabbro and does not
use the OpenCode provider store.

Neither interface is a kernel, VM, or container security boundary. Both execute
third-party JavaScript under the operator's OS user. See section 9.

## 2. Private managed Bun runtime

Crabbro provisions its own private, checksum-verified Bun runtime
(`internal/bunruntime`). Both native plugin installation/execution and
OpenCode-compatible provider installation/host execution resolve Bun through
`bunruntime.Ensure`; neither requires Node.js, npm, or a system Bun on `PATH`.

- **Pinned version:** `1.5.0` (`bunruntime.PinnedVersion`).
- **Download source:** `https://github.com/oven-sh/bun/releases/download/bun-v<version>/<archive>`.
  Pinned archives are verified against embedded SHA-256 digests; a mismatched
  custom SHA-256 is refused for the pinned release. Any non-pinned version
  requires an explicit SHA-256.
- **Platforms:** macOS arm64/amd64, Linux arm64/amd64 (glibc and musl; x64 uses
  the baseline build), and Windows amd64/arm64.
- **Default directory:** `~/.crabbro/runtime/bun`.
- **Directory override:** `CRABBRO_BUN_DIR` (absolute path resolution; used
  when the manager has no explicit `Dir`).
- **Executable override:** `CRABBRO_BUN`. When set, it is validated directly as
  an executable file and is never silently replaced or fallen back from on
  failure. A whitespace-only value is an error.
- **State file:** `current.json` (mode `0600`), recording the active
  installation (`version`, `target`, `sha256`, `path`, `verified_at`), the
  previous verified installation for rollback, `last_error`, and `updated_at`.
- **Binary layout:** `~/.crabbro/runtime/bun/versions/<version>/<target>/<first-16-hex-chars-of-sha256>/bun`
  (`bun.exe` on Windows).
- **Staging:** Download/stage/state temp files are prefixed with
  `.crabbro-bun-` and cleaned on the next locked operation.
- **Lifecycle:** A new candidate is downloaded, verified, extracted, and
  trial-run before it becomes active. The manager keeps the previously verified
  install for rollback; rollback re-runs the trial before switching back. If an
  install fails while a working installation exists, the working binary stays
  active.
- **No automatic background updates:** Crabbro does not self-update the Bun
  runtime in the background. Updates and rollbacks are explicit manager
  operations (`Update`, `Rollback`), not a daemon timer. The runtime is
  provisioned on demand when a plugin install or host start needs it.

**Shared runtime for both interfaces:** `internal/opencodeprovider`'s
`defaultEnsureBun` delegates directly to `bunruntime.Ensure`, so OpenCode
provider installs and hosts use the same managed checksum-verified runtime and
honor the same `CRABBRO_BUN` and `CRABBRO_BUN_DIR` overrides as native plugins.
The offline verification described in section 10 runs both native and OpenCode
flows with a private Bun and without Node/npm on `PATH`.

## 3. Storage layout

Each subsystem owns a separate directory and state file.

### 3.1 Private Bun runtime

```text
~/.crabbro/runtime/bun/                 # or $CRABBRO_BUN_DIR
  current.json                          # mode 0600; current/previous/lastError state
  versions/
    <version>/<target>/<sha256-16>/
      bun                               # bun.exe on Windows
```

### 3.2 Crabbro native plugins

```text
~/.crabbro/plugins/                     # plugin.Manager.Dir
  installed.json                        # mode 0600; packages, instances, provider specs
  packages/
    <package-id>/                       # installed package tree
  data/
    <package-id>/                       # only accessible with the fs:data permission
  bun-cache/                            # private Bun install cache during plugin installs
  bun-home/                             # private HOME during plugin installs
  runtime/                              # extracted host JS (host.mjs, worker.mjs, ...)
```

The native host RPC socket is not stored under `~/.crabbro/plugins/`. It lives
in a private mode-`0700` temporary directory created per host process and is
removed when the host stops.

Native plugin instance credentials are **references**, not secret values.
Resolved values live in the shared secret store:

```text
~/.crabbro/secrets/                     # mode 0700 directory, mode 0600 files
  <credential-ref>
```

`installed.json` stores package records, enabled state, isolation, declared
permissions, provider declarations/runtime flags, and instances. Uninstalling a
native plugin removes its package directory and instance records; it does not
delete referenced files from `~/.crabbro/secrets/`.

### 3.3 OpenCode-compatible provider packages

The daemon constructs the OpenCode provider manager at
`~/.crabbro/opencode-providers` (`opencodeprovider.NewManager`).

```text
~/.crabbro/opencode-providers/          # opencodeprovider.Manager.Dir
  trusted.json                          # mode 0600; trusted package records + discovered metadata
  packages/
    <package-id>-rev-<12-hex>/          # immutable installed revision and production dependencies
```

Each install is staged into a unique revision directory under `packages/` for
the same package ID (installs for one ID are serialized), then committed by
atomically replacing `trusted.json`; the previous revision directory is deleted
only after the state file is committed. Staging directories are created under
`packages/.stage-*` and removed afterward. Bun installs use ephemeral isolated
directories (`npm-iso/{home,config,data,cache,tmp}` and
`deps-iso/{home,config,data,cache,tmp}`) inside that staging directory, so no
persistent user-level Bun/npm cache is shared with the operator's environment.

The OpenCode provider host creates a private temporary runtime directory
(`cbop-*`, mode `0700`) containing:

```text
<runtime-dir>/
  host.mjs
  host.sock                             # mode 0600; host RPC socket
  callback.sock                         # mode 0600; credential callback socket
  home/ config/ data/ cache/ tmp/       # isolated HOME / XDG / TMPDIR targets
```

If the temporary path is too long for the platform Unix-socket limit, the
manager places a short link or temporary directory under the current working
directory (`.o<hash>` symlink or `.o*` directory) and removes it when the host
stops. No credential material is written by the Bun host process itself;
credential persistence is brokered back to Go.

OpenCode credentials are stored in the shared secret store:

```text
~/.crabbro/secrets/opencode-<provider>-<plan>-<8-hex-sha256>
```

References are lowercased/sanitized and always end with an 8-hex-character
SHA-256 suffix over the NUL-delimited `(provider, plan)` pair, so hyphenated
name pairs cannot collide; the total stays within the 64-character secret-ref
limit (long names are truncated). Values are stored as JSON OAuth/API
credential objects with mode `0600`. They are never returned in provider list,
inspect, account, or error payloads.

## 4. Native plugins

### 4.1 Package manifest

A native plugin is an npm-shaped package. The daemon reads the `crabbro` block
from `package.json` as data and never executes `package.json`.

```json
{
  "name": "@example/crabbro-redact",
  "version": "1.2.0",
  "type": "module",
  "exports": { ".": "./dist/index.js" },
  "crabbro": {
    "api": "1.0.0",
    "entry": "./dist/index.js",
    "activation": ["onRequest"],
    "isolation": "worker",
    "permissions": ["history:read"]
  }
}
```

| Field | Required | Meaning |
|---|---|---|
| `crabbro.api` | yes | Plugin API version. The major version must be `1`. |
| `crabbro.entry` | yes | Relative path to the JavaScript entry; absolute paths and `..` are rejected. |
| `crabbro.activation` | no | Activation events; defaults to `["onRequest"]`. |
| `crabbro.isolation` | no | `worker` (default) or `process`. A `native` permission forces `process`. |
| `crabbro.permissions` | no | Declared permissions; default is empty. |
| `crabbro.match` | no | Static prefilter (`hosts`, `methods`, `pathPrefix`) evaluated in Go before a worker starts. |
| `crabbro.providers` | no | Optional gateway provider declarations, including quota probe/reset/attempt/auth hook flags. |

Package IDs (from `crabbro.id` or `name`) must match an npm package-name shape,
including optional `@scope/name`; path traversal and absolute IDs are rejected.
The entry module default-exports an object with optional `hooks`, `uses`/`actions`,
`tools`/`commands`, `middleware`, and `providers` collections. The worker
catalogs and invokes these through the host RPC.

### 4.2 Installing and enabling

`crabbro plugin install <path> [--format native] [--enable=true]` (default format is `native`; enable defaults to true):

1. Requires a directory containing `package.json` and a lockfile:
   `bun.lock`, `bun.lockb`, or `package-lock.json`.
2. Ensures the managed Bun runtime, copies the package into a staged directory
   under `packages/.staging-*`, and runs Bun with `--ignore-scripts`
   (`--frozen-lockfile` when a Bun lockfile is present).
3. Runs with an isolated environment: `PATH=/usr/bin:/bin:/usr/sbin:/sbin`,
   private `HOME` (`plugins/bun-home`), private cache
   (`BUN_INSTALL_CACHE_DIR=plugins/bun-cache`), and
   `npm_config_ignore_scripts=true`. User lifecycle scripts for the package and
   its dependencies never run.
4. Refuses symlinks and scans the installed tree for native `.node` addons.
   Native addons are rejected unless the manifest declares the `native`
   permission, which forces `isolation: process`.
5. Atomically swaps the staged tree into `packages/<id>`, moving any existing
   tree to a temporary backup. Failed installs and failed state saves restore
   the previous tree. A later manager load reconciles interrupted staging and
   backup directories.
6. Registers or unregisters provider modules and records the package in
   `installed.json`.

### 4.3 Permissions

| Permission | Behavior |
|---|---|
| `fs:data` | Broker-mediated read/write under `~/.crabbro/plugins/data/<package-id>/`; paths are confined to that directory. |
| `secrets:read` | The instance's credential references are resolved and passed as `ctx.secrets`; values are scrubbed from returned actions/outputs. Without this grant the worker receives no credential values. |
| `native` | Allows `.node` addons and forces `isolation: process`. |
| `net`, `net:private` | Declared, but the daemon broker currently refuses `net.fetch`. |
| `history:read` | Declared, but the daemon broker currently refuses `history.list` and `history.get`. |

The broker also supports `decision.ask` (scrubbing request-supplied endpoint,
key, authorization, headers, and model fields before the Go decision route) and
`quota.fetch` for declared quota probes. Broker calls are checked against the
package name stamped by the host; a worker cannot gain another package's
credential by claiming its name.

### 4.4 Unified plugin commands

```text
crabbro plugin list [--format all|native|opencode] [--pretty]
crabbro plugin inspect <id> [--format native|opencode] [--pretty]
crabbro plugin install <source> [--format native|opencode] [--trust] [--enable=true] [--pretty]
crabbro plugin enable <id> [--format native|opencode] [--pretty]
crabbro plugin disable <id> [--format native|opencode] [--pretty]
crabbro plugin uninstall <id> [--format native|opencode] [--pretty]
crabbro plugin tools <id>
crabbro plugin invoke <plugin> <instance> <tool> [--arguments <json>]
crabbro plugin instance add <plugin> <instance> [--config <file>]
crabbro plugin instance list <plugin>
crabbro plugin instance enable <plugin> <instance>
crabbro plugin instance disable <plugin> <instance>
crabbro plugin instance remove <plugin> <instance>
crabbro plugin host
```

- `list` defaults to all formats (`all`) and accepts `--format all|native|opencode`.
- `install` defaults to `native`; OpenCode-compatible install uses `--format opencode --trust`.
- Operations by ID (`inspect`, `enable`, `disable`, `uninstall`) auto-match across formats and prompt for `--format native` or `--format opencode` if an ID is ambiguous.
- `--pretty` output labels each plugin's format with `Format:`.
- `list` and `host` do not start the host.
- `inspect` and `tools` activate the plugin in order to query its catalogs.
- `disable` terminates the plugin worker and removes its providers; `uninstall`
  also deletes the package directory and instance records.
- There is no CLI `upgrade` command and no automatic plugin update. Re-run
  `plugin install <path>` with a new package tree to replace it; the staged
  swap preserves the old tree on failure.
- The native HTTP surface is `/v1/plugins`, `/v1/plugins/host`,
  `/v1/plugins/{id}`, `/v1/plugins/{id}/{enable,disable}`, `/v1/plugins/{id}/tools`,
  and `/v1/plugins/{id}/instances/...`. JSON is the default CLI output.

## 5. OpenCode-compatible provider packages

### 5.1 Supported interface

An OpenCode-compatible package is scanned for a factory function exporting the
supported **OpenCode v1 provider/auth subset**, not the full upstream OpenCode
plugin surface. The host loads the factory with a minimal `client` object
(`auth.get`/`auth.set`, `app.log`) and the package's stored `options`, then
reads:

- `config(cfg)` to discover provider IDs, display names, base URL, and model
  metadata (`limit.context`, `limit.output`, `reasoning`, `tool_call`,
  `modalities`, `variants`);
- `auth.methods` and `auth.authorize`/callback plus `auth.loader`
  (`loader.fetch`, optional `loader.headers`/`apiKey`) for OAuth/API
  authentication and upstream request transport;
- optional `auth.usage`, `provider.models` model filtering, and `auth` hooks
  for existing quota/reset/provider integration.

The package must declare a provider ID and an `http`/`https` base URL. The
inspected provider, model catalog, auth methods, and non-secret metadata are
persisted in `trusted.json`; raw credentials are never persisted there.

### 5.2 Installing and explicitly trusting

```text
crabbro plugin install <source> --format opencode --trust [--enable=true] [--pretty]
crabbro opencode install <source> --trust [--enable=true] [--pretty]
```

- `<source>` may be a local directory, a local `.tgz` tarball, or an npm package
  specifier. The npm path runs Bun `add --no-save --ignore-scripts` in an
  isolated staging directory; local directories/tarballs are copied without
  extracting path traversal, links, or duplicate unsafe archive members.
- `--trust` is mandatory. Without it, both the CLI and the control API refuse
  the install; an untrusted record is never persisted.
- Installation stages the package, installs production dependencies with Bun
  `--ignore-scripts`, inspects it in the isolated Bun host, validates the
  provider metadata and base URL, and commits the staged tree as an immutable
  revision directory `packages/<package-id>-rev-<12-hex>/`. Replacing an
  existing package ID serializes installs, atomically swaps `trusted.json`, and
  removes the previous revision only after the commit succeeds.
- `--enable=false` (or `enable: false` in the API request) installs the package
  disabled. Disabled packages are not registered with the gateway; untrusted
  packages cannot be enabled.
- Optional `options` can be supplied through the control API
  (`POST /v1/opencode-providers` with `{"source","trust","enable","options"}`).
  They are stored in `trusted.json` and passed to the provider factory. Do not
  put credentials or unrelated secrets in `options`; treat them as public
  per-provider configuration.

### 5.3 OpenCode commands

```text
crabbro opencode install <source> --trust [--enable=true] [--pretty]
crabbro opencode list [--pretty]
crabbro opencode inspect <id> [--pretty]
crabbro opencode enable <id>
crabbro opencode disable <id>
crabbro opencode uninstall <id>
crabbro opencode models <provider-or-id> [--plan <plan-id>] [--refresh] [--pretty]
crabbro opencode accounts [--pretty]
```

`list`, `inspect`, `install`, `enable`, `disable`, and `uninstall` are also
available through the unified `crabbro plugin` CLI with `--format opencode`
(or auto-match by ID for `inspect`, `enable`, `disable`, and `uninstall`).

`<id>` resolves by package ID or provider ID where the store supports lookup
(for example `inspect`, `models`, and auth targets accept either the package ID
or provider ID; targets are matched case-insensitively against ID, provider ID,
and package name). `list` and `inspect` return non-secret metadata only. `models`
reports account-eligible models when the package implements a model filter and a
`--plan` credential exists; `--refresh` bypasses the per-account cache.
`accounts` reports credential presence and safe account metadata for gateway
plans whose provider matches an installed OpenCode provider, never tokens.

The control API exposes:

| Method | Path | Purpose |
|---|---|---|
| `GET`, `POST` | `/v1/opencode-providers` | List installed provider packages or install with explicit `trust: true` |
| `GET` | `/v1/opencode-providers/accounts` | List signed-in account statuses |
| `GET`, `DELETE` | `/v1/opencode-providers/{id}` | Inspect or uninstall a package |
| `POST` | `/v1/opencode-providers/{id}/enable` | Enable a trusted package |
| `POST` | `/v1/opencode-providers/{id}/disable` | Disable and unregister its provider |
| `GET` | `/v1/opencode-providers/{id}/models?plan=&refresh=` | Account-eligible model catalog |
| `POST` | `/v1/opencode-providers/{id}/auth/start` | Start an OAuth/API login session |
| `POST` | `/v1/opencode-providers/{id}/auth/complete` | Complete a login session |
| `POST` | `/v1/opencode-providers/{id}/auth/cancel` | Cancel a login session |
| `POST` | `/v1/opencode-providers/{id}/auth/logout` | Delete a plan credential |

If the daemon has no OpenCode provider service configured, these routes return
HTTP `503` (`opencode providers are not configured`); clients treat `404` and
`503` as unavailable, while rendering other failures as errors. Successful
providers are registered in the gateway provider registry under the
`opencode:<package-id>` owner.

### 5.4 Login, inspection, and revocation

OAuth login is integrated into the existing gateway-auth CLI and desktop UI:

```text
crabbro gateway auth login <provider-or-plan> [--method oauth] [--plan <plan-id>] [--no-browser] [--pretty]
crabbro gateway auth status [--pretty]
crabbro gateway auth logout <plan-id>
```

- When the target matches an installed trusted OpenCode provider (by package ID,
  provider ID, or package name), `gateway auth login` runs that provider's OAuth
  flow instead of the Go-managed API-key login. Supplying `--method api-key` is
  rejected for OpenCode providers; omit `--method` or pass `--method oauth`.
- Without `--no-browser`, the CLI prints/opens the authorization URL and
  supports browser callback flows; `--no-browser` selects a code/paste-URL flow
  and prompts for the redirected URL or authorization code. Each login session
  runs in a dedicated ephemeral Bun subprocess; a failed or canceled completion,
  explicit cancel, or context cancellation/timeout kills that subprocess and
  closes any loopback callback listener at the OS level.
- `--plan` names the gateway plan/credential slot for the login (a generated
  plan ID is used when omitted by the service). Credentials are stored in
  `~/.crabbro/secrets/opencode-<provider>-<plan>-<8-hex-sha256>`. On successful
  completion the daemon provisions (or updates) the gateway plan
  `~/.crabbro/gateway/plans/<plan-id>.yaml` with the provider ID, credential
  reference, and eligible/discovered models, then reloads the gateway and
  records `planProvisioned` in the completion response.
- `crabbro gateway auth status` combines gateway plan status with signed-in
  OpenCode accounts. `crabbro opencode accounts` lists OpenCode accounts
  directly from those gateway plans and the secret store's non-secret account
  summary.
- **Revoking credentials:** `crabbro gateway auth logout <plan-id>` finds the
  matching OpenCode account by plan ID, deletes its credential file from
  `~/.crabbro/secrets/`, invalidates eligibility caches, unbinds/invalidates the
  host account handles, and reloads the gateway. `crabbro opencode uninstall <id>`
  removes the package and unregisters its provider but **does not delete stored
  credential files** (or its gateway plan); run `gateway auth logout <plan-id>`
  first to revoke access, or remove the corresponding file under
  `~/.crabbro/secrets/`. The same caution applies to native plugin `uninstall`:
  instance credential references in the shared secret store are not
  automatically deleted.
- **Desktop UI:** the unified **Settings -> Plugins** page (also reachable with
  `--open-view settings/plugins`) lists native and OpenCode-compatible entries
  with an interface filter. It supports installing OpenCode-compatible sources
  after confirming the trust/access disclosure, inspecting metadata, enabling or
  disabling, uninstalling, starting/completing/canceling OAuth login, logging
  out an account, refreshing live models, and viewing account status.

## 6. Trust boundary and data handed to plugins

### 6.1 OpenCode-compatible packages

An explicitly trusted OpenCode provider package is a full Bun subprocess and is
expected to own its provider's network/auth behavior. Crabbro passes:

- the package's non-secret `options` and discovered provider configuration;
- for gateway traffic routed to that provider: the target URL, HTTP method,
  request headers (with `authorization`, `proxy-authorization`, `host`,
  `content-length`, `connection`, `transfer-encoding`, and `x-crabbro-*` removed
  before handing off), and request body;
- the account-scoped OAuth/API credential it manages, retrieved only through an
  authenticated private callback using an opaque account handle bound to that
  package, provider, plan, and credential reference;
- calls for login start/complete, model filtering, and usage probing, so those
  hooks can call the provider's endpoints.

Crabbro does **not** pass:

- other providers' credentials or other plan credentials;
- the gateway control/API bearer token or daemon admin secrets;
- the operator's general environment variables (the host environment is
  rebuilt with only `PATH`, isolated `HOME`/`XDG_*`, `TMPDIR`, `TERM=dumb`, and
  HTTP proxy variables; secrets are never placed in argv or `process.env`);
- raw credentials in HTTP control responses, provider records, account
  summaries, or logs. Host process stdout/stderr logging is suppressed, error
  messages are scrubbed against credential values and token-like patterns, and
  gateway responses/labels pass through scrubbing.

However, this is **not** an OS sandbox. The subprocess runs as the same OS user
with a full Bun runtime: a malicious package can still read files accessible to
that user, make arbitrary network requests, and retain or exfiltrate anything
it receives. Crabbro's scoping and scrubbing prevent accidental propagation of
unrelated secrets through its own channels; they do not contain hostile code.
Never put unrelated credentials, API keys, gateway admin tokens, or environment
secrets into plugin `options`, config, headers, or the operator environment
expecting Crabbro to hide them from a trusted plugin. Install only code you
would run yourself, and review the package source before passing `--trust`.

### 6.2 Native plugins

The native host passes the instance's non-secret config and payload/request data
on each call. Instance credential values are included only when the package
declared `secrets:read`; the daemon scrubs those values from returned actions
and outputs whether or not they were handed over. `fs:data` is confined to the
plugin data directory; the broker currently rejects `history:*` and `net.fetch`.
Install commands run with a minimal scrubbed environment and isolated
HOME/cache, disable lifecycle scripts, reject symlinks, and reject native addons
unless explicitly granted.

This is a JavaScript sandbox and process-supervision boundary, not a kernel or
VM security boundary. The Bun host and plugin workers run as the same OS user as
Crabbro; a sufficiently crafted plugin or native addon may still affect or read
what that user can access. See section 9 for the concrete mechanisms and limits.

## 7. Consumer Google/Gemini activity and account risk

Packages such as `opencode-gemini-app` use a consumer Google/Gemini web/app
session through an unofficial third-party provider plugin. Before trusting or
using one:

- **Activity and history:** Prompts, context, and responses sent through a
  consumer Google/Gemini session may be stored in the user's Google/Gemini
  activity or chat history, depending on the account's Google settings. Treat
  that traffic as visible to the consumer account's history/activity controls.
- **Terms, rate limits, and enforcement:** Consumer Google accounts are subject
  to Google's consumer terms, quota/rate limits, abuse detection, and account
  enforcement. Automated/plugin traffic can trigger limits or account actions;
  Crabbro makes no guarantee of compatibility, longevity, or ToS compliance.
- **Unofficial dependency:** The package is third-party code, not maintained or
  endorsed by Crabbro or Google. Provider endpoints, auth flows, or model names
  may change or break without notice.
- Review the package and decide whether its risk is acceptable for the data you
  will send. Do not route sensitive prompts through a consumer web/app OAuth
  provider if you are not comfortable with that account's activity retention and
  terms.

## 8. Gateway integration summary

Enabled trusted OpenCode packages register provider modules with:

- provider ID, display name, base URL, model defaults/capabilities, and auth
  method list derived from the package's inspected config;
- a transport that streams requests through the package's loader fetch, with
  the gateway not injecting its own auth header because the plugin owns
  provider auth headers;
- optional account-eligible model filtering and quota usage probes;
- credential scrubbing derived from the stored OAuth/API credential values.

On login completion the daemon provisions or updates the gateway plan YAML for
the chosen plan ID (`provider`, `credential` reference, `models`) through the
normal draft/validate/commit lifecycle and reloads the gateway. `opencode`
commands that change packages or auth also notify the provider registry so the
gateway snapshot stays in sync.

Native plugins keep their own provider declaration path through
`crabbro.providers` and the existing `/v1/plugins` lifecycle.

## 9. Isolation, resource limits, and what is not a security boundary

### 9.1 Native plugin host

- The daemon supervises one lazy Bun host process; it starts on first use and
  exits after its idle grace period (30 s default; idle workers are also dropped
  after 30 s).
- Each active plugin runs in its own Bun `Worker` by default, or in a child
  process when `isolation: process` or `native` is used. The host speaks
  length-prefixed JSON frames over a private Unix socket in a mode-`0700`
  temporary directory, authenticated with a random token on the `hello` frame.
- A sandbox preload is installed before the plugin entry loads. On Bun 1.5 it
  combines first-registered loader hooks, static import scanning/rewriting of
  dynamic `import()`/`require()`, a module-specifier allowlist (no Node
  `fs`/`net`/`http`/`tls`/`child_process`/`worker_threads`/`vm` etc.), realm
  lockdown, removal of `Bun`/`Worker`/`fetch`/`WebSocket`/`eval`/`Function`
  constructors and global access, and locked process methods. Broker calls are
  additionally rechecked in Go against the package's declared permissions.
- Per-plugin heap/Memory accounting defaults to `64 MB` (`HeapMB`, overridable
  by manager configuration), checked on a 25 ms timer; exceeding it terminates
  that worker/process. The host is also restarted when its RSS exceeds a
  512 MB backstop or heartbeats are missed. Hook/call deadlines default to
  500 ms and terminate an overrunning worker (`fail-open` skips it;
  `fail-closed` returns an error/403 per the plugin call path).
- These limits stop runaway loops, crashes, and memory blow-ups and keep
  unrelated plugins and the Go proxy alive. They are **not** a kernel/VM
  security boundary: the host and workers share the operator's OS user and
  filesystem permissions, and a deliberately crafted escape or native addon is
  not contained by this design.

### 9.2 OpenCode provider host

- The provider manager starts a separate Bun subprocess only when provider
  inspection/auth/models/usage/transport needs it, with isolated temporary
  `HOME`, XDG directories, cache, and TMPDIR, and no inherited secrets in the
  environment. Each OAuth login session uses its own ephemeral Bun subprocess
  that is killed on completion, cancellation, or the 10-minute session TTL.
- Host and callback Unix sockets are mode `0600`, live in a private temporary
  directory, and require per-process random bearer tokens. Credential reads and
  writes go through the Go callback broker bound to an opaque account handle;
  credentials are not passed in argv, environment, or written by the host
  script.
- This bounds accidental environment leakage and keeps credentials out of API
  payloads and error strings, but the provider process is still a normal
  same-user Bun process. It can make arbitrary outbound requests and access
  files readable by the OS user. There is no container, seccomp, user-namespace,
  or filesystem jail around it.

### 9.3 Sandbox and runtime caveats

- Native plugin sandboxing reduces the available Node/Bun surface and blocks
  known escape patterns, but Node/Bun worker threads and same-process realms are
  not OS process boundaries. `isolation: process` changes crash/kill containment
  and still runs as the same user.
- OpenCode-compatible packages are trusted extension code: the explicit
  `--trust` gate is the primary control, not runtime containment.
- Neither interface auto-updates plugins or the Bun runtime. Reinstall/review
  explicitly. Do not rely on a plugin continuing to work against future Bun or
  provider API changes.

## 10. Tested boundaries and honest limitations

### What has been verified in this repository

- **Go unit/integration tests, including race-detector runs for affected
  packages** cover manifest validation, lockfile requirements, `--ignore-scripts`
  installs, symlink/native-addon rejection, atomic staged swaps and rollback
  reconciliation, provider declarations, CLI flags/error envelopes, and
  control-API behavior.
- **No-Node/no-npm PATH execution with a private Bun** is exercised by tests
  that remove `node`, `npm`, and `bun` from `PATH` and point `CRABBRO_BUN` at a
  real Bun binary (`isolateBunEnv`, `TestHostRunsWithoutNodeOrNpmInPath`) for
  both `worker` and `process` isolation.
- **Native plugin host sandbox tests** cover known import/global escape
  attempts, prototype-tampering resistance, timeout termination, memory-limit
  termination, concurrent calls, crash replacement, and missing
  Node/npm/`PATH` behavior.
- **OpenCode provider tests** cover explicit-trust rejection, local
  directory/tarball/npm installs, unsafe tarball member rejection, credential
  reference validation and scrubbing, OAuth auto/code/cancel/logout flows,
  multi-plan credential isolation, model filtering and quota errors, streaming
  transport and cancellation, host restart, CLI flag parsing, and gateway-auth
  integration.
- **Offline container acceptance check** (opt-in, not wired into `go test` or
  CI) for the pinned `opencode-gemini-app@0.1.33` tarball: a host-side read-only
  audit verifies size/hash/SRI/count/member safety and absence of scripts or
  native addons; then a `docker run --network none` container with read-only
  root, dropped capabilities, `no-new-privileges`, an ephemeral HOME/state, no
  non-loopback interfaces, and a private Bun (no system Node/npm reachable on
  `PATH`) exercises install with `--trust`, list/inspect discovery, provider
  and gateway registration, and OAuth start/complete/cancel mechanics without a
  live login.

### What is not guaranteed or tested

- **No automatic background updates** for the Bun runtime or plugins. An
  upgraded runtime/plugin is an explicit action.
- **No strong isolation or untrusted-code sandbox** for OpenCode-compatible
  packages (same-user Bun subprocess) or for native plugins against a hostile
  package targeting the JS host; native addons/process isolation remain same
  user.
- **No full OpenCode ecosystem compatibility.** Only the supported OpenCode v1
  provider/auth interface subset is implemented; arbitrary OpenCode plugins that
  use other hooks, UI integration, or upstream-internal APIs are not supported.
- **No live consumer Google/Gemini account guarantee.** The offline check does
  not perform a live OAuth login or live Gemini request; it verifies mechanics,
  registration, and discovery only. It does not guarantee account longevity,
  ToS compliance, rate-limit behavior, model availability, or continued
  compatibility with Google's consumer endpoints.
- **No blanket audit of third-party packages.** Only the pinned tarball used by
  the offline check was audited. Any other package must be reviewed by the
  operator before `--trust`.

## 11. Lifecycle and observability

- Installing, enabling, disabling, and uninstalling through the daemon updates
  the provider registry and notifies gateway config reload. In-flight exchanges
  keep their starting snapshot.
- Native plugin traces use the rule trace shape with `ruleId` of
  `plugin:<package>` and phases `request`, `response`, `frame`, or `command`.
- Credential values are scrubbed from returned native plugin actions/outputs,
  OpenCode host errors and quota labels, and all control-API DTOs. Provider
  records, account summaries, and model catalogs expose references and metadata
  only.
- There is no automatic credential deletion on uninstall; use
  `gateway auth logout <plan-id>` (OpenCode) or delete the relevant file in
  `~/.crabbro/secrets/` to revoke stored access.
