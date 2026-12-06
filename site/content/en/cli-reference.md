# CLI Reference

JSON is the default output. Global options before the command include `--uds-path`, `--tcp-addr`, and `--api-token`. See the [README](../../../README.md#cli-reference) for the full reference.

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
| `crabbro status` / `crabbro doctor` | Check daemon status and setup. |
| `crabbro listen` / `crabbro history status` / `crabbro history prune` | Follow events and manage stored history. |

See [rules](../../../docs/design/rules.md) and [gateway](../../../docs/design/gateway.md) for detailed configuration.
