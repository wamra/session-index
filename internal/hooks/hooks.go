// Package hooks parses Claude Code hook stdin and reads (never writes) the
// Claude Code settings to detect the plugin and hooks left by older install routes.
package hooks

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// HookInput is the subset of the hook JSON object that session-index uses.
type HookInput struct {
	SessionID      string `json:"session_id"`
	TranscriptPath string `json:"transcript_path"`
	HookEventName  string `json:"hook_event_name"`
}

// ParseStdin decodes exactly one JSON value from r (it does not read to EOF).
func ParseStdin(r io.Reader) (HookInput, error) {
	var in HookInput
	if err := json.NewDecoder(r).Decode(&in); err != nil {
		return HookInput{}, fmt.Errorf("hook input: %w", err)
	}
	if in.TranscriptPath == "" {
		return HookInput{}, errors.New("hook input: missing transcript_path")
	}
	return in, nil
}

// Events are the hook events that receive the ingest hook.
var Events = []string{"Stop", "SubagentStop", "SessionEnd"}

// Markers identify our entries in existing commands.
var Markers = []string{"session-index ingest", "session-archive ingest", "ingest --stdin-hook"}

func hasMarker(list []any) bool {
	for _, e := range list {
		em, _ := e.(map[string]any)
		hs, _ := em["hooks"].([]any)
		for _, h := range hs {
			hm, _ := h.(map[string]any)
			c, _ := hm["command"].(string)
			for _, m := range Markers {
				if strings.Contains(c, m) {
					return true
				}
			}
		}
	}
	return false
}

// HasHook reports whether settingsPath contains our ingest hook in any event.
func HasHook(settingsPath string) bool {
	b, err := os.ReadFile(settingsPath)
	if err != nil {
		return false
	}
	var root struct {
		Hooks map[string][]any `json:"hooks"`
	}
	if json.Unmarshal(b, &root) != nil {
		return false
	}
	for _, ev := range Events {
		if hasMarker(root.Hooks[ev]) {
			return true
		}
	}
	return false
}

// PluginPrefix starts the key of the session-index plugin in enabledPlugins
// ("session-index@<marketplace>").
const PluginPrefix = "session-index@"

// PluginEnabled reports whether any of the settings files enables the
// session-index plugin. The plugin registers the same ingest hook, so with it
// enabled the hooks must not also be written to settings.json.
func PluginEnabled(settingsPaths ...string) bool {
	for _, sp := range settingsPaths {
		b, err := os.ReadFile(sp)
		if err != nil {
			continue
		}
		var root struct {
			Enabled map[string]any `json:"enabledPlugins"`
		}
		if json.Unmarshal(b, &root) != nil {
			continue
		}
		for k, v := range root.Enabled {
			if on, _ := v.(bool); on && strings.HasPrefix(k, PluginPrefix) {
				return true
			}
		}
	}
	return false
}

// PluginInstallPath returns the install directory of the enabled
// session-index plugin as recorded in plugins/installed_plugins.json next to
// settingsPath, or "" when it is not recorded.
func PluginInstallPath(settingsPath string) string {
	b, err := os.ReadFile(filepath.Join(filepath.Dir(settingsPath), "plugins", "installed_plugins.json"))
	if err != nil {
		return ""
	}
	var root struct {
		Plugins map[string][]struct {
			InstallPath string `json:"installPath"`
		} `json:"plugins"`
	}
	if json.Unmarshal(b, &root) != nil {
		return ""
	}
	for k, v := range root.Plugins {
		if strings.HasPrefix(k, PluginPrefix) && len(v) > 0 && v[0].InstallPath != "" {
			return v[0].InstallPath
		}
	}
	return ""
}

// EnabledPlugins returns the enabledPlugins keys that belong to session-index
// (the name starts with "session-index") and are set to true in any of the
// settings files, in file order without repeats.
func EnabledPlugins(settingsPaths ...string) []string {
	var out []string
	seen := map[string]bool{}
	for _, sp := range settingsPaths {
		b, err := os.ReadFile(sp)
		if err != nil {
			continue
		}
		var root struct {
			Enabled map[string]any `json:"enabledPlugins"`
		}
		if json.Unmarshal(b, &root) != nil {
			continue
		}
		var keys []string
		for k, v := range root.Enabled {
			if on, _ := v.(bool); on && strings.HasPrefix(k, "session-index") && !seen[k] {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		for _, k := range keys {
			seen[k] = true
			out = append(out, k)
		}
	}
	return out
}

// PluginOption returns the value the user saved for a session-index plugin
// option in the "pluginConfigs" of the settings files (later files override
// earlier ones), or "" when none is saved. The entry is keyed by the plugin id
// ("session-index@<marketplace>"; the marketplace is not known here, so any key
// with that prefix, or plain "session-index", counts). It only reads: a missing
// or malformed file is skipped.
func PluginOption(name string, settingsPaths ...string) string {
	val := ""
	for _, sp := range settingsPaths {
		b, err := os.ReadFile(sp)
		if err != nil {
			continue
		}
		var root struct {
			Configs map[string]struct {
				Options map[string]any `json:"options"`
			} `json:"pluginConfigs"`
		}
		if json.Unmarshal(b, &root) != nil {
			continue
		}
		keys := make([]string, 0, len(root.Configs))
		for k := range root.Configs {
			if k == "session-index" || strings.HasPrefix(k, PluginPrefix) {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		for _, k := range keys {
			if v, ok := root.Configs[k].Options[name].(string); ok && strings.TrimSpace(v) != "" {
				val = v
			}
		}
	}
	return val
}
