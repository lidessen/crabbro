// Command crabbro is the CLI client for crabbrod. It communicates with
// the daemon over the control API (Unix domain socket or TCP) and provides
// commands for querying status, listing requests, and subscribing to events.
//
// Output defaults to JSON for agent consumption. Use --pretty for human-friendly
// output where available.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/lidessen/crabbro/internal/shared"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	// Global flags (must appear before the subcommand).
	udsPath := flag.String("uds-path", shared.DefaultUDSPath, "Unix domain socket path")
	tcpAddr := flag.String("tcp-addr", shared.DefaultTCPAddr, "TCP address fallback")
	apiToken := flag.String("api-token", "", "Control API bearer token (default: api.token next to the socket)")
	flag.Usage = printUsage
	flag.Parse()

	if flag.NArg() < 1 {
		printUsage()
		return nil
	}

	explicitUDS := false
	explicitTCP := false
	flag.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "uds-path":
			explicitUDS = true
		case "tcp-addr":
			explicitTCP = true
		}
	})
	cmd := flag.Arg(0)
	cfg := &clientConfig{
		UDSExplicit: explicitUDS,
		TCPExplicit: explicitTCP,
		UDS:         expandPath(*udsPath),
		TCP:         *tcpAddr,
		Token:       *apiToken,
	}

	switch cmd {
	case "status":
		return cmdStatus(cfg, flag.Args()[1:])
	case "doctor":
		return cmdDoctor(cfg, flag.Args()[1:])
	case "listen":
		return cmdListen(cfg, flag.Args()[1:])
	case "requests":
		return cmdRequests(cfg, flag.Args()[1:])
	case "rules":
		return cmdRules(cfg, flag.Args()[1:])
	case "mitm":
		return cmdMITM(cfg, flag.Args()[1:])
	case "daemon":
		return cmdDaemon(cfg, flag.Args()[1:])
	case "record":
		return cmdRecord(cfg, flag.Args()[1:])
	case "find":
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		return cmdFind(ctx, cfg, flag.Args()[1:])
	case "verify":
		return cmdVerify(cfg, flag.Args()[1:])
	case "decision":
		return cmdDecision(cfg, flag.Args()[1:])
	case "history":
		return cmdHistory(cfg, flag.Args()[1:])
	case "plugin":
		return cmdPlugin(cfg, flag.Args()[1:])
	case "opencode":
		return cmdOpenCode(cfg, flag.Args()[1:])
	case "secrets":
		return cmdSecrets(cfg, flag.Args()[1:])
	case "gateway":
		return cmdGateway(cfg, flag.Args()[1:])
	case "sources":
		return cmdSources(cfg, flag.Args()[1:])
	case "scope":
		return cmdScope(cfg, flag.Args()[1:])
	case "config":
		return cmdConfig(cfg, flag.Args()[1:])
	case "help", "--help", "-h":
		printUsage()
		return nil
	default:
		return fmt.Errorf("unknown command: %s", cmd)
	}
}

func printUsage() {
	fmt.Println(`Usage: crabbro <command> [options]

Commands:
  status                    Show daemon status
  doctor                    Check system setup and diagnose issues
    --fix                     Attempt to fix detected issues
    --pretty                  Human-readable output
  listen                    Subscribe to live events (SSE stream)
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
  rules create <file>       Create a rule from a JS file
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

Global options:
  --uds-path    Unix domain socket path (default: ~/.crabbro/proxy.sock)
  --tcp-addr    TCP address fallback (default: localhost:16379)
  --api-token   Bearer token for the TCP control API

Use "crabbro help" for more information.`)
}
