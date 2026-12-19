package config

import (
	"os"
	"runtime"
	"strings"
	"testing"
	"time"
)

const gib = 1 << 30

// TestMain gives every test in this package a fixed machine, so none depends
// on the host's RAM; tests that care set their own probe.
func TestMain(m *testing.M) {
	Probe = func() Machine { return Machine{RAMBytes: 24 * gib, CPUs: 8} } // standard
	os.Exit(m.Run())
}

func withMachine(t *testing.T, ram uint64, cpus int) {
	t.Helper()
	old := Probe
	Probe = func() Machine { return Machine{RAMBytes: ram, CPUs: cpus} }
	t.Cleanup(func() { Probe = old })
}

func TestAutoPresetThresholds(t *testing.T) {
	for _, c := range []struct {
		ram  uint64
		cpus int
		want string
	}{
		{0, 2, PresetStandard}, // RAM unreadable
		{8 * gib, 8, PresetLite},
		{16*gib - 1, 16, PresetLite},
		{16 * gib, 7, PresetLite},
		{16 * gib, 8, PresetStandard},
		{31 * gib, 16, PresetStandard},
		{32 * gib, 9, PresetStandard},
		{32 * gib, 10, PresetFull},
		{128 * gib, 20, PresetFull},
	} {
		if got := AutoPreset(Machine{c.ram, c.cpus}); got != c.want {
			t.Errorf("%d GiB, %d CPUs: %s, want %s", c.ram/gib, c.cpus, got, c.want)
		}
	}
}

func loadWith(t *testing.T, file string, e map[string]string) Config {
	t.Helper()
	p := write(t, file)
	c, _, err := Load(p, env(e))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestPresetEffects(t *testing.T) {
	for _, c := range []struct {
		preset  string
		enabled bool
		kinds   string
		manual  time.Duration
		hook    time.Duration
	}{
		{"lite", false, "", 10 * time.Minute, 0},
		{"standard", true, "file_change,asset", 10 * time.Minute, 45 * time.Second},
		{"full", true, "", 30 * time.Minute, 45 * time.Second},
		{"custom", true, "", 10 * time.Minute, 45 * time.Second},
	} {
		cfg := loadWith(t, `{}`, map[string]string{"SESSION_INDEX_PRESET": c.preset})
		r := cfg.Resolved()
		if *r.Summarize.Enabled != c.enabled || strings.Join(r.Summarize.Kinds, ",") != c.kinds ||
			cfg.Active.ManualSummarizeBudget() != c.manual || cfg.Active.HookSummarizeBudget() != c.hook {
			t.Errorf("%s: enabled=%v kinds=%v manual=%s hook=%s", c.preset, *r.Summarize.Enabled, r.Summarize.Kinds, cfg.Active.ManualSummarizeBudget(), cfg.Active.HookSummarizeBudget())
		}
	}
}

func TestCustomEqualsPlainDefaults(t *testing.T) {
	withMachine(t, 8*gib, 8) // auto would be lite
	got := loadWith(t, `{"preset":"custom"}`, nil).Resolved()
	want := (Config{}).Resolved()
	if *got.Summarize.Enabled != *want.Summarize.Enabled || len(got.Summarize.Kinds) != 0 {
		t.Fatalf("custom differs from the built-in defaults: %+v", got.Summarize)
	}
	if v := loadWith(t, `{"preset":"custom"}`, nil).presetValues(env(nil)); v != nil {
		t.Fatalf("custom supplies values: %v", v)
	}
}

func TestExplicitKeysBeatPreset(t *testing.T) {
	r := loadWith(t, `{"preset":"lite","summarize":{"enabled":true}}`, nil).Resolved()
	if !*r.Summarize.Enabled {
		t.Fatal("lite overrode summarize.enabled=true")
	}
	r = loadWith(t, `{"preset":"standard","summarize":{"kinds":["tool_output"]}}`, nil).Resolved()
	if len(r.Summarize.Kinds) != 1 || r.Summarize.Kinds[0] != "tool_output" {
		t.Fatalf("standard overrode summarize.kinds: %v", r.Summarize.Kinds)
	}
	r = loadWith(t, `{"preset":"full","summarize":{"enabled":false}}`, nil).Resolved()
	if *r.Summarize.Enabled {
		t.Fatal("full overrode summarize.enabled=false")
	}
}

func TestPresetSettingPrecedence(t *testing.T) {
	withMachine(t, 8*gib, 8) // auto -> lite
	for _, c := range []struct {
		name, file string
		env        map[string]string
		want, src  string
	}{
		{"default is auto", `{}`, nil, "lite", "default"},
		{"plugin option", `{}`, map[string]string{"CLAUDE_PLUGIN_OPTION_PRESET": "full"}, "full", "plugin option"},
		{"file beats plugin option", `{"preset":"standard"}`, map[string]string{"CLAUDE_PLUGIN_OPTION_PRESET": "full"}, "standard", "config.json"},
		{"env beats file", `{"preset":"standard"}`, map[string]string{"SESSION_INDEX_PRESET": "full", "CLAUDE_PLUGIN_OPTION_PRESET": "lite"}, "full", "env SESSION_INDEX_PRESET"},
		{"legacy env name", `{}`, map[string]string{"SESSION_ARCHIVE_PRESET": "standard"}, "standard", "env SESSION_INDEX_PRESET"},
		{"empty plugin option is unset", `{}`, map[string]string{"CLAUDE_PLUGIN_OPTION_PRESET": ""}, "lite", "default"},
	} {
		p := write(t, c.file)
		cfg, _, err := Load(p, WithLegacy(env(c.env)))
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if cfg.Active.Name != c.want || cfg.Active.Source != c.src {
			t.Errorf("%s: %s from %q, want %s from %q", c.name, cfg.Active.Name, cfg.Active.Source, c.want, c.src)
		}
	}
}

func TestInvalidPresetIsAConfigError(t *testing.T) {
	for _, c := range []struct {
		file string
		env  map[string]string
	}{
		{`{"preset":"huge"}`, nil},
		{`{}`, map[string]string{"SESSION_INDEX_PRESET": "huge"}},
		{`{}`, map[string]string{"CLAUDE_PLUGIN_OPTION_PRESET": "huge"}},
	} {
		_, _, err := Load(write(t, c.file), env(c.env))
		if err == nil || !strings.Contains(err.Error(), `preset "huge"`) {
			t.Errorf("%s %v: %v", c.file, c.env, err)
		}
	}
	if err := (Config{Preset: "huge"}).Resolved().Validate(); err == nil {
		t.Error("Validate accepted preset huge")
	}
}

func TestDescribeAndPresetValues(t *testing.T) {
	withMachine(t, 8*gib, 8)
	c := loadWith(t, `{}`, nil)
	if got := c.Active.Describe(); got != "auto -> lite (8 GiB RAM, 8 CPUs)" {
		t.Fatal(got)
	}
	v := c.presetValues(env(nil))
	if !strings.Contains(v["summarize.enabled"], "preset lite") {
		t.Fatalf("%v", v)
	}
	c = loadWith(t, `{"preset":"lite","summarize":{"enabled":true}}`, nil)
	if _, ok := c.presetValues(env(nil))["summarize.enabled"]; ok {
		t.Fatal("an explicit key is reported as supplied by the preset")
	}
	if got := c.Active.Describe(); got != "lite [config.json]" {
		t.Fatal(got)
	}
	withMachine(t, 0, 4)
	if got := loadWith(t, `{}`, nil).Active.Describe(); got != "auto -> standard (RAM unknown, 4 CPUs)" {
		t.Fatal(got)
	}
}

func TestGibText(t *testing.T) {
	for b, want := range map[uint64]string{8 * gib: "8", 11*gib + gib*7/10: "11.7", 16*gib - 1: "16", 64 * gib: "64"} {
		if got := gibText(b); got != want {
			t.Errorf("%d: %s, want %s", b, got, want)
		}
	}
}

func TestRealProbeReadsRAM(t *testing.T) {
	if r := totalRAM(); r < 256<<20 {
		t.Fatalf("totalRAM() = %d on %s", r, runtime.GOOS)
	}
	if runtime.NumCPU() < 1 {
		t.Fatal("no CPUs")
	}
}

func TestSavedPluginOptionOrderAndTrim(t *testing.T) {
	old := PluginOption
	t.Cleanup(func() { PluginOption = old })
	PluginOption = func(string) string { return " full " }
	c := loadWith(t, `{}`, nil)
	if c.Active.Name != PresetFull || c.Active.Source != "plugin option (settings.json)" {
		t.Fatalf("%+v", c.Active)
	}
	// Below the plugin option in the environment, above auto.
	c = loadWith(t, `{}`, map[string]string{"CLAUDE_PLUGIN_OPTION_PRESET": "lite"})
	if c.Active.Name != PresetLite {
		t.Fatal(c.Active.Name)
	}
	// A blank SESSION_INDEX_PRESET is unset, not an error.
	c = loadWith(t, `{}`, map[string]string{"SESSION_INDEX_PRESET": "  "})
	if c.Active.Name != PresetFull {
		t.Fatal(c.Active.Name)
	}
}
