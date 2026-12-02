// Package executor executes gateway requests against ranked upstream candidates
// with bounded request buffering, first-SSE-event peek failover, cooldowns, and
// scrubbed observation capture.
package executor

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/lidessen/crabbro/internal/capture"
	"github.com/lidessen/crabbro/internal/gateway/codec"
	"github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/gateway/ir"
	"github.com/lidessen/crabbro/internal/gateway/ledger"
	"github.com/lidessen/crabbro/internal/gateway/router"
	"github.com/lidessen/crabbro/internal/scrub"
	"github.com/lidessen/crabbro/internal/secret"
	"github.com/lidessen/crabbro/internal/shared"
	"github.com/lidessen/crabbro/internal/siwc"
	"github.com/lidessen/crabbro/internal/transform"
)

const (
	CapturePreview      = "preview"
	CaptureMetadataOnly = "metadata-only"
	CaptureOff          = "off"

	maxSSEPeekBytes           = 64 * 1024
	statusClientClosedRequest = 499
	clientCanceled            = "client_canceled"
)

var errChatStreamDone = errors.New("chat stream complete")

// BridgeHandler adapts cross-protocol Generative requests and Decision->Generative
// emulation requests across the canonical IRs.
type BridgeHandler interface {
	BuildUpstreamBody(cand codec.Target, ingress codec.IngressInfo, rawBody []byte) (upstreamBody []byte, state any, err error)
	TranslateResponse(cand codec.Target, ingress codec.IngressInfo, state any, status int, hdr http.Header, body []byte) (outStatus int, outHdr http.Header, outBody []byte, usage shared.TokenUsage, err error)
	TranslateStream(cand codec.Target, ingress codec.IngressInfo, state any, peeked []byte, src io.ReadCloser, dst io.Writer, flusher http.Flusher) (shared.TokenUsage, error)
	EncodeDecision(dreq *ir.DecisionRequest) ([]byte, error)
	DecodeDecisionResponse(cand codec.Target, state any, body []byte) (*ir.DecisionResponse, error)
}

// Executor executes routed HTTP and internal Decision calls.
type Executor struct {
	Router         *router.Router
	Secrets        *secret.Store
	Ledger         *ledger.Store
	Sink           capture.ExchangeSink
	Transports     *TransportPool
	Bridge         BridgeHandler
	CaptureMode    string
	MaxRequestBody int64
	SIWCClient     siwc.Client
	roundTrip      func(*http.Request) (*http.Response, error)

	// Signatures tracks in-memory thinking-signature provenance so the
	// same-protocol fast path can preserve signed history for the upstream
	// that minted it and strip it everywhere else.
	Signatures *codec.SignatureProvenance

	// AutoResetSignal is invoked when an upstream attempt is classified as
	// quota exhaustion or rate limiting. Implementations must not block: the
	// gateway uses it to raise the opt-in reset-coupon evaluation off the
	// request path.
	AutoResetSignal func(planID string)
}

// New constructs an Executor with sane defaults.
func New(rtr *router.Router, secrets *secret.Store, ldg *ledger.Store, sink capture.ExchangeSink) *Executor {
	return &Executor{
		Router:         rtr,
		Secrets:        secrets,
		Ledger:         ldg,
		Sink:           sink,
		Transports:     NewTransportPool(),
		CaptureMode:    CapturePreview,
		MaxRequestBody: shared.DefaultMaxGatewayRequestBody,
		Signatures:     codec.NewSignatureProvenance(),
	}
}

// ServeHTTP executes one client HTTP gateway call (with pre-commit failover and SSE peek).
func (e *Executor) ServeHTTP(w http.ResponseWriter, r *http.Request, snap *config.Snapshot, ingress codec.IngressInfo, rawBody []byte) {
	started := time.Now()
	sig := router.ExtractSignals(ingress.Profile, ingress.Protocol, ingress.Family, ingress.RequestedModel, ingress.SessionHint, rawBody)
	sig.RouteOverride = ingress.RouteOverride
	sig.Operation = ingress.Action
	sig.NeedAdvisorOutputLimit = ingress.AdvisorMaxTokens != nil && *ingress.AdvisorMaxTokens == 0

	// Start capture record early (without secrets) if capture is enabled.
	rec := e.startRecord(r, snap, ingress, sig, rawBody, started)

	sel, err := e.Router.Select(r.Context(), snap, sig)
	if r.Context().Err() != nil {
		e.finalizeCanceledRequest(rec, nil, started)
		return
	}
	if err != nil || sel == nil || len(sel.Candidates) == 0 {
		status := http.StatusBadGateway
		errMsg := "no matching gateway route"
		if err != nil {
			errMsg = err.Error()
		}
		errKind := "gateway_routing_error"
		if errors.Is(err, router.ErrWebSearchUnsupported) {
			status = http.StatusBadRequest
			errKind = "invalid_request_error"
		}
		if errors.Is(err, router.ErrCountTokensUnsupported) {
			status = http.StatusBadRequest
			errKind = "invalid_request_error"
		}
		shared.ReportOffloadFailure(r.Context(), shared.OffloadRoutingUnavailable)
		var dec *shared.RouteDecision
		var routeID string
		if sel != nil {
			dec = sel.Decision
			if sel.Route != nil {
				routeID = sel.Route.ID
			}
		}
		if rec != nil {
			rec.Gateway.RouteID = routeID
			if dec != nil {
				clean := *dec
				clean.SessionKey = secret.ScrubText(clean.SessionKey, siwcValues(snap, e.Secrets)...)
				rec.Gateway.RouteDecision = &clean
			}
			rec.Gateway.TurnPhase = sig.TurnPhase
			rec.Gateway.SessionKey = secret.ScrubText(sig.SessionKey, siwcValues(snap, e.Secrets)...)
		}
		e.writeFailure(w, rec, ingress.Protocol, status, errKind, errMsg, started)
		return
	}

	values := siwcValues(snap, e.Secrets)
	sel.Signals.SessionKey = secret.ScrubText(sel.Signals.SessionKey, values...)
	if sel.Decision != nil {
		clean := *sel.Decision
		clean.SessionKey = secret.ScrubText(clean.SessionKey, values...)
		sel.Decision = &clean
	}
	if rec != nil {
		rec.Gateway.RouteID = sel.Route.ID
		rec.Gateway.TurnPhase = sig.TurnPhase
		rec.Gateway.SessionKey = secret.ScrubText(sig.SessionKey, siwcValues(snap, e.Secrets)...)
		rec.Gateway.CacheGravity = sel.CacheGravityMax
		rec.Gateway.RouteDecision = sel.Decision
	}

	maxAttempts := sel.Route.Policy.EffectiveMaxAttempts()
	sel.Candidates = expandCredentialCandidates(sel.Candidates)
	if maxAttempts > len(sel.Candidates) {
		maxAttempts = len(sel.Candidates)
	}

	var attempts []shared.GatewayAttempt
	accountedAttempts := 0
	minContextNeeded := 0
	var lastStatus int
	var lastHeaders http.Header
	var lastErrBody []byte
	var lastErrMsg string

	for i := 0; i < len(sel.Candidates) && len(attempts) < maxAttempts; i++ {
		if r.Context().Err() != nil {
			break
		}
		cand := sel.Candidates[i]
		if e.candidateCooling(cand) {
			continue
		}
		if minContextNeeded > 0 && cand.ModelSpec != nil && cand.ModelSpec.ContextWindow > 0 && cand.ModelSpec.ContextWindow <= minContextNeeded {
			continue
		}

		res := e.tryCandidate(r, w, rec, cand, sel, ingress, rawBody, &attempts, &accountedAttempts, started)
		if res.committed {
			return
		}
		if res.status > 0 {
			lastStatus = res.status
			lastHeaders = res.headers
			lastErrBody = res.errBody
		}
		if res.errMsg != "" {
			lastErrMsg = res.errMsg
		}
		if !res.retryable {
			break
		}
		if res.contextMin > minContextNeeded {
			minContextNeeded = res.contextMin
		}
	}

	if r.Context().Err() != nil {
		e.finalizeCanceledRequest(rec, attempts, started)
		return
	}
	if rec != nil {
		rec.Gateway.Attempts = attempts
	}
	if len(attempts) == 0 {
		shared.ReportOffloadFailure(r.Context(), shared.OffloadRoutingUnavailable)
	} else {
		lastKind := attempts[len(attempts)-1].ErrorKind
		if lastKind == ErrKindUpstreamUnavailable || lastKind == ErrKindRateLimit || lastKind == ErrKindQuotaExhausted {
			shared.ReportOffloadFailure(r.Context(), shared.OffloadUpstreamUnavailable)
		}
	}
	if lastStatus > 0 && len(lastErrBody) > 0 {
		e.writeUpstreamError(w, rec, attempts, lastStatus, lastHeaders, lastErrBody, started)
		return
	}
	if lastStatus == http.StatusUnauthorized && len(attempts) > 0 && attempts[len(attempts)-1].ErrorKind == ErrKindAuthError {
		e.writeFailure(w, rec, ingress.Protocol, http.StatusUnauthorized, ErrKindAuthError, lastErrMsg, started)
		return
	}
	if lastErrMsg == "" {
		lastErrMsg = "all gateway candidates failed"
	}
	e.writeFailure(w, rec, ingress.Protocol, http.StatusBadGateway, "upstream_error", lastErrMsg, started)
}

type attemptOutcome struct {
	committed  bool
	retryable  bool
	contextMin int
	status     int
	headers    http.Header
	errBody    []byte
	errMsg     string
}

func (e *Executor) tryCandidate(
	r *http.Request,
	w http.ResponseWriter,
	rec *shared.Request,
	cand router.Candidate,
	sel *router.Selection,
	ingress codec.IngressInfo,
	rawBody []byte,
	attempts *[]shared.GatewayAttempt,
	accountedAttempts *int,
	exStarted time.Time,
) attemptOutcome {
	attStart := time.Now()
	if ingress.AdvisorMaxTokens != nil {
		body, err := advisorCandidateBody(cand, rawBody, *ingress.AdvisorMaxTokens)
		if err != nil {
			*attempts = append(*attempts, shared.GatewayAttempt{
				Plan: cand.Plan.ID, Model: cand.Target.Model, Protocol: cand.EndpointProto,
				ErrorKind: "advisor_output_limit", ErrorMessage: err.Error(),
			})
			return attemptOutcome{retryable: true, errMsg: err.Error()}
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
		if !auth.DecisionAllowed() {
			status = http.StatusUnauthorized
			msg = secret.ScrubText(err.Error(), scrubVals...)
			retryable = false
		}
		*attempts = append(*attempts, shared.GatewayAttempt{Plan: cand.Plan.ID, CredentialRef: cand.CredentialRef, Status: status, ErrorKind: ErrKindAuthError, ErrorMessage: msg})
		return attemptOutcome{status: status, retryable: retryable, errMsg: msg}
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
		return attemptOutcome{retryable: true, errMsg: "cross-protocol bridge unavailable"}
	}

	var upBody []byte
	var bridgeState any
	if !needBridge {
		upBody, err = codec.PatchModelAndExtraBody(rawBody, cand.EndpointProto, cand.Target.Model, cand.ModelSpec.ExtraBody)
		if err == nil {
			// Same-protocol failover can cross providers/model families. A
			// native body otherwise carries vendor signatures verbatim into
			// the next upstream, which rejects them as invalid.
			upBody, err = codec.NormalizeSameProtocolBody(upBody, cand.EndpointProto, codec.CandidateSignatureOrigin(cand), e.Signatures)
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
		return attemptOutcome{retryable: false, errMsg: secret.ScrubText(err.Error(), scrubVals...)}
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
		return attemptOutcome{retryable: true, errMsg: secret.ScrubText(err.Error(), scrubVals...)}
	}

	tr, err := e.Transports.ForProxy(cand.Plan.ProxyURL)
	if err != nil {
		*attempts = append(*attempts, shared.GatewayAttempt{
			Plan: cand.Plan.ID, CredentialRef: cand.CredentialRef,
			Model:        cand.Target.Model,
			Protocol:     cand.EndpointProto,
			ErrorKind:    ErrKindUpstreamUnavailable,
			ErrorMessage: secret.ScrubText(err.Error(), scrubVals...),
		})
		return attemptOutcome{retryable: true, errMsg: secret.ScrubText(err.Error(), scrubVals...)}
	}

	reqCtx, cancelReq := context.WithCancel(r.Context())
	defer cancelReq()
	ttftTimer := time.AfterFunc(cand.Plan.Timeout.TTFTDuration(), cancelReq)

	upReq, err := http.NewRequestWithContext(reqCtx, http.MethodPost, upURL, bytes.NewReader(upBody))
	if err != nil {
		ttftTimer.Stop()
		return attemptOutcome{retryable: true, errMsg: secret.ScrubText(err.Error(), scrubVals...)}
	}
	upReq.Header = r.Header.Clone()
	stripProxyHopHeaders(upReq.Header)
	upReq.Header.Del("Accept-Encoding")
	upReq.Header.Set("Content-Type", "application/json")
	codec.InjectUpstreamAuth(upReq.Header, cand.Endpoint, cand.EndpointProto, "")
	if upReq.Header.Get("User-Agent") == "" {
		upReq.Header.Set("User-Agent", "crabbro-gateway/1.0")
	}
	upBody, err = transform.Request(upReq, upBody, cand.Endpoint.AuthHeader, cand.Endpoint.RequestTransform, cand.ModelSpec.RequestTransform)
	if err != nil {
		ttftTimer.Stop()
		*attempts = append(*attempts, shared.GatewayAttempt{Plan: cand.Plan.ID, CredentialRef: cand.CredentialRef, Model: cand.Target.Model, Protocol: cand.EndpointProto, Status: http.StatusBadRequest, ErrorKind: ErrKindClientBadRequest, ErrorMessage: secret.ScrubText(err.Error(), scrubVals...)})
		return attemptOutcome{retryable: false, errMsg: secret.ScrubText(err.Error(), scrubVals...)}
	}
	upBody, err = auth.Prepare(upReq, upBody)
	if err != nil {
		ttftTimer.Stop()
		return attemptOutcome{status: http.StatusUnauthorized, errMsg: secret.ScrubText(err.Error(), scrubVals...)}
	}

	if e.Router != nil && e.Router.Health != nil {
		e.Router.Health.AcquireInFlight(cand.Plan.ID)
		defer e.Router.Health.ReleaseInFlight(cand.Plan.ID)
	}

	doRoundTrip := tr.RoundTrip
	if e.roundTrip != nil {
		doRoundTrip = e.roundTrip
	}
	resp, err := doRoundTrip(upReq)
	if err == nil && resp.StatusCode == http.StatusUnauthorized {
		retry, authErr := auth.HandleUnauthorized(r.Context(), upReq, upBody)
		scrubVals = auth.ScrubValues()
		if authErr != nil {
			resp.Body.Close()
			ttftTimer.Stop()
			*attempts = append(*attempts, shared.GatewayAttempt{Plan: cand.Plan.ID, CredentialRef: cand.CredentialRef, Status: http.StatusUnauthorized, ErrorKind: ErrKindAuthError, ErrorMessage: "SIWC refresh failed"})
			return attemptOutcome{status: http.StatusUnauthorized, errMsg: "SIWC refresh failed"}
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
		return attemptOutcome{}
	}
	if err != nil {
		fc := ClassifyHTTPFailure(0, []byte(secret.ScrubText(err.Error(), scrubVals...)), nil, cand.Plan.ID, e.health(), cand.CredentialRef)
		e.applyFailure(cand, fc, ttftMs, sel.Route.ID, sel.Signals.SessionKey, 0, accountedAttempts)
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
		return attemptOutcome{retryable: true, errMsg: secret.ScrubText(err.Error(), scrubVals...)}
	}

	if e.Ledger != nil && e.Ledger.Calibrator != nil {
		e.Ledger.Calibrator.UpdateHeaders(cand.Plan.ID, resp.Header, time.Now().UTC())
	}
	if ingress.AdvisorMaxTokens != nil {
		idle := cand.Plan.Timeout.IdleDuration()
		timer := time.AfterFunc(idle, cancelReq)
		defer timer.Stop()
		resp.Body = &advisorIdleBody{ReadCloser: resp.Body, timer: timer, idle: idle}
	}

	// Non-2xx response -> read bounded body, classify, cooldown, failover if retryable.
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		errBody, readErr := transform.ReadResponse(resp.Body)
		resp.Body.Close()
		if r.Context().Err() != nil {
			return attemptOutcome{}
		}
		if readErr == nil && !strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "text/event-stream") {
			resp.Header, errBody, readErr = transform.Response(resp.Header, errBody, cand.Endpoint.AuthHeader, cand.Endpoint.ResponseTransform, cand.ModelSpec.ResponseTransform)
			resp.Header = scrub.ScrubHeaders(resp.Header, scrubVals, cand.Endpoint.AuthHeader)
			errBody = []byte(scrub.ScrubText(string(errBody), scrubVals...))
		}
		resp.Header = scrub.ScrubHeaders(resp.Header, scrubVals, cand.Endpoint.AuthHeader)
		errBody = []byte(scrub.ScrubText(string(errBody), scrubVals...))
		if readErr != nil {
			latMs := time.Since(attStart).Milliseconds()
			fc := ClassifyHTTPFailure(http.StatusBadGateway, nil, nil, cand.Plan.ID, e.health(), cand.CredentialRef)
			e.applyFailure(cand, fc, latMs, sel.Route.ID, sel.Signals.SessionKey, http.StatusBadGateway, accountedAttempts)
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
			return attemptOutcome{retryable: true, errMsg: "upstream response normalization failed"}
		}
		latMs := time.Since(attStart).Milliseconds()
		fc := ClassifyHTTPFailure(resp.StatusCode, errBody, resp.Header, cand.Plan.ID, e.health(), cand.CredentialRef)
		e.applyFailure(cand, fc, latMs, sel.Route.ID, sel.Signals.SessionKey, resp.StatusCode, accountedAttempts)

		ctxMin := 0
		if fc.ContextOnly && cand.ModelSpec != nil {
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
		return attemptOutcome{
			retryable:  fc.Retryable,
			contextMin: ctxMin,
			status:     resp.StatusCode,
			headers:    resp.Header.Clone(),
			errBody:    errBody,
			errMsg:     fc.Summary,
		}
	}

	if err := auth.ProcessResponse(resp, ingress.Stream); err != nil {
		return attemptOutcome{retryable: true, errMsg: err.Error()}
	}

	isSSE := strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "text/event-stream")
	if isSSE {
		peeked, sseRest, sseErrCode, sseErrMsg, hasSSEErr, emptyEOF := peekFirstSSE(resp.Body, cand.EndpointProto)
		if r.Context().Err() != nil {
			resp.Body.Close()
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
			fc := ClassifySSEFailure(sseErrCode, sseErrMsg, cand.Plan.ID, e.health(), cand.CredentialRef)
			e.applyFailure(cand, fc, latMs, sel.Route.ID, sel.Signals.SessionKey, http.StatusTooManyRequests, accountedAttempts)
			ctxMin := 0
			if fc.ContextOnly && cand.ModelSpec != nil {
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

		e.commitStream(w, r, rec, cand, sel, ingress, *attempts, resp, peeked, sseRest, bridgeState, scrubVals, accountedAttempts, exStarted, attStart)
		return attemptOutcome{committed: true}
	}

	// Non-streaming 2xx response.
	defer resp.Body.Close()
	respBytes, readErr := transform.ReadResponse(resp.Body)
	if readErr == nil {
		resp.Header, respBytes, readErr = transform.Response(resp.Header, respBytes, cand.Endpoint.AuthHeader, cand.Endpoint.ResponseTransform, cand.ModelSpec.ResponseTransform)
		resp.Header = scrub.ScrubHeaders(resp.Header, scrubVals, cand.Endpoint.AuthHeader)
		respBytes = []byte(scrub.ScrubText(string(respBytes), scrubVals...))
	}
	latMs := time.Since(attStart).Milliseconds()
	if readErr != nil {
		if r.Context().Err() != nil {
			return attemptOutcome{}
		}
		fc := ClassifyHTTPFailure(http.StatusBadGateway, []byte(readErr.Error()), nil, cand.Plan.ID, e.health(), cand.CredentialRef)
		e.applyFailure(cand, fc, latMs, sel.Route.ID, sel.Signals.SessionKey, http.StatusBadGateway, accountedAttempts)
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
		// Remember which exact upstream minted each thinking signature so the
		// next same-protocol turn can preserve it only for that target.
		e.Signatures.RecordResponse(cand.EndpointProto, codec.CandidateSignatureOrigin(cand), respBytes)
		if cand.EndpointProto == config.ProtocolOpenAIDecisions {
			dreq, decErr := codec.DecodeOpenAIDecisionsRequest(rawBody)
			if decErr == nil {
				_, decErr = codec.DecodeOpenAIDecisionsResponse(respBytes, dreq)
			}
			if decErr != nil {
				fc := ClassifyHTTPFailure(http.StatusBadGateway, []byte(decErr.Error()), nil, cand.Plan.ID, e.health(), cand.CredentialRef)
				e.applyFailure(cand, fc, latMs, sel.Route.ID, sel.Signals.SessionKey, http.StatusBadGateway, accountedAttempts)
				*attempts = append(*attempts, shared.GatewayAttempt{Plan: cand.Plan.ID, CredentialRef: cand.CredentialRef, Model: cand.Target.Model, Protocol: cand.EndpointProto, Status: http.StatusBadGateway, ErrorKind: fc.Kind, ErrorMessage: decErr.Error(), LatencyMs: latMs})
				return attemptOutcome{retryable: true, errMsg: decErr.Error()}
			}
		}
		usage = codec.ExtractUsageJSON(cand.EndpointProto, respBytes)
	} else {
		var trErr error
		outStatus, outHdr, outBody, usage, trErr = e.Bridge.TranslateResponse(cand, ingress, bridgeState, resp.StatusCode, resp.Header, respBytes)
		if trErr != nil {
			fc := ClassifyHTTPFailure(http.StatusBadGateway, []byte(trErr.Error()), nil, cand.Plan.ID, e.health(), cand.CredentialRef)
			e.applyFailure(cand, fc, latMs, sel.Route.ID, sel.Signals.SessionKey, http.StatusBadGateway, accountedAttempts)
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

	e.recordSuccess(sel, cand, usage, ttftMs, time.Since(exStarted).Milliseconds(), 0, accountedAttempts)
	e.finalizeRecord(rec, cand, *attempts, usage, outStatus, outHdr, outBody, needBridge, scrubVals, exStarted, "")
	return attemptOutcome{committed: true}
}

func expandCredentialCandidates(candidates []router.Candidate) []router.Candidate {
	var out []router.Candidate
	seen := make(map[string]bool)
	for _, cand := range candidates {
		refs := cand.CredentialRefs
		if len(refs) == 0 {
			refs = cand.Plan.CredentialRefs()
		}
		for _, ref := range refs {
			key := cand.Plan.ID + "\x00" + cand.Target.Model + "\x00" + cand.EndpointProto + "\x00" + ref
			if seen[key] {
				continue
			}
			seen[key] = true
			c := cand
			c.CredentialRef = ref
			out = append(out, c)
		}
	}
	return out
}

func (e *Executor) candidateCooling(cand router.Candidate) bool {
	h := e.health()
	if h == nil {
		return false
	}
	now := time.Now().UTC()
	planCooling, _, _ := h.IsPlanCooling(cand.Plan.ID, now)
	return planCooling || h.IsModelCooling(cand.Plan.ID, cand.Target.Model, now) || h.IsKeyCooling(cand.Plan.ID, cand.CredentialRef, now)
}
