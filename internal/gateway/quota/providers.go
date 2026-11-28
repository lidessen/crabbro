package quota

import (
	"context"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/lidessen/crabbro/internal/gateway/config"
	gatewayprovider "github.com/lidessen/crabbro/internal/gateway/provider"
	publicquota "github.com/lidessen/crabbro/pkg/quota"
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

// providerNoQuota lists plan-name fragments that must never resolve to a
// quota provider. "zenmux-jev" is a Jev-protocol relay whose key
// (zenmux_jev_api_key) has no Zenmux management scope: substring-matching it
// as "zenmux" would drive a guaranteed-403 request against the management
// subscription endpoint on every sync and mark the plan stale. Plans without
// a provider are skipped by the syncer instead.
func provider(p *config.Plan) string {
	if auth := p.EffectiveAuth(); auth != nil && auth.Kind == gatewayprovider.OAuthSIWC {
		return ""
	}
	return publicquota.ResolveProvider(p.ID, p.Credential)
}

// zcodeBase returns the API origin used for BigModel quota and reset endpoints,
// honoring the first usable plan endpoint base URL override.
func zcodeBase(p *config.Plan) string {
	endpoint := "https://open.bigmodel.cn"
	for _, ep := range p.Endpoints {
		if ep != nil {
			if u, e := url.Parse(ep.BaseURL); e == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Host != "" && u.User == nil {
				endpoint = u.Scheme + "://" + u.Host
				break
			}
		}
	}
	return endpoint
}

// xiaomiQuotaURL returns the Xiaomi MiMo Token Plan quota endpoint. The
// default is the CN token-plan origin; a plan that pins an openai-chat or
// openai-responses endpoint on another token-plan-*.xiaomimimo.com host
// (regional or private deployment) keeps that scheme and host.
func xiaomiQuotaURL(p *config.Plan) string {
	for _, proto := range []string{config.ProtocolOpenAIChat, config.ProtocolOpenAIResponses} {
		ep := p.Endpoints[proto]
		if ep == nil {
			continue
		}
		u, err := url.Parse(ep.BaseURL)
		if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
			continue
		}
		host := strings.ToLower(u.Hostname())
		if !strings.HasPrefix(host, "token-plan-") || !strings.HasSuffix(host, ".xiaomimimo.com") {
			continue
		}
		return u.Scheme + "://" + u.Host + "/v1/platform/token_plan"
	}
	return "https://token-plan-cn.xiaomimimo.com/v1/platform/token_plan"
}

func fetch(ctx context.Context, c *http.Client, p *config.Plan, key string) (RemoteQuota, error) {
	kind := provider(p)
	var base string
	switch kind {
	case "zcode":
		base = zcodeBase(p)
	case "xiaomi":
		base = xiaomiQuotaURL(p)
	}
	return publicquota.Probe(ctx, c, publicquota.Spec{Provider: kind, BaseURL: base}, key)
}
