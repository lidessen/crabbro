// Command crabbro is the CLI client for crabbrod. It communicates with
// the daemon over the control API (Unix domain socket or TCP) and provides
// commands for querying status, listing requests, and subscribing to events.
//
// Output defaults to JSON for agent consumption. Use --pretty for human-friendly
// output where available, or --json to explicitly select machine output.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strconv"
	"strings"

	"github.com/lidessen/crabbro/internal/shared"
)

func main() {
	os.Exit(runMain())
}

// runMain installs early signal handling and the panic terminal-restore guard,
// then delegates to the dependency-injectable Main entry point.
func runMain() (code int) {
	installEarlySignalHandler()
	defer func() {
		if recovered := recover(); recovered != nil {
			_ = terminalGuard.restoreAll()
			fmt.Fprintf(os.Stderr, "error: internal error: %v\n", recovered)
			code = exitRuntime
		}
	}()
	code = Main(os.Args[1:], DefaultDeps())
	_ = terminalGuard.restoreAll()
	if sigCode := signalExitCode(); sigCode != 0 {
		return sigCode
	}
	return code
}

// Main is the dependency-injectable CLI entry point. It parses global flags,
// dispatches the command, renders output/errors, and returns the process exit
// code without terminating the process itself.
func Main(args []string, deps Deps) int {
	mainMu.Lock()
	defer mainMu.Unlock()

	prevStreams := activeStreams.Swap(&streamSet{in: deps.Stdin, out: deps.Stdout, err: deps.Stderr})
	defer activeStreams.Store(prevStreams)

	restoreRun := installRunState(deps)
	defer restoreRun()

	opts, rest, scanErr := scanGlobals(args)
	if scanErr == nil {
		if rej := rejectPlaintextFlag(args, "api-token", "--api-token-file <path> or the CRABBRO_API_TOKEN environment variable"); rej != nil {
			if ce, ok := rej.(*cliError); ok {
				scanErr = ce
			} else {
				scanErr = usageErrorf("usage.invalid_arguments", "%s", rej.Error())
			}
		}
	}
	cfg := &clientConfig{
		UDSExplicit:       opts.udsExplicit,
		TCPExplicit:       opts.tcpExplicit,
		UDS:               expandPath(opts.udsPath),
		TCP:               opts.tcpAddr,
		TokenFile:         opts.apiTokenFile,
		TokenFileExplicit: opts.apiTokenFileExplicit,
		JSONExplicit:      opts.json,
		Pretty:            opts.pretty,
		NoInteractive:     opts.noInteractive,
		Color:             opts.color,
	}
	setCLIGateFlags(opts.json, opts.noInteractive)

	if scanErr == nil && opts.apiTokenFileExplicit && strings.TrimSpace(opts.apiTokenFile) == "" {
		scanErr = usageError("usage.invalid_value", "--api-token-file requires a non-empty path", "Pass --api-token-file <path>.")
	}

	// Handle early-exit global flags before any command executes. Help wins
	// over version; both are offline, side-effect-free, and read no config.
	if scanErr == nil && opts.help {
		return writeHelpResult(cfg, rest, opts.helpDetailed)
	}
	if scanErr == nil && opts.version {
		_, _ = io.WriteString(cmdStdout(), versionText(cfg.machineOutput()))
		return exitOK
	}

	var err error
	command := ""
	if scanErr != nil {
		err = scanErr
	} else {
		rest = stripLeadingTerminator(rest)
		if len(rest) == 0 {
			_, _ = io.WriteString(cmdStdout(), helpOutputFor(nil, cfg, true))
			return exitOK
		}
		command = rest[0]
		if command == "help" {
			return writeHelpResult(cfg, append([]string{"help"}, rest[1:]...), true)
		}
		if command == "version" {
			err = runVersionCommand(cfg, rest[1:])
		} else {
			// Stage 2: resolve the default control socket path only after the
			// stage-1 pre-scan and help/version early exits, so no environment
			// or configuration is read for stage-1 outcomes or help.
			if cfg.UDS == "" && !opts.udsExplicit {
				cfg.UDS = expandPath(shared.DefaultUDSPathForHome())
			}
			err = dispatchCommand(cfg, command, rest[1:])
		}
	}

	if sig := commandSignal(); sig != nil {
		err = newSignalError(sig)
	} else if sigErr := lastSignalError(); sigErr != nil {
		err = sigErr
	}
	if err == nil || errors.Is(err, errHelpRequested) {
		return exitOK
	}

	exitCode := exitCodeForError(err)
	payload := describeError(err, exitCode, collectErrorSecrets(cfg))
	if cfg.machineOutput() {
		if command == "listen" {
			// Listen is a streaming contract: every failure ends with one
			// NDJSON terminal error record and a non-zero exit code.
			writeNDJSONError(cmdStdout(), payload)
		} else {
			writeErrorEnvelope(cmdStdout(), payload)
		}
	} else {
		// Human mode keeps stdout for data only; diagnostics go to stderr.
		fmt.Fprintf(cmdStderr(), "error: %s\n", humanText(payload.Message))
		if payload.Hint != "" {
			fmt.Fprintf(cmdStderr(), "hint: %s\n", humanText(payload.Hint))
		}
		if exitCode == exitUsage {
			fmt.Fprintln(cmdStderr(), "Usage: crabbro <command> [options]")
		}
	}
	return exitCode
}

func writeNDJSONError(w io.Writer, payload errorPayload) {
	enc := json.NewEncoder(w)
	_ = enc.Encode(struct {
		Type  string       `json:"type"`
		OK    bool         `json:"ok"`
		Error errorPayload `json:"error"`
	}{Type: "error", OK: false, Error: payload})
}

func runVersionCommand(cfg *clientConfig, args []string) error {
	for _, a := range args {
		if strings.HasPrefix(a, "-") {
			return flagUsageError(fmt.Errorf("flag provided but not defined: %s", a))
		}
	}
	if len(args) != 0 {
		return usageErrorf("usage.invalid_arguments", "version takes no arguments")
	}
	_, _ = io.WriteString(cmdStdout(), versionText(cfg.machineOutput()))
	return nil
}

// writeHelpResult renders root or command help for `help [path]` and
// `<command> --help`. Unknown command tokens are usage errors (exit 2).
func writeHelpResult(cfg *clientConfig, rest []string, detailed bool) int {
	tokens := append([]string(nil), rest...)
	if len(tokens) > 0 && tokens[0] == "help" {
		tokens = tokens[1:]
	}
	// `help` itself accepts no unknown flags; global flags were pre-scanned.
	var unknownFlag string
	clean := make([]string, 0, len(tokens))
	for _, tok := range tokens {
		if strings.HasPrefix(tok, "-") {
			if unknownFlag == "" {
				unknownFlag = tok
			}
			continue
		}
		clean = append(clean, tok)
	}
	var err error
	if unknownFlag != "" {
		err = flagUsageError(fmt.Errorf("flag provided but not defined: %s", unknownFlag))
	} else {
		node, path, unknown := resolveHelpPath(clean)
		if unknown != "" {
			err = unknownCommandError(strings.Join(path, " "), unknown, helpChildNames(node))
			if len(path) == 0 {
				err = unknownCommandError("", unknown, topLevelCommandNames())
			}
		} else {
			_, _ = io.WriteString(cmdStdout(), helpOutputFor(node, cfg, detailed))
			return exitOK
		}
	}
	exitCode := exitCodeForError(err)
	payload := describeError(err, exitCode, collectErrorSecrets(cfg))
	if cfg.machineOutput() {
		writeErrorEnvelope(cmdStdout(), payload)
	} else {
		fmt.Fprintf(cmdStderr(), "error: %s\n", humanText(payload.Message))
		if payload.Hint != "" {
			fmt.Fprintf(cmdStderr(), "hint: %s\n", humanText(payload.Hint))
		}
		if exitCode == exitUsage {
			fmt.Fprintln(cmdStderr(), "Usage: crabbro <command> [options]")
		}
	}
	return exitCode
}

func helpOutputFor(node *helpNode, cfg *clientConfig, detailed bool) string {
	if cfg != nil && cfg.JSONExplicit {
		return helpJSON(node)
	}
	if node == nil || node == helpTree {
		return rootHelpTextFor(detailed)
	}
	var b strings.Builder
	renderHelpNode(&b, node, helpPath(node), detailed)
	return b.String()
}

func helpPath(target *helpNode) []string {
	if target == nil || target == helpTree {
		return nil
	}
	var walk func(n *helpNode, path []string) []string
	walk = func(n *helpNode, path []string) []string {
		for _, c := range n.sub {
			p := append(append([]string(nil), path...), c.name)
			if c == target {
				return p
			}
			if found := walk(c, p); found != nil {
				return found
			}
		}
		return nil
	}
	return walk(helpTree, nil)
}

type helpArgJSON struct {
	Name        string `json:"name"`
	Type        string `json:"type"`
	Required    bool   `json:"required"`
	Variadic    bool   `json:"variadic"`
	Description string `json:"description,omitempty"`
}

type helpFlagRef struct {
	Path  []string   `json:"path"`
	Flags []flagJSON `json:"flags"`
}

type helpCommandJSON struct {
	Path             []string          `json:"path"`
	Summary          string            `json:"summary"`
	Usage            string            `json:"usage"`
	Args             []helpArgJSON     `json:"args"`
	Flags            []flagJSON        `json:"flags"`
	Aliases          []string          `json:"aliases"`
	Deprecated       any               `json:"deprecated"`
	ExitCodes        []int             `json:"exit_codes"`
	Streaming        *bool             `json:"streaming,omitempty"`
	ExitMode         string            `json:"exit_mode,omitempty"`
	PrefixResolution *bool             `json:"prefix_resolution,omitempty"`
	Interactive      string            `json:"interactive,omitempty"`
	Subcommands      []helpCommandJSON `json:"subcommands,omitempty"`
}

var helpInteractivePaths = map[string]string{
	"secrets set":              "inline",
	"gateway auth login":       "inline",
	"rules delete":             "inline",
	"rules fixture delete":     "inline",
	"mitm install-ca":          "inline",
	"mitm uninstall-ca":        "inline",
	"history prune":            "inline",
	"plugin uninstall":         "inline",
	"plugin instance remove":   "inline",
	"opencode uninstall":       "inline",
	"secrets delete":           "inline",
	"gateway token revoke":     "inline",
	"daemon uninstall-service": "inline",
}

var helpExitCodeTable = map[string]string{
	"0":   "success",
	"1":   "runtime failure",
	"2":   "usage or argument error",
	"130": "interrupted by SIGINT",
	"143": "terminated by SIGTERM",
}

// helpUsageTokens splits the first usage line into placeholder/flag tokens,
// keeping bracketed groups (including nested brackets) and quoted placeholders
// together so a flag and its value are never confused with positionals.
func helpUsageTokens(usage string) []string {
	line := strings.TrimSpace(strings.SplitN(usage, "\n", 2)[0])
	var tokens []string
	for i := 0; i < len(line); {
		for i < len(line) && (line[i] == ' ' || line[i] == '\t') {
			i++
		}
		if i >= len(line) {
			break
		}
		start := i
		depth := 0
		var quote byte
		for i < len(line) {
			c := line[i]
			if quote != 0 {
				if c == quote {
					quote = 0
				}
				i++
				continue
			}
			switch c {
			case '"', '\'':
				quote = c
				i++
				continue
			case '[', '<':
				depth++
				i++
				continue
			case ']', '>':
				if depth > 0 {
					depth--
				}
				i++
				continue
			}
			if depth == 0 && (c == ' ' || c == '\t') {
				break
			}
			i++
		}
		tokens = append(tokens, line[start:i])
	}
	return tokens
}

func helpArgsForUsage(usage string) []helpArgJSON {
	args := []helpArgJSON{}
	seen := map[string]bool{}
	expectFlagValue := false
	for _, tok := range helpUsageTokens(usage) {
		if expectFlagValue {
			// A flag's value placeholder (for example `--fixture <name>`) is
			// not a positional argument.
			expectFlagValue = false
			continue
		}
		if strings.HasPrefix(tok, "-") {
			if !strings.Contains(tok, "=") {
				expectFlagValue = true
			}
			continue
		}
		raw := strings.Trim(tok, "\"'")
		required := true
		switch {
		case strings.HasPrefix(raw, "[") && strings.HasSuffix(raw, "]"):
			required = false
			raw = raw[1 : len(raw)-1]
		case strings.HasPrefix(raw, "<") && strings.HasSuffix(raw, ">"):
			raw = raw[1 : len(raw)-1]
		default:
			continue
		}
		raw = strings.TrimSpace(raw)
		if raw == "" || strings.HasPrefix(raw, "-") || strings.Contains(raw, "|") ||
			strings.Contains(raw, " ") || strings.Contains(raw, "[") || strings.Contains(raw, "]") ||
			raw == "options" || raw == "filters" || raw == "expr..." {
			continue
		}
		name := strings.TrimSuffix(strings.TrimSuffix(raw, "..."), " expr")
		variadic := strings.HasSuffix(raw, "...")
		if strings.Contains(raw, "command") || strings.Contains(raw, "path") || seen[name] {
			continue
		}
		seen[name] = true
		args = append(args, helpArgJSON{Name: name, Type: "string", Required: required, Variadic: variadic})
	}
	return args
}

func helpCommandForNode(n *helpNode, path []string) helpCommandJSON {
	joined := strings.Join(path, " ")
	args := helpArgsForUsage(n.usage)
	if len(n.sub) > 0 && len(args) > 0 {
		// A bracketed word in a group usage line such as `gateway quotas
		// [trend]` names a subcommand, not a positional argument.
		children := make(map[string]bool, len(n.sub))
		for _, c := range n.sub {
			children[c.name] = true
		}
		filtered := args[:0]
		for _, a := range args {
			if !children[a.Name] {
				filtered = append(filtered, a)
			}
		}
		args = filtered
	}
	cmd := helpCommandJSON{
		Path:       append([]string(nil), path...),
		Summary:    n.summary,
		Usage:      n.usage,
		Args:       args,
		Flags:      parseHelpFlagsFor(n, path, n.flags),
		Aliases:    helpAliasesForPath(joined),
		Deprecated: nil,
		ExitCodes:  []int{0, 1, 2},
	}
	if joined == "listen" {
		streaming := true
		cmd.Streaming = &streaming
		cmd.ExitCodes = []int{0, 1, 2, 130, 143}
	}
	if joined == "requests get" || joined == "gateway why" {
		prefix := true
		cmd.PrefixResolution = &prefix
	}
	if mode, ok := helpInteractivePaths[joined]; ok {
		cmd.Interactive = mode
	}
	return cmd
}

func helpJSON(node *helpNode) string {
	if node == nil {
		node = helpTree
	}
	rootVersion := versionTextValue()
	globalFlagNames := []string{"--uds-path", "--tcp-addr", "--api-token", "--api-token-file", "--json", "--pretty", "--color", "--no-interactive", "--help", "-h", "--version"}
	globalFlagLines := []string{
		"--uds-path  Unix domain socket path",
		"--tcp-addr  TCP address fallback",
		"--api-token  Bearer token (sensitive; rejected on argv)",
		"--api-token-file  Path to mode-0600 bearer token file",
		"--json  Force machine-readable JSON output",
		"--pretty  Human-readable output where supported",
		"--color  Color policy: auto, always, or never",
		"--no-interactive  Disable prompts and interactive UI",
		"--help  Show detailed help",
		"-h  Show concise help",
		"--version  Show version",
	}
	globalFlagDefs := parseHelpFlagsFor(nil, nil, globalFlagLines)
	for i := range globalFlagDefs {
		if globalFlagDefs[i].Name == "--color" {
			globalFlagDefs[i].Type = "string"
			globalFlagDefs[i].Default = "auto"
		}
		if globalFlagDefs[i].Name == "--api-token-file" {
			globalFlagDefs[i].Env = "CRABBRO_API_TOKEN"
			globalFlagDefs[i].Default = ""
		}
		if globalFlagDefs[i].Name == "--uds-path" {
			globalFlagDefs[i].Env = "CRABBRO_HOME"
		}
	}

	doc := map[string]any{
		"schema_version":      1,
		"name":                "crabbro",
		"version":             rootVersion,
		"global_flags":        globalFlagNames,
		"global_flag_details": globalFlagDefs,
		// Global exit codes use a distinct field name so `exit_codes` keeps
		// one JSON type everywhere: an array on each command.
		"global_exit_codes": helpExitCodeTable,
	}
	if node == helpTree {
		cmds := []helpCommandJSON{}
		var flatten func(n *helpNode, prefix []string)
		flatten = func(n *helpNode, prefix []string) {
			for _, c := range n.sub {
				path := append(append([]string(nil), prefix...), c.name)
				cmds = append(cmds, helpCommandForNode(c, path))
				flatten(c, path)
			}
		}
		flatten(helpTree, nil)
		doc["commands"] = cmds
	} else {
		path := helpPath(node)
		cmd := helpCommandForNode(node, path)
		// Preserve the node-level shape used by `help <command> --json` while
		// exposing the same command metadata as the root command list.
		doc["path"] = path
		doc["summary"] = node.summary
		doc["usage"] = node.usage
		doc["args"] = cmd.Args
		doc["flags"] = cmd.Flags
		doc["aliases"] = cmd.Aliases
		doc["deprecated"] = cmd.Deprecated
		doc["exit_codes"] = cmd.ExitCodes
		if cmd.Streaming != nil {
			doc["streaming"] = *cmd.Streaming
		}
		if cmd.PrefixResolution != nil {
			doc["prefix_resolution"] = *cmd.PrefixResolution
		}
		if cmd.Interactive != "" {
			doc["interactive"] = cmd.Interactive
		}
		subs := []helpCommandJSON{}
		for _, c := range node.sub {
			subPath := append(append([]string(nil), path...), c.name)
			subs = append(subs, helpCommandForNode(c, subPath))
		}
		doc["subcommands"] = subs
		doc["commands"] = subs
	}
	b, err := json.MarshalIndent(map[string]any{"ok": true, "data": doc}, "", "  ")
	if err != nil {
		return "{}\n"
	}
	return string(b) + "\n"
}
func versionTextValue() string {
	return strings.TrimSpace(strings.TrimPrefix(versionText(false), "crabbro "))
}

func dispatchCommand(cfg *clientConfig, command string, args []string) error {
	switch command {
	case "status":
		return cmdStatus(cfg, args)
	case "doctor":
		return cmdDoctor(cfg, args)
	case "listen":
		return cmdListen(cfg, args)
	case "requests":
		return cmdRequests(cfg, args)
	case "rules":
		return cmdRules(cfg, args)
	case "mitm":
		return cmdMITM(cfg, args)
	case "daemon":
		return cmdDaemon(cfg, args)
	case "record":
		return cmdRecord(cfg, args)
	case "find":
		return cmdFind(commandContext(), cfg, args)
	case "verify":
		return cmdVerify(cfg, args)
	case "decision":
		return cmdDecision(cfg, args)
	case "history":
		return cmdHistory(cfg, args)
	case "plugin":
		return cmdPlugin(cfg, args)
	case "opencode":
		return cmdOpenCode(cfg, args)
	case "secrets":
		return cmdSecrets(cfg, args)
	case "gateway":
		return cmdGateway(cfg, args)
	case "sources":
		return cmdSources(cfg, args)
	case "scope":
		return cmdScope(cfg, args)
	case "config":
		return cmdConfig(cfg, args)
	default:
		if strings.HasPrefix(command, "-") {
			return flagUsageError(fmt.Errorf("flag provided but not defined: %s", command))
		}
		return unknownCommandError("", command, topLevelCommandNames())
	}
}

func topLevelCommandNames() []string {
	names := make([]string, 0, len(helpTree.sub))
	for _, c := range helpTree.sub {
		names = append(names, c.name)
	}
	sort.Strings(names)
	return names
}

func helpChildNames(n *helpNode) []string {
	if n == nil {
		return nil
	}
	names := make([]string, 0, len(n.sub))
	for _, c := range n.sub {
		names = append(names, c.name)
	}
	sort.Strings(names)
	return names
}

func unknownCommandError(group, name string, candidates []string) *cliError {
	if strings.HasPrefix(name, "-") {
		flagName := name
		if strings.HasPrefix(flagName, "--") {
			flagName = flagName[1:]
		}
		return flagUsageError(fmt.Errorf("flag provided but not defined: %s", flagName))
	}
	subject := fmt.Sprintf("unknown command %q", name)
	if group != "" {
		subject = fmt.Sprintf("unknown %s command %q", group, name)
	}
	hint := "Run 'crabbro help' for available commands."
	if suggestion := closestCommand(name, candidates); suggestion != "" {
		hint = fmt.Sprintf("Did you mean %q? Run 'crabbro help' for available commands.", suggestion)
	}
	return &cliError{
		Code:     "usage.unknown_command",
		Message:  subject,
		Hint:     hint,
		Details:  map[string]any{"command": name},
		ExitCode: exitUsage,
	}
}

func closestCommand(name string, candidates []string) string {
	best, bestDist := "", 3
	for _, c := range candidates {
		d := editDistance(strings.ToLower(name), strings.ToLower(c))
		if d < bestDist {
			best, bestDist = c, d
		}
	}
	if bestDist <= 2 {
		return best
	}
	return ""
}

func editDistance(a, b string) int {
	ar, br := []rune(a), []rune(b)
	prev := make([]int, len(br)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(ar); i++ {
		cur := make([]int, len(br)+1)
		cur[0] = i
		for j := 1; j <= len(br); j++ {
			cost := 1
			if ar[i-1] == br[j-1] {
				cost = 0
			}
			cur[j] = min(cur[j-1]+1, min(prev[j]+1, prev[j-1]+cost))
		}
		prev = cur
	}
	return prev[len(br)]
}

type globalOptions struct {
	udsPath              string
	tcpAddr              string
	apiTokenFile         string
	apiTokenFileExplicit bool
	udsExplicit          bool
	tcpExplicit          bool
	json                 bool
	pretty               bool
	noInteractive        bool
	help                 bool
	helpDetailed         bool
	version              bool
	color                string
}

// scanGlobals pre-scans global flags anywhere before "--". Recognized global
// flags are removed from the returned command arguments. Scanning never reads
// environment or configuration state: default paths such as the UDS path are
// resolved in stage 2 after the pre-scan.
func scanGlobals(args []string) (globalOptions, []string, *cliError) {
	opts := globalOptions{
		tcpAddr: shared.DefaultTCPAddr,
		color:   "auto",
	}
	rest := make([]string, 0, len(args))
	var firstErr *cliError
	setErr := func(err *cliError) {
		if firstErr == nil {
			firstErr = err
		}
	}
	terminated := false
	currentNode := helpTree
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if terminated {
			rest = append(rest, arg)
			continue
		}
		if arg == "--" {
			terminated = true
			rest = append(rest, arg)
			continue
		}
		name, val, hasVal := splitFlagToken(arg)
		if name == "" {
			rest = append(rest, arg)
			if currentNode != nil {
				if child := currentNode.child(arg); child != nil {
					currentNode = child
				} else if child := helpAliasChild(currentNode, arg); child != nil {
					currentNode = child
				}
			}
			continue
		}
		takeValue := func(flagName string) (string, bool) {
			if hasVal {
				return val, true
			}
			if i+1 >= len(args) {
				setErr(flagUsageError(fmt.Errorf("flag needs an argument: -%s", flagName)))
				return "", false
			}
			i++
			return args[i], true
		}
		takeBool := func(flagName string) bool {
			if !hasVal {
				return true
			}
			parsed, err := strconv.ParseBool(val)
			if err != nil {
				setErr(usageError("usage.invalid_value", fmt.Sprintf("invalid boolean value %q for -%s", val, flagName), "Run 'crabbro help' for usage."))
				return false
			}
			return parsed
		}
		switch name {
		case "uds-path":
			if v, ok := takeValue(name); ok {
				opts.udsPath = v
				opts.udsExplicit = true
			}
		case "tcp-addr":
			if v, ok := takeValue(name); ok {
				opts.tcpAddr = v
				opts.tcpExplicit = true
			}
		case "api-token":
			// Plaintext credentials are rejected before scanning; consume the
			// value so it is never mistaken for a command or global flag.
			_, _ = takeValue(name)
		case "api-token-file":
			opts.apiTokenFileExplicit = true
			if v, ok := takeValue(name); ok {
				opts.apiTokenFile = v
			}
		case "color":
			v, ok := takeValue(name)
			if !ok {
				continue
			}
			switch v {
			case "auto", "always", "never":
				opts.color = v
			default:
				setErr(usageError("usage.invalid_value", fmt.Sprintf("invalid value %q for -color: expected auto, always, or never", v), "Pass --color auto|always|never."))
			}
		case "json":
			if takeBool(name) {
				opts.json = true
			}
		case "pretty":
			if takeBool(name) {
				opts.pretty = true
			}
		case "no-interactive":
			if takeBool(name) {
				opts.noInteractive = true
			}
		case "help":
			if takeBool(name) {
				opts.help = true
				opts.helpDetailed = true
			}
		case "h":
			if takeBool(name) {
				opts.help = true
			}
		case "version":
			if takeBool(name) {
				opts.version = true
			}
		default:
			rest = append(rest, arg)
			// A known local value-taking flag consumes the next token as its
			// value so values like `--json` are not re-scanned as globals.
			if currentNode != nil && currentNode.takesValueFlag(name) && !hasVal && i+1 < len(args) {
				i++
				rest = append(rest, args[i])
			}
		}
	}
	return opts, rest, firstErr
}

// helpAliasChild resolves command aliases while walking the help tree for the
// global pre-scan so local value flags work through aliases too.
func helpAliasChild(n *helpNode, name string) *helpNode {
	if n == nil {
		return nil
	}
	if canonical, ok := helpAliasLookup(n.path, name); ok {
		return n.child(canonical)
	}
	return nil
}

// splitFlagToken splits a flag token into its name and optional "=value".
// It returns an empty name for non-flag tokens.
func splitFlagToken(arg string) (name, value string, hasValue bool) {
	if len(arg) < 2 || arg[0] != '-' || arg == "--" {
		return "", "", false
	}
	s := arg[1:]
	if strings.HasPrefix(s, "-") {
		s = s[1:]
	}
	if s == "" || strings.HasPrefix(s, "-") {
		return "", "", false
	}
	if i := strings.IndexByte(s, '='); i >= 0 {
		return s[:i], s[i+1:], true
	}
	return s, "", false
}

// stripLeadingTerminator removes a leading "--" so `crabbro -- status` still
// resolves status as the command while subsequent tokens remain operands.
func stripLeadingTerminator(args []string) []string {
	for len(args) > 0 && args[0] == "--" {
		args = args[1:]
	}
	return args
}
