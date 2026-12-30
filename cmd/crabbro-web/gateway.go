package main

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/lidessen/crabbro/pkg/api"
	"github.com/lidessen/crabbro/pkg/client"
)

const (
	resetHistoryLimit         = 20
	secretGatewayPlansTimeout = 1500 * time.Millisecond
)

type GatewayPayload struct {
	Status                api.GatewayStatusResponse `json:"status"`
	StatusFreshness       api.Freshness             `json:"statusFreshness"`
	Plans                 []PlanView                `json:"plans"`
	PlansFreshness        api.Freshness             `json:"plansFreshness"`
	Routes                []RouteView               `json:"routes"`
	RoutesFreshness       api.Freshness             `json:"routesFreshness"`
	Usage                 api.GatewayUsageResponse  `json:"usage"`
	UsageFreshness        api.Freshness             `json:"usageFreshness"`
	ResetHistory          []ResetHistoryView        `json:"resetHistory"`
	ResetHistoryFreshness api.Freshness             `json:"resetHistoryFreshness"`
	ResetGuards           []ResetGuardView          `json:"resetGuards"`
	ResetGuardsFreshness  api.Freshness             `json:"resetGuardsFreshness"`
}

type ResetCouponView struct {
	Scope     string `json:"scope"`
	ExpiresAt string `json:"expiresAt,omitempty"`
}

type QuotaReminderView struct {
	PlanID       string   `json:"planId"`
	Kind         string   `json:"kind"`
	Scope        string   `json:"scope,omitempty"`
	Message      string   `json:"message"`
	ExpiresAt    string   `json:"expiresAt,omitempty"`
	RemainingPct *float64 `json:"remainingPct,omitempty"`
}

type ResetSafeguardView struct {
	Enabled        bool    `json:"enabled"`
	LeadTime       string  `json:"leadTime,omitempty"`
	MinUsedPercent float64 `json:"minUsedPercent,omitempty"`
}

type AutoResetView struct {
	Enabled        bool               `json:"enabled"`
	Scopes         []string           `json:"scopes,omitempty"`
	ExpiringWithin string             `json:"expiringWithin,omitempty"`
	MinInterval    string             `json:"minInterval,omitempty"`
	Safeguard      ResetSafeguardView `json:"safeguard"`
}

type QuotaReminderSpecView struct {
	LeadTime string `json:"leadTime,omitempty"`
}

type ResetHistoryView struct {
	ID              int64  `json:"id"`
	StartedAt       string `json:"startedAt"`
	CompletedAt     string `json:"completedAt,omitempty"`
	Plan            string `json:"plan"`
	Scope           string `json:"scope"`
	Automatic       bool   `json:"automatic"`
	CouponExpiresAt string `json:"couponExpiresAt,omitempty"`
	Outcome         string `json:"outcome"`
}

type ResetGuardView struct {
	ID     string `json:"id"`
	Plan   string `json:"plan,omitempty"`
	Scope  string `json:"scope,omitempty"`
	Active bool   `json:"active"`
}

type ResetQuotaResult struct {
	Plan             string `json:"plan"`
	Scope            string `json:"scope,omitempty"`
	DryRun           bool   `json:"dryRun"`
	Redeemed         bool   `json:"redeemed"`
	CouponsAvailable int    `json:"couponsAvailable"`
	CouponExpiresAt  string `json:"couponExpiresAt,omitempty"`
	Error            string `json:"error,omitempty"`
}

type PlanView struct {
	ID                   string                `json:"id"`
	Name                 string                `json:"name"`
	Provider             *string               `json:"provider,omitempty"`
	Description          string                `json:"description,omitempty"`
	Billing              *api.PlanBilling      `json:"billing,omitempty"`
	BillingSummary       string                `json:"billingSummary,omitempty"`
	State                api.PlanState         `json:"state"`
	Endpoints            []string              `json:"endpoints,omitempty"`
	KeyState             *KeyView              `json:"keyState,omitempty"`
	QuotaCredential      string                `json:"quotaCredential,omitempty"`
	QuotaBalance         string                `json:"quotaBalance,omitempty"`
	QuotaPlanTier        string                `json:"quotaPlanTier,omitempty"`
	QuotaWindows         []QuotaWindowView     `json:"quotaWindows"`
	QuotaFreshness       api.Freshness         `json:"quotaFreshness"`
	LastQuotaError       string                `json:"lastQuotaError,omitempty"`
	SupportsReset        bool                  `json:"supportsReset"`
	SupportedResetScopes []string              `json:"supportedResetScopes,omitempty"`
	Resets               []ResetCouponView     `json:"resets,omitempty"`
	ResetsRemaining      int                   `json:"resetsRemaining"`
	SoonestResetExpiry   string                `json:"soonestResetExpiry,omitempty"`
	ResetListError       string                `json:"resetListError,omitempty"`
	Reminders            []QuotaReminderView   `json:"reminders,omitempty"`
	AutoReset            *AutoResetView        `json:"autoReset,omitempty"`
	QuotaReminder        QuotaReminderSpecView `json:"quotaReminder"`
	ResetScopes          []string              `json:"resetScopes,omitempty"`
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
	Note           string               `json:"note,omitempty"`
	UsedUSD        float64              `json:"usedUsd,omitempty"`
	MaxUSD         float64              `json:"maxUsd,omitempty"`
	UsedTokens     int64                `json:"usedTokens,omitempty"`
	MaxTokens      int64                `json:"maxTokens,omitempty"`
	UsedRequests   int64                `json:"usedRequests,omitempty"`
	MaxRequests    int64                `json:"maxRequests,omitempty"`
	ResetAt        string               `json:"resetAt,omitempty"`
	Source         string               `json:"source"`
}

type RouteView struct {
	api.GatewayRouteStatus
	Name     string `json:"name"`
	Fallback bool   `json:"fallback"`
}

func formatRFC3339Ptr(t *time.Time) string {
	if t == nil || t.IsZero() {
		return ""
	}
	return t.Format(time.RFC3339)
}

func cloneStringPtr(v *string) *string {
	if v == nil {
		return nil
	}
	cp := *v
	return &cp
}

func planView(plan api.GatewayPlanStatus, now time.Time) PlanView {
	view := PlanView{
		ID: plan.ID, Name: plan.ID, Provider: cloneStringPtr(plan.Provider), Description: plan.Description,
		Billing: plan.Billing.Clone(), BillingSummary: plan.Billing.Summary(),
		State: plan.StateAt(now), Endpoints: plan.Endpoints,
		QuotaCredential:      plan.QuotaCredential,
		QuotaWindows:         make([]QuotaWindowView, 0),
		SupportsReset:        plan.SupportsReset,
		SupportedResetScopes: slices.Clone(plan.SupportedResetScopes),
		QuotaReminder:        QuotaReminderSpecView{LeadTime: plan.QuotaReminder.LeadTime},
	}
	if plan.AutoReset != nil {
		view.AutoReset = &AutoResetView{
			Enabled:        plan.AutoReset.Enabled,
			Scopes:         slices.Clone(plan.AutoReset.Scopes),
			ExpiringWithin: plan.AutoReset.ExpiringWithin,
			MinInterval:    plan.AutoReset.MinInterval,
			Safeguard: ResetSafeguardView{
				Enabled:        plan.AutoReset.Safeguard.Enabled,
				LeadTime:       plan.AutoReset.Safeguard.LeadTime,
				MinUsedPercent: plan.AutoReset.Safeguard.MinUsedPercent,
			},
		}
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
			UsedUSD: window.UsedUSD, MaxUSD: window.MaxUSD,
			UsedTokens: window.UsedTokens, MaxTokens: window.MaxTokens,
			UsedRequests: window.UsedRequests, MaxRequests: window.MaxRequests,
			ResetAt: window.ResetAt, Source: window.Source,
		})
	}
	if quota := plan.RemoteQuota; quota != nil {
		view.QuotaFreshness = api.FreshnessFresh
		view.QuotaBalance = quota.Balance
		view.QuotaPlanTier = quota.PlanTier
		if quota.LastError != "" {
			view.LastQuotaError = quota.LastError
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
			w := QuotaWindowView{Name: window.Name, Note: window.Note, Source: "provider"}
			if window.UsagePct != nil {
				remaining := 1 - max(0, min(100, *window.UsagePct))/100
				w.RemainingRatio, w.State = &remaining, api.QuotaState(remaining)
			}
			w.ResetAt = formatRFC3339Ptr(window.ResetAt)
			view.QuotaWindows = append(view.QuotaWindows, w)
		}
		view.ResetsRemaining = quota.ResetsRemaining
		view.SoonestResetExpiry = formatRFC3339Ptr(quota.SoonestResetExpiry)
		view.ResetListError = quota.ResetListError
		for _, coupon := range quota.Resets {
			view.Resets = append(view.Resets, ResetCouponView{
				Scope:     coupon.Scope,
				ExpiresAt: formatRFC3339Ptr(coupon.ExpiresAt),
			})
			view.ResetScopes = append(view.ResetScopes, coupon.Scope)
		}
		for _, reminder := range quota.Reminders {
			var remainingPct *float64
			if reminder.RemainingPct != nil {
				v := *reminder.RemainingPct
				remainingPct = &v
			}
			expiresAt := ""
			if !reminder.ExpiresAt.IsZero() {
				expiresAt = reminder.ExpiresAt.Format(time.RFC3339)
			}
			view.Reminders = append(view.Reminders, QuotaReminderView{
				PlanID:       reminder.PlanID,
				Kind:         reminder.Kind,
				Scope:        reminder.Scope,
				Message:      reminder.Message,
				ExpiresAt:    expiresAt,
				RemainingPct: remainingPct,
			})
		}
	}
	return view
}

func resetHistoryView(entry api.GatewayResetHistoryEntry) ResetHistoryView {
	startedAt := ""
	if !entry.StartedAt.IsZero() {
		startedAt = entry.StartedAt.Format(time.RFC3339)
	}
	return ResetHistoryView{
		ID:              entry.ID,
		StartedAt:       startedAt,
		CompletedAt:     formatRFC3339Ptr(entry.CompletedAt),
		Plan:            entry.Plan,
		Scope:           entry.Scope,
		Automatic:       entry.Automatic,
		CouponExpiresAt: formatRFC3339Ptr(entry.CouponExpiresAt),
		Outcome:         entry.Outcome,
	}
}

func concreteClientError(err error, fallback string) error {
	var apiErr *client.APIError
	if errors.As(err, &apiErr) {
		return errors.New(apiErr.Error())
	}
	if err != nil && err.Error() != "" {
		return err
	}
	return errors.New(fallback)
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
		usage, err := b.client.GatewayUsageWithTrend(b.ctx, window, "")
		p.Usage, p.UsageFreshness = usage, api.FreshnessUnknown.AfterFetch(err == nil)
	})
	wg.Go(func() {
		history, err := b.client.GatewayResetHistory(b.ctx, "", 0, resetHistoryLimit)
		if err != nil {
			return
		}
		p.ResetHistoryFreshness = api.FreshnessFresh
		p.ResetHistory = make([]ResetHistoryView, 0, len(history.Attempts))
		for _, entry := range history.Attempts {
			p.ResetHistory = append(p.ResetHistory, resetHistoryView(entry))
		}
	})
	wg.Go(func() {
		guards, err := b.client.ListGatewayResetGuards(b.ctx)
		if err != nil {
			return
		}
		p.ResetGuardsFreshness = api.FreshnessFresh
		p.ResetGuards = make([]ResetGuardView, 0, len(guards))
		for _, guard := range guards {
			p.ResetGuards = append(p.ResetGuards, ResetGuardView{
				ID:     guard.ID,
				Plan:   guard.Plan,
				Scope:  guard.Scope,
				Active: guard.Active,
			})
		}
	})
	wg.Wait()
	return p, nil
}

type GatewayActionPayload struct {
	ID       string `json:"id,omitempty"`
	Plan     string `json:"plan,omitempty"`
	Key      string `json:"key,omitempty"`
	Scope    string `json:"scope,omitempty"`
	Disabled bool   `json:"disabled,omitempty"`
	DryRun   bool   `json:"dryRun,omitempty"`
}

func (b *Bridge) ResetQuota(plan, scope string, dryRun bool) (ResetQuotaResult, error) {
	result, err := b.client.ResetGatewayQuota(b.ctx, api.GatewayQuotaResetRequest{
		Plan:   plan,
		Scope:  scope,
		DryRun: dryRun,
	})
	if err != nil {
		return ResetQuotaResult{}, concreteClientError(err, "quota reset failed")
	}
	return ResetQuotaResult{
		Plan:             result.Plan,
		Scope:            result.Scope,
		DryRun:           result.DryRun,
		Redeemed:         result.Redeemed,
		CouponsAvailable: result.CouponsAvailable,
		CouponExpiresAt:  formatRFC3339Ptr(result.CouponExpiresAt),
		Error:            result.Error,
	}, nil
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
		result, err = b.client.ResetGatewayQuota(b.ctx, api.GatewayQuotaResetRequest{
			Plan: payload.Plan, Scope: payload.Scope, DryRun: payload.DryRun,
		})
		if err == nil && result.Error != "" {
			return errors.New(result.Error)
		}
		if err == nil && !payload.DryRun && !result.Redeemed {
			return errors.New("provider did not redeem the reset")
		}
	case "clearResetGuard":
		err = b.client.ClearGatewayResetGuard(b.ctx, payload.ID)
	default:
		return errors.New("unknown gateway action")
	}
	if err != nil {
		if kind == "resetQuota" || kind == "clearResetGuard" {
			return concreteClientError(err, "gateway action failed")
		}
		return errors.New("gateway action failed")
	}
	return nil
}

type SecretGatewayPlanRole string

const (
	SecretGatewayPlanRoleAPIKey      SecretGatewayPlanRole = "apiKey"
	SecretGatewayPlanRoleQuotaAPIKey SecretGatewayPlanRole = "quotaApiKey"
	SecretGatewayPlanRoleSession     SecretGatewayPlanRole = "session"
	SecretGatewayPlanRoleHostID      SecretGatewayPlanRole = "hostId"
)

type SecretGatewayPlanRef struct {
	ID       string                `json:"id"`
	Provider string                `json:"provider,omitempty"`
	Role     SecretGatewayPlanRole `json:"role"`
}

type SecretView struct {
	api.SecretSummary
	GatewayPlans []SecretGatewayPlanRef `json:"gatewayPlans"`
}

func (b *Bridge) secretGatewayPlansTimeout() time.Duration {
	if b.secretPlansTimeout > 0 {
		return b.secretPlansTimeout
	}
	return secretGatewayPlansTimeout
}

func secretGatewayPlanRoleOrder(role SecretGatewayPlanRole) int {
	switch role {
	case SecretGatewayPlanRoleAPIKey:
		return 0
	case SecretGatewayPlanRoleQuotaAPIKey:
		return 1
	case SecretGatewayPlanRoleSession:
		return 2
	case SecretGatewayPlanRoleHostID:
		return 3
	default:
		return 4
	}
}

func buildSecretViews(secrets []api.SecretSummary, plans []api.GatewayPlanStatus, plansAvailable bool) []SecretView {
	views := make([]SecretView, len(secrets))
	if !plansAvailable {
		for i, secret := range secrets {
			views[i] = SecretView{SecretSummary: secret}
		}
		return views
	}

	listed := make(map[string]struct{}, len(secrets))
	for _, secret := range secrets {
		if secret.Name != "" {
			listed[secret.Name] = struct{}{}
		}
	}

	type refKey struct {
		secret string
		planID string
		role   SecretGatewayPlanRole
	}
	seen := make(map[refKey]struct{})
	refsBySecret := make(map[string][]SecretGatewayPlanRef, len(secrets))

	addRef := func(secretName string, planID string, provider string, role SecretGatewayPlanRole) {
		if secretName == "" || planID == "" {
			return
		}
		if _, ok := listed[secretName]; !ok {
			return
		}
		k := refKey{secret: secretName, planID: planID, role: role}
		if _, dup := seen[k]; dup {
			return
		}
		seen[k] = struct{}{}
		refsBySecret[secretName] = append(refsBySecret[secretName], SecretGatewayPlanRef{
			ID:       planID,
			Provider: provider,
			Role:     role,
		})
	}

	for _, plan := range plans {
		if plan.ID == "" {
			continue
		}
		provider := ""
		if plan.Provider != nil {
			provider = strings.TrimSpace(*plan.Provider)
		}
		addRef(plan.Credential, plan.ID, provider, SecretGatewayPlanRoleAPIKey)
		addRef(plan.QuotaCredential, plan.ID, provider, SecretGatewayPlanRoleQuotaAPIKey)
		if plan.SIWC != nil {
			addRef(plan.SIWC.SessionRef, plan.ID, provider, SecretGatewayPlanRoleSession)
			addRef(plan.SIWC.HostIDRef, plan.ID, provider, SecretGatewayPlanRoleHostID)
		}
	}

	for i, secret := range secrets {
		refs := refsBySecret[secret.Name]
		if len(refs) == 0 {
			refs = make([]SecretGatewayPlanRef, 0)
		} else {
			slices.SortFunc(refs, func(a, b SecretGatewayPlanRef) int {
				if c := cmp.Compare(a.ID, b.ID); c != 0 {
					return c
				}
				return cmp.Compare(secretGatewayPlanRoleOrder(a.Role), secretGatewayPlanRoleOrder(b.Role))
			})
		}
		views[i] = SecretView{
			SecretSummary: secret,
			GatewayPlans:  refs,
		}
	}
	return views
}

func (b *Bridge) ListSecrets() ([]SecretView, error) {
	baseCtx := b.ctx
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	secrets, err := b.client.ListSecrets(baseCtx)
	if err != nil {
		return nil, errors.New("could not list credentials")
	}
	if len(secrets) == 0 {
		return []SecretView{}, nil
	}
	plansCtx, cancel := context.WithTimeout(baseCtx, b.secretGatewayPlansTimeout())
	defer cancel()
	plans, plansErr := b.client.ListGatewayPlans(plansCtx)
	return buildSecretViews(secrets, plans, plansErr == nil), nil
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
