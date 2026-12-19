package catchup

import (
	"os"
	"runtime"
	"time"
)

// SystemSignals reads /sys/class/power_supply and /proc/loadavg. The user's
// activity is not checked on Linux.
func SystemSignals() Signals {
	return Signals{
		Battery: func() (bool, bool) { return LinuxOnBattery("/sys/class/power_supply") },
		Load: func() (float64, bool) {
			b, err := os.ReadFile("/proc/loadavg")
			if err != nil {
				return 0, false
			}
			v, ok := ParseProcLoad(string(b))
			return PerCPU(v, runtime.NumCPU()), ok
		},
		IdleFor: func() (time.Duration, bool) { return 0, false },
	}
}
