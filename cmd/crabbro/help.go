package main

import (
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/lidessen/crabbro/internal/shared"
	"github.com/lidessen/crabbro/internal/version"
)

// helpNode is one entry in the CLI help tree. Root help and `help <path>` /
// / `<path> --help` are generated from this single tree.
type helpNode struct {
	name       string
	summary    string
	usage      string
	flags      []string
	valueFlags []string
	sub        []*helpNode
	// path is the canonical command path populated by indexHelpPaths.
	path []string
}

func (n *helpNode) child(name string) *helpNode {
	for _, c := range n.sub {
		if c.name == name {
			return c
		}
	}
	return nil
}

func node(name, summary, usage string, flags []string, sub ...*helpNode) *helpNode {
	return &helpNode{name: name, summary: summary, usage: usage, flags: flags, sub: sub}
}

// takesValueFlag reports whether the command represented by n declares a
// local flag that consumes the following token as its value.
func (n *helpNode) takesValueFlag(name string) bool {
	if n == nil {
		return false
	}
	for _, flagName := range n.valueFlags {
		if flagName == name {
			return true
		}
	}
	return false
}

// registerValueFlags attaches local value-taking flag metadata to tree nodes
// by command path. This drives the global pre-scan so values like `--json` or
// `--version` are not mistaken for global flags.
func registerValueFlags(root *helpNode, specs map[string][]string) {
	for path, flags := range specs {
		n := root
		for _, part := range strings.Fields(path) {
			next := n.child(part)
			if next == nil {
				panic("help value flag registration for unknown command path: " + path)
			}
			n = next
		}
		n.valueFlags = append(n.valueFlags, flags...)
	}
}

func buildHelpTree() *helpNode {
	root := &helpNode{name: "crabbro"}
	root.sub = []*helpNode{
		node("status", "Show daemon status.", "crabbro status [--pretty]", []string{"--pretty  Human-readable output"}),
		node("doctor", "Check system setup and diagnose issues.", "crabbro doctor [--fix] [--pretty]", []string{"--fix     Attempt to fix detected issues", "--pretty  Human-readable output"}),
		node("listen", "Subscribe to live events as NDJSON.", "crabbro listen", nil),
		node("requests", "Inspect captured requests.", "crabbro requests <list|get> [options]", nil,
			node("list", "List captured requests (alias: search).", "crabbro requests list [filters] [--limit n] [--cursor token] [--pretty]", []string{
				"--method     Filter by HTTP method",
				"--host       Filter by host substring",
				"--path       Filter by path prefix",
				"--status     Filter by response status",
				"--query      Substring match on method or URL",
				"--tag        Filter by tag",
				"--since      Cursor, RFC3339 time, or duration (alias of --cursor)",
				"--cursor     Pagination cursor returned by a previous page",
				"--limit      Maximum number of results (default 100)",
				"--session    Filter by recording session id",
				"--type       Filter by resource type (xhr, script, image, ...)",
				"--initiator  Filter by initiator URL",
				"--kind       Filter by data plane (proxy, gateway)",
				"--client     Filter by client ID or name",
				"--all        Include exchanges hidden by the current scope",
				"--pretty     Human-readable output",
			}),
			node("get", "Get a single request by id or unique prefix (alias: show).", "crabbro requests get <id> [--include headers,body,rule-trace] [--pretty]", []string{"--include  Comma-separated: headers, body, rule-trace", "--pretty   Human-readable output"}),
		),
		node("rules", "Manage YAML rule pipelines.", "crabbro rules <command> [options]", nil,
			node("list", "List rules.", "crabbro rules list [--pretty]", []string{"--pretty  Human-readable output"}),
			node("diagnose", "Diagnose rule files.", "crabbro rules diagnose [--json] [--pretty]", []string{"--json    JSON output (default)", "--pretty  Human-readable output"}),
			node("validate", "Validate a rule YAML file.", "crabbro rules validate <file>", nil),
			node("migrate", "Wrap a legacy JavaScript rule as a run stage.", "crabbro rules migrate <file.js> [--id name]", []string{"--id  Rule id for the wrapper (default migrated)"}),
			node("preview", "Match rules without applying them.", "crabbro rules preview [--method GET] [--host H] [--path /]", []string{"--method  Request method", "--host    Host", "--path    Path"}),
			node("create", "Create a rule from a YAML file.", "crabbro rules create <file> [--name name] [--priority n]", []string{"--name      Rule name", "--priority  Rule priority"}),
			node("from", "Scaffold a rule from a captured request.", "crabbro rules from <request-id> [--action mock] [--name n] [--apply=false]", []string{"--action  mock, block, header, rewrite, or tag", "--name    Rule name", "--apply   Create the rule on the daemon (default true)"}),
			node("draft", "Ask the decision API to draft a rule.", "crabbro rules draft \"<text>\" [--from id] [--apply]", []string{"--from   Captured request id to use as context", "--apply  Create the drafted rule"}),
			node("get", "Get a rule's details.", "crabbro rules get <id> [--pretty]", []string{"--pretty  Human-readable output"}),
			node("enable", "Enable a rule.", "crabbro rules enable <id>", nil),
			node("disable", "Disable a rule.", "crabbro rules disable <id>", nil),
			node("delete", "Delete a rule.", "crabbro rules delete <id> [--yes|-y] [--dry-run|-n] [--json]", []string{"--yes  Skip interactive confirmation", "--y  Skip interactive confirmation (shorthand)", "--dry-run  Report what would change without side effects", "--n  Report what would change without side effects (shorthand)", "--json  Emit JSON output"}),
			node("test", "Test a rule against a fixture.", "crabbro rules test <file> --fixture <name> [--pretty]", []string{"--fixture  Fixture name (required)", "--pretty   Human-readable output"}),
			node("fixture", "Manage saved fixtures.", "crabbro rules fixture <save|list|delete> ...", nil,
				node("save", "Save a captured request as a fixture.", "crabbro rules fixture save <request-id> <name>", nil),
				node("list", "List saved fixtures.", "crabbro rules fixture list [--pretty]", []string{"--pretty  Human-readable output"}),
				node("delete", "Delete a fixture.", "crabbro rules fixture delete <name> [--yes|-y] [--dry-run|-n] [--json]", []string{"--yes  Skip interactive confirmation", "--y  Skip interactive confirmation (shorthand)", "--dry-run  Report what would change without side effects", "--n  Report what would change without side effects (shorthand)", "--json  Emit JSON output"}),
			),
		),
		node("mitm", "Enable and manage HTTPS MITM interception.", "crabbro mitm <command> [options]", nil,
			node("enable", "Enable HTTPS MITM interception.", "crabbro mitm enable", nil),
			node("disable", "Disable HTTPS MITM interception.", "crabbro mitm disable", nil),
			node("status", "Show MITM status and domain patterns.", "crabbro mitm status [--pretty]", []string{"--pretty  Human-readable output"}),
			node("cert", "Download the root CA certificate.", "crabbro mitm cert [--output <file>]", []string{"--output  Write the certificate to a file"}),
			node("install-ca", "Install the root CA into the system trust store.", "crabbro mitm install-ca [--yes|-y] [--dry-run|-n] [--json]", []string{"--yes  Skip interactive confirmation", "--y  Skip interactive confirmation (shorthand)", "--dry-run  Report what would change without side effects", "--n  Report what would change without side effects (shorthand)", "--json  Emit JSON output"}),
			node("uninstall-ca", "Remove the root CA from the system trust store.", "crabbro mitm uninstall-ca [--yes|-y] [--dry-run|-n] [--json]", []string{"--yes  Skip interactive confirmation", "--y  Skip interactive confirmation (shorthand)", "--dry-run  Report what would change without side effects", "--n  Report what would change without side effects (shorthand)", "--json  Emit JSON output"}),
			node("setup-claude", "Configure Claude Code to use the local proxy.", "crabbro mitm setup-claude", nil),
			node("allow", "Manage allowed MITM domain patterns.", "crabbro mitm allow <list|add|remove> [pattern]", nil,
				node("list", "List allowed domain patterns.", "crabbro mitm allow list", nil),
				node("add", "Add a domain to the allowlist.", "crabbro mitm allow add <pattern>", nil),
				node("remove", "Remove a domain from the allowlist.", "crabbro mitm allow remove <pattern>", nil),
			),
			node("deny", "Manage denied MITM domain patterns.", "crabbro mitm deny <list|add|remove> [pattern]", nil,
				node("list", "List denied domain patterns.", "crabbro mitm deny list", nil),
				node("add", "Add a domain to the denylist.", "crabbro mitm deny add <pattern>", nil),
				node("remove", "Remove a domain from the denylist.", "crabbro mitm deny remove <pattern>", nil),
			),
		),
		node("daemon", "Manage the background crabbrod daemon.", "crabbro daemon <start|stop|install-service|uninstall-service|service-status>", nil,
			node("start", "Start crabbrod in the background.", "crabbro daemon start [options]", []string{
				"--proxy-addr               Proxy listen address",
				"--gateway-addr             Gateway listen address ('off' disables)",
				"--mitm                     Override the saved HTTPS MITM enabled setting",
				"--mitm-allow               Override saved MITM allow patterns (comma-separated)",
				"--mitm-deny                Override saved MITM deny patterns (comma-separated)",
				"--gateway-token            Plaintext gateway token is rejected; use --gateway-token-file or env",
				"--gateway-token-file       Path to a mode-0600 file containing the gateway token",
				"--gateway-trusted-proxies  Comma-separated trusted proxy IPs/CIDRs for gateway client IP extraction",
				"--gateway-no-auth-cidrs    Comma-separated client IPs/CIDRs allowed tokenless gateway access",
			}),
			node("stop", "Stop the background daemon.", "crabbro daemon stop", nil),
			node("install-service", "Install a per-user LaunchAgent.", "crabbro daemon install-service [--bin path] [--dry-run|-n] [--no-load] [--label label] [--plist-path path] [--json]", []string{"--bin         Path to crabbrod", "--label       LaunchAgent label", "--plist-path  LaunchAgent plist path", "--dry-run     Render without writing or loading", "--n           Render without writing or loading (shorthand)", "--no-load     Do not load the service", "--json        Output JSON"}),
			node("uninstall-service", "Uninstall the per-user LaunchAgent.", "crabbro daemon uninstall-service [--no-unload] [--yes|-y] [--dry-run|-n] [--label label] [--plist-path path] [--json]", []string{"--no-unload   Do not unload the service", "--label       LaunchAgent label", "--plist-path  LaunchAgent plist path", "--yes         Skip interactive confirmation", "--y           Skip interactive confirmation (shorthand)", "--dry-run     Report what would change without side effects", "--n           Report what would change without side effects (shorthand)", "--json        Output JSON"}),
			node("service-status", "Report LaunchAgent installation status.", "crabbro daemon service-status [--label label] [--plist-path path] [--json]", []string{"--label       LaunchAgent label", "--plist-path  LaunchAgent plist path", "--json        Output JSON"}),
		),
		node("record", "Open and manage recording sessions.", "crabbro record <start|stop|status>", nil,
			node("start", "Open a recording session.", "crabbro record start [--name name]", []string{"--name  Session name"}),
			node("stop", "Stop the current recording session.", "crabbro record stop", nil),
			node("status", "Show the current recording session.", "crabbro record status", nil),
		),
		node("find", "Natural-language search via the decision API.", "crabbro find \"<query>\" [--type T] [--initiator URL] [--pretty]", []string{"--type       Only flows of this resource type", "--initiator  Only flows with this initiator URL", "--pretty     Human-readable output"}),
		node("verify", "Replay captured requests.", "crabbro verify replay <request-id> [--expect-status N] [--expect-body-contains TEXT]", []string{"--expect-status         Expected HTTP status", "--expect-body-contains  Substring expected in the response body"},
			node("replay", "Replay a captured request through the proxy.", "crabbro verify replay <request-id> [--expect-status N] [--expect-body-contains TEXT]", []string{"--expect-status         Expected HTTP status", "--expect-body-contains  Substring expected in the response body"}),
		),
		node("decision", "Show decision API status.", "crabbro decision status", nil),
		node("history", "Inspect the SQLite history store.", "crabbro history <status|prune>", nil,
			node("status", "Show the SQLite history.", "crabbro history status", nil),
			node("prune", "Drop expired exchanges.", "crabbro history prune [--yes|-y] [--dry-run|-n] [--json]", []string{"--yes  Skip interactive confirmation", "--y  Skip interactive confirmation (shorthand)", "--dry-run  Report what would change without side effects", "--n  Report what would change without side effects (shorthand)", "--json  Emit JSON output"}),
		),
		node("plugin", "Manage installed plugins.", "crabbro plugin <install|list|inspect|tools|invoke|enable|disable|uninstall|instance|host>", nil,
			node("list", "List installed plugins.", "crabbro plugin list [--format all|native|opencode] [--pretty]", []string{"--format  Filter by format: all, native, or opencode", "--pretty  Human-readable output"}),
			node("install", "Install a plugin.", "crabbro plugin install <source> [--format native|opencode] [--trust] [--enable=true] [--pretty]", []string{"--format  Plugin format: native or opencode", "--trust  Confirm trust in an OpenCode compatible provider package", "--enable  Enable the package (default true)", "--pretty  Human-readable output"}),
			node("inspect", "Inspect a plugin.", "crabbro plugin inspect <id> [--format native|opencode] [--pretty]", []string{"--format  Plugin format to inspect: native or opencode", "--pretty  Human-readable output"}),
			node("enable", "Enable a plugin.", "crabbro plugin enable <id> [--format native|opencode] [--pretty]", []string{"--format  Plugin format: native or opencode", "--pretty  Human-readable output"}),
			node("disable", "Disable a plugin.", "crabbro plugin disable <id> [--format native|opencode] [--pretty]", []string{"--format  Plugin format: native or opencode", "--pretty  Human-readable output"}),
			node("uninstall", "Uninstall a plugin.", "crabbro plugin uninstall <id> [--format native|opencode] [--yes|-y] [--dry-run|-n] [--json] [--pretty]", []string{"--format  Plugin format: native or opencode", "--pretty  Human-readable output", "--yes  Skip interactive confirmation", "--y  Skip interactive confirmation (shorthand)", "--dry-run  Report what would change without side effects", "--n  Report what would change without side effects (shorthand)", "--json  Emit JSON output"}),
			node("tools", "List tools exposed by a plugin.", "crabbro plugin tools <id>", nil),
			node("invoke", "Invoke a plugin tool.", "crabbro plugin invoke <plugin> <instance> <tool> --arguments <json>", []string{"--arguments  JSON arguments"}),
			node("instance", "Manage plugin instances.", "crabbro plugin instance <add|list|enable|disable|remove> ...", nil,
				node("add", "Add a plugin instance.", "crabbro plugin instance add <plugin> <instance> [--config file]", []string{"--config  JSON config file"}),
				node("list", "List plugin instances.", "crabbro plugin instance list <plugin>", nil),
				node("enable", "Enable a plugin instance.", "crabbro plugin instance enable <plugin> <instance>", nil),
				node("disable", "Disable a plugin instance.", "crabbro plugin instance disable <plugin> <instance>", nil),
				node("remove", "Remove a plugin instance.", "crabbro plugin instance remove <plugin> <instance> [--yes|-y] [--dry-run|-n] [--json]", []string{"--yes  Skip interactive confirmation", "--y  Skip interactive confirmation (shorthand)", "--dry-run  Report what would change without side effects", "--n  Report what would change without side effects (shorthand)", "--json  Emit JSON output"}),
			),
			node("host", "Show plugin host info.", "crabbro plugin host", nil),
		),
		node("opencode", "Manage OpenCode-compatible providers.", "crabbro opencode <install|list|inspect|enable|disable|uninstall|models|accounts>", nil,
			node("install", "Install an OpenCode provider.", "crabbro opencode install <source> --trust [--enable=true] [--pretty]", []string{"--trust   Confirm trust in the provider package", "--enable  Enable the provider after installation (default true)", "--pretty  Human-readable output"}),
			node("list", "List OpenCode providers.", "crabbro opencode list [--pretty]", []string{"--pretty  Human-readable output"}),
			node("inspect", "Inspect an OpenCode provider.", "crabbro opencode inspect <id> [--pretty]", []string{"--pretty  Human-readable output"}),
			node("enable", "Enable an OpenCode provider.", "crabbro opencode enable <id> [--pretty]", []string{"--pretty  Human-readable output"}),
			node("disable", "Disable an OpenCode provider.", "crabbro opencode disable <id> [--pretty]", []string{"--pretty  Human-readable output"}),
			node("uninstall", "Uninstall an OpenCode provider.", "crabbro opencode uninstall <id> [--yes|-y] [--dry-run|-n] [--json] [--pretty]", []string{"--pretty  Human-readable output", "--yes  Skip interactive confirmation", "--y  Skip interactive confirmation (shorthand)", "--dry-run  Report what would change without side effects", "--n  Report what would change without side effects (shorthand)", "--json  Emit JSON output"}),
			node("models", "List provider models.", "crabbro opencode models <provider-or-id> [--plan <plan-id>] [--refresh] [--pretty]", []string{"--plan     Gateway plan ID", "--refresh  Refresh the provider model catalog", "--pretty   Human-readable output"}),
			node("accounts", "List OpenCode accounts.", "crabbro opencode accounts [--pretty]", []string{"--pretty  Human-readable output"}),
		),
		node("secrets", "Manage mode-0600 credentials under ~/.crabbro/secrets/.", "crabbro secrets <list|set|delete>", nil,
			node("list", "List stored secret names.", "crabbro secrets list [--pretty]", []string{"--pretty  Human-readable output"}),
			node("set", "Store or replace a secret from env or stdin.", "crabbro secrets set <name> [--from-env VAR]", []string{"--from-env  Read secret value from environment variable"}),
			node("delete", "Delete a stored secret.", "crabbro secrets delete <name> [--yes|-y] [--dry-run|-n] [--json]", []string{"--yes  Skip interactive confirmation", "--y  Skip interactive confirmation (shorthand)", "--dry-run  Report what would change without side effects", "--n  Report what would change without side effects (shorthand)", "--json  Emit JSON output"}),
		),
		node("gateway", "Control the LLM and Decision gateway.", "crabbro gateway <start|stop|status|lan|plans|providers|auth|routes|quotas|usage|token|why|cooldown-clear|preview|sim|reload|client-env|offload>", nil,
			node("start", "Start the gateway listener.", "crabbro gateway start [--addr host:port] [--trusted-proxies list] [--restart] [--save] [--pretty]", []string{"--addr             Gateway listen address", "--trusted-proxies  Comma-separated trusted proxy IPs/CIDRs", "--restart          Restart the gateway listener if already running", "--save             Persist listenAddr and trustedProxies to config.yaml", "--pretty           Human-readable output"}),
			node("stop", "Stop the gateway listener.", "crabbro gateway stop [--pretty]", []string{"--pretty  Human-readable output"}),
			node("status", "Show gateway status.", "crabbro gateway status [--pretty]", []string{"--pretty  Human-readable output"}),
			node("routes", "List gateway routes.", "crabbro gateway routes [--pretty]", []string{"--pretty  Human-readable output"}),
			node("plans", "Inspect or update gateway plans.", "crabbro gateway plans [show|set] [options] [--pretty]", []string{"--pretty  Human-readable output", "--refresh  Refresh provider quotas"},
				node("show", "Show one gateway plan.", "crabbro gateway plans show <plan> [--pretty]", []string{"--pretty  Human-readable output"}),
				node("set", "Update gateway plan metadata.", "crabbro gateway plans set <plan> [options] [--pretty]", []string{"--description  Plan description (empty clears)", "--kind  Subscription type", "--cycle  Billing cycle", "--allowance  Allowance nature", "--expires-at  Expiry timestamp in RFC3339 format", "--clear-billing  Remove all structured billing metadata", "--pretty  Human-readable output"}),
			),
			node("providers", "List gateway providers.", "crabbro gateway providers [--pretty]", []string{"--pretty  Human-readable output"}),
			node("usage", "Show gateway usage.", "crabbro gateway usage [--window 24h] [--plan id] [--client id] [--pretty]", []string{"--window  Rolling duration window", "--plan    Filter by plan ID", "--client  Filter by client ID", "--pretty  Human-readable output"}),
			node("preview", "Dry-run the gateway router.", "crabbro gateway preview --model <model> [options] [--pretty]", []string{"--profile  Profile name", "--protocol  Ingress protocol", "--model  Requested model name", "--tokens  Estimated input tokens", "--turn-phase  Turn phase override", "--session-key  Session affinity key", "--tools  Request includes tool declarations", "--operation  Ingress operation", "--web-search  Request requires native Anthropic Web Search", "--vision  Request includes image parts", "--thinking  Request enables extended thinking", "--pretty  Human-readable output"}),
			node("sim", "Run offline closed-loop routing policy simulations.", "crabbro gateway sim [--config-dir dir] [--compare dir] [--usage-db path] [--window 7d] [--scenario name] [--pretty]", []string{
				"--config-dir  Gateway config directory (default: ~/.crabbro/gateway)",
				"--compare  Candidate config directory for same-trace A/B comparison",
				"--usage-db  Path to usage.db ledger (default: <config-dir>/usage.db)",
				"--window  Replay lookback window (default: 7d)",
				"--until  End timestamp in RFC3339 format",
				"--scenario  Built-in stress scenario name",
				"--list-scenarios  List built-in stress scenarios",
				"--peak-slowdown  Slowdown multiplier applied during peak hour",
				"--speed-override  Channel speed override (plan/model=tok_s[,ttft_ms])",
				"--quota-profile  Path to quota profile JSON or /v1/gateway/plans snapshot ('none' disables auto-fetch)",
				"--seed  Random seed for synthetic scenarios",
				"--json  Emit JSON output",
				"--pretty  Human-readable output",
			}),
			node("reload", "Reload gateway config.", "crabbro gateway reload", nil),
			node("why", "Explain a recorded gateway route.", "crabbro gateway why <request-id>", nil),
			node("cooldown-clear", "Clear an active plan cooldown.", "crabbro gateway cooldown-clear <plan>", nil),
			node("client-env", "Print client environment exports.", "crabbro gateway client-env <claude|codex> [--model target] [--base-url url] [--token token] [--json]", []string{"--model  Gateway model target", "--base-url  Gateway base URL", "--token  Gateway token", "--json  JSON output"}),
			node("lan", "Toggle persistent LAN exposure.", "crabbro gateway lan <on|off|status> [options]", nil,
				node("on", "Bind the gateway to LAN and save config.", "crabbro gateway lan on [--addr addr] [--port port] [--trusted-proxies list] [--json]", []string{"--addr  Gateway listen address", "--port  Override listen port", "--trusted-proxies  Comma-separated trusted proxy IPs/CIDRs", "--json  Emit raw JSON response"}),
				node("off", "Revert the gateway to loopback-only.", "crabbro gateway lan off [--addr addr] [--json]", []string{"--addr  Gateway listen address", "--json  Emit raw JSON response"}),
				node("status", "Show live and saved LAN status.", "crabbro gateway lan status [--json]", []string{"--json  Emit raw JSON response"}),
			),
			node("quotas", "Inspect and reset provider quotas.", "crabbro gateway quotas [trend] [--json]\n  crabbro gateway quotas refresh\n  crabbro gateway quotas reset <plan> [--scope scope] [--dry-run|-n] [--pretty]\n  crabbro gateway quotas reset-history [--plan id] [--before id] [--limit n] [--json]\n  crabbro gateway quotas reset-guards [list | clear <id>] [--json]", []string{"--json  JSON output", "--pretty  Human-readable output"},
				node("trend", "Show quota trend table.", "crabbro gateway quotas trend [--json]", []string{"--json  JSON output", "--pretty  Human-readable output"}),
				node("refresh", "Refresh provider quotas.", "crabbro gateway quotas refresh", nil),
				node("reset", "Reset a plan quota.", "crabbro gateway quotas reset <plan> [--scope scope] [--dry-run|-n] [--pretty]", []string{"--scope  Provider reset scope", "--dry-run  Select a coupon without redeeming it", "--pretty  Human-readable output"}),
				node("reset-history", "Show quota reset history.", "crabbro gateway quotas reset-history [--plan id] [--before id] [--limit n] [--json]", []string{"--plan  Filter attempts by plan ID", "--before  Show attempts before this history ID", "--limit  Maximum number of attempts", "--json  JSON output"}),
				node("reset-guards", "List or clear reset guards.", "crabbro gateway quotas reset-guards [list | clear <id>] [--json]", []string{"--json  JSON output"},
					node("list", "List active reset guards.", "crabbro gateway quotas reset-guards list [--json]", []string{"--json  JSON output"}),
					node("clear", "Clear one reset guard.", "crabbro gateway quotas reset-guards clear <id> [--json]", []string{"--json  JSON output"}),
				),
			),
			node("token", "Manage scoped gateway access tokens.", "crabbro gateway token <list|show|create|update|enable|disable|rotate|revoke> [options]", nil,
				node("list", "List named gateway access tokens.", "crabbro gateway token list [--json]", []string{"--json  Emit raw JSON"}),
				node("show", "Show token metadata and usage.", "crabbro gateway token show <id> [--json]", []string{"--json  Emit raw JSON"}),
				node("create", "Create a scoped gateway token.", "crabbro gateway token create <id> [options]", []string{"--plans  Allowed direct plan IDs", "--routes  Allowed route IDs", "--limit  Quota limit spec", "--all  Grant unrestricted access", "--description  Optional description", "--desc  Optional description", "--expires-in  Relative expiration duration", "--expires-at  Absolute expiration timestamp", "--json  Emit raw JSON"}),
				node("update", "Update a gateway token.", "crabbro gateway token update <id> [options]", []string{"--plans  Replace allowed direct plan IDs", "--routes  Replace allowed route IDs", "--limit  Replace quota limits", "--all  Grant unrestricted access", "--clear-plans  Clear allowed direct plan IDs", "--clear-routes  Clear allowed route IDs", "--clear-limits  Remove all inline limits", "--description  Update description", "--desc  Update description", "--expires-in  Set relative expiration duration", "--expires-at  Set absolute expiration timestamp", "--clear-expiry  Remove token expiration", "--json  Emit raw JSON"}),
				node("enable", "Enable a gateway token.", "crabbro gateway token enable <id> [--json]", []string{"--json  Emit raw JSON"}),
				node("disable", "Disable a gateway token.", "crabbro gateway token disable <id> [--json]", []string{"--json  Emit raw JSON"}),
				node("rotate", "Rotate a gateway token secret.", "crabbro gateway token rotate <id> [--json]", []string{"--json  Emit raw JSON"}),
				node("revoke", "Revoke a gateway token.", "crabbro gateway token revoke <id> [--yes|-y] [--dry-run|-n] [--json]", []string{"--json  Emit raw JSON", "--yes  Skip interactive confirmation", "--y  Skip interactive confirmation (shorthand)", "--dry-run  Report what would change without side effects", "--n  Report what would change without side effects (shorthand)"}),
			),
			node("auth", "Manage gateway account authentication.", "crabbro gateway auth <providers|login|status|logout> [options]", nil,
				node("providers", "List providers.", "crabbro gateway auth providers [--pretty]", []string{"--pretty  Human-readable output"}),
				node("login", "Authenticate a provider or plan.", "crabbro gateway auth login [provider-or-plan] [--method oauth|api-key] [--plan plan-id] [--stdin] [--no-browser] [--pretty] [--yes|-y]", []string{"--method  Authentication method", "--plan  Plan ID for a provider", "--stdin  Read API key from standard input", "--no-browser  Print the URL without opening a browser", "--pretty  Human-readable output", "--yes  Confirm access disclosure without prompting", "--y  Confirm access disclosure without prompting (shorthand)"}),
				node("status", "Show authentication status.", "crabbro gateway auth status [--pretty]", []string{"--pretty  Human-readable output"}),
				node("logout", "Remove authentication for a plan.", "crabbro gateway auth logout <plan-id>", nil),
			),
			node("offload", "Manage Claude Code offload readiness.", "crabbro gateway offload [status [--pretty]|setup-claude|enable [rule-id]|disable [rule-id]]", nil,
				node("status", "Show offload readiness.", "crabbro gateway offload status [--pretty]", []string{"--pretty  Human-readable output"}),
				node("setup-claude", "Configure Claude Code offload.", "crabbro gateway offload setup-claude", nil),
				node("enable", "Enable an offload rule.", "crabbro gateway offload enable [rule-id]", nil),
				node("disable", "Disable an offload rule.", "crabbro gateway offload disable [rule-id]", nil),
			),
		),
		node("sources", "List apps and pages the proxy has seen.", "crabbro sources <list|get> [id]", nil,
			node("list", "List sources.", "crabbro sources list", nil),
			node("get", "Get one source.", "crabbro sources get <id>", nil),
		),
		node("scope", "Manage the session view filter.", "crabbro scope <status|pick|omit|off|on|reset|bypass> [expr...]", nil,
			node("status", "Show the session view filter.", "crabbro scope status", nil),
			node("pick", "Pick matching flows.", "crabbro scope pick <expr...>", nil),
			node("omit", "Omit matching flows.", "crabbro scope omit <expr...>", nil),
			node("off", "Turn the session filter off.", "crabbro scope off", nil),
			node("on", "Turn the session filter on.", "crabbro scope on", nil),
			node("reset", "Reset the session filter.", "crabbro scope reset", nil),
			node("bypass", "Bypass the session filter.", "crabbro scope bypass", nil),
		),
		node("config", "Manage persistent daemon settings and declarative drafts.", "crabbro config <list|get|set|unset|path|status|draft|validate|commit|discard> [options]", nil,
			node("list", "List all settings.", "crabbro config list [--json]", []string{"--json  Emit raw JSON"}),
			node("get", "Print one setting's effective value.", "crabbro config get <key> [--json]", []string{"--json  Emit raw JSON"}),
			node("set", "Update a setting.", "crabbro config set <key> <value> [--json]", []string{"--json  Emit raw JSON"}),
			node("unset", "Reset a setting to its default.", "crabbro config unset <key> [--json]", []string{"--json  Emit raw JSON"}),
			node("path", "Print the absolute path to config.yaml.", "crabbro config path", nil),
			node("status", "Show declarative document status.", "crabbro config status [--gateway|--gateway-plan|--gateway-route|--gateway-policies|--scope]", nil),
			node("draft", "Create a declarative draft from a file.", "crabbro config draft <file> [--gateway-plan|--gateway-route|--gateway-policies|--scope]", nil),
			node("validate", "Validate a declarative draft.", "crabbro config validate <id> [--gateway-plan|--gateway-route|--gateway-policies|--scope]", nil),
			node("commit", "Commit a declarative draft.", "crabbro config commit <id> [--gateway-plan|--gateway-route|--gateway-policies|--scope]", nil),
			node("discard", "Discard a declarative draft.", "crabbro config discard <id> [--gateway-plan|--gateway-route|--gateway-policies|--scope]", nil),
		),
		node("version", "Print the CLI version.", "crabbro version", nil),
		node("help", "Show help for a command.", "crabbro help [command...]", nil),
	}
	registerValueFlags(root, map[string][]string{
		"requests list":                {"method", "host", "path", "status", "query", "tag", "since", "cursor", "limit", "session", "type", "initiator", "kind", "client"},
		"requests get":                 {"include"},
		"rules migrate":                {"id"},
		"rules preview":                {"method", "host", "path"},
		"rules create":                 {"name", "priority"},
		"rules from":                   {"action", "name"},
		"rules draft":                  {"from"},
		"rules test":                   {"fixture"},
		"mitm cert":                    {"output"},
		"daemon start":                 {"proxy-addr", "gateway-addr", "gateway-token", "gateway-token-file", "gateway-trusted-proxies", "gateway-no-auth-cidrs", "mitm-allow", "mitm-deny"},
		"daemon install-service":       {"label", "plist-path", "bin"},
		"daemon uninstall-service":     {"label", "plist-path"},
		"daemon service-status":        {"label", "plist-path"},
		"record start":                 {"name"},
		"find":                         {"type", "initiator"},
		"verify replay":                {"expect-status", "expect-body-contains"},
		"plugin list":                  {"format"},
		"plugin install":               {"format"},
		"plugin inspect":               {"format"},
		"plugin enable":                {"format"},
		"plugin disable":               {"format"},
		"plugin uninstall":             {"format"},
		"plugin invoke":                {"arguments"},
		"plugin instance add":          {"config"},
		"opencode models":              {"plan"},
		"secrets set":                  {"from-env"},
		"gateway start":                {"addr", "trusted-proxies"},
		"gateway usage":                {"window", "plan", "client"},
		"gateway preview":              {"profile", "protocol", "model", "tokens", "turn-phase", "session-key", "operation"},
		"gateway sim":                  {"config-dir", "compare", "usage-db", "window", "until", "scenario", "peak-slowdown", "speed-override", "quota-profile", "seed"},
		"gateway plans set":            {"description", "kind", "cycle", "allowance", "expires-at"},
		"gateway client-env":           {"model", "base-url", "token"},
		"gateway lan on":               {"addr", "port", "trusted-proxies"},
		"gateway lan off":              {"addr"},
		"gateway quotas reset":         {"scope"},
		"gateway quotas reset-history": {"plan", "before", "limit"},
		"gateway token create":         {"plans", "routes", "limit", "description", "desc", "expires-in", "expires-at"},
		"gateway token update":         {"plans", "routes", "limit", "description", "desc", "expires-in", "expires-at"},
		"gateway auth login":           {"method", "plan"},
	})
	indexHelpPaths(root, nil)
	return root
}

func indexHelpPaths(n *helpNode, path []string) {
	n.path = append([]string(nil), path...)
	for _, c := range n.sub {
		indexHelpPaths(c, append(append([]string(nil), path...), c.name))
	}
}

// helpAliasesByPath maps canonical command paths to the aliases accepted by
// the CLI parser. Aliases are name-to-command mappings only: they never own a
// separate help node.
var helpAliasesByPath = map[string][]string{
	"requests list":        {"search"},
	"requests get":         {"show"},
	"config list":          {"ls"},
	"gateway token":        {"tokens"},
	"gateway token list":   {"ls"},
	"gateway token show":   {"get"},
	"gateway token create": {"add"},
	"gateway token update": {"edit"},
	"gateway token revoke": {"delete", "rm"},
	"gateway lan on":       {"enable"},
	"gateway lan off":      {"disable"},
}

func helpAliasesForPath(joined string) []string {
	aliases := helpAliasesByPath[joined]
	if aliases == nil {
		return []string{}
	}
	return append([]string(nil), aliases...)
}

// helpAliasIndex maps parent command path -> alias -> canonical child name.
var helpAliasIndex = buildHelpAliasIndex(helpTree)

func buildHelpAliasIndex(root *helpNode) map[string]map[string]string {
	index := map[string]map[string]string{}
	find := func(path []string) *helpNode {
		n := root
		for _, part := range path {
			if n = n.child(part); n == nil {
				return nil
			}
		}
		return n
	}
	for canonical, aliases := range helpAliasesByPath {
		parts := strings.Fields(canonical)
		if len(parts) == 0 {
			continue
		}
		parentPath := parts[:len(parts)-1]
		parent := find(parentPath)
		if parent == nil || parent.child(parts[len(parts)-1]) == nil {
			panic("help alias registration for unknown command path: " + canonical)
		}
		key := strings.Join(parentPath, " ")
		if index[key] == nil {
			index[key] = map[string]string{}
		}
		for _, alias := range aliases {
			if parent.child(alias) != nil {
				panic("help alias conflicts with command name: " + canonical + " alias " + alias)
			}
			if prev, ok := index[key][alias]; ok {
				panic("help alias " + alias + " is registered for both " + prev + " and " + parts[len(parts)-1])
			}
			index[key][alias] = parts[len(parts)-1]
		}
	}
	return index
}

func helpAliasLookup(parentPath []string, name string) (string, bool) {
	key := strings.Join(parentPath, " ")
	canonical, ok := helpAliasIndex[key][name]
	return canonical, ok
}

var helpTree = buildHelpTree()

// resolveHelpPath walks the help tree along non-flag tokens and returns the
// deepest matching node, the canonical matched path, and any unmatched leading
// token. Aliases resolve to their canonical command node.
func resolveHelpPath(tokens []string) (node *helpNode, path []string, unknown string) {
	node = helpTree
	for _, tok := range tokens {
		if strings.HasPrefix(tok, "-") {
			break
		}
		canonical := tok
		next := node.child(tok)
		if next == nil {
			if resolved, ok := helpAliasLookup(node.path, tok); ok {
				canonical = resolved
				next = node.child(canonical)
			}
		}
		if next == nil {
			unknown = tok
			break
		}
		node = next
		path = append(path, canonical)
	}
	return node, path, unknown
}

func renderHelpNode(w io.Writer, n *helpNode, path []string, detailed bool) {
	if len(path) == 0 {
		fmt.Fprint(w, rootHelpTextFor(detailed))
		return
	}
	fmt.Fprintf(w, "Usage: %s\n", n.usage)
	if detailed {
		if ex := helpExamplesFor(path, n); len(ex) > 0 {
			fmt.Fprintln(w, "\nExamples:")
			for _, line := range ex {
				fmt.Fprintf(w, "  %s\n", line)
			}
		}
	}
	if n.summary != "" {
		fmt.Fprintf(w, "\n%s\n", n.summary)
	}
	if len(n.flags) > 0 {
		if detailed {
			fmt.Fprintln(w, "\nOptions:")
			for _, f := range parseHelpFlagsFor(n, path, n.flags) {
				fmt.Fprintf(w, "  %s\n", formatHelpFlagDetailed(f))
			}
		} else {
			fmt.Fprintln(w, "\nOptions: "+strings.Join(flagNames(n.flags), " "))
			fmt.Fprintln(w, "Use --help for all flags, types, defaults, and environment variables.")
		}
	}
	if len(n.sub) > 0 {
		if detailed {
			fmt.Fprintln(w, "\nSubcommands:")
		} else {
			fmt.Fprintln(w, "\nSubcommands: "+strings.Join(helpChildNames(n), " "))
		}
		if detailed {
			subs := append([]*helpNode(nil), n.sub...)
			sort.SliceStable(subs, func(i, j int) bool { return subs[i].name < subs[j].name })
			for _, c := range subs {
				fmt.Fprintf(w, "  %-18s %s\n", c.name, c.summary)
			}
		}
	}
	if detailed {
		if related := helpRelatedCommands(path, n); len(related) > 0 {
			fmt.Fprintln(w, "\nRelated commands:")
			for _, rel := range related {
				fmt.Fprintf(w, "  %s\n", rel)
			}
		}
		fmt.Fprintln(w, "\nExit codes: 0 success; 1 runtime failure; 2 usage error")
		if strings.Join(path, " ") == "listen" {
			fmt.Fprintln(w, "  130 interrupted by SIGINT; 143 terminated by SIGTERM")
		}
		fmt.Fprintf(w, "\nRun 'crabbro help %s' for detailed usage. Global flags --json/--pretty/--color/--no-interactive are accepted before or after the command.\n", strings.Join(path, " "))
	} else {
		fmt.Fprintf(w, "\nRun 'crabbro help %s' or 'crabbro %s --help' for detailed usage.\n", strings.Join(path, " "), strings.Join(path, " "))
	}
}

func formatHelpFlagDetailed(f flagJSON) string {
	typ := f.Type
	if typ == "" {
		typ = "string"
	}
	line := fmt.Sprintf("%-28s %s", f.Name, typ)
	if f.Required {
		line += " required"
	}
	if f.Env != "" {
		line += " env=" + f.Env
	}
	if f.Sensitive {
		line += " sensitive"
	}
	if f.Default != nil && f.Default != "" {
		line += fmt.Sprintf(" default=%v", f.Default)
	}
	if f.Description != "" {
		line += "  " + f.Description
	}
	return line
}

func helpExamplesFor(path []string, n *helpNode) []string {
	joined := strings.Join(path, " ")
	if ex := map[string][]string{
		"status":             {"crabbro status --pretty"},
		"doctor":             {"crabbro doctor --pretty"},
		"listen":             {"crabbro listen"},
		"requests list":      {"crabbro requests list --limit 20 --pretty", "crabbro requests list --cursor req_abc --pretty"},
		"requests get":       {"crabbro requests get <id> --include headers,body --pretty"},
		"config list":        {"crabbro config list --json", "crabbro config list"},
		"config set":         {"crabbro config set gateway.listen_addr 127.0.0.1:23881"},
		"secrets set":        {"printf '%s' \"$SECRET\" | crabbro secrets set my-secret", "crabbro secrets set my-secret --from-env MY_SECRET"},
		"gateway auth login": {"crabbro gateway auth login --method api-key --stdin"},
		"gateway quotas":     {"crabbro gateway quotas --pretty"},
		"rules list":         {"crabbro rules list --pretty"},
		"version":            {"crabbro version --json"},
		"help":               {"crabbro help requests list", "crabbro help --json"},
	}[joined]; ex != nil {
		return ex
	}
	if n != nil && n.usage != "" {
		usage := strings.TrimSpace(strings.SplitN(n.usage, "\n", 2)[0])
		if strings.Contains(usage, "<") || strings.Contains(usage, "[") {
			// Keep examples safe: only include copyable forms without placeholders
			// when the command requires no positional placeholder.
			if !strings.Contains(usage, "<") {
				return []string{usage}
			}
		} else {
			return []string{usage}
		}
	}
	return nil
}

func helpRelatedCommands(path []string, n *helpNode) []string {
	joined := strings.Join(path, " ")
	var out []string
	if joined == "requests list" {
		out = append(out, "crabbro requests get <id> --pretty", "crabbro help requests")
	} else if joined == "requests get" {
		out = append(out, "crabbro requests list --pretty")
	} else if len(path) > 1 {
		out = append(out, "crabbro "+strings.Join(path[:len(path)-1], " ")+" --help")
	}
	if len(path) == 1 && n != nil && len(n.sub) > 0 {
		// Parent commands already list subcommands; still point at help JSON.
		out = append(out, "crabbro help --json")
	}
	return out
}

// helpForPath resolves a help path and returns the node and canonical path.
// unknownToken is the first unrecognized command token, if any.
func helpForPath(tokens []string) (node *helpNode, path []string, unknownToken string) {
	return resolveHelpPath(tokens)
}

const rootHelpFirstLine = "crabbro: CLI client for crabbrod (default output: JSON; --pretty for human-readable, --json to force JSON)"

// rootHelpText returns the default detailed generated root help.
func rootHelpText() string {
	return rootHelpTextFor(true)
}

// rootHelpTextFor generates root help from helpTree. Short output is a concise
// quick reference; detailed output lists per-command usage and flags.
func rootHelpTextFor(detailed bool) string {
	var b strings.Builder
	fmt.Fprintln(&b, rootHelpFirstLine)
	fmt.Fprintln(&b, "Usage: crabbro <command> [options]")
	if detailed {
		fmt.Fprintln(&b, "\nExamples:")
		fmt.Fprintln(&b, "  crabbro status --pretty")
		fmt.Fprintln(&b, "  crabbro requests list --limit 20 --pretty")
		fmt.Fprintln(&b, "  crabbro help --json")
	}
	fmt.Fprintln(&b, "\nCommands:")
	for _, c := range helpTree.sub {
		if detailed {
			fmt.Fprintf(&b, "  %-18s %s\n", c.name, c.summary)
			if c.usage != "" {
				fmt.Fprintf(&b, "    usage: %s\n", c.usage)
			}
			if len(c.flags) > 0 {
				fmt.Fprintf(&b, "    flags: %s\n", strings.Join(flagNames(c.flags), " "))
			}
			if len(c.sub) > 0 {
				fmt.Fprintf(&b, "    subcommands: %s\n", strings.Join(helpChildNames(c), " "))
			}
		} else {
			fmt.Fprintf(&b, "  %-18s %s\n", c.name, c.summary)
		}
	}
	if !detailed {
		fmt.Fprintln(&b, "\nGlobal options: --uds-path --tcp-addr --api-token --api-token-file --json --pretty --color --no-interactive -h --help --version")
		fmt.Fprintln(&b, "\nRun 'crabbro --help' for detailed usage or 'crabbro help <command>' for one command.")
		return b.String()
	}
	b.WriteString(`
Global options (accepted before or after the command; flag > env > config > default):
  --uds-path <path>         Unix domain socket path (default: $CRABBRO_HOME/proxy.sock or ~/.crabbro/proxy.sock; env: CRABBRO_HOME)
  --no-interactive          Disable prompts and interactive UI (env: CRABBRO_NO_PROMPT)
  --tcp-addr <host:port>    TCP address fallback (default: localhost:16379)
  --api-token <token>       Bearer token for the TCP control API (sensitive; plaintext rejected; env: CRABBRO_API_TOKEN)
  --api-token-file <path>   Path to a mode-0600 file containing the API bearer token
  --json                    Force machine-readable JSON output
  --pretty                  Human-readable output where supported
  --color <auto|always|never>  Color policy (default: auto; --json always disables color)
  -h, --help                Show concise/detailed help
  --version                 Show version

Environment:
  CRABBRO_HOME              Base directory for config, state, secrets, certs, and default proxy.sock
  CRABBRO_NO_PROMPT         Disable interactive prompts when truthy
  CRABBRO_API_TOKEN         Bearer token for the TCP control API (prefer --api-token-file or this env var)

Exit codes:
  0    success
  1    runtime failure
  2    usage error (unknown command, unknown flag, missing argument)
  130  interrupted by SIGINT
  143  terminated by SIGTERM

Use "crabbro help <command>" or "crabbro <command> --help" for command details.
`)
	return b.String()
}

// flagNames extracts just the flag tokens from help flag declarations.
func flagNames(lines []string) []string {
	flags := parseHelpFlags(lines)
	names := make([]string, 0, len(flags))
	for _, f := range flags {
		names = append(names, f.Name)
	}
	return names
}

type flagJSON struct {
	Name        string `json:"name"`
	Type        string `json:"type"`
	Required    bool   `json:"required"`
	Default     any    `json:"default"`
	Env         string `json:"env"`
	Sensitive   bool   `json:"sensitive"`
	Description string `json:"description"`
}

// parseHelpFlags parses help flag declaration lines into structured flags.
func parseHelpFlags(lines []string) []flagJSON {
	return parseHelpFlagsFor(nil, nil, lines)
}

func parseHelpFlagsFor(n *helpNode, path []string, lines []string) []flagJSON {
	out := make([]flagJSON, 0, len(lines))
	for _, line := range lines {
		spec, desc := line, ""
		if i := strings.Index(line, "  "); i >= 0 {
			spec = strings.TrimSpace(line[:i])
			desc = strings.TrimSpace(line[i:])
			// Collapse separator whitespace while preserving description text.
			desc = strings.Join(strings.Fields(desc), " ")
		}
		fields := strings.Fields(spec)
		if len(fields) == 0 {
			continue
		}
		for _, field := range fields {
			if !strings.HasPrefix(field, "-") {
				continue
			}
			name := normalizeFlagName(field)
			out = append(out, flagJSON{
				Name:        field,
				Type:        helpFlagTypeFor(path, name),
				Required:    helpFlagRequired(path, name, desc),
				Default:     helpFlagDefault(path, name),
				Env:         helpFlagEnv(name),
				Sensitive:   helpFlagSensitive(name),
				Description: desc,
			})
		}
	}
	return out
}

func normalizeFlagName(field string) string {
	name := strings.TrimLeft(field, "-")
	if i := strings.IndexAny(name, " ,|<["); i >= 0 {
		name = name[:i]
	}
	return name
}

func helpFlagType(name string) string {
	switch name {
	case "json", "pretty", "color", "no-interactive", "help", "h", "version",
		"yes", "y", "dry-run", "n", "fix", "trust", "enable", "apply", "stdin",
		"no-browser", "refresh", "save", "restart", "all", "no-load", "no-unload",
		"clear-billing", "clear-plans", "clear-routes", "clear-limits", "clear-expiry",
		"web-search", "vision", "thinking", "tools":
		return "bool"
	case "limit", "status", "priority", "port", "tokens", "expect-status":
		return "integer"
	case "since", "window", "expires-in":
		return "duration"
	default:
		return "string"
	}
}

// helpFlagTypeOverrides records flag types that differ from the name-based
// default for a specific command.
var helpFlagTypeOverrides = map[string]string{
	"gateway token create --limit":          "string",
	"gateway token update --limit":          "string",
	"gateway quotas reset-history --before": "integer",
}

func helpFlagTypeFor(path []string, name string) string {
	if typ, ok := helpFlagTypeOverrides[strings.Join(path, " ")+" --"+name]; ok {
		return typ
	}
	return helpFlagType(name)
}

func helpFlagSensitive(name string) bool {
	switch name {
	case "api-token", "token", "gateway-token", "gateway-token-file", "password", "secret":
		return true
	}
	return strings.Contains(name, "token") || strings.Contains(name, "secret")
}

func helpFlagEnv(name string) string {
	switch name {
	case "api-token":
		return "CRABBRO_API_TOKEN"
	case "no-interactive":
		return "CRABBRO_NO_PROMPT"
	case "gateway-token":
		return "CRABBRO_GATEWAY_TOKEN"
	}
	return ""
}

// helpFlagDefaultOverrides records defaults that differ from the type-based
// fallback for a specific command. Command defaults must never be hardcoded
// globally (for example `--limit` is 100 for requests list but 0 for
// gateway quotas reset-history, and `--apply` is true for rules from but false
// for rules draft).
var helpFlagDefaultOverrides = map[string]any{
	"requests list --limit":                 shared.DefaultRequestsListLimit,
	"gateway quotas reset-history --limit":  0,
	"gateway quotas reset-history --before": 0,
	"rules from --apply":                    true,
	"rules draft --apply":                   false,
	"rules from --action":                   "mock",
	"rules migrate --id":                    "migrated",
	"rules preview --method":                "GET",
	"rules preview --path":                  "/",
	"plugin list --format":                  "all",
	"plugin install --format":               "native",
	"plugin install --enable":               true,
	"plugin invoke --arguments":             "{}",
	"opencode install --enable":             true,
	"gateway usage --window":                "24h",
	"gateway preview --protocol":            "anthropic",
	"gateway lan on --addr":                 "0.0.0.0:23881",
	"gateway lan off --addr":                shared.DefaultGatewayAddr,
	"daemon start --proxy-addr":             shared.DefaultProxyAddr,
	"daemon start --gateway-addr":           shared.DefaultGatewayAddr,
	"daemon install-service --label":        defaultServiceLabel,
	"daemon uninstall-service --label":      defaultServiceLabel,
	"daemon service-status --label":         defaultServiceLabel,
}

func helpFlagDefault(path []string, name string) any {
	if v, ok := helpFlagDefaultOverrides[strings.Join(path, " ")+" --"+name]; ok {
		return v
	}
	switch helpFlagTypeFor(path, name) {
	case "bool":
		return false
	case "integer":
		return 0
	default:
		return ""
	}
}

func helpFlagRequired(path []string, name, desc string) bool {
	if strings.Contains(strings.ToLower(desc), "(required)") {
		return true
	}
	joined := strings.Join(path, " ")
	switch joined + " --" + name {
	case "rules test --fixture", "gateway preview --model", "plugin invoke --arguments":
		return true
	}
	return false
}

func versionText(asJSON bool) string {
	if asJSON {
		return fmt.Sprintf(`{"ok":true,"data":{"schema_version":1,"name":"crabbro","version":%q,"commit":%q}}`+"\n", version.Version, version.Commit)
	}
	return fmt.Sprintf("crabbro %s\n", version.String())
}
