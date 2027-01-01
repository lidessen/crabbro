package executor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/lidessen/crabbro/internal/gateway/clientid"
	"github.com/lidessen/crabbro/internal/gateway/codec"
	"github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/gateway/ir"
	"github.com/lidessen/crabbro/internal/gateway/ledger"
	"github.com/lidessen/crabbro/internal/gateway/provider"
	"github.com/lidessen/crabbro/internal/gateway/router"
	"github.com/lidessen/crabbro/internal/scrub"
	"github.com/lidessen/crabbro/internal/secret"
	"github.com/lidessen/crabbro/internal/shared"
	"github.com/lidessen/crabbro/internal/transform"
)

type candidateAttempt struct {
	r                    *http.Request
	w                    http.ResponseWriter
	rec                  *shared.Request
	cand                 router.Candidate
	sel                  *router.Selection
	ingress              codec.IngressInfo
	rawBody              []byte
	attempts             *[]shared.GatewayAttempt
	accountedAttempts    *int
	retry                *attemptRetry
	state                *provider.AttemptState
	exStarted, attStart  time.Time
	auth                 Authenticator
	scrubVals            []string
	needBridge           bool
	bridgeState          any
	geminiDecisionReq    *ir.DecisionRequest
	upBody               []byte
	tr                   http.RoundTripper
	upReq                *http.Request
	cancelReq            context.CancelFunc
	ttftTimer, idleTimer *time.Timer
	resp                 *http.Response
	ttftMs               int64
}

func (e *Executor) prepareUpstreamRequest(a *candidateAttempt) *attemptOutcome {
	r, cand, ingress, rawBody, attempts := a.r, a.cand, a.ingress, a.rawBody, a.attempts
	if ingress.AdvisorMaxTokens != nil {
		body, err := advisorCandidateBody(cand, rawBody, *ingress.AdvisorMaxTokens)
		if err != nil {
			*attempts = append(*attempts, shared.GatewayAttempt{
				Plan: cand.Plan.ID, Model: cand.Target.Model, Protocol: cand.EndpointProto,
				ErrorKind: "advisor_output_limit", ErrorMessage: err.Error(),
			})
			return &attemptOutcome{retryable: true, errMsg: err.Error()}
		}
		rawBody = body
	}
	auth := e.authenticator(cand)
	err := auth.Load(r.Context())
	scrubVals := auth.ScrubValues()
	if err != nil {
		status := http.StatusBadGateway
		msg := "credential unavailable"
		retryable := true
		if _, isSIWC := auth.(*siwcAuthenticator); isSIWC {
			status = http.StatusUnauthorized
			msg = secret.ScrubText(err.Error(), scrubVals...)
			retryable = false
		}
		*attempts = append(*attempts, shared.GatewayAttempt{Plan: cand.Plan.ID, CredentialRef: cand.CredentialRef, Status: status, ErrorKind: ErrKindAuthError, ErrorMessage: msg})
		return &attemptOutcome{status: status, retryable: retryable, errMsg: msg}
	}
	needBridge := cand.EndpointProto != ingress.Protocol
	if needBridge && e.Bridge == nil {
		*attempts = append(*attempts, shared.GatewayAttempt{
			Plan: cand.Plan.ID, CredentialRef: cand.CredentialRef,
			Model:        cand.Target.Model,
			Protocol:     cand.EndpointProto,
			Status:       http.StatusNotImplemented,
			ErrorKind:    "bridge_unavailable",
			ErrorMessage: fmt.Sprintf("cross-protocol bridge %s -> %s not configured", ingress.Protocol, cand.EndpointProto),
		})
		return &attemptOutcome{retryable: true, errMsg: "cross-protocol bridge unavailable"}
	}

	var upBody []byte
	var bridgeState any
	if !needBridge {
		if cand.EndpointProto == config.ProtocolGeminiDecisions {
			a.geminiDecisionReq, err = codec.DecodeGeminiDecisionRequest(rawBody)
		}
		if err == nil {
			upBody, err = codec.PatchModelAndExtraBody(rawBody, cand.EndpointProto, cand.Target.Model, cand.ModelSpec.ExtraBody)
		}
	} else {
		upBody, bridgeState, err = e.Bridge.BuildUpstreamBody(cand, ingress, rawBody)
	}
	if err != nil {
		*attempts = append(*attempts, shared.GatewayAttempt{
			Plan: cand.Plan.ID, CredentialRef: cand.CredentialRef,
			Model:        cand.Target.Model,
			Protocol:     cand.EndpointProto,
			Status:       http.StatusBadRequest,
			ErrorKind:    ErrKindClientBadRequest,
			ErrorMessage: secret.ScrubText(err.Error(), scrubVals...),
		})
		return &attemptOutcome{retryable: false, errMsg: secret.ScrubText(err.Error(), scrubVals...)}
	}

	upURL, err := codec.BuildUpstreamURL(cand.Endpoint.BaseURL, cand.EndpointProto, ingress.Action, cand.Target.Model, ingress.CleanQuery, ingress.Stream)
	if err != nil {
		*attempts = append(*attempts, shared.GatewayAttempt{
			Plan: cand.Plan.ID, CredentialRef: cand.CredentialRef,
			Model:        cand.Target.Model,
			Protocol:     cand.EndpointProto,
			ErrorKind:    ErrKindUpstreamUnavailable,
			ErrorMessage: secret.ScrubText(err.Error(), scrubVals...),
		})
		return &attemptOutcome{retryable: true, errMsg: secret.ScrubText(err.Error(), scrubVals...)}
	}

	targetCtx := candidateTargetContext(cand)
	var mod provider.Module
	var hasMod bool
	var managedAuth bool
	if e.Providers != nil {
		mod, hasMod = e.Providers.Resolve(targetCtx)
		if hasMod {
			if mp, ok := mod.(provider.ManagedAuthProvider); ok && mp.ManagesAuthHeaders() {
				managedAuth = true
			}
		}
	}

	isSIWC := cand.Plan != nil && cand.Plan.SIWC != nil
	var tr http.RoundTripper
	if hasMod && !isSIWC {
		if tp, ok := mod.(provider.TransportProvider); ok {
			if customRT, ok := tp.TransportFor(targetCtx); ok && customRT != nil {
				tr = customRT
			}
		}
	}
	if managedAuth && !isSIWC && tr == nil {
		msg := "managed transport unavailable"
		*attempts = append(*attempts, shared.GatewayAttempt{
			Plan: cand.Plan.ID, CredentialRef: cand.CredentialRef,
			Model:        cand.Target.Model,
			Protocol:     cand.EndpointProto,
			Status:       http.StatusBadGateway,
			ErrorKind:    ErrKindUpstreamUnavailable,
			ErrorMessage: msg,
		})
		return &attemptOutcome{status: http.StatusBadGateway, retryable: true, errMsg: msg}
	}
	if tr == nil {
		tr, err = e.Transports.ForProxy(cand.Plan.ProxyURL)
		if err != nil {
			*attempts = append(*attempts, shared.GatewayAttempt{
				Plan: cand.Plan.ID, CredentialRef: cand.CredentialRef,
				Model:        cand.Target.Model,
				Protocol:     cand.EndpointProto,
				ErrorKind:    ErrKindUpstreamUnavailable,
				ErrorMessage: secret.ScrubText(err.Error(), scrubVals...),
			})
			return &attemptOutcome{retryable: true, errMsg: secret.ScrubText(err.Error(), scrubVals...)}
		}
	}

	reqCtx, cancelReq := context.WithCancel(r.Context())
	a.cancelReq = cancelReq
	ttftTimer := time.AfterFunc(cand.Plan.Timeout.TTFTDuration(), cancelReq)

	upReq, err := http.NewRequestWithContext(reqCtx, http.MethodPost, upURL, bytes.NewReader(upBody))
	if err != nil {
		ttftTimer.Stop()
		return &attemptOutcome{retryable: true, errMsg: secret.ScrubText(err.Error(), scrubVals...)}
	}
	upReq.Header = r.Header.Clone()
	stripProxyHopHeaders(upReq.Header)
	upReq.Header.Del(router.UrgencyHeader)
	upReq.Header.Del(router.HeaderExcludeFamilies)
	upReq.Header.Del(router.HeaderOnlyFamilies)
	upReq.Header.Del(router.HeaderSession)
	upReq.Header.Del(clientid.HeaderClient)
	if needBridge {
		stripSourceProtocolHeaders(upReq.Header, ingress.Protocol, cand.EndpointProto)
	}
	upReq.Header.Del("Accept-Encoding")
	upReq.Header.Set("Content-Type", "application/json")
	codec.InjectUpstreamAuth(upReq.Header, cand.Endpoint, cand.EndpointProto, "")
	if upReq.Header.Get("User-Agent") == "" {
		upReq.Header.Set("User-Agent", "crabbro-gateway/1.0")
	}
	var sessionKey string
	if a.sel != nil {
		sessionKey = a.sel.Signals.SessionKey
	}
	state := a.state
	if state == nil && a.retry != nil {
		state = &a.retry.state
	}
	if e.Providers != nil {
		ingressHeaders := r.Header.Clone()
		ingressHeaders.Del(router.HeaderExcludeFamilies)
		ingressHeaders.Del(router.HeaderOnlyFamilies)
		ingressHeaders.Del(router.HeaderSession)
		attemptIn := &provider.AttemptInput{
			Headers: upReq.Header,
			Body:    upBody,
		}
		err = e.Providers.AdaptAttempt(provider.AttemptContext{
			Target:          targetCtx,
			IngressProtocol: ingress.Protocol,
			Action:          ingress.Action,
			Method:          upReq.Method,
			TargetPath:      upReq.URL.Path,
			SessionKey:      sessionKey,
			IngressHeaders:  ingressHeaders,
			State:           state,
		}, attemptIn, cand.Endpoint.AuthHeader)
		if err == nil {
			if attemptIn.Headers == nil {
				attemptIn.Headers = make(http.Header)
			}
			upReq.Header = attemptIn.Headers
			upBody = attemptIn.Body
			enforcePostAdapterHeaders(upReq.Header, cand.Endpoint, cand.EndpointProto)
		}
	}
	if err == nil {
		upBody, err = e.transformUpstreamRequest(upReq, upBody, cand)
	}
	if err == nil && cand.EndpointProto == config.ProtocolAnthropic && !e.isNativeAnthropic(targetCtx) {
		upBody, err = codec.NormalizeAnthropicCompatibleMessages(upBody)
		if err == nil {
			upBody, err = codec.NormalizeAnthropicCompatibleTools(upBody)
		}
		if err == nil {
			upBody, err = transform.Request(upReq, upBody, cand.Endpoint.AuthHeader)
		}
	}
	if err != nil {
		ttftTimer.Stop()
		*attempts = append(*attempts, shared.GatewayAttempt{Plan: cand.Plan.ID, CredentialRef: cand.CredentialRef, Model: cand.Target.Model, Protocol: cand.EndpointProto, Status: http.StatusBadRequest, ErrorKind: ErrKindClientBadRequest, ErrorMessage: secret.ScrubText(err.Error(), scrubVals...)})
		return &attemptOutcome{retryable: false, errMsg: secret.ScrubText(err.Error(), scrubVals...)}
	}
	if sa, ok := auth.(*siwcAuthenticator); ok {
		if sessionKey != "" {
			sa.sessionKey = sessionKey
		} else {
			sa.sessionKey = ingress.SessionHint
		}
	}
	upBody, err = auth.Prepare(upReq, upBody)
	if err != nil {
		ttftTimer.Stop()
		return &attemptOutcome{status: http.StatusUnauthorized, errMsg: secret.ScrubText(err.Error(), scrubVals...)}
	}

	a.rawBody, a.auth, a.scrubVals = rawBody, auth, scrubVals
	a.needBridge, a.bridgeState, a.upBody = needBridge, bridgeState, upBody
	a.tr, a.upReq, a.ttftTimer = tr, upReq, ttftTimer
	return nil
}

func candidateTargetContext(cand router.Candidate) provider.TargetContext {
	ctx := provider.TargetContext{
		CredentialRef: cand.CredentialRef,
		Protocol:      cand.EndpointProto,
		Model:         cand.Target.Model,
	}
	if cand.Endpoint != nil {
		ctx.BaseURL = cand.Endpoint.BaseURL
	}
	if cand.Plan != nil {
		ctx.ProviderID = cand.Plan.Provider
		ctx.PlanID = cand.Plan.ID
		if len(cand.Plan.Endpoints) > 0 {
			ctx.Endpoints = make(map[string]string, len(cand.Plan.Endpoints))
			for proto, ep := range cand.Plan.Endpoints {
				if ep != nil {
					ctx.Endpoints[proto] = ep.BaseURL
				}
			}
		}
	}
	return ctx
}

func enforcePostAdapterHeaders(h http.Header, ep codec.AuthEndpoint, proto string) {
	if h == nil {
		return
	}
	stripProxyHopHeaders(h)
	h.Del("Host")
	h.Del("Content-Length")
	h.Del(router.HeaderExcludeFamilies)
	h.Del(router.HeaderOnlyFamilies)
	h.Del(router.HeaderSession)
	codec.InjectCredential(h, ep, proto, "")
}

func (e *Executor) isNativeAnthropic(target provider.TargetContext) bool {
	if e == nil || e.Providers == nil {
		return false
	}
	mod, ok := e.Providers.Resolve(target)
	return ok && mod.Spec().Quirks.NativeAnthropic
}

func (e *Executor) executeRoundTrip(a *candidateAttempt) *attemptOutcome {
	r, cand, sel, ingress, attempts, accountedAttempts, attStart := a.r, a.cand, a.sel, a.ingress, a.attempts, a.accountedAttempts, a.attStart
	auth, scrubVals, tr, upReq, upBody, ttftTimer, cancelReq := a.auth, a.scrubVals, a.tr, a.upReq, a.upBody, a.ttftTimer, a.cancelReq
	doRoundTrip := tr.RoundTrip
	if e.roundTrip != nil {
		doRoundTrip = e.roundTrip
	}
	resp, err := doRoundTrip(upReq)
	if err == nil && resp.StatusCode == http.StatusUnauthorized {
		retry, authErr := auth.HandleUnauthorized(r.Context(), upReq, upBody)
		scrubVals = auth.ScrubValues()
		a.scrubVals = scrubVals
		if authErr != nil {
			resp.Body.Close()
			ttftTimer.Stop()
			msg := secret.ScrubText(authErr.Error(), scrubVals...)
			if msg == "" {
				msg = "authentication refresh failed"
			}
			*attempts = append(*attempts, shared.GatewayAttempt{Plan: cand.Plan.ID, CredentialRef: cand.CredentialRef, Status: http.StatusUnauthorized, ErrorKind: ErrKindAuthError, ErrorMessage: msg})
			return &attemptOutcome{status: http.StatusUnauthorized, errMsg: msg}
		}
		if retry {
			resp.Body.Close()
			resp, err = doRoundTrip(upReq)
		}
	}

	ttftTimer.Stop()
	ttftMs := time.Since(attStart).Milliseconds()
	if r.Context().Err() != nil {
		if resp != nil {
			resp.Body.Close()
		}
		return &attemptOutcome{}
	}
	if err != nil {
		fc := ClassifyHTTPFailure(0, []byte(secret.ScrubText(err.Error(), scrubVals...)), nil, cand.Plan.ID, e.health(), cand.CredentialRef)
		e.applyFailureForClient(clientIDFromContext(r.Context()), cand, fc, ttftMs, sel.Route.ID, sel.Signals.SessionKey, 0, accountedAttempts, shared.TokenUsage{})
		*attempts = append(*attempts, shared.GatewayAttempt{
			Plan: cand.Plan.ID, CredentialRef: cand.CredentialRef,
			Model:           cand.Target.Model,
			Protocol:        cand.EndpointProto,
			Status:          http.StatusBadGateway,
			ErrorKind:       fc.Kind,
			ErrorMessage:    secret.ScrubText(err.Error(), scrubVals...),
			LatencyMs:       ttftMs,
			CooldownApplied: fc.CooldownLabel,
		})
		return &attemptOutcome{retryable: true, errMsg: secret.ScrubText(err.Error(), scrubVals...)}
	}

	if e.Ledger != nil && e.Ledger.Calibrator != nil {
		e.Ledger.Calibrator.UpdateHeaders(cand.Plan.ID, resp.Header, time.Now().UTC())
	}
	if ingress.Stream {
		idle := cand.Plan.Timeout.IdleDuration()
		timer := time.AfterFunc(idle, cancelReq)
		a.idleTimer = timer
		resp.Body = &streamIdleBody{ReadCloser: resp.Body, timer: timer, idle: idle}
	}

	// Non-2xx response -> read bounded body, classify, cooldown, failover if retryable.
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		errBody, readErr := transform.ReadResponse(resp.Body)
		resp.Body.Close()
		if r.Context().Err() != nil {
			return &attemptOutcome{}
		}
		if readErr == nil && !strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "text/event-stream") {
			resp.Header, errBody, readErr = transform.Response(resp.Header, errBody, cand.Endpoint.AuthHeader, planResponseTransform(cand.Plan), cand.Endpoint.ResponseTransform, cand.ModelSpec.ResponseTransform)
			resp.Header = scrub.ScrubHeaders(resp.Header, scrubVals, cand.Endpoint.AuthHeader)
			errBody = []byte(scrub.ScrubText(string(errBody), scrubVals...))
		}
		resp.Header = scrub.ScrubHeaders(resp.Header, scrubVals, cand.Endpoint.AuthHeader)
		errBody = []byte(scrub.ScrubText(string(errBody), scrubVals...))
		if readErr != nil {
			latMs := time.Since(attStart).Milliseconds()
			fc := planUnavailableFailure("upstream server error (502)")
			e.applyFailureForClient(clientIDFromContext(r.Context()), cand, fc, latMs, sel.Route.ID, sel.Signals.SessionKey, http.StatusBadGateway, accountedAttempts, shared.TokenUsage{})
			*attempts = append(*attempts, shared.GatewayAttempt{
				Plan: cand.Plan.ID, CredentialRef: cand.CredentialRef,
				Model:           cand.Target.Model,
				Protocol:        cand.EndpointProto,
				Status:          resp.StatusCode,
				ErrorKind:       fc.Kind,
				ErrorMessage:    "upstream response normalization failed",
				LatencyMs:       latMs,
				CooldownApplied: fc.CooldownLabel,
			})
			return &attemptOutcome{retryable: true, errMsg: "upstream response normalization failed"}
		}
		latMs := time.Since(attStart).Milliseconds()
		usage := extractErrorBodyUsage(cand.EndpointProto, resp.Header.Get("Content-Type"), errBody)
		fc := ClassifyHTTPFailure(resp.StatusCode, errBody, resp.Header, cand.Plan.ID, e.health(), cand.CredentialRef)
		a.retry.noteQuotaFailure(cand, fc)
		epoch := e.applyFailureForClient(clientIDFromContext(r.Context()), cand, fc, latMs, sel.Route.ID, sel.Signals.SessionKey, resp.StatusCode, accountedAttempts, usage)

		ctxMin := 0
		if fc.ContextOnly && cand.ModelSpec != nil && cand.ModelSpec.HasKnownContextWindow() {
			ctxMin = cand.ModelSpec.ContextWindow
		}
		*attempts = append(*attempts, shared.GatewayAttempt{
			Plan: cand.Plan.ID, CredentialRef: cand.CredentialRef,
			Model:           cand.Target.Model,
			Protocol:        cand.EndpointProto,
			Status:          resp.StatusCode,
			ErrorKind:       fc.Kind,
			ErrorMessage:    secret.ScrubText(fc.Summary, scrubVals...),
			LatencyMs:       latMs,
			CooldownApplied: fc.CooldownLabel,
		})
		return &attemptOutcome{
			retryable:      fc.Retryable,
			vendorRejected: fc.Kind == ErrKindVendorRejection,
			vendorEpoch:    epoch,
			contextMin:     ctxMin,
			status:         resp.StatusCode,
			headers:        resp.Header.Clone(),
			errBody:        errBody,
			errMsg:         secret.ScrubText(fc.Summary, scrubVals...),
		}
	}

	if err := auth.ProcessResponse(resp, ingress.Stream); err != nil {
		return &attemptOutcome{retryable: true, errMsg: secret.ScrubText(err.Error(), scrubVals...)}
	}

	a.resp, a.ttftMs = resp, ttftMs
	return nil
}

func (e *Executor) handleSSEAttempt(a *candidateAttempt) attemptOutcome {
	r, w, rec, cand, sel, ingress := a.r, a.w, a.rec, a.cand, a.sel, a.ingress
	attempts, resp, bridgeState, scrubVals, accountedAttempts, exStarted, attStart := a.attempts, a.resp, a.bridgeState, a.scrubVals, a.accountedAttempts, a.exStarted, a.attStart
	peeked, sseRest, sseErrCode, sseErrMsg, hasSSEErr, emptyEOF := peekFirstSSE(resp.Body, cand.EndpointProto)
	if r.Context().Err() != nil {
		resp.Body.Close()
		latMs := time.Since(attStart).Milliseconds()
		usage := extractSSEUsage(cand.EndpointProto, peeked)
		e.recordFailureLedgerForClient(clientIDFromContext(r.Context()), cand, sel.Route.ID, sel.Signals.SessionKey, statusClientClosedRequest, clientCanceled, latMs, usage, time.Now().UTC(), accountedAttempts)
		*attempts = append(*attempts, shared.GatewayAttempt{
			Plan: cand.Plan.ID, CredentialRef: cand.CredentialRef,
			Model:     cand.Target.Model,
			Protocol:  cand.EndpointProto,
			Status:    statusClientClosedRequest,
			ErrorKind: clientCanceled,
			LatencyMs: latMs,
		})
		return attemptOutcome{}
	}
	if hasSSEErr || emptyEOF {
		resp.Body.Close()
		latMs := time.Since(attStart).Milliseconds()
		if emptyEOF {
			sseErrCode, sseErrMsg = "empty_stream", "upstream SSE stream closed with no events"
		}
		sseErrCode = secret.ScrubText(sseErrCode, scrubVals...)
		sseErrMsg = secret.ScrubText(sseErrMsg, scrubVals...)
		usage := extractSSEUsage(cand.EndpointProto, peeked)
		fc := classifySSEFailure(sseErrCode, sseErrMsg, resp.Header, cand.Plan.ID, e.health(), cand.CredentialRef)
		a.retry.noteQuotaFailure(cand, fc)
		status := sseFailureStatus(fc.Kind)
		e.applyFailureForClient(clientIDFromContext(r.Context()), cand, fc, latMs, sel.Route.ID, sel.Signals.SessionKey, status, accountedAttempts, usage)
		ctxMin := 0
		if fc.ContextOnly && cand.ModelSpec != nil && cand.ModelSpec.HasKnownContextWindow() {
			ctxMin = cand.ModelSpec.ContextWindow
		}
		*attempts = append(*attempts, shared.GatewayAttempt{
			Plan: cand.Plan.ID, CredentialRef: cand.CredentialRef,
			Model:           cand.Target.Model,
			Protocol:        cand.EndpointProto,
			Status:          200,
			ErrorKind:       fc.Kind,
			ErrorMessage:    secret.ScrubText(sseErrMsg, scrubVals...),
			LatencyMs:       latMs,
			CooldownApplied: fc.CooldownLabel,
		})
		return attemptOutcome{retryable: fc.Retryable, contextMin: ctxMin, errMsg: secret.ScrubText(sseErrMsg, scrubVals...)}
	}

	// Commit streaming response downstream!
	*attempts = append(*attempts, shared.GatewayAttempt{
		Plan: cand.Plan.ID, CredentialRef: cand.CredentialRef,
		Model:    cand.Target.Model,
		Protocol: cand.EndpointProto,
		Status:   resp.StatusCode,
	})

	e.commitStream(w, r, rec, cand, sel, ingress, *attempts, resp, peeked, sseRest, bridgeState, scrubVals, accountedAttempts, a.retry, exStarted, attStart)
	return attemptOutcome{committed: true}
}

func (e *Executor) finishJSONAttempt(a *candidateAttempt) attemptOutcome {
	r, w, rec, cand, sel, ingress, rawBody := a.r, a.w, a.rec, a.cand, a.sel, a.ingress, a.rawBody
	attempts, resp, bridgeState, scrubVals, accountedAttempts, exStarted, attStart := a.attempts, a.resp, a.bridgeState, a.scrubVals, a.accountedAttempts, a.exStarted, a.attStart
	needBridge, ttftMs := a.needBridge, a.ttftMs
	// Non-streaming 2xx response.
	defer resp.Body.Close()
	respBytes, readErr := transform.ReadResponse(resp.Body)
	if readErr == nil {
		resp.Header, respBytes, readErr = transform.Response(resp.Header, respBytes, cand.Endpoint.AuthHeader, planResponseTransform(cand.Plan), cand.Endpoint.ResponseTransform, cand.ModelSpec.ResponseTransform)
		resp.Header = scrub.ScrubHeaders(resp.Header, scrubVals, cand.Endpoint.AuthHeader)
		respBytes = []byte(scrub.ScrubText(string(respBytes), scrubVals...))
	}
	latMs := time.Since(attStart).Milliseconds()
	if readErr != nil {
		if r.Context().Err() != nil {
			return attemptOutcome{}
		}
		fc := ClassifyHTTPFailure(http.StatusBadGateway, []byte(readErr.Error()), nil, cand.Plan.ID, e.health(), cand.CredentialRef)
		e.applyFailureForClient(clientIDFromContext(r.Context()), cand, fc, latMs, sel.Route.ID, sel.Signals.SessionKey, http.StatusBadGateway, accountedAttempts, shared.TokenUsage{})
		*attempts = append(*attempts, shared.GatewayAttempt{
			Plan: cand.Plan.ID, CredentialRef: cand.CredentialRef,
			Model:           cand.Target.Model,
			Protocol:        cand.EndpointProto,
			Status:          resp.StatusCode,
			ErrorKind:       fc.Kind,
			ErrorMessage:    secret.ScrubText(readErr.Error(), scrubVals...),
			LatencyMs:       latMs,
			CooldownApplied: fc.CooldownLabel,
		})
		return attemptOutcome{retryable: true, errMsg: secret.ScrubText(readErr.Error(), scrubVals...)}
	}

	outStatus := resp.StatusCode
	outHdr := resp.Header.Clone()
	outBody := respBytes
	var usage shared.TokenUsage
	if !needBridge {
		var decErr error
		switch cand.EndpointProto {
		case config.ProtocolOpenAIDecisions:
			var dreq *ir.DecisionRequest
			dreq, decErr = codec.DecodeOpenAIDecisionsRequest(rawBody)
			if decErr == nil {
				_, decErr = codec.DecodeOpenAIDecisionsResponse(respBytes, dreq)
			}
		case config.ProtocolGeminiDecisions:
			_, decErr = codec.DecodeGeminiDecisionResponse(respBytes, a.geminiDecisionReq, cand.Target.Model)
		}
		var refusalErr *ir.DecisionRefusalError
		if cand.EndpointProto == config.ProtocolOpenAIDecisions && errors.As(decErr, &refusalErr) {
			// Same-protocol openai-decisions supports native per-question refusal
			// answers; pass through the 200 payload without retrying or cooling health.
			decErr = nil
		}
		if decErr != nil {
			msg := secret.ScrubText(decErr.Error(), scrubVals...)
			fc := ClassifyHTTPFailure(http.StatusBadGateway, []byte(msg), nil, cand.Plan.ID, e.health(), cand.CredentialRef)
			e.applyFailureForClient(clientIDFromContext(r.Context()), cand, fc, latMs, sel.Route.ID, sel.Signals.SessionKey, http.StatusBadGateway, accountedAttempts, shared.TokenUsage{})
			*attempts = append(*attempts, shared.GatewayAttempt{Plan: cand.Plan.ID, CredentialRef: cand.CredentialRef, Model: cand.Target.Model, Protocol: cand.EndpointProto, Status: http.StatusBadGateway, ErrorKind: fc.Kind, ErrorMessage: msg, LatencyMs: latMs})
			return attemptOutcome{retryable: true, errMsg: msg}
		}
		usage = codec.ExtractUsageJSON(cand.EndpointProto, respBytes)
	} else {
		var trErr error
		outStatus, outHdr, outBody, usage, trErr = e.Bridge.TranslateResponse(cand, ingress, bridgeState, resp.StatusCode, resp.Header, respBytes)
		if trErr != nil {
			var refusalErr *ir.DecisionRefusalError
			if errors.As(trErr, &refusalErr) {
				return e.finishDecisionRefusal(a, latMs, respBytes, refusalErr)
			}
			fc := ClassifyHTTPFailure(http.StatusBadGateway, []byte(trErr.Error()), nil, cand.Plan.ID, e.health(), cand.CredentialRef)
			e.applyFailureForClient(clientIDFromContext(r.Context()), cand, fc, latMs, sel.Route.ID, sel.Signals.SessionKey, http.StatusBadGateway, accountedAttempts, shared.TokenUsage{})
			*attempts = append(*attempts, shared.GatewayAttempt{
				Plan: cand.Plan.ID, CredentialRef: cand.CredentialRef,
				Model:        cand.Target.Model,
				Protocol:     cand.EndpointProto,
				Status:       http.StatusBadGateway,
				ErrorKind:    fc.Kind,
				ErrorMessage: secret.ScrubText(trErr.Error(), scrubVals...),
				LatencyMs:    latMs,
			})
			return attemptOutcome{retryable: true, errMsg: secret.ScrubText(trErr.Error(), scrubVals...)}
		}
	}

	if !ingress.Stream && ingress.Family == config.FamilyGenerative && ingress.Action != "count_tokens" {
		if fc, failed := classifyGenerationResponse(ingress.Protocol, outBody); failed {
			e.applyFailureForClient(clientIDFromContext(r.Context()), cand, fc, latMs, sel.Route.ID, sel.Signals.SessionKey, http.StatusBadGateway, accountedAttempts, shared.TokenUsage{})
			*attempts = append(*attempts, shared.GatewayAttempt{
				Plan: cand.Plan.ID, CredentialRef: cand.CredentialRef,
				Model: cand.Target.Model, Protocol: cand.EndpointProto,
				Status: http.StatusBadGateway, ErrorKind: fc.Kind,
				ErrorMessage: fc.Summary, LatencyMs: latMs, CooldownApplied: fc.CooldownLabel,
			})
			return attemptOutcome{retryable: fc.Retryable, errMsg: fc.Summary}
		}
	}

	if !needBridge {
		// Remember which upstream minted each thinking signature so the
		// next same-protocol turn can preserve it only for that target.
		e.Signatures.RecordResponse(cand.EndpointProto, codec.CandidateSignatureOrigin(cand), respBytes)
	}

	*attempts = append(*attempts, shared.GatewayAttempt{
		Plan: cand.Plan.ID, CredentialRef: cand.CredentialRef,
		Model:     cand.Target.Model,
		Protocol:  cand.EndpointProto,
		Status:    outStatus,
		TTFTMs:    ttftMs,
		LatencyMs: latMs,
	})

	copyResponseHeaders(w.Header(), outHdr)
	if needBridge && outHdr.Get("X-Crabbro-Decision-Images") == "preserved" {
		w.Header().Set("X-Crabbro-Decision-Images", "preserved")
	}
	setTraceHeaders(w.Header(), sel.Route.ID, cand, len(*attempts), needBridge)
	w.Header().Del("Content-Length")
	w.Header().Set("Content-Length", strconv.Itoa(len(outBody)))
	w.WriteHeader(outStatus)
	_, _ = w.Write(outBody)

	e.recordSuccess(r.Context(), sel, cand, usage, ttftMs, time.Since(exStarted).Milliseconds(), 0, false, accountedAttempts, a.retry)
	e.finalizeRecord(rec, cand, *attempts, usage, outStatus, outHdr, outBody, needBridge, scrubVals, exStarted, "")
	return attemptOutcome{committed: true}
}

func (e *Executor) recordDecisionRefusal(
	clientID string, cand router.Candidate, routeID, sessionKey string, respBytes []byte,
	latMs, ttftMs int64, accountedAttempts *int, attempts *[]shared.GatewayAttempt,
	scrubVals []string, refusalErr *ir.DecisionRefusalError,
) (string, shared.TokenUsage) {
	msg := secret.ScrubText(refusalErr.Error(), scrubVals...)
	*attempts = append(*attempts, shared.GatewayAttempt{
		Plan:          cand.Plan.ID,
		CredentialRef: cand.CredentialRef,
		Model:         cand.Target.Model,
		Protocol:      cand.EndpointProto,
		Status:        http.StatusUnprocessableEntity,
		ErrorKind:     ErrKindDecisionRefusal,
		ErrorMessage:  msg,
		LatencyMs:     latMs,
	})
	usage := codec.ExtractUsageJSON(cand.EndpointProto, respBytes)
	if e.Ledger != nil {
		_ = e.Ledger.Record(ledger.UsageEntry{
			Timestamp:        time.Now().UTC(),
			PlanID:           cand.Plan.ID,
			Model:            cand.Target.Model,
			Protocol:         cand.EndpointProto,
			RouteID:          routeID,
			SessionKey:       sessionKey,
			ClientID:         clientID,
			Status:           http.StatusUnprocessableEntity,
			ErrorKind:        ErrKindDecisionRefusal,
			InputTokens:      usage.InputTokens,
			OutputTokens:     usage.OutputTokens,
			CacheReadTokens:  usage.CacheReadTokens,
			CacheWriteTokens: usage.CacheWriteTokens,
			ReasoningTokens:  usage.ReasoningTokens,
			TotalTokens:      usage.Total(),
			TTFTMs:           ttftMs,
			DurationMs:       latMs,
			IsRetry:          accountedAttempts != nil && *accountedAttempts > 0,
		})
	}
	return msg, usage
}

func (e *Executor) finishDecisionRefusal(a *candidateAttempt, latMs int64, respBytes []byte, refusalErr *ir.DecisionRefusalError) attemptOutcome {
	msg, usage := e.recordDecisionRefusal(
		clientIDFromContext(a.r.Context()), a.cand, a.sel.Route.ID, a.sel.Signals.SessionKey, respBytes,
		latMs, a.ttftMs, a.accountedAttempts, a.attempts, a.scrubVals, refusalErr,
	)
	payload, _ := json.Marshal(map[string]any{
		"error": map[string]any{
			"type":    ErrKindDecisionRefusal,
			"code":    ErrKindDecisionRefusal,
			"message": msg,
		},
	})
	a.w.Header().Set("Content-Type", "application/json")
	setTraceHeaders(a.w.Header(), a.sel.Route.ID, a.cand, len(*a.attempts), a.needBridge)
	a.w.Header().Del("Content-Length")
	a.w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
	a.w.WriteHeader(http.StatusUnprocessableEntity)
	_, _ = a.w.Write(payload)
	e.finalizeRecord(a.rec, a.cand, *a.attempts, usage, http.StatusUnprocessableEntity, a.w.Header(), payload, a.needBridge, a.scrubVals, a.exStarted, ErrKindDecisionRefusal)
	return attemptOutcome{committed: true}
}

func stripSourceProtocolHeaders(headers http.Header, source, target string) {
	var prefixes []string
	switch source {
	case config.ProtocolAnthropic:
		if target != config.ProtocolAnthropic {
			prefixes = []string{"anthropic-", "x-claude-"}
		}
	case config.ProtocolGemini, config.ProtocolGeminiDecisions:
		if target != config.ProtocolGemini && target != config.ProtocolGeminiDecisions {
			prefixes = []string{"x-goog-"}
		}
	case config.ProtocolOpenAIChat, config.ProtocolOpenAIResponses, config.ProtocolOpenAIDecisions:
		if target != config.ProtocolOpenAIChat && target != config.ProtocolOpenAIResponses && target != config.ProtocolOpenAIDecisions {
			prefixes = []string{"openai-"}
		}
	}
	for key := range headers {
		for _, prefix := range prefixes {
			if strings.HasPrefix(strings.ToLower(key), prefix) {
				delete(headers, key)
				break
			}
		}
	}
}

func planRequestTransform(plan *config.Plan) transform.Spec {
	if plan == nil {
		return transform.Spec{}
	}
	return plan.RequestTransform
}

func planResponseTransform(plan *config.Plan) transform.ResponseSpec {
	if plan == nil {
		return transform.ResponseSpec{}
	}
	return plan.ResponseTransform
}

func extractSSEUsage(proto string, body []byte) shared.TokenUsage {
	if len(body) == 0 {
		return shared.TokenUsage{}
	}
	tap := codec.NewUsageTap(proto)
	_, _ = tap.Write(body)
	if body[len(body)-1] != '\n' {
		_, _ = tap.Write([]byte{'\n'})
	}
	return tap.Usage()
}

func extractErrorBodyUsage(proto, contentType string, body []byte) shared.TokenUsage {
	if strings.Contains(strings.ToLower(contentType), "text/event-stream") {
		return extractSSEUsage(proto, body)
	}
	return codec.ExtractUsageJSON(proto, body)
}

func sseFailureStatus(kind string) int {
	switch kind {
	case ErrKindRateLimit:
		return http.StatusTooManyRequests
	case ErrKindQuotaExhausted:
		return http.StatusPaymentRequired
	case ErrKindAuthError:
		return http.StatusUnauthorized
	case ErrKindModelUnavailable:
		return http.StatusNotFound
	case ErrKindContextOverflow, ErrKindClientBadRequest, ErrKindVendorRejection:
		return http.StatusBadRequest
	case ErrKindDecisionRefusal:
		return http.StatusUnprocessableEntity
	default:
		return http.StatusBadGateway
	}
}
