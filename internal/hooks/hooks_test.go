package hooks

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseStdinHook(t *testing.T) {
	in, err := ParseStdin(strings.NewReader(`{"session_id":"abc","transcript_path":"/x/y/abc.jsonl","cwd":"/w","hook_event_name":"Stop","extra":1} trailing garbage`))
	if err != nil {
		t.Fatal(err)
	}
	if in.SessionID != "abc" || in.TranscriptPath != "/x/y/abc.jsonl" || in.HookEventName != "Stop" {
		t.Fatalf("%+v", in)
	}
	if _, err := ParseStdin(strings.NewReader("")); err == nil {
		t.Fatal("empty input must error")
	}
	if _, err := ParseStdin(strings.NewReader(`{"session_id":"abc"}`)); err == nil {
		t.Fatal("missing transcript_path must error")
	}
}

const fixture = `{
  "model": "opus",
  "permissions": {"allow": ["Bash(ls)"]},
  "hooks": {
    "Stop": [{"hooks": [{"type": "command", "command": "python3 /a/snap.py"}]}],
    "SessionEnd": [{"matcher": "", "hooks": [{"type": "command", "command": "echo end", "timeout": 5}]}],
    "SessionStart": [{"hooks": [{"type": "command", "command": "python3 /a/start.py"}]}]
  }
}`

func cmds(t *testing.T, m map[string]any, event string) []string {
	t.Helper()
	var out []string
	for _, e := range m["hooks"].(map[string]any)[event].([]any) {
		for _, h := range e.(map[string]any)["hooks"].([]any) {
			out = append(out, h.(map[string]any)["command"].(string))
		}
	}
	return out
}

func TestPluginEnabled(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	on := write("on.json", `{"enabledPlugins":{"session-index@session-index":true,"other@x":false}}`)
	off := write("off.json", `{"enabledPlugins":{"session-index@session-index":false}}`)
	search := write("search.json", `{"enabledPlugins":{"session-index-search@session-index":true}}`)
	bad := write("bad.json", `{`)
	none := write("none.json", `{}`)
	missing := filepath.Join(dir, "missing.json")
	if !PluginEnabled(none, on) || !PluginEnabled(missing, bad, on) {
		t.Fatal("enabled plugin not found")
	}
	if PluginEnabled(off, search, bad, none, missing) {
		t.Fatal("disabled or other plugin counted as enabled")
	}
}

func TestPluginInstallPath(t *testing.T) {
	dir := t.TempDir()
	settings := filepath.Join(dir, "settings.json")
	if got := PluginInstallPath(settings); got != "" {
		t.Fatalf("no registry: got %q", got)
	}
	if err := os.MkdirAll(filepath.Join(dir, "plugins"), 0o755); err != nil {
		t.Fatal(err)
	}
	reg := `{"plugins":{"other@m":[{"installPath":"/x"}],"session-index@wammy-plugins":[{"installPath":"/p/si"}]}}`
	if err := os.WriteFile(filepath.Join(dir, "plugins", "installed_plugins.json"), []byte(reg), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := PluginInstallPath(settings); got != "/p/si" {
		t.Fatalf("got %q", got)
	}
}

func TestEnabledPluginsAndHasHook(t *testing.T) {
	dir := t.TempDir()
	a := filepath.Join(dir, "a.json")
	b := filepath.Join(dir, "b.json")
	os.WriteFile(a, []byte(`{"enabledPlugins":{"session-index@wammy-plugins":true,"session-index-search@session-index":true,"other@m":true,"session-index@old":false}}`), 0o600)
	os.WriteFile(b, []byte(`{"enabledPlugins":{"session-index@wammy-plugins":true},"hooks":{"Stop":[{"hooks":[{"type":"command","command":"session-index ingest --stdin-hook"}]}]}}`), 0o600)
	got := EnabledPlugins(a, filepath.Join(dir, "missing.json"), b)
	if strings.Join(got, ",") != "session-index-search@session-index,session-index@wammy-plugins" {
		t.Fatalf("got %v", got)
	}
	if HasHook(a) || !HasHook(b) {
		t.Fatalf("HasHook a=%v b=%v", HasHook(a), HasHook(b))
	}
}

func TestPluginOptionReadsSavedValueReadOnly(t *testing.T) {
	dir := t.TempDir()
	user, proj, bad := filepath.Join(dir, "user.json"), filepath.Join(dir, "proj.json"), filepath.Join(dir, "bad.json")
	os.WriteFile(user, []byte(`{"pluginConfigs":{"session-index@m":{"options":{"preset":"lite"}},"other@m":{"options":{"preset":"full"}}}}`), 0o644)
	os.WriteFile(proj, []byte(`{"pluginConfigs":{"session-index@m2":{"options":{"preset":"standard"}}}}`), 0o644)
	os.WriteFile(bad, []byte(`{nope`), 0o644)
	before, _ := os.ReadFile(user)
	if got := PluginOption("preset", user); got != "lite" {
		t.Fatalf("user file: %q", got)
	}
	if got := PluginOption("preset", user, bad, filepath.Join(dir, "missing.json"), proj); got != "standard" {
		t.Fatalf("later file should win: %q", got)
	}
	if got := PluginOption("nothing", user); got != "" {
		t.Fatalf("%q", got)
	}
	if after, _ := os.ReadFile(user); string(after) != string(before) {
		t.Fatal("settings file changed")
	}
}
