package catchup

import (
	"syscall"
	"unsafe"
)

type systemPowerStatus struct {
	ACLineStatus        byte
	BatteryFlag         byte
	BatteryLifePercent  byte
	SystemStatusFlag    byte
	BatteryLifeTime     uint32
	BatteryFullLifeTime uint32
}

// SystemSignals reads GetSystemPowerStatus. Load and user activity are not
// checked on Windows.
func SystemSignals() Signals {
	return Signals{
		Battery: func() (bool, bool) {
			proc := syscall.NewLazyDLL("kernel32.dll").NewProc("GetSystemPowerStatus")
			var s systemPowerStatus
			r, _, _ := proc.Call(uintptr(unsafe.Pointer(&s)))
			if r == 0 {
				return false, false
			}
			return WindowsOnBattery(s.ACLineStatus)
		},
	}
}
