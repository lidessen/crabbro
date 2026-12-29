// Package reqattr extracts standardized, read-only request attributes at
// gateway ingress. It is a transport-layer package only: it has no knowledge
// of rate limits, quotas, or policies.
//
// Attribute semantics:
//   - client_ip is the canonical IP (no port or zone) of the caller. Forwarded
//     headers are honored only when the direct TCP peer matches trusted_proxies.
//   - is_loopback reports whether client_ip is a loopback address.
//   - is_lan reports whether client_ip is an RFC1918 IPv4 address, an RFC4193
//     IPv6 ULA, or a link-local unicast address. Loopback is never is_lan.
//   - is_external is !is_loopback, so it matches both LAN and public
//     non-loopback callers. Any is_lan client is also is_external.
package reqattr

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strings"
)

// FieldLookup is the generic attribute lookup interface consumed by later layers.
type FieldLookup interface {
	Lookup(field string) (any, bool)
}

// Attrs is an immutable snapshot of request attributes. WithRouteMeta returns a
// shallow copy enriched with post-routing metadata without mutating the original.
type Attrs struct {
	clientIP   string
	isLoopback bool
	isLAN      bool
	isExternal bool
	route      string
	model      string
	provider   string
	apiKey     string
	tokenID    string
	clientID   string
	headers    map[string]string // lowercase header name -> joined values
}

var _ FieldLookup = (*Attrs)(nil)

// Lookup resolves a standardized request attribute. Supported fields:
// client_ip, is_loopback, is_lan, is_external, route, model, provider, api_key,
// token_id, and header.<lowercase-name>. Unknown fields return (nil, false).
func (a *Attrs) Lookup(field string) (any, bool) {
	if a == nil {
		return nil, false
	}
	switch field {
	case "client_ip":
		return a.clientIP, true
	case "is_loopback":
		return a.isLoopback, true
	case "is_lan":
		return a.isLAN, true
	case "is_external":
		return a.isExternal, true
	case "route":
		return a.route, true
	case "model":
		return a.model, true
	case "provider":
		return a.provider, true
	case "api_key":
		return a.apiKey, true
	case "token_id":
		return a.tokenID, true
	case "client_id":
		return a.clientID, true
	}
	if name, ok := strings.CutPrefix(field, "header."); ok {
		name = strings.ToLower(strings.TrimSpace(name))
		if name == "" {
			return nil, false
		}
		value, exists := a.headers[name]
		return value, exists
	}
	return nil, false
}

// WithRouteMeta returns a shallow copy of a enriched with post-routing metadata,
// leaving the original snapshot untouched.
func (a *Attrs) WithRouteMeta(route, model, provider string) *Attrs {
	if a == nil {
		return nil
	}
	cp := *a
	cp.route, cp.model, cp.provider = route, model, provider
	return &cp
}

// WithTokenID returns a shallow copy of a tagged with the authenticated gateway
// token's public identifier (never the secret credential).
func (a *Attrs) WithTokenID(tokenID string) *Attrs {
	if a == nil {
		return nil
	}
	cp := *a
	cp.tokenID = tokenID
	return &cp
}

// WithClientID returns a shallow copy of a tagged with the resolved calling
// client identifier (e.g. claude-code, pi, codex, workcells).
func (a *Attrs) WithClientID(clientID string) *Attrs {
	if a == nil {
		return nil
	}
	cp := *a
	cp.clientID = clientID
	return &cp
}

// String returns a redacted debugging representation. api_key is never printed
// in plaintext so formatting Attrs cannot leak credentials into logs.
func (a *Attrs) String() string {
	if a == nil {
		return "reqattr.Attrs(nil)"
	}
	key := "<none>"
	if a.apiKey != "" {
		key = "<redacted>"
	}
	return fmt.Sprintf("reqattr.Attrs{client_ip:%q is_loopback:%t is_lan:%t is_external:%t route:%q model:%q provider:%q token_id:%q client_id:%q api_key:%s headers:%d}",
		a.clientIP, a.isLoopback, a.isLAN, a.isExternal, a.route, a.model, a.provider, a.tokenID, a.clientID, key, len(a.headers))
}

// TrustedProxies is a compiled set of trusted proxy IPs and CIDRs.
type TrustedProxies struct {
	addrs    []netip.Addr
	prefixes []netip.Prefix
}

// ParseTrustedProxies compiles a list of trusted proxy IPs and CIDRs. Entries
// may also be comma-separated within a single string. Empty entries are ignored.
func ParseTrustedProxies(entries []string) (*TrustedProxies, error) {
	tp := &TrustedProxies{}
	for _, raw := range entries {
		for _, item := range strings.Split(raw, ",") {
			s := strings.TrimSpace(item)
			if s == "" {
				continue
			}
			if strings.Contains(s, "/") {
				prefix, err := netip.ParsePrefix(s)
				if err != nil {
					return nil, fmt.Errorf("invalid trusted proxy CIDR %q: %w", s, err)
				}
				tp.prefixes = append(tp.prefixes, prefix.Masked())
				continue
			}
			addr, err := netip.ParseAddr(s)
			if err != nil {
				return nil, fmt.Errorf("invalid trusted proxy IP %q: %w", s, err)
			}
			tp.addrs = append(tp.addrs, canonicalAddr(addr))
		}
	}
	return tp, nil
}

// Contains reports whether addr belongs to the trusted proxy set.
func (tp *TrustedProxies) Contains(addr netip.Addr) bool {
	if tp == nil || !addr.IsValid() {
		return false
	}
	addr = canonicalAddr(addr)
	for _, a := range tp.addrs {
		if a == addr {
			return true
		}
	}
	for _, p := range tp.prefixes {
		if p.Contains(addr) || (addr.Is4() && p.Contains(netip.AddrFrom16(addr.As16()))) {
			return true
		}
	}
	return false
}

func canonicalAddr(addr netip.Addr) netip.Addr {
	return addr.WithZone("").Unmap()
}

func parseAddr(s string) (netip.Addr, bool) {
	s = strings.TrimSpace(s)
	s = strings.TrimSuffix(strings.TrimPrefix(s, "["), "]")
	addr, err := netip.ParseAddr(s)
	if err != nil {
		return netip.Addr{}, false
	}
	addr = canonicalAddr(addr)
	return addr, addr.IsValid()
}

func peerAddr(remoteAddr string) (netip.Addr, bool) {
	s := strings.TrimSpace(remoteAddr)
	if s == "" {
		return netip.Addr{}, false
	}
	if host, _, err := net.SplitHostPort(s); err == nil {
		s = host
	}
	s = strings.TrimSuffix(strings.TrimPrefix(s, "["), "]")
	return parseAddr(s)
}

// resolveClientIP resolves the caller IP. Forwarded headers are honored only
// when the direct TCP peer is trusted. For X-Forwarded-For, hops are walked
// right-to-left skipping trusted proxies to pick the first untrusted client IP.
func resolveClientIP(r *http.Request, tp *TrustedProxies) (string, bool, bool, bool) {
	peer, ok := peerAddr(r.RemoteAddr)
	if !ok {
		return "", false, false, true
	}
	ip := peer
	if tp.Contains(peer) {
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			parts := strings.Split(xff, ",")
			for i := len(parts) - 1; i >= 0; i-- {
				cand, ok := parseAddr(parts[i])
				if !ok || tp.Contains(cand) {
					continue
				}
				ip = cand
				break
			}
		} else if real := r.Header.Get("X-Real-IP"); real != "" {
			if cand, ok := parseAddr(real); ok {
				ip = cand
			}
		}
	}
	loopback := ip.IsLoopback()
	lan := !loopback && (ip.IsPrivate() || ip.IsLinkLocalUnicast())
	return ip.String(), loopback, lan, !loopback
}

func snapshotHeaders(h http.Header) map[string]string {
	if len(h) == 0 {
		return nil
	}
	out := make(map[string]string, len(h))
	for k, vals := range h {
		out[strings.ToLower(k)] = strings.Join(vals, ", ")
	}
	return out
}

// ExtractAPIKey returns the caller-supplied API key / bearer token from the
// standard gateway auth locations without performing authentication. The
// returned value is a credential and must never be logged in plaintext.
func ExtractAPIKey(r *http.Request) string {
	if r == nil {
		return ""
	}
	if auth := strings.TrimSpace(r.Header.Get("Authorization")); len(auth) >= 7 && strings.EqualFold(auth[:7], "bearer ") {
		if tok := strings.TrimSpace(auth[7:]); tok != "" {
			return tok
		}
	}
	for _, h := range []string{r.Header.Get("x-api-key"), r.Header.Get("x-goog-api-key")} {
		if v := strings.TrimSpace(h); v != "" {
			return v
		}
	}
	if r.URL != nil {
		if v := strings.TrimSpace(r.URL.Query().Get("key")); v != "" {
			return v
		}
	}
	return ""
}

// Extract builds an immutable attribute snapshot from an HTTP request.
func Extract(r *http.Request, tp *TrustedProxies) *Attrs {
	if r == nil {
		return &Attrs{isExternal: true}
	}
	ip, loopback, lan, external := resolveClientIP(r, tp)
	return &Attrs{
		clientIP:   ip,
		isLoopback: loopback,
		isLAN:      lan,
		isExternal: external,
		apiKey:     ExtractAPIKey(r),
		headers:    snapshotHeaders(r.Header),
	}
}

type contextKey struct{}

// WithContext attaches an attribute snapshot to ctx.
func WithContext(ctx context.Context, attrs *Attrs) context.Context {
	return context.WithValue(ctx, contextKey{}, attrs)
}

// FromContext returns the attribute snapshot attached by Middleware or WithContext.
func FromContext(ctx context.Context) *Attrs {
	if ctx == nil {
		return nil
	}
	attrs, _ := ctx.Value(contextKey{}).(*Attrs)
	return attrs
}

// Middleware populates reqattr.FromContext(r.Context()) at ingress before
// delegating to next.
func Middleware(tp *TrustedProxies, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attrs := Extract(r, tp)
		next.ServeHTTP(w, r.WithContext(WithContext(r.Context(), attrs)))
	})
}
