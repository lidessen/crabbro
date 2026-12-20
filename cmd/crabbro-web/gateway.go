package main

import (
	"errors"
	"sync"
	"time"

	"github.com/lidessen/crabbro/pkg/api"
)

type GatewayPayload struct {
	Status          api.GatewayStatusResponse `json:"status"`
	StatusFreshness api.Freshness             `json:"statusFreshness"`
	Plans           []PlanView                `json:"plans"`
	PlansFreshness  api.Freshness             `json:"plansFreshness"`
	Routes          []RouteView               `json:"routes"`
	RoutesFreshness api.Freshness             `json:"routesFreshness"`
	Usage           api.GatewayUsageResponse  `json:"usage"`
	UsageFreshness  api.Freshness             `json:"usageFreshness"`
}

type PlanView struct {
	ID             string            `json:"id"`
	Name           string            `json:"name"`
	Description    string            `json:"description,omitempty"`
	Billing        *api.PlanBilling  `json:"billing,omitempty"`
	BillingSummary string            `json:"billingSummary,omitempty"`
	State          api.PlanState     `json:"state"`
	Endpoints      []string          `json:"endpoints,omitempty"`
	KeyState       *KeyView          `json:"keyState,omitempty"`
	QuotaWindows   []QuotaWindowView `json:"quotaWindows"`
	QuotaFreshness api.Freshness     `json:"quotaFreshness"`
	LastQuotaError string            `json:"lastQuotaError,omitempty"`
	ResetScopes    []string          `json:"resetScopes,omitempty"`
}

type KeyView struct {
	ID    string       `json:"id"`
	State api.KeyState `json:"state"`
}

type QuotaWindowView struct {
	Name           string               `json:"name"`
	RemainingRatio *float64             `json:"remainingRatio,omitempty"`
	State          api.QuotaWindowState `json:"state,omitempty"`
	TimeLeftRatio  *float64             `json:"timeLeftRatio,omitempty"`
	Surplus        *float64             `json:"surplus,omitempty"`
	Mode           string               `json:"mode,omitempty"`
	ResetAt        string               `json:"resetAt,omitempty"`
	Source         string               `json:"source"`
}

type RouteView struct {
	api.GatewayRouteStatus
	Name     string `json:"name"`
	Fallback bool   `json:"fallback"`
}

func planView(plan api.GatewayPlanStatus, now time.Time) PlanView {
	view := PlanView{
		ID: plan.ID, Name: plan.ID, Description: plan.Description,
		Billing: plan.Billing.Clone(), BillingSummary: plan.Billing.Summary(),
		State: plan.StateAt(now), Endpoints: plan.Endpoints,
		QuotaWindows: make([]QuotaWindowView, 0),
	}
	if key := plan.KeyState; key != nil {
		view.KeyState = &KeyView{ID: key.Ref, State: key.StateAt(now)}
	}
	for _, window := range plan.Windows {
		name := window.Name
		if name == "" {
			name = window.Duration
		}
		view.QuotaWindows = append(view.QuotaWindows, QuotaWindowView{
			Name: name, RemainingRatio: &window.RemainingRatio, State: api.QuotaState(window.RemainingRatio),
			TimeLeftRatio: &window.TimeLeftRatio, Surplus: &window.Surplus, Mode: window.Mode,
			ResetAt: window.ResetAt, Source: window.Source,
		})
	}
	if quota := plan.RemoteQuota; quota != nil {
		view.QuotaFreshness = api.FreshnessFresh
		if quota.LastError != "" {
			view.LastQuotaError = "The provider quota refresh failed."
		}
		if quota.Stale {
			view.QuotaFreshness = api.FreshnessStale
		}
		windows := quota.Windows
		hasWindowUsage := false
		for _, window := range windows {
			hasWindowUsage = hasWindowUsage || window.UsagePct != nil
		}
		if !hasWindowUsage && quota.UsagePct != nil {
			windows = append(append([]api.RemoteQuotaWindow(nil), windows...), api.RemoteQuotaWindow{
				Name: "Quota", UsagePct: quota.UsagePct, ResetAt: quota.ResetAt,
			})
		}
		for _, window := range windows {
			w := QuotaWindowView{Name: window.Name, Source: "provider"}
			if window.UsagePct != nil {
				remaining := 1 - max(0, min(100, *window.UsagePct))/100
				w.RemainingRatio, w.State = &remaining, api.QuotaState(remaining)
			}
			if window.ResetAt != nil {
				w.ResetAt = window.ResetAt.Format(time.RFC3339)
			}
			view.QuotaWindows = append(view.QuotaWindows, w)
		}
		for _, coupon := range quota.Resets {
			view.ResetScopes = append(view.ResetScopes, coupon.Scope)
		}
	}
	return view
}

func (b *Bridge) GatewaySnapshot(window string) (GatewayPayload, error) {
	switch window {
	case "1h", "24h", "7d":
	default:
		return GatewayPayload{}, errors.New("invalid usage window")
	}
	var p GatewayPayload
	var wg sync.WaitGroup
	wg.Go(func() {
		status, err := b.client.GatewayStatus(b.ctx)
		p.Status, p.StatusFreshness = status, api.FreshnessUnknown.AfterFetch(err == nil)
	})
	wg.Go(func() {
		plans, err := b.client.ListGatewayPlans(b.ctx)
		if err != nil {
			return
		}
		p.PlansFreshness = api.FreshnessFresh
		p.Plans = make([]PlanView, 0, len(plans))
		now := time.Now()
		for _, plan := range plans {
			p.Plans = append(p.Plans, planView(plan, now))
		}
	})
	wg.Go(func() {
		routes, err := b.client.ListGatewayRoutes(b.ctx)
		if err != nil {
			return
		}
		p.RoutesFreshness = api.FreshnessFresh
		p.Routes = make([]RouteView, 0, len(routes))
		for _, route := range routes {
			p.Routes = append(p.Routes, RouteView{GatewayRouteStatus: route, Name: route.ID, Fallback: route.HasFallback()})
		}
	})
	wg.Go(func() {
		usage, err := b.client.GatewayUsage(b.ctx, window, "")
		p.Usage, p.UsageFreshness = usage, api.FreshnessUnknown.AfterFetch(err == nil)
	})
	wg.Wait()
	return p, nil
}

type GatewayActionPayload struct {
	Plan     string `json:"plan,omitempty"`
	Key      string `json:"key,omitempty"`
	Scope    string `json:"scope,omitempty"`
	Disabled bool   `json:"disabled,omitempty"`
}

func (b *Bridge) GatewayAction(kind string, payload GatewayActionPayload) error {
	var err error
	switch kind {
	case "start":
		_, err = b.client.StartGateway(b.ctx, "")
	case "stop":
		_, err = b.client.StopGateway(b.ctx)
	case "reload":
		var complete bool
		complete, _, err = b.client.ReloadGateway(b.ctx)
		if err == nil && !complete {
			return errors.New("gateway configuration did not reload")
		}
	case "refreshQuotas":
		_, err = b.client.RefreshGatewayQuotas(b.ctx)
	case "resetPlanCooldown":
		err = b.client.ResetGatewayPlanCooldown(b.ctx, payload.Plan)
	case "resetKeyCooldown":
		err = b.client.ResetGatewayKeyCooldown(b.ctx, payload.Plan, payload.Key, "")
	case "setKeyDisabled":
		err = b.client.SetGatewayKeyDisabled(b.ctx, payload.Plan, payload.Key, payload.Disabled)
	case "resetQuota":
		var result api.GatewayQuotaResetResponse
		result, err = b.client.ResetGatewayQuota(b.ctx, api.GatewayQuotaResetRequest{Plan: payload.Plan, Scope: payload.Scope})
		if err == nil && !result.Redeemed {
			return errors.New("provider did not redeem the reset")
		}
	default:
		return errors.New("unknown gateway action")
	}
	if err != nil {
		return errors.New("gateway action failed")
	}
	return nil
}

func (b *Bridge) ListSecrets() ([]api.SecretSummary, error) {
	secrets, err := b.client.ListSecrets(b.ctx)
	if err != nil {
		return nil, errors.New("could not list credentials")
	}
	return secrets, nil
}

func (b *Bridge) SaveSecret(name, value string) error {
	if err := b.client.SetSecret(b.ctx, name, value); err != nil {
		return errors.New("could not save credential")
	}
	return nil
}

func (b *Bridge) DeleteSecret(name string) error {
	if err := b.client.DeleteSecret(b.ctx, name); err != nil {
		return errors.New("could not delete credential")
	}
	return nil
}
