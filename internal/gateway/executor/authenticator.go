package executor

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/lidessen/crabbro/internal/gateway/codec"
	"github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/gateway/provider"
	"github.com/lidessen/crabbro/internal/gateway/router"
	"github.com/lidessen/crabbro/internal/scrub"
	"github.com/lidessen/crabbro/internal/siwc"
)

// Authenticator owns the credentials and request lifecycle for one attempt.
type Authenticator interface {
	Load(context.Context) error
	Prepare(*http.Request, []byte) ([]byte, error)
	HandleUnauthorized(context.Context, *http.Request, []byte) (bool, error)
	ScrubValues() []string
	ProcessResponse(*http.Response, bool) error
	DecisionAllowed() bool
}

type keyAuthenticator struct {
	executor  *Executor
	candidate router.Candidate
	value     string
}

func (a *keyAuthenticator) Load(_ context.Context) error {
	var err error
	a.value, err = a.executor.Secrets.Get(a.candidate.CredentialRef)
	return err
}
func (a *keyAuthenticator) Prepare(req *http.Request, body []byte) ([]byte, error) {
	codec.InjectCredential(req.Header, a.candidate.Endpoint, a.candidate.EndpointProto, a.value)
	return body, nil
}
func (a *keyAuthenticator) HandleUnauthorized(context.Context, *http.Request, []byte) (bool, error) {
	return false, nil
}
func (a *keyAuthenticator) ScrubValues() []string                      { return []string{a.value} }
func (a *keyAuthenticator) ProcessResponse(*http.Response, bool) error { return nil }
func (a *keyAuthenticator) DecisionAllowed() bool                      { return true }

type siwcAuthenticator struct {
	executor   *Executor
	candidate  router.Candidate
	ref        string
	sessionKey string
	tokens     siwc.Tokens
	value      string
	refreshed  bool
	values     []string
}

func (a *siwcAuthenticator) Load(ctx context.Context) error {
	c := a.candidate
	if c.Endpoint == nil || c.Endpoint.BaseURL != "https://api.openai.com/v1" || c.EndpointProto != config.ProtocolOpenAIResponses || c.Plan.ProxyURL != "" {
		return errors.New("invalid SIWC endpoint")
	}
	original, _ := (siwc.Store{Secrets: a.executor.Secrets}).Load(a.ref)
	a.values = siwc.ScrubValues(&original)
	var err error
	a.tokens, a.value, a.refreshed, err = a.executor.siwcSession(ctx, a.ref, nil)
	a.values = append(a.values, siwc.ScrubValues(&a.tokens)...)
	return err
}
func (a *siwcAuthenticator) Prepare(req *http.Request, body []byte) ([]byte, error) {
	if !siwcTarget(req) {
		return nil, errors.New("invalid SIWC endpoint")
	}
	sessionKey := a.sessionKey
	if strings.TrimSpace(sessionKey) == "" {
		sessionKey = codec.AgentSessionID(req.Header)
	}
	body, err := siwcBody(body, sessionKey)
	if err != nil {
		return nil, err
	}
	req.Body = io.NopCloser(bytes.NewReader(body))
	req.ContentLength = int64(len(body))
	req.Header = scrub.StripAuthHeaders(req.Header)
	if key := codec.NormalizePromptCacheKey(sessionKey); key != "" && strings.TrimSpace(req.Header.Get("session_id")) == "" {
		req.Header.Set("session_id", key)
	}
	req.Header.Set("Authorization", "Bearer "+a.value)
	return body, nil
}
func (a *siwcAuthenticator) HandleUnauthorized(ctx context.Context, req *http.Request, body []byte) (bool, error) {
	if a.refreshed {
		return false, nil
	}
	previous := a.tokens
	var err error
	a.tokens, a.value, _, err = a.executor.siwcSession(ctx, a.ref, &previous)
	a.values = append(a.values, siwc.ScrubValues(&a.tokens)...)
	if err != nil {
		return false, errors.New("SIWC refresh failed")
	}
	a.refreshed = true
	req.Body = io.NopCloser(bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+a.value)
	return true, nil
}
func (a *siwcAuthenticator) ScrubValues() []string { return a.values }
func (a *siwcAuthenticator) DecisionAllowed() bool { return false }
func (a *siwcAuthenticator) ProcessResponse(resp *http.Response, stream bool) error {
	resp.Header = scrub.ScrubHeaders(resp.Header, a.values, a.candidate.Endpoint.AuthHeader)
	origBody := resp.Body
	scrubbed := newScrubReader(origBody, a.values)
	isSSE := strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "text/event-stream")
	var reader io.Reader = scrubbed
	if !isSSE && strings.TrimSpace(resp.Header.Get("Content-Type")) == "" {
		br := bufio.NewReader(scrubbed)
		if peek, err := br.Peek(6); len(peek) > 0 && (err == nil || errors.Is(err, io.EOF) || errors.Is(err, bufio.ErrBufferFull)) {
			trimmed := bytes.TrimLeft(peek, " \t\r\n")
			if bytes.HasPrefix(trimmed, []byte("event:")) || bytes.HasPrefix(trimmed, []byte("data:")) || bytes.HasPrefix(trimmed, []byte(":")) {
				isSSE = true
				resp.Header.Set("Content-Type", "text/event-stream")
			}
		}
		reader = br
	}
	resp.Body = struct {
		io.Reader
		io.Closer
	}{reader, origBody}
	if !stream && isSSE {
		body, err := completedResponse(resp.Body)
		resp.Body.Close()
		if err != nil {
			return err
		}
		resp.Body = io.NopCloser(bytes.NewReader(body))
		resp.Header.Set("Content-Type", "application/json")
	}
	return nil
}
type managedTransportAuthenticator struct {
	executor  *Executor
	candidate router.Candidate
	provider  provider.ManagedAuthProvider
	values    []string
}

func (a *managedTransportAuthenticator) Load(_ context.Context) error {
	if a.executor == nil || a.executor.Secrets == nil {
		return errors.New("secret store is not configured")
	}
	if a.candidate.CredentialRef == "" {
		return errors.New("credential reference is empty")
	}
	rawSecret, err := a.executor.Secrets.Get(a.candidate.CredentialRef)
	if err != nil {
		return err
	}
	if strings.TrimSpace(rawSecret) == "" {
		return errors.New("credential secret is empty")
	}
	seen := make(map[string]struct{})
	add := func(v string) {
		v = strings.TrimSpace(v)
		if v == "" {
			return
		}
		if _, ok := seen[v]; ok {
			return
		}
		seen[v] = struct{}{}
		a.values = append(a.values, v)
	}
	add(rawSecret)
	if a.provider != nil {
		for _, v := range a.provider.ExtractScrubValues(rawSecret) {
			add(v)
		}
	}
	return nil
}

func (a *managedTransportAuthenticator) Prepare(req *http.Request, body []byte) ([]byte, error) {
	var authHeader string
	if a.candidate.Endpoint != nil {
		authHeader = a.candidate.Endpoint.AuthHeader
	}
	req.Header = scrub.StripAuthHeaders(req.Header, authHeader)
	return body, nil
}

func (a *managedTransportAuthenticator) HandleUnauthorized(context.Context, *http.Request, []byte) (bool, error) {
	return false, nil
}

func (a *managedTransportAuthenticator) ScrubValues() []string { return a.values }

func (a *managedTransportAuthenticator) ProcessResponse(resp *http.Response, _ bool) error {
	if resp == nil {
		return nil
	}
	var authHeader string
	if a.candidate.Endpoint != nil {
		authHeader = a.candidate.Endpoint.AuthHeader
	}
	resp.Header = scrub.ScrubHeaders(resp.Header, a.values, authHeader)
	if resp.Body != nil {
		resp.Body = struct {
			io.Reader
			io.Closer
		}{newScrubReader(resp.Body, a.values), resp.Body}
	}
	return nil
}

func (a *managedTransportAuthenticator) DecisionAllowed() bool { return false }

type pluginAuthenticator struct {
	executor  *Executor
	candidate router.Candidate
	plugin    provider.PluginAuthenticator
	value     string
	values    []string
	refreshed bool
}

func (a *pluginAuthenticator) Load(ctx context.Context) error {
	if a.executor == nil || a.executor.Secrets == nil {
		return errors.New("secret store is not configured")
	}
	res, err := a.plugin.Prepare(ctx)
	if err != nil {
		return errors.New("plugin auth prepare failed")
	}
	val, err := a.executor.Secrets.Get(res.CredentialRef)
	if err != nil {
		return err
	}
	a.value = val
	if val != "" {
		a.values = append(a.values, val)
	}
	return nil
}

func (a *pluginAuthenticator) Prepare(req *http.Request, body []byte) ([]byte, error) {
	codec.InjectCredential(req.Header, a.candidate.Endpoint, a.candidate.EndpointProto, a.value)
	return body, nil
}

func (a *pluginAuthenticator) HandleUnauthorized(ctx context.Context, req *http.Request, body []byte) (bool, error) {
	if a.refreshed {
		return false, nil
	}
	res, err := a.plugin.Refresh(ctx)
	if err != nil {
		return false, errors.New("plugin auth refresh failed")
	}
	if !res.Retry {
		return false, nil
	}
	val, err := a.executor.Secrets.Get(res.CredentialRef)
	if err != nil {
		return false, errors.New("plugin auth refresh failed")
	}
	a.value = val
	if val != "" {
		a.values = append(a.values, val)
	}
	a.refreshed = true
	req.Body = io.NopCloser(bytes.NewReader(body))
	req.ContentLength = int64(len(body))
	codec.InjectCredential(req.Header, a.candidate.Endpoint, a.candidate.EndpointProto, a.value)
	return true, nil
}

func (a *pluginAuthenticator) ScrubValues() []string                      { return a.values }
func (a *pluginAuthenticator) ProcessResponse(*http.Response, bool) error { return nil }
func (a *pluginAuthenticator) DecisionAllowed() bool                      { return true }

func (e *Executor) authenticator(c router.Candidate) Authenticator {
	if c.Plan != nil {
		if a := c.Plan.SIWC; a != nil {
			return &siwcAuthenticator{executor: e, candidate: c, ref: a.SessionRef}
		}
	}
	if e != nil && e.Providers != nil {
		target := candidateTargetContext(c)
		if mod, ok := e.Providers.Resolve(target); ok {
			if mp, ok := mod.(provider.ManagedAuthProvider); ok && mp.ManagesAuthHeaders() {
				return &managedTransportAuthenticator{executor: e, candidate: c, provider: mp}
			}
			if ap, ok := mod.(provider.AuthenticatorProvider); ok {
				if pa, ok := ap.PluginAuthenticatorFor(target); ok && pa != nil {
					return &pluginAuthenticator{executor: e, candidate: c, plugin: *pa}
				}
			}
		}
	}
	return &keyAuthenticator{executor: e, candidate: c}
}
