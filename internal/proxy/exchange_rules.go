package proxy

import (
	"errors"
	"github.com/lidessen/crabbro/internal/rule"
	"github.com/lidessen/crabbro/internal/shared"
	"github.com/lidessen/crabbro/internal/transform"
	"github.com/lidessen/crabbro/pkg/api"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// errReject is a typed rejection. The ingress boundary turns it into a
// defined HTTP response. It replaces the old silent abort.
type errReject struct {
	status int
	body   string
}

func (e *errReject) Error() string { return "rejected by rule" }

func compose(mws []Middleware, terminal ExchangeHandler) ExchangeHandler {
	h := terminal
	for i := len(mws) - 1; i >= 0; i-- {
		h = mws[i].Wrap(h)
	}
	return h
}

func (p *Proxy) enabledRuleCount() int {
	if p.RuleStore == nil {
		return 0
	}
	_, rules := p.RuleStore.Snapshot()
	return len(rules)
}

func (p *Proxy) ruleMiddleware(ex *Exchange) []Middleware {
	if p.RuleStore == nil || p.RuleEngine == nil {
		return nil
	}
	gen, rules := p.RuleStore.Snapshot()
	ex.ruleGen = gen
	ex.record.RuleGeneration = gen
	mws := make([]Middleware, 0, len(rules))
	for _, rl := range rules {
		mws = append(mws, &ruleMiddleware{rule: rl, proxy: p})
	}
	return mws
}

type ruleMiddleware struct {
	rule  *shared.Rule
	proxy *Proxy
}

func (m *ruleMiddleware) ID() string    { return string(m.rule.ID) }
func (m *ruleMiddleware) Priority() int { return m.rule.Priority }

func (m *ruleMiddleware) Wrap(next ExchangeHandler) ExchangeHandler {
	return func(ex *Exchange) (*http.Response, error) {
		if ex.bypass {
			return next(ex)
		}
		if time.Since(ex.started) > shared.DefaultRuleBudget {
			ex.traces = append(ex.traces, shared.RuleTrace{
				RuleID:      m.rule.ID,
				RuleVersion: m.rule.Version,
				Error:       "rule evaluation budget exceeded",
			})
			if m.rule.FailureMode == "fail-closed" {
				ex.decision = "reject"
				return nil, &errReject{status: http.StatusForbidden, body: "rule evaluation budget exceeded"}
			}
			return next(ex)
		}

		view := ex.viewRequest()
		// What is left of the exchange's budget is the deadline for this
		// rule, all stages together.
		result := m.proxy.RuleEngine.Evaluate(m.rule.Script, view, string(ex.preview), shared.DefaultRuleBudget-time.Since(ex.started))
		trace := shared.RuleTrace{
			RuleID:      m.rule.ID,
			RuleVersion: m.rule.Version,
			Matched:     result.Matched && result.SchemaValid && result.Error == "",
			DurationMs:  result.DurationMs,
			Error:       result.Error,
			Stages:      result.Stages,
			Vars:        result.Vars,
		}
		if result.Error != "" || !result.SchemaValid {
			trace.Matched = false
			ex.traces = append(ex.traces, trace)
			ex.emit(m.proxy, shared.EventRuleEvaluated, map[string]any{
				"ruleId": m.rule.ID, "matched": false, "error": result.Error,
			})
			if m.rule.FailureMode == "fail-closed" {
				ex.decision = "reject"
				return nil, &errReject{status: http.StatusForbidden, body: "rule failed closed"}
			}
			return next(ex)
		}
		if !result.Matched {
			ex.traces = append(ex.traces, trace)
			ex.emit(m.proxy, shared.EventRuleEvaluated, map[string]any{
				"ruleId": m.rule.ID, "matched": false,
			})
			return next(ex)
		}

		trace.Phase = "request"
		trace.Actions = result.Actions
		ex.traces = append(ex.traces, trace)
		ex.matched = append(ex.matched, m.rule)
		ex.emit(m.proxy, shared.EventRuleEvaluated, map[string]any{
			"ruleId": m.rule.ID, "matched": true,
		})
		ex.emit(m.proxy, shared.EventRuleApplied, map[string]any{
			"ruleId": m.rule.ID, "actions": result.Actions,
		})

		reqActions, respActions := splitStage(result.Actions)
		priorRewrites := len(ex.jsonRewrites)
		for _, action := range reqActions {
			switch action.Type {
			case shared.ActionRewriteRequestJSON:
				edits, err := transform.ParseJSONRewrites(action.Params)
				if err != nil {
					return nil, err
				}
				ex.jsonRewrites = append(ex.jsonRewrites, edits...)
			case shared.ActionGatewayOffload:
				resp, err := m.proxy.offload(ex, action)
				if errors.Is(err, errOffloadClientModelUnmatched) {
					ex.jsonRewrites = ex.jsonRewrites[:priorRewrites]
					otherActions := make([]shared.RuleAction, 0, len(reqActions))
					for _, a := range reqActions {
						if a.Type != shared.ActionGatewayOffload && a.Type != shared.ActionRewriteRequestJSON {
							otherActions = append(otherActions, a)
						}
					}
					if len(otherActions) > 0 {
						m.proxy.noteApply(ex, m.rule, "request")
						synthetic, patchErr := applyRequestPatch(ex, otherActions)
						if patchErr != nil {
							return nil, patchErr
						}
						if synthetic != nil {
							ex.decision = "respond"
							if err := applyResponseActions(synthetic, respActions); err != nil {
								return nil, err
							}
							if result.HasResponsePipeline {
								return m.applyResponsePhase(ex, synthetic)
							}
							return synthetic, nil
						}
					}
					return next(ex)
				}
				if errors.Is(err, errOffloadNativeWebSearch) {
					m.proxy.noteApply(ex, m.rule, "request")
					return m.proxy.upstreamTerminal(ex)
				}
				attempt := api.OffloadAttempt{RuleID: m.rule.ID, Outcome: api.OffloadForwarded}
				switch {
				case errors.Is(err, errOffloadFallback), errors.Is(err, errOffloadConfiguredFallback):
					attempt.Outcome = api.OffloadFallback
				case err != nil:
					attempt.Outcome = api.OffloadFailed
				}
				ex.offloadAttempts = append(ex.offloadAttempts, attempt)
				if errors.Is(err, errOffloadConfiguredFallback) {
					return m.proxy.upstreamTerminal(ex)
				}
				if attempt.Outcome == api.OffloadFallback {
					return next(ex)
				}
				return resp, err
			}
		}
		m.proxy.noteApply(ex, m.rule, "request")
		synthetic, err := applyRequestPatch(ex, reqActions)
		if err != nil {
			return nil, err
		}
		if synthetic != nil {
			ex.decision = "respond"
			if err := applyResponseActions(synthetic, respActions); err != nil {
				return nil, err
			}
			if result.HasResponsePipeline {
				return m.applyResponsePhase(ex, synthetic)
			}
			return synthetic, nil
		}
		resp, err := next(ex)
		if err != nil || resp == nil || ex.offloaded {
			return resp, err
		}
		if len(respActions) > 0 {
			if err := applyResponseActions(resp, respActions); err != nil {
				if m.rule.FailureMode == "fail-closed" {
					ex.decision = "reject"
					return nil, &errReject{status: http.StatusForbidden, body: "response rule failed closed"}
				}
				ex.traces = append(ex.traces, shared.RuleTrace{
					RuleID: m.rule.ID, RuleVersion: m.rule.Version, Phase: "response", Error: err.Error(),
				})
				return resp, nil
			}
			return resp, nil
		}
		if result.HasResponsePipeline {
			return m.applyResponsePhase(ex, resp)
		}
		return resp, nil
	}
}

func (m *ruleMiddleware) applyResponsePhase(ex *Exchange, resp *http.Response) (*http.Response, error) {
	preview, truncated := previewResponse(resp)
	_, flat := headerFields(resp.Header)
	phase := &rule.Phase{
		HasResponse:           true,
		ResponseStatus:        resp.StatusCode,
		ResponseHeaders:       flat,
		ResponseBody:          string(preview),
		ResponseBodyTruncated: truncated,
	}
	remaining := shared.DefaultRuleBudget - time.Since(ex.started)
	if remaining <= 0 {
		ex.traces = append(ex.traces, shared.RuleTrace{
			RuleID: m.rule.ID, RuleVersion: m.rule.Version, Phase: "response",
			Error: "rule evaluation budget exceeded",
		})
		if m.rule.FailureMode == "fail-closed" {
			ex.decision = "reject"
			return nil, &errReject{status: http.StatusForbidden, body: "rule evaluation budget exceeded"}
		}
		return resp, nil
	}
	result := m.proxy.RuleEngine.EvaluatePhase(m.rule.Script, ex.viewRequest(), string(ex.preview), phase, remaining)
	trace := shared.RuleTrace{
		RuleID: m.rule.ID, RuleVersion: m.rule.Version, Phase: "response",
		DurationMs: result.DurationMs, Error: result.Error,
		Matched: result.Matched && result.SchemaValid && result.Error == "",
		Stages:  result.Stages, Vars: result.Vars,
	}
	if result.Error != "" || !result.SchemaValid || !result.Matched {
		trace.Matched = false
		ex.traces = append(ex.traces, trace)
		if result.Error != "" && m.rule.FailureMode == "fail-closed" {
			ex.decision = "reject"
			return nil, &errReject{status: http.StatusForbidden, body: "response rule failed closed"}
		}
		return resp, nil
	}
	_, respActions := splitStage(result.Actions)
	trace.Actions = respActions
	ex.traces = append(ex.traces, trace)
	if len(respActions) == 0 {
		return resp, nil
	}
	if err := applyResponseActions(resp, respActions); err != nil {
		trace.Error = err.Error()
		trace.Matched = false
		if m.rule.FailureMode == "fail-closed" {
			ex.decision = "reject"
			return nil, &errReject{status: http.StatusForbidden, body: "response rule failed closed"}
		}
		return resp, nil
	}
	ex.emit(m.proxy, shared.EventRuleApplied, map[string]any{
		"ruleId": m.rule.ID, "phase": "response", "actions": respActions,
	})
	m.proxy.noteApply(ex, m.rule, "response")
	return resp, nil
}

func (p *Proxy) noteApply(ex *Exchange, rl *shared.Rule, phase string) {
	if p == nil || p.Sink == nil || rl == nil || ex == nil || ex.record == nil {
		return
	}
	if !ex.captureStarted {
		ex.activities = append(ex.activities, exchangeActivity{rule: rl, phase: phase})
		return
	}
	p.Sink.NoteActivity("rule_applied", ex.record.SessionID, string(ex.record.ID), string(rl.ID), strings.TrimSpace(phase+" "+rl.Name))
}

func applyRequestPatch(ex *Exchange, actions []shared.RuleAction) (*http.Response, error) {
	var synthetic *http.Response
	for _, action := range actions {
		switch action.Type {
		case shared.ActionTag:
			ex.tags = append(ex.tags, stringListParam(action.Params["tags"])...)
		case shared.ActionSetRequestHeader:
			name, _ := action.Params["name"].(string)
			value, _ := action.Params["value"].(string)
			ex.outbound.Header.Set(name, value)
		case shared.ActionRemoveRequestHeader:
			name, _ := action.Params["name"].(string)
			ex.outbound.Header.Del(name)
		case shared.ActionRewriteURL:
			raw, _ := action.Params["url"].(string)
			u, err := url.Parse(raw)
			if err != nil {
				return nil, err
			}
			ex.outbound.URL = u
			ex.outbound.Host = u.Host
			ex.record.EffectiveURL = u.String()
		case shared.ActionBlock:
			status := intParam(action.Params["status"], http.StatusForbidden)
			body, _ := action.Params["body"].(string)
			ex.decision = "respond"
			synthetic = textResponse(status, body)
		case shared.ActionMockResponse:
			status := intParam(action.Params["status"], http.StatusOK)
			body, _ := action.Params["body"].(string)
			resp := textResponse(status, body)
			if headers, ok := action.Params["headers"].(map[string]string); ok {
				for k, v := range headers {
					resp.Header.Set(k, v)
				}
			}
			ex.decision = "respond"
			synthetic = resp
		case shared.ActionAbort:
			ex.decision = "reject"
			return nil, &errReject{status: http.StatusForbidden, body: "rejected by rule"}
		}
	}
	return synthetic, nil
}

func (ex *Exchange) viewRequest() *shared.Request {
	u := ex.outbound.URL
	_, flat := headerFields(ex.outbound.Header)
	return &shared.Request{
		ID:             ex.record.ID,
		Method:         ex.outbound.Method,
		Scheme:         u.Scheme,
		Host:           u.Host,
		Path:           u.Path,
		Query:          u.RawQuery,
		URL:            u.String(),
		OriginalURL:    ex.record.OriginalURL,
		RequestHeaders: flat,
		ClientAddr:     ex.record.ClientAddr,
	}
}
