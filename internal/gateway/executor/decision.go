package executor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/lidessen/crabbro/internal/gateway/codec"
	"github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/gateway/ir"
	"github.com/lidessen/crabbro/internal/gateway/router"
	"github.com/lidessen/crabbro/internal/scrub"
	"github.com/lidessen/crabbro/internal/secret"
	"github.com/lidessen/crabbro/internal/shared"
	"github.com/lidessen/crabbro/internal/transform"
)

// ExecuteDecision executes an internal DecisionRequest (used by internal/decision and semanticTiering)
// through the exact same Router + Failover + Ledger + ExchangeSink pipeline.
func (e *Executor) ExecuteDecision(ctx context.Context, snap *config.Snapshot, routeID string, dreq *ir.DecisionRequest) (*ir.DecisionResponse, error) {
	if dreq == nil {
		return nil, fmt.Errorf("decision request is nil")
	}
	started := time.Now()
	model := dreq.Model
	if model == "" || model == routeID {
		if routeID != "" {
			model = routeID
		} else {
			model = "decision"
		}
	}
	rawBody, err := json.Marshal(dreq)
	if err != nil {
		return nil, err
	}
	sig := router.ExtractSignals("", config.ProtocolTypeSafeJev, config.FamilyDecision, model, "", rawBody)
	sig.RouteOverride = routeID
	sig.Operation = "systemone"

	sel, err := e.Router.Select(ctx, snap, sig)
	if err != nil || sel == nil || len(sel.Candidates) == 0 {
		if ctx.Err() == nil {
			status := http.StatusBadGateway
			errKind := "gateway_routing_error"
			var contextErr *router.ContextWindowError
			var rateLimitErr *router.RateLimitError
			var upstreamUnavailableErr *router.UpstreamUnavailableError
			if errors.Is(err, router.ErrAccessDenied) {
				status = http.StatusForbidden
				errKind = "permission_denied"
			} else if errors.Is(err, router.ErrInvalidFamilyConstraint) {
				status = http.StatusBadRequest
				errKind = "invalid_family_constraint"
			} else if errors.Is(err, router.ErrFamilyConstraintUnsatisfiable) {
				status = http.StatusUnprocessableEntity
				errKind = router.ErrFamilyConstraintUnsatisfiable.Error()
			} else if errors.As(err, &upstreamUnavailableErr) {
				status = http.StatusServiceUnavailable
				errKind = ErrKindUpstreamUnavailable
			} else if errors.As(err, &contextErr) {
				status = http.StatusBadRequest
				errKind = ErrKindContextOverflow
			} else if errors.As(err, &rateLimitErr) {
				status = http.StatusTooManyRequests
				errKind = rateLimitErr.Kind
				if errKind == "" {
					errKind = ErrKindRateLimit
				}
			}
			rid := routeID
			if sel != nil && sel.Route != nil {
				rid = sel.Route.ID
			}
			e.recordRouterRejection(rid, model, config.ProtocolTypeSafeJev, sig.SessionKey, status, errKind, started)
		}
		if err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("no decision candidates available")
	}

	maxAttempts := sel.Route.Policy.EffectiveMaxAttempts()
	sel.Candidates = uniqueCandidates(sel.Candidates)
	if maxAttempts > len(sel.Candidates) {
		maxAttempts = len(sel.Candidates)
	}
	ingress := codec.IngressInfo{
		Protocol:       config.ProtocolTypeSafeJev,
		Family:         config.FamilyDecision,
		Action:         "systemone",
		RequestedModel: model,
		CleanPath:      "/v1/systemone",
	}

	var rec *shared.Request
	if e.Sink != nil && e.CaptureMode != CaptureOff {
		rec = e.Sink.Start(&shared.Request{
			StartedAt:  started,
			Kind:       "gateway",
			Method:     http.MethodPost,
			Scheme:     "http",
			Host:       "internal.crabbro",
			Path:       "/v1/systemone",
			URL:        "http://internal.crabbro/v1/systemone",
			ClientAddr: "127.0.0.1",
			Gateway: &shared.GatewayTrace{
				RouteID:         sel.Route.ID,
				Family:          config.FamilyDecision,
				IngressProtocol: config.ProtocolTypeSafeJev,
				RequestedModel:  model,
				TurnPhase:       sig.TurnPhase,
				RouteDecision:   sel.Decision.Wire(),
			},
		})
		if e.CaptureMode == CapturePreview && rec != nil {
			rec.RequestBodyRef = e.Sink.StoreBody(rawBody)
			rec.RequestBodyBytes = int64(len(rawBody))
		}
	}

	var attempts []shared.GatewayAttempt
	accountedAttempts := 0
	var lastErr error
	upstreamAttempts := 0
	var retry attemptRetry
	var skippedCooling []preDispatchCooldown
	for _, cand := range sel.Candidates {
		if upstreamAttempts >= maxAttempts {
			break
		}
		if retry.excludes(cand) {
			continue
		}
		if cooling, cooled := e.candidateCoolingInfo(cand); cooled {
			skippedCooling = append(skippedCooling, cooling)
			continue
		}
		auth := e.authenticator(cand)
		if !auth.DecisionAllowed() {
			lastErr = errors.New("SIWC session identity verification is unavailable")
			continue
		}
		attStart := time.Now()
		secErr := auth.Load(ctx)
		if secErr != nil {
			lastErr = secErr
			continue
		}
		scrubVals := auth.ScrubValues()
		needBridge := cand.EndpointProto != config.ProtocolTypeSafeJev
		if needBridge && e.Bridge == nil {
			lastErr = fmt.Errorf("bridge unavailable for %s", cand.EndpointProto)
			continue
		}

		var upBody []byte
		var bridgeState any
		if !needBridge {
			upBody, err = codec.PatchModelAndExtraBody(rawBody, cand.EndpointProto, cand.Target.Model, cand.ModelSpec.ExtraBody)
		} else {
			upBody, bridgeState, err = e.Bridge.BuildUpstreamBody(cand, ingress, rawBody)
		}
		if err != nil {
			lastErr = err
			continue
		}
		upURL, err := codec.BuildUpstreamURL(cand.Endpoint.BaseURL, cand.EndpointProto, ingress.Action, cand.Target.Model, "", false)
		if err != nil {
			lastErr = err
			continue
		}
		tr, err := e.Transports.ForProxy(cand.Plan.ProxyURL)
		if err != nil {
			lastErr = err
			continue
		}

		reqCtx, cancelReq := context.WithCancel(ctx)
		timer := time.AfterFunc(cand.Plan.Timeout.TTFTDuration(), cancelReq)
		upReq, _ := http.NewRequestWithContext(reqCtx, http.MethodPost, upURL, bytes.NewReader(upBody))
		upReq.Header.Set("Content-Type", "application/json")
		codec.InjectUpstreamAuth(upReq.Header, cand.Endpoint, cand.EndpointProto, "")
		if upReq.Header.Get("User-Agent") == "" {
			upReq.Header.Set("User-Agent", "crabbro-gateway/1.0")
		}
		upBody, err = e.transformUpstreamRequest(upReq, upBody, cand)
		if err != nil {
			timer.Stop()
			cancelReq()
			lastErr = err
			continue
		}
		upBody, err = auth.Prepare(upReq, upBody)
		if err != nil {
			timer.Stop()
			cancelReq()
			lastErr = err
			continue
		}

		if e.health() != nil {
			e.health().AcquireInFlight(cand.Plan.ID)
		}
		upstreamAttempts++
		resp, err := tr.RoundTrip(upReq)
		timer.Stop()
		if e.health() != nil {
			e.health().ReleaseInFlight(cand.Plan.ID)
		}
		latMs := time.Since(attStart).Milliseconds()
		if err != nil {
			cancelReq()
			fc := ClassifyHTTPFailure(0, []byte(err.Error()), nil, cand.Plan.ID, e.health(), cand.CredentialRef)
			e.applyFailure(cand, fc, latMs, sel.Route.ID, "", 0, &accountedAttempts)
			attempts = append(attempts, shared.GatewayAttempt{
				Plan: cand.Plan.ID, CredentialRef: cand.CredentialRef, Model: cand.Target.Model, Protocol: cand.EndpointProto,
				Status: http.StatusBadGateway, ErrorKind: fc.Kind, ErrorMessage: secret.ScrubText(err.Error(), scrubVals...),
				LatencyMs: latMs, CooldownApplied: fc.CooldownLabel,
			})
			lastErr = err
			continue
		}

		respBytes, readErr := transform.ReadResponse(resp.Body)
		if readErr == nil && !strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "text/event-stream") {
			resp.Header, respBytes, readErr = transform.Response(resp.Header, respBytes, cand.Endpoint.AuthHeader, planResponseTransform(cand.Plan), cand.Endpoint.ResponseTransform, cand.ModelSpec.ResponseTransform)
			resp.Header = scrub.ScrubHeaders(resp.Header, scrubVals, cand.Endpoint.AuthHeader)
			respBytes = []byte(scrub.ScrubText(string(respBytes), scrubVals...))
		}
		resp.Body.Close()
		cancelReq()
		if readErr != nil {
			fc := ClassifyHTTPFailure(http.StatusBadGateway, []byte(readErr.Error()), nil, cand.Plan.ID, e.health(), cand.CredentialRef)
			e.applyFailure(cand, fc, time.Since(attStart).Milliseconds(), sel.Route.ID, "", http.StatusBadGateway, &accountedAttempts)
			lastErr = fmt.Errorf("%s", secret.ScrubText(readErr.Error(), scrubVals...))
			continue
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			fc := ClassifyHTTPFailure(resp.StatusCode, respBytes, resp.Header, cand.Plan.ID, e.health(), cand.CredentialRef)
			retry.noteQuotaFailure(cand, fc)
			epoch := e.applyFailure(cand, fc, latMs, sel.Route.ID, "", resp.StatusCode, &accountedAttempts)
			attempts = append(attempts, shared.GatewayAttempt{
				Plan: cand.Plan.ID, CredentialRef: cand.CredentialRef, Model: cand.Target.Model, Protocol: cand.EndpointProto,
				Status: resp.StatusCode, ErrorKind: fc.Kind, ErrorMessage: secret.ScrubText(fc.Summary, scrubVals...),
				LatencyMs: latMs, CooldownApplied: fc.CooldownLabel,
			})
			lastErr = fmt.Errorf("decision backend status %d", resp.StatusCode)
			if fc.Kind == ErrKindVendorRejection && !retry.reject(cand, epoch) {
				break
			}
			if !fc.Retryable {
				break
			}
			continue
		}

		var dresp *ir.DecisionResponse
		if !needBridge {
			var parsed ir.DecisionResponse
			if uErr := json.Unmarshal(respBytes, &parsed); uErr != nil {
				fc := ClassifyHTTPFailure(http.StatusBadGateway, []byte(uErr.Error()), nil, cand.Plan.ID, e.health(), cand.CredentialRef)
				e.applyFailure(cand, fc, time.Since(attStart).Milliseconds(), sel.Route.ID, "", http.StatusBadGateway, &accountedAttempts)
				lastErr = uErr
				continue
			}
			parsed.Calibrated = true
			parsed.Mode = "native"
			parsed.Usage = codec.ExtractUsageJSON(config.ProtocolTypeSafeJev, respBytes)
			dresp = &parsed
		} else {
			dresp, err = e.Bridge.DecodeDecisionResponse(cand, bridgeState, respBytes)
			if err != nil {
				var refusalErr *ir.DecisionRefusalError
				if errors.As(err, &refusalErr) {
					_, usage := e.recordDecisionRefusal(
						clientIDFromContext(ctx), cand, sel.Route.ID, "", respBytes,
						latMs, latMs, &accountedAttempts, &attempts, scrubVals, refusalErr,
					)
					if rec != nil {
						rec.Gateway.Attempts = attempts
						e.finalizeRecord(rec, cand, attempts, usage, http.StatusUnprocessableEntity, resp.Header, respBytes, needBridge, scrubVals, started, ErrKindDecisionRefusal)
					}
					return nil, refusalErr
				}
				fc := ClassifyHTTPFailure(http.StatusBadGateway, []byte(err.Error()), nil, cand.Plan.ID, e.health(), cand.CredentialRef)
				e.applyFailure(cand, fc, time.Since(attStart).Milliseconds(), sel.Route.ID, "", http.StatusBadGateway, &accountedAttempts)
				lastErr = err
				continue
			}
			dresp.Calibrated = cand.Calibrated
			dresp.Mode = cand.DecisionMode
		}

		attempts = append(attempts, shared.GatewayAttempt{
			Plan: cand.Plan.ID, CredentialRef: cand.CredentialRef, Model: cand.Target.Model, Protocol: cand.EndpointProto,
			Status: resp.StatusCode, LatencyMs: latMs, TTFTMs: latMs,
		})
		e.recordSuccess(ctx, sel, cand, dresp.Usage, latMs, time.Since(started).Milliseconds(), 0, false, &accountedAttempts, &retry)
		e.finalizeRecord(rec, cand, attempts, dresp.Usage, resp.StatusCode, resp.Header, respBytes, needBridge, scrubVals, started, "")
		return dresp, nil
	}

	if len(attempts) == 0 {
		if rateErr, upstreamErr := preDispatchCooldownSelectionError(sel.Route.ID, skippedCooling, len(sel.Candidates)); rateErr != nil {
			e.recordRouterRejection(sel.Route.ID, model, config.ProtocolTypeSafeJev, sig.SessionKey, http.StatusTooManyRequests, rateErr.Kind, started)
			if rec != nil {
				rec.Gateway.Attempts = attempts
				e.finalizeRecord(rec, router.Candidate{}, attempts, shared.TokenUsage{}, http.StatusTooManyRequests, nil, nil, false, nil, started, "gateway")
			}
			return nil, rateErr
		} else if upstreamErr != nil {
			e.recordRouterRejection(sel.Route.ID, model, config.ProtocolTypeSafeJev, sig.SessionKey, http.StatusServiceUnavailable, ErrKindUpstreamUnavailable, started)
			if rec != nil {
				rec.Gateway.Attempts = attempts
				e.finalizeRecord(rec, router.Candidate{}, attempts, shared.TokenUsage{}, http.StatusServiceUnavailable, nil, nil, false, nil, started, "gateway")
			}
			return nil, upstreamErr
		}
	}
	if rec != nil {
		rec.Gateway.Attempts = attempts
		e.finalizeRecord(rec, router.Candidate{}, attempts, shared.TokenUsage{}, http.StatusBadGateway, nil, nil, false, nil, started, "decision_failed")
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("decision invocation failed")
	}
	return nil, lastErr
}
