package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/lidessen/crabbro/pkg/client"
)

// cmdListen prints the daemon's live event stream as JSON. It reconnects
// until interrupted, resuming from the last event id it printed.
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
	for event := range events {
		data, err := json.Marshal(event)
		if err != nil {
			continue
		}
		fmt.Fprintln(cmdStdout(), string(data))
	}
	return nil
}
