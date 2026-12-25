package config

import (
	"fmt"
	"runtime"
	"strings"
	"time"
)

// Preset names. "auto" picks lite, standard or full from the machine; "custom"
// applies no preset layer at all.
const (
	PresetAuto     = "auto"
	PresetLite     = "lite"
	PresetStandard = "standard"
	PresetFull     = "full"
	PresetCustom   = "custom"
)

// Starting values for the auto rule: RAM below autoLiteRAM or fewer than
// autoLiteCPUs CPUs is lite; at least autoFullRAM and autoFullCPUs is full;
// everything else is standard. They are first guesses, to be tuned.
const (
	autoLiteRAM  = 16 << 30
	autoLiteCPUs = 8
	autoFullRAM  = 32 << 30
	autoFullCPUs = 10
)

// Time budgets the presets set, and the ones custom keeps.
const (
	defaultManualBudget = 10 * time.Minute
	fullManualBudget    = 30 * time.Minute
)

// Machine is what the auto rule looks at.
type Machine struct {
	RAMBytes uint64 // 0 when it could not be read
	CPUs     int
}

// Probe measures this machine. Tests replace it.
// RAM and CPU count honour a Linux container's cgroup limits.
var Probe = func() Machine {
	cpus := runtime.NumCPU()
	if l := cpuLimit(); l > 0 && l < cpus {
		cpus = l
	}
	return Machine{RAMBytes: totalRAM(), CPUs: cpus}
}

// PluginOption returns a saved plugin option (read-only) from Claude Code's
// settings files, or "" when there is none. The command sets it; nil means none.
var PluginOption func(name string) string

// AutoPreset maps a machine to lite, standard or full.
func AutoPreset(m Machine) string {
	switch {
	case m.RAMBytes == 0:
		return PresetStandard
	case m.RAMBytes < autoLiteRAM || m.CPUs < autoLiteCPUs:
		return PresetLite
	case m.RAMBytes >= autoFullRAM && m.CPUs >= autoFullCPUs:
		return PresetFull
	}
	return PresetStandard
}

// PresetInfo is the resolved preset and the defaults it supplies. The zero
// value is custom: no layer.
type PresetInfo struct {
	Setting string // as chosen: auto, lite, standard, full or custom
	Name    string // what it resolved to (never auto)
	Source  string // where Setting came from: "env SESSION_INDEX_PRESET", "config.json", "plugin option", "default"
	Machine *Machine

	// Set by Resolved: the value came from this preset, not from the file.
	EnabledFromPreset, KindsFromPreset bool

	// What the preset supplies; each applies only where nothing more specific is set.
	SummarizeEnabled *bool    // nil: leave the built-in default
	SummarizeKinds   []string // nil: leave the built-in default (all)
	ManualBudget     time.Duration
}

func presetNamed(name string) PresetInfo {
	p := PresetInfo{Name: name, ManualBudget: defaultManualBudget}
	on, off := true, false
	switch name {
	case PresetLite:
		p.SummarizeEnabled = &off
	case PresetStandard:
		p.SummarizeEnabled, p.SummarizeKinds = &on, []string{"file_change", "asset"}
	case PresetFull:
		p.SummarizeEnabled, p.ManualBudget = &on, fullManualBudget
	}
	return p
}

// Supplies reports whether the preset layer is active (anything but custom).
func (p PresetInfo) Supplies() bool { return p.Name != "" && p.Name != PresetCustom }

// ManualSummarizeBudget is the default --budget of `summarize`.
func (p PresetInfo) ManualSummarizeBudget() time.Duration {
	if p.Name == "" {
		return defaultManualBudget
	}
	return p.ManualBudget
}

// HookSummarizeBudget is how long the hook-spawned embed summarizes: the
// summarize.auto_budget_minutes setting (default 10), the same under every
// preset except lite, which keeps summaries off and so returns 0.
func (c Config) HookSummarizeBudget() time.Duration {
	if c.Active.Name == PresetLite {
		return 0
	}
	return time.Duration(c.Resolved().Summarize.AutoBudgetMinutes) * time.Minute
}

// Describe is one short line: the preset, how it was chosen.
func (p PresetInfo) Describe() string {
	if p.Name == "" {
		return "custom (no preset layer)"
	}
	s := p.Name
	if p.Setting == PresetAuto {
		s = "auto -> " + p.Name
		if p.Machine != nil {
			ram := "RAM unknown"
			if p.Machine.RAMBytes > 0 {
				ram = gibText(p.Machine.RAMBytes) + " GiB RAM"
			}
			s += fmt.Sprintf(" (%s, %d CPUs)", ram, p.Machine.CPUs)
		}
	}
	if p.Source != "" && p.Source != "default" {
		s += " [" + p.Source + "]"
	}
	return s
}

// gibText is bytes in GiB with one decimal, without a trailing ".0".
func gibText(b uint64) string {
	return strings.TrimSuffix(fmt.Sprintf("%.1f", float64(b)/(1<<30)), ".0")
}

// ParsePreset normalises and validates a preset value.
func ParsePreset(v string) (string, error) {
	s := strings.ToLower(strings.TrimSpace(v))
	switch s {
	case PresetAuto, PresetLite, PresetStandard, PresetFull, PresetCustom:
		return s, nil
	}
	return "", fmt.Errorf("preset %q: want %q, %q, %q, %q or %q", v, PresetAuto, PresetLite, PresetStandard, PresetFull, PresetCustom)
}

// resolvePreset picks the setting: SESSION_INDEX_PRESET, then the file key,
// then the plugin option CLAUDE_PLUGIN_OPTION_PRESET, then auto.
func resolvePreset(c *Config, getenv func(string) string) error {
	setting, src := PresetAuto, "default"
	switch {
	case strings.TrimSpace(getenv("SESSION_INDEX_PRESET")) != "":
		setting, src = getenv("SESSION_INDEX_PRESET"), "env SESSION_INDEX_PRESET"
	case strings.TrimSpace(c.Preset) != "":
		setting, src = c.Preset, "config.json"
	case strings.TrimSpace(getenv("CLAUDE_PLUGIN_OPTION_PRESET")) != "":
		setting, src = getenv("CLAUDE_PLUGIN_OPTION_PRESET"), "plugin option"
	case pluginOptionPreset() != "":
		setting, src = pluginOptionPreset(), "plugin option (settings.json)"
	}
	setting, err := ParsePreset(setting)
	if err != nil {
		return fmt.Errorf("%s: %w", src, err)
	}
	var m *Machine
	name := setting
	if setting == PresetAuto {
		mm := Probe()
		m, name = &mm, AutoPreset(mm)
	}
	c.Active = presetNamed(name)
	c.Active.Setting, c.Active.Source, c.Active.Machine = setting, src, m
	return nil
}

func pluginOptionPreset() string {
	if PluginOption == nil {
		return ""
	}
	return strings.TrimSpace(PluginOption("preset"))
}

// applyPreset fills the values only the preset layer knows about, where the
// file left them unset. It runs inside Resolved, before the built-in defaults.
func (c *Config) applyPreset() {
	p := c.Active
	if !p.Supplies() {
		return
	}
	if c.Summarize.Enabled == nil && p.SummarizeEnabled != nil {
		v := *p.SummarizeEnabled
		c.Summarize.Enabled = &v
		c.Active.EnabledFromPreset = true
	}
	if len(c.Summarize.Kinds) == 0 && p.SummarizeKinds != nil {
		c.Summarize.Kinds = append([]string(nil), p.SummarizeKinds...)
		c.Active.KindsFromPreset = true
	}
}

// presetValues lists what the preset supplied to an unresolved config, with
// its source, for `config`.
func (c Config) presetValues(getenv func(string) string) map[string]string {
	p := c.Active
	if !p.Supplies() {
		return nil
	}
	m := map[string]string{}
	if c.Summarize.Enabled == nil && p.SummarizeEnabled != nil {
		m["summarize.enabled"] = fmt.Sprintf("%v (preset %s)", *p.SummarizeEnabled, p.Name)
	}
	if len(c.Summarize.Kinds) == 0 && p.SummarizeKinds != nil {
		m["summarize.kinds"] = fmt.Sprintf("%s (preset %s)", strings.Join(p.SummarizeKinds, ","), p.Name)
	}
	hookSource := "default"
	switch {
	case p.Name == PresetLite:
		hookSource = "preset lite"
	case c.Summarize.AutoBudgetMinutes != 0:
		hookSource = "config summarize.auto_budget_minutes"
	}
	for _, b := range []struct {
		key, source string
		d           time.Duration
	}{
		{"summarize budget (manual)", "preset " + p.Name, p.ManualBudget},
		{"summarize budget (hook)", hookSource, c.HookSummarizeBudget()},
	} {
		if env := getenv("SESSION_INDEX_SUMMARIZE_BUDGET"); env != "" {
			m[b.key] = env + " (env SESSION_INDEX_SUMMARIZE_BUDGET)"
		} else {
			m[b.key] = fmt.Sprintf("%s (%s)", b.d, b.source)
		}
	}
	return m
}
