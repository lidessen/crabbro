# CLI Reference

JSON is the default output. Global options before the command include `--uds-path`, `--tcp-addr`, and `--api-token-file` (or `CRABBRO_API_TOKEN`); plaintext `--api-token` on argv is rejected. See the [README](../../../README.md#cli-reference) for the full reference.

| Command | Purpose |
| --- | --- |
| `crabbro daemon start` / `daemon stop` | Start or stop the daemon. |
| `crabbro record start` / `record stop` / `record status` | Manage recording sessions. |
| `crabbro requests list` / `requests search` / `requests show ID` | Find and inspect captured exchanges. |
| `crabbro find "QUERY"` | Search with a configured decision route. |
| `crabbro rules list` / `rules create` / `rules test` | Manage and test YAML rules. |
| `crabbro rules from ID` / `rules draft "TEXT"` | Scaffold a rule from a capture or decision route. |
| `crabbro verify replay ID` | Replay a captured request and check expectations. |
| `crabbro mitm enable` / `disable` / `status` / `cert` / `install-ca` / `uninstall-ca` / `setup-claude` | Manage HTTPS interception, CA, and Claude Code setup. |
| `crabbro mitm allow` / `deny` | List, add, or remove domain patterns. |
| `crabbro gateway start` / `stop` / `status` / `reload` | Manage gateway lifecycle and configuration. |
| `crabbro gateway plans` / `auth` / `routes` / `quotas` / `usage` | Inspect plans, authentication, routing, quotas, and usage. |
| `crabbro gateway why` / `cooldown-clear` / `preview` | Explain routing, clear cooldowns, or preview selection. |
| `crabbro gateway client-env <claude\|codex>` | Print client environment configuration. |
| `crabbro gateway offload status [--pretty]` / `setup-claude` / `enable [rule-id]` / `disable [rule-id]` | Inspect and manage offload setup and rules. |
| `crabbro config status` / `config draft` / `config validate` / `config commit` / `config discard` | Stage and atomically commit configuration. |
| `crabbro secrets list` / `secrets set` / `secrets delete` | Manage stored credentials. |
| `crabbro plugin list\|inspect\|install\|enable\|disable\|uninstall\|tools\|invoke\|instance\|host` | Manage native and OpenCode-compatible plugins on the Bun host. Uses `--format native\|opencode` (`list` also accepts `all`, default: `all`; `install` defaults to `native`, OpenCode-compatible install uses `--format opencode --trust`; by-ID commands auto-match; `--pretty` uses the `Format:` header). Native `install` requires `bun.lock`, `bun.lockb`, or `package-lock.json`; plugins use the private managed Bun runtime. |
| `crabbro opencode install <source> --trust` / `list` / `inspect` / `enable` / `disable` / `uninstall` / `models` / `accounts` | Manage explicitly trusted OpenCode-compatible provider packages (including `models` and `accounts`). `--trust` is required; sources may be a directory, `.tgz` tarball, or npm specifier. |
| `crabbro gateway auth login\|status\|logout` | Authenticate gateway plans or installed trusted OpenCode providers (`--method oauth`, `--plan`, `--no-browser`); `logout <plan-id>` deletes the stored credential. |
| `crabbro status` / `crabbro doctor` | Check daemon status and setup. |
| `crabbro listen` / `crabbro history status` / `crabbro history prune` | Follow events and manage stored history. |

Plugins and OpenCode provider packages do not require system Node.js or npm.
Both use the private managed Bun runtime under `~/.crabbro/runtime/bun` by
default (overrides: `CRABBRO_BUN`, `CRABBRO_BUN_DIR`), which does not
auto-update in the background. Native plugins, OpenCode provider packages, and
credentials have separate stores under `~/.crabbro/plugins`,
`~/.crabbro/opencode-providers`, and `~/.crabbro/secrets`. See
[plugins](../../../docs/design/plugins.md) for storage, trust boundaries,
login/revocation, and consumer Google/Gemini activity warnings.

See [rules](../../../docs/design/rules.md) and [gateway](../../../docs/design/gateway.md) for detailed configuration.
