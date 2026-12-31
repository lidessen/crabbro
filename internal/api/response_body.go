package api

import (
	"bytes"
	"compress/gzip"
	"compress/zlib"
	"errors"
	"io"
	"strings"
	"unicode/utf8"

	"github.com/andybalholm/brotli"
	"github.com/lidessen/crabbro/internal/secret"
	"github.com/lidessen/crabbro/internal/shared"
)

// setResponseBodyPreview decodes the captured copy at the inspection boundary.
// The original response headers and body stay available to the forwarding path.
func (s *Server) setResponseBodyPreview(detail *shared.RequestDetailResponse, body []byte) {
	var encoding string
	for name, value := range detail.Request.ResponseHeaders {
		if strings.EqualFold(name, "Content-Encoding") {
			encoding = strings.ToLower(strings.TrimSpace(value))
			break
		}
	}
	if encoding == "" || encoding == "identity" {
		text := string(body)
		if s.Secrets != nil {
			values, err := s.Secrets.AllValues()
			if err != nil {
				detail.ResponseBodyUnavailableReason = "Could not load secrets for response scrubbing; check secret store permissions."
				return
			}
			text = secret.ScrubText(text, values...)
		}
		detail.ResponseBody = &text
		return
	}

	source := bytes.NewReader(body)
	var reader io.ReadCloser
	var err error
	switch encoding {
	case "br":
		reader = io.NopCloser(brotli.NewReader(source))
	case "gzip", "x-gzip":
		reader, err = gzip.NewReader(source)
	case "deflate":
		reader, err = zlib.NewReader(source)
	default:
		detail.ResponseBodyUnavailableReason = "Response preview uses an unsupported content encoding."
		return
	}
	if err != nil {
		detail.ResponseBodyUnavailableReason = "Could not decode the captured response preview."
		return
	}
	defer reader.Close()

	decoded, err := io.ReadAll(io.LimitReader(reader, shared.MaxBodySize+1))
	truncated := detail.Request.ResponseBodyTruncated
	if err != nil && !(truncated && len(decoded) > 0 && errors.Is(err, io.ErrUnexpectedEOF)) {
		detail.ResponseBodyUnavailableReason = "Could not decode the captured response preview."
		return
	}
	text := string(decoded)
	if s.Secrets != nil {
		values, err := s.Secrets.AllValues()
		if err != nil {
			detail.ResponseBodyUnavailableReason = "Could not load secrets for response scrubbing; check secret store permissions."
			return
		}
		text = secret.ScrubText(text, values...)
	}
	if len(decoded) > shared.MaxBodySize || len(text) > shared.MaxBodySize {
		truncated = true
		text = text[:min(len(text), shared.MaxBodySize)]
	}
	if truncated {
		for i := len(text) - 1; i >= max(0, len(text)-utf8.UTFMax); i-- {
			if utf8.RuneStart(text[i]) {
				if !utf8.FullRuneInString(text[i:]) {
					text = text[:i]
				}
				break
			}
		}
	}
	if !utf8.ValidString(text) {
		detail.ResponseBodyUnavailableReason = "Decoded response preview contains binary data."
		return
	}
	detail.Request.ResponseBodyTruncated = truncated
	detail.ResponseBody = &text
}
