package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"
)

// exitInterrupted is the exit code of a run that stopped on SIGINT or SIGTERM
// (128 plus the signal number of SIGINT, as shells report it).
const exitInterrupted = 130

// signalContext returns a context that is cancelled by SIGINT or SIGTERM.
// The long-running commands (embed, summarize, sweep, backfill) derive their
// work from it: the batch or item in flight is abandoned or finished by the
// code that already handles a cancelled context, deferred locks are released
// and the command exits with exitInterrupted. stop restores the default
// signal behaviour.
func signalContext() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
}

// interrupted is code, or exitInterrupted when sig was cancelled by a signal.
func interrupted(sig context.Context, code int) int {
	if sig.Err() != nil {
		return exitInterrupted
	}
	return code
}
