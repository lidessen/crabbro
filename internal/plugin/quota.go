package plugin

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/lidessen/crabbro/internal/gateway/provider"
	"github.com/lidessen/crabbro/internal/secret"
	"github.com/lidessen/crabbro/pkg/api"
)

const (
	maxQuotaFetchesPerProbe = 4
	maxQuotaResponseBytes   = 1 << 20 // 1 MiB
)

var errQuotaSSRF = provider.SanitizedMessageError{Message: "quota fetch blocked by SSRF policy"}

type quotaProbeSession struct {
	pluginID       string
	client         *http.Client
	key            string
	allowedOrigins map[string]struct{}
	defaultBase    string
	allowPrivate   bool
	authHeader     string
	authPrefix     string
	maxFetches     int
	allowedMethods []string

	mu         sync.Mutex
	fetches    int
	lastErr    string
	lastStatus int
}

func (s *quotaProbeSession) allowsMethod(method string) bool {
	if len(s.allowedMethods) == 0 {
		return method == http.MethodGet || method == http.MethodPost
	}
	for _, m := range s.allowedMethods {
		if m == method {
			return true
		}
	}
	return false
}

func (s *quotaProbeSession) setLastErr(msg string) {
	s.mu.Lock()
	s.lastErr = msg
	s.mu.Unlock()
}

func (s *quotaProbeSession) getLastErr() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastErr
}

func (s *quotaProbeSession) recordFetchOutcome(status int, errMsg string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if errMsg != "" {
		s.lastErr = errMsg
	}
	s.lastStatus = status
}

func (s *quotaProbeSession) fetchOutcome() (fetches int, lastStatus int, lastErr string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.fetches, s.lastStatus, s.lastErr
}

func (s *quotaProbeSession) fetchCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.fetches
}

func (s *quotaProbeSession) acquireFetch() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	limit := s.maxFetches
	if limit <= 0 {
		limit = maxQuotaFetchesPerProbe
	}
	if s.fetches >= limit {
		return provider.SanitizedMessageError{Message: "quota fetch limit exceeded"}
	}
	s.fetches++
	return nil
}

func (m *Manager) newQuotaSession(sess *quotaProbeSession) (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	id := hex.EncodeToString(raw[:])
	m.quotaMu.Lock()
	if m.quotaSessions == nil {
		m.quotaSessions = make(map[string]*quotaProbeSession)
	}
	m.quotaSessions[id] = sess
	m.quotaMu.Unlock()
	return id, nil
}

func (m *Manager) getQuotaSession(pkg, id string) *quotaProbeSession {
	if id == "" || pkg == "" {
		return nil
	}
	m.quotaMu.Lock()
	defer m.quotaMu.Unlock()
	sess := m.quotaSessions[id]
	if sess == nil || sess.pluginID != pkg {
		return nil
	}
	return sess
}

func (m *Manager) deleteQuotaSession(id string) {
	if id == "" {
		return
	}
	m.quotaMu.Lock()
	delete(m.quotaSessions, id)
	m.quotaMu.Unlock()
}

func (m *pluginProviderModule) probeQuota(ctx context.Context, c *http.Client, target provider.TargetContext, key string) (api.RemoteQuotaJSON, error) {
	if !m.runtime.HasQuotaProbe && m.runtime.QuotaProbe == nil {
		return api.RemoteQuotaJSON{}, errors.New("unsupported provider")
	}
	rec, cfg, err := m.manager.pluginConfigForCall(m.pluginID)
	if err != nil {
		return api.RemoteQuotaJSON{}, provider.SanitizedMessageError{Message: "plugin is not enabled"}
	}
	if _, err := provider.ValidateQuotaBaseURL(target.BaseURL); err != nil {
		return api.RemoteQuotaJSON{}, provider.SanitizedMessageError{Message: "invalid endpoint"}
	}
	for _, epURL := range target.Endpoints {
		if _, err := provider.ValidateQuotaBaseURL(epURL); err != nil {
			return api.RemoteQuotaJSON{}, provider.SanitizedMessageError{Message: "invalid endpoint"}
		}
	}

	allowPrivate := hasPerm(rec.Permissions, "net:private")
	allowedOrigins, defaultBase := buildQuotaOrigins(m.spec, m.runtime, target)
	authHeader, authPrefix := resolveQuotaAuth(m.spec, m.runtime, target)
	safeClient := ssrfSafeQuotaClient(c, allowPrivate)

	probeCtx, cancel := context.WithTimeout(ctx, MaxQuotaProbeTimeout)
	defer cancel()

	// Fast path: declarative Go-executed quota probe with zero Node RPC.
	if m.runtime.QuotaProbe != nil && !m.runtime.HasQuotaProbe {
		return m.probeDeclarativeQuota(probeCtx, safeClient, defaultBase, allowedOrigins, allowPrivate, authHeader, authPrefix, key)
	}

	if err := m.manager.ensureHost(); err != nil {
		return api.RemoteQuotaJSON{}, provider.SanitizedMessageError{Message: "plugin host unavailable"}
	}
	sess := &quotaProbeSession{
		pluginID:       rec.ID,
		client:         safeClient,
		key:            key,
		allowedOrigins: allowedOrigins,
		defaultBase:    defaultBase,
		allowPrivate:   allowPrivate,
		authHeader:     authHeader,
		authPrefix:     authPrefix,
	}
	callID, err := m.manager.newQuotaSession(sess)
	if err != nil {
		return api.RemoteQuotaJSON{}, provider.SanitizedMessageError{Message: "quota session unavailable"}
	}
	defer m.manager.deleteQuotaSession(callID)

	msg := map[string]any{
		"type":        "provider.quota.probe",
		"package":     rec.ID,
		"providerId":  m.spec.ID,
		"quotaCallId": callID,
		"target":      sanitizeTargetContext(target),
	}

	var reply map[string]any
	for attempt := 0; ; attempt++ {
		if err := m.manager.activateWithTimeout(probeCtx, rec, cfg, MaxQuotaProbeTimeout); err != nil {
			if !errors.Is(err, context.Canceled) {
				_ = m.manager.terminate(rec.ID)
			}
			return api.RemoteQuotaJSON{}, provider.SanitizedMessageError{Message: "quota probe failed"}
		}
		reply, err = m.manager.roundTrip(probeCtx, msg, MaxQuotaProbeTimeout)
		if err != nil {
			if !errors.Is(err, context.Canceled) {
				_ = m.manager.terminate(rec.ID)
			}
			if last := sess.getLastErr(); last != "" {
				return api.RemoteQuotaJSON{}, provider.SanitizedMessageError{Message: last}
			}
			return api.RemoteQuotaJSON{}, provider.SanitizedMessageError{Message: "quota probe timed out"}
		}
		errMsg, _ := reply["error"].(string)
		if attempt == 0 && (errMsg == "plugin is not active" || errMsg == "plugin exited") {
			m.manager.forget(rec.ID)
			continue
		}
		if errMsg != "" {
			if last := sess.getLastErr(); last != "" {
				return api.RemoteQuotaJSON{}, provider.SanitizedMessageError{Message: last}
			}
			return api.RemoteQuotaJSON{}, provider.SanitizedMessageError{Message: "quota probe failed"}
		}
		break
	}

	result, ok := reply["result"].(map[string]any)
	if !ok || result == nil {
		return api.RemoteQuotaJSON{}, provider.SanitizedMessageError{Message: "invalid quota response"}
	}
	q := sanitizePluginQuotaResult(result, key)
	provider.FinalizeQuotaWindows(&q)
	return q, nil
}

func (m *pluginProviderModule) probeDeclarativeQuota(
	ctx context.Context, client *http.Client, defaultBase string,
	allowedOrigins map[string]struct{}, allowPrivate bool,
	authHeader, authPrefix, key string,
) (api.RemoteQuotaJSON, error) {
	qp := m.runtime.QuotaProbe
	endpoint := provider.OverrideQuotaOrigin(qp.Endpoint, defaultBase)
	method := qp.Method
	if method == "" {
		method = http.MethodGet
	}
	_, _, data, err := executeQuotaFetch(ctx, client, endpoint, method, nil, "", defaultBase, allowedOrigins, allowPrivate, authHeader, authPrefix, key)
	if err != nil {
		return api.RemoteQuotaJSON{}, err
	}
	if data == nil {
		return api.RemoteQuotaJSON{}, provider.SanitizedMessageError{Message: "invalid quota response"}
	}
	var q api.RemoteQuotaJSON
	if qp.PlanTierField != "" {
		if s, ok := lookupJSONField(data, qp.PlanTierField).(string); ok {
			q.PlanTier = provider.SafeLabel(secret.ScrubText(s, key))
		}
	}
	if qp.BalanceField != "" {
		switch v := lookupJSONField(data, qp.BalanceField).(type) {
		case string:
			q.Balance = provider.SafeLabel(secret.ScrubText(v, key))
		case float64:
			if !math.IsNaN(v) && !math.IsInf(v, 0) {
				q.Balance = provider.SafeLabel(fmt.Sprintf("%.2f", v))
			}
		}
	}
	if qp.UsagePctField != "" {
		if pct, ok := provider.SafeNumber(lookupJSONField(data, qp.UsagePctField)); ok && pct >= 0 && pct <= 100 {
			q.UsagePct = &pct
		}
	}
	if qp.ResetAtField != "" {
		q.ResetAt = provider.FlexStamp(lookupJSONField(data, qp.ResetAtField))
	}
	provider.FinalizeQuotaWindows(&q)
	return q, nil
}

func (m *Manager) brokerQuotaFetch(pkg string, payload map[string]any) (any, error) {
	callID, _ := payload["quotaCallId"].(string)
	sess := m.getQuotaSession(pkg, callID)
	if sess == nil {
		return nil, provider.SanitizedMessageError{Message: "quota fetch unauthorized"}
	}
	if err := sess.acquireFetch(); err != nil {
		sess.setLastErr(err.Error())
		return nil, err
	}
	rawURL, _ := payload["url"].(string)
	method, _ := payload["method"].(string)
	normalizedMethod := http.MethodGet
	if strings.TrimSpace(method) != "" {
		normalizedMethod = strings.ToUpper(strings.TrimSpace(method))
	}
	if !sess.allowsMethod(normalizedMethod) {
		err := provider.SanitizedMessageError{Message: "quota fetch method not allowed"}
		sess.recordFetchOutcome(0, err.Error())
		return nil, err
	}
	bodyStr, _ := payload["body"].(string)
	var reqHeaders map[string]string
	if hdrs, ok := payload["headers"].(map[string]any); ok {
		reqHeaders = make(map[string]string, len(hdrs))
		for k, v := range hdrs {
			if s, ok := v.(string); ok {
				reqHeaders[k] = s
			}
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), MaxQuotaProbeTimeout)
	defer cancel()
	status, scrubbedBody, data, err := executeQuotaFetch(
		ctx, sess.client, rawURL, normalizedMethod, reqHeaders, bodyStr,
		sess.defaultBase, sess.allowedOrigins, sess.allowPrivate,
		sess.authHeader, sess.authPrefix, sess.key,
	)
	if err != nil {
		sess.recordFetchOutcome(0, err.Error())
		return nil, err
	}
	sess.recordFetchOutcome(status, "")
	out := map[string]any{
		"status": status,
		"body":   scrubbedBody,
	}
	if data != nil {
		out["data"] = data
	}
	return out, nil
}

func executeQuotaFetch(
	ctx context.Context, client *http.Client,
	rawURL, method string, reqHeaders map[string]string, reqBody string,
	defaultBase string, allowedOrigins map[string]struct{}, allowPrivate bool,
	authHeader, authPrefix, key string,
) (int, string, map[string]any, error) {
	u, err := validateQuotaURL(rawURL, defaultBase, allowedOrigins, allowPrivate)
	if err != nil {
		return 0, "", nil, err
	}
	if method == "" {
		method = http.MethodGet
	} else {
		method = strings.ToUpper(strings.TrimSpace(method))
	}
	if method != http.MethodGet && method != http.MethodPost {
		return 0, "", nil, provider.SanitizedMessageError{Message: "invalid quota fetch method"}
	}
	var bodyReader io.Reader
	if reqBody != "" && method == http.MethodPost {
		bodyReader = strings.NewReader(reqBody)
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), bodyReader)
	if err != nil {
		return 0, "", nil, provider.SanitizedMessageError{Message: "invalid endpoint"}
	}
	for k, v := range reqHeaders {
		if isProtectedHeaderName(k, authHeader) || !validHeaderName(k) || strings.ContainsAny(v, "\r\n") {
			continue
		}
		req.Header.Set(k, v)
	}
	hdr := authHeader
	if hdr == "" {
		hdr = "Authorization"
	}
	authVal := key
	if authHeader == "" && authPrefix == "" {
		authVal = "Bearer " + key
	} else if authPrefix != "" {
		authVal = authPrefix + key
	}
	req.Header.Set(hdr, authVal)
	if req.Header.Get("Accept") == "" {
		req.Header.Set("Accept", "application/json")
	}

	resp, err := client.Do(req)
	if err != nil {
		var sqe provider.SanitizedQuotaError
		if errors.As(err, &sqe) {
			return 0, "", nil, err
		}
		return 0, "", nil, provider.SanitizedMessageError{Message: "primary: transport error"}
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return 0, "", nil, provider.SanitizedMessageError{Message: "quota redirect blocked"}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return 0, "", nil, provider.SanitizedMessageError{Message: fmt.Sprintf("primary: HTTP %d", resp.StatusCode)}
	}
	rawBytes, err := io.ReadAll(io.LimitReader(resp.Body, maxQuotaResponseBytes))
	if err != nil {
		return 0, "", nil, provider.SanitizedMessageError{Message: "primary: parse error"}
	}
	scrubbed := secret.ScrubText(string(rawBytes), key)
	var data map[string]any
	dec := json.NewDecoder(bytes.NewReader([]byte(scrubbed)))
	dec.UseNumber()
	if err := dec.Decode(&data); err != nil {
		data = nil
	}
	return resp.StatusCode, scrubbed, data, nil
}

func buildQuotaOrigins(spec provider.ProviderSpec, rt ProviderRuntime, target provider.TargetContext) (map[string]struct{}, string) {
	origins := make(map[string]struct{})
	var defaultBase string
	add := func(raw string, prefer bool) {
		o := normalizedOrigin(raw)
		if o == "" {
			return
		}
		origins[o] = struct{}{}
		if defaultBase == "" || prefer {
			defaultBase = o
		}
	}
	add(spec.DefaultBaseURL, false)
	for _, k := range sortedEndpointKeys(spec.Endpoints) {
		add(spec.Endpoints[k].BaseURL, false)
	}
	if rt.QuotaProbe != nil {
		add(rt.QuotaProbe.Endpoint, false)
	}
	preferredTarget := false
	for _, k := range sortedStringKeys(target.Endpoints) {
		if o := normalizedOrigin(target.Endpoints[k]); o != "" {
			add(target.Endpoints[k], !preferredTarget)
			preferredTarget = true
		}
	}
	if target.BaseURL != "" {
		add(target.BaseURL, true)
	}
	return origins, defaultBase
}

func resolveQuotaAuth(spec provider.ProviderSpec, rt ProviderRuntime, target provider.TargetContext) (header, prefix string) {
	if rt.QuotaProbe != nil && rt.QuotaProbe.AuthHeader != "" {
		return rt.QuotaProbe.AuthHeader, rt.QuotaProbe.AuthPrefix
	}
	if target.Protocol != "" {
		if ep, ok := spec.Endpoints[target.Protocol]; ok && ep.AuthHeader != "" {
			return ep.AuthHeader, ep.AuthPrefix
		}
	}
	for _, k := range sortedEndpointKeys(spec.Endpoints) {
		if ep := spec.Endpoints[k]; ep.AuthHeader != "" {
			return ep.AuthHeader, ep.AuthPrefix
		}
	}
	return "", ""
}

func normalizedOrigin(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
		return ""
	}
	return strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Host)
}

func validateQuotaURL(rawURL, defaultBase string, allowedOrigins map[string]struct{}, allowPrivate bool) (*url.URL, error) {
	rawURL = strings.TrimSpace(rawURL)
	if strings.HasPrefix(rawURL, "/") {
		if defaultBase == "" {
			return nil, provider.SanitizedMessageError{Message: "invalid endpoint"}
		}
		rawURL = defaultBase + rawURL
	}
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.Fragment != "" {
		return nil, provider.SanitizedMessageError{Message: "invalid endpoint"}
	}
	host := strings.ToLower(u.Hostname())
	if !allowPrivate && isDisallowedHostname(host) {
		return nil, errQuotaSSRF
	}
	if ip := net.ParseIP(host); ip != nil && isBlockedIP(ip, allowPrivate) {
		return nil, errQuotaSSRF
	}
	o := strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Host)
	if len(allowedOrigins) == 0 {
		return nil, errQuotaSSRF
	}
	if _, ok := allowedOrigins[o]; !ok {
		return nil, errQuotaSSRF
	}
	return u, nil
}

func isDisallowedHostname(host string) bool {
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	return host == "" || host == "localhost" ||
		strings.HasSuffix(host, ".localhost") ||
		strings.HasSuffix(host, ".local") ||
		strings.HasSuffix(host, ".internal")
}

func isBlockedIP(ip net.IP, allowPrivate bool) bool {
	if ip == nil {
		return true
	}
	addr, ok := netip.AddrFromSlice(ip)
	if !ok {
		return true
	}
	addr = addr.Unmap()
	if !addr.IsValid() || addr.IsUnspecified() || addr.IsMulticast() {
		return true
	}
	// Link-local addresses (including 169.254.169.254 cloud metadata) are always blocked.
	if addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() {
		return true
	}
	if !allowPrivate {
		if addr.IsLoopback() || addr.IsPrivate() {
			return true
		}
		if addr.Is4() {
			b := addr.As4()
			if b[0] == 100 && b[1] >= 64 && b[1] <= 127 {
				return true
			}
		}
	}
	return false
}

func ssrfSafeQuotaClient(base *http.Client, allowPrivate bool) *http.Client {
	timeout := MaxQuotaProbeTimeout
	var tr http.RoundTripper
	if base != nil {
		if base.Timeout > 0 && base.Timeout < timeout {
			timeout = base.Timeout
		}
		tr = base.Transport
	}
	if tr == nil {
		tr = &http.Transport{
			Proxy: nil,
			DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				host, port, err := net.SplitHostPort(addr)
				if err != nil {
					return nil, errQuotaSSRF
				}
				if !allowPrivate && isDisallowedHostname(host) {
					return nil, errQuotaSSRF
				}
				ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
				if err != nil || len(ips) == 0 {
					return nil, provider.SanitizedMessageError{Message: "quota host resolution failed"}
				}
				var dialIP net.IP
				for _, ip := range ips {
					if isBlockedIP(ip.IP, allowPrivate) {
						return nil, errQuotaSSRF
					}
					if dialIP == nil {
						dialIP = ip.IP
					}
				}
				var d net.Dialer
				return d.DialContext(ctx, network, net.JoinHostPort(dialIP.String(), port))
			},
		}
	}
	return &http.Client{
		Timeout:   timeout,
		Transport: tr,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func sanitizePluginQuotaResult(m map[string]any, key string) api.RemoteQuotaJSON {
	var q api.RemoteQuotaJSON
	if s, ok := m["planTier"].(string); ok {
		q.PlanTier = provider.SafeLabel(secret.ScrubText(s, key))
	}
	if s, ok := m["balance"].(string); ok {
		q.Balance = provider.SafeLabel(secret.ScrubText(s, key))
	}
	if b, ok := m["extraUsageEnabled"].(bool); ok {
		q.ExtraUsageEnabled = &b
	}
	if pct, ok := provider.SafeNumber(m["usagePct"]); ok && pct >= 0 && pct <= 100 {
		q.UsagePct = &pct
	}
	q.ResetAt = provider.FlexStamp(m["resetAt"])
	q.ExpiresAt = provider.FlexStamp(m["expiresAt"])
	if rawWins, ok := m["windows"].([]any); ok {
		for _, item := range rawWins {
			wm, ok := item.(map[string]any)
			if !ok || wm == nil {
				continue
			}
			var w api.RemoteQuotaWindow
			if name, ok := wm["name"].(string); ok {
				w.Name = provider.SafeLabel(secret.ScrubText(name, key))
			}
			if w.Name == "" {
				continue
			}
			if scope, ok := wm["scope"].(string); ok {
				w.Scope = provider.SafeLabel(secret.ScrubText(scope, key))
			}
			if note, ok := wm["note"].(string); ok {
				w.Note = provider.SafeLabel(secret.ScrubText(note, key))
			}
			if pct, ok := provider.SafeNumber(wm["usagePct"]); ok && pct >= 0 && pct <= 100 {
				w.UsagePct = &pct
			}
			w.ResetAt = provider.FlexStamp(wm["resetAt"])
			if rawModels, ok := wm["models"].([]any); ok {
				for _, rm := range rawModels {
					if ms, ok := rm.(string); ok {
						if clean := provider.SafeLabel(secret.ScrubText(ms, key)); clean != "" {
							w.Models = append(w.Models, clean)
						}
					}
				}
			}
			q.Windows = append(q.Windows, w)
		}
	}
	if rawResets, ok := m["resets"].([]any); ok {
		for _, item := range rawResets {
			rm, ok := item.(map[string]any)
			if !ok || rm == nil {
				continue
			}
			scope, _ := rm["scope"].(string)
			scope = sanitizeResetScope(scope, key)
			if scope == "" {
				continue
			}
			// Drop provider-private fields (recordId, grantType, raw metadata);
			// only scope and expiresAt may enter RemoteQuotaJSON.
			q.Resets = append(q.Resets, api.RemoteResetCoupon{
				Scope:     scope,
				ExpiresAt: provider.FlexStamp(rm["expiresAt"]),
			})
		}
	}
	if errStr, ok := m["resetListError"].(string); ok {
		q.ResetListError = sanitizeResetError(errStr, key)
	}
	if n, ok := provider.SafeNumber(m["resetsRemaining"]); ok && n >= 0 && n <= math.MaxInt32 && n == math.Trunc(n) {
		q.ResetsRemaining = int(n)
	} else if len(q.Resets) > 0 {
		q.ResetsRemaining = len(q.Resets)
	}
	if exp := provider.FlexStamp(m["soonestResetExpiry"]); exp != nil {
		q.SoonestResetExpiry = exp
	} else {
		for _, cp := range q.Resets {
			if cp.ExpiresAt != nil && (q.SoonestResetExpiry == nil || cp.ExpiresAt.Before(*q.SoonestResetExpiry)) {
				q.SoonestResetExpiry = cp.ExpiresAt
			}
		}
	}
	return q
}

var resetScopePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,79}$`)

var allowedResetErrorStatus = regexp.MustCompile(`^HTTP ([1-5][0-9]{2})$`)

var allowedResetErrorReasons = map[string]bool{
	"timeout":                        true,
	"network error":                  true,
	"invalid response":               true,
	"unauthorized":                   true,
	"forbidden":                      true,
	"rate limited":                   true,
	"unavailable":                    true,
	"reset coupon list fetch failed": true,
	"transport error":                true,
	"parse error":                    true,
	"request error":                  true,
	"request failed":                 true,
}

func validResetScopeIdentifier(raw string) bool {
	return resetScopePattern.MatchString(raw)
}

func sanitizeResetScope(raw, key string) string {
	if !validResetScopeIdentifier(raw) {
		return ""
	}
	if key != "" && strings.Contains(raw, key) {
		return ""
	}
	if secret.ScrubText(raw, key) != raw || provider.LooksLikeToken(raw) {
		return ""
	}
	return raw
}

func sanitizeResetError(raw, key string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	const fallback = "reset coupon list fetch failed"
	if key != "" && strings.Contains(s, key) {
		return fallback
	}
	prefix := ""
	rest := s
	if idx := strings.Index(s, ": "); idx > 0 {
		cand := s[:idx]
		if !validResetScopeIdentifier(cand) || provider.LooksLikeToken(cand) {
			return fallback
		}
		prefix = cand + ": "
		rest = s[idx+2:]
	}
	if allowedResetErrorStatus.MatchString(rest) || allowedResetErrorReasons[rest] {
		return prefix + rest
	}
	return fallback
}

func parseResetCouponRecordID(v any, key string) json.Number {
	s, ok := v.(string)
	if !ok {
		return ""
	}
	raw := strings.TrimSpace(s)
	if raw == "" || len(raw) > 128 {
		return ""
	}
	if key != "" && strings.Contains(raw, key) {
		return ""
	}
	for _, r := range raw {
		if r < 0x20 || r == 0x7f {
			return ""
		}
	}
	return json.Number(raw)
}

func sanitizeGrantType(v any, key string) string {
	s, ok := v.(string)
	if !ok {
		return ""
	}
	s = strings.TrimSpace(s)
	if s == "" || len(s) > 64 {
		return ""
	}
	if key != "" && strings.Contains(s, key) {
		return ""
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return ""
		}
	}
	return s
}

func (m *pluginProviderModule) supportedResetScopes(provider.TargetContext) []string {
	if len(m.runtime.SupportedResetScopes) == 0 {
		return nil
	}
	return append([]string(nil), m.runtime.SupportedResetScopes...)
}

func (m *pluginProviderModule) openResetBrokerSession(target provider.TargetContext, c *http.Client, key string, maxFetches int, allowedMethods []string) (PackageRecord, map[string]any, *quotaProbeSession, error) {
	rec, cfg, err := m.manager.pluginConfigForCall(m.pluginID)
	if err != nil {
		return PackageRecord{}, nil, nil, provider.SanitizedMessageError{Message: "plugin is not enabled"}
	}
	if _, err := provider.ValidateQuotaBaseURL(target.BaseURL); err != nil {
		return PackageRecord{}, nil, nil, provider.SanitizedMessageError{Message: "invalid endpoint"}
	}
	for _, epURL := range target.Endpoints {
		if _, err := provider.ValidateQuotaBaseURL(epURL); err != nil {
			return PackageRecord{}, nil, nil, provider.SanitizedMessageError{Message: "invalid endpoint"}
		}
	}
	allowPrivate := hasPerm(rec.Permissions, "net:private")
	allowedOrigins, defaultBase := buildQuotaOrigins(m.spec, m.runtime, target)
	authHeader, authPrefix := resolveQuotaAuth(m.spec, m.runtime, target)
	sess := &quotaProbeSession{
		pluginID:       rec.ID,
		client:         ssrfSafeQuotaClient(c, allowPrivate),
		key:            key,
		allowedOrigins: allowedOrigins,
		defaultBase:    defaultBase,
		allowPrivate:   allowPrivate,
		authHeader:     authHeader,
		authPrefix:     authPrefix,
		maxFetches:     maxFetches,
		allowedMethods: allowedMethods,
	}
	return rec, cfg, sess, nil
}

func (m *pluginProviderModule) listResetCoupons(ctx context.Context, c *http.Client, target provider.TargetContext, key string) ([]provider.ResetCoupon, error) {
	if len(m.runtime.SupportedResetScopes) == 0 {
		return nil, provider.SanitizedMessageError{Message: "plan does not support reset coupons"}
	}
	rec, cfg, sess, err := m.openResetBrokerSession(target, c, key, maxQuotaFetchesPerProbe, []string{http.MethodGet})
	if err != nil {
		return nil, err
	}
	callCtx, cancel := context.WithTimeout(ctx, MaxQuotaProbeTimeout)
	defer cancel()
	if err := m.manager.ensureHost(); err != nil {
		return nil, provider.SanitizedMessageError{Message: "plugin host unavailable"}
	}
	callID, err := m.manager.newQuotaSession(sess)
	if err != nil {
		return nil, provider.SanitizedMessageError{Message: "reset session unavailable"}
	}
	defer m.manager.deleteQuotaSession(callID)

	msg := map[string]any{
		"type":        "provider.reset.list",
		"package":     rec.ID,
		"providerId":  m.spec.ID,
		"quotaCallId": callID,
		"target":      sanitizeTargetContext(target),
	}

	var reply map[string]any
	for attempt := 0; ; attempt++ {
		if err := m.manager.activateWithTimeout(callCtx, rec, cfg, MaxQuotaProbeTimeout); err != nil {
			if !errors.Is(err, context.Canceled) {
				_ = m.manager.terminate(rec.ID)
			}
			return nil, provider.SanitizedMessageError{Message: "reset coupon list fetch failed"}
		}
		reply, err = m.manager.roundTrip(callCtx, msg, MaxQuotaProbeTimeout)
		if err != nil {
			if !errors.Is(err, context.Canceled) {
				_ = m.manager.terminate(rec.ID)
			}
			if last := sess.getLastErr(); last != "" {
				return nil, provider.SanitizedMessageError{Message: last}
			}
			return nil, provider.SanitizedMessageError{Message: "reset coupon list timed out"}
		}
		errMsg, _ := reply["error"].(string)
		if attempt == 0 && (errMsg == "plugin is not active" || errMsg == "plugin exited") {
			m.manager.forget(rec.ID)
			continue
		}
		if errMsg != "" {
			if last := sess.getLastErr(); last != "" {
				return nil, provider.SanitizedMessageError{Message: last}
			}
			return nil, provider.SanitizedMessageError{Message: "reset coupon list fetch failed"}
		}
		break
	}

	rawList, ok := reply["result"].([]any)
	if !ok {
		return nil, provider.SanitizedMessageError{Message: "invalid reset coupon list"}
	}
	out := make([]provider.ResetCoupon, 0, len(rawList))
	for _, item := range rawList {
		cm, ok := item.(map[string]any)
		if !ok || cm == nil {
			continue
		}
		rawScope, _ := cm["scope"].(string)
		scope := sanitizeResetScope(rawScope, key)
		if scope == "" {
			continue
		}
		recordID := parseResetCouponRecordID(cm["recordId"], key)
		if recordID == "" {
			continue
		}
		out = append(out, provider.ResetCoupon{
			Scope:     scope,
			RecordID:  recordID,
			GrantType: sanitizeGrantType(cm["grantType"], key),
			ExpiresAt: provider.FlexStamp(cm["expiresAt"]),
		})
	}
	return out, nil
}

func (m *pluginProviderModule) useResetCouponWithRequestID(ctx context.Context, c *http.Client, target provider.TargetContext, key string, cp provider.ResetCoupon, requestID string) error {
	if len(m.runtime.SupportedResetScopes) == 0 {
		return provider.SanitizedMessageError{Message: "plan does not support reset coupons"}
	}
	if strings.TrimSpace(requestID) == "" {
		return provider.SanitizedMessageError{Message: "request id unavailable"}
	}
	if cp.RecordID == "" {
		return provider.SanitizedMessageError{Message: "coupon is missing its provider identifier"}
	}
	rec, cfg, sess, err := m.openResetBrokerSession(target, c, key, 1, []string{http.MethodPost})
	if err != nil {
		return err
	}
	callCtx, cancel := context.WithTimeout(ctx, MaxQuotaProbeTimeout)
	defer cancel()
	if err := m.manager.ensureHost(); err != nil {
		return provider.SanitizedMessageError{Message: "plugin host unavailable"}
	}
	callID, err := m.manager.newQuotaSession(sess)
	if err != nil {
		return provider.SanitizedMessageError{Message: "reset session unavailable"}
	}
	defer m.manager.deleteQuotaSession(callID)

	couponPayload := map[string]any{
		"scope":    cp.Scope,
		"recordId": string(cp.RecordID),
	}
	if cp.GrantType != "" {
		couponPayload["grantType"] = cp.GrantType
	}
	if cp.ExpiresAt != nil {
		couponPayload["expiresAt"] = cp.ExpiresAt.UTC().Format(time.RFC3339)
	}
	msg := map[string]any{
		"type":        "provider.reset.redeem",
		"package":     rec.ID,
		"providerId":  m.spec.ID,
		"quotaCallId": callID,
		"target":      sanitizeTargetContext(target),
		"coupon":      couponPayload,
		"requestId":   requestID,
	}

	var reply map[string]any
	for attempt := 0; ; attempt++ {
		if err := m.manager.activateWithTimeout(callCtx, rec, cfg, MaxQuotaProbeTimeout); err != nil {
			if !errors.Is(err, context.Canceled) {
				_ = m.manager.terminate(rec.ID)
			}
			return provider.SanitizedMessageError{Message: "reset request failed"}
		}
		reply, err = m.manager.roundTrip(callCtx, msg, MaxQuotaProbeTimeout)
		if err != nil {
			if !errors.Is(err, context.Canceled) {
				_ = m.manager.terminate(rec.ID)
			}
			if last := sess.getLastErr(); last != "" {
				return provider.SanitizedMessageError{Message: last}
			}
			return provider.SanitizedMessageError{Message: "reset request timed out"}
		}
		errMsg, _ := reply["error"].(string)
		// Never retry a redemption once any brokered HTTP fetch has started.
		if attempt == 0 && sess.fetchCount() == 0 && (errMsg == "plugin is not active" || errMsg == "plugin exited") {
			m.manager.forget(rec.ID)
			continue
		}
		if errMsg != "" {
			if last := sess.getLastErr(); last != "" {
				return provider.SanitizedMessageError{Message: last}
			}
			return provider.SanitizedMessageError{Message: "reset rejected by provider"}
		}
		break
	}

	fetches, lastStatus, lastErr := sess.fetchOutcome()
	if lastErr != "" {
		return provider.SanitizedMessageError{Message: lastErr}
	}
	if fetches != 1 {
		return provider.SanitizedMessageError{Message: "reset redemption could not be verified"}
	}
	if lastStatus < 200 || lastStatus >= 300 {
		return provider.SanitizedMessageError{Message: "reset rejected by provider"}
	}

	result, ok := reply["result"].(map[string]any)
	if !ok || result == nil {
		return provider.SanitizedMessageError{Message: "invalid reset response"}
	}
	redeemed, ok := result["redeemed"].(bool)
	if !ok || !redeemed {
		return provider.SanitizedMessageError{Message: "reset rejected by provider"}
	}
	return nil
}

func lookupJSONField(root map[string]any, path string) any {
	var cur any = root
	for _, seg := range strings.Split(strings.TrimSpace(path), ".") {
		if seg == "" {
			continue
		}
		obj, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		cur = obj[seg]
	}
	if num, ok := cur.(json.Number); ok {
		if f, err := num.Float64(); err == nil {
			return f
		}
	}
	return cur
}

func sortedEndpointKeys(m map[string]provider.EndpointDefault) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func sortedStringKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
