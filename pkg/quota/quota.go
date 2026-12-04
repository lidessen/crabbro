package quota

import (
	"context"
	"errors"
	"net/http"

	"github.com/lidessen/crabbro/internal/gateway/provider"
	"github.com/lidessen/crabbro/pkg/api"
)

type FetchError = provider.FetchError
type SyncFetchError = provider.SyncFetchError
type RemoteQuota = api.RemoteQuotaJSON
type QuotaWindow = api.RemoteQuotaWindow
type ResetCoupon = api.RemoteResetCoupon

type Spec struct {
	Provider string
	BaseURL  string
}

func ResolveProvider(id, credential string) string {
	mod, ok := provider.DefaultRegistry.Resolve(provider.TargetContext{PlanID: id, CredentialRef: credential})
	if ok {
		if _, hasQuota := mod.(provider.QuotaProber); hasQuota {
			return mod.Spec().ID
		}
	}
	return ""
}

func Probe(ctx context.Context, c *http.Client, spec Spec, key string) (api.RemoteQuotaJSON, error) {
	base, err := provider.ValidateQuotaBaseURL(spec.BaseURL)
	if err != nil {
		return RemoteQuota{}, err
	}
	target := provider.TargetContext{ProviderID: spec.Provider, PlanID: spec.Provider, BaseURL: base}
	if mod, ok := provider.DefaultRegistry.Resolve(target); ok {
		if prober, ok := mod.(provider.QuotaProber); ok {
			return prober.ProbeQuota(ctx, c, target, key)
		}
	}
	return RemoteQuota{}, errors.New("unsupported provider")
}
