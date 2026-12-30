package executor

import (
	"fmt"
	"math"
	"net/http"
	"testing"
	"time"
)

func TestResponsesCustomToolCallDeltaDrivesTTFTAndSpeed(t *testing.T) {
	up := newTestUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		f := w.(http.Flusher)
		fmt.Fprint(w, "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_1\",\"model\":\"gpt\"}}\n\n")
		f.Flush()
		time.Sleep(120 * time.Millisecond)
		fmt.Fprint(w, "event: response.output_item.added\ndata: {\"type\":\"response.output_item.added\",\"output_index\":0,\"item\":{\"id\":\"ctc_1\",\"type\":\"custom_tool_call\",\"call_id\":\"call_1\",\"name\":\"apply_patch\"}}\n\n")
		f.Flush()
		time.Sleep(300 * time.Millisecond)
		fmt.Fprint(w, "event: response.custom_tool_call_input.delta\ndata: {\"type\":\"response.custom_tool_call_input.delta\",\"item_id\":\"ctc_1\",\"delta\":\"*** Begin Patch\"}\n\n")
		f.Flush()
		fmt.Fprint(w, "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_1\",\"status\":\"completed\",\"output\":[],\"usage\":{\"input_tokens\":10,\"output_tokens\":40}}}\n\n")
	})
	exec, snap := newResponsesExecutorFixture(t, up)
	st := openTestLedger(t)
	exec.Ledger = st
	start := time.Now().Add(-time.Second)
	rec := serveResponses(t, exec, snap, `{"model":"coding-main","stream":true,"input":"hi"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	got, err := st.Aggregate("test", start, time.Now().Add(time.Second), "")
	if err != nil {
		t.Fatal(err)
	}
	if got.Totals.OutputTokens != 40 || got.Totals.GenTokens != 40 || got.Totals.GenMs < 250 || got.Totals.AvgTokensPerSec <= 0 {
		t.Fatalf("totals = %+v", got.Totals)
	}
	// The custom tool item start ends TTFT; the 300ms input stream is generation.
	if got.Totals.AvgTTFTMs < 90 || got.Totals.AvgTTFTMs > 280 {
		t.Fatalf("TTFT = %.0fms, want ~120ms", got.Totals.AvgTTFTMs)
	}
	wantRate := 40000 / float64(got.Totals.GenMs)
	if math.Abs(got.Totals.AvgTokensPerSec-wantRate) > 1e-6 {
		t.Fatalf("speed = %v, want %v", got.Totals.AvgTokensPerSec, wantRate)
	}
}

func TestHiddenVsStreamedReasoningSpeedEndToEnd(t *testing.T) {
	usage := `{"input_tokens":10,"output_tokens":100,"output_tokens_details":{"reasoning_tokens":60}}`
	cases := []struct {
		name           string
		firstDelta     string
		firstDelay     time.Duration
		wantReasoning  bool
		wantGenTokens  int64
		wantTTFTBefore time.Duration
	}{
		{
			name:           "hidden reasoning",
			firstDelta:     "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"ok\"}\n\n",
			firstDelay:     300 * time.Millisecond,
			wantReasoning:  false,
			wantGenTokens:  40,
			wantTTFTBefore: 0, // checked below as >= 250ms
		},
		{
			name:           "streamed reasoning",
			firstDelta:     "event: response.reasoning_summary_text.delta\ndata: {\"type\":\"response.reasoning_summary_text.delta\",\"delta\":\"plan\"}\n\n",
			firstDelay:     60 * time.Millisecond,
			wantReasoning:  true,
			wantGenTokens:  100,
			wantTTFTBefore: 250 * time.Millisecond,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			up := newTestUpstream(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				f := w.(http.Flusher)
				fmt.Fprint(w, "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_1\",\"model\":\"gpt\"}}\n\n")
				f.Flush()
				time.Sleep(tc.firstDelay)
				fmt.Fprint(w, tc.firstDelta)
				f.Flush()
				if tc.wantReasoning {
					time.Sleep(300 * time.Millisecond)
					fmt.Fprint(w, "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"ok\"}\n\n")
					f.Flush()
				}
				time.Sleep(300 * time.Millisecond)
				fmt.Fprint(w, "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_1\",\"status\":\"completed\",\"output\":[],\"usage\":"+usage+"}}\n\n")
			})
			exec, snap := newResponsesExecutorFixture(t, up)
			st := openTestLedger(t)
			exec.Ledger = st
			start := time.Now().Add(-time.Second)
			rec := serveResponses(t, exec, snap, `{"model":"coding-main","stream":true,"input":"hi"}`)
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
			}
			got, err := st.Aggregate("test", start, time.Now().Add(time.Second), "")
			if err != nil {
				t.Fatal(err)
			}
			if got.Totals.GenTokens != tc.wantGenTokens || got.Totals.GenMs < 250 {
				t.Fatalf("totals = %+v, want genTokens=%d", got.Totals, tc.wantGenTokens)
			}
			if tc.wantTTFTBefore > 0 && got.Totals.AvgTTFTMs >= float64(tc.wantTTFTBefore.Milliseconds()) {
				t.Fatalf("TTFT = %.0fms, want < %v", got.Totals.AvgTTFTMs, tc.wantTTFTBefore)
			}
			if tc.wantTTFTBefore == 0 && got.Totals.AvgTTFTMs < 250 {
				t.Fatalf("hidden TTFT = %.0fms, want >= 250ms", got.Totals.AvgTTFTMs)
			}
			// Health and ledger use the same numerator and filters.
			health := exec.health().ModelSnapshot("plan-0", "claude-0", time.Now())
			if math.Abs(health.OutputTokPerSecEWMA-got.Totals.AvgTokensPerSec) > 0.002*got.Totals.AvgTokensPerSec {
				t.Fatalf("health speed = %v, ledger = %v", health.OutputTokPerSecEWMA, got.Totals.AvgTokensPerSec)
			}
			attempts, err := st.RecentAttempts(t.Context(), start, time.Now().Add(time.Second), 10)
			if err != nil || len(attempts) != 1 || attempts[0].ReasoningStreamed != tc.wantReasoning || attempts[0].ReasoningTokens != 60 {
				t.Fatalf("attempts = %+v, err = %v", attempts, err)
			}
		})
	}
}
