package main

import "golang.org/x/sys/unix"

const (
	tuiGetTermios = unix.TIOCGETA
	tuiSetTermios = unix.TIOCSETA
)
