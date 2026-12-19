package catchup

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// ParsePmset reads `pmset -g batt`: "Now drawing from 'AC Power'" or
// "'Battery Power'" (a UPS counts as battery).
func ParsePmset(s string) (onBattery, ok bool) {
	switch {
	case strings.Contains(s, "'AC Power'"):
		return false, true
	case strings.Contains(s, "'Battery Power'"), strings.Contains(s, "'UPS Power'"):
		return true, true
	}
	return false, false
}

var hidIdle = regexp.MustCompile(`"HIDIdleTime"\s*=\s*(\d+)`)

// ParseHIDIdle reads `ioreg -c IOHIDSystem`: HIDIdleTime is in nanoseconds.
func ParseHIDIdle(s string) (time.Duration, bool) {
	m := hidIdle.FindStringSubmatch(s)
	if m == nil {
		return 0, false
	}
	n, err := strconv.ParseUint(m[1], 10, 63)
	if err != nil {
		return 0, false
	}
	return time.Duration(n), true
}

// ParseSysctlLoad reads `sysctl -n vm.loadavg` ("{ 1.23 1.10 1.05 }", with
// or without a "vm.loadavg:" prefix) and returns the 1-minute average.
func ParseSysctlLoad(s string) (float64, bool) {
	s = strings.NewReplacer("{", " ", "}", " ").Replace(s)
	f := strings.Fields(s)
	if len(f) > 0 && strings.HasSuffix(f[0], ":") {
		f = f[1:]
	}
	if len(f) == 0 {
		return 0, false
	}
	v, err := strconv.ParseFloat(f[0], 64)
	return v, err == nil
}

// ParseProcLoad reads /proc/loadavg and returns the 1-minute average.
func ParseProcLoad(s string) (float64, bool) {
	f := strings.Fields(s)
	if len(f) == 0 {
		return 0, false
	}
	v, err := strconv.ParseFloat(f[0], 64)
	return v, err == nil
}

// PerCPU divides a load average by the CPU count.
func PerCPU(load float64, cpus int) float64 {
	if cpus < 1 {
		cpus = 1
	}
	return load / float64(cpus)
}

// LinuxOnBattery reads /sys/class/power_supply (root): on battery when every
// external supply (Mains, USB) reports offline. Without any external supply
// entry (a desktop, a container) the answer is unknown.
func LinuxOnBattery(root string) (onBattery, ok bool) {
	dirs, _ := filepath.Glob(filepath.Join(root, "*"))
	seen, online := false, false
	for _, d := range dirs {
		t, err := os.ReadFile(filepath.Join(d, "type"))
		if err != nil {
			continue
		}
		typ := strings.TrimSpace(string(t))
		if typ != "Mains" && !strings.HasPrefix(typ, "USB") {
			continue
		}
		o, err := os.ReadFile(filepath.Join(d, "online"))
		if err != nil {
			continue
		}
		seen = true
		if strings.TrimSpace(string(o)) == "1" {
			online = true
		}
	}
	if !seen {
		return false, false
	}
	return !online, true
}

// WindowsOnBattery maps SYSTEM_POWER_STATUS.ACLineStatus: 0 offline, 1
// online, 255 unknown.
func WindowsOnBattery(acLineStatus byte) (onBattery, ok bool) {
	switch acLineStatus {
	case 0:
		return true, true
	case 1:
		return false, true
	}
	return false, false
}
