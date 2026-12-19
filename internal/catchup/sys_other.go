//go:build !darwin && !linux && !windows

package catchup

// SystemSignals reads nothing on this platform: every check passes.
func SystemSignals() Signals { return Signals{} }
