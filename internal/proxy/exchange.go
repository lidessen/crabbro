package proxy

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"github.com/lidessen/crabbro/internal/inspect"
	"github.com/lidessen/crabbro/internal/shared"
	"github.com/lidessen/crabbro/internal/transform"
	"github.com/lidessen/crabbro/pkg/api"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Exchange is one logical HTTP request/response. CONNECT passthrough does not
// create an Exchange. A decrypted request inside a tunnel does, and points at
// the parent tunnel.
type Exchange struct {
	ctx       context.Context
	record    *shared.Request
	outbound  *http.Request
	started   time.Time
	traces    []shared.RuleTrace
	tags      []string
	policyGen uint64
	ruleGen   uint64

	preview          []byte
	previewTruncated bool

	reqCapture  *captureReader
	respCapture *captureReader

	decision     string
	failureStage string
	bypass       bool

	matched         []*shared.Rule
	upgradeConn     net.Conn
	clientPreface   []byte
	captureStarted  bool
	offloaded       bool
	offloadAttempts []api.OffloadAttempt
	events          []exchangeEvent
	activities      []exchangeActivity
	sourceHeader    http.Header
	sourceURL       *url.URL
	jsonRewrites    []transform.JSONRewrite
}

type exchangeActivity struct {
	rule  *shared.Rule
	phase string
}

type exchangeEvent struct {
	typ     shared.EventType
	payload any
}

func (p *Proxy) startCapture(ex *Exchange) {
	if ex.captureStarted || ex.bypass {
		return
	}
	ex.captureStarted = true
	ex.record.OffloadAttempts = ex.offloadAttempts
	if p.Sink != nil {
		ex.record = p.Sink.Start(ex.record)
	}
	p.emit(shared.EventRequestStarted, ex.record.ID, map[string]any{"method": ex.record.Method, "url": ex.record.URL, "host": ex.record.Host, "sessionId": ex.record.SessionID, "hidden": ex.record.Hidden})
	p.emit(shared.EventRequestHeaders, ex.record.ID, nil)
	if len(ex.preview) > 0 {
		if ex.record.RequestBodyBytes == 0 {
			ex.record.RequestBodyBytes = int64(len(ex.preview))
		}
		ex.record.RequestBodyTruncated = ex.previewTruncated
		if p.Sink != nil {
			ex.record.RequestBodyRef = p.Sink.StoreBody(append([]byte(nil), ex.preview...))
			p.emit(shared.EventRequestBodyAvailable, ex.record.ID, nil)
		}
	}
	for _, event := range ex.events {
		p.emit(event.typ, ex.record.ID, event.payload)
	}
	ex.events = nil
	for _, activity := range ex.activities {
		p.noteApply(ex, activity.rule, activity.phase)
	}
	ex.activities = nil
}

func (ex *Exchange) emit(p *Proxy, typ shared.EventType, payload any) {
	if ex.captureStarted {
		p.emit(typ, ex.record.ID, payload)
	} else {
		ex.events = append(ex.events, exchangeEvent{typ, payload})
	}
}

// ExchangeHandler runs one stage of the onion and returns the response outer
// layers may still observe. It does not write to the client.
type ExchangeHandler func(*Exchange) (*http.Response, error)

// Middleware wraps the downstream handler. Request work runs before next;
// response work runs after next returns.
type Middleware interface {
	ID() string
	Priority() int
	Wrap(next ExchangeHandler) ExchangeHandler
}

// serveClientExchange runs one parsed HTTP request through the pipeline and
// writes the resulting response. ingress is "http" or "mitm".
func (p *Proxy) serveClientExchange(w http.ResponseWriter, r *http.Request, ingress string, tunnelID shared.RequestID, tunnelHost string) {
	defer func() {
		if rec := recover(); rec != nil {
			http.Error(w, "Bad Gateway", http.StatusBadGateway)
		}
	}()

	if ingress == "http" {
		if r.URL == nil || !r.URL.IsAbs() || (r.URL.Scheme != "http" && r.URL.Scheme != "https") || r.URL.Host == "" || r.URL.User != nil {
			http.Error(w, "Bad Request", http.StatusBadRequest)
			return
		}
	}

	ex, err := p.newExchange(r, ingress, tunnelID, tunnelHost)
	if err != nil {
		http.Error(w, "Bad Request", http.StatusBadRequest)
		return
	}

	handler := compose(p.ruleMiddleware(ex), p.upstreamTerminal)
	resp, runErr := handler(ex)
	p.startCapture(ex)
	if runErr != nil {
		var rej *errReject
		if errors.As(runErr, &rej) {
			ex.decision = "reject"
			if ex.failureStage == "" {
				ex.failureStage = "middleware"
			}
			p.finishExchange(ex, rej.status, textResponse(rej.status, rej.body), w, "request_failed")
			return
		}
		if ex.failureStage == "" {
			ex.failureStage = classifyStage(runErr)
		}
		status := http.StatusBadGateway
		if errors.Is(runErr, context.DeadlineExceeded) || errors.Is(ex.ctx.Err(), context.DeadlineExceeded) {
			status = http.StatusGatewayTimeout
		}
		p.finishExchange(ex, status, textResponse(status, http.StatusText(status)), w, "request_failed")
		return
	}
	if resp == nil {
		ex.failureStage = "middleware"
		p.finishExchange(ex, http.StatusBadGateway, textResponse(http.StatusBadGateway, "Bad Gateway"), w, "request_failed")
		return
	}
	if ex.upgradeConn != nil && resp.StatusCode == http.StatusSwitchingProtocols {
		p.bridgeWebSocket(w, ex, resp)
		return
	}
	kind := "response_completed"
	if ex.decision == "reject" {
		kind = "request_failed"
	}
	p.finishExchange(ex, resp.StatusCode, resp, w, kind)
}

func (p *Proxy) newExchange(r *http.Request, ingress string, tunnelID shared.RequestID, tunnelHost string) (*Exchange, error) {
	start := time.Now()
	target, err := requestURL(r, ingress, tunnelHost)
	if err != nil {
		return nil, err
	}

	policy := p.policyForTunnel()
	var policyGen uint64
	if policy != nil {
		policyGen = policy.Generation
	}

	reqHeaders, flatReq := headerFields(r.Header)
	record := &shared.Request{
		StartedAt:         start,
		Kind:              "proxy",
		Method:            r.Method,
		Scheme:            target.Scheme,
		Host:              target.Host,
		Path:              target.Path,
		Query:             target.RawQuery,
		URL:               target.String(),
		OriginalURL:       target.String(),
		EffectiveURL:      target.String(),
		ClientAddr:        r.RemoteAddr,
		RequestHeaders:    flatReq,
		RequestHeaderList: reqHeaders,
		Intercepted:       ingress == "mitm",
		TunnelID:          tunnelID,
		PolicyGeneration:  policyGen,
	}
	bypass := false
	if p.Inspect != nil {
		if p.Sink != nil {
			if ss := p.Sink.SessionStore(); ss != nil {
				p.Inspect.Scopes = ss
			}
		}
		bypass = p.Inspect.Annotate(record, r.Header, remoteAddr(r.RemoteAddr))
	}
	inspect.StripStamps(r.Header)
	if bypass {
		ex := &Exchange{ctx: r.Context(), record: record, started: start, policyGen: policyGen, bypass: true}
		out, err := http.NewRequestWithContext(r.Context(), r.Method, target.String(), r.Body)
		if err != nil {
			return nil, err
		}
		out.Header = r.Header.Clone()
		stripHopByHop(out.Header)
		inspect.StripStamps(out.Header)
		if isWebSocketUpgrade(r) {
			restoreWebSocketHeaders(out.Header, r.Header)
		}
		out.Host = target.Host
		out.ContentLength = r.ContentLength
		ex.outbound = out
		return ex, nil
	}

	ctx := r.Context()
	out, err := http.NewRequestWithContext(ctx, r.Method, target.String(), nil)
	if err != nil {
		return nil, err
	}
	out.Header = r.Header.Clone()
	stripHopByHop(out.Header)
	inspect.StripStamps(out.Header)
	if isWebSocketUpgrade(r) {
		restoreWebSocketHeaders(out.Header, r.Header)
	}
	out.Host = target.Host
	out.ContentLength = r.ContentLength
	if r.Body != nil {
		out.Body = r.Body
	}

	ex := &Exchange{
		ctx:          ctx,
		record:       record,
		outbound:     out,
		started:      start,
		policyGen:    policyGen,
		sourceHeader: r.Header.Clone(),
		sourceURL:    target,
	}
	p.prepareRequestBody(ex, r)
	return ex, nil
}

func requestURL(r *http.Request, ingress, tunnelHost string) (*url.URL, error) {
	if ingress == "http" {
		u := *r.URL
		return &u, nil
	}
	host := tunnelHost
	if host == "" {
		host = r.Host
	}
	path := "/"
	if r.URL != nil {
		path = r.URL.RequestURI()
		if path == "" {
			path = r.URL.Path
		}
	}
	if path == "" {
		path = "/"
	}
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	return url.Parse("https://" + host + path)
}

// prepareRequestBody gives rules a bounded preview without dropping the
// forwarded body. With no enabled rules the body is not read ahead; capture
// tees bytes as the transport forwards them.
func (p *Proxy) prepareRequestBody(ex *Exchange, r *http.Request) {
	if r.Body == nil || r.ContentLength == 0 {
		ex.outbound.Body = nil
		ex.outbound.ContentLength = 0
		return
	}
	limit := shared.MaxBodySize
	if p.enabledRuleCount() == 0 {
		ex.reqCapture = &captureReader{r: r.Body, limit: limit}
		ex.outbound.Body = io.NopCloser(ex.reqCapture)
		ex.outbound.ContentLength = r.ContentLength
		return
	}
	preview, extra, err := readPreview(r.Body, limit)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		ex.failureStage = "client_body"
	}
	ex.preview = preview
	ex.previewTruncated = len(extra) > 0
	var rest io.Reader = r.Body
	if len(extra) > 0 {
		rest = io.MultiReader(bytes.NewReader(extra), r.Body)
	}
	stream := io.MultiReader(bytes.NewReader(preview), rest)
	ex.reqCapture = &captureReader{r: stream, limit: limit}
	ex.outbound.Body = io.NopCloser(ex.reqCapture)
	ex.outbound.ContentLength = r.ContentLength
}

func (p *Proxy) upstreamTerminal(ex *Exchange) (*http.Response, error) {
	if len(ex.jsonRewrites) > 0 {
		if err := rewriteRequestJSON(ex); err != nil {
			return nil, &errReject{status: http.StatusBadRequest, body: "cannot rewrite request JSON"}
		}
	}
	p.startCapture(ex)
	if ex.outbound.Body == nil {
		ex.outbound.Body = http.NoBody
		ex.outbound.ContentLength = 0
	}
	ex.outbound.RequestURI = ""
	if isWebSocketUpgrade(ex.outbound) {
		return p.websocketRoundTrip(ex)
	}
	resp, err := p.roundTripper().RoundTrip(ex.outbound.WithContext(ex.ctx))
	if err != nil {
		if ex.failureStage == "" {
			ex.failureStage = classifyStage(err)
		}
		return nil, err
	}
	return resp, nil
}

func (p *Proxy) finishExchange(ex *Exchange, status int, resp *http.Response, w http.ResponseWriter, eventKind string) {
	if resp == nil {
		resp = textResponse(status, http.StatusText(status))
	}
	if resp.Body == nil {
		resp.Body = io.NopCloser(strings.NewReader(""))
	}
	defer resp.Body.Close()

	if ex.reqCapture != nil && len(ex.reqCapture.buf) > 0 && ex.record.RequestBodyRef == "" && p.Sink != nil {
		ex.record.RequestBodyRef = p.Sink.StoreBody(append([]byte(nil), ex.reqCapture.buf...))
		p.emit(shared.EventRequestBodyAvailable, ex.record.ID, nil)
	}
	if ex.reqCapture != nil && ex.reqCapture.n > 0 {
		ex.record.RequestBodyBytes = ex.reqCapture.n
		if ex.reqCapture.truncated {
			ex.record.RequestBodyTruncated = true
		}
	}

	respHeaders, flatResp := headerFields(resp.Header)
	ex.record.Status = status
	if resp.StatusCode != 0 {
		ex.record.Status = resp.StatusCode
	}
	ex.record.ResponseHeaders = flatResp
	ex.record.ResponseHeaderList = respHeaders
	if len(ex.tags) > 0 {
		ex.record.Tags = append(ex.record.Tags, ex.tags...)
	}
	if len(ex.traces) > 0 {
		ex.record.RuleTrace = append([]shared.RuleTrace(nil), ex.traces...)
	}
	ex.record.FailureStage = ex.failureStage
	if ex.outbound != nil && ex.outbound.URL != nil {
		ex.record.EffectiveURL = ex.outbound.URL.String()
	}

	p.emit(shared.EventResponseHeaders, ex.record.ID, nil)

	copyHeader(w.Header(), resp.Header)
	w.WriteHeader(ex.record.Status)

	ex.respCapture = &captureReader{r: resp.Body, limit: shared.MaxBodySize}
	dst := io.Writer(w)
	if f, ok := w.(http.Flusher); ok {
		dst = flushWriter{w: w, f: f}
	}
	_, copyErr := io.Copy(dst, ex.respCapture)
	if len(ex.respCapture.buf) > 0 && p.Sink != nil {
		ex.record.ResponseBodyRef = p.Sink.StoreBody(append([]byte(nil), ex.respCapture.buf...))
		p.emit(shared.EventResponseBodyAvailable, ex.record.ID, nil)
	}
	ex.record.ResponseBodyBytes = ex.respCapture.n
	ex.record.ResponseBodyTruncated = ex.respCapture.truncated

	now := time.Now()
	ex.record.CompletedAt = &now
	ex.record.DurationMs = now.Sub(ex.started).Milliseconds()
	if copyErr != nil && ex.record.FailureStage == "" {
		ex.record.FailureStage = "downstream_write"
		eventKind = "request_failed"
	}
	payload := map[string]any{"status": ex.record.Status}
	if ex.record.FailureStage != "" {
		payload["stage"] = ex.record.FailureStage
	}
	p.emit(eventKindType(eventKind), ex.record.ID, payload)
	if p.Sink != nil {
		if ex.record.SessionID != "" {
			p.Sink.NoteActivity("request_completed", ex.record.SessionID, string(ex.record.ID), "", ex.record.Method+" "+ex.record.URL)
		}
		p.Sink.Complete(ex.record)
	}
}

func (p *Proxy) emit(typ shared.EventType, id shared.RequestID, payload any) {
	if p == nil || p.Sink == nil {
		return
	}
	p.Sink.Emit(typ, id, payload)
}

func (p *Proxy) complete(rec *shared.Request) {
	if p == nil || p.Sink == nil {
		return
	}
	p.Sink.Complete(rec)
}

func eventKindType(kind string) shared.EventType {
	if kind == "request_failed" {
		return shared.EventRequestFailed
	}
	return shared.EventResponseCompleted
}

func (p *Proxy) roundTripper() http.RoundTripper {
	p.transportOnce.Do(func() {
		tr := &http.Transport{
			Proxy:                 nil,
			DialContext:           (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
			ForceAttemptHTTP2:     true,
			TLSHandshakeTimeout:   10 * time.Second,
			ResponseHeaderTimeout: 60 * time.Second,
			IdleConnTimeout:       90 * time.Second,
			ExpectContinueTimeout: 1 * time.Second,
		}
		if p.DialTLS != nil {
			dialTLS := p.DialTLS
			tr.DialTLSContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
				host, _, splitErr := net.SplitHostPort(addr)
				if splitErr != nil {
					host = addr
				}
				d := &net.Dialer{Timeout: 10 * time.Second}
				return dialTLS(d, network, addr, &tls.Config{ServerName: host, NextProtos: []string{"h2", "http/1.1"}})
			}
		}
		p.httpTransport = tr
	})
	return p.httpTransport
}
