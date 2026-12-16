// Package executor executes gateway requests against ranked upstream candidates
// with bounded request buffering, first-SSE-event peek failover, cooldowns, and
// scrubbed observation capture.
package executor

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/lidessen/crabbro/internal/capture"
	"github.com/lidessen/crabbro/internal/gateway/codec"
	"github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/gateway/ir"
	"github.com/lidessen/crabbro/internal/gateway/ledger"
	"github.com/lidessen/crabbro/internal/gateway/provider"
	"github.com/lidessen/crabbro/internal/gateway/router"
	"github.com/lidessen/crabbro/internal/secret"
	"github.com/lidessen/crabbro/internal/shared"
	"github.com/lidessen/crabbro/internal/siwc"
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
	// Providers resolves built-in and plugin provider modules and optional capabilities.
	Providers      *provider.Registry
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
	// outbound request can preserve signed history for the vendor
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
		Providers:      provider.DefaultRegistry,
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
	if strings.EqualFold(strings.TrimSpace(r.Header.Get(router.UrgencyHeader)), router.UrgencyBackground) {
		sig.Urgency = router.UrgencyBackground
	}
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
			dec = sel.Decision.Wire()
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
		rec.Gateway.RouteDecision = sel.Decision.Wire()
	}

	maxAttempts := sel.Route.Policy.EffectiveMaxAttempts()
	sel.Candidates = uniqueCandidates(sel.Candidates)
	if maxAttempts > len(sel.Candidates) {
		maxAttempts = len(sel.Candidates)
	}

	var attempts []shared.GatewayAttempt
	accountedAttempts := 0
	minContextNeeded := 0
	var retry vendorRetry
	var lastStatus int
	var lastHeaders http.Header
	var lastErrBody []byte
	var lastErrMsg string

	for i := 0; i < len(sel.Candidates) && len(attempts) < maxAttempts; i++ {
		if r.Context().Err() != nil {
			break
		}
		cand := sel.Candidates[i]
		if retry.excludes(cand) {
			continue
		}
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
		if res.vendorRejected && !retry.reject(cand, accountedAttempts) {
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
	if lastStatus == http.StatusBadRequest || (lastStatus > 0 && len(lastErrBody) > 0) {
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

// vendorRetry is local to one request. Only the first upstream hop can
// authorize a switch on a generic 400. Skip every sibling credential and
// plan for that vendor without consuming the remaining attempt budget.
type vendorRetry struct {
	rejected string
}

func (v *vendorRetry) reject(cand router.Candidate, hop int) bool {
	if hop != 1 {
		return false
	}
	v.rejected = codec.CandidateSignatureOrigin(cand).Vendor
	return v.rejected != ""
}

func (v vendorRetry) excludes(cand router.Candidate) bool {
	return v.rejected != "" && codec.CandidateSignatureOrigin(cand).Vendor == v.rejected
}

type attemptOutcome struct {
	vendorRejected bool
	committed      bool
	retryable      bool
	contextMin     int
	status         int
	headers        http.Header
	errBody        []byte
	errMsg         string
}

func (e *Executor) tryCandidate(
	r *http.Request, w http.ResponseWriter, rec *shared.Request, cand router.Candidate,
	sel *router.Selection, ingress codec.IngressInfo, rawBody []byte,
	attempts *[]shared.GatewayAttempt, accountedAttempts *int, exStarted time.Time,
) attemptOutcome {
	a := &candidateAttempt{r: r, w: w, rec: rec, cand: cand, sel: sel, ingress: ingress,
		rawBody: rawBody, attempts: attempts, accountedAttempts: accountedAttempts,
		exStarted: exStarted, attStart: time.Now()}
	if outcome := e.prepareUpstreamRequest(a); outcome != nil {
		if a.cancelReq != nil {
			a.cancelReq()
		}
		return *outcome
	}
	defer a.cancelReq()
	if e.Router != nil && e.Router.Health != nil {
		e.Router.Health.AcquireInFlight(cand.Plan.ID)
		defer e.Router.Health.ReleaseInFlight(cand.Plan.ID)
	}
	outcome := e.executeRoundTrip(a)
	if a.idleTimer != nil {
		defer a.idleTimer.Stop()
	}
	if outcome != nil {
		return *outcome
	}
	if strings.Contains(strings.ToLower(a.resp.Header.Get("Content-Type")), "text/event-stream") {
		return e.handleSSEAttempt(a)
	}
	return e.finishJSONAttempt(a)
}

// uniqueCandidates keeps the highest-ranked occurrence of each route target.
func uniqueCandidates(candidates []router.Candidate) []router.Candidate {
	out := make([]router.Candidate, 0, len(candidates))
	seen := make(map[[3]string]bool)
	for _, cand := range candidates {
		key := [3]string{cand.Plan.ID, cand.Target.Model, cand.EndpointProto}
		if !seen[key] {
			seen[key] = true
			out = append(out, cand)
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
	return planCooling || h.IsModelCooling(cand.Plan.ID, cand.Target.Model, now) || h.IsKeyCooling(cand.Plan.ID, cand.CredentialRef, now) || h.IsKeyDisabled(cand.Plan.ID, cand.CredentialRef) || h.IsKeyModelCooling(cand.Plan.ID, cand.CredentialRef, cand.Target.Model, now)
}
