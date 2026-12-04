package proxy

import (
	"context"
	"errors"
	"github.com/lidessen/crabbro/internal/shared"
	"io"
	"net"
	"net/http"
	"sort"
	"strings"
)

func textResponse(status int, body string) *http.Response {
	if status == 0 {
		status = http.StatusOK
	}
	resp := &http.Response{
		StatusCode:    status,
		Status:        http.StatusText(status),
		Header:        make(http.Header),
		Body:          io.NopCloser(strings.NewReader(body)),
		ContentLength: int64(len(body)),
	}
	if body != "" {
		resp.Header.Set("Content-Type", "text/plain; charset=utf-8")
	}
	return resp
}

func copyHeader(dst, src http.Header) {
	hop := hopTokens(src)
	for k, vs := range src {
		if hop[strings.ToLower(k)] || isFixedHop(k) {
			continue
		}
		for _, v := range vs {
			dst.Add(k, v)
		}
	}
}

func stripHopByHop(h http.Header) {
	hop := hopTokens(h)
	for k := range h {
		if hop[strings.ToLower(k)] || isFixedHop(k) {
			h.Del(k)
		}
	}
}

func hopTokens(h http.Header) map[string]bool {
	out := map[string]bool{}
	for _, c := range h.Values("Connection") {
		for _, token := range strings.Split(c, ",") {
			token = strings.ToLower(strings.TrimSpace(token))
			if token != "" {
				out[token] = true
			}
		}
	}
	return out
}

func isFixedHop(k string) bool {
	switch strings.ToLower(k) {
	case "connection", "keep-alive", "proxy-authenticate",
		"proxy-authorization", "proxy-connection", "te", "trailer",
		"transfer-encoding", "upgrade":
		return true
	}
	return false
}

func headerFields(h http.Header) ([]shared.HeaderField, shared.Headers) {
	flat := shared.Headers{}
	if len(h) == 0 {
		return nil, flat
	}
	keys := make([]string, 0, len(h))
	for k := range h {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	list := make([]shared.HeaderField, 0, len(keys))
	for _, k := range keys {
		vs := append([]string(nil), h[k]...)
		list = append(list, shared.HeaderField{Name: k, Values: vs})
		if strings.EqualFold(k, "Set-Cookie") {
			if len(vs) > 0 {
				flat[k] = vs[0]
			}
			continue
		}
		flat[k] = strings.Join(vs, ", ")
	}
	return list, flat
}

func readPreview(r io.Reader, limit int) ([]byte, []byte, error) {
	if r == nil {
		return nil, nil, nil
	}
	buf := make([]byte, limit+1)
	n, err := io.ReadFull(r, buf)
	if errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) {
		err = nil
	}
	if n < 0 {
		n = 0
	}
	if n > limit {
		return append([]byte(nil), buf[:limit]...), append([]byte(nil), buf[limit:n]...), err
	}
	return append([]byte(nil), buf[:n]...), nil, err
}

// captureReader forwards every byte and retains at most limit bytes.
type captureReader struct {
	r         io.Reader
	buf       []byte
	limit     int
	n         int64
	truncated bool
}

func (c *captureReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	if n > 0 {
		c.n += int64(n)
		if len(c.buf) < c.limit {
			space := c.limit - len(c.buf)
			take := n
			if take > space {
				take = space
				c.truncated = true
			}
			c.buf = append(c.buf, p[:take]...)
			if n > space {
				c.truncated = true
			}
		} else {
			c.truncated = true
		}
	}
	return n, err
}

type flushWriter struct {
	w io.Writer
	f http.Flusher
}

func (f flushWriter) Write(p []byte) (int, error) {
	n, err := f.w.Write(p)
	if f.f != nil {
		f.f.Flush()
	}
	return n, err
}

func stringListParam(v any) []string {
	switch t := v.(type) {
	case []string:
		return append([]string(nil), t...)
	case []any:
		out := make([]string, 0, len(t))
		for _, item := range t {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	default:
		return nil
	}
}

func intParam(v any, fallback int) int {
	switch n := v.(type) {
	case int:
		return n
	case int64:
		return int(n)
	case float64:
		return int(n)
	default:
		return fallback
	}
}

func classifyStage(err error) string {
	if err == nil {
		return ""
	}
	if errors.Is(err, context.Canceled) {
		return "cancelled"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "upstream_timeout"
	}
	msg := strings.ToLower(err.Error())
	switch {
	case strings.Contains(msg, "tls"):
		return "tls"
	case strings.Contains(msg, "dial"):
		return "dial"
	default:
		return "upstream"
	}
}

// authorityMatches reports whether a decrypted request and optional TLS SNI
// agree with the CONNECT authority. An absent SNI is accepted for IP literals.
func authorityMatches(connectHost, requestHost, sni string) bool {
	base := normalizeHost(connectHost)
	if base == "" {
		return false
	}
	if requestHost != "" && normalizeHost(requestHost) != base {
		return false
	}
	if sni == "" {
		return net.ParseIP(base) != nil
	}
	return normalizeHost(sni) == base
}
