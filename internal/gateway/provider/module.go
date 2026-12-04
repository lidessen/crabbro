package provider

import (
	"context"
	"encoding/json"
	"github.com/lidessen/crabbro/pkg/api"
	"net/http"
	"time"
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
type SanitizedQuotaError interface {
	error
	SanitizedQuotaError() string
}
type SpecModule struct{ ProviderSpec }

func (m SpecModule) Spec() ProviderSpec { return m.ProviderSpec }
