package main

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cucumber/godog"
)

// Scenarios for the bounded wait on a killed child (features/kill_timeout.feature).

type killWorld struct {
	timeout   time.Duration
	neverExit bool
	killed    atomic.Bool
	done      chan error
	result    chan waitResult
	started   time.Time
}

type waitResult struct {
	err       error
	abandoned bool
	took      time.Duration
}

type killKey struct{}

func kworld(ctx context.Context) *killWorld { return ctx.Value(killKey{}).(*killWorld) }

func TestKillTimeoutScenarios(t *testing.T) {
	suite := godog.TestSuite{
		ScenarioInitializer: func(sc *godog.ScenarioContext) {
			sc.Before(func(ctx context.Context, _ *godog.Scenario) (context.Context, error) {
				return context.WithValue(ctx, killKey{}, &killWorld{done: make(chan error, 1), result: make(chan waitResult, 1)}), nil
			})
			sc.Step(`^I have a (\d+)s timeout for the test$`, func(ctx context.Context, n int) {
				kworld(ctx).timeout = time.Duration(n) * time.Second
			})
			sc.Step(`^a child that (exits at once|never exits)$`, aChildThat)
			sc.Step(`^the child is killed$`, theChildIsKilled)
			sc.Step(`^the test did not time out$`, theTestDidNotTimeOut)
			sc.Step(`^the child is reported as (exited normally|abandoned)$`, theChildIsReportedAs)
			sc.Step(`^the helper's timeout for a killed child is that timeout$`, helperTimeoutIsThat)
		},
		Options: &godog.Options{
			Format:      "pretty",
			Paths:       []string{"features"},
			TestingT:    t,
			Concurrency: 4,
			Strict:      true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("scenarios failed")
	}
}

func aChildThat(ctx context.Context, what string) {
	w := kworld(ctx)
	w.neverExit = what == "never exits"
	w.started = time.Now()
	go func() {
		d, k := w.done, func() bool { return w.killed.Load() }
		err, abandoned := boundedWait(d, k, w.timeout, 20*time.Millisecond)
		w.result <- waitResult{err, abandoned, time.Since(w.started)}
	}()
}

func theChildIsKilled(ctx context.Context) {
	w := kworld(ctx)
	w.killed.Store(true)
	if !w.neverExit {
		w.done <- nil // a normal child is gone as soon as it is killed
	}
}

// theTestDidNotTimeOut: the wait ends within the timeout plus a margin, so a
// child that never exits cannot keep the test running until its own deadline.
func theTestDidNotTimeOut(ctx context.Context) error {
	w := kworld(ctx)
	limit := w.timeout + 2*time.Second
	select {
	case r := <-w.result:
		if r.took > limit {
			return fmt.Errorf("the wait took %v, more than %v", r.took, limit)
		}
		w.result <- r
		return nil
	case <-time.After(limit):
		return fmt.Errorf("still waiting after %v: the test would have timed out", limit)
	}
}

func theChildIsReportedAs(ctx context.Context, report string) error {
	r := <-kworld(ctx).result
	if got := r.abandoned; got != (report == "abandoned") {
		return fmt.Errorf("abandoned = %v, want %q", got, report)
	}
	return nil
}

func helperTimeoutIsThat(ctx context.Context) error {
	if got := kworld(ctx).timeout; got != killedExitGrace {
		return fmt.Errorf("the helper waits %v for a killed child, want %v", killedExitGrace, got)
	}
	return nil
}
