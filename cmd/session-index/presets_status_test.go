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

func TestSummariesCheckAndNoNagWhenOff(t *testing.T) {
	seedAssetsFixture(t)
	useConfig(t, "")
	onMachine(t, 8, 8)
	usePreset(t, "lite")
	thenExit(t, whenRun(t, "sweep"), 0)
	r := whenRun(t, "status", "--json")
	thenStdoutHas(t, r, `"name": "summaries"`, `"detail": "off (preset lite)"`)
	thenStdoutLacks(t, r, "waiting for the local model")

	useConfig(t, `{"summarize":{"enabled":false}}`)
	usePreset(t, "full")
	r = whenRun(t, "status", "--json")
	thenStdoutHas(t, r, `"detail": "off (config)"`)
	thenStdoutLacks(t, r, "waiting for the local model")

	useConfig(t, "")
	usePreset(t, "standard")
	r = whenRun(t, "status", "--json")
	thenStdoutHas(t, r, `"detail": "on, kinds file_change, asset"`, "waiting for the local model")
	usePreset(t, "full")
	thenStdoutHas(t, whenRun(t, "status", "--json"), `"detail": "on"`)
}

func TestSummarizeDisabledNamesThePreset(t *testing.T) {
	seedRoot(t)
	p := useConfig(t, "")
	onMachine(t, 8, 8)
	usePreset(t, "lite")
	r := whenRun(t, "summarize")
	thenExit(t, r, 0)
	thenStderrHas(t, r, "summarize: disabled by the lite preset (lite [env SESSION_INDEX_PRESET]); set summarize.enabled to true in "+p+", or preset to custom; no model was called")
	useConfig(t, `{"summarize":{"enabled":false}}`)
	r = whenRun(t, "summarize")
	thenStderrHas(t, r, "summarize: disabled (summarize.enabled is false in the config)")
}
