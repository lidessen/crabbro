package reqattr

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
)

func lookupBool(t *testing.T, a *Attrs, field string) bool {
	t.Helper()
	v, ok := a.Lookup(field)
	if !ok {
		t.Fatalf("field %q missing", field)
	}
	b, ok := v.(bool)
	if !ok {
		t.Fatalf("field %q = %T, want bool", field, v)
	}
	return b
}

func lookupString(t *testing.T, a *Attrs, field string) string {
	t.Helper()
	v, ok := a.Lookup(field)
	if !ok {
		t.Fatalf("field %q missing", field)
	}
	s, ok := v.(string)
	if !ok {
		t.Fatalf("field %q = %T, want string", field, v)
	}
	return s
}

func TestClassifyClientIP(t *testing.T) {
	for _, tc := range []struct {
		remote string
		ip     string
		loop   bool
		lan    bool
	}{
		{"127.0.0.1:54321", "127.0.0.1", true, false},
		{"[::1]:54321", "::1", true, false},
		{"10.1.2.3:443", "10.1.2.3", false, true},
		{"172.16.0.1:443", "172.16.0.1", false, true},
		{"172.31.255.254:443", "172.31.255.254", false, true},
		{"192.168.1.42:443", "192.168.1.42", false, true},
		{"[fd00::1]:443", "fd00::1", false, true},
		{"[fc00:abcd::9]:443", "fc00:abcd::9", false, true},
		{"169.254.1.2:443", "169.254.1.2", false, true},
		{"[fe80::1%en0]:443", "fe80::1", false, true},
		{"[::ffff:192.168.1.5]:443", "192.168.1.5", false, true},
		{"8.8.8.8:443", "8.8.8.8", false, false},
		{"172.32.0.1:443", "172.32.0.1", false, false},
		{"[2001:4860:4860::8888]:443", "2001:4860:4860::8888", false, false},
	} {
		t.Run(tc.remote, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
			r.RemoteAddr = tc.remote
			attrs := Extract(r, nil)
			if got := lookupString(t, attrs, "client_ip"); got != tc.ip {
				t.Fatalf("client_ip = %q, want %q", got, tc.ip)
			}
			if got := lookupBool(t, attrs, "is_loopback"); got != tc.loop {
				t.Fatalf("is_loopback = %t, want %t", got, tc.loop)
			}
			if got := lookupBool(t, attrs, "is_lan"); got != tc.lan {
				t.Fatalf("is_lan = %t, want %t", got, tc.lan)
			}
			// is_external is !is_loopback and therefore covers LAN and public callers.
			if got := lookupBool(t, attrs, "is_external"); got != !tc.loop {
				t.Fatalf("is_external = %t, want %t", got, !tc.loop)
			}
		})
	}
}

func TestParseTrustedProxies(t *testing.T) {
	tp, err := ParseTrustedProxies([]string{"127.0.0.1/32", "10.0.0.0/8", "::1", "  fd00::/8, 192.168.1.7 "})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		addr string
		want bool
	}{
		{"127.0.0.1", true},
		{"127.0.0.2", false},
		{"10.255.255.255", true},
		{"11.0.0.1", false},
		{"::1", true},
		{"fd12::5", true},
		{"192.168.1.7", true},
		{"192.168.1.8", false},
		{"::ffff:127.0.0.1", true},
	} {
		addr, ok := parseAddr(tc.addr)
		if !ok {
			t.Fatalf("bad test addr %q", tc.addr)
		}
		if got := tp.Contains(addr); got != tc.want {
			t.Fatalf("Contains(%s) = %t, want %t", tc.addr, got, tc.want)
		}
	}
	if (*TrustedProxies)(nil).Contains(mustAddr(t, "127.0.0.1")) {
		t.Fatal("nil TrustedProxies must not match")
	}
	for _, bad := range []string{"not-an-ip", "10.0.0.0/99", "999.1.1.1/8"} {
		if _, err := ParseTrustedProxies([]string{bad}); err == nil {
			t.Fatalf("expected error for %q", bad)
		}
	}
}

func mustAddr(t *testing.T, s string) (addr netip.Addr) {
	t.Helper()
	var ok bool
	addr, ok = parseAddr(s)
	if !ok {
		t.Fatalf("invalid addr %q", s)
	}
	return addr
}

func TestTrustedProxyRightToLeftXFF(t *testing.T) {
	tp, err := ParseTrustedProxies([]string{"127.0.0.1", "10.0.0.0/8"})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		xff  string
		want string
	}{
		{"203.0.113.9", "203.0.113.9"},
		{"203.0.113.9, 10.0.0.5, 127.0.0.1", "203.0.113.9"},
		{"203.0.113.9, 198.51.100.4, 10.0.0.5", "198.51.100.4"},
		{"10.0.0.9, 10.0.0.5", "127.0.0.1"}, // all hops trusted -> direct peer
		{"garbage, 10.0.0.5", "127.0.0.1"},  // unparseable hops skipped, no untrusted IP
		{"[2001:db8::7], 10.0.0.5", "2001:db8::7"},
	} {
		r := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
		r.RemoteAddr = "127.0.0.1:54321"
		r.Header.Set("X-Forwarded-For", tc.xff)
		if got := lookupString(t, Extract(r, tp), "client_ip"); got != tc.want {
			t.Fatalf("XFF %q: client_ip = %q, want %q", tc.xff, got, tc.want)
		}
	}
}

func TestSpoofedForwardedHeadersRejected(t *testing.T) {
	tp, err := ParseTrustedProxies([]string{"127.0.0.1"})
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	r.RemoteAddr = "198.51.100.7:54321"
	r.Header.Set("X-Forwarded-For", "1.2.3.4")
	r.Header.Set("X-Real-IP", "5.6.7.8")
	attrs := Extract(r, tp)
	if got := lookupString(t, attrs, "client_ip"); got != "198.51.100.7" {
		t.Fatalf("spoofed client_ip = %q, want direct peer", got)
	}
	if !lookupBool(t, attrs, "is_external") || lookupBool(t, attrs, "is_lan") {
		t.Fatalf("unexpected classification: %s", attrs)
	}

	// With no trusted proxies, even a loopback peer does not honor forwarded headers.
	r.RemoteAddr = "127.0.0.1:54321"
	attrs = Extract(r, nil)
	if got := lookupString(t, attrs, "client_ip"); got != "127.0.0.1" {
		t.Fatalf("untrusted-config client_ip = %q, want 127.0.0.1", got)
	}
	if !lookupBool(t, attrs, "is_loopback") || lookupBool(t, attrs, "is_external") {
		t.Fatalf("unexpected loopback classification: %s", attrs)
	}
}

func TestXRealIPOnlyWhenPeerTrusted(t *testing.T) {
	tp, err := ParseTrustedProxies([]string{"127.0.0.1"})
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	r.RemoteAddr = "127.0.0.1:54321"
	r.Header.Set("X-Real-IP", "192.168.4.9")
	attrs := Extract(r, tp)
	if got := lookupString(t, attrs, "client_ip"); got != "192.168.4.9" {
		t.Fatalf("client_ip = %q", got)
	}
	if !lookupBool(t, attrs, "is_lan") || !lookupBool(t, attrs, "is_external") {
		t.Fatalf("LAN client must be is_lan and is_external: %s", attrs)
	}
}

func TestHeaderLookupAndAPIKeyRedaction(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/v1/messages?key=query-key", nil)
	r.RemoteAddr = "127.0.0.1:1234"
	r.Header.Set("X-Team", "platform")
	r.Header.Set("Authorization", "Bearer sk-secret-token")
	attrs := Extract(r, nil)
	var lookup FieldLookup = attrs
	for _, name := range []string{"header.x-team", "header.X-Team"} {
		if got, ok := lookup.Lookup(name); !ok || got != "platform" {
			t.Fatalf("Lookup(%q) = %v, %t", name, got, ok)
		}
	}
	if got, ok := lookup.Lookup("header.x-missing"); ok || got != "" {
		t.Fatalf("missing header = %v, %t", got, ok)
	}
	if got, ok := lookup.Lookup("unknown_field"); ok || got != nil {
		t.Fatalf("unknown field = %v, %t", got, ok)
	}
	if got := lookupString(t, attrs, "api_key"); got != "sk-secret-token" {
		t.Fatalf("api_key = %q", got)
	}
	if strings.Contains(attrs.String(), "sk-secret-token") {
		t.Fatalf("Attrs.String leaked api_key: %s", attrs.String())
	}
	if got := ExtractAPIKey(httptest.NewRequest(http.MethodGet, "/v1/models?key=query-key", nil)); got != "query-key" {
		t.Fatalf("ExtractAPIKey query = %q", got)
	}
}

func TestWithRouteMetaImmutability(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	r.RemoteAddr = "10.2.3.4:54321"
	r.Header.Set("X-Team", "core")
	base := Extract(r, nil)
	enriched := base.WithRouteMeta("coding-main", "claude-sonnet", "anthropic")
	if base == enriched {
		t.Fatal("WithRouteMeta must return a distinct snapshot")
	}
	for field, want := range map[string]string{
		"route":         "",
		"model":         "",
		"provider":      "",
		"client_ip":     "10.2.3.4",
		"header.x-team": "core",
	} {
		if got := lookupString(t, base, field); got != want {
			t.Fatalf("base.%s = %q, want %q", field, got, want)
		}
	}
	for field, want := range map[string]string{
		"route":         "coding-main",
		"model":         "claude-sonnet",
		"provider":      "anthropic",
		"client_ip":     "10.2.3.4",
		"header.x-team": "core",
	} {
		if got := lookupString(t, enriched, field); got != want {
			t.Fatalf("enriched.%s = %q, want %q", field, got, want)
		}
	}
	if !lookupBool(t, enriched, "is_lan") || !lookupBool(t, enriched, "is_external") || lookupBool(t, enriched, "is_loopback") {
		t.Fatalf("enriched classification changed: %s", enriched)
	}
}

func TestMiddlewarePopulatesContext(t *testing.T) {
	tp, err := ParseTrustedProxies([]string{"127.0.0.1"})
	if err != nil {
		t.Fatal(err)
	}
	var seen *Attrs
	h := Middleware(tp, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = FromContext(r.Context())
		w.WriteHeader(http.StatusNoContent)
	}))
	r := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	r.RemoteAddr = "127.0.0.1:9999"
	r.Header.Set("X-Forwarded-For", "203.0.113.21")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusNoContent || seen == nil {
		t.Fatalf("middleware: code=%d attrs=%v", w.Code, seen)
	}
	if got := lookupString(t, seen, "client_ip"); got != "203.0.113.21" {
		t.Fatalf("context client_ip = %q", got)
	}
	if got := FromContext(WithContext(t.Context(), seen)); got != seen {
		t.Fatal("WithContext/FromContext round-trip failed")
	}
}
