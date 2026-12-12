//go:build !darwin && !linux

package main

import (
	"context"
	"io"
	"os"
	"time"
)

func tuiIsTerminal(any) bool { return false }

func tuiRawMode(*os.File) (func() error, error) { return nil, errTUIUnavailable }

func tuiReadByte(context.Context, *os.File, time.Duration) (byte, error) {
	return 0, errTUIUnavailable
}

func tuiSize(io.Writer) (int, int) { return 0, 0 }
