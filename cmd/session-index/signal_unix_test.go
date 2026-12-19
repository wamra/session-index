//go:build !windows

package main

import (
	"syscall"
	"testing"
	"time"
)

// A SIGTERM and a SIGINT to the process cancel the context the long-running
// commands work from (and do not kill the test binary).
func TestSignalContextCancelsOnSignals(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGINT} {
		ctx, stop := signalContext()
		if ctx.Err() != nil {
			t.Fatal("context cancelled before any signal")
		}
		if err := syscall.Kill(syscall.Getpid(), sig); err != nil {
			t.Fatal(err)
		}
		select {
		case <-ctx.Done():
		case <-time.After(5 * time.Second):
			t.Fatalf("%v did not cancel the context", sig)
		}
		if got := interrupted(ctx, 0); got != 130 {
			t.Fatalf("%v: exit code %d, want 130", sig, got)
		}
		stop()
	}
}
