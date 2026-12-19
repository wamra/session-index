//go:build !darwin && !linux && !windows

package config

// totalRAM is unknown on this system; the auto preset then picks standard.
func totalRAM() uint64 { return 0 }
