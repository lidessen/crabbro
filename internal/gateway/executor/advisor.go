package executor

import (
	"encoding/json"
	"errors"
	"io"
	"strconv"
	"time"

	"github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/gateway/router"
)

// Apply the limit after routing so each attempt uses its own provider model.
func advisorCandidateBody(cand router.Candidate, body []byte, requested int) ([]byte, error) {
	limit := requested
	if maximum := cand.ModelSpec.MaxOutputTokens; maximum > 0 && (limit == 0 || maximum < limit) {
		limit = maximum
	}
	if limit == 0 {
		if cand.EndpointProto == config.ProtocolAnthropic {
			return nil, errors.New("configure maxOutputTokens for the Anthropic advisor model or provide an explicit advisor max_tokens")
		}
		return body, nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil || fields == nil {
		return nil, errors.New("invalid advisor request body")
	}
	fields["max_tokens"] = strconv.AppendInt(nil, int64(limit), 10)
	return json.Marshal(fields)
}

type advisorIdleBody struct {
	io.ReadCloser
	timer *time.Timer
	idle  time.Duration
}

func (r *advisorIdleBody) Read(p []byte) (int, error) {
	n, err := r.ReadCloser.Read(p)
	if n > 0 {
		r.timer.Reset(r.idle)
	}
	return n, err
}
