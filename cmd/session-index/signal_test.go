package main

import (
	"context"
	"testing"
)

func TestInterrupted(t *testing.T) {
	live := context.Background()
	if got := interrupted(live, 0); got != 0 {
		t.Fatalf("live context: code %d, want 0", got)
	}
	if got := interrupted(live, 1); got != 1 {
		t.Fatalf("live context keeps a failure code: got %d", got)
	}
	done, cancel := context.WithCancel(context.Background())
	cancel()
	for _, code := range []int{0, 1} {
		if got := interrupted(done, code); got != exitInterrupted {
			t.Fatalf("cancelled context with code %d: got %d, want %d", code, got, exitInterrupted)
		}
	}
	if exitInterrupted != 130 {
		t.Fatalf("exitInterrupted = %d", exitInterrupted)
	}
}
