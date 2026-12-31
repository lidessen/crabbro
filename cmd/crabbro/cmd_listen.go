package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/lidessen/crabbro/internal/scrub"
	"github.com/lidessen/crabbro/pkg/api"
	"github.com/lidessen/crabbro/pkg/client"
)

// cmdListen prints the daemon's live event stream as NDJSON. Every record has
// a stable top-level type: "event" for domain events, "result" for a normal
// stream end, and "error" for failures/interruption (written by Main).
func cmdListen(cfg *clientConfig, args []string) error {
	fs := flag.NewFlagSet("listen", flag.ContinueOnError)
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return usageErrorf("usage.invalid_arguments", "usage: crabbro listen")
	}

	ctx := commandContext()
	if currentRun() == nil {
		var stop func()
		ctx, stop = signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
	}
	c, err := cfg.apiClient()
	if err != nil {
		return err
	}
	events, err := c.Subscribe(ctx, client.EventFilter{})
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return fmt.Errorf("failed to connect to daemon: %w", err)
	}
	count := 0
	for event := range events {
		record := ndjsonEventRecord(event)
		data, err := json.Marshal(record)
		if err != nil {
			continue
		}
		fmt.Fprintln(cmdStdout(), string(data))
		count++
	}
	if ctx.Err() != nil {
		// Main writes the single terminal error record for signal interruption.
		return nil
	}
	return writeNDJSONResult(cmdStdout(), map[string]any{"events": count})
}

func ndjsonEventRecord(event api.Event) map[string]any {
	record := map[string]any{
		"type":       "event",
		"ok":         true,
		"id":         event.ID,
		"event_type": string(event.Type),
		"requestId":  event.RequestID,
		"timestamp":  event.Timestamp,
	}
	if event.Payload != nil {
		record["payload"] = scrub.RedactAny(scrub.ScrubAny(event.Payload))
	}
	return record
}

func writeNDJSONResult(w interface{ Write([]byte) (int, error) }, data any) error {
	_, err := fmt.Fprintln(w, mustJSONLine(map[string]any{"type": "result", "ok": true, "data": data}))
	return err
}

func mustJSONLine(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return `{"type":"result","ok":true,"data":{}}`
	}
	return string(b)
}
