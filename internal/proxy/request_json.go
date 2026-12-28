package proxy

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/lidessen/crabbro/internal/shared"
	"github.com/lidessen/crabbro/internal/transform"
)

var (
	errRequestBodyTooLarge        = errors.New("JSON request body exceeds limit")
	errUnsupportedContentEncoding = errors.New("unsupported request content encoding")
)

func readRequestJSON(req *http.Request, limit int64) ([]byte, map[string]any, error) {
	if req.Body == nil {
		return nil, nil, errors.New("missing request body")
	}
	var reader io.Reader = req.Body
	enc := strings.TrimSpace(req.Header.Get("Content-Encoding"))
	if strings.EqualFold(enc, "gzip") {
		gz, err := gzip.NewReader(req.Body)
		if err != nil {
			return nil, nil, errors.New("invalid gzip request body")
		}
		defer gz.Close()
		reader = gz
	} else if enc != "" && !strings.EqualFold(enc, "identity") {
		return nil, nil, errUnsupportedContentEncoding
	}
	raw, err := io.ReadAll(io.LimitReader(reader, limit+1))
	if err != nil {
		return nil, nil, errors.New("failed reading JSON request body")
	}
	if int64(len(raw)) > limit {
		return nil, nil, errRequestBodyTooLarge
	}
	var obj map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&obj); err != nil || obj == nil || dec.Decode(new(any)) != io.EOF {
		return nil, nil, errors.New("invalid request JSON object")
	}
	return raw, obj, nil
}

func rewriteRequestJSON(ex *Exchange) error {
	const limit = shared.DefaultMaxGatewayRequestBody
	req := ex.outbound
	raw, obj, err := readRequestJSON(req, limit)
	if err != nil {
		return err
	}
	changed, err := transform.ApplyJSONRewrites(obj, ex.jsonRewrites, limit-int64(len(raw)))
	if err != nil {
		return err
	}
	if changed {
		raw, err = json.Marshal(obj)
		if err != nil || len(raw) > limit {
			return errors.New("invalid rewritten request body")
		}
	}
	ex.replaceRequestJSONBody(raw, changed)
	return nil
}

func (ex *Exchange) replaceRequestJSONBody(raw []byte, changed bool) {
	req := ex.outbound
	if enc := strings.TrimSpace(req.Header.Get("Content-Encoding")); enc != "" && !strings.EqualFold(enc, "identity") {
		req.Header.Del("Content-Encoding")
		changed = true
	}
	if changed {
		req.Header.Del("Content-Length")
		req.TransferEncoding = nil
		req.ContentLength = int64(len(raw))
	}
	_ = req.Body.Close()
	req.GetBody = func() (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(raw)), nil
	}
	ex.reqCapture = &captureReader{r: bytes.NewReader(raw), limit: shared.MaxBodySize}
	req.Body = io.NopCloser(ex.reqCapture)
	ex.preview = raw[:min(len(raw), shared.MaxBodySize)]
	ex.previewTruncated = len(raw) > shared.MaxBodySize
}
