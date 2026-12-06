# Quick Start

Crabbro runs a local HTTP proxy with HTTPS interception and programmable rules alongside a multi-protocol LLM and Decision gateway. The CLI and native desktop app share the daemon's control API.

## Install

From a checkout with Go 1.27.3 or newer, run:

```sh
./scripts/install.sh
crabbro daemon start
```

On macOS the installer builds Crabbro.app and links the CLI; on Linux it installs the CLI. It does not trust the MITM CA or change the system proxy. Installer options include `--app-dir ~/Applications`, `--prefix ~/.local/bin`, `--no-cli-link`, `--no-restart`, `--dry-run`, and `--uninstall`.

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

## Desktop app

The native app provides Requests, Rules, Gateway, Trajectory, and Daemon pages. It can inspect captured traffic, edit rules, manage gateway settings, and control recording and MITM. `cmd/crabbro-ui` is the immediate-mode desktop app. `cmd/crabbro-web`
embeds the `web/` meowtail Web UI with MyGo and attaches to the same `/v1`
Unix socket with TCP fallback. It accepts `--uds-path`, `--tcp-addr`, and
`--api-token`; `--generate-ts` writes TypeScript bindings and exits. See the [control API and UI design](../../../docs/design/ui-api.md).
