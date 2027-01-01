// Package executor executes gateway requests against ranked upstream candidates
// with bounded request buffering, first-SSE-event peek failover, cooldowns, and
// scrubbed observation capture.
package executor

import (
	"errors"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/lidessen/crabbro/internal/capture"
	"github.com/lidessen/crabbro/internal/gateway/clientid"
	"github.com/lidessen/crabbro/internal/gateway/codec"
	"github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/gateway/ir"
	"github.com/lidessen/crabbro/internal/gateway/ledger"
	"github.com/lidessen/crabbro/internal/gateway/policy"
	"github.com/lidessen/crabbro/internal/gateway/protocol"
	"github.com/lidessen/crabbro/internal/gateway/provider"
	"github.com/lidessen/crabbro/internal/gateway/reqattr"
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

	// VendorRejectionCooldown is the hard (plan, model) cooldown committed once
	// a request that saw a pre-commit vendor_rejection succeeds on another
	// candidate, proving the rejection was vendor-specific.
	VendorRejectionCooldown = 60 * time.Second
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

	// Policy evaluates declarative pre-check and post-settle rules. Nil or an
	// empty policy snapshot has no effect on request flow.
	Policy *policy.Engine

	// PolicySource optionally resolves the effective PolicySet for a request
	// (e.g. merging declarative policies.yaml with token-scoped limits).
	// When nil, snap.Policies is used directly.
	PolicySource func(*config.Snapshot) *config.PolicySet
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
	sig.Access = config.AccessScopeFromContext(r.Context())
	sig.SessionHeaderKey = protocol.SessionHeader(r.Header, router.HeaderSession)
	sig.OnlyFamilies, sig.ExcludeFamilies, sig.FamilyConstraintErr = router.ParseFamilyConstraintHeaders(r.Header)

	// Resolve client attribution early so policies, request history, and usage
	// ledger all share one consistent ClientIdentity.
	attrs := reqattr.FromContext(r.Context())
	var tokenID string
	if attrs != nil {
		if v, ok := attrs.Lookup("token_id"); ok {
			tokenID, _ = v.(string)
		}
	}
	client := snap.EffectiveClients().Resolve(clientid.Input{
		Headers:  r.Header,
		TokenID:  tokenID,
		Profile:  ingress.Profile,
		Protocol: ingress.Protocol,
	})
	if attrs == nil {
		attrs = reqattr.Extract(r, nil)
	}
	attrs = attrs.WithClientID(client.ID)
	r = r.WithContext(reqattr.WithContext(r.Context(), attrs))

	// Start capture record early (without secrets) if capture is enabled.
	rec := e.startRecord(r, snap, ingress, sig, client, rawBody, started)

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
		} else if errors.Is(err, router.ErrWebSearchUnsupported) {
			status = http.StatusBadRequest
			errKind = "invalid_request_error"
		} else if errors.Is(err, router.ErrCountTokensUnsupported) {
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
		scrubbedSession := secret.ScrubText(sig.SessionKey, siwcValues(snap, e.Secrets)...)
		if rec != nil {
			rec.Gateway.RouteID = routeID
			if dec != nil {
				clean := *dec
				clean.SessionKey = secret.ScrubText(clean.SessionKey, siwcValues(snap, e.Secrets)...)
				rec.Gateway.RouteDecision = &clean
			}
			rec.Gateway.TurnPhase = sig.TurnPhase
			rec.Gateway.SessionKey = scrubbedSession
		}
		e.recordRouterRejectionForClient(client.ID, routeID, ingress.RequestedModel, ingress.Protocol, scrubbedSession, status, errKind, started)
		if contextErr != nil {
			e.writeContextWindowError(w, rec, ingress.Protocol, contextErr, started)
			return
		}
		if rateLimitErr != nil {
			e.writeRateLimitError(w, rec, ingress.Protocol, rateLimitErr, started)
			return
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

	attrs = reqattr.FromContext(r.Context())
	if attrs != nil {
		attrs = attrs.WithRouteMeta(sel.Route.ID, ingress.RequestedModel, "")
		r = r.WithContext(reqattr.WithContext(r.Context(), attrs))
	}
	if e.Policy != nil {
		effectivePolicies := snap.Policies
		if e.PolicySource != nil {
			effectivePolicies = e.PolicySource(snap)
		}
		adm := e.Policy.PreCheck(r.Context(), effectivePolicies, attrs)
		if r.Context().Err() != nil {
			e.finalizeCanceledRequest(rec, nil, started)
			return
		}
		if adm == nil {
			adm = &policy.Admission{Allowed: true}
		}
		if !adm.Allowed {
			if adm.RetryAfter > 0 {
				secs := int(math.Ceil(adm.RetryAfter.Seconds()))
				if secs < 1 {
					secs = 1
				}
				w.Header().Set("Retry-After", strconv.Itoa(secs))
			}
			if adm.PolicyID != "" {
				w.Header().Set("X-Crabbro-Policy", adm.PolicyID)
			}
			status := adm.Status
			if status == 0 {
				status = http.StatusTooManyRequests
			}
			e.writeFailure(w, rec, ingress.Protocol, status, "policy_rejected", adm.Message, started)
			return
		}
		for _, warn := range adm.Warnings {
			w.Header().Add(warn.Header, warn.Value)
			if e.Sink != nil {
				e.Sink.Emit(shared.EventGatewayPolicyWarning, "", map[string]any{
					"policy": warn.PolicyID,
					"metric": warn.Metric,
					"used":   warn.Used,
					"limit":  warn.Limit,
				})
			}
		}
		r = r.WithContext(policy.WithAdmission(r.Context(), adm))
	}

	maxAttempts := sel.Route.Policy.EffectiveMaxAttempts()
	sel.Candidates = uniqueCandidates(sel.Candidates)
	if maxAttempts > len(sel.Candidates) {
		maxAttempts = len(sel.Candidates)
	}

	var attempts []shared.GatewayAttempt
	accountedAttempts := 0
	minContextNeeded := 0
	var retry attemptRetry
	var lastStatus int
	var lastHeaders http.Header
	var lastErrBody []byte
	var lastErrMsg string
	var skippedCooling []preDispatchCooldown

	for i := 0; i < len(sel.Candidates) && len(attempts) < maxAttempts; i++ {
		if r.Context().Err() != nil {
			break
		}
		cand := sel.Candidates[i]
		if retry.excludes(cand) {
			continue
		}
		if cooling, cooled := e.candidateCoolingInfo(cand); cooled {
			skippedCooling = append(skippedCooling, cooling)
			continue
		}
		if minContextNeeded > 0 && cand.ModelSpec != nil && cand.ModelSpec.HasKnownContextWindow() && cand.ModelSpec.ContextWindow <= minContextNeeded {
			continue
		}

		res := e.tryCandidate(r, w, rec, cand, sel, ingress, rawBody, &attempts, &accountedAttempts, &retry, started)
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
		if res.vendorRejected && !retry.reject(cand, res.vendorEpoch) {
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
		if rateErr, upstreamErr := preDispatchCooldownSelectionError(sel.Route.ID, skippedCooling, len(sel.Candidates)); rateErr != nil {
			shared.ReportOffloadFailure(r.Context(), shared.OffloadRoutingUnavailable)
			e.recordRouterRejectionForClient(client.ID, sel.Route.ID, ingress.RequestedModel, ingress.Protocol, sel.Signals.SessionKey, http.StatusTooManyRequests, rateErr.Kind, started)
			e.writeRateLimitError(w, rec, ingress.Protocol, rateErr, started)
			return
		} else if upstreamErr != nil {
			shared.ReportOffloadFailure(r.Context(), shared.OffloadRoutingUnavailable)
			e.recordRouterRejectionForClient(client.ID, sel.Route.ID, ingress.RequestedModel, ingress.Protocol, sel.Signals.SessionKey, http.StatusServiceUnavailable, ErrKindUpstreamUnavailable, started)
			e.writeFailure(w, rec, ingress.Protocol, http.StatusServiceUnavailable, ErrKindUpstreamUnavailable, upstreamErr.Error(), started)
			return
		}
		shared.ReportOffloadFailure(r.Context(), shared.OffloadRoutingUnavailable)
		e.recordRouterRejectionForClient(client.ID, sel.Route.ID, ingress.RequestedModel, ingress.Protocol, sel.Signals.SessionKey, http.StatusBadGateway, "gateway_routing_error", started)
	} else if offloadAttemptsIndicateUpstreamUnavailable(attempts) {
		shared.ReportOffloadFailure(r.Context(), shared.OffloadUpstreamUnavailable)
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

func offloadAttemptsIndicateUpstreamUnavailable(attempts []shared.GatewayAttempt) bool {
	if len(attempts) == 0 {
		return false
	}
	switch attempts[len(attempts)-1].ErrorKind {
	case ErrKindClientBadRequest, ErrKindContextOverflow, ErrKindDecisionRefusal:
		return false
	}
	for _, att := range attempts {
		switch att.ErrorKind {
		case ErrKindUpstreamUnavailable, ErrKindRateLimit, ErrKindQuotaExhausted, ErrKindAuthError, ErrKindModelUnavailable:
			return true
		}
	}
	return false
}

// attemptRetry tracks exclusions for one request. A quota failure excludes the
// login; a pre-commit vendor rejection excludes the vendor. Rejected
// (plan, model) pairs are only hard-cooled if a different vendor succeeds.
type attemptRetry struct {
	state      provider.AttemptState
	exhausted  map[[2]string]struct{}
	rejected   map[string]struct{}
	candidates []vendorRejection
	index      map[[2]string]int
}

type vendorRejection struct {
	cand  router.Candidate
	epoch router.ModelEpoch
}

func (v *attemptRetry) reject(cand router.Candidate, epoch router.ModelEpoch) bool {
	if cand.Plan == nil {
		return false
	}
	vendor := codec.CandidateSignatureOrigin(cand).Vendor
	if vendor == "" {
		return false
	}
	if v.rejected == nil {
		v.rejected = make(map[string]struct{})
	}
	v.rejected[vendor] = struct{}{}
	key := [2]string{cand.Plan.ID, cand.Target.Model}
	if v.index == nil {
		v.index = make(map[[2]string]int)
	}
	if idx, ok := v.index[key]; ok {
		v.candidates[idx] = vendorRejection{cand: cand, epoch: epoch}
	} else {
		v.index[key] = len(v.candidates)
		v.candidates = append(v.candidates, vendorRejection{cand: cand, epoch: epoch})
	}
	return true
}

func (v *attemptRetry) excludes(cand router.Candidate) bool {
	if v == nil {
		return false
	}
	if _, ok := v.exhausted[[2]string{cand.Plan.ID, cand.CredentialRef}]; ok {
		return true
	}
	if len(v.rejected) == 0 {
		return false
	}
	_, ok := v.rejected[codec.CandidateSignatureOrigin(cand).Vendor]
	return ok
}

// A reset can reopen a login for new traffic, but not for the request that
// just received an exhaustion response from that login.
func (v *attemptRetry) noteQuotaFailure(cand router.Candidate, fc FailureClass) {
	if v == nil || fc.Kind != ErrKindQuotaExhausted {
		return
	}
	if v.exhausted == nil {
		v.exhausted = make(map[[2]string]struct{})
	}
	v.exhausted[[2]string{cand.Plan.ID, cand.CredentialRef}] = struct{}{}
}

// commitCooldowns hard-cools candidates that were vendor-rejected earlier in
// this request. Call only after another candidate succeeded. The epoch
// captured at rejection time ensures a newer success or reset on the same
// pair wins.
func (v *attemptRetry) commitCooldowns(health *router.HealthStore, success router.Candidate, now time.Time) {
	if v == nil || health == nil || len(v.candidates) == 0 {
		return
	}
	for _, rej := range v.candidates {
		cand := rej.cand
		if cand.Plan == nil {
			continue
		}
		if success.Plan != nil && cand.Plan.ID == success.Plan.ID && cand.Target.Model == success.Target.Model {
			continue
		}
		health.EnterVendorRejectionCooldown(cand.Plan.ID, cand.Target.Model, "upstream rejected request (400)", VendorRejectionCooldown, now, rej.epoch)
	}
}

type attemptOutcome struct {
	vendorRejected bool
	vendorEpoch    router.ModelEpoch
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
	attempts *[]shared.GatewayAttempt, accountedAttempts *int, retry *attemptRetry, exStarted time.Time,
) attemptOutcome {
	var state *provider.AttemptState
	if retry != nil {
		state = &retry.state
	}
	a := &candidateAttempt{r: r, w: w, rec: rec, cand: cand, sel: sel, ingress: ingress,
		rawBody: rawBody, attempts: attempts, accountedAttempts: accountedAttempts, retry: retry, state: state,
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

type preDispatchCooldown struct {
	kind  string // "quota" | "rate" | "transient" | "other"
	until time.Time
}

func (e *Executor) candidateCooling(cand router.Candidate) bool {
	_, cooling := e.candidateCoolingInfo(cand)
	return cooling
}

func (e *Executor) candidateCoolingInfo(cand router.Candidate) (preDispatchCooldown, bool) {
	h := e.health()
	if h == nil || cand.Plan == nil {
		return preDispatchCooldown{}, false
	}
	now := time.Now().UTC()
	if h.IsQuotaBlocked(cand.Plan.ID, cand.CredentialRef) {
		return preDispatchCooldown{kind: "quota"}, true
	}
	if h.IsKeyDisabled(cand.Plan.ID, cand.CredentialRef) {
		return preDispatchCooldown{kind: "other"}, true
	}
	classify := func(until time.Time, reason string) (preDispatchCooldown, bool) {
		out := preDispatchCooldown{until: until}
		switch {
		case router.IsQuotaOrRateLimitReason(reason):
			out.kind = "rate"
		case router.IsTransientUpstreamReason(reason):
			out.kind = "transient"
		default:
			out.kind = "other"
		}
		return out, true
	}
	if cool, until, reason := h.KeyCoolingReason(cand.Plan.ID, cand.CredentialRef, now); cool {
		return classify(until, reason)
	}
	if cool, until, reason := h.KeyModelCoolingReason(cand.Plan.ID, cand.CredentialRef, cand.Target.Model, now); cool {
		return classify(until, reason)
	}
	if cool, until, _, reason := h.PlanCoolingReason(cand.Plan.ID, now); cool {
		return classify(until, reason)
	}
	if cool, until, reason := h.ModelCoolingReason(cand.Plan.ID, cand.Target.Model, now); cool {
		return classify(until, reason)
	}
	return preDispatchCooldown{}, false
}

// preDispatchCooldownSelectionError synthesizes the same 429/503 contract as
// router.Select when every selected candidate entered cooldown between
// selection and dispatch. Retry-After is computed only over this eligible set.
func preDispatchCooldownSelectionError(routeID string, skipped []preDispatchCooldown, total int) (*router.RateLimitError, *router.UpstreamUnavailableError) {
	if total == 0 || len(skipped) != total {
		return nil, nil
	}
	now := time.Now().UTC()
	allQuota := true
	hasRate := false
	hasTransient := false
	var earliest time.Time
	for _, cd := range skipped {
		switch cd.kind {
		case "quota":
			if !cd.until.IsZero() && cd.until.After(now) && (earliest.IsZero() || cd.until.Before(earliest)) {
				earliest = cd.until
			}
		case "rate":
			allQuota = false
			hasRate = true
			if !cd.until.IsZero() && cd.until.After(now) && (earliest.IsZero() || cd.until.Before(earliest)) {
				earliest = cd.until
			}
		case "transient":
			hasTransient = true
		default:
			return nil, nil
		}
	}
	if hasTransient {
		return nil, &router.UpstreamUnavailableError{
			RouteID: routeID,
			Reason:  "eligible targets are temporarily unavailable due to upstream outages",
		}
	}
	if !allQuota && !hasRate {
		return nil, nil
	}
	kind := "rate_limit"
	reason := "all enabled targets are temporarily rate-limited or cooling"
	if allQuota {
		kind = "quota_exhausted"
		reason = "all enabled targets have exhausted quota"
	}
	var retryAfter time.Duration
	if !earliest.IsZero() {
		retryAfter = earliest.Sub(now)
	}
	return &router.RateLimitError{RouteID: routeID, Kind: kind, RetryAfter: retryAfter, Reason: reason}, nil
}

// hasAlternatePlanCandidate reports whether this selection contains a
// candidate on another plan, i.e. a target that remains routable if cand's
// plan enters cooldown. A plan-scoped cooldown with no alternate plan would
// make the whole route ineligible.
func hasAlternatePlanCandidate(sel *router.Selection, cand router.Candidate) bool {
	if sel == nil || cand.Plan == nil {
		return false
	}
	for _, other := range sel.Candidates {
		if other.Plan != nil && other.Plan.ID != cand.Plan.ID {
			return true
		}
	}
	return false
}
