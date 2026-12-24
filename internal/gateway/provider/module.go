package provider

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"time"

	"github.com/lidessen/crabbro/pkg/api"
)

const (
	ScopeFiveHour = "fiveHour"
	ScopeWeekly   = "weekly"
)

type TargetContext struct {
	ProviderID    string
	PlanID        string
	CredentialRef string
	Protocol      string
	BaseURL       string
	Endpoints     map[string]string
	Model         string
}
type Module interface{ Spec() ProviderSpec }
type Matcher interface{ Match(TargetContext) bool }
type RequestAdapter interface {
	AdaptRequest(TargetContext, []byte) ([]byte, error)
}

// AttemptState holds per-request mutable state shared across retry attempts.
type AttemptState struct {
	mu     sync.Mutex
	values map[string]any
}

// Get retrieves a value previously stored for the current request.
func (s *AttemptState) Get(key string) (any, bool) {
	if s == nil {
		return nil, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.values == nil {
		return nil, false
	}
	v, ok := s.values[key]
	return v, ok
}

// Set stores a value in the request-scoped attempt state.
func (s *AttemptState) Set(key string, val any) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.values == nil {
		s.values = make(map[string]any)
	}
	s.values[key] = val
}

// GetString retrieves a string value from the request-scoped attempt state.
func (s *AttemptState) GetString(key string) string {
	v, ok := s.Get(key)
	if !ok {
		return ""
	}
	str, _ := v.(string)
	return str
}

// SetString stores a string value in the request-scoped attempt state.
func (s *AttemptState) SetString(key, val string) {
	s.Set(key, val)
}

// AttemptContext carries read-only request and target metadata into AttemptAdapter.
type AttemptContext struct {
	Target          TargetContext
	IngressProtocol string
	Action          string
	Method          string
	TargetPath      string
	SessionKey      string
	IngressHeaders  http.Header
	State           *AttemptState
}

// AttemptInput holds the mutable outbound headers and body for one upstream attempt.
type AttemptInput struct {
	Headers http.Header
	Body    []byte
}

// AttemptAdapter mutates outbound attempt headers and body without access to
// raw secrets, protected auth/framing headers, target URL host/scheme, or response streams.
type AttemptAdapter interface {
	AdaptAttempt(ctx AttemptContext, req *AttemptInput) error
}
type QuotaProber interface {
	ProbeQuota(context.Context, *http.Client, TargetContext, string) (api.RemoteQuotaJSON, error)
}
type ResetCoupon struct {
	Scope     string
	RecordID  json.Number
	GrantType string
	ExpiresAt *time.Time
}
type ResetRedeemer interface {
	ListResetCoupons(context.Context, *http.Client, TargetContext, string) ([]ResetCoupon, error)
	UseResetCoupon(context.Context, *http.Client, TargetContext, string, ResetCoupon) error
}

// ResetRequestIDRedeemer is an optional extension of ResetRedeemer that
// receives a core-generated RFC 4122 UUID requestId for single-shot redemption.
type ResetRequestIDRedeemer interface {
	ResetRedeemer
	UseResetCouponWithRequestID(context.Context, *http.Client, TargetContext, string, ResetCoupon, string) error
}

// NewResetRequestID returns a random RFC 4122 v4 UUID for one redemption attempt.
func NewResetRequestID() (string, error) {
	return newRequestID()
}

// ResetScopeProvider declares the reset scopes supported by a redeemer for
// a target, independently of its current coupon inventory.
type ResetScopeProvider interface {
	SupportedResetScopes(TargetContext) []string
}

type SanitizedQuotaError interface {
	error
	SanitizedQuotaError() string
}
type SpecModule struct{ ProviderSpec }

func (m SpecModule) Spec() ProviderSpec { return clone(m.ProviderSpec) }
