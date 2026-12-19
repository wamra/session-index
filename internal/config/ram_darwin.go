package config

import "golang.org/x/sys/unix"

// totalRAM is hw.memsize in bytes; 0 when it cannot be read.
func totalRAM() uint64 {
	n, err := unix.SysctlUint64("hw.memsize")
	if err != nil {
		return 0
	}
	return n
}
