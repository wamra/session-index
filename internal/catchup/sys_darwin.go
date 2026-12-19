package catchup

import (
	"context"
	"os/exec"
	"runtime"
	"time"
)

func output(name string, args ...string) (string, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	b, err := exec.CommandContext(ctx, name, args...).Output()
	return string(b), err == nil
}

// SystemSignals reads pmset, sysctl and ioreg.
func SystemSignals() Signals {
	return Signals{
		Battery: func() (bool, bool) {
			s, ok := output("pmset", "-g", "batt")
			if !ok {
				return false, false
			}
			return ParsePmset(s)
		},
		Load: func() (float64, bool) {
			s, ok := output("sysctl", "-n", "vm.loadavg")
			if !ok {
				return 0, false
			}
			v, ok := ParseSysctlLoad(s)
			return PerCPU(v, runtime.NumCPU()), ok
		},
		IdleFor: func() (time.Duration, bool) {
			s, ok := output("ioreg", "-c", "IOHIDSystem")
			if !ok {
				return 0, false
			}
			return ParseHIDIdle(s)
		},
	}
}
