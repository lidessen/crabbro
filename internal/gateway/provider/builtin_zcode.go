package provider

import (
	"math"
	"strings"
	"time"

	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/lidessen/crabbro/internal/gateway/protocol"
	"github.com/lidessen/crabbro/pkg/api"
	"io"
	"net/http"
	"net/url"
	"sort"
)

type zcodeModule struct{}

func (zcodeModule) Spec() ProviderSpec {
	return ProviderSpec{
		ID:                "zcode",
		DisplayName:       "Zcode",
		DefaultEndpoints:  []string{protocol.ProtocolAnthropic, protocol.ProtocolOpenAIChat},
		DefaultModels:     []string{"glm-4.7", "glm-5.4"},
		PluginAuthMethods: []AuthMethodSpec{{Kind: APIKey}},
		Endpoints: map[string]EndpointDefault{
			protocol.ProtocolAnthropic:  {BaseURL: "https://open.bigmodel.cn/api/anthropic", APIVersion: "2023-06-01"},
			protocol.ProtocolOpenAIChat: {BaseURL: "https://open.bigmodel.cn/api/coding/paas/v4"},
		},
		Models: map[string]ModelDefault{
			"glm-4.7": {
				Endpoints:       []string{protocol.ProtocolAnthropic, protocol.ProtocolOpenAIChat},
				Tier:            "strong",
				CodingScore:     float64Ptr(0.85),
				ContextWindow:   200000,
				MaxOutputTokens: 16384,
				Capabilities: CapabilitiesPatch{
					Tools:            boolPtr(true),
					Vision:           boolPtr(false),
					Thinking:         boolPtr(true),
					StructuredOutput: boolPtr(true),
					PromptCache:      boolPtr(true),
				},
			},
			"glm-5.4": {
				Tier:            "frontier",
				CodingScore:     float64Ptr(0.89),
				ContextWindow:   200000,
				MaxOutputTokens: 16384,
				Capabilities:    fullCapabilities(),
			},
			"glm-5.3-flash": {
				Tier:          "strong",
				CodingScore:   float64Ptr(0.87),
				ContextWindow: 200000,
				Capabilities:  fullCapabilities(),
			},
		},
	}
}
func (zcodeModule) Match(t TargetContext) bool { return matchName(t, "zcode") }
func zcodeBase(t TargetContext) string {
	if t.BaseURL != "" {
		return t.BaseURL
	}
	keys := make([]string, 0, len(t.Endpoints))
	for k := range t.Endpoints {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if o := origin(t.Endpoints[k]); o != "" {
			return o
		}
	}
	return "https://open.bigmodel.cn"
}
func (zcodeModule) ProbeQuota(c context.Context, h *http.Client, t TargetContext, k string) (api.RemoteQuotaJSON, error) {
	t.BaseURL = zcodeBase(t)
	return probeEndpoint(c, h, t, k, "https://open.bigmodel.cn/api/monitor/usage/quota/limit", false, false, parseZcodeQuota)
}
func (zcodeModule) ListResetCoupons(c context.Context, h *http.Client, t TargetContext, k string) ([]ResetCoupon, error) {
	if h == nil {
		h = DefaultQuotaHTTPClient()
	}
	base, e := ValidateQuotaBaseURL(zcodeBase(t))
	if e != nil {
		return nil, e
	}
	list, e := listResetCoupons(c, h, base, k)
	if e != nil {
		return nil, e
	}
	out := make([]ResetCoupon, 0, len(list))
	for _, v := range list {
		out = append(out, ResetCoupon{v.scope, v.recordID, v.grantType, v.expiresAt})
	}
	return out, nil
}
func (zcodeModule) UseResetCoupon(c context.Context, h *http.Client, t TargetContext, k string, cp ResetCoupon) error {
	if h == nil {
		h = DefaultQuotaHTTPClient()
	}
	base, e := ValidateQuotaBaseURL(zcodeBase(t))
	if e != nil {
		return e
	}
	return useResetCoupon(c, h, base, k, resetCoupon{cp.Scope, cp.RecordID, cp.GrantType, cp.ExpiresAt})
}

type resetUseResponse struct {
	Code    int    `json:"code"`
	Success bool   `json:"success"`
	Data    any    `json:"data"`
	Message string `json:"msg"`
}

// useResetCoupon redeems exactly one coupon with a unique request id.
// Any transport or envelope ambiguity is returned as an error: callers fail
// closed (no blind retry) so a coupon can never be spent twice.
func useResetCoupon(ctx context.Context, c *http.Client, base, key string, cp resetCoupon) error {
	u, err := url.Parse(base + "/api/biz/customer-package-reset/use")
	if err != nil || u.Host == "" {
		return errors.New("invalid endpoint")
	}
	requestID, err := newRequestID()
	if err != nil {
		return errors.New("request id unavailable")
	}
	if cp.recordID == "" {
		return errors.New("coupon is missing its provider identifier")
	}
	body, err := json.Marshal(map[string]any{
		"targetType": "PERSONAL",
		"resetType":  resetTypeForScope(cp.scope),
		"recordId":   cp.recordID,
		"grantType":  cp.grantType,
		"requestId":  requestID,
	})
	if err != nil {
		return errors.New("invalid reset request")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), bytes.NewReader(body))
	if err != nil {
		return errors.New("invalid endpoint")
	}
	req.Header.Set("Authorization", key)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := c.Do(req)
	if err != nil {
		return errors.New("reset request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("reset rejected (status %d)", resp.StatusCode)
	}
	var out resetUseResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out); err != nil {
		return errors.New("invalid reset response")
	}
	// Verified success requires the documented envelope. Anything else is
	// treated as not-redeemed so the normal cooling/failover path stays in
	// charge instead of guessing.
	if out.Code != 200 || !out.Success {
		return errors.New("reset rejected by provider")
	}
	return nil
}

// newRequestID returns a random RFC 4122-shaped identifier for one /use call.
func newRequestID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	s := hex.EncodeToString(b[:])
	return s[0:8] + "-" + s[8:12] + "-" + s[12:16] + "-" + s[16:20] + "-" + s[20:32], nil
}

func parseZcodeQuota(ctx context.Context, c *http.Client, endpoint, key string, m map[string]any) (RemoteQuota, error) {
	var q RemoteQuota
	d, err := envelope(m)
	if err != nil {
		return q, &SyncFetchError{Primary: parseFetchError("primary")}
	}
	if s, ok := d["level"].(string); ok {
		q.PlanTier = safe(s)
		if key != "" && strings.Contains(q.PlanTier, key) {
			q.PlanTier = ""
		}
	}
	list, _ := d["limits"].([]any)
	for _, item := range list {
		w := object(item)
		unit, _ := number(w["unit"])
		name := ""
		if unit == 3 {
			name = "5 hours"
		}
		if unit == 6 {
			name = "Weekly"
		}
		if name == "" {
			continue
		}
		var pct *float64
		if u, ok := number(w["usage"]); ok && u > 0 {
			if rem, ok := number(w["remaining"]); ok {
				pct = percent(math.Max(0, u-rem), u)
			}
		}
		if pct == nil {
			if v, ok := number(w["percentage"]); ok && v >= 0 && v <= 100 {
				pct = &v
			}
		}
		q.Windows = append(q.Windows, QuotaWindow{Name: name, UsagePct: pct, ResetAt: timestamp(w["nextResetTime"])})
	}
	coupons, err := listResetCoupons(ctx, c, strings.TrimSuffix(endpoint, "/api/monitor/usage/quota/limit"), key)
	if err != nil {
		return q, &SyncFetchError{Primary: &FetchError{Stage: "primary", Kind: "request"}}
	}
	now := time.Now()
	for _, cp := range coupons {
		if cp.expiresAt != nil && !cp.expiresAt.After(now) {
			continue
		}
		q.Resets = append(q.Resets, remoteResetCoupon{Scope: cp.scope, ExpiresAt: cp.expiresAt})
		q.ResetsRemaining++
		if cp.expiresAt != nil && (q.SoonestResetExpiry == nil || cp.expiresAt.Before(*q.SoonestResetExpiry)) {
			q.SoonestResetExpiry = cp.expiresAt
		}
	}
	return q, nil
}

type resetEntry struct {
	RecordID   json.Number `json:"recordId"`
	GrantType  string      `json:"grantType"`
	ExpiresAt  string      `json:"expiresAt"`
	ExpireTime string      `json:"expireTime"`
	Available  bool        `json:"available"`
}

type resetListEnvelope struct {
	Code    int   `json:"code"`
	Success *bool `json:"success"`
	Data    *struct {
		FiveHourResets []resetEntry `json:"fiveHourResets"`
		WeekResets     []resetEntry `json:"weekResets"`
	} `json:"data"`
}

type resetCoupon struct {
	scope     string // "fiveHour" | "weekly"
	recordID  json.Number
	grantType string
	expiresAt *time.Time
}

// resetTypeForScope maps an internal scope onto the provider reset type.
func resetTypeForScope(scope string) string {
	if scope == "weekly" {
		return "WEEK"
	}
	return "FIVE_HOUR"
}

// windowNameForScope maps an internal scope onto the sanitized window name
// reported by provider quota snapshots.
func windowNameForScope(scope string) string {
	if scope == "weekly" {
		return "Weekly"
	}
	return "5 hours"
}

// couponExpiry normalizes one entry's expiry, preferring an explicit
// expiresAt and falling back to the naive Asia/Shanghai expireTime string.
func couponExpiry(e resetEntry) *time.Time {
	if exp := timestamp(e.ExpiresAt); exp != nil {
		return exp
	}
	return shanghaiStamp(e.ExpireTime)
}

// listResetCoupons performs a fresh read of the provider reset-coupon list.
func listResetCoupons(ctx context.Context, c *http.Client, base, key string) ([]resetCoupon, error) {
	u, err := url.Parse(base + "/api/biz/customer-package-reset/list")
	if err != nil || u.Host == "" {
		return nil, errors.New("invalid endpoint")
	}
	q := u.Query()
	q.Set("targetType", "PERSONAL")
	u.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, errors.New("invalid endpoint")
	}
	req.Header.Set("Authorization", key)
	req.Header.Set("Accept", "application/json")
	resp, err := c.Do(req)
	if err != nil {
		return nil, errors.New("request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, errors.New("provider request failed")
	}
	var env resetListEnvelope
	dec := json.NewDecoder(io.LimitReader(resp.Body, 1<<20))
	dec.UseNumber()
	if err := dec.Decode(&env); err != nil || env.Data == nil {
		return nil, errors.New("invalid provider response")
	}
	if env.Code != 0 && env.Code != 200 {
		return nil, errors.New("provider request failed")
	}
	var out []resetCoupon
	groups := []struct {
		scope   string
		entries []resetEntry
	}{
		{"fiveHour", env.Data.FiveHourResets},
		{"weekly", env.Data.WeekResets},
	}
	for _, group := range groups {
		for _, e := range group.entries {
			if !e.Available {
				continue
			}
			grant := e.GrantType
			if grant == "" {
				grant = "DIRECT"
			}
			out = append(out, resetCoupon{scope: group.scope, recordID: e.RecordID, grantType: grant, expiresAt: couponExpiry(e)})
		}
	}
	return out, nil
}
