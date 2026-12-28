package proxy

import (
	"bytes"
	"encoding/json"
	"errors"
	"github.com/lidessen/crabbro/internal/inspect"
	"github.com/lidessen/crabbro/internal/shared"
	"io"
	"net/http"
	"slices"
	"sync/atomic"
)

// GatewayOffloader executes a sanitized gateway ingress request in process.
type GatewayOffloader interface {
	Offload(*http.Request) (*http.Response, error)
}

type gatewayMaxBodyProvider interface {
	MaxRequestBody() int64
}

func (p *Proxy) offloadMaxBody() int64 {
	if provider, ok := p.GatewayOffloader.(gatewayMaxBodyProvider); ok {
		if maxBody := provider.MaxRequestBody(); maxBody > 0 {
			return maxBody
		}
	}
	return shared.DefaultMaxGatewayRequestBody
}

var (
	errOffloadFallback             = errors.New("gateway offload fallback")
	errOffloadNativeWebSearch      = errors.New("gateway offload uses original upstream for native web search")
	errOffloadClientModelUnmatched = errors.New("client model does not match offload rule")
	errOffloadConfiguredFallback   = errors.New("gateway offload uses configured original upstream fallback")
)

type replayBody struct {
	io.Reader
	io.Closer
}

func (p *Proxy) offload(ex *Exchange, action shared.RuleAction) (*http.Response, error) {
	fallback, _ := action.Params["fallbackToUpstream"].(bool)
	saved := *ex
	var consumed bytes.Buffer
	ex.offloaded = true
	ex.decision = "gateway-offload"
	protocol, _ := action.Params["protocol"].(string)
	model, _ := action.Params["model"].(string)
	source := ex.outbound.Clone(ex.ctx)
	source.Header = ex.sourceHeader.Clone()
	source.URL = ex.sourceURL
	source.Body = ex.outbound.Body
	if fallback && source.Body != nil {
		source.Body = &replayBody{Reader: io.TeeReader(source.Body, &consumed), Closer: source.Body}
	}
	maxBody := p.offloadMaxBody()
	raw, document, err := readOffloadRequestJSON(source, maxBody)
	fallbackOn, _ := action.Params["fallbackToUpstreamOn"].([]shared.OffloadFailure)
	fallbackModel, _ := action.Params["fallbackUpstreamModel"].(string)
	originalAnthropic := isOriginalAnthropicRequest(source, protocol)
	tryConfiguredFallback := func(reason shared.OffloadFailure) (bool, error) {
		if !originalAnthropic || fallbackModel == "" || document == nil || ex.ctx.Err() != nil || !slices.Contains(fallbackOn, reason) {
			return false, nil
		}
		*ex = saved
		if err := ex.useOriginalAnthropic(source, raw, maxBody, fallbackModel, "gateway-offload-fallback", "anthropic-offload-fallback"); err != nil {
			return true, err
		}
		return true, errOffloadConfiguredFallback
	}
	var clean *http.Request
	var body []byte
	if err == nil {
		mapping, _ := action.Params["modelOverrides"].(map[string]string)
		models, _ := action.Params["clientModels"].([]string)
		if len(mapping) > 0 {
			model = mappedOffloadTarget(document, mapping)
		}
		if (len(mapping) > 0 && model == "") || (len(models) > 0 && !matchesOffloadClientModel(document, models)) {
			*ex = saved
			ex.replaceRequestJSONBody(raw, false)
			return nil, errOffloadClientModelUnmatched
		}
		searchModel, _ := action.Params["webSearchUpstreamModel"].(string)
		if protocol == "anthropic-messages" && searchModel != "" && originalAnthropic && hasNativeWebSearchTool(document) {
			if err := ex.useOriginalAnthropic(source, raw, maxBody, searchModel, "native-web-search", "anthropic-native-web-search"); err != nil {
				return nil, err
			}
			return nil, errOffloadNativeWebSearch
		}
		clean, body, err = buildOffloadRequestFromJSON(source, protocol, model, maxBody, offloadOptionsFromParams(action.Params), raw, document, ex.jsonRewrites...)
	}
	if fallback && saved.outbound.Body != nil {
		original := saved.outbound.Body
		saved.outbound.Body = &replayBody{Reader: io.MultiReader(bytes.NewReader(consumed.Bytes()), original), Closer: original}
	}
	tryFallback := func() (*http.Response, error) {
		*ex = saved
		ex.offloaded = false
		ex.decision = "gateway-offload-fallback"
		return nil, errOffloadFallback
	}
	// No request-derived metadata or rule output is committed on this path.
	ex.record = &shared.Request{StartedAt: ex.started, Kind: "proxy", Method: http.MethodPost, PolicyGeneration: ex.policyGen, RuleGeneration: ex.ruleGen}
	ex.traces, ex.tags, ex.events, ex.activities = nil, nil, nil, nil
	ex.reqCapture = nil
	ex.preview = nil
	ex.previewTruncated = false
	if err == nil {
		ex.outbound = clean
		ex.record.Method, ex.record.Scheme, ex.record.Host, ex.record.Path = clean.Method, clean.URL.Scheme, clean.URL.Host, clean.URL.Path
		ex.record.URL, ex.record.OriginalURL, ex.record.EffectiveURL = clean.URL.String(), clean.URL.String(), clean.URL.String()
		ex.record.RequestHeaderList, ex.record.RequestHeaders = headerFields(clean.Header)
		ex.record.RequestBodyBytes = int64(len(body))
		ex.preview = body
		if len(ex.preview) > shared.MaxBodySize {
			ex.preview = ex.preview[:shared.MaxBodySize]
			ex.previewTruncated = true
		}
	} else {
		ex.outbound = nil
	}
	if err != nil {
		if fallback {
			return tryFallback()
		}
		ex.failureStage = "gateway_offload"
		if errors.Is(err, errOffloadCredentialInStructuredField) {
			return nil, &errReject{status: http.StatusBadRequest, body: errOffloadCredentialInStructuredField.Error()}
		}
		if errors.Is(err, errRequestBodyTooLarge) {
			return nil, &errReject{status: http.StatusRequestEntityTooLarge, body: "offload request body exceeds gateway limit"}
		}
		if errors.Is(err, errUnsupportedContentEncoding) {
			return nil, &errReject{status: http.StatusUnsupportedMediaType, body: "unsupported request content encoding"}
		}
		return nil, errors.New("invalid gateway offload request")
	}
	if p.GatewayOffloader == nil {
		if selected, err := tryConfiguredFallback(shared.OffloadGatewayUnavailable); selected {
			return nil, err
		}
		if fallback {
			return tryFallback()
		}
		ex.failureStage = "gateway_offload"
		return nil, errors.New("gateway unavailable")
	}
	var reported atomic.Pointer[shared.OffloadFailure]
	if len(fallbackOn) > 0 {
		clean = clean.WithContext(shared.WithOffloadFailureObserver(clean.Context(), func(reason shared.OffloadFailure) {
			reported.Store(&reason)
		}))
	}
	resp, err := p.GatewayOffloader.Offload(clean)
	if err != nil {
		if selected, err := tryConfiguredFallback(shared.OffloadGatewayUnavailable); selected {
			return nil, err
		}
		if fallback {
			return tryFallback()
		}
		ex.failureStage = "gateway_offload"
		return nil, errors.New("gateway offload failed")
	}
	if reason := reported.Load(); reason != nil && resp != nil && resp.StatusCode >= 400 {
		if selected, err := tryConfiguredFallback(*reason); selected {
			if resp.Body != nil {
				_ = resp.Body.Close()
			}
			return nil, err
		}
	}
	return resp, nil
}

func (ex *Exchange) useOriginalAnthropic(source *http.Request, raw []byte, maxBody int64, model, decision, tag string) error {
	var document map[string]json.RawMessage
	if err := json.Unmarshal(raw, &document); err != nil {
		return &errReject{status: http.StatusBadRequest, body: "cannot prepare original Anthropic request"}
	}
	document["model"], _ = json.Marshal(model)
	body, err := json.Marshal(document)
	if err != nil || int64(len(body)) > maxBody {
		return &errReject{status: http.StatusBadRequest, body: "cannot prepare original Anthropic request"}
	}
	stripHopByHop(source.Header)
	inspect.StripStamps(source.Header)
	source.Host = source.URL.Host
	ex.outbound = source
	ex.record.EffectiveURL = source.URL.String()
	ex.offloaded = false
	ex.decision = decision
	ex.tags = append(ex.tags, tag)
	ex.jsonRewrites = nil
	ex.replaceRequestJSONBody(body, true)
	return nil
}
