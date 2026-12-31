// Package settings manages Crabbro's single authoritative scalar configuration
// file (~/.crabbro/config.yaml). It holds zero secrets and enforces strict
// precedence: explicit CLI flag > config.yaml > read-only legacy fallback >
// built-in defaults from internal/shared.
package settings

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v4"

	gwconfig "github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/gateway/reqattr"
	"github.com/lidessen/crabbro/internal/mitm"
	"github.com/lidessen/crabbro/internal/shared"
)

// ErrConfigConflict reports that config.yaml changed after the in-memory
// document was loaded, so saving it would silently overwrite another writer.
var ErrConfigConflict = errors.New("config conflict")

const (
	// FileName is the canonical daemon scalar settings filename under ~/.crabbro/.
	FileName     = "config.yaml"
	maxFileBytes = 64 << 10
	maxMITMPats  = 128

	// Apply modes indicate how a setting change takes effect on a running daemon.
	ApplyLive            = "live"
	ApplyGatewayReload   = "gateway-reload"
	ApplyRestartRequired = "restart-required"

	// Value sources reported by config list / GET /v1/settings.
	SourceDefault = "default"
	SourceFile    = "file"
	SourceLegacy  = "legacy"
	SourceEnv     = "env"
	SourceFlag    = "flag"

	// Canonical dot-separated setting keys.
	KeyProxyAddr             = "proxy.addr"
	KeyAPITCPAddr            = "api.tcp_addr"
	KeyRingBufferSize        = "ring_buffer_size"
	KeyHistoryEnabled        = "history.enabled"
	KeyHistoryRetention      = "history.retention"
	KeyHistoryMaxRows        = "history.max_rows"
	KeyMITMEnabled           = "mitm.enabled"
	KeyMITMAllow             = "mitm.allow"
	KeyMITMDeny              = "mitm.deny"
	KeyGatewayListenAddr     = "gateway.listen_addr"
	KeyGatewayTrustedProxies = "gateway.trusted_proxies"
	KeyGatewayNoAuthCIDRs    = "gateway.no_auth_cidrs"
	KeyGatewayCaptureMode    = "gateway.capture_mode"
	KeyGatewayMaxRequestBody = "gateway.max_request_body"
	KeyGatewayUsageRetention = "gateway.usage_retention"
)

// File represents the persisted YAML document at ~/.crabbro/config.yaml.
// Pointer fields distinguish explicit values from omitted keys.
type File struct {
	Version        int          `yaml:"version,omitempty" json:"version,omitempty"`
	Proxy          *ProxyFile   `yaml:"proxy,omitempty" json:"proxy,omitempty"`
	API            *APIFile     `yaml:"api,omitempty" json:"api,omitempty"`
	RingBufferSize *int         `yaml:"ring_buffer_size,omitempty" json:"ring_buffer_size,omitempty"`
	History        *HistoryFile `yaml:"history,omitempty" json:"history,omitempty"`
	MITM           *MITMFile    `yaml:"mitm,omitempty" json:"mitm,omitempty"`
	Gateway        *GatewayFile `yaml:"gateway,omitempty" json:"gateway,omitempty"`

	// base records the on-disk revision this document was loaded from. It is
	// never serialized; SaveFile uses it for optimistic conflict detection.
	base *fileBase
}

type fileBase struct {
	exists bool
	digest [32]byte
	size   int64
}

func (b fileBase) equal(other fileBase) bool {
	if b.exists != other.exists {
		return false
	}
	if !b.exists {
		return true
	}
	return b.size == other.size && b.digest == other.digest
}

type ProxyFile struct {
	Addr *string `yaml:"addr,omitempty" json:"addr,omitempty"`
}

type APIFile struct {
	TCPAddr *string `yaml:"tcp_addr,omitempty" json:"tcp_addr,omitempty"`
}

type HistoryFile struct {
	Enabled   *bool   `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	Retention *string `yaml:"retention,omitempty" json:"retention,omitempty"`
	MaxRows   *int    `yaml:"max_rows,omitempty" json:"max_rows,omitempty"`
}

type MITMFile struct {
	Enabled *bool     `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	Allow   *[]string `yaml:"allow,omitempty" json:"allow,omitempty"`
	Deny    *[]string `yaml:"deny,omitempty" json:"deny,omitempty"`
}

type GatewayFile struct {
	ListenAddr     *string   `yaml:"listen_addr,omitempty" json:"listen_addr,omitempty"`
	TrustedProxies *[]string `yaml:"trusted_proxies,omitempty" json:"trusted_proxies,omitempty"`
	NoAuthCIDRs    *[]string `yaml:"no_auth_cidrs,omitempty" json:"no_auth_cidrs,omitempty"`
	CaptureMode    *string   `yaml:"capture_mode,omitempty" json:"capture_mode,omitempty"`
	MaxRequestBody *int64    `yaml:"max_request_body,omitempty" json:"max_request_body,omitempty"`
	UsageRetention *string   `yaml:"usage_retention,omitempty" json:"usage_retention,omitempty"`
}

// Values holds concrete resolved daemon settings.
type Values struct {
	ProxyAddr             string
	APITCPAddr            string
	RingBufferSize        int
	HistoryEnabled        bool
	HistoryRetention      time.Duration
	HistoryMaxRows        int
	MITMEnabled           bool
	MITMAllow             []string
	MITMDeny              []string
	GatewayListenAddr     string
	GatewayTrustedProxies []string
	GatewayNoAuthCIDRs    []string
	GatewayCaptureMode    string
	GatewayMaxRequestBody int64
	GatewayUsageRetention time.Duration
}

// DefaultValues returns built-in defaults derived strictly from internal/shared.
func DefaultValues() Values {
	return Values{
		ProxyAddr:             shared.DefaultProxyAddr,
		APITCPAddr:            shared.DefaultTCPAddr,
		RingBufferSize:        shared.DefaultRingBufferCapacity,
		HistoryEnabled:        true,
		HistoryRetention:      shared.DefaultHistoryRetention,
		HistoryMaxRows:        shared.DefaultHistoryMaxRows,
		MITMEnabled:           false,
		MITMAllow:             []string{},
		MITMDeny:              []string{},
		GatewayListenAddr:     shared.DefaultGatewayAddr,
		GatewayTrustedProxies: []string{},
		GatewayNoAuthCIDRs:    []string{},
		GatewayCaptureMode:    "preview",
		GatewayMaxRequestBody: shared.DefaultMaxGatewayRequestBody,
		GatewayUsageRetention: shared.DefaultGatewayUsageRetention,
	}
}

// KeySpec describes one canonical setting key.
type KeySpec struct {
	Key         string
	Type        string // string | bool | int | duration | string_list
	ApplyMode   string // live | gateway-reload | restart-required
	Description string
}

var keySpecs = []KeySpec{
	{Key: KeyProxyAddr, Type: "string", ApplyMode: ApplyRestartRequired, Description: "HTTP forward proxy listen address"},
	{Key: KeyAPITCPAddr, Type: "string", ApplyMode: ApplyRestartRequired, Description: "Control API TCP fallback address"},
	{Key: KeyRingBufferSize, Type: "int", ApplyMode: ApplyRestartRequired, Description: "In-memory captured request ring capacity"},
	{Key: KeyHistoryEnabled, Type: "bool", ApplyMode: ApplyRestartRequired, Description: "Persist captured exchanges to history.db"},
	{Key: KeyHistoryRetention, Type: "duration", ApplyMode: ApplyRestartRequired, Description: "Retention window for history.db"},
	{Key: KeyHistoryMaxRows, Type: "int", ApplyMode: ApplyRestartRequired, Description: "Maximum stored rows in history.db"},
	{Key: KeyMITMEnabled, Type: "bool", ApplyMode: ApplyLive, Description: "Enable HTTPS MITM interception"},
	{Key: KeyMITMAllow, Type: "string_list", ApplyMode: ApplyLive, Description: "Allowed domain/IP patterns for HTTPS MITM"},
	{Key: KeyMITMDeny, Type: "string_list", ApplyMode: ApplyLive, Description: "Denied domain/IP patterns for HTTPS MITM"},
	{Key: KeyGatewayListenAddr, Type: "string", ApplyMode: ApplyGatewayReload, Description: "Gateway listen address (0.0.0.0:23881 for LAN, off to disable)"},
	{Key: KeyGatewayTrustedProxies, Type: "string_list", ApplyMode: ApplyGatewayReload, Description: "Trusted proxy IPs/CIDRs for client IP extraction"},
	{Key: KeyGatewayNoAuthCIDRs, Type: "string_list", ApplyMode: ApplyGatewayReload, Description: "Client IPs/CIDRs allowed tokenless gateway access (e.g. local container bridge 172.17.0.0/16)"},
	{Key: KeyGatewayCaptureMode, Type: "string", ApplyMode: ApplyGatewayReload, Description: "Gateway exchange capture mode (preview, metadata-only, off)"},
	{Key: KeyGatewayMaxRequestBody, Type: "int", ApplyMode: ApplyGatewayReload, Description: "Maximum gateway request body size in bytes"},
	{Key: KeyGatewayUsageRetention, Type: "duration", ApplyMode: ApplyRestartRequired, Description: "Retention window for gateway usage.db accounting"},
}

var keySpecByName = func() map[string]KeySpec {
	m := make(map[string]KeySpec, len(keySpecs))
	for _, s := range keySpecs {
		m[s.Key] = s
	}
	return m
}()

// Keys returns all supported setting specifications in canonical display order.
func Keys() []KeySpec {
	out := make([]KeySpec, len(keySpecs))
	copy(out, keySpecs)
	return out
}

// LookupSpec returns the specification for key if known.
func LookupSpec(key string) (KeySpec, bool) {
	s, ok := keySpecByName[strings.TrimSpace(key)]
	return s, ok
}

// Path returns the canonical config.yaml path under stateDir (~/.crabbro).
func Path(stateDir string) string {
	return filepath.Join(stateDir, FileName)
}

// Loaded bundles the parsed config.yaml plus optional read-only legacy fallbacks.
type Loaded struct {
	Path            string
	File            File
	FileExists      bool
	LegacyMITM      *mitm.StartupPolicy
	LegacyMITMFound bool
	LegacyGW        *gwconfig.ServerConfig
	LegacyGWFound   bool
}

// LoadFile reads and validates only ~/.crabbro/config.yaml without legacy fallback.
func LoadFile(stateDir string) (File, bool, error) {
	if strings.TrimSpace(stateDir) == "" {
		return File{Version: 1}, false, nil
	}
	path := Path(stateDir)
	info, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return File{Version: 1, base: &fileBase{exists: false}}, false, nil
		}
		return File{}, false, fmt.Errorf("read %s: %w", FileName, err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o022 != 0 {
		return File{}, false, fmt.Errorf("%s must be a regular file that only its owner can write", FileName)
	}
	f, err := os.Open(path)
	if err != nil {
		return File{}, false, fmt.Errorf("open %s: %w", FileName, err)
	}
	defer f.Close()
	if opened, err := f.Stat(); err != nil || !os.SameFile(info, opened) || opened.Mode().Perm()&0o022 != 0 {
		return File{}, false, fmt.Errorf("%s changed while opening", FileName)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxFileBytes+1))
	if err != nil {
		return File{}, false, fmt.Errorf("read %s: %w", FileName, err)
	}
	if len(data) > maxFileBytes {
		return File{}, false, fmt.Errorf("%s exceeds 64 KiB", FileName)
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return File{Version: 1, base: &fileBase{exists: true, digest: sha256.Sum256(data), size: int64(len(data))}}, true, nil
	}
	var doc File
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&doc); err != nil {
		return File{}, false, fmt.Errorf("parse %s: %w", FileName, err)
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return File{}, false, fmt.Errorf("%s must contain one YAML document", FileName)
	}
	if doc.Version == 0 {
		doc.Version = 1
	}
	if err := ValidateFile(&doc); err != nil {
		return File{}, false, err
	}
	doc.base = &fileBase{exists: true, digest: sha256.Sum256(data), size: int64(len(data))}
	return doc, true, nil
}

// Load reads ~/.crabbro/config.yaml and (read-only) legacy mitm.yaml and
// gateway/server.yaml for sections omitted from config.yaml.
func Load(stateDir string) (Loaded, error) {
	doc, exists, err := LoadFile(stateDir)
	if err != nil {
		return Loaded{}, err
	}
	res := Loaded{
		Path:       Path(stateDir),
		File:       doc,
		FileExists: exists,
	}

	// Read-only legacy fallback for mitm.yaml when any MITM key is unset in config.yaml.
	needLegacyMITM := doc.MITM == nil || doc.MITM.Enabled == nil || doc.MITM.Allow == nil || doc.MITM.Deny == nil
	if needLegacyMITM && stateDir != "" {
		legacyPath := filepath.Join(stateDir, "mitm.yaml")
		if _, statErr := os.Lstat(legacyPath); statErr == nil {
			p, err := mitm.LoadStartupPolicy(stateDir)
			if err != nil {
				return Loaded{}, err
			}
			res.LegacyMITM = &p
			res.LegacyMITMFound = true
			warnLegacyConfig(legacyPath, Path(stateDir))
		}
	}

	// Read-only legacy fallback for gateway/server.yaml when listener keys are unset.
	needLegacyGW := doc.Gateway == nil || doc.Gateway.ListenAddr == nil || doc.Gateway.TrustedProxies == nil
	if needLegacyGW && stateDir != "" {
		gwRoot := filepath.Join(stateDir, "gateway")
		sc, found, err := gwconfig.LoadServerConfig(gwRoot)
		if err != nil {
			return Loaded{}, err
		}
		if found {
			res.LegacyGW = &sc
			res.LegacyGWFound = true
			warnLegacyConfig(filepath.Join(gwRoot, gwconfig.ServerConfigFile), Path(stateDir))
		}
	}

	return res, nil
}

func warnLegacyConfig(legacyPath, configPath string) {
	fmt.Fprintf(os.Stderr, "warning: legacy %s is deprecated; reading fallback settings from it; move these settings into %s and remove the legacy file\n", legacyPath, configPath)
}

func snapshotFileBase(path string) (fileBase, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return fileBase{exists: false}, nil
	}
	if err != nil {
		return fileBase{}, fmt.Errorf("stat %s: %w", FileName, err)
	}
	if !info.Mode().IsRegular() {
		return fileBase{}, fmt.Errorf("%s must be a regular file", FileName)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return fileBase{}, fmt.Errorf("read %s: %w", FileName, err)
	}
	return fileBase{exists: true, digest: sha256.Sum256(data), size: int64(len(data))}, nil
}

// SaveFile atomically writes ~/.crabbro/config.yaml with mode 0600. When doc
// was loaded from disk, SaveFile rejects the write if the file changed in the
// meantime, so concurrent CLI and daemon writers cannot silently overwrite
// each other. The returned File has a fresh base revision for sequential saves;
// sibling clones sharing the old base pointer remain unchanged.
func SaveFile(stateDir string, doc File) (File, error) {
	if strings.TrimSpace(stateDir) == "" {
		return File{}, fmt.Errorf("state directory is required")
	}
	doc.Version = 1
	pruneEmptySections(&doc)
	if err := ValidateFile(&doc); err != nil {
		return File{}, err
	}
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		return File{}, err
	}
	unlock, err := lockStateDir(stateDir)
	if err != nil {
		return File{}, fmt.Errorf("lock %s: %w", FileName, err)
	}
	defer unlock()
	if doc.base != nil {
		current, err := snapshotFileBase(Path(stateDir))
		if err != nil {
			return File{}, err
		}
		if !current.equal(*doc.base) {
			return File{}, fmt.Errorf("%w: %s changed since it was loaded; reload and retry", ErrConfigConflict, FileName)
		}
	}
	data, err := yaml.Marshal(&doc)
	if err != nil {
		return File{}, err
	}
	if err := shared.WriteFileAtomic(Path(stateDir), data, 0o600); err != nil {
		return File{}, err
	}
	doc.base = &fileBase{exists: true, digest: sha256.Sum256(data), size: int64(len(data))}
	return doc, nil
}

func pruneEmptySections(doc *File) {
	if doc.Proxy != nil && doc.Proxy.Addr == nil {
		doc.Proxy = nil
	}
	if doc.API != nil && doc.API.TCPAddr == nil {
		doc.API = nil
	}
	if doc.History != nil && doc.History.Enabled == nil && doc.History.Retention == nil && doc.History.MaxRows == nil {
		doc.History = nil
	}
	if doc.MITM != nil && doc.MITM.Enabled == nil && doc.MITM.Allow == nil && doc.MITM.Deny == nil {
		doc.MITM = nil
	}
	if doc.Gateway != nil && doc.Gateway.ListenAddr == nil && doc.Gateway.TrustedProxies == nil &&
		doc.Gateway.NoAuthCIDRs == nil && doc.Gateway.CaptureMode == nil &&
		doc.Gateway.MaxRequestBody == nil && doc.Gateway.UsageRetention == nil {
		doc.Gateway = nil
	}
}

// ValidateFile validates and normalizes every explicitly set field in doc.
func ValidateFile(doc *File) error {
	if doc == nil {
		return nil
	}
	if doc.Version != 0 && doc.Version != 1 {
		return fmt.Errorf("unsupported %s version %d (expected 1)", FileName, doc.Version)
	}
	if doc.Proxy != nil && doc.Proxy.Addr != nil {
		addr := strings.TrimSpace(*doc.Proxy.Addr)
		if err := validateHostPort(addr, false); err != nil {
			return fmt.Errorf("%s: %w", KeyProxyAddr, err)
		}
		*doc.Proxy.Addr = addr
	}
	if doc.API != nil && doc.API.TCPAddr != nil {
		addr := strings.TrimSpace(*doc.API.TCPAddr)
		if addr != "" {
			if err := validateHostPort(addr, false); err != nil {
				return fmt.Errorf("%s: %w", KeyAPITCPAddr, err)
			}
		}
		*doc.API.TCPAddr = addr
	}
	if doc.RingBufferSize != nil && *doc.RingBufferSize < 1 {
		return fmt.Errorf("%s must be >= 1", KeyRingBufferSize)
	}
	if doc.History != nil {
		if doc.History.Retention != nil {
			s := strings.TrimSpace(*doc.History.Retention)
			if d, err := parsePositiveDuration(s); err != nil || d <= 0 {
				return fmt.Errorf("%s: invalid duration %q", KeyHistoryRetention, s)
			}
			*doc.History.Retention = s
		}
		if doc.History.MaxRows != nil && *doc.History.MaxRows < 1 {
			return fmt.Errorf("%s must be >= 1", KeyHistoryMaxRows)
		}
	}
	if doc.MITM != nil {
		if doc.MITM.Allow != nil {
			norm, err := normalizeMITMPatterns(KeyMITMAllow, *doc.MITM.Allow)
			if err != nil {
				return err
			}
			*doc.MITM.Allow = norm
		}
		if doc.MITM.Deny != nil {
			norm, err := normalizeMITMPatterns(KeyMITMDeny, *doc.MITM.Deny)
			if err != nil {
				return err
			}
			*doc.MITM.Deny = norm
		}
	}
	if doc.Gateway != nil {
		if doc.Gateway.ListenAddr != nil {
			addr := strings.TrimSpace(*doc.Gateway.ListenAddr)
			if err := validateHostPort(addr, true); err != nil {
				return fmt.Errorf("%s: %w", KeyGatewayListenAddr, err)
			}
			*doc.Gateway.ListenAddr = addr
		}
		if doc.Gateway.TrustedProxies != nil {
			cleaned := cleanStringList(*doc.Gateway.TrustedProxies)
			if _, err := reqattr.ParseTrustedProxies(cleaned); err != nil {
				return fmt.Errorf("%s: %w", KeyGatewayTrustedProxies, err)
			}
			*doc.Gateway.TrustedProxies = cleaned
		}
		if doc.Gateway.NoAuthCIDRs != nil {
			cleaned := cleanStringList(*doc.Gateway.NoAuthCIDRs)
			if err := validateNoAuthCIDRs(cleaned); err != nil {
				return fmt.Errorf("%s: %w", KeyGatewayNoAuthCIDRs, err)
			}
			*doc.Gateway.NoAuthCIDRs = cleaned
		}
		if doc.Gateway.CaptureMode != nil {
			m := strings.ToLower(strings.TrimSpace(*doc.Gateway.CaptureMode))
			switch m {
			case "preview", "metadata-only", "off":
			default:
				return fmt.Errorf("%s: invalid mode %q (expected preview, metadata-only, or off)", KeyGatewayCaptureMode, m)
			}
			*doc.Gateway.CaptureMode = m
		}
		if doc.Gateway.MaxRequestBody != nil && *doc.Gateway.MaxRequestBody < 1024 {
			return fmt.Errorf("%s must be >= 1024 bytes", KeyGatewayMaxRequestBody)
		}
		if doc.Gateway.UsageRetention != nil {
			s := strings.TrimSpace(*doc.Gateway.UsageRetention)
			if d, err := parsePositiveDuration(s); err != nil || d <= 0 {
				return fmt.Errorf("%s: invalid duration %q", KeyGatewayUsageRetention, s)
			}
			*doc.Gateway.UsageRetention = s
		}
	}
	return nil
}

func validateHostPort(addr string, allowOff bool) error {
	if addr == "" {
		return fmt.Errorf("address cannot be empty")
	}
	if allowOff && (strings.EqualFold(addr, "off") || strings.EqualFold(addr, "disabled")) {
		return nil
	}
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("invalid host:port %q: %w", addr, err)
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 0 || n > 65535 {
		return fmt.Errorf("invalid port %q", port)
	}
	return nil
}

func normalizeMITMPatterns(key string, raw []string) ([]string, error) {
	if len(raw) > maxMITMPats {
		return nil, fmt.Errorf("%s accepts at most %d patterns", key, maxMITMPats)
	}
	seen := make(map[string]bool, len(raw))
	out := make([]string, 0, len(raw))
	for i, p := range raw {
		norm, ok := mitm.NormalizeHostPattern(strings.TrimSpace(p))
		if !ok {
			return nil, fmt.Errorf("%s[%d]: invalid host pattern %q", key, i, p)
		}
		if !seen[norm] {
			seen[norm] = true
			out = append(out, norm)
		}
	}
	return out, nil
}

func cleanStringList(raw []string) []string {
	out := make([]string, 0, len(raw))
	seen := make(map[string]bool, len(raw))
	for _, item := range raw {
		for _, part := range strings.Split(item, ",") {
			if s := strings.TrimSpace(part); s != "" && !seen[s] {
				seen[s] = true
				out = append(out, s)
			}
		}
	}
	return out
}

func validateNoAuthCIDRs(entries []string) error {
	if _, err := reqattr.ParseTrustedProxies(entries); err != nil {
		return err
	}
	for _, s := range entries {
		if strings.Contains(s, "/") {
			p, err := netip.ParsePrefix(s)
			if err != nil {
				return fmt.Errorf("invalid CIDR %q: %w", s, err)
			}
			if p.Bits() == 0 {
				return fmt.Errorf("wildcard CIDR %q is not allowed in %s", s, KeyGatewayNoAuthCIDRs)
			}
		}
	}
	return nil
}

func parsePositiveDuration(raw string) (time.Duration, error) {
	d, err := gwconfig.ParseDuration(raw)
	if err == nil && d > 0 {
		return d, nil
	}
	d, err = time.ParseDuration(raw)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("invalid duration %q", raw)
	}
	return d, nil
}

// Entry describes one setting's resolved value, persisted value, default, and source.
type Entry struct {
	Key         string `json:"key"`
	Type        string `json:"type"`
	ApplyMode   string `json:"applyMode"`
	Description string `json:"description"`
	Value       any    `json:"value"`
	Saved       any    `json:"saved,omitempty"`
	Default     any    `json:"default"`
	Source      string `json:"source"`
}

// Resolved holds concrete runtime Values plus per-key provenance metadata.
type Resolved struct {
	Values  Values
	Entries []Entry
	ByKey   map[string]Entry
	// Err records an invalid environment value encountered by Resolve. Callers
	// that need fail-closed behavior use ResolveEnv and check the returned error.
	Err error
}

// Resolve computes effective daemon values and per-key metadata using strict
// precedence: flagOverrides > environment > loaded.File > legacy fallback >
// DefaultValues. Invalid environment values are recorded in Resolved.Err; use
// ResolveEnv when the caller must fail closed.
func Resolve(loaded Loaded, flagOverrides map[string]any) Resolved {
	res, err := ResolveEnv(loaded, flagOverrides, os.LookupEnv)
	if err != nil {
		res.Err = err
	}
	return res
}

// EnvVarForSetting returns the documented CRABBRO_* environment variable for a
// canonical setting key, or an empty string when the key has no environment
// override. Environment values sit between CLI flags and config.yaml.
func EnvVarForSetting(key string) string {
	for _, spec := range settingEnvVars {
		if spec.Key == key {
			return spec.Name
		}
	}
	return ""
}

type settingEnvVar struct {
	Name string
	Key  string
}

var settingEnvVars = []settingEnvVar{
	{"CRABBRO_PROXY_ADDR", KeyProxyAddr},
	{"CRABBRO_API_TCP_ADDR", KeyAPITCPAddr},
	{"CRABBRO_RING_BUFFER_SIZE", KeyRingBufferSize},
	{"CRABBRO_HISTORY_ENABLED", KeyHistoryEnabled},
	{"CRABBRO_HISTORY_RETENTION", KeyHistoryRetention},
	{"CRABBRO_HISTORY_MAX_ROWS", KeyHistoryMaxRows},
	{"CRABBRO_MITM_ENABLED", KeyMITMEnabled},
	{"CRABBRO_MITM_ALLOW", KeyMITMAllow},
	{"CRABBRO_MITM_DENY", KeyMITMDeny},
	{"CRABBRO_GATEWAY_LISTEN_ADDR", KeyGatewayListenAddr},
	{"CRABBRO_GATEWAY_TRUSTED_PROXIES", KeyGatewayTrustedProxies},
	{"CRABBRO_GATEWAY_NO_AUTH_CIDRS", KeyGatewayNoAuthCIDRs},
	{"CRABBRO_GATEWAY_CAPTURE_MODE", KeyGatewayCaptureMode},
	{"CRABBRO_GATEWAY_MAX_REQUEST_BODY", KeyGatewayMaxRequestBody},
	{"CRABBRO_GATEWAY_USAGE_RETENTION", KeyGatewayUsageRetention},
}

// ResolveEnv computes effective daemon values with an injected environment
// lookup. Any present environment variable (including an empty string) is an
// explicit higher-precedence source and must parse successfully; invalid
// values fail closed instead of silently falling back.
func ResolveEnv(loaded Loaded, flagOverrides map[string]any, lookupEnv func(string) (string, bool)) (Resolved, error) {
	if lookupEnv == nil {
		lookupEnv = os.LookupEnv
	}
	envOverrides, err := parseSettingEnv(lookupEnv)
	if err != nil {
		return Resolved{}, err
	}
	defs := DefaultValues()
	vals := defs

	type meta struct {
		saved  any
		source string
	}
	metas := make(map[string]meta, len(keySpecs))
	for _, s := range keySpecs {
		metas[s.Key] = meta{source: SourceDefault}
	}

	// 1. Legacy read-only fallbacks.
	if loaded.LegacyMITM != nil {
		vals.MITMEnabled = loaded.LegacyMITM.Enabled
		metas[KeyMITMEnabled] = meta{saved: loaded.LegacyMITM.Enabled, source: SourceLegacy}
		vals.MITMAllow = slices.Clone(loaded.LegacyMITM.Allow)
		if vals.MITMAllow == nil {
			vals.MITMAllow = []string{}
		}
		metas[KeyMITMAllow] = meta{saved: slices.Clone(vals.MITMAllow), source: SourceLegacy}
		vals.MITMDeny = slices.Clone(loaded.LegacyMITM.Deny)
		if vals.MITMDeny == nil {
			vals.MITMDeny = []string{}
		}
		metas[KeyMITMDeny] = meta{saved: slices.Clone(vals.MITMDeny), source: SourceLegacy}
	}
	if loaded.LegacyGW != nil {
		if loaded.LegacyGW.ListenAddr != "" {
			vals.GatewayListenAddr = loaded.LegacyGW.ListenAddr
			metas[KeyGatewayListenAddr] = meta{saved: loaded.LegacyGW.ListenAddr, source: SourceLegacy}
		}
		if len(loaded.LegacyGW.TrustedProxies) > 0 {
			vals.GatewayTrustedProxies = slices.Clone(loaded.LegacyGW.TrustedProxies)
			metas[KeyGatewayTrustedProxies] = meta{saved: slices.Clone(vals.GatewayTrustedProxies), source: SourceLegacy}
		}
	}

	// 2. config.yaml overrides legacy and defaults.
	doc := loaded.File
	if doc.Proxy != nil && doc.Proxy.Addr != nil {
		vals.ProxyAddr = *doc.Proxy.Addr
		metas[KeyProxyAddr] = meta{saved: vals.ProxyAddr, source: SourceFile}
	}
	if doc.API != nil && doc.API.TCPAddr != nil {
		vals.APITCPAddr = *doc.API.TCPAddr
		metas[KeyAPITCPAddr] = meta{saved: vals.APITCPAddr, source: SourceFile}
	}
	if doc.RingBufferSize != nil {
		vals.RingBufferSize = *doc.RingBufferSize
		metas[KeyRingBufferSize] = meta{saved: vals.RingBufferSize, source: SourceFile}
	}
	if doc.History != nil {
		if doc.History.Enabled != nil {
			vals.HistoryEnabled = *doc.History.Enabled
			metas[KeyHistoryEnabled] = meta{saved: vals.HistoryEnabled, source: SourceFile}
		}
		if doc.History.Retention != nil {
			if d, err := parsePositiveDuration(*doc.History.Retention); err == nil {
				vals.HistoryRetention = d
				metas[KeyHistoryRetention] = meta{saved: *doc.History.Retention, source: SourceFile}
			}
		}
		if doc.History.MaxRows != nil {
			vals.HistoryMaxRows = *doc.History.MaxRows
			metas[KeyHistoryMaxRows] = meta{saved: vals.HistoryMaxRows, source: SourceFile}
		}
	}
	if doc.MITM != nil {
		if doc.MITM.Enabled != nil {
			vals.MITMEnabled = *doc.MITM.Enabled
			metas[KeyMITMEnabled] = meta{saved: vals.MITMEnabled, source: SourceFile}
		}
		if doc.MITM.Allow != nil {
			vals.MITMAllow = nonNilSlice(*doc.MITM.Allow)
			metas[KeyMITMAllow] = meta{saved: slices.Clone(vals.MITMAllow), source: SourceFile}
		}
		if doc.MITM.Deny != nil {
			vals.MITMDeny = nonNilSlice(*doc.MITM.Deny)
			metas[KeyMITMDeny] = meta{saved: slices.Clone(vals.MITMDeny), source: SourceFile}
		}
	}
	if doc.Gateway != nil {
		if doc.Gateway.ListenAddr != nil {
			vals.GatewayListenAddr = *doc.Gateway.ListenAddr
			metas[KeyGatewayListenAddr] = meta{saved: vals.GatewayListenAddr, source: SourceFile}
		}
		if doc.Gateway.TrustedProxies != nil {
			vals.GatewayTrustedProxies = nonNilSlice(*doc.Gateway.TrustedProxies)
			metas[KeyGatewayTrustedProxies] = meta{saved: slices.Clone(vals.GatewayTrustedProxies), source: SourceFile}
		}
		if doc.Gateway.NoAuthCIDRs != nil {
			vals.GatewayNoAuthCIDRs = nonNilSlice(*doc.Gateway.NoAuthCIDRs)
			metas[KeyGatewayNoAuthCIDRs] = meta{saved: slices.Clone(vals.GatewayNoAuthCIDRs), source: SourceFile}
		}
		if doc.Gateway.CaptureMode != nil {
			vals.GatewayCaptureMode = *doc.Gateway.CaptureMode
			metas[KeyGatewayCaptureMode] = meta{saved: vals.GatewayCaptureMode, source: SourceFile}
		}
		if doc.Gateway.MaxRequestBody != nil {
			vals.GatewayMaxRequestBody = *doc.Gateway.MaxRequestBody
			metas[KeyGatewayMaxRequestBody] = meta{saved: vals.GatewayMaxRequestBody, source: SourceFile}
		}
		if doc.Gateway.UsageRetention != nil {
			if d, err := parsePositiveDuration(*doc.Gateway.UsageRetention); err == nil {
				vals.GatewayUsageRetention = d
				metas[KeyGatewayUsageRetention] = meta{saved: *doc.Gateway.UsageRetention, source: SourceFile}
			}
		}
	}

	// 3. Environment overrides config/legacy/defaults and loses only to flags.
	for key, v := range envOverrides {
		if _, ok := keySpecByName[key]; !ok {
			continue
		}
		m := metas[key]
		m.source = SourceEnv
		metas[key] = m
		applyResolvedValue(&vals, key, v)
	}

	// 4. Explicit CLI flags take highest precedence (process-local).
	for key, v := range flagOverrides {
		if _, ok := keySpecByName[key]; !ok {
			continue
		}
		m := metas[key]
		m.source = SourceFlag
		metas[key] = m
		applyResolvedValue(&vals, key, v)
	}

	entries := make([]Entry, 0, len(keySpecs))
	byKey := make(map[string]Entry, len(keySpecs))
	for _, spec := range keySpecs {
		m := metas[spec.Key]
		e := Entry{
			Key:         spec.Key,
			Type:        spec.Type,
			ApplyMode:   spec.ApplyMode,
			Description: spec.Description,
			Value:       valueForKey(vals, spec.Key),
			Saved:       m.saved,
			Default:     valueForKey(defs, spec.Key),
			Source:      m.source,
		}
		entries = append(entries, e)
		byKey[spec.Key] = e
	}
	return Resolved{Values: vals, Entries: entries, ByKey: byKey}, nil
}

func applyResolvedValue(vals *Values, key string, v any) {
	switch key {
	case KeyProxyAddr:
		if s, ok := v.(string); ok {
			vals.ProxyAddr = s
		}
	case KeyAPITCPAddr:
		if s, ok := v.(string); ok {
			vals.APITCPAddr = s
		}
	case KeyRingBufferSize:
		if n, ok := v.(int); ok {
			vals.RingBufferSize = n
		}
	case KeyHistoryEnabled:
		if b, ok := v.(bool); ok {
			vals.HistoryEnabled = b
		}
	case KeyHistoryRetention:
		if d, ok := v.(time.Duration); ok {
			vals.HistoryRetention = d
		}
	case KeyHistoryMaxRows:
		if n, ok := v.(int); ok {
			vals.HistoryMaxRows = n
		}
	case KeyMITMEnabled:
		if b, ok := v.(bool); ok {
			vals.MITMEnabled = b
		}
	case KeyMITMAllow:
		if s, ok := v.([]string); ok {
			vals.MITMAllow = nonNilSlice(s)
		}
	case KeyMITMDeny:
		if s, ok := v.([]string); ok {
			vals.MITMDeny = nonNilSlice(s)
		}
	case KeyGatewayListenAddr:
		if s, ok := v.(string); ok {
			vals.GatewayListenAddr = s
		}
	case KeyGatewayTrustedProxies:
		if s, ok := v.([]string); ok {
			vals.GatewayTrustedProxies = nonNilSlice(s)
		}
	case KeyGatewayNoAuthCIDRs:
		if s, ok := v.([]string); ok {
			vals.GatewayNoAuthCIDRs = nonNilSlice(s)
		}
	case KeyGatewayCaptureMode:
		if s, ok := v.(string); ok {
			vals.GatewayCaptureMode = s
		}
	case KeyGatewayMaxRequestBody:
		if n, ok := v.(int64); ok {
			vals.GatewayMaxRequestBody = n
		}
	case KeyGatewayUsageRetention:
		if d, ok := v.(time.Duration); ok {
			vals.GatewayUsageRetention = d
		}
	}
}

func parseSettingEnv(lookupEnv func(string) (string, bool)) (map[string]any, error) {
	out := map[string]any{}
	for _, spec := range settingEnvVars {
		raw, ok := lookupEnv(spec.Name)
		if !ok {
			continue
		}
		val, err := parseSettingEnvValue(spec.Name, spec.Key, raw)
		if err != nil {
			return nil, err
		}
		out[spec.Key] = val
	}
	return out, nil
}

func parseSettingEnvValue(name, key, raw string) (any, error) {
	trimmed := strings.TrimSpace(raw)
	bad := func(format string, args ...any) (any, error) {
		return nil, fmt.Errorf("invalid %s: %s", name, fmt.Sprintf(format, args...))
	}
	switch key {
	case KeyProxyAddr:
		if trimmed == "" {
			return bad("address cannot be empty")
		}
		if err := validateHostPort(trimmed, false); err != nil {
			return bad("%v", err)
		}
		return trimmed, nil
	case KeyAPITCPAddr:
		if trimmed != "" {
			if err := validateHostPort(trimmed, false); err != nil {
				return bad("%v", err)
			}
		}
		return trimmed, nil
	case KeyRingBufferSize:
		n, err := strconv.Atoi(trimmed)
		if err != nil || n < 1 {
			return bad("expected an integer >= 1")
		}
		return n, nil
	case KeyHistoryEnabled, KeyMITMEnabled:
		b, ok := parseEnvBool(trimmed)
		if !ok {
			return bad("expected a boolean value (true/false, 1/0, yes/no, on/off)")
		}
		return b, nil
	case KeyHistoryRetention, KeyGatewayUsageRetention:
		d, err := parsePositiveDuration(trimmed)
		if err != nil {
			return bad("invalid duration %q", trimmed)
		}
		return d, nil
	case KeyHistoryMaxRows:
		n, err := strconv.Atoi(trimmed)
		if err != nil || n < 1 {
			return bad("expected an integer >= 1")
		}
		return n, nil
	case KeyMITMAllow, KeyMITMDeny:
		patterns, err := parseEnvStringList(trimmed)
		if err != nil {
			return bad("%v", err)
		}
		if key == KeyMITMAllow {
			norm, err := normalizeMITMPatterns(key, patterns)
			if err != nil {
				return bad("%v", err)
			}
			return norm, nil
		}
		norm, err := normalizeMITMPatterns(key, patterns)
		if err != nil {
			return bad("%v", err)
		}
		return norm, nil
	case KeyGatewayListenAddr:
		if trimmed == "" {
			return bad("address cannot be empty")
		}
		if err := validateHostPort(trimmed, true); err != nil {
			return bad("%v", err)
		}
		if strings.EqualFold(trimmed, "disabled") {
			trimmed = "off"
		}
		return trimmed, nil
	case KeyGatewayTrustedProxies:
		list, err := parseEnvStringList(trimmed)
		if err != nil {
			return bad("%v", err)
		}
		cleaned := cleanStringList(list)
		if _, err := reqattr.ParseTrustedProxies(cleaned); err != nil {
			return bad("%v", err)
		}
		return cleaned, nil
	case KeyGatewayNoAuthCIDRs:
		list, err := parseEnvStringList(trimmed)
		if err != nil {
			return bad("%v", err)
		}
		cleaned := cleanStringList(list)
		if err := validateNoAuthCIDRs(cleaned); err != nil {
			return bad("%v", err)
		}
		return cleaned, nil
	case KeyGatewayCaptureMode:
		m := strings.ToLower(trimmed)
		switch m {
		case "preview", "metadata-only", "off":
			return m, nil
		default:
			return bad("expected preview, metadata-only, or off")
		}
	case KeyGatewayMaxRequestBody:
		n, err := strconv.ParseInt(trimmed, 10, 64)
		if err != nil || n < 1024 {
			return bad("expected an integer >= 1024 bytes")
		}
		return n, nil
	default:
		return trimmed, nil
	}
}

func parseEnvBool(s string) (bool, bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "1", "true", "yes", "on":
		return true, true
	case "0", "false", "no", "off":
		return false, true
	default:
		return false, false
	}
}

func parseEnvStringList(raw string) ([]string, error) {
	s := strings.TrimSpace(raw)
	if s == "" || s == "[]" {
		return []string{}, nil
	}
	if strings.HasPrefix(s, "[") {
		var arr []string
		if err := json.Unmarshal([]byte(s), &arr); err != nil {
			return nil, fmt.Errorf("invalid JSON string array: %w", err)
		}
		return arr, nil
	}
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if v := strings.TrimSpace(p); v != "" {
			out = append(out, v)
		}
	}
	return out, nil
}

func nonNilSlice(in []string) []string {
	if len(in) == 0 {
		return []string{}
	}
	return slices.Clone(in)
}

func valueForKey(v Values, key string) any {
	switch key {
	case KeyProxyAddr:
		return v.ProxyAddr
	case KeyAPITCPAddr:
		return v.APITCPAddr
	case KeyRingBufferSize:
		return v.RingBufferSize
	case KeyHistoryEnabled:
		return v.HistoryEnabled
	case KeyHistoryRetention:
		return formatDuration(v.HistoryRetention)
	case KeyHistoryMaxRows:
		return v.HistoryMaxRows
	case KeyMITMEnabled:
		return v.MITMEnabled
	case KeyMITMAllow:
		return nonNilSlice(v.MITMAllow)
	case KeyMITMDeny:
		return nonNilSlice(v.MITMDeny)
	case KeyGatewayListenAddr:
		return v.GatewayListenAddr
	case KeyGatewayTrustedProxies:
		return nonNilSlice(v.GatewayTrustedProxies)
	case KeyGatewayNoAuthCIDRs:
		return nonNilSlice(v.GatewayNoAuthCIDRs)
	case KeyGatewayCaptureMode:
		return v.GatewayCaptureMode
	case KeyGatewayMaxRequestBody:
		return v.GatewayMaxRequestBody
	case KeyGatewayUsageRetention:
		return formatDuration(v.GatewayUsageRetention)
	default:
		return nil
	}
}

func formatDuration(d time.Duration) string {
	if d > 0 && d%(24*time.Hour) == 0 {
		return fmt.Sprintf("%dd", int64(d/(24*time.Hour)))
	}
	return d.String()
}

// ParseCLIValue parses a raw CLI string value according to key's schema type.
func ParseCLIValue(key, raw string) (any, error) {
	spec, ok := LookupSpec(key)
	if !ok {
		return nil, fmt.Errorf("unknown setting %q", key)
	}
	s := strings.TrimSpace(raw)
	switch spec.Type {
	case "string", "duration":
		return s, nil
	case "bool":
		b, err := strconv.ParseBool(strings.ToLower(s))
		if err != nil {
			return nil, fmt.Errorf("%s expects a boolean (true or false)", key)
		}
		return b, nil
	case "int":
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("%s expects an integer", key)
		}
		return n, nil
	case "string_list":
		if s == "" || s == "[]" {
			return []string{}, nil
		}
		if strings.HasPrefix(s, "[") {
			var arr []string
			if err := json.Unmarshal([]byte(s), &arr); err != nil {
				return nil, fmt.Errorf("%s: invalid JSON string array: %w", key, err)
			}
			return arr, nil
		}
		return cleanStringList([]string{s}), nil
	default:
		return nil, fmt.Errorf("unsupported setting type %q", spec.Type)
	}
}

// ApplyPatch clones doc, applies patch entries (nil value unsets the key),
// validates the resulting document, and returns the updated document and sorted
// list of touched keys.
func ApplyPatch(doc File, patch map[string]any) (File, []string, error) {
	if len(patch) == 0 {
		return doc, nil, fmt.Errorf("settings patch is empty")
	}
	next := cloneFile(doc)
	next.Version = 1
	touched := make([]string, 0, len(patch))

	for rawKey, val := range patch {
		key := strings.TrimSpace(rawKey)
		if _, ok := LookupSpec(key); !ok {
			return File{}, nil, fmt.Errorf("unknown setting %q", key)
		}
		if err := setField(&next, key, val); err != nil {
			return File{}, nil, err
		}
		touched = append(touched, key)
	}
	sort.Strings(touched)
	pruneEmptySections(&next)
	if err := ValidateFile(&next); err != nil {
		return File{}, nil, err
	}
	return next, touched, nil
}

func cloneFile(doc File) File {
	out := File{Version: doc.Version, base: doc.base}
	if doc.Proxy != nil {
		p := *doc.Proxy
		if p.Addr != nil {
			s := *p.Addr
			p.Addr = &s
		}
		out.Proxy = &p
	}
	if doc.API != nil {
		a := *doc.API
		if a.TCPAddr != nil {
			s := *a.TCPAddr
			a.TCPAddr = &s
		}
		out.API = &a
	}
	if doc.RingBufferSize != nil {
		n := *doc.RingBufferSize
		out.RingBufferSize = &n
	}
	if doc.History != nil {
		h := *doc.History
		if h.Enabled != nil {
			b := *h.Enabled
			h.Enabled = &b
		}
		if h.Retention != nil {
			s := *h.Retention
			h.Retention = &s
		}
		if h.MaxRows != nil {
			n := *h.MaxRows
			h.MaxRows = &n
		}
		out.History = &h
	}
	if doc.MITM != nil {
		m := *doc.MITM
		if m.Enabled != nil {
			b := *m.Enabled
			m.Enabled = &b
		}
		if m.Allow != nil {
			cp := slices.Clone(*m.Allow)
			m.Allow = &cp
		}
		if m.Deny != nil {
			cp := slices.Clone(*m.Deny)
			m.Deny = &cp
		}
		out.MITM = &m
	}
	if doc.Gateway != nil {
		g := *doc.Gateway
		if g.ListenAddr != nil {
			s := *g.ListenAddr
			g.ListenAddr = &s
		}
		if g.TrustedProxies != nil {
			cp := slices.Clone(*g.TrustedProxies)
			g.TrustedProxies = &cp
		}
		if g.NoAuthCIDRs != nil {
			cp := slices.Clone(*g.NoAuthCIDRs)
			g.NoAuthCIDRs = &cp
		}
		if g.CaptureMode != nil {
			s := *g.CaptureMode
			g.CaptureMode = &s
		}
		if g.MaxRequestBody != nil {
			n := *g.MaxRequestBody
			g.MaxRequestBody = &n
		}
		if g.UsageRetention != nil {
			s := *g.UsageRetention
			g.UsageRetention = &s
		}
		out.Gateway = &g
	}
	return out
}

func setField(doc *File, key string, val any) error {
	switch key {
	case KeyProxyAddr:
		if val == nil {
			if doc.Proxy != nil {
				doc.Proxy.Addr = nil
			}
			return nil
		}
		s, err := asString(key, val)
		if err != nil {
			return err
		}
		if doc.Proxy == nil {
			doc.Proxy = &ProxyFile{}
		}
		doc.Proxy.Addr = &s
	case KeyAPITCPAddr:
		if val == nil {
			if doc.API != nil {
				doc.API.TCPAddr = nil
			}
			return nil
		}
		s, err := asString(key, val)
		if err != nil {
			return err
		}
		if doc.API == nil {
			doc.API = &APIFile{}
		}
		doc.API.TCPAddr = &s
	case KeyRingBufferSize:
		if val == nil {
			doc.RingBufferSize = nil
			return nil
		}
		n, err := asInt64(key, val)
		if err != nil {
			return err
		}
		v := int(n)
		doc.RingBufferSize = &v
	case KeyHistoryEnabled:
		if val == nil {
			if doc.History != nil {
				doc.History.Enabled = nil
			}
			return nil
		}
		b, err := asBool(key, val)
		if err != nil {
			return err
		}
		if doc.History == nil {
			doc.History = &HistoryFile{}
		}
		doc.History.Enabled = &b
	case KeyHistoryRetention:
		if val == nil {
			if doc.History != nil {
				doc.History.Retention = nil
			}
			return nil
		}
		s, err := asString(key, val)
		if err != nil {
			return err
		}
		if doc.History == nil {
			doc.History = &HistoryFile{}
		}
		doc.History.Retention = &s
	case KeyHistoryMaxRows:
		if val == nil {
			if doc.History != nil {
				doc.History.MaxRows = nil
			}
			return nil
		}
		n, err := asInt64(key, val)
		if err != nil {
			return err
		}
		if doc.History == nil {
			doc.History = &HistoryFile{}
		}
		v := int(n)
		doc.History.MaxRows = &v
	case KeyMITMEnabled:
		if val == nil {
			if doc.MITM != nil {
				doc.MITM.Enabled = nil
			}
			return nil
		}
		b, err := asBool(key, val)
		if err != nil {
			return err
		}
		if doc.MITM == nil {
			doc.MITM = &MITMFile{}
		}
		doc.MITM.Enabled = &b
	case KeyMITMAllow:
		if val == nil {
			if doc.MITM != nil {
				doc.MITM.Allow = nil
			}
			return nil
		}
		list, err := asStringList(key, val)
		if err != nil {
			return err
		}
		if doc.MITM == nil {
			doc.MITM = &MITMFile{}
		}
		doc.MITM.Allow = &list
	case KeyMITMDeny:
		if val == nil {
			if doc.MITM != nil {
				doc.MITM.Deny = nil
			}
			return nil
		}
		list, err := asStringList(key, val)
		if err != nil {
			return err
		}
		if doc.MITM == nil {
			doc.MITM = &MITMFile{}
		}
		doc.MITM.Deny = &list
	case KeyGatewayListenAddr:
		if val == nil {
			if doc.Gateway != nil {
				doc.Gateway.ListenAddr = nil
			}
			return nil
		}
		s, err := asString(key, val)
		if err != nil {
			return err
		}
		if doc.Gateway == nil {
			doc.Gateway = &GatewayFile{}
		}
		doc.Gateway.ListenAddr = &s
	case KeyGatewayTrustedProxies:
		if val == nil {
			if doc.Gateway != nil {
				doc.Gateway.TrustedProxies = nil
			}
			return nil
		}
		list, err := asStringList(key, val)
		if err != nil {
			return err
		}
		if doc.Gateway == nil {
			doc.Gateway = &GatewayFile{}
		}
		doc.Gateway.TrustedProxies = &list
	case KeyGatewayNoAuthCIDRs:
		if val == nil {
			if doc.Gateway != nil {
				doc.Gateway.NoAuthCIDRs = nil
			}
			return nil
		}
		list, err := asStringList(key, val)
		if err != nil {
			return err
		}
		if doc.Gateway == nil {
			doc.Gateway = &GatewayFile{}
		}
		doc.Gateway.NoAuthCIDRs = &list
	case KeyGatewayCaptureMode:
		if val == nil {
			if doc.Gateway != nil {
				doc.Gateway.CaptureMode = nil
			}
			return nil
		}
		s, err := asString(key, val)
		if err != nil {
			return err
		}
		if doc.Gateway == nil {
			doc.Gateway = &GatewayFile{}
		}
		doc.Gateway.CaptureMode = &s
	case KeyGatewayMaxRequestBody:
		if val == nil {
			if doc.Gateway != nil {
				doc.Gateway.MaxRequestBody = nil
			}
			return nil
		}
		n, err := asInt64(key, val)
		if err != nil {
			return err
		}
		if doc.Gateway == nil {
			doc.Gateway = &GatewayFile{}
		}
		doc.Gateway.MaxRequestBody = &n
	case KeyGatewayUsageRetention:
		if val == nil {
			if doc.Gateway != nil {
				doc.Gateway.UsageRetention = nil
			}
			return nil
		}
		s, err := asString(key, val)
		if err != nil {
			return err
		}
		if doc.Gateway == nil {
			doc.Gateway = &GatewayFile{}
		}
		doc.Gateway.UsageRetention = &s
	default:
		return fmt.Errorf("unknown setting %q", key)
	}
	return nil
}

func asString(key string, v any) (string, error) {
	s, ok := v.(string)
	if !ok {
		return "", fmt.Errorf("%s expects a string", key)
	}
	return s, nil
}

func asBool(key string, v any) (bool, error) {
	b, ok := v.(bool)
	if !ok {
		return false, fmt.Errorf("%s expects a boolean", key)
	}
	return b, nil
}

func asInt64(key string, v any) (int64, error) {
	switch n := v.(type) {
	case int:
		return int64(n), nil
	case int64:
		return n, nil
	case float64:
		if n != float64(int64(n)) {
			return 0, fmt.Errorf("%s expects an integer", key)
		}
		return int64(n), nil
	case json.Number:
		i, err := n.Int64()
		if err != nil {
			return 0, fmt.Errorf("%s expects an integer", key)
		}
		return i, nil
	default:
		return 0, fmt.Errorf("%s expects an integer", key)
	}
}

func asStringList(key string, v any) ([]string, error) {
	switch x := v.(type) {
	case []string:
		return slices.Clone(x), nil
	case []any:
		out := make([]string, 0, len(x))
		for i, item := range x {
			s, ok := item.(string)
			if !ok {
				return nil, fmt.Errorf("%s[%d] expects a string", key, i)
			}
			out = append(out, s)
		}
		return out, nil
	default:
		return nil, fmt.Errorf("%s expects a string array", key)
	}
}
