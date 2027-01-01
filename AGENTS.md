# Crabbro Development Entry Point

Start with [README.md](README.md) for CLI/gateway usage and [PROJECT-MAP.md](PROJECT-MAP.md) for strategic architecture and health. `CLAUDE.md` delegates here via `@AGENTS.md`.

## Architecture & Invariants

- **Two peer data planes**: `internal/proxy` (`:23880`, forward HTTP/MITM/WS + YAML rule pipelines) and `internal/gateway` (`:23881`, 6 wire codecs + Fast/IR paths + `Quality x Cache x Quota` router) share core components (`internal/secret`, `ExchangeSink`, `usage.db`, `internal/decision`, atomic config lifecycle) without mixing proxy response rewrites into gateway SSE streams.
- **Zero-leak secrets**: Secrets live mode `0600` in `~/.crabbro/secrets/` (`internal/secret`) and are scrubbed from headers, bodies, SSE events, history, and query parameters. Never write plaintext credentials into YAML files, logs, tests, or Workcells records.
- **External agent config boundary**: `crabbrod` never silently or automatically mutates external agent config files such as `~/.claude/settings.json` or `~/.codex/config.toml`. Explicit user-invoked integration setup via `crabbro gateway offload setup-claude` or the desktop UI may make idempotent updates to `~/.claude/settings.json` through `internal/claudecfg`.
- **UI clients**: `cmd/crabbro-web` is the MyGo desktop host embedding the `web/` meowtail Web UI over the `/v1` Unix socket / TCP fallback. It supports `--uds-path`, `--tcp-addr`, `--api-token-file`, `--open-view`, and `--generate-ts` (write bindings and exit); plaintext `--api-token` is rejected and tokens come from `CRABBRO_API_TOKEN` or `api.token`.
- **Client packages stay UI-free**: `pkg/api` and `pkg/client` hold `/v1` wire types and control-socket transport only; neither may import a UI toolkit.
- **Per-file config isolation**: Rules, scope lists, `--gateway-plan`, and `--gateway-route` use `draft`/`validate`/`commit`/`discard` atomic swaps with Draft 2020-12 JSON schemas in `schemas/`.

## Common Commands

```sh
go vet ./...
go test ./...
./scripts/dev-desktop.sh
./scripts/install.sh
```

Go version is `1.27.3` (`go.mod`). On macOS, **always prefer full app-bundle reinstalls via `./scripts/install.sh`** (updates `/Applications/Crabbro.app` atomically with codesigning, CLI symlinks in `~/.local/bin/`, and component restarts)—never overwrite individual binaries such as `Crabbro.app/Contents/MacOS/crabbrod` in place. Use `--dry-run` when verifying packaging without installing globally.

## Testing & Verification

Follow `/Users/lidessen/workspaces/standards/testing.md` as the single source of truth (Three-Pillar Orthogonal Verification: thin deterministic floor + expanded cross-family multi-model semantic review + real-surface verification; no coverage targets).

- **Banned patterns**: private-function mirror tests, change-detector tests, mock call-order assertions, and non-contractual UI copy/grammar/CSS/DOM scraping (e.g. `web/tests` prose assertions). Prune dead or low-signal tests in place when touching modules.
- **T0 (iterate)**: local compile plus the narrowest targeted test, e.g. `go test -run <Test> ./internal/<pkg>`.
- **T1 (pre-commit)**: run `go vet ./...` and only affected packages, e.g. `go test ./internal/<changed>/...`. Add `-race` only on touched concurrent/stateful paths (including upstream callers). Respect the Go test cache: no habitual `-count=1` except when debugging flakiness or external-binary/socket cache blind spots. Pure non-executable docs/comments need zero code tests.
- **T2/T3**: reuse valid same-tree T1 receipts without rerunning unchanged green suites.
- **T4 (CI/release/shared-core changes)**: run full `go test ./...` plus real-surface/installed-app checks.

## Conventions

- **English only**: Keep all repository prose, documentation, `AGENTS.md`, `PROJECT-MAP.md`, comments, UI text, tests, and commit messages in English.
- **Git hygiene**: Keep linear history on `main` (rebase / fast-forward); clean up temporary worktrees and merged branches; never commit local debug logs or machine-local home paths.
- **Verification discipline**: Separate static checks (`go vet`), unit/integration tests (`go test`), installed-app checks, and live proxy/gateway runs; report unverified paths honestly.
- **Cross-session collaboration**: For multi-session or cross-project work, record Tasks and immutable Handoffs in `~/.workcells` (`task/local` record mode, without `task start`), and archive completed task records in `~/.workcells/workspace/`.
