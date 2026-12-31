package main

import (
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/lidessen/crabbro/internal/version"
)

// helpNode is one entry in the CLI help tree. Root help and `help <path>` /
// / `<path> --help` are generated from this single tree.
type helpNode struct {
	name    string
	summary string
	usage   string
	flags   []string
	sub     []*helpNode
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

func buildHelpTree() *helpNode {
	root := &helpNode{name: "crabbro"}
	root.sub = []*helpNode{
		node("status", "Show daemon status.", "crabbro status [--pretty]", []string{"--pretty  Human-readable output"}),
		node("doctor", "Check system setup and diagnose issues.", "crabbro doctor [--fix] [--pretty]", []string{"--fix     Attempt to fix detected issues", "--pretty  Human-readable output"}),
		node("listen", "Subscribe to live events as NDJSON.", "crabbro listen", nil),
		node("requests", "Inspect captured requests.", "crabbro requests <list|get> [options]", nil,
			node("list", "List captured requests (alias: search).", "crabbro requests list [filters] [--pretty]", []string{"--method --host --path --status --query --tag --since --limit --pretty"}),
			node("search", "Alias of list.", "crabbro requests search [filters] [--pretty]", nil),
			node("get", "Get a single request by id or unique prefix (alias: show).", "crabbro requests get <id> [--include headers,body,rule-trace] [--pretty]", []string{"--include  Comma-separated: headers, body, rule-trace", "--pretty   Human-readable output"}),
			node("show", "Alias of get.", "crabbro requests show <id> [options]", nil),
		),
		node("rules", "Manage YAML rule pipelines.", "crabbro rules <command> [options]", nil,
			node("list", "List rules.", "crabbro rules list [--pretty]", []string{"--pretty  Human-readable output"}),
			node("diagnose", "Diagnose rule files.", "crabbro rules diagnose [--json]", []string{"--json  JSON output"}),
			node("validate", "Validate a rule YAML file.", "crabbro rules validate <file>", nil),
			node("migrate", "Wrap a legacy JavaScript rule as a run stage.", "crabbro rules migrate <file.js> [--id name]", []string{"--id  Rule id for the wrapper (default migrated)"}),
			node("preview", "Match rules without applying them.", "crabbro rules preview [--method GET] [--host H] [--path /]", []string{"--method  Request method", "--host    Host", "--path    Path"}),
			node("create", "Create a rule from a YAML file.", "crabbro rules create <file> [--name name] [--priority n]", []string{"--name      Rule name", "--priority  Rule priority"}),
			node("from", "Scaffold a rule from a captured request.", "crabbro rules from <request-id> [--action mock] [--name n] [--apply=false]", []string{"--action  mock, block, header, rewrite, or tag", "--name    Rule name", "--apply   Create the rule on the daemon (default true)"}),
			node("draft", "Ask the decision API to draft a rule.", "crabbro rules draft \"<text>\" [--from id] [--apply]", []string{"--from   Captured request id to use as context", "--apply  Create the drafted rule"}),
			node("get", "Get a rule's details.", "crabbro rules get <id> [--pretty]", []string{"--pretty  Human-readable output"}),
			node("enable", "Enable a rule.", "crabbro rules enable <id>", nil),
			node("disable", "Disable a rule.", "crabbro rules disable <id>", nil),
			node("delete", "Delete a rule.", "crabbro rules delete <id>", nil),
			node("test", "Test a rule against a fixture.", "crabbro rules test <file> --fixture <name> [--pretty]", []string{"--fixture  Fixture name (required)", "--pretty   Human-readable output"}),
			node("fixture", "Manage saved fixtures.", "crabbro rules fixture <save|list|delete> ...", nil,
				node("save", "Save a captured request as a fixture.", "crabbro rules fixture save <request-id> <name>", nil),
				node("list", "List saved fixtures.", "crabbro rules fixture list [--pretty]", []string{"--pretty  Human-readable output"}),
				node("delete", "Delete a fixture.", "crabbro rules fixture delete <name>", nil),
			),
		),
		node("mitm", "Enable and manage HTTPS MITM interception.", "crabbro mitm <command> [options]", nil,
			node("enable", "Enable HTTPS MITM interception.", "crabbro mitm enable", nil),
			node("disable", "Disable HTTPS MITM interception.", "crabbro mitm disable", nil),
			node("status", "Show MITM status and domain patterns.", "crabbro mitm status [--pretty]", []string{"--pretty  Human-readable output"}),
			node("cert", "Download the root CA certificate.", "crabbro mitm cert [--output <file>]", []string{"--output  Write the certificate to a file"}),
			node("install-ca", "Install the root CA into the system trust store.", "crabbro mitm install-ca", nil),
			node("uninstall-ca", "Remove the root CA from the system trust store.", "crabbro mitm uninstall-ca", nil),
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
			node("start", "Start crabbrod in the background.", "crabbro daemon start [options]", []string{"--proxy-addr --gateway-addr --mitm --mitm-allow --mitm-deny --gateway-token"}),
			node("stop", "Stop the background daemon.", "crabbro daemon stop", nil),
			node("install-service", "Install a per-user LaunchAgent.", "crabbro daemon install-service [--dry-run] [--no-load] [--json]", nil),
			node("uninstall-service", "Uninstall the per-user LaunchAgent.", "crabbro daemon uninstall-service [--no-unload] [--json]", nil),
			node("service-status", "Report LaunchAgent installation status.", "crabbro daemon service-status [--json]", nil),
		),
		node("record", "Open and manage recording sessions.", "crabbro record <start|stop|status>", nil,
			node("start", "Open a recording session.", "crabbro record start [--name name]", []string{"--name  Session name"}),
			node("stop", "Stop the current recording session.", "crabbro record stop", nil),
			node("status", "Show the current recording session.", "crabbro record status", nil),
		),
		node("find", "Natural-language search via the decision API.", "crabbro find \"<query>\" [--type T] [--initiator URL] [--pretty]", []string{"--type       Only flows of this resource type", "--initiator  Only flows with this initiator URL", "--pretty     Human-readable output"}),
		node("verify", "Replay captured requests.", "crabbro verify replay <request-id> [--expect-status N] [--expect-body-contains TEXT]", []string{"--expect-status         Expected HTTP status", "--expect-body-contains  Substring expected in the response body"}),
		node("decision", "Show decision API status.", "crabbro decision status", nil),
		node("history", "Inspect the SQLite history store.", "crabbro history <status|prune>", nil,
			node("status", "Show the SQLite history.", "crabbro history status", nil),
			node("prune", "Drop expired exchanges.", "crabbro history prune", nil),
		),
		node("plugin", "Manage installed plugins.", "crabbro plugin <install|list|inspect|tools|invoke|enable|disable|uninstall|instance|host>", nil,
			node("list", "List installed plugins.", "crabbro plugin list [--format all|native|opencode] [--pretty]", nil),
			node("install", "Install a plugin.", "crabbro plugin install <source> [--format native|opencode] [--trust] [--enable=true] [--pretty]", nil),
			node("inspect", "Inspect a plugin.", "crabbro plugin inspect <id> [--format native|opencode] [--pretty]", nil),
			node("enable", "Enable a plugin.", "crabbro plugin enable <id> [--format native|opencode] [--pretty]", nil),
			node("disable", "Disable a plugin.", "crabbro plugin disable <id> [--format native|opencode] [--pretty]", nil),
			node("uninstall", "Uninstall a plugin.", "crabbro plugin uninstall <id> [--format native|opencode] [--pretty]", nil),
			node("invoke", "Invoke a plugin tool.", "crabbro plugin invoke <plugin> <instance> <tool> --arguments <json>", nil),
			node("instance", "Manage plugin instances.", "crabbro plugin instance <add|list|enable|disable|remove> ...", nil,
				node("add", "Add a plugin instance.", "crabbro plugin instance add <plugin> <instance> [--config file]", nil),
				node("list", "List plugin instances.", "crabbro plugin instance list <plugin>", nil),
				node("enable", "Enable a plugin instance.", "crabbro plugin instance enable <plugin> <instance>", nil),
				node("disable", "Disable a plugin instance.", "crabbro plugin instance disable <plugin> <instance>", nil),
				node("remove", "Remove a plugin instance.", "crabbro plugin instance remove <plugin> <instance>", nil),
			),
			node("host", "Show plugin host info.", "crabbro plugin host", nil),
		),
		node("opencode", "Manage OpenCode-compatible providers.", "crabbro opencode <install|list|inspect|enable|disable|uninstall|models|accounts>", nil,
			node("install", "Install an OpenCode provider.", "crabbro opencode install <source> --trust [--enable=true] [--pretty]", nil),
			node("list", "List OpenCode providers.", "crabbro opencode list [--pretty]", nil),
			node("inspect", "Inspect an OpenCode provider.", "crabbro opencode inspect <id> [--pretty]", nil),
			node("enable", "Enable an OpenCode provider.", "crabbro opencode enable <id>", nil),
			node("disable", "Disable an OpenCode provider.", "crabbro opencode disable <id>", nil),
			node("uninstall", "Uninstall an OpenCode provider.", "crabbro opencode uninstall <id>", nil),
			node("models", "List provider models.", "crabbro opencode models <provider-or-id> [--plan <plan-id>] [--refresh] [--pretty]", nil),
			node("accounts", "List OpenCode accounts.", "crabbro opencode accounts [--pretty]", nil),
		),
		node("secrets", "Manage mode-0600 credentials under ~/.crabbro/secrets/.", "crabbro secrets <list|set|delete>", nil,
			node("list", "List stored secret names.", "crabbro secrets list [--pretty]", []string{"--pretty  Human-readable output"}),
			node("set", "Store or replace a secret from env or stdin.", "crabbro secrets set <name> [--from-env VAR]", []string{"--from-env  Read secret value from environment variable"}),
			node("delete", "Delete a stored secret.", "crabbro secrets delete <name>", nil),
		),
		node("gateway", "Control the LLM and Decision gateway.", "crabbro gateway <start|stop|status|lan|plans|providers|auth|routes|quotas|usage|token|why|cooldown-clear|preview|reload|client-env|offload>", nil,
			node("start", "Start the gateway listener.", "crabbro gateway start [--addr host:port] [--trusted-proxies list] [--restart] [--save] [--pretty]", nil),
			node("stop", "Stop the gateway listener.", "crabbro gateway stop [--pretty]", nil),
			node("status", "Show gateway status.", "crabbro gateway status [--pretty]", []string{"--pretty  Human-readable output"}),
			node("routes", "List gateway routes.", "crabbro gateway routes [--pretty]", []string{"--pretty  Human-readable output"}),
			node("plans", "Inspect or update gateway plans.", "crabbro gateway plans [show|set] [options] [--pretty]", []string{"--pretty  Human-readable output", "--refresh  Refresh provider quotas"},
				node("show", "Show one gateway plan.", "crabbro gateway plans show <plan> [--pretty]", nil),
				node("set", "Update gateway plan metadata.", "crabbro gateway plans set <plan> [options] [--pretty]", nil),
			),
			node("providers", "List gateway providers.", "crabbro gateway providers [--pretty]", []string{"--pretty  Human-readable output"}),
			node("usage", "Show gateway usage.", "crabbro gateway usage [--window 24h] [--plan id] [--client id] [--pretty]", nil),
			node("preview", "Dry-run the gateway router.", "crabbro gateway preview --model <model> [options] [--pretty]", nil),
			node("reload", "Reload gateway config.", "crabbro gateway reload", nil),
			node("why", "Explain a recorded gateway route.", "crabbro gateway why <request-id>", nil),
			node("cooldown-clear", "Clear an active plan cooldown.", "crabbro gateway cooldown-clear <plan>", nil),
			node("client-env", "Print client environment exports.", "crabbro gateway client-env <claude|codex> [--model target] [--base-url url] [--token token] [--json]", nil),
			node("lan", "Toggle persistent LAN exposure.", "crabbro gateway lan <on|off|status> [options]", nil,
				node("on", "Bind the gateway to LAN and save config.", "crabbro gateway lan on [--addr addr] [--port port] [--trusted-proxies list] [--json]", nil),
				node("off", "Revert the gateway to loopback-only.", "crabbro gateway lan off [--addr addr] [--json]", nil),
				node("status", "Show live and saved LAN status.", "crabbro gateway lan status [--json]", nil),
			),
			node("quotas", "Inspect and reset provider quotas.", "crabbro gateway quotas [trend] [--json]\n  crabbro gateway quotas refresh\n  crabbro gateway quotas reset <plan> [--scope scope] [--dry-run] [--pretty]\n  crabbro gateway quotas reset-history [--plan id] [--before id] [--limit n] [--json]\n  crabbro gateway quotas reset-guards [list | clear <id>] [--json]", nil,
				node("trend", "Show quota trend table.", "crabbro gateway quotas trend [--json]", nil),
				node("refresh", "Refresh provider quotas.", "crabbro gateway quotas refresh", nil),
				node("reset", "Reset a plan quota.", "crabbro gateway quotas reset <plan> [--scope scope] [--dry-run] [--pretty]", nil),
				node("reset-history", "Show quota reset history.", "crabbro gateway quotas reset-history [--plan id] [--before id] [--limit n] [--json]", nil),
				node("reset-guards", "List or clear reset guards.", "crabbro gateway quotas reset-guards [list | clear <id>] [--json]", nil),
			),
			node("token", "Manage scoped gateway access tokens.", "crabbro gateway token <list|show|create|update|enable|disable|rotate|revoke> [options]", nil,
				node("list", "List named gateway access tokens.", "crabbro gateway token list [--json]", nil),
				node("show", "Show token metadata and usage.", "crabbro gateway token show <id> [--json]", nil),
				node("create", "Create a scoped gateway token.", "crabbro gateway token create <id> [options]", nil),
				node("update", "Update a gateway token.", "crabbro gateway token update <id> [options]", nil),
				node("enable", "Enable a gateway token.", "crabbro gateway token enable <id> [--json]", nil),
				node("disable", "Disable a gateway token.", "crabbro gateway token disable <id> [--json]", nil),
				node("rotate", "Rotate a gateway token secret.", "crabbro gateway token rotate <id> [--json]", nil),
				node("revoke", "Revoke a gateway token.", "crabbro gateway token revoke <id> [--json]", nil),
			),
			node("auth", "Manage gateway account authentication.", "crabbro gateway auth <providers|login|status|logout> [options]", nil,
				node("providers", "List providers.", "crabbro gateway auth providers [--pretty]", nil),
				node("login", "Authenticate a provider or plan.", "crabbro gateway auth login [provider-or-plan] [--method oauth|api-key] [--plan plan-id] [--stdin] [--no-browser] [--pretty] [--yes]", nil),
				node("status", "Show authentication status.", "crabbro gateway auth status [--pretty]", nil),
				node("logout", "Remove authentication for a plan.", "crabbro gateway auth logout <plan-id>", nil),
			),
			node("offload", "Manage Claude Code offload readiness.", "crabbro gateway offload [status [--pretty]|setup-claude|enable [rule-id]|disable [rule-id]]", nil,
				node("status", "Show offload readiness.", "crabbro gateway offload status [--pretty]", nil),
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
	return root
}

var helpTree = buildHelpTree()

// resolveHelpPath walks the help tree along non-flag tokens and returns the
// deepest matching node, the matched path, and any unmatched leading token.
func resolveHelpPath(tokens []string) (node *helpNode, path []string, unknown string) {
	node = helpTree
	for _, tok := range tokens {
		if strings.HasPrefix(tok, "-") {
			break
		}
		next := node.child(tok)
		if next == nil {
			unknown = tok
			break
		}
		node = next
		path = append(path, tok)
	}
	return node, path, unknown
}

func renderHelpNode(w io.Writer, n *helpNode, path []string) {
	if len(path) == 0 {
		fmt.Fprint(w, rootHelpText())
		return
	}
	fmt.Fprintf(w, "Usage: %s\n", n.usage)
	if n.summary != "" {
		fmt.Fprintf(w, "\n%s\n", n.summary)
	}
	if len(n.flags) > 0 {
		fmt.Fprintln(w, "\nOptions:")
		for _, f := range n.flags {
			fmt.Fprintf(w, "  %s\n", f)
		}
	}
	if len(n.sub) > 0 {
		fmt.Fprintln(w, "\nSubcommands:")
		subs := append([]*helpNode(nil), n.sub...)
		sort.SliceStable(subs, func(i, j int) bool { return subs[i].name < subs[j].name })
		for _, c := range subs {
			fmt.Fprintf(w, "  %-18s %s\n", c.name, c.summary)
		}
	}
	fmt.Fprintf(w, "\nRun 'crabbro help %s' for detailed usage. Global flags --json/--pretty/--color/--no-interactive are accepted before or after the command.\n", strings.Join(path, " "))
}

// helpForPath resolves a help path and returns the node and canonical path.
// unknownToken is the first unrecognized command token, if any.
func helpForPath(tokens []string) (node *helpNode, path []string, unknownToken string) {
	return resolveHelpPath(tokens)
}

func rootHelpText() string {
	return `crabbro: CLI client for crabbrod (default output: JSON; --pretty for human-readable, --json to force JSON)
Usage: crabbro <command> [options]

Commands:
  status                    Show daemon status
  doctor                    Check system setup and diagnose issues
    --fix                     Attempt to fix detected issues
    --pretty                  Human-readable output
  listen                    Subscribe to live events (SSE stream / NDJSON)
  daemon start              Start crabbrod in the background
  daemon stop               Stop the background daemon
  record start [--name]     Open a recording session
  record stop               Stop the current recording session
  record status             Show the current recording session
  requests list             List captured requests
    --method --host --path --status --query --tag --since --limit
  requests search           Same filters as list
  requests get <id>         Get a single request (prefix ok if unique)
  requests show <id>        Alias of get
  find "<query>"            Natural-language search via Jev or OpenAI
  verify replay <id>        Replay a captured request through the proxy
  decision status           Show whether a decision API is configured
  history status            Show the SQLite history
  history prune             Drop expired exchanges
  sources list              List apps and pages the proxy has seen
  scope status              Show the session view filter
  scope pick|omit|off|on|reset|bypass
  plugin list [--format all|native|opencode] [--pretty]
                            List installed plugins (does not start a worker)
  plugin install <source> [--format native|opencode] [--trust] [--enable=true] [--pretty]
                            Install a native or OpenCode-compatible plugin
  plugin inspect <id> [--format native|opencode] [--pretty]
                            Inspect a plugin (starts worker for native plugins)
  plugin enable|disable|uninstall <id> [--format native|opencode] [--pretty]
                            Manage an installed plugin
  plugin invoke <p> <i> <t> Call a tool
  opencode <install|list|inspect|enable|disable|uninstall|models|accounts>
                            Manage trusted OpenCode v1 providers
  secrets list|set|delete   Manage mode-0600 credentials under ~/.crabbro/secrets/
  gateway start [--addr <host:port>] [--restart] [--save] [--pretty]  Start the gateway
  gateway stop [--pretty]   Stop the gateway
  gateway lan <on|off|status>  Toggle persistent LAN exposure in config.yaml
  gateway token <list|show|create|update|enable|disable|rotate|revoke>
                            Manage scoped gateway access tokens (stored in usage.db)
  gateway status|plans|routes    Inspect multi-protocol LLM & Decision gateway
  gateway auth <login|status|logout>  Manage gateway account authentication
  gateway usage|preview|reload  View quota usage, dry-run router, or reload config
  gateway offload [status|setup-claude|enable|disable]  Manage offload readiness
  gateway why <request-id>  Explain a recorded gateway route
  gateway cooldown-clear <plan> Clear an active plan cooldown
  config list|get|set|unset|path  Manage persistent daemon settings (~/.crabbro/config.yaml)
  config status|draft|validate|commit|discard  Manage declarative YAML files and drafts
  rules list                List rules
  rules diagnose [--json]   Diagnose rule files
  rules validate <file>     Check a YAML rule without loading it
  rules migrate <file.js>   Wrap a legacy script as a run stage
  rules preview             Match rules without applying them
  rules create <file>       Create a rule from a YAML file
  rules from <id>           Scaffold a rule from a captured request
  rules draft "<text>"      Ask the decision API to draft a rule
  rules get <id>            Get a rule's details
  rules enable <id>         Enable a rule
  rules disable <id>        Disable a rule
  rules delete <id>         Delete a rule
  rules test <file>         Test a rule script against a fixture
    --fixture <name>          Fixture name (required)
    --pretty                  Human-readable output
  rules fixture save ...    Save a captured request as a fixture
  rules fixture list        List saved fixtures
  rules fixture delete      Delete a fixture
  mitm enable               Enable HTTPS MITM interception
  mitm disable              Disable HTTPS MITM interception
  mitm status               Show MITM status and domain patterns
  mitm cert [--output <file>] Download the root CA certificate
  mitm install-ca           Install the root CA into the system trust store
  mitm uninstall-ca         Remove the root CA from the system trust store
  mitm allow list           List allowed domain patterns
  mitm allow add <pattern>  Add a domain to the allowlist
  mitm allow remove <pattern> Remove a domain from the allowlist
  mitm deny list            List denied domain patterns
  mitm deny add <pattern>   Add a domain to the denylist
  mitm deny remove <pattern> Remove a domain from the denylist

Global options (accepted before or after the command):
  --uds-path <path>         Unix domain socket path (default: ~/.crabbro/proxy.sock)
  --tcp-addr <host:port>    TCP address fallback (default: localhost:16379)
  --api-token <token>       Bearer token for the TCP control API
  --json                    Force machine-readable JSON output
  --pretty                  Human-readable output where supported
  --color <auto|always|never>  Color policy (--json always disables color)
  --no-interactive          Disable prompts and interactive UI
  -h, --help                Show help
  --version                 Show version

Exit codes:
  0    success
  1    runtime failure
  2    usage error (unknown command, unknown flag, missing argument)
  130  interrupted by SIGINT
  143  terminated by SIGTERM

Use "crabbro help <command>" or "crabbro <command> --help" for command details.`
}

func versionText(asJSON bool) string {
	if asJSON {
		return fmt.Sprintf(`{"ok":true,"data":{"name":"crabbro","version":%q,"commit":%q}}`+"\n", version.Version, version.Commit)
	}
	return fmt.Sprintf("crabbro %s\n", version.String())
}
