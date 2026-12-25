package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wamra/session-index/internal/config"
)

// The test binary runs with SESSION_INDEX_PRESET=custom (see TestMain), so a
// test that wants a preset sets it here, together with a fixed machine.

const testGiB = 1 << 30

func onMachine(t *testing.T, ramGiB uint64, cpus int) {
	t.Helper()
	old := config.Probe
	config.Probe = func() config.Machine { return config.Machine{RAMBytes: ramGiB * testGiB, CPUs: cpus} }
	t.Cleanup(func() { config.Probe = old })
}

func usePreset(t *testing.T, name string) {
	t.Helper()
	t.Setenv("SESSION_INDEX_PRESET", name)
	t.Setenv("CLAUDE_PLUGIN_OPTION_PRESET", "")
	old := presetSettingsFiles
	presetSettingsFiles = func() []string { return nil } // never the real settings.json
	t.Cleanup(func() { presetSettingsFiles = old })
	t.Setenv("SESSION_INDEX_SUMMARIZE_BUDGET", "")
}

func TestPresetDescribeKeepsOneDecimalOfRAM(t *testing.T) {
	useConfig(t, "")
	usePreset(t, "")
	old := config.Probe
	config.Probe = func() config.Machine { return config.Machine{RAMBytes: 11*testGiB + testGiB*7/10, CPUs: 8} }
	t.Cleanup(func() { config.Probe = old })
	thenStdoutHas(t, whenRun(t, "config"), `auto -> lite (11.7 GiB RAM, 8 CPUs)`)
}

func TestPresetConfigShowsChoiceAndSuppliedValues(t *testing.T) {
	useConfig(t, "")
	onMachine(t, 8, 8)
	usePreset(t, "") // unset: auto
	t.Setenv("CLAUDE_PLUGIN_OPTION_PRESET", "")
	r := whenRun(t, "config")
	thenExit(t, r, 0)
	thenStdoutHas(t, r, `"_preset": "auto -> lite (8 GiB RAM, 8 CPUs)"`, `"summarize.enabled": "false (preset lite)"`, `"enabled": false`)

	usePreset(t, "custom")
	r = whenRun(t, "config")
	thenStdoutHas(t, r, `"_preset": "custom [env SESSION_INDEX_PRESET]"`, `"enabled": true`)
	thenStdoutLacks(t, r, "_preset_values")
}

func TestPresetExplicitConfigKeyWinsAndFileIsNotRewritten(t *testing.T) {
	body := `{"preset":"lite","summarize":{"enabled":true}}`
	p := useConfig(t, body)
	usePreset(t, "")
	r := whenRun(t, "config")
	thenExit(t, r, 0)
	thenStdoutHas(t, r, `"enabled": true`, `"_preset": "lite [config.json]"`)
	thenStdoutLacks(t, r, `"summarize.enabled"`)
	if got, err := os.ReadFile(p); err != nil || string(got) != body {
		t.Fatalf("config file changed: %v\n%s", err, got)
	}
	usePreset(t, "full") // env beats the file's preset key
	thenStdoutHas(t, whenRun(t, "config"), `"_preset": "full [env SESSION_INDEX_PRESET]"`)
}

func TestPresetInvalidValueIsAConfigError(t *testing.T) {
	useConfig(t, `{"preset":"huge"}`)
	usePreset(t, "")
	r := whenRun(t, "config")
	thenExit(t, r, 1)
	thenStderrHas(t, r, `preset "huge"`)
	seedRoot(t)
	r = whenRun(t, "summarize")
	thenExit(t, r, 1)
}

func TestPresetLiteTurnsSummariesOffUnlessTheFileSaysOtherwise(t *testing.T) {
	seedAssetsFixture(t)
	t.Setenv("SESSION_INDEX_OLLAMA", fakeOllama(t).URL)
	useConfig(t, "")
	usePreset(t, "lite")
	thenExit(t, whenRun(t, "sweep", "--embed"), 0)
	r := whenRun(t, "summarize")
	thenExit(t, r, 0)
	thenStderrHas(t, r, "summarize: disabled")
	useConfig(t, `{"summarize":{"enabled":true}}`)
	r = whenRun(t, "summarize")
	thenExit(t, r, 0)
	thenStdoutHas(t, r, "summarized")
}

func TestPresetStandardSkipsToolOutputFullKeepsAll(t *testing.T) {
	for _, c := range []struct {
		preset string
		tool   bool
	}{{"standard", false}, {"full", true}, {"custom", true}} {
		seedAssetsFixture(t)
		t.Setenv("SESSION_INDEX_OLLAMA", fakeOllama(t).URL)
		useConfig(t, "")
		usePreset(t, c.preset)
		thenExit(t, whenRun(t, "sweep", "--embed"), 0)
		thenExit(t, whenRun(t, "summarize"), 0)
		tool := countOf(t, `SELECT count(*) FROM summaries WHERE record_id IS NOT NULL AND text<>'' AND status='ok'`)
		other := countOf(t, `SELECT count(*) FROM summaries WHERE (change_id IS NOT NULL OR asset_id IS NOT NULL) AND text<>'' AND status='ok'`)
		if (tool > 0) != c.tool || other == 0 {
			t.Errorf("%s: %d tool-output and %d other summaries", c.preset, tool, other)
		}
	}
	// A kinds list in the file beats the preset's.
	seedAssetsFixture(t)
	t.Setenv("SESSION_INDEX_OLLAMA", fakeOllama(t).URL)
	useConfig(t, `{"summarize":{"kinds":["tool_output"]}}`)
	usePreset(t, "standard")
	thenExit(t, whenRun(t, "sweep", "--embed"), 0)
	thenExit(t, whenRun(t, "summarize"), 0)
	if countOf(t, `SELECT count(*) FROM summaries WHERE record_id IS NOT NULL AND text<>''`) == 0 {
		t.Fatal("the file's kinds did not win")
	}
}

func TestPresetBudgets(t *testing.T) {
	for _, c := range []struct {
		preset       string
		manual, hook time.Duration
	}{{"lite", 10 * time.Minute, 0}, {"standard", 10 * time.Minute, 10 * time.Minute}, {"full", 30 * time.Minute, 10 * time.Minute}, {"custom", 10 * time.Minute, 10 * time.Minute}} {
		useConfig(t, "")
		usePreset(t, c.preset)
		if got := manualSummarizeBudget(); got != c.manual {
			t.Errorf("%s manual budget %s, want %s", c.preset, got, c.manual)
		}
		env := hookBudgetEnv()
		want := ""
		if c.hook > 0 {
			want = "SESSION_INDEX_SUMMARIZE_BUDGET=" + c.hook.String()
		}
		if strings.Join(env, ",") != want {
			t.Errorf("%s hook env %v, want %q", c.preset, env, want)
		}
	}
	// The environment variable wins for both.
	usePreset(t, "full")
	t.Setenv("SESSION_INDEX_SUMMARIZE_BUDGET", "2m")
	if got := manualSummarizeBudget(); got != 2*time.Minute {
		t.Errorf("env budget ignored: %s", got)
	}
	if env := hookBudgetEnv(); len(env) != 0 {
		t.Errorf("hook env overrides the user's budget: %v", env)
	}
	// An explicit --budget wins over both.
	useConfig(t, "")
	usePreset(t, "full")
	seedAssetsFixture(t)
	t.Setenv("SESSION_INDEX_OLLAMA", fakeOllama(t).URL)
	thenExit(t, whenRun(t, "sweep", "--embed"), 0)
	thenStdoutHas(t, whenRun(t, "summarize", "--budget", "1ns"), "stopped at the budget of 1ns")
}

// settingsWith writes a Claude Code settings.json holding the plugin option
// and makes it the file the binary reads, as a terminal run would.
func settingsWith(t *testing.T, body string) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "settings.json")
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	presetSettingsFiles = func() []string { return []string{p} }
}

const savedOption = `{"pluginConfigs":{"session-index@some-market":{"options":{"preset":"%s"}}}}`

func TestPresetFromSavedPluginOptionInSettings(t *testing.T) {
	onMachine(t, 64, 16) // auto would be full
	useConfig(t, "")
	usePreset(t, "")
	settingsWith(t, fmt.Sprintf(savedOption, "lite"))
	thenStdoutHas(t, whenRun(t, "config"), `"_preset": "lite [plugin option (settings.json)]"`)

	// The plugin option in the environment beats the saved one.
	t.Setenv("CLAUDE_PLUGIN_OPTION_PRESET", "standard")
	thenStdoutHas(t, whenRun(t, "config"), `"_preset": "standard [plugin option]"`)

	// The config.json key beats both.
	useConfig(t, `{"preset":"full"}`)
	thenStdoutHas(t, whenRun(t, "config"), `"_preset": "full [config.json]"`)
}

func TestPresetSavedOptionMalformedOrMissingFallsThroughToAuto(t *testing.T) {
	onMachine(t, 8, 8) // lite
	useConfig(t, "")
	usePreset(t, "")
	settingsWith(t, `{"pluginConfigs": [oops`)
	thenStdoutHas(t, whenRun(t, "config"), `"_preset": "auto -> lite (8 GiB RAM, 8 CPUs)"`)
	presetSettingsFiles = func() []string { return []string{filepath.Join(t.TempDir(), "none.json")} }
	thenStdoutHas(t, whenRun(t, "config"), `"_preset": "auto -> lite (8 GiB RAM, 8 CPUs)"`)
	settingsWith(t, `{"pluginConfigs":{"other@m":{"options":{"preset":"full"}}}}`)
	thenStdoutHas(t, whenRun(t, "config"), `auto -> lite`)
}

func TestHookBudgetFromConfigKey(t *testing.T) {
	for _, c := range []struct {
		preset string
		want   string
	}{{"lite", ""}, {"standard", "SESSION_INDEX_SUMMARIZE_BUDGET=3m0s"}, {"full", "SESSION_INDEX_SUMMARIZE_BUDGET=3m0s"}, {"custom", "SESSION_INDEX_SUMMARIZE_BUDGET=3m0s"}} {
		useConfig(t, `{"summarize":{"auto_budget_minutes":3}}`)
		usePreset(t, c.preset)
		if got := strings.Join(hookBudgetEnv(), ","); got != c.want {
			t.Errorf("%s hook env %q, want %q", c.preset, got, c.want)
		}
	}
	// The environment variable still wins.
	useConfig(t, `{"summarize":{"auto_budget_minutes":3}}`)
	usePreset(t, "full")
	t.Setenv("SESSION_INDEX_SUMMARIZE_BUDGET", "2m")
	if env := hookBudgetEnv(); len(env) != 0 {
		t.Errorf("hook env overrides the user's budget: %v", env)
	}
}
