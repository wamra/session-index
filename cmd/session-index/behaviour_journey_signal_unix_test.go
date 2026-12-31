//go:build !windows

package main

import (
	"os"
	"syscall"
)

// signalNamed is the signal a scenario names.
func signalNamed(name string) os.Signal {
	if name == "SIGTERM" {
		return syscall.SIGTERM
	}
	return os.Interrupt
}
