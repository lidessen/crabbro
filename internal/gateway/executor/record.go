package executor

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/lidessen/crabbro/internal/gateway/clientid"
	"github.com/lidessen/crabbro/internal/gateway/codec"
	"github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/gateway/ledger"
	"github.com/lidessen/crabbro/internal/gateway/reqattr"
	"github.com/lidessen/crabbro/internal/gateway/router"
	"github.com/lidessen/crabbro/internal/secret"
	"github.com/lidessen/crabbro/internal/shared"
)

func (e *Executor) health() *router.HealthStore {
	if e == nil || e.Router == nil {
		return nil
	}
	return e.Router.Health
}

func clientIDFromContext(ctx context.Context) string {
	attrs := reqattr.FromContext(ctx)
	if attrs == nil {
		return ""
	}
	if v, ok := attrs.Lookup("client_id"); ok {
		if id, ok := v.(string); ok {
			return id
		}
	}
	return ""
}

func (e *Executor) applyFailure(cand router.Candidate, fc FailureClass, latencyMs int64, routeID, sessionKey string, status int, accountedAttempts *int) router.ModelEpoch {
	return e.applyFailureForClient("", cand, fc, latencyMs, routeID, sessionKey, status, accountedAttempts, shared.TokenUsage{})
}

func (e *Executor) applyFailureWithUsage(cand router.Candidate, fc FailureClass, latencyMs int64, routeID, sessionKey string, status int, accountedAttempts *int, usage shared.TokenUsage) router.ModelEpoch {
	return e.applyFailureForClient("", cand, fc, latencyMs, routeID, sessionKey, status, accountedAttempts, usage)
}

func (e *Executor) applyFailureForClient(clientID string, cand router.Candidate, fc FailureClass, latencyMs int64, routeID, sessionKey string, status int, accountedAttempts *int, usage shared.TokenUsage) router.ModelEpoch {
	var epoch router.ModelEpoch
	now := time.Now().UTC()
	if e.health() != nil {
		epoch = e.health().RecordAttemptWithEpoch(cand.Plan.ID, cand.Target.Model, router.AttemptMetrics{
			Failed: true, LatencyMs: latencyMs,
			VendorRejected: status == http.StatusBadRequest && fc.Kind == ErrKindVendorRejection,
		}, now)
	}
	e.applyCooldown(cand, fc, now)
	e.recordFailureLedgerForClient(clientID, cand, routeID, sessionKey, status, fc.Kind, latencyMs, usage, now, accountedAttempts)
	return epoch
}

func (e *Executor) applyCooldown(cand router.Candidate, fc FailureClass, now time.Time) {
	signalReset := fc.Kind == ErrKindQuotaExhausted || fc.Kind == ErrKindRateLimit
	if health := e.health(); health != nil {
		switch fc.CooldownScope {
		case "quota":
			signalReset = health.BlockExhaustedQuota(cand.Plan.ID, cand.CredentialRef, fc.Summary)
		case "key":
			health.EnterKeyCooldownWithReason(cand.Plan.ID, cand.CredentialRef, fc.Summary, fc.CooldownDur, now)
		case "key_model":
			health.EnterKeyModelCooldown(cand.Plan.ID, cand.CredentialRef, cand.Target.Model, fc.Summary, fc.CooldownDur, now)
		case "plan":
			health.EnterPlanCooldown(cand.Plan.ID, "plan", fc.Summary, fc.CooldownDur, now)
		case "model":
			health.EnterModelCooldown(cand.Plan.ID, cand.Target.Model, fc.Summary, fc.CooldownDur, now)
		}
	}
	if e.AutoResetSignal != nil && signalReset {
		e.AutoResetSignal(cand.Plan.ID)
	}
	if e.Ledger != nil && fc.Kind == ErrKindRateLimit && e.Ledger.Calibrator != nil {
		e.Ledger.Calibrator.NoteRateLimit(cand.Plan.ID, now)
	}
}

func (e *Executor) recordRouterRejection(routeID, requestedModel, proto, sessionKey string, status int, errKind string, started time.Time) {
	e.recordRouterRejectionForClient("", routeID, requestedModel, proto, sessionKey, status, errKind, started)
}

func (e *Executor) recordRouterRejectionForClient(clientID, routeID, requestedModel, proto, sessionKey string, status int, errKind string, started time.Time) {
	if e == nil || e.Ledger == nil {
		return
	}
	model := requestedModel
	if model == "" {
		model = routeID
	}
	_ = e.Ledger.Record(ledger.UsageEntry{
		Timestamp:  time.Now().UTC(),
		PlanID:     ledger.RouterPlanID,
		Model:      model,
		Protocol:   proto,
		RouteID:    routeID,
		SessionKey: sessionKey,
		ClientID:   clientID,
		Status:     status,
		ErrorKind:  errKind,
		DurationMs: time.Since(started).Milliseconds(),
	})
}

func (e *Executor) recordFailureLedger(cand router.Candidate, routeID, sessionKey string, status int, errorKind string, latencyMs int64, usage shared.TokenUsage, now time.Time, accountedAttempts *int) {
	e.recordFailureLedgerForClient("", cand, routeID, sessionKey, status, errorKind, latencyMs, usage, now, accountedAttempts)
}

func (e *Executor) recordFailureLedgerForClient(clientID string, cand router.Candidate, routeID, sessionKey string, status int, errorKind string, latencyMs int64, usage shared.TokenUsage, now time.Time, accountedAttempts *int) {
	if e.Ledger != nil {
		_ = e.Ledger.Record(ledger.UsageEntry{
			Timestamp:        now,
			PlanID:           cand.Plan.ID,
			Model:            cand.Target.Model,
			Protocol:         cand.EndpointProto,
			RouteID:          routeID,
			SessionKey:       sessionKey,
			ClientID:         clientID,
			Status:           status,
			ErrorKind:        errorKind,
			InputTokens:      usage.InputTokens,
			OutputTokens:     usage.OutputTokens,
			CacheReadTokens:  usage.CacheReadTokens,
			CacheWriteTokens: usage.CacheWriteTokens,
			ReasoningTokens:  usage.ReasoningTokens,
			TotalTokens:      usage.Total(),
			DurationMs:       latencyMs,
			IsRetry:          accountedAttempts != nil && *accountedAttempts > 0,
		})
	}
	if accountedAttempts != nil {
		*accountedAttempts++
	}
}

func (e *Executor) recordSuccess(ctx context.Context, sel *router.Selection, cand router.Candidate, usage shared.TokenUsage, ttftMs, totalMs, genMs int64, reasoningStreamed bool, accountedAttempts *int, retry *attemptRetry) {
	now := time.Now().UTC()
	if e.Policy != nil {
		e.Policy.SettleWithPricing(ctx, usage, config.ResolveModelPricing(cand.ModelSpec, cand.Plan))
	}
	// Keep token-count probes out of both live and replayed generation metrics.
	if sel.Signals.Operation == "count_tokens" {
		ttftMs, genMs = 0, 0
	}
	if e.health() != nil {
		metrics := router.AttemptMetrics{
			LatencyMs: totalMs, TTFTMs: ttftMs, GenMs: genMs,
			OutputTokens: usage.OutputTokens, ReasoningTokens: usage.ReasoningTokens,
			ReasoningStreamed: reasoningStreamed, Protocol: cand.EndpointProto,
		}
		// RecordAttemptWithEpoch clears demotion and any prior vendor-rejection
		// cooldown in the same lock that advances the success epoch, so recovery
		// follows serialized lock order rather than the timestamp captured above.
		e.health().RecordAttemptWithEpoch(cand.Plan.ID, cand.Target.Model, metrics, now)
		retry.commitCooldowns(e.health(), cand, now)
		e.health().ResetKeyBackoff(cand.Plan.ID, cand.CredentialRef)
	}
	if e.Ledger != nil {
		if e.Ledger.Calibrator != nil {
			e.Ledger.Calibrator.NoteSuccess(cand.Plan.ID)
		}
		_ = e.Ledger.Record(ledger.UsageEntry{
			Timestamp:         now,
			PlanID:            cand.Plan.ID,
			Model:             cand.Target.Model,
			Protocol:          cand.EndpointProto,
			RouteID:           sel.Route.ID,
			SessionKey:        sel.Signals.SessionKey,
			ClientID:          clientIDFromContext(ctx),
			Status:            200,
			InputTokens:       usage.InputTokens,
			OutputTokens:      usage.OutputTokens,
			CacheReadTokens:   usage.CacheReadTokens,
			CacheWriteTokens:  usage.CacheWriteTokens,
			ReasoningTokens:   usage.ReasoningTokens,
			TotalTokens:       usage.Total(),
			TTFTMs:            ttftMs,
			DurationMs:        totalMs,
			GenMs:             genMs,
			IsRetry:           accountedAttempts != nil && *accountedAttempts > 0,
			ReasoningStreamed: reasoningStreamed,
		})
	}
	if sel.Signals.Operation != "count_tokens" && sel.Signals.SessionHeaderKey != "" && e.Router != nil && e.Router.ServedFamilies != nil {
		generative := sel.Signals.Family == config.FamilyGenerative || (sel.Signals.Family == "" && sel.Route != nil && sel.Route.EffectiveFamily() == config.FamilyGenerative)
		if generative {
			e.Router.ServedFamilies.Record(sel.Signals.SessionHeaderKey, cand.CanonicalModelFamily(), cand.Target.Model)
		}
	}
	if cacheKey := sel.Signals.CacheSessionKey(); e.Router != nil && e.Router.Sessions != nil && cacheKey != "" && sel.Signals.Operation != "count_tokens" {
		var warm int64
		if cand.ModelSpec.AllowsPromptCache() {
			warm = usage.CacheReadTokens + usage.CacheWriteTokens
		}
		realInput := usage.InputTokens + usage.CacheReadTokens + usage.CacheWriteTokens
		estInput := int64(sel.Signals.EstimateInputTokens(cand.Target.Model))
		e.Router.Sessions.Update(router.SessionCacheEntry{
			SessionKey:          cacheKey,
			LastPlan:            cand.Plan.ID,
			LastModel:           cand.Target.Model,
			LastProtocol:        cand.EndpointProto,
			LastCredentialRef:   cand.CredentialRef,
			WarmPrefixTokens:    warm,
			LastInputTokens:     realInput,
			LastEstimatedTokens: estInput,
			LastSuccessAt:       now,
		})
	}
}

func (e *Executor) startRecord(r *http.Request, snap *config.Snapshot, ingress codec.IngressInfo, sig router.Signals, client clientid.Identity, rawBody []byte, started time.Time) *shared.Request {
	if e.Sink == nil || e.CaptureMode == CaptureOff {
		return nil
	}
	values := siwcValues(snap, e.Secrets)
	scrubbedURL := secret.ScrubText(codec.ScrubbedDisplayURL(r), values...)
	parsed, _ := url.Parse(scrubbedURL)
	cleanHdrs := secret.ScrubHeaders(secret.StripAuthHeaders(r.Header), values)
	hdrList, flatHdrs := flattenHeaders(cleanHdrs)

	path := ingress.CleanPath
	if parsed != nil && parsed.Path != "" {
		path = parsed.Path
	}
	var attribution *shared.Attribution
	if client.ID != "" {
		attribution = &shared.Attribution{
			SourceID:      client.ID,
			App:           client.Name,
			Kind:          client.Category,
			Confidence:    client.Source,
			ClientID:      client.ID,
			ClientName:    client.Name,
			ClientVersion: client.Version,
		}
	}
	rec := &shared.Request{
		StartedAt:         started,
		Kind:              "gateway",
		Method:            r.Method,
		Scheme:            "http",
		Host:              secret.ScrubText(r.Host, values...),
		Path:              secret.ScrubText(path, values...),
		Query:             secret.ScrubText(ingress.CleanQuery, values...),
		URL:               scrubbedURL,
		OriginalURL:       scrubbedURL,
		EffectiveURL:      scrubbedURL,
		ClientAddr:        r.RemoteAddr,
		Attribution:       attribution,
		RequestHeaders:    flatHdrs,
		RequestHeaderList: hdrList,
		RequestBodyBytes:  int64(len(rawBody)),
		Gateway: &shared.GatewayTrace{
			Profile:         ingress.Profile,
			Family:          ingress.Family,
			IngressProtocol: ingress.Protocol,
			RequestedModel:  secret.ScrubText(ingress.RequestedModel, values...),
			TurnPhase:       sig.TurnPhase,
			SessionKey:      secret.ScrubText(sig.SessionKey, values...),
		},
	}
	rec = e.Sink.Start(rec)
	if e.CaptureMode == CapturePreview && len(rawBody) > 0 {
		secretVals := append([]string(nil), values...)
		canScrub := true
		if e.Secrets != nil {
			storeVals, err := e.Secrets.AllValues()
			if err != nil {
				// Fail closed: never persist request content without a complete scrub list.
				canScrub = false
			} else {
				secretVals = append(storeVals, secretVals...)
			}
		}
		if canScrub {
			scrubbedBody := []byte(secret.ScrubText(string(rawBody), secretVals...))
			if len(scrubbedBody) > shared.MaxBodySize {
				scrubbedBody = scrubbedBody[:shared.MaxBodySize]
				rec.RequestBodyTruncated = true
			}
			rec.RequestBodyRef = e.Sink.StoreBody(scrubbedBody)
		}
	}
	e.Sink.Emit(shared.EventRequestStarted, rec.ID, map[string]any{
		"method": rec.Method, "url": rec.URL, "host": rec.Host, "kind": "gateway",
	})
	e.Sink.Emit(shared.EventRequestHeaders, rec.ID, nil)
	return rec
}

func (e *Executor) finalizeRecord(
	rec *shared.Request,
	cand router.Candidate,
	attempts []shared.GatewayAttempt,
	usage shared.TokenUsage,
	status int,
	respHdr http.Header,
	respBody []byte,
	translated bool,
	scrubVals []string,
	started time.Time,
	failureStage string,
) {
	if rec == nil || e.Sink == nil {
		return
	}
	now := time.Now()
	rec.Status = status
	rec.CompletedAt = &now
	rec.DurationMs = now.Sub(started).Milliseconds()
	rec.FailureStage = failureStage

	cleanRespHdr := secret.ScrubHeaders(respHdr, scrubVals)
	rList, rFlat := flattenHeaders(cleanRespHdr)
	rec.ResponseHeaderList = rList
	rec.ResponseHeaders = rFlat

	if rec.Gateway != nil {
		if cand.Plan != nil {
			rec.Gateway.ChosenPlan = cand.Plan.ID
			rec.Gateway.ChosenModel = cand.Target.Model
			rec.Gateway.UpstreamProtocol = cand.EndpointProto
			rec.Gateway.Translated = translated
			if cand.DecisionMode != "" {
				rec.Gateway.DecisionMode = cand.DecisionMode
				cal := cand.Calibrated
				rec.Gateway.Calibrated = &cal
			}
		}
		rec.Gateway.Attempts = attempts
		if usage.Total() > 0 {
			uCopy := usage
			rec.Gateway.Usage = &uCopy
		}
	}

	if e.CaptureMode == CapturePreview && len(respBody) > 0 {
		scrubbed := []byte(secret.ScrubText(string(respBody), scrubVals...))
		if len(scrubbed) > shared.MaxBodySize {
			scrubbed = scrubbed[:shared.MaxBodySize]
			rec.ResponseBodyTruncated = true
		}
		rec.ResponseBodyBytes = int64(len(respBody))
		rec.ResponseBodyRef = e.Sink.StoreBody(scrubbed)
		e.Sink.Emit(shared.EventResponseBodyAvailable, rec.ID, nil)
	}

	e.Sink.Emit(shared.EventResponseHeaders, rec.ID, nil)
	if failureStage != "" {
		e.Sink.Emit(shared.EventRequestFailed, rec.ID, map[string]any{"status": status, "stage": failureStage})
	} else {
		e.Sink.Emit(shared.EventResponseCompleted, rec.ID, map[string]any{"status": status})
	}
	e.Sink.Complete(rec)
}

func contextWindowErrorPayload(proto string, ce *router.ContextWindowError) []byte {
	detail := "request exceeds the model context window"
	if ce != nil && ce.EstimatedInputTokens > 0 && ce.MaxContextWindow > 0 {
		detail = fmt.Sprintf("estimated %d input tokens exceeds the maximum context length of %d tokens", ce.EstimatedInputTokens, ce.MaxContextWindow)
	}
	var body map[string]any
	switch proto {
	case config.ProtocolAnthropic:
		body = map[string]any{
			"type": "error",
			"error": map[string]any{
				"type":    "invalid_request_error",
				"message": "prompt is too long: " + detail,
			},
		}
	case config.ProtocolGemini, config.ProtocolGeminiDecisions:
		body = map[string]any{
			"error": map[string]any{
				"code":    http.StatusBadRequest,
				"message": detail,
				"status":  "INVALID_ARGUMENT",
			},
		}
	default:
		body = map[string]any{
			"error": map[string]any{
				"message": detail,
				"type":    "invalid_request_error",
				"param":   nil,
				"code":    "context_length_exceeded",
			},
		}
	}
	payload, _ := json.Marshal(body)
	return payload
}

func rateLimitErrorPayload(proto string, re *router.RateLimitError) []byte {
	detail := "all enabled targets are temporarily rate-limited or cooling"
	if re != nil && re.Reason != "" {
		detail = re.Reason
	}
	if re != nil {
		if marker := re.QuotaExhaustedMarker(); marker != "" {
			detail += " " + marker
		}
	}
	var body map[string]any
	switch proto {
	case config.ProtocolAnthropic:
		body = map[string]any{
			"type": "error",
			"error": map[string]any{
				"type":    "rate_limit_error",
				"message": detail,
			},
		}
	case config.ProtocolGemini, config.ProtocolGeminiDecisions:
		body = map[string]any{
			"error": map[string]any{
				"code":    http.StatusTooManyRequests,
				"message": detail,
				"status":  "RESOURCE_EXHAUSTED",
			},
		}
	default:
		body = map[string]any{
			"error": map[string]any{
				"message": detail,
				"type":    "rate_limit_error",
				"param":   nil,
				"code":    "rate_limit_exceeded",
			},
		}
	}
	payload, _ := json.Marshal(body)
	return payload
}

func (e *Executor) writeRateLimitError(w http.ResponseWriter, rec *shared.Request, proto string, re *router.RateLimitError, started time.Time) {
	if re != nil && re.RetryAfter > 0 {
		secs := int(math.Ceil(re.RetryAfter.Seconds()))
		if secs < 1 {
			secs = 1
		}
		w.Header().Set("Retry-After", strconv.Itoa(secs))
	}
	payload := rateLimitErrorPayload(proto, re)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusTooManyRequests)
	_, _ = w.Write(payload)
	e.finalizeRecord(rec, router.Candidate{}, nil, shared.TokenUsage{}, http.StatusTooManyRequests, w.Header(), payload, false, nil, started, "gateway")
}

func (e *Executor) writeContextWindowError(w http.ResponseWriter, rec *shared.Request, proto string, ce *router.ContextWindowError, started time.Time) {
	payload := contextWindowErrorPayload(proto, ce)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusBadRequest)
	_, _ = w.Write(payload)
	e.finalizeRecord(rec, router.Candidate{}, nil, shared.TokenUsage{}, http.StatusBadRequest, w.Header(), payload, false, nil, started, "gateway")
}

func (e *Executor) writeFailure(w http.ResponseWriter, rec *shared.Request, proto string, status int, code, msg string, started time.Time) {
	payload, _ := json.Marshal(map[string]any{
		"error": map[string]any{
			"type":    code,
			"code":    code,
			"message": msg,
		},
	})
	if proto == config.ProtocolAnthropic {
		payload, _ = json.Marshal(map[string]any{
			"type":  "error",
			"error": map[string]any{"type": code, "message": msg},
		})
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(payload)
	e.finalizeRecord(rec, router.Candidate{}, nil, shared.TokenUsage{}, status, w.Header(), payload, false, nil, started, "gateway")
}

func (e *Executor) finalizeCanceledRequest(rec *shared.Request, attempts []shared.GatewayAttempt, started time.Time) {
	e.finalizeRecord(rec, router.Candidate{}, attempts, shared.TokenUsage{}, statusClientClosedRequest, nil, nil, false, nil, started, clientCanceled)
}

func (e *Executor) writeUpstreamError(w http.ResponseWriter, rec *shared.Request, attempts []shared.GatewayAttempt, status int, hdr http.Header, body []byte, started time.Time) {
	copyResponseHeaders(w.Header(), hdr)
	w.Header().Del("Content-Length")
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(status)
	_, _ = w.Write(body)
	e.finalizeRecord(rec, router.Candidate{}, attempts, shared.TokenUsage{}, status, hdr, body, false, nil, started, "upstream")
}

func setTraceHeaders(h http.Header, routeID string, cand router.Candidate, attemptCount int, translated bool) {
	h.Set("X-Crabbro-Route", routeID)
	if cand.Plan != nil {
		h.Set("X-Crabbro-Plan", cand.Plan.ID)
	}
	h.Set("X-Crabbro-Model", cand.Target.Model)
	if family := cand.CanonicalModelFamily(); config.ValidModelFamily(family) {
		h.Set("X-Crabbro-Family", family)
	} else {
		// Drop any upstream-supplied header so a provider cannot spoof the
		// served family when the selected target has no valid family.
		h.Del("X-Crabbro-Family")
	}
	h.Set("X-Crabbro-Attempt", strconv.Itoa(attemptCount))
	if translated {
		h.Set("X-Crabbro-Translated", "1")
	}
	if cand.DecisionMode != "" {
		h.Set("X-Crabbro-Decision-Mode", cand.DecisionMode)
	}
}

func stripProxyHopHeaders(h http.Header) {
	for _, k := range []string{"Connection", "Keep-Alive", "Proxy-Authenticate", "Proxy-Authorization", "Proxy-Connection", "Te", "Trailer", "Transfer-Encoding", "Upgrade", clientid.HeaderClient} {
		h.Del(k)
	}
}

func copyResponseHeaders(dst, src http.Header) {
	for k, vs := range src {
		lk := strings.ToLower(k)
		if lk == "x-crabbro-decision-images" || lk == "x-crabbro-family" || lk == "connection" || lk == "keep-alive" || lk == "transfer-encoding" || lk == "upgrade" {
			continue
		}
		for _, v := range vs {
			dst.Add(k, v)
		}
	}
}

func flattenHeaders(h http.Header) ([]shared.HeaderField, shared.Headers) {
	flat := shared.Headers{}
	list := make([]shared.HeaderField, 0, len(h))
	for k, vs := range h {
		cp := append([]string(nil), vs...)
		list = append(list, shared.HeaderField{Name: k, Values: cp})
		if len(cp) > 0 {
			flat[k] = strings.Join(cp, ", ")
		}
	}
	return list, flat
}
