package main

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/lidessen/crabbro/pkg/api"
)

type gwFetch = api.Freshness

const (
	gwUnknown = api.FreshnessUnknown
	gwFresh   = api.FreshnessFresh
	gwStale   = api.FreshnessStale
)

// gwAnswers is one round of the five gateway endpoint answers, each
// paired with whether that endpoint answered at all. usageRequest ties
// the usage response to the exact selection the round fetched.
type gwAnswers struct {
	status        api.GatewayStatusResponse
	statusOK      bool
	plans         []api.GatewayPlanStatus
	plansOK       bool
	plansRevision uint64
	routes        []api.GatewayRouteStatus
	routesOK      bool
	usage         api.GatewayUsageResponse
	usageOK       bool
	usageRequest  gwUsageRequest
	secrets       []api.SecretSummary
	secretsOK     bool
	err           error
}

// fetchGateway waits for every endpoint so each answer can update its own cache.
func (a *app) fetchGateway(ctx context.Context, usageRequest gwUsageRequest) gwAnswers {
	// Capture the selection once so the result keeps its original range and revision.
	ans := gwAnswers{usageRequest: usageRequest}
	a.mu.Lock()
	ans.plansRevision = a.st.gwPlansRevision
	a.mu.Unlock()
	var statusErr, plansErr, routesErr, usageErr, secretsErr error
	var requests sync.WaitGroup
	requests.Go(func() {
		status, err := a.c.GatewayStatus(ctx)
		ans.status, ans.statusOK = status, err == nil
		statusErr = refreshFailure("gateway status", err)
	})
	requests.Go(func() {
		plans, err := a.c.ListGatewayPlans(ctx)
		ans.plans, ans.plansOK = plans, err == nil
		plansErr = refreshFailure("gateway plans", err)
	})
	requests.Go(func() {
		routes, err := a.c.ListGatewayRoutes(ctx)
		ans.routes, ans.routesOK = routes, err == nil
		routesErr = refreshFailure("gateway routes", err)
	})
	requests.Go(func() {
		usage, err := a.c.GatewayUsage(ctx, ans.usageRequest.window, "")
		ans.usage, ans.usageOK = usage, err == nil
		usageErr = refreshFailure("gateway usage", err)
	})
	requests.Go(func() {
		secrets, err := a.c.ListSecrets(ctx)
		ans.secrets, ans.secretsOK = secrets, err == nil
		secretsErr = refreshFailure("secrets", err)
	})
	requests.Wait()
	ans.err = errors.Join(statusErr, plansErr, routesErr, usageErr, secretsErr)
	return ans
}

type gwUsageRequest struct {
	window   string
	revision uint64
}

// gwNext moves one card's fetch state across a round: an answer is fresh,
// a failed round keeps the last-good answer as stale, and only a card that
// has never answered stays unknown.
func gwNext(prev gwFetch, ok bool) gwFetch {
	return prev.AfterFetch(ok)
}

// applyGateway writes one round of gateway answers into the store. A
// failed endpoint keeps its last-good data, marked stale, so a kept answer
// never passes for a current one, and an endpoint that has never answered
// leaves nothing to assert.
func (st *store) applyGateway(ans gwAnswers) {
	st.gwStatusFetch = gwNext(st.gwStatusFetch, ans.statusOK)
	if ans.statusOK {
		st.gwStatus = ans.status
	}
	if ans.plansRevision == st.gwPlansRevision {
		st.applyGatewayPlans(ans.plans, ans.plansOK)
	}
	st.gwRoutesFetch = gwNext(st.gwRoutesFetch, ans.routesOK)
	if ans.routesOK {
		st.gwRoutes = ans.routes
	}
	st.gwUsageCompleted = ans.usageRequest.revision
	st.gwUsageFetch = gwNext(st.gwUsageFetch, ans.usageOK)
	if ans.usageOK {
		st.gwUsage = ans.usage
		// Keep the range that was asked for beside the answer: the selected
		// range may move on before this answer, and a stale answer keeps the
		// range it was fetched for, not the range asked for now.
		st.gwUsageAsked = ans.usageRequest.window
	}
	st.gwSecretsFetch = gwNext(st.gwSecretsFetch, ans.secretsOK)
	if ans.secretsOK {
		st.gwSecrets = ans.secrets
	}
}

func (st *store) applyGatewayPlans(plans []api.GatewayPlanStatus, ok bool) {
	st.gwPlansFetch = gwNext(st.gwPlansFetch, ok)
	if ok {
		st.gwPlans = plans
	}
}

func windowForIndex(idx int) string {
	switch idx {
	case 0:
		return "1h"
	case 2:
		return "7d"
	default:
		return "24h"
	}
}

func (a *app) currentKind() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.mirrorKind
}

func (a *app) currentUsageRequest() gwUsageRequest {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.mirrorUsage
}

func (a *app) actStartGateway() { a.actSetGateway(true) }

func (a *app) actStopGateway() { a.actSetGateway(false) }

func (a *app) actSetGateway(start bool) {
	action := "stop"
	if start {
		action = "start"
	}
	a.setBusy(action + " gateway")
	go func() {
		var status api.GatewayStatusResponse
		var err error
		if start {
			status, err = a.c.StartGateway(a.ctx, "")
		} else {
			status, err = a.c.StopGateway(a.ctx)
		}
		if err == nil {
			a.mu.Lock()
			a.st.gwStatus, a.st.gwStatusFetch = status, gwFresh
			a.mu.Unlock()
		}
		a.refreshNow(a.ctx)
		a.post(func() {
			a.setBusy("")
			if err != nil {
				a.note("gateway %s: %v", action, err)
			} else {
				if start {
					a.note("gateway started")
				} else {
					a.note("gateway stopped")
				}
			}
			a.nudge("")
		})
	}()
}

func (a *app) actResetCooldown(planID string) {
	a.setBusy("clearing cooldown")
	go func() {
		err := a.c.ResetGatewayPlanCooldown(a.ctx, planID)
		a.post(func() {
			a.setBusy("")
			if err != nil {
				a.note("reset cooldown: %v", err)
			} else {
				a.note("cleared cooldown for %s", planID)
			}
			a.nudge("")
		})
	}()
}

func (a *app) actResetKeyCooldown(planID, ref, model string) {
	a.setBusy("clearing cooldown")
	go func() {
		err := a.c.ResetGatewayKeyCooldown(a.ctx, planID, ref, model)
		if err == nil {
			a.refreshNow(a.ctx)
		}
		a.post(func() {
			a.setBusy("")
			if err != nil {
				a.note("reset cooldown: %v", err)
			} else if model != "" {
				a.note("cleared cooldown for %s (%s)", ref, model)
			} else {
				a.note("cleared cooldown for %s", ref)
			}
			a.nudge("")
		})
	}()
}

func (a *app) actSetKeyDisabled(planID, ref string, disabled bool) {
	action := "enabling key"
	if disabled {
		action = "disabling key"
	}
	a.setBusy(action)
	go func() {
		err := a.c.SetGatewayKeyDisabled(a.ctx, planID, ref, disabled)
		a.refreshNow(a.ctx)
		a.post(func() {
			a.setBusy("")
			if err != nil {
				a.note("%s: %v", action, err)
			} else if disabled {
				a.note("disabled key %s", ref)
			} else {
				a.note("enabled key %s", ref)
			}
			a.nudge("")
		})
	}()
}

func (a *app) actReloadGateway() {
	a.setBusy("reloading gateway")
	go func() {
		complete, diags, err := a.c.ReloadGateway(a.ctx)
		a.post(func() {
			a.setBusy("")
			switch {
			case err != nil:
				a.note("gateway reload: %v", err)
			case !complete && len(diags) > 0:
				a.note("gateway reloaded with %d diagnostic(s)", len(diags))
			default:
				a.note("gateway config reloaded")
			}
			a.nudge("")
		})
	}()
}

func (a *app) actSaveSecret(name, val string) {
	if name == "" || val == "" {
		a.note("secret name and value are required")
		return
	}
	a.setBusy("saving secret")
	go func() {
		err := a.c.SetSecret(a.ctx, name, val)
		a.post(func() {
			a.setBusy("")
			a.gwSecretVal = ""
			if err != nil {
				a.note("save secret: %v", err)
			} else {
				a.gwSecretName = ""
				a.note("saved secret %s", name)
			}
			a.nudge("")
		})
	}()
}

func (a *app) actDeleteSecret(name string) {
	a.setBusy("deleting secret")
	go func() {
		err := a.c.DeleteSecret(a.ctx, name)
		a.post(func() {
			a.setBusy("")
			if err != nil {
				a.note("delete secret: %v", err)
			} else {
				a.note("deleted secret %s", name)
			}
			a.nudge("")
		})
	}()
}

func (a *app) actRefreshGatewayQuotas() {
	a.setBusy("refreshing quotas")
	go func() {
		_, err := a.c.RefreshGatewayQuotas(a.ctx)
		a.post(func() {
			a.setBusy("")
			if err != nil {
				a.note("refresh quotas: %v", err)
			}
			a.nudge("")
		})
	}()
}

func (a *app) actResetGatewayQuota(plan, scope string) {
	if a.busy != "" || a.gwQuotaResetting {
		return
	}
	const busy = "resetting quota"
	a.gwQuotaResetting = true
	a.setBusy(busy)
	go func() {
		resp, err := a.c.ResetGatewayQuota(a.ctx, api.GatewayQuotaResetRequest{Plan: plan, Scope: scope})
		plans, refreshErr := a.c.ListGatewayPlans(a.ctx)
		a.mu.Lock()
		a.st.gwPlansRevision++
		a.st.applyGatewayPlans(plans, refreshErr == nil)
		a.mu.Unlock()

		a.post(func() {
			a.gwQuotaResetting = false
			if a.busy == busy {
				a.setBusy("")
			}
			result := fmt.Sprintf("Reset %s quota for %s", scope, plan)
			switch {
			case err != nil:
				result += ": " + err.Error()
			case resp.Error != "":
				result += ": " + resp.Error
			case !resp.Redeemed:
				result += ": redemption not confirmed"
			}
			if refreshErr != nil {
				result += " · Refresh plans: " + refreshErr.Error()
			}
			a.note("%s", result)
		})
	}()
}

func (a *app) actSavePlanMetadata(planID string, req api.GatewayPlanMetadataRequest) {
	if req.Billing != nil {
		if err := req.Billing.Validate(); err != nil {
			a.gwEditPlanErr = err.Error()
			return
		}
	}
	a.gwEditPlanErr = ""
	a.setBusy("saving plan details")
	go func() {
		updated, err := a.c.UpdateGatewayPlanMetadata(a.ctx, planID, req)
		if err == nil {
			a.mu.Lock()
			for i := range a.st.gwPlans {
				if a.st.gwPlans[i].ID == planID {
					a.st.gwPlans[i] = updated
					break
				}
			}
			a.mu.Unlock()
			a.refreshNow(a.ctx)
		}
		a.post(func() {
			a.setBusy("")
			if err != nil {
				a.gwEditPlanErr = err.Error()
				a.note("save plan details: %v", err)
			} else {
				a.gwEditPlanID = ""
				a.gwEditPlanErr = ""
				a.note("saved details for %s", planID)
			}
			a.nudge("")
		})
	}()
}
