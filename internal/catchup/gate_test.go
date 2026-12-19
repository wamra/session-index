package catchup

import (
	"context"
	"strings"
	"testing"
	"time"
)

func sig(battery *bool, load *float64, idle *time.Duration) Signals {
	s := Signals{}
	if battery != nil {
		b := *battery
		s.Battery = func() (bool, bool) { return b, true }
	}
	if load != nil {
		l := *load
		s.Load = func() (float64, bool) { return l, true }
	}
	if idle != nil {
		d := *idle
		s.IdleFor = func() (time.Duration, bool) { return d, true }
	}
	return s
}

func ptr[T any](v T) *T { return &v }

var lim = Limits{MaxLoad: 0.7, MinIdle: 2 * time.Minute}

func TestGateOpenWhenAllClear(t *testing.T) {
	d := sig(ptr(false), ptr(0.2), ptr(10*time.Minute)).Check(lim)
	if !d.Run {
		t.Fatalf("want open, got %+v", d)
	}
}

func TestGateRefusals(t *testing.T) {
	for _, c := range []struct {
		name string
		s    Signals
		want string
	}{
		{"battery", sig(ptr(true), ptr(0.1), ptr(time.Hour)), "battery"},
		{"load", sig(ptr(false), ptr(1.35), ptr(time.Hour)), "load 1.35"},
		{"active", sig(ptr(false), ptr(0.1), ptr(14*time.Second)), "user active"},
	} {
		d := c.s.Check(lim)
		if d.Run || !strings.Contains(d.Reason, c.want) {
			t.Errorf("%s: %+v", c.name, d)
		}
	}
}

func TestGateUnreadableSignalPasses(t *testing.T) {
	bad := Signals{
		Battery: func() (bool, bool) { return true, false },
		Load:    func() (float64, bool) { return 99, false },
		IdleFor: func() (time.Duration, bool) { return 0, false },
	}
	if d := bad.Check(lim); !d.Run {
		t.Fatalf("unreadable signals must pass: %+v", d)
	}
	if d := (Signals{}).Check(lim); !d.Run {
		t.Fatalf("missing signals must pass: %+v", d)
	}
}

func TestActivityCheckIgnoresLoad(t *testing.T) {
	s := sig(ptr(false), ptr(5.0), ptr(time.Hour))
	if d := s.CheckActivity(lim); !d.Run {
		t.Fatalf("our own load must not stop the run: %+v", d)
	}
	s = sig(ptr(true), ptr(0.0), ptr(time.Hour))
	if d := s.CheckActivity(lim); d.Run {
		t.Fatal("battery must stop the run")
	}
}

func TestWatchCancelsWhenGateFlips(t *testing.T) {
	flipped := make(chan struct{})
	n := 0
	s := Signals{Battery: func() (bool, bool) {
		n++
		if n >= 3 {
			select {
			case <-flipped:
			default:
				close(flipped)
			}
			return true, true
		}
		return false, true
	}}
	ctx, stop := Watch(context.Background(), s, lim, time.Millisecond)
	select {
	case <-ctx.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("context not cancelled")
	}
	if r := stop(); !strings.Contains(r, "battery") {
		t.Fatalf("reason %q", r)
	}
}

func TestWatchQuietWhenGateStaysOpen(t *testing.T) {
	ctx, stop := Watch(context.Background(), sig(ptr(false), nil, ptr(time.Hour)), lim, time.Millisecond)
	time.Sleep(20 * time.Millisecond)
	if ctx.Err() != nil {
		t.Fatal("cancelled without cause")
	}
	if r := stop(); r != "" {
		t.Fatalf("reason %q", r)
	}
	if ctx.Err() == nil {
		t.Fatal("stop must release the context")
	}
}
