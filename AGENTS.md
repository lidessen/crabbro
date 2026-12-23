# Crabbro Development Entry Point

Start with [README.md](README.md) for CLI/gateway usage and [PROJECT-MAP.md](PROJECT-MAP.md) for strategic architecture and health. `CLAUDE.md` delegates here via `@AGENTS.md`.

## Architecture & Invariants

- **Two peer data planes**: `internal/proxy` (`:23880`, forward HTTP/MITM/WS + YAML rule pipelines) and `internal/gateway` (`:23881`, 6 wire codecs + Fast/IR paths + `Quality x Cache x Quota` router) share core components (`internal/secret`, `ExchangeSink`, `usage.db`, `internal/decision`, atomic config lifecycle) without mixing proxy response rewrites into gateway SSE streams.
- **Zero-leak secrets**: Secrets live mode `0600` in `~/.crabbro/secrets/` (`internal/secret`) and are scrubbed from headers, bodies, SSE events, history, and query parameters. Never write plaintext credentials into YAML files, logs, tests, or Workcells records.
- **External agent config boundary**: `crabbrod` never silently or automatically mutates external agent config files such as `~/.claude/settings.json` or `~/.codex/config.toml`. Explicit user-invoked integration setup via `crabbro gateway offload setup-claude` or the desktop UI may make idempotent updates to `~/.claude/settings.json` through `internal/claudecfg`.
- **UI clients**: `cmd/crabbro-ui` is the immediate-mode desktop fallback; the default desktop host `cmd/crabbro-web` embeds the `web/` meowtail Web UI with MyGo. Both use the same `/v1` Unix socket / TCP fallback. The Web app supports `--uds-path`, `--tcp-addr`, `--api-token`, `--open-view`, and `--generate-ts` (write bindings and exit).
- **Client packages stay UI-free**: `pkg/api` and `pkg/client` hold `/v1` wire types and control-socket transport only; neither may import a UI toolkit.
- **Per-file config isolation**: Rules, scope lists, `--gateway-plan`, and `--gateway-route` use `draft`/`validate`/`commit`/`discard` atomic swaps with Draft 2020-12 JSON schemas in `schemas/`.

## Common Commands

```sh
go vet ./...
go test ./...
./scripts/dev-desktop.sh
# Native fallback:
./scripts/dev-desktop.sh --native-ui
./scripts/install.sh
```

Go version is `1.27.3` (`go.mod`). Note `scripts/install.sh` updates `/Applications/Crabbro.app` (unless `--app-dir` is given) and `~/.local/bin/crabbro`; use `--dry-run` when verifying packaging without installing globally.

## Fast Iteration vs Pre-Commit Verification

- **Fast iteration / debugging**: Prefer targeted tests without `-race`, e.g. `go test -run <Test> ./internal/<pkg>`.
- **Pre-commit verification**: Run `go vet ./...` and `go test -race` on affected packages once right before the final commit.

## Conventions

- **English only**: Keep all repository prose, documentation, `AGENTS.md`, `PROJECT-MAP.md`, comments, UI text, tests, and commit messages in English.
- **Git hygiene**: Keep linear history on `main` (rebase / fast-forward); clean up temporary worktrees and merged branches; never commit local debug logs or machine-local home paths.
- **Verification discipline**: Separate static checks (`go vet`), unit/integration tests (`go test`), installed-app checks, and live proxy/gateway runs; report unverified paths honestly.
- **Cross-session collaboration**: For multi-session or cross-project work, record Tasks and immutable Handoffs in `~/.workcells` (`task/local` record mode, without `task start`), and archive completed task records in `~/.workcells/workspace/`.
