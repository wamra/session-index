//go:build !linux

package config

// cpuLimit is a container CPU limit; only Linux cgroups are read, elsewhere there is none (0).
func cpuLimit() int { return 0 }
