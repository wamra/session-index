package main

import "testing"

func TestPresetShownByStatusAndDoctor(t *testing.T) {
	seedRoot(t)
	useConfig(t, "")
	onMachine(t, 64, 16)
	usePreset(t, "")
	thenExit(t, whenRun(t, "sweep"), 0)
	r := whenRun(t, "status", "--json")
	thenExit(t, r, 0)
	thenStdoutHas(t, r, `"name": "preset"`, `"status": "info"`, `auto -\u003e full (64 GiB RAM, 16 CPUs)`)
	r = whenRun(t, "doctor")
	thenStdoutHas(t, r, "preset: auto -> full (64 GiB RAM, 16 CPUs)")
}
