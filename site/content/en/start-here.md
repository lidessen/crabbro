# Quick Start

Crabbro runs a local HTTP proxy with HTTPS interception and programmable rules alongside a multi-protocol LLM and Decision gateway. The CLI and native desktop app share the daemon's control API.

## Install

From a checkout with Go 1.27.3 or newer, run:

```sh
./scripts/install.sh
crabbro daemon start
```

On macOS the installer builds Crabbro.app and links the CLI; on Linux it installs the CLI. Installer options include `--app-dir ~/Applications`, `--prefix ~/.local/bin`, `--no-cli-link`, `--no-restart`, `--dry-run`, and `--uninstall`.

> [!NOTE] Safe by default
> The installer does not trust the MITM CA or change the system proxy.

Alternatively, install the binaries on your PATH:

```sh
go install github.com/lidessen/crabbro/cmd/crabbro@latest
go install github.com/lidessen/crabbro/cmd/crabbrod@latest
```

## Five-step workflow

1. Start recording with `crabbro record start --name login-hunt`. Point the client at `http://localhost:23880` and reproduce the request.
2. Search and inspect with `crabbro requests search --method POST --path /v1/login` and `crabbro requests show req_1 --include body,headers,rule-trace`.
3. Scaffold a rule with `crabbro rules from req_1 --action mock --name mock-login`.
4. Review the resulting [YAML rule](../../../docs/design/rules.md); `rules from` creates and enables it.
5. Replay and check with `crabbro verify replay req_1 --expect-status 200 --expect-body-contains ok`. Stop the session with `crabbro record stop`.

For HTTPS interception, see [HTTPS and MITM](https-and-mitm.md). JSON is the default CLI output.

## Plugins and providers

Crabbro has two extension interfaces. **Native plugins** are packages with a
`crabbro` manifest that run on Crabbro's Bun plugin host and can add proxy
hooks, middleware, `uses` capabilities, tools, and provider declarations.
**OpenCode-compatible provider packages** are explicitly trusted OpenCode v1
provider/auth modules (such as `opencode-gemini-app`) that provide gateway
transport, OAuth login, model discovery/filtering, and quota usage hooks.

Neither requires system Node.js or npm. Crabbro manages a private,
checksum-verified Bun runtime under `~/.crabbro/runtime/bun` (override with
`CRABBRO_BUN_DIR` or `CRABBRO_BUN`), pinned to Bun `1.5.0`, with no automatic
background updates. Both native plugins and OpenCode provider packages use this
same managed runtime through `bunruntime.Ensure` and honor the same overrides.

```sh
# Native plugins (default format for install; private runtime, lockfile required, no lifecycle scripts)
crabbro plugin install ./my-plugin [--enable=true]
crabbro plugin list
crabbro plugin inspect my-plugin

# OpenCode-compatible provider packages (explicit trust required)
crabbro plugin install opencode-gemini-app --format opencode --trust
crabbro plugin list --format opencode
crabbro gateway auth login gemini-app --plan gemini-plan
crabbro gateway auth status

# Revoke access before uninstalling (uninstall does not delete stored credentials)
crabbro gateway auth logout gemini-plan
crabbro plugin uninstall gemini-app
```

Native plugins store state in `~/.crabbro/plugins/` (with private
`bun-cache/` and `bun-home/`); OpenCode provider packages use
`~/.crabbro/opencode-providers/` (`trusted.json`, immutable
`packages/<id>-rev-<12-hex>/` revisions); credentials live in
`~/.crabbro/secrets/` (`opencode-<provider>-<plan>-<8-hex-sha256>` for OpenCode
accounts). The desktop UI exposes the same unified list and login/manage actions
under **Settings -> Plugins**.

Trust is explicit: an OpenCode provider package can own provider traffic and
OAuth credentials, is passed only its own account-scoped credential and routed
requests, and runs as an ordinary same-user Bun subprocess rather than an OS
sandbox. Do not put other providers' API keys, gateway admin secrets, or
unrelated environment secrets into plugin options/config/headers, and do not
install packages you would not run yourself. Consumer Google/Gemini web/app
providers such as `opencode-gemini-app` are unofficial third-party plugins:
prompts and responses may appear in the account's Google/Gemini activity or chat
history depending on account settings, and are subject to consumer Google terms,
rate limits, enforcement, and account risk. See
[plugins design](../../../docs/design/plugins.md) for full commands, storage,
isolation limits, and tested/untested boundaries.

## Desktop app

The desktop app provides Requests, Rules, Gateway, Offload, Daemon, and Settings pages. It can inspect captured traffic, edit rules, manage gateway settings, and control recording and MITM. `cmd/crabbro-web`
embeds the `web/` meowtail Web UI with MyGo and attaches to the same `/v1`
Unix socket with TCP fallback. It accepts `--uds-path`, `--tcp-addr`, and
`--api-token-file` (or `CRABBRO_API_TOKEN`); plaintext `--api-token` is
rejected. `--generate-ts` writes TypeScript bindings and exits. See the [control API and UI design](../../../docs/design/ui-api.md).
