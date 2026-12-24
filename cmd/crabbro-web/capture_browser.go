package main

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo"
)

const (
	defaultCaptureBrowserURL = "https://example.com"
	captureProxyDialTimeout  = 500 * time.Millisecond
)

// CaptureBrowserResult describes an isolated capture browser window launch.
type CaptureBrowserResult struct {
	URL      string `json:"url"`
	ProxyURL string `json:"proxyUrl"`
}

// OpenCaptureBrowser validates the target URL, checks that the daemon's local
// proxy is listening, and opens an untrusted ephemeral capture browser window.
func (b *Bridge) OpenCaptureBrowser(rawURL string) (CaptureBrowserResult, error) {
	targetURL, err := normalizeCaptureTargetURL(rawURL)
	if err != nil {
		return CaptureBrowserResult{}, err
	}
	proxyURL, err := b.resolveCaptureProxy()
	if err != nil {
		return CaptureBrowserResult{}, err
	}
	if b.launchCapture == nil {
		return CaptureBrowserResult{}, errors.New("capture browser launcher unavailable")
	}
	return b.launchCapture(targetURL, proxyURL)
}

func (b *Bridge) resolveCaptureProxy() (string, error) {
	if b == nil || b.client == nil {
		return "", errors.New("local proxy client unavailable")
	}
	status, err := b.client.Status(b.ctx)
	if err != nil {
		return "", fmt.Errorf("local proxy is not running: %w", err)
	}
	proxyURL, dialAddr, err := normalizeCaptureProxyURL(status.ProxyAddr)
	if err != nil {
		return "", err
	}
	conn, err := net.DialTimeout("tcp", dialAddr, captureProxyDialTimeout)
	if err != nil {
		return "", fmt.Errorf("local proxy is not reachable at %s: %w", dialAddr, err)
	}
	_ = conn.Close()
	return proxyURL, nil
}

// normalizeCaptureProxyURL converts a daemon ProxyAddr into the strict numeric
// IP literal HTTP proxy URL required by mygo.SessionProxyConfig.HTTPProxy.
func normalizeCaptureProxyURL(raw string) (proxyURL string, dialAddr string, err error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", "", errors.New("local proxy address is unavailable")
	}
	hostPort := trimmed
	if strings.Contains(trimmed, "://") {
		u, parseErr := url.Parse(trimmed)
		if parseErr != nil || !strings.EqualFold(u.Scheme, "http") || u.User != nil ||
			u.Path != "" || u.RawQuery != "" || u.ForceQuery || strings.Contains(trimmed, "#") {
			return "", "", fmt.Errorf("invalid local proxy URL: %q", trimmed)
		}
		hostPort = u.Host
	}
	host, portStr, splitErr := net.SplitHostPort(hostPort)
	if splitErr != nil {
		return "", "", fmt.Errorf("invalid local proxy address: %q", trimmed)
	}
	port, portErr := strconv.Atoi(portStr)
	if portErr != nil || port < 1 || port > 65535 {
		return "", "", fmt.Errorf("invalid local proxy port: %q", portStr)
	}
	var addr netip.Addr
	switch {
	case host == "" || strings.EqualFold(host, "localhost"):
		addr = netip.AddrFrom4([4]byte{127, 0, 0, 1})
	default:
		parsed, addrErr := netip.ParseAddr(host)
		if addrErr != nil || parsed.Zone() != "" {
			return "", "", fmt.Errorf("local proxy address must use a numeric IP or localhost: %q", host)
		}
		if parsed.IsUnspecified() {
			if parsed.Is4() {
				addr = netip.AddrFrom4([4]byte{127, 0, 0, 1})
			} else {
				addr = netip.IPv6Loopback()
			}
		} else {
			addr = parsed
		}
	}
	ap := netip.AddrPortFrom(addr, uint16(port))
	dialAddr = ap.String()
	return "http://" + dialAddr, dialAddr, nil
}

// normalizeCaptureTargetURL validates the initial capture browser URL,
// defaulting empty input to https://example.com and allowing only http/https.
func normalizeCaptureTargetURL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return defaultCaptureBrowserURL, nil
	}
	if strings.ContainsAny(trimmed, " \t\r\n") {
		return "", fmt.Errorf("invalid capture browser URL: %q", trimmed)
	}
	if strings.HasPrefix(trimmed, "//") {
		return "", fmt.Errorf("capture browser URL must use http or https scheme: %q", trimmed)
	}
	candidate := trimmed
	if !strings.Contains(trimmed, "://") {
		if strings.HasPrefix(trimmed, "[") || !hasExplicitNonHostPortScheme(trimmed) {
			candidate = "https://" + trimmed
		}
	}
	u, err := url.Parse(candidate)
	if err != nil {
		return "", fmt.Errorf("invalid capture browser URL: %w", err)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", fmt.Errorf("unsupported capture browser URL scheme %q (only http and https are allowed)", u.Scheme)
	}
	if u.Hostname() == "" {
		return "", fmt.Errorf("capture browser URL is missing host: %q", trimmed)
	}
	u.Scheme = scheme
	return u.String(), nil
}

// hasExplicitNonHostPortScheme reports whether raw begins with "<scheme>:"
// rather than "<host>:<numeric-port>".
func hasExplicitNonHostPortScheme(raw string) bool {
	colon := strings.IndexByte(raw, ':')
	if colon <= 0 {
		return false
	}
	rest := raw[colon+1:]
	if end := strings.IndexAny(rest, "/?#"); end >= 0 {
		rest = rest[:end]
	}
	if rest == "" || len(rest) > 5 {
		return true
	}
	for i := 0; i < len(rest); i++ {
		if rest[i] < '0' || rest[i] > '9' {
			return true
		}
	}
	return false
}

// isAllowedCaptureURL checks whether a navigation or window-open URL uses http or https.
func isAllowedCaptureURL(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.ContainsAny(trimmed, " \t\r\n") {
		return false
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return false
	}
	scheme := strings.ToLower(u.Scheme)
	return (scheme == "http" || scheme == "https") && u.Hostname() != ""
}

// captureWindowOptions builds options for an isolated, untrusted capture browser window.
func captureWindowOptions(targetURL string, session *mygo.Session) mygo.WindowOptions {
	return mygo.WindowOptions{
		Title:     "Crabbro Capture Browser",
		URL:       targetURL,
		Width:     1180,
		Height:    780,
		MinWidth:  640,
		MinHeight: 480,
		Page: mygo.PageOptions{
			Session:   session,
			Untrusted: true,
		},
	}
}

// attachCaptureBrowserPolicies restricts navigations and popups to http/https
// within the untrusted capture window while preserving OS/MITM certificate checks.
func attachCaptureBrowserPolicies(w *mygo.Window) {
	p := w.Page()
	p.OnWillNavigate(func(e *mygo.NavigateEvent) {
		if !isAllowedCaptureURL(e.URL) {
			e.PreventDefault()
		}
	})
	p.SetWindowOpenHandler(func(req mygo.WindowOpenRequest) *mygo.WindowOptions {
		if isAllowedCaptureURL(req.URL) {
			go func(u string) {
				_ = p.LoadURL(u)
			}(req.URL)
		}
		return nil
	})
}

func defaultNewCaptureSession(proxyURL string) (*mygo.Session, error) {
	return mygo.NewSessionWithOptions(mygo.SessionOptions{
		Ephemeral: true,
		Proxy:     &mygo.SessionProxyConfig{HTTPProxy: proxyURL},
	})
}

func (h *desktopHost) openCaptureBrowserWindow(targetURL, proxyURL string) (CaptureBrowserResult, error) {
	createSession := h.newCaptureSession
	if createSession == nil {
		createSession = defaultNewCaptureSession
	}
	session, err := createSession(proxyURL)
	if err != nil {
		return CaptureBrowserResult{}, fmt.Errorf("create isolated capture session: %w", err)
	}
	var launchErr error
	mygo.RunOnMain(func() {
		if h.isQuitting() {
			launchErr = errors.New("application is shutting down")
			return
		}
		w := mygo.NewWindow(captureWindowOptions(targetURL, session))
		attachCaptureBrowserPolicies(w)
		h.captureMu.Lock()
		if h.quitting {
			h.captureMu.Unlock()
			w.Destroy()
			launchErr = errors.New("application is shutting down")
			return
		}
		h.captureWindows = append(h.captureWindows, w)
		h.captureMu.Unlock()
		w.OnClosed(func() { h.removeCaptureWindow(w) })
	})
	if launchErr != nil {
		return CaptureBrowserResult{}, launchErr
	}
	return CaptureBrowserResult{URL: targetURL, ProxyURL: proxyURL}, nil
}

func (h *desktopHost) isQuitting() bool {
	h.captureMu.Lock()
	defer h.captureMu.Unlock()
	return h.quitting
}

func (h *desktopHost) removeCaptureWindow(target *mygo.Window) {
	h.captureMu.Lock()
	defer h.captureMu.Unlock()
	for i, w := range h.captureWindows {
		if w == target {
			h.captureWindows = append(h.captureWindows[:i:i], h.captureWindows[i+1:]...)
			return
		}
	}
}

func (h *desktopHost) closeCaptureWindows() {
	h.captureMu.Lock()
	windows := h.captureWindows
	h.captureWindows = nil
	h.captureMu.Unlock()
	for _, w := range windows {
		w.Destroy()
	}
}
