# Crabbro Project Map

- Status: current
- Last verified: `da1d2c0` / 2026-12-06
- Maintainer: crabbro
- Strategic health: Watch — forward HTTP/MITM proxy, YAML pipelines, MyGo desktop UI, and multi-protocol LLM/Decision gateway are implemented; browser-extension attribution and >256 KiB response rewrites remain out of tree.
- Purpose: Help technical decision-makers judge architectural integrity and project health; no daily todo lists or unverified claims.

> Detailed contracts live in [README.md](README.md) and [docs/design/](docs/design/gateway.md).

## 1. Strategic Goals

- Problem: Agents and developers need an inspectable, programmable local HTTP proxy and unified multi-provider LLM/Decision gateway without silent or automatic mutation of third-party CLI configurations.
- Target state: One cohesive local daemon (`crabbrod`) serving a CLI (`crabbro`) and native desktop UI (`crabbro-ui`), cleanly separating forward proxy capture/rules (`:23880`) from the LLM & Decision gateway (`:23881`) over shared core infrastructure.
- Non-goals: OAuth/cookie scraping for consumer web subscriptions, silent or automatic external config edits, non-text media modalities, or running forward-proxy rewrite rules over gateway SSE streams. Explicit user-invoked setup via `crabbro gateway offload setup-claude` or the desktop UI may idempotently update `~/.claude/settings.json` through `internal/claudecfg`.
- Success criteria: Captured flows and gateway attempts are deterministically inspectable, replayable, secret-scrubbed, and explainable (`crabbro gateway preview`, `verify replay`).

## 2. Architecture

```text
CLI / Native desktop (cmd/crabbro-ui) / Web UI (cmd/crabbro-web + web/)
                 ↕  /v1 control API (Unix socket 0600 / loopback TCP)
                       crabbrod (cmd/crabbrod)
   ┌──────────────────────────┴──────────────────────────┐
Forward Proxy (:23880)                     LLM & Decision Gateway (:23881)
HTTP / CONNECT / MITM / WS                6 codecs + Fast/IR paths + Router
YAML pipelines + Goja fallback            SSE pre-commit peek + failover
   └──────────────────────────┬──────────────────────────┘
                        Shared Core Layer
internal/secret | ExchangeSink (ring/history.db) | usage.db | internal/decision | config staging
```

| Part | Responsibility | Boundary / Non-responsibility | Key Entry | Status |
| --- | --- | --- | --- | --- |
| Daemon & Control API | Host proxy, gateway, sessions, MITM, `/v1` API & SSE events | `crabbrod` never silently or automatically mutates external agent configs; explicit client setup may update Claude Code settings | `cmd/crabbrod`, `internal/api` | Available |
| Forward Proxy & Rules | HTTP/HTTPS MITM, WebSocket frames, YAML `uses` pipelines + Goja fallback | Bodies >256 KiB forwarded unchanged; no WS over HTTP/2 | `internal/proxy`, `internal/rule` | Available |
| LLM & Decision Gateway | `openai-chat`, `openai-responses`, `anthropic`, `gemini`, `typesafe-jev`, `openai-decisions`; `Quality x Cache x Quota` routing; `usage.db` | No audio/image/embedding modalities; no USD billing claims | `internal/gateway`, `docs/design/gateway.md` | Available |
| Node Plugin Host | Lazy Node host with per-plugin `worker_threads` for npm rule plugins | Not an OS sandbox; `crabbro.*` builtins reserved | `internal/plugin`, `cmd/crabbro-plugin-host`, `sdk/plugin` | Available |
| Clients and documentation site | CLI; immediate-mode desktop app with Requests, Rules, Gateway, Trajectory, and Daemon pages; MyGo-embedded meowtail Web UI; crabbro.dev documentation site | UI clients use the same `/v1` Unix socket / TCP fallback; neither `pkg/api` nor `pkg/client` imports a UI toolkit | `cmd/crabbro`, `cmd/crabbro-ui`, `cmd/crabbro-web`, `web/`, `site/` | Available |

## 3. Primary Work

- Maintain and harden the shared core + peer proxy/gateway data planes in `crabbrod`.
- Provide agent-first JSON CLI ergonomics (`requests`, `find`, `rules from/draft/test`, `verify replay`, `gateway status/preview/usage`, `config draft/validate/commit`).
- Keep the MyGo native desktop UI aligned with the `/v1` snapshot-then-follow contract.

## 4. Work Methods

- Contracts: Designs live in `docs/design/` ([gateway.md](docs/design/gateway.md), [rules.md](docs/design/rules.md), [plugins.md](docs/design/plugins.md), [ui-api.md](docs/design/ui-api.md), [inspect.md](docs/design/inspect.md)); schemas live in `schemas/`.
- Verification: `go vet ./...` and `go test ./...` (`go 1.27.3`), rule fixture checks, and local `scripts/install.sh` bundle verification.
- Language & Git conventions: Strictly English across all repository files, code, docs, UI copy, and commits; maintain `AGENTS.md` + `CLAUDE.md` (`@AGENTS.md`) + `PROJECT-MAP.md` triad; linear `main` history; cross-session tasks recorded in `~/.workcells` (`task/local`) without secrets.

## 5. Core Mechanisms & Commands

- **Zero-leak secrets**: Mode-`0600` credentials in `~/.crabbro/secrets/` are referenced by name in YAML plans/routes and scrubbed before capture or logging.
- **Safe config staging**: Rules, scope, `--gateway-plan`, and `--gateway-route` use atomic per-file `draft/validate/commit/discard`, keeping last-known-good state on broken edits.
- **Two stores**: Exchange captures persist to `~/.crabbro/history.db` (7-day / 10,000-row retention); gateway quota rolling windows persist separately in `~/.crabbro/gateway/usage.db` (non-pruned).

| Command | Purpose | Status | Reference |
| --- | --- | --- | --- |
| `crabbro daemon start/stop`, `status`, `doctor` | Daemon lifecycle and environment checks | Available | [README.md](README.md#cli-reference) |
| `crabbro record`, `requests`, `find`, `verify replay` | Traffic capture, natural-language query, and replay verification | Available | [README.md](README.md#agent-workflow) |
| `crabbro rules`, `config`, `mitm` | Declarative YAML rules, atomic config commits, MITM CA | Available | [docs/design/rules.md](docs/design/rules.md) |
| `crabbro gateway`, `secrets` | Multi-protocol LLM/Decision gateway routing, quotas, secrets | Available | [docs/design/gateway.md](docs/design/gateway.md) |
| `scripts/install.sh` | Build CLI, daemon, and `Crabbro.app` (macOS) / CLI (Linux) | Available | [scripts/install.sh](scripts/install.sh) |

## 6. Changes, Risks & Health

- Phase 1 adds authoritative local endpoint discovery via `GET /v1/status`, the `daemon start` bound snapshot, and `gateway client-env`, with explicit `--uds-path` isolation; related code is split across `internal/api`, `cmd/crabbro`, `internal/gateway/router`, and `internal/gateway/executor`.

- Recent changes: Added Plan-level transforms and `bodyRewrites` (`654f05e`), inline Plan `offload` rules with `fail-closed` default and managed `RuleStore` sync (`532f1c7`, `51ebd4e`), read-only UI summaries and Claude Code proxy install/update/uninstall (`7e401c3`), OAuth header/beta sanitization on offload (`9c6af01`), and shared `inproc.PipeResponse` wiring (`efea4e4`).
- Drift risk: Adding proxy rewrite features to gateway streams or bypassing atomic config validation would collapse the clean two-plane architecture.
- Known gaps: Browser-extension tab/initiator attribution beyond headers; >256 KiB response body rewrites; live trust-store detection; WebSocket over HTTP/2.
- Verdict: **Watch**. Core architecture is cohesive after the gateway refactoring; keep `inspect.md` scope boundaries and zero-leak invariants tight.

## 7. Further Reading

- Overview & CLI: [README.md](README.md)
- Subsystems: [docs/design/gateway.md](docs/design/gateway.md), [docs/design/rules.md](docs/design/rules.md), [docs/design/plugins.md](docs/design/plugins.md), [docs/design/ui-api.md](docs/design/ui-api.md), [docs/design/inspect.md](docs/design/inspect.md)
- Phase 1 implemented (`GET /v1/status` and `gateway client-env`): [Local endpoint discovery and Portless integration](docs/design/local-endpoints.md); later phases remain proposals.
