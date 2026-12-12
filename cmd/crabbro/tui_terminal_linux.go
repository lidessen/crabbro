package main

import "golang.org/x/sys/unix"

const (
	tuiGetTermios = unix.TCGETS
	tuiSetTermios = unix.TCSETS
)
