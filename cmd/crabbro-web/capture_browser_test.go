package main

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"strings"
	"testing"

	"github.com/egoist/mygo"
	"github.com/lidessen/crabbro/pkg/client"
)

func TestNormalizeCaptureProxyURL(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		wantURL  string
		wantDial string
		wantErr  bool
	}{
		{name: "localhost", input: "localhost:23880", wantURL: "http://127.0.0.1:23880", wantDial: "127.0.0.1:23880"},
		{name: "uppercase localhost", input: "LOCALHOST:23880", wantURL: "http://127.0.0.1:23880", wantDial: "127.0.0.1:23880"},
		{name: "wildcard port only", input: ":23880", wantURL: "http://127.0.0.1:23880", wantDial: "127.0.0.1:23880"},
		{name: "ipv4 any", input: "0.0.0.0:23880", wantURL: "http://127.0.0.1:23880", wantDial: "127.0.0.1:23880"},
		{name: "ipv6 any", input: "[::]:23880", wantURL: "http://[::1]:23880", wantDial: "[::1]:23880"},
		{name: "ipv4 loopback", input: "127.0.0.1:23880", wantURL: "http://127.0.0.1:23880", wantDial: "127.0.0.1:23880"},
		{name: "ipv6 loopback", input: "[::1]:23880", wantURL: "http://[::1]:23880", wantDial: "[::1]:23880"},
		{name: "http scheme localhost", input: "http://localhost:23880", wantURL: "http://127.0.0.1:23880", wantDial: "127.0.0.1:23880"},
		{name: "http scheme ipv4", input: " http://127.0.0.1:8080 ", wantURL: "http://127.0.0.1:8080", wantDial: "127.0.0.1:8080"},
		{name: "empty", input: "", wantErr: true},
		{name: "whitespace", input: "   ", wantErr: true},
		{name: "zero port", input: "127.0.0.1:0", wantErr: true},
		{name: "negative port", input: "127.0.0.1:-1", wantErr: true},
		{name: "port overflow", input: "127.0.0.1:70000", wantErr: true},
		{name: "non-numeric port", input: "127.0.0.1:http", wantErr: true},
		{name: "missing port", input: "127.0.0.1", wantErr: true},
		{name: "non-numeric host", input: "proxy.example.com:23880", wantErr: true},
		{name: "https scheme rejected", input: "https://127.0.0.1:23880", wantErr: true},
		{name: "userinfo rejected", input: "http://user:pass@127.0.0.1:23880", wantErr: true},
		{name: "path rejected", input: "http://127.0.0.1:23880/foo", wantErr: true},
		{name: "query rejected", input: "http://127.0.0.1:23880?a=1", wantErr: true},
		{name: "fragment rejected", input: "http://127.0.0.1:23880#frag", wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			gotURL, gotDial, err := normalizeCaptureProxyURL(tc.input)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("normalizeCaptureProxyURL(%q) = (%q, %q, nil), want error", tc.input, gotURL, gotDial)
				}
				return
			}
			if err != nil {
				t.Fatalf("normalizeCaptureProxyURL(%q) unexpected error: %v", tc.input, err)
			}
			if gotURL != tc.wantURL || gotDial != tc.wantDial {
				t.Fatalf("normalizeCaptureProxyURL(%q) = (%q, %q), want (%q, %q)", tc.input, gotURL, gotDial, tc.wantURL, tc.wantDial)
			}
		})
	}
}

func TestNormalizeCaptureTargetURL(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		want    string
		wantErr bool
	}{
		{name: "empty defaults", input: "", want: "https://example.com"},
		{name: "whitespace defaults", input: "  \t ", want: "https://example.com"},
		{name: "bare host", input: "example.com", want: "https://example.com"},
		{name: "bare host and path", input: "example.com/foo?a=1", want: "https://example.com/foo?a=1"},
		{name: "bare localhost port", input: "localhost:3000/api", want: "https://localhost:3000/api"},
		{name: "bare ipv6 port", input: "[::1]:8080/test", want: "https://[::1]:8080/test"},
		{name: "explicit http", input: "http://example.com/path", want: "http://example.com/path"},
		{name: "explicit https", input: "https://example.com/path#top", want: "https://example.com/path#top"},
		{name: "uppercase scheme normalized", input: "HTTPS://example.com/ok", want: "https://example.com/ok"},
		{name: "reject file", input: "file:///etc/passwd", wantErr: true},
		{name: "reject javascript", input: "javascript:alert(1)", wantErr: true},
		{name: "reject mygo scheme", input: "mygo://app/", wantErr: true},
		{name: "reject mygo opaque", input: "mygo:settings", wantErr: true},
		{name: "reject data", input: "data:text/html,<h1>x</h1>", wantErr: true},
		{name: "reject about", input: "about:blank", wantErr: true},
		{name: "reject ftp", input: "ftp://example.com/file", wantErr: true},
		{name: "reject protocol-relative", input: "//example.com", wantErr: true},
		{name: "reject missing host", input: "https://", wantErr: true},
		{name: "reject malformed http", input: "http:example.com", wantErr: true},
		{name: "reject whitespace inside url", input: "https://example.com/a b", wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := normalizeCaptureTargetURL(tc.input)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("normalizeCaptureTargetURL(%q) = %q, want error", tc.input, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("normalizeCaptureTargetURL(%q) unexpected error: %v", tc.input, err)
			}
			if got != tc.want {
				t.Fatalf("normalizeCaptureTargetURL(%q) = %q, want %q", tc.input, got, tc.want)
			}
		})
	}
}

func TestIsAllowedCaptureURL(t *testing.T) {
	allowed := []string{
		"http://example.com",
		"https://example.com/path?x=1",
		"HTTPS://sub.example.com:8443/",
		"http://127.0.0.1:8080/health",
	}
	for _, raw := range allowed {
		if !isAllowedCaptureURL(raw) {
			t.Errorf("isAllowedCaptureURL(%q) = false, want true", raw)
		}
	}

	blocked := []string{
		"",
		"file:///etc/passwd",
		"javascript:alert(1)",
		"mygo://app/",
		"data:text/html,hi",
		"about:blank",
		"blob:https://example.com/id",
		"ftp://example.com",
		"https://",
		"example.com",
	}
	for _, raw := range blocked {
		if isAllowedCaptureURL(raw) {
			t.Errorf("isAllowedCaptureURL(%q) = true, want false", raw)
		}
	}
}

func TestCaptureWindowOptionsEnforceUntrustedAndEphemeralSession(t *testing.T) {
	session, err := mygo.NewSessionWithOptions(mygo.SessionOptions{
		Ephemeral: true,
		Proxy:     &mygo.SessionProxyConfig{HTTPProxy: "http://127.0.0.1:23880"},
	})
	if err != nil {
		t.Fatalf("NewSessionWithOptions failed: %v", err)
	}
	if !session.IsEphemeral() {
		t.Fatal("expected ephemeral session")
	}

	opts := captureWindowOptions("https://example.com/check", session)
	if !opts.Page.Untrusted {
		t.Fatal("capture window MUST set Page.Untrusted = true")
	}
	if opts.Page.Session != session {
		t.Fatal("capture window must use the ephemeral proxied session")
	}
	if opts.URL != "https://example.com/check" {
		t.Fatalf("unexpected capture window URL: %q", opts.URL)
	}
	if len(opts.Page.TrustedOrigins) != 0 {
		t.Fatalf("capture window must not configure TrustedOrigins, got %v", opts.Page.TrustedOrigins)
	}
}

func TestOpenCaptureBrowserErrorsAndSuccess(t *testing.T) {
	t.Run("daemon unreachable", func(t *testing.T) {
		b := &Bridge{
			ctx:    context.Background(),
			client: client.New(client.Options{UDS: t.TempDir() + "/missing.sock"}),
		}
		if _, err := b.OpenCaptureBrowser(""); err == nil || !strings.Contains(err.Error(), "not running") {
			t.Fatalf("expected daemon not running error, got %v", err)
		}
	})

	t.Run("empty proxy addr", func(t *testing.T) {
		b := &Bridge{
			ctx: context.Background(),
			client: client.New(client.Options{
				BaseURL: "http://crabbrod.test",
				Transport: bridgeTransport(func(w http.ResponseWriter, req *http.Request) {
					fmt.Fprint(w, `{"proxyAddr":""}`)
				}),
			}),
		}
		if _, err := b.OpenCaptureBrowser(""); err == nil || !strings.Contains(err.Error(), "unavailable") {
			t.Fatalf("expected unavailable proxy error, got %v", err)
		}
	})

	t.Run("proxy not listening", func(t *testing.T) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		addr := ln.Addr().String()
		_ = ln.Close()

		b := &Bridge{
			ctx: context.Background(),
			client: client.New(client.Options{
				BaseURL: "http://crabbrod.test",
				Transport: bridgeTransport(func(w http.ResponseWriter, req *http.Request) {
					fmt.Fprintf(w, `{"proxyAddr":%q}`, addr)
				}),
			}),
			launchCapture: func(targetURL, proxyURL string) (CaptureBrowserResult, error) {
				t.Fatal("launcher must not be called when proxy is unreachable")
				return CaptureBrowserResult{}, nil
			},
		}
		if _, err := b.OpenCaptureBrowser("https://example.com"); err == nil || !strings.Contains(err.Error(), "not reachable") {
			t.Fatalf("expected proxy not reachable error, got %v", err)
		}
	})

	t.Run("invalid target scheme rejected before daemon query", func(t *testing.T) {
		var queried bool
		b := &Bridge{
			ctx: context.Background(),
			client: client.New(client.Options{
				BaseURL: "http://crabbrod.test",
				Transport: bridgeTransport(func(w http.ResponseWriter, req *http.Request) {
					queried = true
					fmt.Fprint(w, `{"proxyAddr":"127.0.0.1:23880"}`)
				}),
			}),
		}
		if _, err := b.OpenCaptureBrowser("javascript:alert(1)"); err == nil || queried {
			t.Fatalf("expected scheme rejection without querying daemon, queried=%v err=%v", queried, err)
		}
	})

	t.Run("launches normalized target and proxy when listening", func(t *testing.T) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer ln.Close()
		go func() {
			for {
				conn, acceptErr := ln.Accept()
				if acceptErr != nil {
					return
				}
				_ = conn.Close()
			}
		}()

		port := ln.Addr().(*net.TCPAddr).Port
		var gotTarget, gotProxy string
		b := &Bridge{
			ctx: context.Background(),
			client: client.New(client.Options{
				BaseURL: "http://crabbrod.test",
				Transport: bridgeTransport(func(w http.ResponseWriter, req *http.Request) {
					fmt.Fprintf(w, `{"proxyAddr":"localhost:%d"}`, port)
				}),
			}),
			launchCapture: func(targetURL, proxyURL string) (CaptureBrowserResult, error) {
				gotTarget, gotProxy = targetURL, proxyURL
				return CaptureBrowserResult{URL: targetURL, ProxyURL: proxyURL}, nil
			},
		}
		res, err := b.OpenCaptureBrowser("example.com/hello")
		if err != nil {
			t.Fatalf("OpenCaptureBrowser unexpected error: %v", err)
		}
		wantProxy := fmt.Sprintf("http://127.0.0.1:%d", port)
		if gotTarget != "https://example.com/hello" || gotProxy != wantProxy || res.URL != gotTarget || res.ProxyURL != wantProxy {
			t.Fatalf("unexpected launch: got (%q, %q) result %+v, want (%q, %q)", gotTarget, gotProxy, res, "https://example.com/hello", wantProxy)
		}
	})
}
