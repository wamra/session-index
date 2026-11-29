package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/wamra/session-index/internal/hooks"
)

// The plugin is installed and removed only through Claude Code's plugin
// lifecycle. These are the documented commands the doctor prints.
const (
	pluginID         = "session-index@wammy-plugins"
	marketplaceAdd   = "claude plugin marketplace add wamra/wammy-plugins"
	pluginInstallCmd = "claude plugin install " + pluginID
)

// Skill folders and the agent file that older install routes wrote into the
// Claude Code profile folder; the plugin now provides them.
var legacySkills = []string{"session-search", "usage-report", "usage-dashboard", "model-efficiency", "session-cost"}
var legacyAgents = []string{"session-searcher"}

// launchdSweepLabel is the label of the optional LaunchAgent that an older
// build could write.
const launchdSweepLabel = "com.wamra.session-archive.sweep"

// pluginSettingsFiles lists the settings files that can enable a plugin: the
// given user settings plus the project and local settings of the current directory.
func pluginSettingsFiles(user string) []string {
	files := []string{user}
	if wd, err := os.Getwd(); err == nil {
		files = append(files, filepath.Join(wd, ".claude", "settings.json"), filepath.Join(wd, ".claude", "settings.local.json"))
	}
	return files
}

// doctorLegacy reports, read-only, how the hooks reach Claude Code and what
// older install routes left behind. It never writes to ~/.claude: it prints the
// documented commands that remove each leftover. It returns false when the
// archive hooks are missing or doubled.
func doctorLegacy(settingsPath string, out io.Writer) bool {
	ok := true
	files := pluginSettingsFiles(settingsPath)
	enabled := hooks.EnabledPlugins(files...)
	var current, old []string
	for _, k := range enabled {
		if k == pluginID {
			current = append(current, k)
		} else {
			old = append(old, k)
		}
	}
	settingsHooks := hooks.HasHook(settingsPath)
	switch {
	case len(current) > 0 && settingsHooks:
		ok = false
		fmt.Fprintf(out, "WARNING: hooks: the plugin %s is enabled AND %s has the ingest hooks, so every event runs twice; remove the three entries (Stop, SubagentStop, SessionEnd) from that file by hand. Uninstalling a plugin does not touch settings.json.\n", pluginID, settingsPath)
	case len(current) > 0:
		fmt.Fprintf(out, "hooks: provided by the plugin %s\n", pluginID)
	case settingsHooks:
		ok = false
		fmt.Fprintf(out, "WARNING: hooks: found only in %s (an old install route). Move to the plugin:\n  %s\n  %s\nthen remove the three ingest entries (Stop, SubagentStop, SessionEnd) from that file by hand.\n", settingsPath, marketplaceAdd, pluginInstallCmd)
	default:
		ok = false
		fmt.Fprintf(out, "hooks: NOT installed. Install the plugin:\n  %s\n  %s\n", marketplaceAdd, pluginInstallCmd)
	}
	for _, k := range old {
		ok = false
		fmt.Fprintf(out, "WARNING: plugin %s is enabled from an older marketplace. Move to %s:\n  claude plugin uninstall %s\n  %s\n  %s\n", k, pluginID, k, marketplaceAdd, pluginInstallCmd)
	}
	var leftovers []string
	for _, n := range legacySkills {
		if p := filepath.Join(claudeDir(), "skills", n, "SKILL.md"); fileExists(p) {
			leftovers = append(leftovers, filepath.Dir(p))
		}
	}
	for _, n := range legacyAgents {
		if p := filepath.Join(claudeDir(), "agents", n+".md"); fileExists(p) {
			leftovers = append(leftovers, p)
		}
	}
	if len(leftovers) > 0 {
		ok = false
		fmt.Fprintf(out, "WARNING: skill and agent copies from an older install route sit in %s; the plugin provides them, so delete these by hand:\n  %s\n", claudeDir(), strings.Join(leftovers, "\n  "))
	}
	if pp := filepath.Join(homeDir(), "Library", "LaunchAgents", launchdSweepLabel+".plist"); fileExists(pp) {
		ok = false
		fmt.Fprintf(out, "WARNING: a LaunchAgent from an older build is present: %s\n  launchctl bootout gui/$(id -u) %s\nthen delete the file by hand.\n", pp, pp)
	}
	return ok
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}
