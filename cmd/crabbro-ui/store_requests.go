package main

import (
	"context"
	"encoding/json"
	"time"

	"github.com/lidessen/crabbro/pkg/api"
	"github.com/lidessen/crabbro/pkg/client"
)

func kindForIndex(idx int) string {
	switch idx {
	case 1:
		return "proxy"
	case 2:
		return "gateway"
	default:
		return ""
	}
}

// nudge asks the sync goroutine for a new snapshot, folding repeats.
func (a *app) nudge(query string) {
	select {
	case a.refresh <- refreshMsg{query: query}:
	default:
	}
}

// nudgeLater asks for a snapshot after a short debounce, so a burst of
// events costs one refetch.
func (a *app) nudgeLater() {
	a.mu.Lock()
	if a.refreshPending {
		a.mu.Unlock()
		return
	}
	a.refreshPending = true
	a.mu.Unlock()
	time.AfterFunc(listRefreshDebounce, func() {
		a.mu.Lock()
		a.refreshPending = false
		a.mu.Unlock()
		a.nudge(currentQuery(a))
	})
}

// currentQuery reads the search box's text for a debounced refetch. The
// view thread owns the field; this runs on a timer, so it takes the lock.
func currentQuery(a *app) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.mirrorSearch
}

// showHiddenNow is the hidden-rows switch of the requests toolbar.
func (a *app) showHiddenNow() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.mirrorHidden
}

// traceRequests is the exchanges the trace joins its capture steps to. It
// is the unfiltered list: the table's search and its hidden switch narrow
// what the table shows, not what the trace can describe. When the table's
// own fetch already is that list, it is reused.
func (a *app) traceRequests(ctx context.Context, query string, table api.ListRequestsResponse, tableErr error, list client.RequestQuery) ([]api.RequestSummary, error) {
	if tableErr == nil && query == "" && list.All && list.Kind == "" {
		return table.Requests, nil
	}
	return a.listTraceRequests(ctx)
}

func (a *app) listTraceRequests(ctx context.Context) ([]api.RequestSummary, error) {
	all, err := a.c.ListRequests(ctx, client.RequestQuery{Limit: requestListLimit, All: true})
	return all.Requests, err
}

// scopeIfNeeded fetches the scope when something can show it: the daemon
// page, or a session to classify. GET /v1/scope starts an implicit session
// when none is recording, so a passive window does not ask for it.
func (a *app) scopeIfNeeded(ctx context.Context, page string, sess *api.Session) (api.ScopeState, bool, error) {
	if page == pageDaemon || sess != nil {
		sc, err := a.c.Scope(ctx)
		return sc, err == nil, err
	}
	return api.ScopeState{}, false, nil
}

// refreshDetail fetches the selected request's detail when it is stale.
func (a *app) refreshDetail(ctx context.Context) error {
	a.mu.Lock()
	id := a.st.detailID
	a.mu.Unlock()
	if id == "" {
		return nil
	}
	d, err := a.c.GetRequest(ctx, id, client.Include{Headers: true, Body: true, RuleTrace: true})
	a.mu.Lock()
	if id == a.st.detailID {
		if err != nil {
			a.st.detail, a.st.detailErr = nil, err.Error()
		} else {
			a.st.detail, a.st.detailErr = &d, ""
		}
	}
	a.mu.Unlock()
	a.invalidate()
	return err
}

// currentDetailID is the request the detail pane shows, "" for none.
func (a *app) currentDetailID() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.st.detailID
}

// recordingNow says an explicit recording session is open. The daemon names
// the implicit session a scope command started "scope", which is how it
// keeps that apart from a recording window.
func (a *app) recordingNow() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	s := a.st.session
	return s != nil && s.Recording && s.Name != "scope"
}

// selectRequest makes id the detail's request, fetching what it shows.
func (a *app) selectRequest(id string) {
	a.mu.Lock()
	a.st.detailID = id
	a.st.detail = nil
	a.st.detailErr = ""
	a.mu.Unlock()
	if id == "" {
		a.invalidate()
		return
	}
	go func() {
		d, err := a.c.GetRequest(a.ctx, id, client.Include{Headers: true, Body: true, RuleTrace: true})
		a.mu.Lock()
		if string(a.st.detailID) == id {
			if err != nil {
				a.st.detail, a.st.detailErr = nil, err.Error()
			} else {
				a.st.detail, a.st.detailErr = &d, ""
			}
		}
		a.mu.Unlock()
		a.invalidate()
	}()
}

// The actions below run their client call on a goroutine and report back
// through the queue, so a slow daemon never blocks a frame.

func (a *app) actStartRecording() {
	a.setBusy("starting recording")
	go func() {
		name := a.sessionNameLocked()
		if name == "" {
			// An unnamed session would head the trace as just "Trace".
			name = "Recording " + time.Now().Format("15:04")
		}
		_, err := a.c.StartRecording(a.ctx, name)
		a.post(func() {
			a.setBusy("")
			if err != nil {
				a.note("record start: %v", err)
			}
			a.nudge("")
		})
	}()
}

func (a *app) actStopRecording() {
	a.setBusy("stopping recording")
	go func() {
		_, err := a.c.StopRecording(a.ctx, "")
		a.post(func() {
			a.setBusy("")
			if err != nil {
				a.note("record stop: %v", err)
			}
			a.nudge("")
		})
	}()
}

func (a *app) actReplay(id string) {
	a.setBusy("replaying " + id)
	go func() {
		res, err := a.c.Replay(a.ctx, api.VerifyRequest{RequestID: id})
		a.post(func() {
			a.setBusy("")
			if replayingID == id {
				replayingID = ""
			}
			switch {
			case err != nil:
				a.note("replay: %v", err)
			case res.OK:
				a.note("replay %s: ok (status %d)", id, res.Status)
			default:
				msg := "replay failed"
				if len(res.Errors) > 0 {
					msg = res.Errors[0]
				}
				a.note("replay %s: %s", id, msg)
			}
			a.nudge("")
		})
	}()
}

func (a *app) actScopeReset() {
	a.setBusy("resetting scope")
	go func() {
		_, err := a.c.ScopeReset(a.ctx)
		a.post(func() {
			a.setBusy("")
			if err != nil {
				a.note("scope reset: %v", err)
			}
			a.nudge("")
		})
	}()
}

func (a *app) sessionNameLocked() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.sessionName
}

// ---------------------------------------------------------------------------
// helpers

func payloadJSON(payload any, out any) bool {
	if payload == nil {
		return false
	}
	b, err := json.Marshal(payload)
	if err != nil {
		return false
	}
	return json.Unmarshal(b, out) == nil
}

func hasActivity(items []api.Activity, id string) bool {
	for _, it := range items {
		if it.ID == id {
			return true
		}
	}
	return false
}

// reverseRequests returns the list newest first.
func reverseRequests(in []api.RequestSummary) []api.RequestSummary {
	if len(in) == 0 {
		return nil
	}
	out := make([]api.RequestSummary, len(in))
	for i, r := range in {
		out[len(in)-1-i] = r
	}
	return out
}

// reverseActivity returns the trajectory newest first.
func reverseActivity(in []api.Activity) []api.Activity {
	if len(in) == 0 {
		return nil
	}
	out := make([]api.Activity, len(in))
	for i, r := range in {
		out[len(in)-1-i] = r
	}
	return out
}
