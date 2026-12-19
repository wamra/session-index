// Package catchup holds the pieces of the idle catch-up job that do not touch
// the archive: the idle gate (battery, load, user activity), the readers of
// those signals per platform, and the run record files.
package catchup

import (
	"context"
	"fmt"
	"sync"
	"time"
)

// Signals reads the machine's state. A nil function, or one that reports
// ok=false, means the signal cannot be read; that check then passes, so an
// unreadable signal never blocks the job.
type Signals struct {
	// Battery reports whether the machine runs on battery power.
	Battery func() (onBattery bool, ok bool)
	// Load is the 1-minute load average divided by the CPU count.
	Load func() (perCPU float64, ok bool)
	// IdleFor is how long the user has not touched keyboard or mouse.
	IdleFor func() (d time.Duration, ok bool)
}

// Limits are the gate's thresholds.
type Limits struct {
	MaxLoad float64       // 1-minute load per CPU above this refuses
	MinIdle time.Duration // user input newer than this counts as active
}

// Decision is the gate's answer.
type Decision struct {
	Run    bool
	Reason string // why it refused ("" when open)
}

func (s Signals) activity(l Limits) Decision {
	if s.Battery != nil {
		if b, ok := s.Battery(); ok && b {
			return Decision{Reason: "on battery power"}
		}
	}
	if s.IdleFor != nil {
		if d, ok := s.IdleFor(); ok && d < l.MinIdle {
			return Decision{Reason: fmt.Sprintf("user active (idle %s, needs %s)", d.Round(time.Second), l.MinIdle)}
		}
	}
	return Decision{Run: true}
}

// Check is the start gate: battery, then load, then user activity.
func (s Signals) Check(l Limits) Decision {
	if s.Battery != nil {
		if b, ok := s.Battery(); ok && b {
			return Decision{Reason: "on battery power"}
		}
	}
	if s.Load != nil {
		if v, ok := s.Load(); ok && v > l.MaxLoad {
			return Decision{Reason: fmt.Sprintf("load %.2f per CPU is above %.2f", v, l.MaxLoad)}
		}
	}
	return s.activity(l)
}

// CheckActivity is the gate during a run: battery and user activity only. The
// load is left out because the run itself raises it.
func (s Signals) CheckActivity(l Limits) Decision { return s.activity(l) }

// Watch returns a context that ends when ctx ends or when CheckActivity
// refuses. stop releases it and returns the refusal reason ("" when the gate
// never closed).
func Watch(ctx context.Context, s Signals, l Limits, every time.Duration) (context.Context, func() string) {
	wctx, cancel := context.WithCancel(ctx)
	var (
		mu     sync.Mutex
		reason string
	)
	done := make(chan struct{})
	go func() {
		defer close(done)
		t := time.NewTicker(every)
		defer t.Stop()
		for {
			select {
			case <-wctx.Done():
				return
			case <-t.C:
				if d := s.CheckActivity(l); !d.Run {
					mu.Lock()
					reason = d.Reason
					mu.Unlock()
					cancel()
					return
				}
			}
		}
	}()
	return wctx, func() string {
		cancel()
		<-done
		mu.Lock()
		defer mu.Unlock()
		return reason
	}
}
