package client

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/lidessen/crabbro/pkg/api"
)

// EventFilter selects which events Subscribe delivers.
// An empty Types list delivers every event. Filtering is also applied by the
// daemon when Types is set, and again here so a resumed stream cannot leak
// other types.
type EventFilter struct {
	Types []api.EventType
}

// Subscribe streams GET /v1/events until ctx is cancelled.
//
// The first connection is live-only. If an established stream ends cleanly
// (EOF), the client reconnects with ?after= set to the last event ID it
// observed, so the daemon replays anything still in its ring. A rejected
// request (any non-2xx control API response, including 400 and 401), an
// initial connection failure, or a transport/stream read error terminates the
// subscription and is reported on the returned error channel. The error
// channel receives at most one terminal error; context cancellation ends the
// subscription without an error. Both channels are closed when the stream
// terminates.
//
// Start Subscribe, then take snapshots. Apply an event only when its request
// id or activity id is newer than the snapshot, so a step that arrived during
// the snapshot is not added twice.
func (c *Client) Subscribe(ctx context.Context, filter EventFilter) (<-chan api.Event, <-chan error, error) {
	if ctx == nil {
		return nil, nil, errors.New("nil context")
	}
	out := make(chan api.Event, 64)
	errs := make(chan error, 1)
	go func() {
		err := c.subscribeLoop(ctx, filter, out)
		close(out)
		if err != nil && ctx.Err() == nil {
			errs <- err
		}
		close(errs)
	}()
	return out, errs, nil
}

func (c *Client) subscribeLoop(ctx context.Context, filter EventFilter, out chan<- api.Event) error {
	after := int64(-1)
	backoff := 50 * time.Millisecond
	for {
		if ctx.Err() != nil {
			return nil
		}
		established, err := c.streamOnce(ctx, after, filter, out, &after)
		if ctx.Err() != nil {
			return nil
		}
		if err == nil {
			return nil
		}
		// Only a clean EOF on an established stream is resumable. Rejections,
		// initial connection failures, and transport/stream errors propagate.
		if !established || !errors.Is(err, io.EOF) {
			return err
		}
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil
		case <-timer.C:
		}
		if backoff < 2*time.Second {
			backoff *= 2
		}
	}
}

// streamOnce opens one SSE connection. established reports whether a 2xx
// response was received; only in that case is a clean io.EOF resumable.
func (c *Client) streamOnce(ctx context.Context, after int64, filter EventFilter, out chan<- api.Event, last *int64) (bool, error) {
	resp, err := c.do(ctx, http.MethodGet, eventsPath(after, filter), nil, 0, true)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return false, decode(resp, nil)
	}
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	var id int64
	var data []byte
	flush := func() error {
		if len(data) == 0 {
			id = 0
			return nil
		}
		var ev api.Event
		if err := json.Unmarshal(data, &ev); err == nil {
			if ev.ID == 0 {
				ev.ID = id
			}
			if ev.ID > 0 {
				*last = ev.ID
			}
			if acceptEvent(filter, ev) {
				select {
				case <-ctx.Done():
					return ctx.Err()
				case out <- ev:
				}
			}
		}
		data = nil
		id = 0
		return nil
	}
	for sc.Scan() {
		line := sc.Text()
		if line == "" {
			if err := flush(); err != nil {
				return true, err
			}
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		if strings.HasPrefix(line, "id:") {
			n, err := strconv.ParseInt(strings.TrimSpace(strings.TrimPrefix(line, "id:")), 10, 64)
			if err == nil {
				id = n
			}
			continue
		}
		if strings.HasPrefix(line, "data:") {
			payload := strings.TrimPrefix(line, "data:")
			payload = strings.TrimPrefix(payload, " ")
			if len(data) > 0 {
				data = append(data, '\n')
			}
			data = append(data, payload...)
		}
	}
	if err := sc.Err(); err != nil {
		_ = flush()
		return true, err
	}
	if err := flush(); err != nil {
		return true, err
	}
	return true, io.EOF
}

func eventsPath(after int64, filter EventFilter) string {
	q := url.Values{}
	if after >= 0 {
		q.Set("after", strconv.FormatInt(after, 10))
	}
	for _, t := range filter.Types {
		if t != "" {
			q.Add("type", string(t))
		}
	}
	if len(q) == 0 {
		return "/v1/events"
	}
	return "/v1/events?" + q.Encode()
}

func acceptEvent(filter EventFilter, ev api.Event) bool {
	if len(filter.Types) == 0 {
		return true
	}
	for _, t := range filter.Types {
		if ev.Type == t {
			return true
		}
	}
	return false
}
