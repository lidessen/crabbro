package quota

import (
	"context"
	"errors"
	"net/http"

	"github.com/lidessen/crabbro/internal/gateway/config"
	gatewayprovider "github.com/lidessen/crabbro/internal/gateway/provider"
)

var errUnsupportedProvider = errors.New("unsupported provider")

func safe(s string) string { return gatewayprovider.SafeLabel(s) }

func targetForPlan(p *config.Plan) gatewayprovider.TargetContext {
	target := gatewayprovider.TargetContext{ProviderID: p.Provider, PlanID: p.ID, CredentialRef: p.Credential, Endpoints: make(map[string]string, len(p.Endpoints))}
	for proto, ep := range p.Endpoints {
		if ep != nil {
			target.Endpoints[proto] = ep.BaseURL
		}
	}
	return target
}

func provider(p *config.Plan) string {
	s := &Syncer{}
	if prober, target, ok := s.resolveQuotaProber(p); ok && prober != nil {
		mod, _ := s.registry().Resolve(target)
		return mod.Spec().ID
	}
	return ""
}

func fetch(ctx context.Context, c *http.Client, p *config.Plan, key string) (RemoteQuota, error) {
	return (&Syncer{client: c}).fetchQuota(ctx, p, key)
}

func (s *Syncer) registry() *gatewayprovider.Registry {
	if s.providers != nil {
		return s.providers
	}
	return gatewayprovider.DefaultRegistry
}

func (s *Syncer) resolveQuotaProber(p *config.Plan) (gatewayprovider.QuotaProber, gatewayprovider.TargetContext, bool) {
	if p == nil {
		return nil, gatewayprovider.TargetContext{}, false
	}
	if auth := p.EffectiveAuth(); auth != nil && auth.Kind == gatewayprovider.OAuthSIWC {
		return nil, gatewayprovider.TargetContext{}, false
	}
	target := targetForPlan(p)
	mod, ok := s.registry().Resolve(target)
	if !ok {
		return nil, target, false
	}
	prober, ok := mod.(gatewayprovider.QuotaProber)
	return prober, target, ok
}

func (s *Syncer) fetchQuota(ctx context.Context, p *config.Plan, key string) (RemoteQuota, error) {
	prober, target, ok := s.resolveQuotaProber(p)
	if !ok {
		return RemoteQuota{}, errUnsupportedProvider
	}
	return prober.ProbeQuota(ctx, s.client, target, key)
}
