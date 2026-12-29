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
	CategoryApp      = "app"
	CategoryCLI      = "cli"
	CategorySDK      = "sdk"
	CategoryHTTP     = "http"
	CategoryInternal = "internal"
	CategoryCustom   = "custom"
	CategoryUnknown  = "unknown"

	SourceHeader  = "header"
	SourceConfig  = "config"
	SourceBuiltin = "builtin"
	SourceTitle   = "title"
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
	userRules     []compiledRule
	productRules  []compiledRule
	fallbackRules []compiledRule
	metaByID      map[string]Identity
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
	products, fallbacks := compiledBuiltins()
	meta := make(map[string]Identity, len(products)+len(fallbacks)+len(userRules))
	for _, r := range fallbacks {
		meta[r.id] = Identity{ID: r.id, Name: r.name, Category: r.category, Source: r.source}
	}
	for _, r := range products {
		meta[r.id] = Identity{ID: r.id, Name: r.name, Category: r.category, Source: r.source}
	}
	for _, r := range userRules {
		meta[r.id] = Identity{ID: r.id, Name: r.name, Category: r.category, Source: r.source}
	}
	return &Resolver{
		userRules:     userRules,
		productRules:  products,
		fallbackRules: fallbacks,
		metaByID:      meta,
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

// Resolve identifies the calling client in strict precedence order:
//  1. Explicit X-Crabbro-Client header
//  2. User-configured rules from clients.yaml
//  3. Built-in product matchers (coding agents, IDEs, chat apps, internal)
//  4. OpenRouter-convention X-Title / X-OpenRouter-Title attribution header
//  5. Built-in SDK / CLI / HTTP transport fallbacks
//  6. Unknown fallback
//
// Never returns an empty ID or Name.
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
	for i := range r.productRules {
		if id, ok := r.productRules[i].evaluate(in); ok {
			return id
		}
	}
	if id, ok := r.resolveTitleHeader(in.Headers); ok {
		return id
	}
	for i := range r.fallbackRules {
		if id, ok := r.fallbackRules[i].evaluate(in); ok {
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

func (r *Resolver) resolveTitleHeader(h http.Header) (Identity, bool) {
	if len(h) == 0 {
		return Identity{}, false
	}
	raw := headerValue(h, "x-openrouter-title")
	if raw == "" {
		raw = headerValue(h, "x-title")
	}
	raw = sanitizeDisplayTitle(raw)
	if raw == "" {
		return Identity{}, false
	}
	id := slugifyClientID(raw)
	if id == "" {
		return Identity{}, false
	}
	if meta, ok := r.metaByID[id]; ok {
		meta.Source = SourceTitle
		return meta, true
	}
	return Identity{
		ID:       id,
		Name:     raw,
		Category: CategoryApp,
		Source:   SourceTitle,
	}, true
}

func sanitizeDisplayTitle(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(s))
	lastSpace := false
	for i := 0; i < len(s) && b.Len() < 64; i++ {
		ch := s[i]
		if ch < 0x20 || ch == 0x7f {
			continue
		}
		if ch == ' ' || ch == '\t' {
			if b.Len() > 0 && !lastSpace {
				b.WriteByte(' ')
				lastSpace = true
			}
			continue
		}
		b.WriteByte(ch)
		lastSpace = false
	}
	return strings.TrimSpace(b.String())
}

func slugifyClientID(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	var b strings.Builder
	b.Grow(len(s))
	lastDash := false
	for i := 0; i < len(s) && b.Len() < 64; i++ {
		ch := s[i]
		isAlnum := (ch >= 'a' && ch <= 'z') || (ch >= '0' && ch <= '9')
		if isAlnum || ch == '.' || ch == '_' {
			b.WriteByte(ch)
			lastDash = false
		} else if b.Len() > 0 && !lastDash {
			b.WriteByte('-')
			lastDash = true
		}
	}
	out := strings.TrimRight(b.String(), "-._")
	if !clientIDPattern.MatchString(out) {
		return ""
	}
	return out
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

func compileRuleList(prefix string, specs []RuleSpec) []compiledRule {
	out := make([]compiledRule, 0, len(specs))
	for i, spec := range specs {
		cr, diags := compileRule("builtin", fmt.Sprintf("$.%s[%d]", prefix, i), spec, SourceBuiltin)
		if len(diags) > 0 {
			panic(fmt.Sprintf("invalid builtin client rule %q: %+v", spec.ID, diags))
		}
		out = append(out, cr)
	}
	return out
}

func compiledBuiltins() (products []compiledRule, fallbacks []compiledRule) {
	productSpecs := []RuleSpec{
		// ── Coding Agents & CLI Harnesses ──────────────────────────────────────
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
				{Header: &HeaderMatchSpec{Name: "originator", Prefix: "codex"}},
			}},
			VersionFrom: &VersionFromSpec{Header: "user-agent", Regex: `(?i)codex(?:_cli_rs|-cli)[/\s]+([^\s;)]+)`},
		},
		{
			ID: "gemini-cli", Name: "Gemini CLI", Category: CategoryAgent,
			Match: MatchSpec{Any: []ClauseSpec{
				{Header: &HeaderMatchSpec{Name: "user-agent", Prefix: "geminicli"}},
				{Header: &HeaderMatchSpec{Name: "user-agent", Contains: "gemini-cli/"}},
			}},
			VersionFrom: &VersionFromSpec{Header: "user-agent", Regex: `(?i)gemini-?cli(?:-[a-z]+)?/([^\s(]+)`},
		},
		{
			ID: "qwen-code", Name: "Qwen Code", Category: CategoryAgent,
			Match: MatchSpec{Any: []ClauseSpec{
				{Header: &HeaderMatchSpec{Name: "user-agent", Prefix: "qwencode/"}},
				{Header: &HeaderMatchSpec{Name: "user-agent", Contains: "qwen-code/"}},
			}},
			VersionFrom: &VersionFromSpec{Header: "user-agent", Regex: `(?i)qwen-?code/([^\s(]+)`},
		},
		{
			ID: "opencode", Name: "OpenCode", Category: CategoryAgent,
			Match: MatchSpec{Any: []ClauseSpec{
				{Header: &HeaderMatchSpec{Name: "user-agent", Prefix: "opencode/"}},
				{Header: &HeaderMatchSpec{Name: "x-title", Equals: "opencode"}},
				{Header: &HeaderMatchSpec{Name: "http-referer", Contains: "opencode.ai"}},
			}},
			VersionFrom: &VersionFromSpec{Header: "user-agent", Regex: `(?i)opencode/(?:latest/)?([0-9][^\s/]*)`},
		},
		{
			ID: "crush", Name: "Crush", Category: CategoryAgent,
			Match: MatchSpec{Any: []ClauseSpec{
				{Header: &HeaderMatchSpec{Name: "user-agent", Prefix: "crush/"}},
				{Header: &HeaderMatchSpec{Name: "user-agent", Equals: "crush"}},
				{Header: &HeaderMatchSpec{Name: "originator", Equals: "crush"}},
				{Header: &HeaderMatchSpec{Name: "x-title", Equals: "crush"}},
				{Header: &HeaderMatchSpec{Name: "http-referer", Contains: "charm.land/crush"}},
			}},
			VersionFrom: &VersionFromSpec{Header: "user-agent", Regex: `(?i)^crush/([^\s]+)`},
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
			ID: "kimi-cli", Name: "Kimi CLI", Category: CategoryAgent,
			Match: MatchSpec{Any: []ClauseSpec{
				{Header: &HeaderMatchSpec{Name: "user-agent", Prefix: "kimicli/"}},
				{Header: &HeaderMatchSpec{Name: "user-agent", Prefix: "kimi-cli/"}},
			}},
			VersionFrom: &VersionFromSpec{Header: "user-agent", Regex: `(?i)kimi-?cli/([^\s]+)`},
		},
		{
			ID: "factory-droid", Name: "Factory Droid", Category: CategoryAgent,
			Match: MatchSpec{Any: []ClauseSpec{
				{Header: &HeaderMatchSpec{Name: "user-agent", Prefix: "factory-cli/"}},
				{Header: &HeaderMatchSpec{Name: "user-agent", Prefix: "droid/"}},
			}},
			VersionFrom: &VersionFromSpec{Header: "user-agent", Regex: `(?i)(?:factory-cli|droid)/([^\s]+)`},
		},
		{
			ID: "amp", Name: "Amp", Category: CategoryAgent,
			Match: MatchSpec{Any: []ClauseSpec{
				{Header: &HeaderMatchSpec{Name: "user-agent", Prefix: "amp-cli/"}},
				{Header: &HeaderMatchSpec{Name: "user-agent", Prefix: "amp/"}},
				{Header: &HeaderMatchSpec{Name: "x-title", Equals: "amp"}},
				{Header: &HeaderMatchSpec{Name: "http-referer", Contains: "ampcode.com"}},
			}},
			VersionFrom: &VersionFromSpec{Header: "user-agent", Regex: `(?i)amp(?:-cli)?/([^\s]+)`},
		},
		{
			ID: "aider", Name: "Aider", Category: CategoryAgent,
			Match: MatchSpec{Any: []ClauseSpec{
				{Header: &HeaderMatchSpec{Name: "user-agent", Contains: "aider"}},
				{Header: &HeaderMatchSpec{Name: "x-title", Equals: "aider"}},
				{Header: &HeaderMatchSpec{Name: "http-referer", Contains: "aider.chat"}},
			}},
			VersionFrom: &VersionFromSpec{Header: "user-agent", Regex: `(?i)aider/([^\s]+)`},
		},
		{
			ID: "cline", Name: "Cline", Category: CategoryAgent,
			Match: MatchSpec{Any: []ClauseSpec{
				{Header: &HeaderMatchSpec{Name: "user-agent", Prefix: "cline/"}},
				{Header: &HeaderMatchSpec{Name: "x-title", Equals: "cline"}},
				{Header: &HeaderMatchSpec{Name: "http-referer", Contains: "cline.bot"}},
				{Header: &HeaderMatchSpec{Name: "http-referer", Contains: "github.com/cline/cline"}},
			}},
			VersionFrom: &VersionFromSpec{Header: "user-agent", Regex: `(?i)cline/([^\s]+)`},
		},
		{
			ID: "roo-code", Name: "Roo Code", Category: CategoryAgent,
			Match: MatchSpec{Any: []ClauseSpec{
				{Header: &HeaderMatchSpec{Name: "user-agent", Prefix: "roo-code/"}},
				{Header: &HeaderMatchSpec{Name: "user-agent", Prefix: "roocode/"}},
				{Header: &HeaderMatchSpec{Name: "x-title", Contains: "roo code"}},
				{Header: &HeaderMatchSpec{Name: "http-referer", Contains: "roocode"}},
			}},
			VersionFrom: &VersionFromSpec{Header: "user-agent", Regex: `(?i)roo-?code/([^\s]+)`},
		},
		{
			ID: "kilo-code", Name: "Kilo Code", Category: CategoryAgent,
			Match: MatchSpec{Any: []ClauseSpec{
				{Header: &HeaderMatchSpec{Name: "user-agent", Prefix: "kilo-code/"}},
				{Header: &HeaderMatchSpec{Name: "user-agent", Prefix: "kilocode/"}},
				{Header: &HeaderMatchSpec{Name: "x-title", Contains: "kilo code"}},
				{Header: &HeaderMatchSpec{Name: "http-referer", Contains: "kilocode.ai"}},
			}},
			VersionFrom: &VersionFromSpec{Header: "user-agent", Regex: `(?i)kilo-?code/([^\s]+)`},
		},
		{
			ID: "openhands", Name: "OpenHands", Category: CategoryAgent,
			Match: MatchSpec{Any: []ClauseSpec{
				{Header: &HeaderMatchSpec{Name: "user-agent", Contains: "openhands"}},
				{Header: &HeaderMatchSpec{Name: "x-title", Equals: "openhands"}},
				{Header: &HeaderMatchSpec{Name: "http-referer", Contains: "all-hands.dev"}},
			}},
			VersionFrom: &VersionFromSpec{Header: "user-agent", Regex: `(?i)openhands/([^\s]+)`},
		},
		{
			ID: "deepseek-harness", Name: "DeepSeek Harness", Category: CategoryAgent,
			Match: MatchSpec{Any: []ClauseSpec{
				{Header: &HeaderMatchSpec{Name: "user-agent", Prefix: "deepseek-harness/"}},
				{Header: &HeaderMatchSpec{Name: "x-deepseek-harness-session-id", Present: true}},
			}},
			VersionFrom: &VersionFromSpec{Header: "user-agent", Regex: `(?i)^deepseek-harness/([^\s]+)`},
		},
		{
			ID: "command-code", Name: "Command Code", Category: CategoryAgent,
			Match: MatchSpec{Any: []ClauseSpec{
				{Header: &HeaderMatchSpec{Name: "commandcode-session-id", Present: true}},
				{Header: &HeaderMatchSpec{Name: "user-agent", Contains: "commandcode"}},
			}},
			VersionFrom: &VersionFromSpec{Header: "user-agent", Regex: `(?i)commandcode/([^\s]+)`},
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
			ID: "workcells", Name: "Workcells", Category: CategoryAgent,
			Match: MatchSpec{Any: []ClauseSpec{
				{Header: &HeaderMatchSpec{Name: "user-agent", Prefix: "workcells/"}},
			}},
			VersionFrom: &VersionFromSpec{Header: "user-agent", Regex: `(?i)^workcells/([^\s]+)`},
		},
		{
			ID: "goose", Name: "Goose", Category: CategoryAgent,
			Match: MatchSpec{Any: []ClauseSpec{
				{Header: &HeaderMatchSpec{Name: "user-agent", Prefix: "goose/"}},
				{Header: &HeaderMatchSpec{Name: "user-agent", Contains: "goose-http"}},
				{Header: &HeaderMatchSpec{Name: "agent-session-id", Present: true}},
			}},
			VersionFrom: &VersionFromSpec{Header: "user-agent", Regex: `(?i)goose(?:-http)?/([^\s]+)`},
		},

		// ── AI IDEs & Editor Extensions ────────────────────────────────────────
		{
			ID: "cursor", Name: "Cursor", Category: CategoryIDE,
			Match: MatchSpec{Any: []ClauseSpec{
				{Header: &HeaderMatchSpec{Name: "user-agent", Contains: "cursor/"}},
				{Header: &HeaderMatchSpec{Name: "x-title", Equals: "cursor"}},
				{Header: &HeaderMatchSpec{Name: "http-referer", Contains: "cursor.sh"}},
				{Header: &HeaderMatchSpec{Name: "http-referer", Contains: "cursor.com"}},
			}},
			VersionFrom: &VersionFromSpec{Header: "user-agent", Regex: `(?i)cursor/([^\s]+)`},
		},
		{
			ID: "windsurf", Name: "Windsurf", Category: CategoryIDE,
			Match: MatchSpec{Any: []ClauseSpec{
				{Header: &HeaderMatchSpec{Name: "user-agent", Contains: "windsurf/"}},
				{Header: &HeaderMatchSpec{Name: "x-title", Equals: "windsurf"}},
				{Header: &HeaderMatchSpec{Name: "http-referer", Contains: "codeium.com"}},
				{Header: &HeaderMatchSpec{Name: "http-referer", Contains: "windsurf.com"}},
			}},
			VersionFrom: &VersionFromSpec{Header: "user-agent", Regex: `(?i)windsurf/([^\s]+)`},
		},
		{
			ID: "github-copilot", Name: "GitHub Copilot", Category: CategoryIDE,
			Match: MatchSpec{Any: []ClauseSpec{
				{Header: &HeaderMatchSpec{Name: "user-agent", Contains: "githubcopilotchat/"}},
				{Header: &HeaderMatchSpec{Name: "user-agent", Prefix: "copilot/"}},
				{Header: &HeaderMatchSpec{Name: "user-agent", Contains: "copilot-cli/"}},
				{Header: &HeaderMatchSpec{Name: "copilot-integration-id", Present: true}},
			}},
			VersionFrom: &VersionFromSpec{Header: "user-agent", Regex: `(?i)(?:githubcopilotchat|copilot(?:-cli)?)/([^\s]+)`},
		},
		{
			ID: "continue", Name: "Continue", Category: CategoryIDE,
			Match: MatchSpec{Any: []ClauseSpec{
				{Header: &HeaderMatchSpec{Name: "user-agent", Prefix: "continue/"}},
				{Header: &HeaderMatchSpec{Name: "x-title", Equals: "continue"}},
				{Header: &HeaderMatchSpec{Name: "http-referer", Contains: "continue.dev"}},
			}},
			VersionFrom: &VersionFromSpec{Header: "user-agent", Regex: `(?i)continue/([^\s]+)`},
		},
		{
			ID: "zed", Name: "Zed", Category: CategoryIDE,
			Match: MatchSpec{Any: []ClauseSpec{
				{Header: &HeaderMatchSpec{Name: "user-agent", Prefix: "zed/"}},
				{Header: &HeaderMatchSpec{Name: "x-title", Equals: "zed"}},
				{Header: &HeaderMatchSpec{Name: "http-referer", Contains: "zed.dev"}},
			}},
			VersionFrom: &VersionFromSpec{Header: "user-agent", Regex: `(?i)^zed/([^\s]+)`},
		},
		{
			ID: "trae", Name: "Trae", Category: CategoryIDE,
			Match: MatchSpec{Any: []ClauseSpec{
				{Header: &HeaderMatchSpec{Name: "user-agent", Contains: "trae/"}},
				{Header: &HeaderMatchSpec{Name: "x-title", Equals: "trae"}},
			}},
			VersionFrom: &VersionFromSpec{Header: "user-agent", Regex: `(?i)trae/([^\s]+)`},
		},
		{
			ID: "kiro", Name: "Kiro", Category: CategoryIDE,
			Match: MatchSpec{Any: []ClauseSpec{
				{Header: &HeaderMatchSpec{Name: "user-agent", Contains: "kiro/"}},
				{Header: &HeaderMatchSpec{Name: "x-title", Equals: "kiro"}},
			}},
			VersionFrom: &VersionFromSpec{Header: "user-agent", Regex: `(?i)kiro/([^\s]+)`},
		},
		{
			ID: "augment", Name: "Augment", Category: CategoryIDE,
			Match: MatchSpec{Any: []ClauseSpec{
				{Header: &HeaderMatchSpec{Name: "user-agent", Contains: "augment/"}},
				{Header: &HeaderMatchSpec{Name: "user-agent", Contains: "augment-cli/"}},
				{Header: &HeaderMatchSpec{Name: "x-title", Equals: "augment"}},
			}},
			VersionFrom: &VersionFromSpec{Header: "user-agent", Regex: `(?i)augment(?:-cli)?/([^\s]+)`},
		},
		{
			ID: "jetbrains-ai", Name: "JetBrains AI", Category: CategoryIDE,
			Match: MatchSpec{Any: []ClauseSpec{
				{Header: &HeaderMatchSpec{Name: "user-agent", Contains: "jetbrains"}},
				{Header: &HeaderMatchSpec{Name: "user-agent", Prefix: "junie/"}},
			}},
			VersionFrom: &VersionFromSpec{Header: "user-agent", Regex: `(?i)(?:jetbrains[^/]*/|junie/)([^\s]+)`},
		},

		// ── Desktop & Web LLM Chat Apps ────────────────────────────────────────
		{
			ID: "cherry-studio", Name: "Cherry Studio", Category: CategoryApp,
			Match: MatchSpec{Any: []ClauseSpec{
				{Header: &HeaderMatchSpec{Name: "x-title", Contains: "cherry studio"}},
				{Header: &HeaderMatchSpec{Name: "http-referer", Contains: "cherry-ai.com"}},
				{Header: &HeaderMatchSpec{Name: "user-agent", Contains: "cherrystudio"}},
			}},
			VersionFrom: &VersionFromSpec{Header: "user-agent", Regex: `(?i)cherrystudio/([^\s]+)`},
		},
		{
			ID: "open-webui", Name: "Open WebUI", Category: CategoryApp,
			Match: MatchSpec{Any: []ClauseSpec{
				{Header: &HeaderMatchSpec{Name: "x-title", Equals: "open webui"}},
				{Header: &HeaderMatchSpec{Name: "http-referer", Contains: "openwebui.com"}},
				{Header: &HeaderMatchSpec{Name: "user-agent", Contains: "open-webui"}},
			}},
			VersionFrom: &VersionFromSpec{Header: "user-agent", Regex: `(?i)open-webui/([^\s]+)`},
		},
		{
			ID: "lobechat", Name: "LobeChat", Category: CategoryApp,
			Match: MatchSpec{Any: []ClauseSpec{
				{Header: &HeaderMatchSpec{Name: "x-title", Contains: "lobechat"}},
				{Header: &HeaderMatchSpec{Name: "x-title", Contains: "lobehub"}},
				{Header: &HeaderMatchSpec{Name: "http-referer", Contains: "lobehub.com"}},
				{Header: &HeaderMatchSpec{Name: "http-referer", Contains: "lobechat"}},
			}},
		},
		{
			ID: "chatbox", Name: "Chatbox", Category: CategoryApp,
			Match: MatchSpec{Any: []ClauseSpec{
				{Header: &HeaderMatchSpec{Name: "x-title", Contains: "chatbox"}},
				{Header: &HeaderMatchSpec{Name: "http-referer", Contains: "chatboxai.app"}},
				{Header: &HeaderMatchSpec{Name: "user-agent", Prefix: "chatbox/"}},
			}},
			VersionFrom: &VersionFromSpec{Header: "user-agent", Regex: `(?i)chatbox/([^\s]+)`},
		},
		{
			ID: "sillytavern", Name: "SillyTavern", Category: CategoryApp,
			Match: MatchSpec{Any: []ClauseSpec{
				{Header: &HeaderMatchSpec{Name: "x-title", Equals: "sillytavern"}},
				{Header: &HeaderMatchSpec{Name: "http-referer", Contains: "sillytavern"}},
				{Header: &HeaderMatchSpec{Name: "user-agent", Contains: "sillytavern"}},
			}},
		},
		{
			ID: "librechat", Name: "LibreChat", Category: CategoryApp,
			Match: MatchSpec{Any: []ClauseSpec{
				{Header: &HeaderMatchSpec{Name: "x-title", Equals: "librechat"}},
				{Header: &HeaderMatchSpec{Name: "http-referer", Contains: "librechat"}},
			}},
		},
		{
			ID: "lm-studio", Name: "LM Studio", Category: CategoryApp,
			Match: MatchSpec{Any: []ClauseSpec{
				{Header: &HeaderMatchSpec{Name: "user-agent", Contains: "lmstudio/"}},
				{Header: &HeaderMatchSpec{Name: "user-agent", Contains: "lm studio"}},
				{Header: &HeaderMatchSpec{Name: "x-title", Equals: "lm studio"}},
			}},
			VersionFrom: &VersionFromSpec{Header: "user-agent", Regex: `(?i)lmstudio/([^\s]+)`},
		},
		{
			ID: "jan", Name: "Jan", Category: CategoryApp,
			Match: MatchSpec{Any: []ClauseSpec{
				{Header: &HeaderMatchSpec{Name: "user-agent", Prefix: "jan/"}},
				{Header: &HeaderMatchSpec{Name: "x-title", Equals: "jan"}},
				{Header: &HeaderMatchSpec{Name: "http-referer", Contains: "jan.ai"}},
			}},
			VersionFrom: &VersionFromSpec{Header: "user-agent", Regex: `(?i)^jan/([^\s]+)`},
		},
		{
			ID: "raycast", Name: "Raycast", Category: CategoryApp,
			Match: MatchSpec{Any: []ClauseSpec{
				{Header: &HeaderMatchSpec{Name: "user-agent", Prefix: "raycast/"}},
				{Header: &HeaderMatchSpec{Name: "x-title", Equals: "raycast"}},
			}},
			VersionFrom: &VersionFromSpec{Header: "user-agent", Regex: `(?i)^raycast/([^\s]+)`},
		},
		{
			ID: "warp", Name: "Warp", Category: CategoryApp,
			Match: MatchSpec{Any: []ClauseSpec{
				{Header: &HeaderMatchSpec{Name: "user-agent", Prefix: "warp/"}},
				{Header: &HeaderMatchSpec{Name: "x-title", Equals: "warp"}},
			}},
			VersionFrom: &VersionFromSpec{Header: "user-agent", Regex: `(?i)^warp/([^\s]+)`},
		},
		{
			ID: "dify", Name: "Dify", Category: CategoryApp,
			Match: MatchSpec{Any: []ClauseSpec{
				{Header: &HeaderMatchSpec{Name: "user-agent", Prefix: "dify/"}},
				{Header: &HeaderMatchSpec{Name: "x-title", Equals: "dify"}},
				{Header: &HeaderMatchSpec{Name: "http-referer", Contains: "dify.ai"}},
			}},
			VersionFrom: &VersionFromSpec{Header: "user-agent", Regex: `(?i)^dify/([^\s]+)`},
		},

		// ── Crabbro Internal ───────────────────────────────────────────────────
		{
			ID: "crabbro", Name: "Crabbro", Category: CategoryInternal,
			Match: MatchSpec{Any: []ClauseSpec{
				{Header: &HeaderMatchSpec{Name: "user-agent", Prefix: "crabbro-"}},
				{Header: &HeaderMatchSpec{Name: "user-agent", Prefix: "crabbro/"}},
			}},
			VersionFrom: &VersionFromSpec{Header: "user-agent", Regex: `(?i)^crabbro(?:-[a-z0-9-]+)?/([^\s]+)`},
		},
	}

	// Evaluated only after product rules AND X-Title / X-OpenRouter-Title fallback.
	fallbackSpecs := []RuleSpec{
		// ── AI Frameworks & SDKs ───────────────────────────────────────────────
		{
			ID: "vercel-ai-sdk", Name: "Vercel AI SDK", Category: CategorySDK,
			Match: MatchSpec{Any: []ClauseSpec{
				{Header: &HeaderMatchSpec{Name: "user-agent", Contains: "ai-sdk/"}},
			}},
			VersionFrom: &VersionFromSpec{Header: "user-agent", Regex: `(?i)ai-sdk/([^\s]+)`},
		},
		{
			ID: "litellm", Name: "LiteLLM", Category: CategorySDK,
			Match: MatchSpec{Any: []ClauseSpec{
				{Header: &HeaderMatchSpec{Name: "user-agent", Contains: "litellm/"}},
			}},
			VersionFrom: &VersionFromSpec{Header: "user-agent", Regex: `(?i)litellm/([^\s]+)`},
		},
		{
			ID: "langchain", Name: "LangChain", Category: CategorySDK,
			Match: MatchSpec{Any: []ClauseSpec{
				{Header: &HeaderMatchSpec{Name: "user-agent", Contains: "langchain"}},
			}},
			VersionFrom: &VersionFromSpec{Header: "user-agent", Regex: `(?i)langchain[^/]*/([^\s]+)`},
		},
		{
			ID: "openai-sdk", Name: "OpenAI SDK", Category: CategorySDK,
			Match: MatchSpec{Any: []ClauseSpec{
				{Header: &HeaderMatchSpec{Name: "user-agent", Prefix: "openai/"}},
				{Header: &HeaderMatchSpec{Name: "user-agent", Prefix: "openai-python/"}},
				{Header: &HeaderMatchSpec{Name: "user-agent", Prefix: "openai-go/"}},
				{Header: &HeaderMatchSpec{Name: "user-agent", Prefix: "openai-java/"}},
				{Header: &HeaderMatchSpec{Name: "user-agent", Prefix: "openai-dotnet/"}},
			}},
			VersionFrom: &VersionFromSpec{Header: "user-agent", Regex: `(?i)^openai(?:-[a-z]+)?(?:/[a-z]+)?[\s/]+([0-9][^\s]*)`},
		},
		{
			ID: "anthropic-sdk", Name: "Anthropic SDK", Category: CategorySDK,
			Match: MatchSpec{Any: []ClauseSpec{
				{Header: &HeaderMatchSpec{Name: "user-agent", Prefix: "anthropic/"}},
				{Header: &HeaderMatchSpec{Name: "user-agent", Prefix: "anthropic-python/"}},
				{Header: &HeaderMatchSpec{Name: "user-agent", Prefix: "anthropic-go/"}},
				{Header: &HeaderMatchSpec{Name: "user-agent", Prefix: "anthropic-typescript/"}},
				{Header: &HeaderMatchSpec{Name: "user-agent", Prefix: "anthropic-sdk"}},
			}},
			VersionFrom: &VersionFromSpec{Header: "user-agent", Regex: `(?i)^anthropic(?:-[a-z]+)?(?:/[a-z]+)?[\s/]+([0-9][^\s]*)`},
		},
		{
			ID: "google-genai-sdk", Name: "Google GenAI SDK", Category: CategorySDK,
			Match: MatchSpec{Any: []ClauseSpec{
				{Header: &HeaderMatchSpec{Name: "user-agent", Contains: "google-genai"}},
				{Header: &HeaderMatchSpec{Name: "user-agent", Contains: "google-generative-ai"}},
			}},
			VersionFrom: &VersionFromSpec{Header: "user-agent", Regex: `(?i)google-(?:genai|generative-ai)[^/]*/([0-9][^\s]*)`},
		},

		// ── CLI & HTTP Transport Fallbacks ─────────────────────────────────────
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
			ID: "httpie", Name: "HTTPie", Category: CategoryHTTP,
			Match: MatchSpec{Any: []ClauseSpec{
				{Header: &HeaderMatchSpec{Name: "user-agent", Prefix: "httpie/"}},
			}},
			VersionFrom: &VersionFromSpec{Header: "user-agent", Regex: `(?i)^httpie/([^\s]+)`},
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
			ID: "python-requests", Name: "Python Requests", Category: CategoryHTTP,
			Match: MatchSpec{Any: []ClauseSpec{
				{Header: &HeaderMatchSpec{Name: "user-agent", Prefix: "python-requests/"}},
			}},
			VersionFrom: &VersionFromSpec{Header: "user-agent", Regex: `(?i)^python-requests/([^\s]+)`},
		},
		{
			ID: "aiohttp", Name: "aiohttp", Category: CategoryHTTP,
			Match: MatchSpec{Any: []ClauseSpec{
				{Header: &HeaderMatchSpec{Name: "user-agent", Contains: "aiohttp/"}},
			}},
			VersionFrom: &VersionFromSpec{Header: "user-agent", Regex: `(?i)aiohttp/([^\s]+)`},
		},
		{
			ID: "axios", Name: "Axios", Category: CategoryHTTP,
			Match: MatchSpec{Any: []ClauseSpec{
				{Header: &HeaderMatchSpec{Name: "user-agent", Prefix: "axios/"}},
			}},
			VersionFrom: &VersionFromSpec{Header: "user-agent", Regex: `(?i)^axios/([^\s]+)`},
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
		{
			ID: "reqwest", Name: "reqwest", Category: CategoryHTTP,
			Match: MatchSpec{Any: []ClauseSpec{
				{Header: &HeaderMatchSpec{Name: "user-agent", Prefix: "reqwest/"}},
			}},
			VersionFrom: &VersionFromSpec{Header: "user-agent", Regex: `(?i)^reqwest/([^\s]+)`},
		},
		{
			ID: "okhttp", Name: "OkHttp", Category: CategoryHTTP,
			Match: MatchSpec{Any: []ClauseSpec{
				{Header: &HeaderMatchSpec{Name: "user-agent", Prefix: "okhttp/"}},
			}},
			VersionFrom: &VersionFromSpec{Header: "user-agent", Regex: `(?i)^okhttp/([^\s]+)`},
		},
	}

	return compileRuleList("products", productSpecs), compileRuleList("fallbacks", fallbackSpecs)
}
