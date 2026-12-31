package api

import (
	"encoding/json"
	"fmt"

	"github.com/lidessen/crabbro/internal/shared"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
)

// handleStatus responds to GET /v1/status.
func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, shared.ErrCodeBadRequest, "method not allowed")
		return
	}

	uptime := int64(time.Since(s.StartedAt()).Seconds())

	requestCount := int64(0)
	if s.RequestCountFn != nil {
		requestCount = s.RequestCountFn()
	}
	ruleCount := 0
	if s.RuleCountFn != nil {
		ruleCount = s.RuleCountFn()
	}

	executable, _ := os.Executable()
	resp := shared.StatusResponse{
		PID:           os.Getpid(),
		Executable:    executable,
		Version:       s.Version,
		UptimeSeconds: uptime,
		ProxyAddr:     s.ProxyAddr,
		RequestCount:  requestCount,
		RuleCount:     ruleCount,
	}

	if s.MITMHandler != nil {
		resp.MITMEnabled = s.MITMHandler.Enabled()
		resp.MITMCertInstalled = s.MITMHandler.CertInstalled()
	}
	if gw := s.currentGateway(); gw != nil {
		st := gw.Status()
		resp.GatewayEnabled = st.Enabled
		resp.GatewayAddr = st.ListenAddr
	}
	writeJSON(w, http.StatusOK, resp)
}

// handleEvents responds to GET /v1/events via Server-Sent Events.
func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, shared.ErrCodeBadRequest, "method not allowed")
		return
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, shared.ErrCodeInternal, "streaming not supported")
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	after := int64(-1)
	if raw := r.URL.Query().Get("after"); raw != "" {
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || n < 0 {
			writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "invalid after cursor")
			return
		}
		after = n
	} else if raw := strings.TrimSpace(r.Header.Get("Last-Event-ID")); raw != "" {
		if n, err := strconv.ParseInt(raw, 10, 64); err == nil && n >= 0 {
			after = n
		}
	}
	want := map[string]struct{}{}
	for _, raw := range r.URL.Query()["type"] {
		for _, part := range strings.Split(raw, ",") {
			part = strings.TrimSpace(part)
			if part != "" {
				want[part] = struct{}{}
			}
		}
	}

	sub := s.EventHub.SubscribeAfter(after)
	defer s.EventHub.Unsubscribe(sub)

	ctx := r.Context()
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.shutdownChan():
			return
		case event, ok := <-sub:
			if !ok {
				return
			}
			if len(want) > 0 {
				if _, ok := want[string(event.Type)]; !ok {
					continue
				}
			}
			data, err := json.Marshal(event)
			if err != nil {
				continue
			}
			fmt.Fprintf(w, "id: %d\ndata: %s\n\n", event.ID, data)
			flusher.Flush()
		}
	}
}

// handleRequests responds to GET /v1/requests with optional pagination.
// Query params: since (cursor), limit (int), sinceTime (ISO 8601)
func (s *Server) handleRequests(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, shared.ErrCodeBadRequest, "method not allowed")
		return
	}

	q := r.URL.Query()
	cursor := q.Get("since")
	// A duration or timestamp in --since is a time filter, not an ID cursor.
	if cursor != "" && !strings.HasPrefix(cursor, "req_") {
		if _, err := time.ParseDuration(cursor); err == nil {
			q.Set("sinceTime", cursor)
			cursor = ""
		} else if _, err := time.Parse(time.RFC3339, cursor); err == nil {
			q.Set("sinceTime", cursor)
			cursor = ""
		}
	}
	limitStr := q.Get("limit")

	limit := shared.DefaultRequestsListLimit
	if limitStr != "" {
		var err error
		limit, err = strconv.Atoi(limitStr)
		if err != nil || limit < 0 {
			writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "invalid limit parameter",
				shared.ErrorDetail{Field: "limit", Message: "must be a non-negative integer"})
			return
		}
	}

	requests := s.collectRequests()
	if cursor != "" {
		filtered := requests[:0]
		seen := false
		for _, req := range requests {
			if seen {
				filtered = append(filtered, req)
			}
			if string(req.ID) == cursor {
				seen = true
			}
		}
		requests = filtered
	}
	filtered, err := filterRequests(requests, map[string]string{
		"sinceTime": q.Get("sinceTime"),
		"method":    q.Get("method"),
		"host":      q.Get("host"),
		"path":      q.Get("path"),
		"status":    q.Get("status"),
		"query":     q.Get("query"),
		"tag":       q.Get("tag"),
		"session":   q.Get("session"),
		"type":      q.Get("type"),
		"initiator": q.Get("initiator"),
		"kind":      q.Get("kind"),
		"client":    q.Get("client"),
	})
	if err != nil {
		writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "invalid filter",
			shared.ErrorDetail{Field: "filter", Message: err.Error()})
		return
	}
	requests = filtered
	showAll := q.Get("all") == "1" || q.Get("all") == "true"
	hiddenCount := 0
	if !showAll {
		visible := requests[:0]
		for _, req := range requests {
			if req.Hidden {
				hiddenCount++
				continue
			}
			visible = append(visible, req)
		}
		requests = visible
	}
	// Only report truncation when at least one more row actually exists
	// (equivalent to fetching limit+1). An exact-limit page with no remaining
	// rows must not advertise a next cursor.
	hasMore := false
	if limit > 0 && len(requests) > limit {
		hasMore = true
		if cursor != "" {
			requests = requests[:limit]
		} else {
			requests = requests[len(requests)-limit:]
		}
	}

	// Convert to summaries.
	summaries := make([]shared.RequestSummary, 0, len(requests))
	for _, req := range requests {
		status := req.Status
		durationMs := req.DurationMs

		kind := req.Kind
		if kind == "" {
			kind = "proxy"
		}
		sum := shared.RequestSummary{
			ID:                         req.ID,
			StartedAt:                  req.StartedAt.Format(time.RFC3339Nano),
			Kind:                       kind,
			Method:                     req.Method,
			URL:                        req.URL,
			Status:                     status,
			DurationMs:                 durationMs,
			Tags:                       req.Tags,
			Hidden:                     req.Hidden,
			HiddenReason:               req.HiddenReason,
			OffloadAttempts:            req.OffloadAttempts,
			WebSocketMessages:          req.WebSocketMessages,
			WebSocketMessagesTruncated: req.WebSocketMessagesTruncated,
		}
		if req.Attribution != nil {
			sum.ResourceType = req.Attribution.ResourceType
			sum.InitiatorURL = req.Attribution.InitiatorURL
			sum.SourceID = req.Attribution.SourceID
			sum.ClientID = req.Attribution.ClientID
			sum.ClientName = req.Attribution.ClientName
			if sum.ClientName == "" {
				sum.ClientName = req.Attribution.App
			}
			sum.ClientVersion = req.Attribution.ClientVersion
		}
		if req.Gateway != nil {
			sum.GatewayPlan = req.Gateway.ChosenPlan
			sum.GatewayModel = req.Gateway.ChosenModel
			sum.GatewayRoute = req.Gateway.RouteID
		}
		summaries = append(summaries, sum)
	}

	// Calculate next cursor only when rows remain beyond this page.
	var nextCursor string
	if hasMore && len(requests) > 0 {
		lastReq := requests[len(requests)-1]
		nextCursor = string(lastReq.ID)
	}

	var nextCursorValue *string
	if nextCursor != "" {
		nextCursorValue = &nextCursor
	}
	resp := shared.ListRequestsResponse{
		Requests:        summaries,
		NextCursor:      nextCursor,
		NextCursorValue: nextCursorValue,
		Truncated:       nextCursor != "",
		HiddenCount:     hiddenCount,
		ScopeActive:     s.scopeActive(),
	}
	writeJSON(w, http.StatusOK, resp)
}

// handleRequestDetail responds to GET /v1/requests/:id with detailed request info.
// Query param: include (comma-separated: headers, body, rule-trace)
func (s *Server) handleRequestDetail(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, shared.ErrCodeBadRequest, "method not allowed")
		return
	}

	// Extract ID from path: /v1/requests/:id
	idStr := strings.TrimPrefix(r.URL.Path, "/v1/requests/")
	if idStr == "" {
		writeError(w, http.StatusBadRequest, shared.ErrCodeBadRequest, "request ID is required")
		return
	}

	req := s.lookupRequest(shared.RequestID(idStr))
	if req == nil {
		writeError(w, http.StatusNotFound, shared.ErrCodeNotFound, "request not found",
			shared.ErrorDetail{Field: "id", Message: fmt.Sprintf("no request with ID %s", idStr)})
		return
	}

	include := parseIncludeParam(r.URL.Query().Get("include"))

	resp := shared.RequestDetailResponse{
		Request: *req,
	}

	if include["body"] {
		rb, sb := s.bodiesFor(req)
		if len(rb) > 0 {
			bodyStr := string(rb)
			resp.Body = &bodyStr
		}
		if len(sb) > 0 {
			s.setResponseBodyPreview(&resp, sb)
		}
	}

	// Include headers if requested.
	if include["headers"] {
		headers := shared.Headers{}
		for k, v := range req.RequestHeaders {
			headers[k] = v
		}
		for k, v := range req.ResponseHeaders {
			responseKey := "response:" + k
			headers[responseKey] = v
		}
		resp.Headers = &headers
	}

	writeJSON(w, http.StatusOK, resp)
}

// parseIncludeParam parses the ?include= query parameter into a set of flags.
func parseIncludeParam(val string) map[string]bool {
	result := map[string]bool{
		"headers":    false,
		"body":       false,
		"rule-trace": false,
	}
	if val == "" {
		return result
	}
	for _, part := range strings.Split(val, ",") {
		part = strings.TrimSpace(part)
		switch part {
		case "headers", "body", "rule-trace":
			result[part] = true
		}
	}
	return result
}
