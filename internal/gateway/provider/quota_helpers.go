package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/lidessen/crabbro/pkg/api"
)

var safeLabel = regexp.MustCompile(`^[A-Za-z0-9 $.,_+%-]{1,80}$`)
var tokenLabel = regexp.MustCompile(`(?i)[a-f0-9]{16,}|[a-z0-9_-]{24,}`)

func safe(s string) string {
	if !safeLabel.MatchString(s) || tokenLabel.MatchString(s) || strings.Contains(s, "@") || strings.Contains(s, "/Users/") {
		return ""
	}
	return s
}
func number(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, !math.IsNaN(x) && !math.IsInf(x, 0)
	case string:
		n, e := strconv.ParseFloat(x, 64)
		return n, e == nil && !math.IsNaN(n) && !math.IsInf(n, 0)
	}
	return 0, false
}
func timestamp(v any) *time.Time {
	var t time.Time
	switch x := v.(type) {
	case float64:
		if x > 0 {
			t = time.UnixMilli(int64(x)).UTC()
		}
	case string:
		if n, e := strconv.ParseInt(x, 10, 64); e == nil && n > 0 {
			t = time.UnixMilli(n).UTC()
		} else {
			t, _ = time.Parse(time.RFC3339, x)
		}
	}
	if t.IsZero() {
		return nil
	}
	return &t
}

// shanghaiZone is the fixed +08:00 offset BigModel reports wall-clock times
// in ("2006-01-02 15:04:05" strings without a zone designator).
var shanghaiZone = time.FixedZone("Asia/Shanghai", 8*60*60)

// shanghaiStamp parses a naive "2006-01-02 15:04:05" wall-clock string
// reported in Asia/Shanghai local time and normalizes it to UTC.
func shanghaiStamp(v string) *time.Time {
	raw := strings.TrimSpace(v)
	if raw == "" {
		return nil
	}
	t, err := time.ParseInLocation("2006-01-02 15:04:05", raw, shanghaiZone)
	if err != nil || t.IsZero() {
		return nil
	}
	u := t.UTC()
	return &u
}

// fetchFailure is the only provider error shape that may cross the quota
// boundary. It records a request stage class and HTTP status, never a URL,
// header, credential, or response body.
type fetchFailure struct {
	class  string // request | transport | http | parse
	status int
}

func (e *fetchFailure) Error() string {
	switch e.class {
	case "http":
		if e.status == http.StatusUnauthorized || e.status == http.StatusForbidden {
			return fmt.Sprintf("endpoint requires session auth or rejected credentials (HTTP %d)", e.status)
		}
		if e.status > 0 {
			return fmt.Sprintf("provider request failed (HTTP %d)", e.status)
		}
		return "provider request failed"
	case "transport":
		return "request failed"
	case "parse":
		return "invalid provider response"
	default:
		return "invalid endpoint"
	}
}

// fetchError is the sanitized, stage-attributed diagnostic stored in
// RemoteQuota.LastError when a sync attempt fails.
type FetchError struct {
	Stage  string // primary | fallback
	Kind   string // request | transport | http | parse
	Status int
}

func (e *FetchError) Error() string {
	stage := e.Stage
	if stage == "" {
		stage = "primary"
	}
	switch e.Kind {
	case "http":
		if e.Status > 0 {
			return fmt.Sprintf("%s: HTTP %d", stage, e.Status)
		}
		return stage + ": HTTP error"
	case "transport":
		return stage + ": transport error"
	case "parse":
		return stage + ": parse error"
	default:
		return stage + ": request error"
	}
}

// syncFetchError combines the primary and legacy fallback diagnostics so a
// stale minimax-cn snapshot says which stage failed and why.
type SyncFetchError struct {
	Primary  *FetchError
	Fallback *FetchError
}

func (e *SyncFetchError) Error() string {
	parts := make([]string, 0, 2)
	if e.Primary != nil {
		parts = append(parts, e.Primary.Error())
	}
	if e.Fallback != nil {
		parts = append(parts, e.Fallback.Error())
	}
	return "quota sync failed (" + strings.Join(parts, "; ") + ")"
}

func stageFetchError(stage string, err error) *FetchError {
	if err == nil {
		return nil
	}
	var ff *fetchFailure
	if errors.As(err, &ff) {
		return &FetchError{Stage: stage, Kind: ff.class, Status: ff.status}
	}
	return &FetchError{Stage: stage, Kind: "parse"}
}

func parseFetchError(stage string) *FetchError {
	return &FetchError{Stage: stage, Kind: "parse"}
}

func object(v any) map[string]any { m, _ := v.(map[string]any); return m }
func percent(used, cap any) *float64 {
	u, ok := number(used)
	c, ok2 := number(cap)
	if !ok || !ok2 || c <= 0 || u < 0 {
		return nil
	}
	n := math.Min(100, u/c*100)
	return &n
}

// Spec identifies a provider and optionally overrides its API origin. BaseURL
// must be an HTTP(S) origin without user information; path components are ignored.
type Spec struct {
	Provider string
	BaseURL  string
}

// ResolveProvider applies the gateway's provider matching and exclusions.
func ResolveProvider(id, credential string) string {
	s := strings.ToLower(id + " " + credential)
	if strings.Contains(s, "zenmux-jev") {
		return ""
	}
	for _, n := range []string{"zcode", "commandcode", "vercel", "deepseek", "kimi-code-cn", "minimax-cn", "opencode-go", "zenmux", "xiaomi"} {
		if strings.Contains(s, n) {
			return n
		}
	}
	return ""
}

func origin(base string) string {
	u, err := url.Parse(base)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

func overrideOrigin(endpoint, base string) string {
	if base == "" {
		return endpoint
	}
	u, err := url.Parse(endpoint)
	if err != nil {
		return endpoint
	}
	return base + u.RequestURI()
}

type RemoteQuota = api.RemoteQuotaJSON
type QuotaWindow = api.RemoteQuotaWindow
type remoteResetCoupon = api.RemoteResetCoupon

func fetchJSON(ctx context.Context, client *http.Client, endpoint, key string, bearer bool) (map[string]any, error) {
	req, e := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if e != nil {
		return nil, &fetchFailure{class: "request"}
	}
	if bearer {
		key = "Bearer " + key
	}
	req.Header.Set("Authorization", key)
	req.Header.Set("Accept", "application/json")
	resp, e := client.Do(req)
	if e != nil {
		return nil, &fetchFailure{class: "transport"}
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &fetchFailure{class: "http", status: resp.StatusCode}
	}
	var m map[string]any
	dec := json.NewDecoder(io.LimitReader(resp.Body, 1<<20))
	if dec.Decode(&m) != nil || m == nil {
		return nil, &fetchFailure{class: "parse"}
	}
	return m, nil
}
func envelope(m map[string]any) (map[string]any, error) {
	n, ok := number(m["code"])
	if !ok || (n != 0 && n != 200) {
		return nil, errors.New("provider request failed")
	}
	d := object(m["data"])
	if d == nil {
		return nil, errors.New("invalid provider response")
	}
	return d, nil
}

// MiniMax token-plan endpoints (mirroring the opencode-minimax-auth
// reference): remains_percent is primary; older deployments only serve the
// legacy coding_plan document with count fields.
const (
	minimaxRemainsPercent = "https://www.minimaxi.com/backend/account/token_plan/remains_percent"
	minimaxLegacyRemains  = "https://www.minimaxi.com/v1/api/openplatform/coding_plan/remains"
)

type quotaParser func(context.Context, *http.Client, string, string, map[string]any) (RemoteQuota, error)

func probeEndpoint(ctx context.Context, c *http.Client, target TargetContext, key, endpoint string, bearer, requireWindows bool, parse quotaParser) (RemoteQuota, error) {
	if c == nil {
		c = DefaultQuotaHTTPClient()
	}
	base, err := ValidateQuotaBaseURL(target.BaseURL)
	if err != nil {
		return RemoteQuota{}, err
	}
	endpoint = overrideOrigin(endpoint, base)
	m, err := fetchJSON(ctx, c, endpoint, key, bearer)
	if err != nil {
		return RemoteQuota{}, &SyncFetchError{Primary: stageFetchError("primary", err)}
	}
	q, err := parse(ctx, c, endpoint, key, m)
	if err != nil {
		return q, err
	}
	if requireWindows && len(q.Windows) == 0 {
		return q, &SyncFetchError{Primary: parseFetchError("primary")}
	}
	FinalizeQuotaWindows(&q)
	return q, nil
}

func (e *fetchFailure) SanitizedQuotaError() string { return e.Error() }

type FetchFailure = fetchFailure

func (e *SyncFetchError) SanitizedQuotaError() string { return e.Error() }

type SanitizedMessageError struct{ Message string }

func (e SanitizedMessageError) Error() string               { return e.Message }
func (e SanitizedMessageError) SanitizedQuotaError() string { return e.Message }
func SafeLabel(s string) string                             { return safe(s) }
func SafeNumber(v any) (float64, bool)                      { return number(v) }
func ParseTimestamp(v any) *time.Time                       { return timestamp(v) }
func ParseShanghaiStamp(v string) *time.Time                { return shanghaiStamp(v) }
func FlexStamp(v any) *time.Time                            { return flexStamp(v) }
func QuotaOrigin(base string) string                        { return origin(base) }
func OverrideQuotaOrigin(endpoint, base string) string      { return overrideOrigin(endpoint, base) }
func ValidateQuotaBaseURL(base string) (string, error) {
	o := origin(base)
	if base != "" && o == "" {
		return "", errors.New("invalid endpoint")
	}
	return o, nil
}
func DefaultQuotaHTTPClient() *http.Client {
	return &http.Client{Timeout: 8 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}
func FetchQuotaJSON(ctx context.Context, c *http.Client, endpoint, key string, bearer bool) (map[string]any, error) {
	if c == nil {
		c = DefaultQuotaHTTPClient()
	}
	return fetchJSON(ctx, c, endpoint, key, bearer)
}
func QuotaObject(v any) map[string]any                    { return object(v) }
func QuotaPercent(used, cap any) *float64                 { return percent(used, cap) }
func StageFetchError(stage string, err error) *FetchError { return stageFetchError(stage, err) }
func ParseFetchError(stage string) *FetchError            { return parseFetchError(stage) }
func FinalizeQuotaWindows(q *api.RemoteQuotaJSON)         { finalizeMiniMaxQuota(q) }

// flexStamp parses provider timestamps that may be epoch milliseconds,
// RFC3339 strings, or naive "2006-01-02 15:04:05" wall-clock strings
// reported in Asia/Shanghai (the zone MiniMax reports without a designator).
func flexStamp(v any) *time.Time {
	if s, ok := v.(string); ok {
		if t := shanghaiStamp(s); t != nil {
			return t
		}
	}
	return timestamp(v)
}
