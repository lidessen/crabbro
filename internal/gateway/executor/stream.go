package executor

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/lidessen/crabbro/internal/gateway/codec"
	"github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/gateway/ledger"
	"github.com/lidessen/crabbro/internal/gateway/router"
	"github.com/lidessen/crabbro/internal/secret"
	"github.com/lidessen/crabbro/internal/shared"
)

func (e *Executor) commitStream(
	w http.ResponseWriter,
	r *http.Request,
	rec *shared.Request,
	cand router.Candidate,
	sel *router.Selection,
	ingress codec.IngressInfo,
	attempts []shared.GatewayAttempt,
	resp *http.Response,
	peeked []byte,
	sseRest io.Reader,
	bridgeState any,
	scrubVals []string,
	accountedAttempts *int,
	exStarted time.Time,
	attStart time.Time,
) {
	defer resp.Body.Close()
	needBridge := cand.EndpointProto != ingress.Protocol

	if !needBridge {
		copyResponseHeaders(w.Header(), resp.Header)
		w.Header().Del("Content-Length")
	} else {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Connection", "keep-alive")
	}
	setTraceHeaders(w.Header(), sel.Route.ID, cand, len(attempts), needBridge)
	w.WriteHeader(http.StatusOK)

	timed := &streamTimingWriter{w: w, tap: codec.NewStreamDeltaTap(ingress.Protocol)}
	var flusher http.Flusher
	if _, ok := w.(http.Flusher); ok {
		flusher = timed
		flusher.Flush()
	}

	var usage shared.TokenUsage
	var preview bytes.Buffer
	var streamErr error

	if timed.writeErr != nil {
		streamErr = timed.writeErr
	} else if !needBridge {
		tap := codec.NewUsageTap(cand.EndpointProto)
		var sigTap *codec.SignatureStreamTap
		if e.Signatures != nil {
			sigTap = codec.NewSignatureStreamTap(cand.EndpointProto, codec.CandidateSignatureOrigin(cand), e.Signatures)
		}
		dst := &streamSinkWriter{w: timed, f: flusher, tap: tap, preview: &preview, sigTap: sigTap}
		src := io.MultiReader(bytes.NewReader(peeked), sseRest)
		if ingress.Protocol == config.ProtocolOpenAIChat {
			normalizer := &chatStreamIDWriter{w: dst}
			_, streamErr = io.Copy(normalizer, src)
			if err := normalizer.Close(); streamErr == nil {
				streamErr = err
			}
		} else {
			_, streamErr = io.Copy(dst, src)
		}
		if errors.Is(streamErr, errChatStreamDone) {
			streamErr = nil
		}
		sigTap.Close()
		usage = tap.Usage()
	} else {
		capW := &limitedPreviewWriter{w: timed, preview: &preview}
		srcRC := struct {
			io.Reader
			io.Closer
		}{Reader: sseRest, Closer: resp.Body}
		usage, streamErr = e.Bridge.TranslateStream(cand, ingress, bridgeState, peeked, srcRC, capW, flusher)
	}
	if timed.writeErr != nil {
		streamErr = timed.writeErr
	}

	finished := time.Now()
	firstDelta := timed.firstDelta
	if firstDelta.IsZero() {
		firstDelta = finished
	}
	ttftMs := firstDelta.Sub(attStart).Milliseconds()
	genMs := finished.Sub(firstDelta).Milliseconds()
	attempts[len(attempts)-1].TTFTMs = ttftMs
	attempts[len(attempts)-1].LatencyMs = ttftMs
	totalDur := finished.Sub(exStarted).Milliseconds()
	if streamErr != nil {
		failureStage := "upstream_stream"
		failureStatus := http.StatusBadGateway
		switch {
		case r.Context().Err() != nil:
			failureStage = clientCanceled
			failureStatus = statusClientClosedRequest
		case timed.writeErr != nil:
			failureStage = "downstream_stream"
		default:
			if health := e.health(); health != nil {
				health.RecordOutcome(cand.Plan.ID, true, totalDur)
				health.EnterPlanCooldown(cand.Plan.ID, "plan", "mid-stream drop", 10*time.Second, finished.UTC())
				attempts[len(attempts)-1].CooldownApplied = "plan:10s"
			}
			writeMidStreamError(w, flusher, ingress.Protocol, secret.ScrubText(streamErr.Error(), scrubVals...))
		}
		attempts[len(attempts)-1].ErrorKind = failureStage
		if e.Ledger != nil {
			_ = e.Ledger.Record(ledger.UsageEntry{
				Timestamp:  finished.UTC(),
				PlanID:     cand.Plan.ID,
				Model:      cand.Target.Model,
				Protocol:   cand.EndpointProto,
				RouteID:    sel.Route.ID,
				SessionKey: sel.Signals.SessionKey,
				Status:     failureStatus,
				ErrorKind:  failureStage,
				TTFTMs:     ttftMs,
				DurationMs: totalDur,
				IsRetry:    *accountedAttempts > 0,
			})
		}
		e.finalizeRecord(rec, cand, attempts, usage, http.StatusOK, w.Header(), preview.Bytes(), needBridge, scrubVals, exStarted, failureStage)
		return
	}

	e.recordSuccess(sel, cand, usage, ttftMs, totalDur, genMs, accountedAttempts)
	e.finalizeRecord(rec, cand, attempts, usage, http.StatusOK, w.Header(), preview.Bytes(), needBridge, scrubVals, exStarted, "")
}

// peekFirstSSE reads from r up to maxSSEPeekBytes skipping blank lines,
// SSE comments (:...), and benign ping events until the first substantive event arrives.
// It returns rest (the bufio.Reader) so bytes read ahead by bufio are never dropped.
func peekFirstSSE(r io.Reader, proto string) (peeked []byte, rest io.Reader, errCode, errMsg string, hasErr, emptyEOF bool) {
	br := bufio.NewReader(r)
	var rawBuf bytes.Buffer
	var evName string
	var dataBuf bytes.Buffer

	for rawBuf.Len() < maxSSEPeekBytes {
		line, err := br.ReadBytes('\n')
		if len(line) > 0 {
			rawBuf.Write(line)
			trimmed := strings.TrimRight(string(line), "\r\n")
			switch {
			case trimmed == "":
				if dataBuf.Len() > 0 {
					c, m, isErr := codec.DetectSSEError(proto, evName, dataBuf.Bytes())
					if isErr {
						return rawBuf.Bytes(), br, c, m, true, false
					}
					// Ignore ping events and keep peeking until substantive data or end.
					if evName == "ping" || bytes.Contains(dataBuf.Bytes(), []byte(`"type":"ping"`)) {
						evName = ""
						dataBuf.Reset()
						continue
					}
					return rawBuf.Bytes(), br, "", "", false, false
				}
				evName = ""
			case strings.HasPrefix(trimmed, ":"):
				// comment / keepalive
			case strings.HasPrefix(trimmed, "event:"):
				evName = strings.TrimSpace(strings.TrimPrefix(trimmed, "event:"))
			case strings.HasPrefix(trimmed, "data:"):
				d := strings.TrimSpace(strings.TrimPrefix(trimmed, "data:"))
				if dataBuf.Len() > 0 {
					dataBuf.WriteByte('\n')
				}
				dataBuf.WriteString(d)
			}
		}
		if err != nil {
			if dataBuf.Len() > 0 {
				c, m, isErr := codec.DetectSSEError(proto, evName, dataBuf.Bytes())
				if isErr {
					return rawBuf.Bytes(), br, c, m, true, false
				}
				return rawBuf.Bytes(), br, "", "", false, false
			}
			if errors.Is(err, io.EOF) && rawBuf.Len() == 0 {
				return nil, br, "", "", false, true
			}
			if rawBuf.Len() > 0 {
				return rawBuf.Bytes(), br, "", "", false, false
			}
			return nil, br, "stream_read_error", err.Error(), true, false
		}
	}
	return rawBuf.Bytes(), br, "", "", false, false
}

func writeMidStreamError(w http.ResponseWriter, f http.Flusher, proto, msg string) {
	var frame string
	switch proto {
	case config.ProtocolAnthropic:
		b, _ := json.Marshal(map[string]any{"type": "error", "error": map[string]any{"type": "api_error", "message": msg}})
		frame = "event: error\ndata: " + string(b) + "\n\n"
	default:
		b, _ := json.Marshal(map[string]any{"error": map[string]any{"message": msg, "type": "upstream_stream_error"}})
		frame = "data: " + string(b) + "\n\ndata: [DONE]\n\n"
	}
	_, _ = io.WriteString(w, frame)
	if f != nil {
		f.Flush()
	}
}

type streamTimingWriter struct {
	w          http.ResponseWriter
	tap        *codec.StreamDeltaTap
	firstDelta time.Time
	writeErr   error
}

func (s *streamTimingWriter) Write(p []byte) (int, error) {
	if s.writeErr != nil {
		return 0, s.writeErr
	}
	n, err := s.w.Write(p)
	if err == nil && n < len(p) {
		err = io.ErrShortWrite
	}
	s.writeErr = err
	if s.firstDelta.IsZero() && n > 0 {
		written := time.Now()
		_, _ = s.tap.Write(p[:n])
		if s.tap.Found() {
			s.firstDelta = written
		}
	}
	return n, err
}

func (s *streamTimingWriter) Flush() {
	if s.writeErr == nil {
		s.writeErr = http.NewResponseController(s.w).Flush()
	}
}

type streamSinkWriter struct {
	w       *streamTimingWriter
	f       http.Flusher
	tap     *codec.UsageTap
	sigTap  *codec.SignatureStreamTap
	preview *bytes.Buffer
}

func (s *streamSinkWriter) Write(p []byte) (int, error) {
	var done bool
	if s.tap != nil {
		n, terminal := s.tap.FeedThroughChatDone(p)
		p, done = p[:n], terminal
	}
	if s.sigTap != nil {
		_, _ = s.sigTap.Write(p)
	}
	if s.preview != nil && s.preview.Len() < shared.MaxBodySize {
		rem := shared.MaxBodySize - s.preview.Len()
		if len(p) <= rem {
			s.preview.Write(p)
		} else {
			s.preview.Write(p[:rem])
		}
	}
	n, err := s.w.Write(p)
	if s.f != nil {
		s.f.Flush()
	}
	if err == nil {
		err = s.w.writeErr
	}
	if err == nil && done {
		// Stop io.Copy once the terminal event has reached the client.
		return n, errChatStreamDone
	}
	return n, err
}

// chatStreamIDWriter locks the first non-empty chunk ID while forwarding lines
// as soon as they are complete. The buffer holds only the current partial line.
type chatStreamIDWriter struct {
	w       io.Writer
	partial []byte
	id      string
}

func (s *chatStreamIDWriter) Write(p []byte) (int, error) {
	consumed := 0
	for len(p) > 0 {
		i := bytes.IndexByte(p, '\n')
		if i < 0 {
			s.partial = append(s.partial, p...)
			return consumed + len(p), nil
		}
		s.partial = append(s.partial, p[:i+1]...)
		consumed += i + 1
		line := s.partial
		s.partial = nil
		if err := s.writeLine(line); err != nil {
			return consumed, err
		}
		p = p[i+1:]
	}
	return consumed, nil
}

func (s *chatStreamIDWriter) Close() error {
	if len(s.partial) == 0 {
		return nil
	}
	line := s.partial
	s.partial = nil
	return s.writeLine(line)
}

func (s *chatStreamIDWriter) writeLine(line []byte) error {
	if bytes.HasPrefix(line, []byte("data: ")) {
		payload := bytes.TrimSuffix(bytes.TrimSuffix(line[6:], []byte("\n")), []byte("\r"))
		var object map[string]json.RawMessage
		if json.Unmarshal(payload, &object) == nil && object != nil {
			var id string
			if json.Unmarshal(object["id"], &id) == nil && id != "" {
				if s.id == "" {
					s.id = id
				} else if id != s.id {
					object["id"], _ = json.Marshal(s.id)
					encoded, _ := json.Marshal(object)
					ending := line[len(line)-(len(line[6:])-len(payload)):]
					line = append(append([]byte("data: "), encoded...), ending...)
				}
			}
		}
	}
	n, err := s.w.Write(line)
	if err == nil && n != len(line) {
		return io.ErrShortWrite
	}
	return err
}

type limitedPreviewWriter struct {
	w       io.Writer
	preview *bytes.Buffer
}

func (l *limitedPreviewWriter) Write(p []byte) (int, error) {
	if l.preview != nil && l.preview.Len() < shared.MaxBodySize {
		rem := shared.MaxBodySize - l.preview.Len()
		if len(p) <= rem {
			l.preview.Write(p)
		} else {
			l.preview.Write(p[:rem])
		}
	}
	return l.w.Write(p)
}
