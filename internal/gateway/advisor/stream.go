package advisor

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/lidessen/crabbro/internal/gateway/codec"
	"github.com/lidessen/crabbro/internal/gateway/config"
)

const maxAdvisorRoundBytes = 4 * 1024 * 1024

var errAdvisorResponseForwarded = errors.New("advisor round response forwarded")

type advisorOutput struct {
	writer  http.ResponseWriter
	stream  bool
	message map[string]any
	content []map[string]any
	usage   map[string]int64
	index   int
}

func (o *advisorOutput) event(kind string, data map[string]any) error {
	if !o.stream {
		return nil
	}
	if err := codec.WriteSSE(o.writer, kind, data); err != nil {
		return err
	}
	if f, ok := o.writer.(http.Flusher); ok {
		f.Flush()
	}
	return nil
}

func (o *advisorOutput) start(message map[string]any) error {
	if o.message != nil {
		return nil
	}
	o.message = message
	o.usage = make(map[string]int64)
	o.writer.Header().Set("Content-Type", "application/json")
	if o.stream {
		o.writer.Header().Set("Content-Type", "text/event-stream")
		o.writer.Header().Set("Cache-Control", "no-cache")
	}
	return o.event("message_start", map[string]any{"type": "message_start", "message": message})
}

func (o *advisorOutput) nextBlock(block map[string]any) (int, error) {
	index := o.index
	o.index++
	return index, o.event("content_block_start", map[string]any{"type": "content_block_start", "index": index, "content_block": block})
}

func (o *advisorOutput) stopBlock(index int) error {
	return o.event("content_block_stop", map[string]any{"type": "content_block_stop", "index": index})
}

func (o *advisorOutput) appendBlock(block map[string]any) error {
	o.content = append(o.content, block)
	index, err := o.nextBlock(block)
	if err != nil {
		return err
	}
	return o.stopBlock(index)
}

func (o *advisorOutput) finish(stop string) error {
	if o.stream {
		err := o.event("message_delta", map[string]any{
			"type": "message_delta", "delta": map[string]any{"stop_reason": stop, "stop_sequence": nil}, "usage": o.usage,
		})
		if err != nil {
			return err
		}
		return o.event("message_stop", map[string]any{"type": "message_stop"})
	}
	o.message["content"] = o.content
	if o.content == nil {
		o.message["content"] = []any{}
	}
	o.message["stop_reason"] = stop
	o.message["stop_sequence"] = nil
	o.message["usage"] = o.usage
	return json.NewEncoder(o.writer).Encode(o.message)
}

func (o *advisorOutput) fail(status int, message string) {
	if !o.stream || o.message == nil {
		writeJSONError(o.writer, status, "api_error", message)
		return
	}
	_ = o.event("error", map[string]any{"type": "error", "error": map[string]string{"type": "api_error", "message": message}})
}

type advisorRound struct {
	blocks   []*advisorBlock
	byIndex  map[int]*advisorBlock
	usage    map[string]int64
	stop     string
	started  bool
	complete bool
}

type advisorBlock struct {
	data      map[string]any
	index     int
	kind      string
	name      string
	id        string
	value     strings.Builder
	signature strings.Builder
}

type advisorEvent struct {
	Type         string          `json:"type"`
	Index        int             `json:"index"`
	Message      json.RawMessage `json:"message"`
	ContentBlock map[string]any  `json:"content_block"`
	Delta        map[string]any  `json:"delta"`
	Usage        json.RawMessage `json:"usage"`
}

func (g *Handler) readAdvisorRound(req *http.Request, snap *config.Snapshot, ingress codec.IngressInfo, body []byte, output *advisorOutput) (*advisorRound, error) {
	response, err := pipeResponse(req, func(w http.ResponseWriter, r *http.Request) {
		g.Executor.ServeHTTP(w, r, snap, ingress, body)
	})
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		if output.message != nil {
			return nil, errors.New("advisor continuation failed")
		}
		if value := response.Header.Get("Content-Type"); value != "" {
			output.writer.Header().Set("Content-Type", value)
		}
		output.writer.WriteHeader(response.StatusCode)
		_, _ = io.Copy(output.writer, response.Body)
		return nil, errAdvisorResponseForwarded
	}
	if !strings.Contains(strings.ToLower(response.Header.Get("Content-Type")), "text/event-stream") {
		return nil, errors.New("advisor round did not return SSE")
	}
	if output.message == nil {
		for _, name := range []string{"X-Crabbro-Route", "X-Crabbro-Plan", "X-Crabbro-Model"} {
			if val := response.Header.Get(name); val != "" {
				output.writer.Header().Set(name, val)
			}
		}
	}
	round := &advisorRound{byIndex: make(map[int]*advisorBlock), usage: make(map[string]int64)}
	err = codec.ReadSSEEvents(io.LimitReader(response.Body, maxAdvisorRoundBytes), func(_ string, data string) (bool, error) {
		var event advisorEvent
		dec := json.NewDecoder(strings.NewReader(data))
		dec.UseNumber()
		if err := dec.Decode(&event); err != nil {
			return true, err
		}
		return round.feed(event, output)
	})
	if err != nil {
		return nil, err
	}
	if !round.complete {
		return nil, io.ErrUnexpectedEOF
	}
	for name, count := range round.usage {
		output.usage[name] += count
	}
	return round, nil
}

func (r *advisorRound) feed(event advisorEvent, output *advisorOutput) (bool, error) {
	switch event.Type {
	case "message_start":
		if r.started {
			return true, errors.New("duplicate advisor round start")
		}
		var message map[string]any
		dec := json.NewDecoder(bytes.NewReader(event.Message))
		dec.UseNumber()
		if err := dec.Decode(&message); err != nil || message == nil {
			return true, errors.New("invalid advisor stream message")
		}
		usage, _ := json.Marshal(message["usage"])
		r.updateUsage(usage)
		r.started = true
		return false, output.start(message)
	case "content_block_start":
		if !r.started || event.ContentBlock == nil || r.byIndex[event.Index] != nil || len(r.blocks) >= 512 {
			return true, errors.New("invalid advisor stream block")
		}
		block := &advisorBlock{
			data: event.ContentBlock, index: -1, kind: stringField(event.ContentBlock, "type"),
			name: stringField(event.ContentBlock, "name"), id: stringField(event.ContentBlock, "id"),
		}
		r.blocks = append(r.blocks, block)
		r.byIndex[event.Index] = block
		if block.kind != "tool_use" {
			index, err := output.nextBlock(block.data)
			block.index = index
			return false, err
		}
	case "content_block_delta":
		block := r.byIndex[event.Index]
		if block == nil {
			return true, errors.New("advisor stream delta has no block")
		}
		switch stringField(event.Delta, "type") {
		case "text_delta":
			block.value.WriteString(stringField(event.Delta, "text"))
		case "thinking_delta":
			block.value.WriteString(stringField(event.Delta, "thinking"))
		case "signature_delta":
			block.signature.WriteString(stringField(event.Delta, "signature"))
		case "input_json_delta":
			block.value.WriteString(stringField(event.Delta, "partial_json"))
		}
		if block.index >= 0 {
			return false, output.event("content_block_delta", map[string]any{"type": "content_block_delta", "index": block.index, "delta": event.Delta})
		}
	case "content_block_stop":
		if block := r.byIndex[event.Index]; block != nil && block.index >= 0 {
			return false, output.stopBlock(block.index)
		}
	case "message_delta":
		if stop := stringField(event.Delta, "stop_reason"); stop != "" {
			r.stop = stop
		}
		r.updateUsage(event.Usage)
	case "message_stop":
		r.complete = r.started && r.stop != ""
		return true, nil
	case "error":
		return true, errors.New("advisor round stream failed")
	}
	return false, nil
}

func (r *advisorRound) updateUsage(raw json.RawMessage) {
	var usage map[string]json.RawMessage
	if json.Unmarshal(raw, &usage) != nil {
		return
	}
	for _, name := range []string{"input_tokens", "output_tokens", "cache_read_input_tokens", "cache_creation_input_tokens"} {
		var value int64
		if json.Unmarshal(usage[name], &value) == nil && value >= 0 {
			r.usage[name] = max(r.usage[name], value)
		}
	}
}

func stringField(fields map[string]any, name string) string {
	value, _ := fields[name].(string)
	return value
}

func (b *advisorBlock) fullBlock() map[string]any {
	switch b.kind {
	case "text", "thinking":
		b.data[b.kind] = stringField(b.data, b.kind) + b.value.String()
		if b.signature.Len() > 0 {
			b.data["signature"] = b.signature.String()
		}
	case "tool_use":
		if b.value.Len() > 0 {
			raw := json.RawMessage(b.value.String())
			if json.Valid(raw) {
				b.data["input"] = raw
			}
		}
	}
	return b.data
}

func (t *advisorTurn) finishRound(round *advisorRound, output *advisorOutput, consult func(json.RawMessage, []map[string]any) advisorReply) (advised, externalTool bool, err error) {
	assistant := make([]map[string]any, 0, len(round.blocks))
	var results []map[string]any
	for _, block := range round.blocks {
		full := block.fullBlock()
		assistant = append(assistant, full)
		switch {
		case block.kind != "tool_use":
			output.content = append(output.content, full)
		case block.name != advisorToolName:
			externalTool = true
			if err := output.appendClientTool(full); err != nil {
				return false, false, err
			}
		default:
			advised = true
			if advisorWithoutArguments(t.contextMode) {
				full["input"] = map[string]any{}
			}
			result, err := t.runAdvisorTool(output, block, assistant[:len(assistant)-1], consult)
			if err != nil {
				return false, false, err
			}
			results = append(results, result)
		}
	}
	if advised && !externalTool {
		t.messages = append(t.messages,
			advisorMessage{Role: "assistant", Content: mustAdvisorJSON(assistant)},
			advisorMessage{Role: "user", Content: mustAdvisorJSON(results)},
		)
		if t.uses >= t.maxUses {
			t.tools = slicesWithoutAdvisor(t.tools)
		}
		t.clearAdvisorChoice()
	}
	return advised, externalTool, nil
}

func slicesWithoutAdvisor(tools []json.RawMessage) []json.RawMessage {
	kept := tools[:0]
	for _, tool := range tools {
		var fields struct{ Name string }
		if json.Unmarshal(tool, &fields) == nil && fields.Name != advisorToolName {
			kept = append(kept, tool)
		}
	}
	return kept
}

func (t *advisorTurn) runAdvisorTool(output *advisorOutput, block *advisorBlock, before []map[string]any, consult func(json.RawMessage, []map[string]any) advisorReply) (map[string]any, error) {
	id := "srvtoolu_" + rand.Text()
	call := map[string]any{"type": "server_tool_use", "id": id, "name": advisorToolName, "input": map[string]any{}}
	if err := output.appendBlock(call); err != nil {
		return nil, err
	}
	reply := advisorReply{code: "max_uses_exceeded"}
	if t.uses < t.maxUses {
		t.uses++
		var input json.RawMessage
		if !advisorWithoutArguments(t.contextMode) {
			input = mustAdvisorJSON(block.data["input"])
			if block.value.Len() > 0 {
				input = json.RawMessage(block.value.String())
			}
		}
		reply = consult(input, before)
	}
	content := map[string]any{"type": "advisor_result", "text": reply.text}
	if reply.stopReason != "" {
		content["stop_reason"] = reply.stopReason
	}
	result := map[string]any{"type": "tool_result", "tool_use_id": block.id, "content": advisorGuidance(reply.text, reply.stopReason)}
	if reply.text == "" && reply.stopReason == "max_tokens" {
		result["is_error"] = true
	}
	if reply.code != "" {
		content = map[string]any{"type": "advisor_tool_result_error", "error_code": reply.code}
		result["is_error"] = true
		message := "Advisor unavailable (" + reply.code + ")."
		if reply.detail != "" {
			message += " " + reply.detail
		}
		result["content"] = message + " Continue without advice."
	}
	wire := map[string]any{"type": "advisor_tool_result", "tool_use_id": id, "content": content}
	return result, output.appendBlock(wire)
}

func (o *advisorOutput) appendClientTool(block map[string]any) error {
	o.content = append(o.content, block)
	start := map[string]any{"type": "tool_use", "id": block["id"], "name": block["name"], "input": map[string]any{}}
	index, err := o.nextBlock(start)
	if err != nil {
		return err
	}
	if input := block["input"]; input != nil {
		err = o.event("content_block_delta", map[string]any{
			"type": "content_block_delta", "index": index,
			"delta": map[string]any{"type": "input_json_delta", "partial_json": string(mustAdvisorJSON(input))},
		})
		if err != nil {
			return err
		}
	}
	return o.stopBlock(index)
}

func pipeResponse(req *http.Request, handle http.HandlerFunc) (*http.Response, error) {
	if req == nil || req.Context().Err() != nil {
		return nil, errors.New("gateway request canceled")
	}
	reader, writer := io.Pipe()
	ready := make(chan *http.Response, 1)
	stop := contextClose(req, reader)
	go func() {
		w := &offloadWriter{header: make(http.Header), pipe: writer, ready: ready}
		defer func() {
			if recover() != nil {
				_ = writer.CloseWithError(errors.New("gateway handler failed"))
				select {
				case ready <- nil:
				default:
				}
			} else {
				w.commit(http.StatusOK)
				_ = writer.Close()
			}
		}()
		handle(w, req)
	}()
	select {
	case resp := <-ready:
		if resp == nil {
			stop()
			_ = reader.Close()
			return nil, errors.New("gateway handler failed")
		}
		resp.Body = &offloadBody{ReadCloser: reader, stop: stop}
		return resp, nil
	case <-req.Context().Done():
		stop()
		_ = reader.CloseWithError(req.Context().Err())
		return nil, req.Context().Err()
	}
}

func contextClose(req *http.Request, reader *io.PipeReader) func() bool {
	return context.AfterFunc(req.Context(), func() { _ = reader.CloseWithError(req.Context().Err()) })
}

type offloadBody struct {
	io.ReadCloser
	stop func() bool
}

func (b *offloadBody) Close() error { b.stop(); return b.ReadCloser.Close() }

type offloadWriter struct {
	header    http.Header
	pipe      *io.PipeWriter
	ready     chan<- *http.Response
	committed bool
}

func (w *offloadWriter) Header() http.Header { return w.header }
func (w *offloadWriter) commit(status int) {
	if w.committed {
		return
	}
	w.committed = true
	w.ready <- &http.Response{StatusCode: status, Header: w.header.Clone()}
}
func (w *offloadWriter) WriteHeader(status int)      { w.commit(status) }
func (w *offloadWriter) Write(b []byte) (int, error) { w.commit(http.StatusOK); return w.pipe.Write(b) }
func (w *offloadWriter) Flush()                      { w.commit(http.StatusOK) }

func writeJSONError(w http.ResponseWriter, status int, code, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": code, "message": msg}})
}
