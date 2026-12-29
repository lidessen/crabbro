// Package clientid resolves the calling client/product identity for gateway
// requests using a layered precedence model:
//  1. Explicit X-Crabbro-Client request header (stripped before upstream dispatch)
//  2. Declarative user rules from ~/.crabbro/gateway/clients.yaml
//  3. Built-in product & SDK/HTTP client matchers
//  4. Unknown fallback
//
// All matchers compile once at load time so hot-path resolution is purely
// in-memory and never shells out or performs IPC.
package clientid

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"go.yaml.in/yaml/v4"

	"github.com/lidessen/crabbro/internal/shared"
)

const (
	// HeaderClient is the explicit Crabbro client identification header.
	// It is stripped before forwarding requests upstream.
	HeaderClient = "X-Crabbro-Client"

	// ClientsFile is the optional declarative client matcher config relative to
	// the gateway config root (e.g. ~/.crabbro/gateway/clients.yaml).
	ClientsFile = "clients.yaml"

	CategoryAgent    = "agent"
	CategoryIDE      = "ide"
	CategoryCLI      = "cli"
	CategorySDK      = "sdk"
	CategoryHTTP     = "http"
	CategoryInternal = "internal"
	CategoryCustom   = "custom"
	CategoryUnknown  = "unknown"

	SourceHeader  = "header"
	SourceConfig  = "config"
	SourceBuiltin = "builtin"
	SourceUnknown = "unknown"

	UnknownID   = "unknown"
	UnknownName = "Unknown"
)

var (
	clientIDPattern      = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)
	forbiddenHeaderNames = map[string]bool{
		"authorization":       true,
		"proxy-authorization": true,
		"x-api-key":           true,
		"x-goog-api-key":      true,
		"cookie":              true,
		"set-cookie":          true,
	}
)

// Identity describes the resolved calling client for one gateway request.
type Identity struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Version  string `json:"version,omitempty"`
	Category string `json:"category,omitempty"`
	Source   string `json:"source,omitempty"`
}

// Input provides non-secret request metadata to Resolver.Resolve.
type Input struct {
	Headers  http.Header
	TokenID  string
	Profile  string
	Protocol string
}

// RuleSpec is the declarative YAML definition for one client matcher.
type RuleSpec struct {
	ID          string           `yaml:"id" json:"id"`
	Name        string           `yaml:"name" json:"name"`
	Category    string           `yaml:"category,omitempty" json:"category,omitempty"`
	Match       MatchSpec        `yaml:"match" json:"match"`
	VersionFrom *VersionFromSpec `yaml:"versionFrom,omitempty" json:"versionFrom,omitempty"`
}

// MatchSpec matches when all clauses in All match and (if Any is non-empty)
// at least one clause in Any matches.
type MatchSpec struct {
	Any []ClauseSpec `yaml:"any,omitempty" json:"any,omitempty"`
	All []ClauseSpec `yaml:"all,omitempty" json:"all,omitempty"`
}

// ClauseSpec is a single predicate inside MatchSpec.
type ClauseSpec struct {
	Header   *HeaderMatchSpec `yaml:"header,omitempty" json:"header,omitempty"`
	TokenID  string           `yaml:"tokenId,omitempty" json:"tokenId,omitempty"`
	Profile  string           `yaml:"profile,omitempty" json:"profile,omitempty"`
	Protocol string           `yaml:"protocol,omitempty" json:"protocol,omitempty"`
}

// HeaderMatchSpec matches one HTTP request header value (case-insensitive name).
type HeaderMatchSpec struct {
	Name     string `yaml:"name" json:"name"`
	Present  bool   `yaml:"present,omitempty" json:"present,omitempty"`
	Equals   string `yaml:"equals,omitempty" json:"equals,omitempty"`
	Prefix   string `yaml:"prefix,omitempty" json:"prefix,omitempty"`
	Contains string `yaml:"contains,omitempty" json:"contains,omitempty"`
	Regex    string `yaml:"regex,omitempty" json:"regex,omitempty"`
}

// VersionFromSpec extracts a client version from a header using capture group 1.
type VersionFromSpec struct {
	Header string `yaml:"header" json:"header"`
	Regex  string `yaml:"regex" json:"regex"`
}

type rawClientsFile struct {
	Version int        `yaml:"version"`
	Clients []RuleSpec `yaml:"clients,omitempty"`
}

type compiledClause struct {
	headerName     string
	headerPresent  bool
	headerEquals   string
	headerPrefix   string
	headerContains string
	headerRegex    *regexp.Regexp
	tokenPattern   string
	profilePattern string
	protocol       string
}

type compiledRule struct {
	id         string
	name       string
	category   string
	source     string
	anyClauses []compiledClause
	allClauses []compiledClause
	verHeader  string
	verRegex   *regexp.Regexp
}

// Resolver evaluates user-configured and built-in client rules in priority order.
type Resolver struct {
	userRules    []compiledRule
	builtinRules []compiledRule
	metaByID     map[string]Identity
}

var defaultResolver = mustCompileResolver(nil)

// DefaultResolver returns the shared built-in client resolver.
func DefaultResolver() *Resolver { return defaultResolver }

// LoadFile reads and validates optional clients.yaml under rootDir.
// Missing file returns (DefaultResolver(), nil, true).
func LoadFile(rootDir string) (*Resolver, []shared.Diagnostic, bool) {
	if strings.TrimSpace(rootDir) == "" {
		return DefaultResolver(), nil, true
	}
	path := filepath.Join(rootDir, ClientsFile)
	fi, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return DefaultResolver(), nil, true
		}
		return nil, []shared.Diagnostic{{File: ClientsFile, Path: "$", Message: err.Error()}}, false
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return nil, []shared.Diagnostic{{File: ClientsFile, Path: "$", Message: "clients.yaml cannot be a symlink"}}, false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, []shared.Diagnostic{{File: ClientsFile, Path: "$", Message: err.Error()}}, false
	}
	res, diags := ParseBytes(ClientsFile, data)
	if len(diags) > 0 {
		return nil, diags, false
	}
	return res, nil, true
}

// ParseBytes parses, validates, and compiles a clients.yaml document.
func ParseBytes(filename string, data []byte) (*Resolver, []shared.Diagnostic) {
	if filename == "" {
		filename = ClientsFile
	}
	var raw rawClientsFile
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&raw); err != nil {
		if err == io.EOF {
			return DefaultResolver(), nil
		}
		return nil, []shared.Diagnostic{{File: filename, Path: "$", Message: err.Error()}}
	}
	if raw.Version != 1 {
		return nil, []shared.Diagnostic{{File: filename, Path: "$.version", Message: fmt.Sprintf("unsupported clients.yaml version %d (expected 1)", raw.Version)}}
	}
	return Compile(filename, raw.Clients)
}

// Compile validates and compiles user client rules layered ahead of built-ins.
func Compile(filename string, specs []RuleSpec) (*Resolver, []shared.Diagnostic) {
	var diags []shared.Diagnostic
	userRules := make([]compiledRule, 0, len(specs))
	seen := make(map[string]bool, len(specs))
	for i, spec := range specs {
		basePath := fmt.Sprintf("$.clients[%d]", i)
		cr, ruleDiags := compileRule(filename, basePath, spec, SourceConfig)
		if len(ruleDiags) > 0 {
			diags = append(diags, ruleDiags...)
			continue
		}
		if seen[cr.id] {
			diags = append(diags, shared.Diagnostic{
				File:    filename,
				Path:    basePath + ".id",
				Message: fmt.Sprintf("duplicate client id %q", cr.id),
			})
			continue
		}
		seen[cr.id] = true
		userRules = append(userRules, cr)
	}
	if len(diags) > 0 {
		return nil, diags
	}
	return buildResolver(userRules), nil
}

func mustCompileResolver(userRules []compiledRule) *Resolver {
	return buildResolver(userRules)
}

func buildResolver(userRules []compiledRule) *Resolver {
	builtins := compiledBuiltins()
	meta := make(map[string]Identity, len(builtins)+len(userRules))
	for _, r := range builtins {
		meta[r.id] = Identity{ID: r.id, Name: r.name, Category: r.category, Source: r.source}
	}
	for _, r := range userRules {
		meta[r.id] = Identity{ID: r.id, Name: r.name, Category: r.category, Source: r.source}
	}
	return &Resolver{
		userRules:    userRules,
		builtinRules: builtins,
		metaByID:     meta,
	}
}

func compileRule(filename, basePath string, spec RuleSpec, source string) (compiledRule, []shared.Diagnostic) {
	var diags []shared.Diagnostic
	id := strings.ToLower(strings.TrimSpace(spec.ID))
	if !clientIDPattern.MatchString(id) {
		diags = append(diags, shared.Diagnostic{
			File:    filename,
			Path:    basePath + ".id",
			Message: fmt.Sprintf("invalid client id %q (expected lowercase slug matching %s)", spec.ID, clientIDPattern.String()),
		})
	}
	name := strings.TrimSpace(spec.Name)
	if name == "" {
		diags = append(diags, shared.Diagnostic{
			File:    filename,
			Path:    basePath + ".name",
			Message: "client name is required",
		})
	}
	cat := strings.ToLower(strings.TrimSpace(spec.Category))
	if cat == "" {
		cat = CategoryCustom
	}
	if len(spec.Match.Any) == 0 && len(spec.Match.All) == 0 {
		diags = append(diags, shared.Diagnostic{
			File:    filename,
			Path:    basePath + ".match",
			Message: "match must specify at least one clause in any or all",
		})
	}
	anyClauses := make([]compiledClause, 0, len(spec.Match.Any))
	for j, c := range spec.Match.Any {
		cc, cDiags := compileClause(filename, fmt.Sprintf("%s.match.any[%d]", basePath, j), c)
		diags = append(diags, cDiags...)
		if len(cDiags) == 0 {
			anyClauses = append(anyClauses, cc)
		}
	}
	allClauses := make([]compiledClause, 0, len(spec.Match.All))
	for j, c := range spec.Match.All {
		cc, cDiags := compileClause(filename, fmt.Sprintf("%s.match.all[%d]", basePath, j), c)
		diags = append(diags, cDiags...)
		if len(cDiags) == 0 {
			allClauses = append(allClauses, cc)
		}
	}
	var verHeader string
	var verRegex *regexp.Regexp
	if spec.VersionFrom != nil {
		verHeader = strings.ToLower(strings.TrimSpace(spec.VersionFrom.Header))
		if verHeader == "" {
			diags = append(diags, shared.Diagnostic{File: filename, Path: basePath + ".versionFrom.header", Message: "versionFrom.header is required"})
		} else if forbiddenHeaderNames[verHeader] {
			diags = append(diags, shared.Diagnostic{File: filename, Path: basePath + ".versionFrom.header", Message: fmt.Sprintf("header %q cannot be inspected for client attribution", verHeader)})
		}
		if strings.TrimSpace(spec.VersionFrom.Regex) == "" {
			diags = append(diags, shared.Diagnostic{File: filename, Path: basePath + ".versionFrom.regex", Message: "versionFrom.regex is required"})
		} else {
			re, err := regexp.Compile(spec.VersionFrom.Regex)
			if err != nil {
				diags = append(diags, shared.Diagnostic{File: filename, Path: basePath + ".versionFrom.regex", Message: fmt.Sprintf("invalid regex: %v", err)})
			} else if re.NumSubexp() < 1 {
				diags = append(diags, shared.Diagnostic{File: filename, Path: basePath + ".versionFrom.regex", Message: "versionFrom.regex must contain at least one capture group"})
			} else {
				verRegex = re
			}
		}
	}
	if len(diags) > 0 {
		return compiledRule{}, diags
	}
	return compiledRule{
		id:         id,
		name:       name,
		category:   cat,
		source:     source,
		anyClauses: anyClauses,
		allClauses: allClauses,
		verHeader:  verHeader,
		verRegex:   verRegex,
	}, nil
}

func compileClause(filename, path string, c ClauseSpec) (compiledClause, []shared.Diagnostic) {
	var diags []shared.Diagnostic
	cc := compiledClause{
		tokenPattern:   strings.TrimSpace(c.TokenID),
		profilePattern: strings.TrimSpace(c.Profile),
		protocol:       strings.ToLower(strings.TrimSpace(c.Protocol)),
	}
	hasAny := cc.tokenPattern != "" || cc.profilePattern != "" || cc.protocol != ""
	if c.Header != nil {
		hasAny = true
		name := strings.ToLower(strings.TrimSpace(c.Header.Name))
		if name == "" {
			diags = append(diags, shared.Diagnostic{File: filename, Path: path + ".header.name", Message: "header name is required"})
		} else if forbiddenHeaderNames[name] {
			diags = append(diags, shared.Diagnostic{File: filename, Path: path + ".header.name", Message: fmt.Sprintf("header %q cannot be matched for client attribution", name)})
		}
		cc.headerName = name
		cc.headerPresent = c.Header.Present
		cc.headerEquals = strings.TrimSpace(c.Header.Equals)
		cc.headerPrefix = strings.TrimSpace(c.Header.Prefix)
		cc.headerContains = strings.TrimSpace(c.Header.Contains)
		if strings.TrimSpace(c.Header.Regex) != "" {
			re, err := regexp.Compile(c.Header.Regex)
			if err != nil {
				diags = append(diags, shared.Diagnostic{File: filename, Path: path + ".header.regex", Message: fmt.Sprintf("invalid regex: %v", err)})
			} else {
				cc.headerRegex = re
			}
		}
		if !cc.headerPresent && cc.headerEquals == "" && cc.headerPrefix == "" && cc.headerContains == "" && cc.headerRegex == nil {
			diags = append(diags, shared.Diagnostic{File: filename, Path: path + ".header", Message: "header match must specify present, equals, prefix, contains, or regex"})
		}
	}
	if !hasAny {
		diags = append(diags, shared.Diagnostic{File: filename, Path: path, Message: "clause must specify at least one condition"})
	}
	return cc, diags
}

// Resolve identifies the calling client from explicit headers, user rules, or
// built-in matchers. Never returns an empty ID or Name.
func (r *Resolver) Resolve(in Input) Identity {
	if r == nil {
		r = defaultResolver
	}
	if id, ok := r.resolveExplicitHeader(in.Headers); ok {
		return id
	}
	for i := range r.userRules {
		if id, ok := r.userRules[i].evaluate(in); ok {
			return id
		}
	}
	for i := range r.builtinRules {
		if id, ok := r.builtinRules[i].evaluate(in); ok {
			return id
		}
	}
	return Identity{
		ID:       UnknownID,
		Name:     UnknownName,
		Category: CategoryUnknown,
		Source:   SourceUnknown,
	}
}

// DisplayName returns the friendly display name for a stored client_id.
func (r *Resolver) DisplayName(clientID string) string {
	key := strings.ToLower(strings.TrimSpace(clientID))
	if key == "" || key == UnknownID {
		return UnknownName
	}
	if r == nil {
		r = defaultResolver
	}
	if meta, ok := r.metaByID[key]; ok && meta.Name != "" {
		return meta.Name
	}
	return strings.TrimSpace(clientID)
}

func (r *Resolver) resolveExplicitHeader(h http.Header) (Identity, bool) {
	if len(h) == 0 {
		return Identity{}, false
	}
	raw := strings.TrimSpace(h.Get(HeaderClient))
	if raw == "" {
		return Identity{}, false
	}
	rawID := raw
	var version string
	if idx := strings.IndexByte(raw, '/'); idx > 0 {
		rawID = strings.TrimSpace(raw[:idx])
		version = sanitizeVersion(raw[idx+1:])
	}
	id := normalizeExplicitID(rawID)
	if id == "" {
		return Identity{}, false
	}
	if meta, ok := r.metaByID[id]; ok {
		meta.Version = version
		meta.Source = SourceHeader
		return meta, true
	}
	return Identity{
		ID:       id,
		Name:     rawID,
		Version:  version,
		Category: CategoryCustom,
		Source:   SourceHeader,
	}, true
}

func normalizeExplicitID(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = strings.ReplaceAll(s, " ", "-")
	if len(s) > 64 {
		s = s[:64]
	}
	if !clientIDPattern.MatchString(s) {
		return ""
	}
	return s
}

func sanitizeVersion(raw string) string {
	s := strings.TrimSpace(raw)
	if idx := strings.IndexAny(s, " \t\r\n;"); idx >= 0 {
		s = s[:idx]
	}
	if len(s) > 64 {
		s = s[:64]
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 0x21 || s[i] > 0x7e {
			return ""
		}
	}
	return s
}

func (r *compiledRule) evaluate(in Input) (Identity, bool) {
	for i := range r.allClauses {
		if !r.allClauses[i].matches(in) {
			return Identity{}, false
		}
	}
	if len(r.anyClauses) > 0 {
		matchedAny := false
		for i := range r.anyClauses {
			if r.anyClauses[i].matches(in) {
				matchedAny = true
				break
			}
		}
		if !matchedAny {
			return Identity{}, false
		}
	}
	var version string
	if r.verHeader != "" && r.verRegex != nil {
		if hv := headerValue(in.Headers, r.verHeader); hv != "" {
			if sub := r.verRegex.FindStringSubmatch(hv); len(sub) >= 2 {
				version = sanitizeVersion(sub[1])
			}
		}
	}
	return Identity{
		ID:       r.id,
		Name:     r.name,
		Version:  version,
		Category: r.category,
		Source:   r.source,
	}, true
}

func (c *compiledClause) matches(in Input) bool {
	if c.protocol != "" && !strings.EqualFold(strings.TrimSpace(in.Protocol), c.protocol) {
		return false
	}
	if c.tokenPattern != "" && !wildcardMatch(c.tokenPattern, strings.TrimSpace(in.TokenID)) {
		return false
	}
	if c.profilePattern != "" && !wildcardMatch(c.profilePattern, strings.TrimSpace(in.Profile)) {
		return false
	}
	if c.headerName != "" {
		val := headerValue(in.Headers, c.headerName)
		if val == "" {
			return false
		}
		if c.headerEquals != "" && !strings.EqualFold(val, c.headerEquals) {
			return false
		}
		if c.headerPrefix != "" && !strings.HasPrefix(strings.ToLower(val), strings.ToLower(c.headerPrefix)) {
			return false
		}
		if c.headerContains != "" && !strings.Contains(strings.ToLower(val), strings.ToLower(c.headerContains)) {
			return false
		}
		if c.headerRegex != nil && !c.headerRegex.MatchString(val) {
			return false
		}
	}
	return true
}

func headerValue(h http.Header, lowerName string) string {
	if len(h) == 0 {
		return ""
	}
	// Fast path for canonical HTTP header keys.
	if vals := h.Values(lowerName); len(vals) > 0 {
		return strings.TrimSpace(strings.Join(vals, ", "))
	}
	for k, vals := range h {
		if strings.EqualFold(k, lowerName) && len(vals) > 0 {
			return strings.TrimSpace(strings.Join(vals, ", "))
		}
	}
	return ""
}

// wildcardMatch supports simple * wildcards (case-insensitive) for token/profile patterns.
func wildcardMatch(pattern, value string) bool {
	p := strings.ToLower(pattern)
	v := strings.ToLower(value)
	if !strings.ContainsRune(p, '*') {
		return p == v
	}
	parts := strings.Split(p, "*")
	if !strings.HasPrefix(v, parts[0]) {
		return false
	}
	v = v[len(parts[0]):]
	for i := 1; i < len(parts)-1; i++ {
		idx := strings.Index(v, parts[i])
		if idx < 0 {
			return false
		}
		v = v[idx+len(parts[i]):]
	}
	return strings.HasSuffix(v, parts[len(parts)-1])
}

func compiledBuiltins() []compiledRule {
	specs := []RuleSpec{
		// Coding agents & IDE products first (higher specificity than SDKs).
		{
			ID: "claude-code", Name: "Claude Code", Category: CategoryAgent,
			Match: MatchSpec{Any: []ClauseSpec{
				{Header: &HeaderMatchSpec{Name: "user-agent", Prefix: "claude-cli/"}},
				{Header: &HeaderMatchSpec{Name: "x-claude-code-session-id", Present: true}},
			}},
			VersionFrom: &VersionFromSpec{Header: "user-agent", Regex: `(?i)claude-cli/([^\s]+)`},
		},
		{
			ID: "codex", Name: "Codex CLI", Category: CategoryAgent,
			Match: MatchSpec{Any: []ClauseSpec{
				{Header: &HeaderMatchSpec{Name: "user-agent", Contains: "codex_cli_rs"}},
				{Header: &HeaderMatchSpec{Name: "user-agent", Contains: "codex-cli"}},
				{Header: &HeaderMatchSpec{Name: "originator", Equals: "codex_cli_rs"}},
			}},
			VersionFrom: &VersionFromSpec{Header: "user-agent", Regex: `(?i)codex(?:_cli_rs|-cli)[/\s]+([^\s;)]+)`},
		},
		{
			ID: "pi", Name: "Pi", Category: CategoryAgent,
			Match: MatchSpec{Any: []ClauseSpec{
				{Header: &HeaderMatchSpec{Name: "user-agent", Prefix: "pi/"}},
			}},
			VersionFrom: &VersionFromSpec{Header: "user-agent", Regex: `(?i)^pi/([^\s]+)`},
		},
		{
			ID: "omp", Name: "OMP", Category: CategoryAgent,
			Match: MatchSpec{Any: []ClauseSpec{
				{Header: &HeaderMatchSpec{Name: "user-agent", Prefix: "omp/"}},
			}},
			VersionFrom: &VersionFromSpec{Header: "user-agent", Regex: `(?i)^omp/([^\s]+)`},
		},
		{
			ID: "opencode", Name: "OpenCode", Category: CategoryAgent,
			Match: MatchSpec{Any: []ClauseSpec{
				{Header: &HeaderMatchSpec{Name: "user-agent", Prefix: "opencode/"}},
				{Header: &HeaderMatchSpec{Name: "x-title", Contains: "opencode"}},
			}},
			VersionFrom: &VersionFromSpec{Header: "user-agent", Regex: `(?i)opencode/([^\s]+)`},
		},
		{
			ID: "cursor", Name: "Cursor", Category: CategoryIDE,
			Match: MatchSpec{Any: []ClauseSpec{
				{Header: &HeaderMatchSpec{Name: "user-agent", Contains: "cursor/"}},
				{Header: &HeaderMatchSpec{Name: "x-title", Contains: "cursor"}},
				{Header: &HeaderMatchSpec{Name: "http-referer", Contains: "cursor.sh"}},
			}},
			VersionFrom: &VersionFromSpec{Header: "user-agent", Regex: `(?i)cursor/([^\s]+)`},
		},
		{
			ID: "windsurf", Name: "Windsurf", Category: CategoryIDE,
			Match: MatchSpec{Any: []ClauseSpec{
				{Header: &HeaderMatchSpec{Name: "user-agent", Contains: "windsurf/"}},
				{Header: &HeaderMatchSpec{Name: "x-title", Contains: "windsurf"}},
			}},
			VersionFrom: &VersionFromSpec{Header: "user-agent", Regex: `(?i)windsurf/([^\s]+)`},
		},
		{
			ID: "cline", Name: "Cline", Category: CategoryAgent,
			Match: MatchSpec{Any: []ClauseSpec{
				{Header: &HeaderMatchSpec{Name: "x-title", Equals: "cline"}},
				{Header: &HeaderMatchSpec{Name: "http-referer", Contains: "cline.bot"}},
			}},
		},
		{
			ID: "roo-code", Name: "Roo Code", Category: CategoryAgent,
			Match: MatchSpec{Any: []ClauseSpec{
				{Header: &HeaderMatchSpec{Name: "x-title", Contains: "roo code"}},
				{Header: &HeaderMatchSpec{Name: "http-referer", Contains: "roocode"}},
			}},
		},
		{
			ID: "aider", Name: "Aider", Category: CategoryAgent,
			Match: MatchSpec{Any: []ClauseSpec{
				{Header: &HeaderMatchSpec{Name: "user-agent", Contains: "aider"}},
				{Header: &HeaderMatchSpec{Name: "x-title", Equals: "aider"}},
			}},
			VersionFrom: &VersionFromSpec{Header: "user-agent", Regex: `(?i)aider/([^\s]+)`},
		},
		{
			ID: "continue", Name: "Continue", Category: CategoryIDE,
			Match: MatchSpec{Any: []ClauseSpec{
				{Header: &HeaderMatchSpec{Name: "x-title", Equals: "continue"}},
				{Header: &HeaderMatchSpec{Name: "http-referer", Contains: "continue.dev"}},
			}},
		},
		{
			ID: "zed", Name: "Zed", Category: CategoryIDE,
			Match: MatchSpec{Any: []ClauseSpec{
				{Header: &HeaderMatchSpec{Name: "user-agent", Prefix: "zed/"}},
			}},
			VersionFrom: &VersionFromSpec{Header: "user-agent", Regex: `(?i)^zed/([^\s]+)`},
		},
		{
			ID: "antigravity", Name: "Antigravity", Category: CategoryAgent,
			Match: MatchSpec{Any: []ClauseSpec{
				{Header: &HeaderMatchSpec{Name: "user-agent", Contains: "antigravity"}},
				{Header: &HeaderMatchSpec{Name: "user-agent", Prefix: "agy/"}},
			}},
			VersionFrom: &VersionFromSpec{Header: "user-agent", Regex: `(?i)(?:antigravity|agy)/([^\s]+)`},
		},
		{
			ID: "command-code", Name: "Command Code", Category: CategoryAgent,
			Match: MatchSpec{Any: []ClauseSpec{
				{Header: &HeaderMatchSpec{Name: "commandcode-session-id", Present: true}},
				{Header: &HeaderMatchSpec{Name: "user-agent", Contains: "commandcode"}},
			}},
		},
		{
			ID: "crabbro", Name: "Crabbro", Category: CategoryInternal,
			Match: MatchSpec{Any: []ClauseSpec{
				{Header: &HeaderMatchSpec{Name: "user-agent", Prefix: "crabbro-"}},
				{Header: &HeaderMatchSpec{Name: "user-agent", Prefix: "crabbro/"}},
			}},
			VersionFrom: &VersionFromSpec{Header: "user-agent", Regex: `(?i)^crabbro(?:-[a-z0-9-]+)?/([^\s]+)`},
		},

		// Generic SDK & HTTP clients (fallback when no product signature matches).
		{
			ID: "openai-sdk", Name: "OpenAI SDK", Category: CategorySDK,
			Match: MatchSpec{Any: []ClauseSpec{
				{Header: &HeaderMatchSpec{Name: "user-agent", Prefix: "openai/"}},
				{Header: &HeaderMatchSpec{Name: "user-agent", Prefix: "openai-python/"}},
				{Header: &HeaderMatchSpec{Name: "user-agent", Prefix: "openai-go/"}},
			}},
			VersionFrom: &VersionFromSpec{Header: "user-agent", Regex: `(?i)^openai(?:-[a-z]+)?(?:/[a-z]+)?[\s/]+([0-9][^\s]*)`},
		},
		{
			ID: "anthropic-sdk", Name: "Anthropic SDK", Category: CategorySDK,
			Match: MatchSpec{Any: []ClauseSpec{
				{Header: &HeaderMatchSpec{Name: "user-agent", Prefix: "anthropic/"}},
				{Header: &HeaderMatchSpec{Name: "user-agent", Prefix: "anthropic-python/"}},
				{Header: &HeaderMatchSpec{Name: "user-agent", Prefix: "anthropic-sdk"}},
			}},
			VersionFrom: &VersionFromSpec{Header: "user-agent", Regex: `(?i)^anthropic(?:-[a-z]+)?[\s/]+([0-9][^\s]*)`},
		},
		{
			ID: "fx", Name: "fx", Category: CategoryCLI,
			Match: MatchSpec{Any: []ClauseSpec{
				{Header: &HeaderMatchSpec{Name: "user-agent", Prefix: "fx/"}},
			}},
			VersionFrom: &VersionFromSpec{Header: "user-agent", Regex: `(?i)^fx/([^\s]+)`},
		},
		{
			ID: "curl", Name: "curl", Category: CategoryHTTP,
			Match: MatchSpec{Any: []ClauseSpec{
				{Header: &HeaderMatchSpec{Name: "user-agent", Prefix: "curl/"}},
			}},
			VersionFrom: &VersionFromSpec{Header: "user-agent", Regex: `(?i)^curl/([^\s]+)`},
		},
		{
			ID: "ureq", Name: "ureq", Category: CategoryHTTP,
			Match: MatchSpec{Any: []ClauseSpec{
				{Header: &HeaderMatchSpec{Name: "user-agent", Prefix: "ureq/"}},
			}},
			VersionFrom: &VersionFromSpec{Header: "user-agent", Regex: `(?i)^ureq/([^\s]+)`},
		},
		{
			ID: "httpx", Name: "httpx", Category: CategoryHTTP,
			Match: MatchSpec{Any: []ClauseSpec{
				{Header: &HeaderMatchSpec{Name: "user-agent", Prefix: "python-httpx/"}},
			}},
			VersionFrom: &VersionFromSpec{Header: "user-agent", Regex: `(?i)^python-httpx/([^\s]+)`},
		},
		{
			ID: "node-fetch", Name: "Node.js", Category: CategoryHTTP,
			Match: MatchSpec{Any: []ClauseSpec{
				{Header: &HeaderMatchSpec{Name: "user-agent", Equals: "node"}},
				{Header: &HeaderMatchSpec{Name: "user-agent", Prefix: "node/"}},
				{Header: &HeaderMatchSpec{Name: "user-agent", Prefix: "undici/"}},
			}},
			VersionFrom: &VersionFromSpec{Header: "user-agent", Regex: `(?i)^(?:node|undici)/([^\s]+)`},
		},
		{
			ID: "go-http", Name: "Go HTTP", Category: CategoryHTTP,
			Match: MatchSpec{Any: []ClauseSpec{
				{Header: &HeaderMatchSpec{Name: "user-agent", Prefix: "go-http-client/"}},
			}},
			VersionFrom: &VersionFromSpec{Header: "user-agent", Regex: `(?i)^go-http-client/([^\s]+)`},
		},
	}

	out := make([]compiledRule, 0, len(specs))
	for i, spec := range specs {
		cr, diags := compileRule("builtin", fmt.Sprintf("$.builtins[%d]", i), spec, SourceBuiltin)
		if len(diags) > 0 {
			panic(fmt.Sprintf("invalid builtin client rule %q: %+v", spec.ID, diags))
		}
		out = append(out, cr)
	}
	return out
}
