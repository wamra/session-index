package main

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/wamra/session-index/agents"
	"github.com/wamra/session-index/internal/hooks"
	"github.com/wamra/session-index/internal/launchd"
	"github.com/wamra/session-index/internal/paths"
	"github.com/wamra/session-index/skills"
)

func cmdInstallHooks(args []string, out, errw io.Writer) int {
	fs := newFlags("install-hooks", errw)
	settings := fs.String("settings", settingsPathDefault(), "Claude Code settings.json")
	useLaunchd := fs.Bool("launchd", false, "also write the optional launchd sweep plist (off by default; see docs/REFERENCE.md)")
	interval := fs.Int("interval-min", 10, "launchd sweep interval in minutes (only with --launchd)")
	dry := fs.Bool("dry-run", false, "print the resulting settings JSON; write nothing")
	skill := fs.Bool("skill", false, "also install the session-search and usage skills into this profile's skills dir")
	agent := fs.Bool("agent", false, "also install the session-searcher agent into this profile's agents dir")
	force := fs.Bool("force", false, "write the hooks even though the session-index plugin is enabled (they would run twice)")
	skillAll := fs.Bool("skill-all-profiles", false, "also install the session-search and usage skills into every profile's skills dir")
	if _, err := parseInterspersed(fs, args); err != nil {
		return 2
	}
	if !*force && hooks.PluginEnabled(pluginSettingsFiles(*settings)...) {
		fmt.Fprintln(errw, "install-hooks: the session-index plugin is enabled and already provides the hooks, skills and agent; "+
			"installing them again would run every hook twice. Manage it with /plugin (or `claude plugin update|disable|uninstall session-index@<marketplace>`). "+
			"Use --force only to install without the plugin's copy.")
		return 1
	}
	bin, err := binaryPath()
	if err != nil {
		fmt.Fprintf(errw, "install-hooks: %v\n", err)
		return 1
	}
	if *dry {
		b, changed, err := hooks.Render(*settings, bin)
		if err != nil {
			fmt.Fprintf(errw, "install-hooks: %v\n", err)
			return 1
		}
		fmt.Fprint(out, string(b))
		msg := "dry run: settings would change: %v"
		if *useLaunchd {
			msg += "; launchd plist would be written to " + plistPathDefault()
		}
		fmt.Fprintf(errw, msg+"\n", changed)
		if *skill || *skillAll {
			for _, d := range skillDirs(*skillAll) {
				fmt.Fprintf(errw, "dry run: skills would be written to %s\n", filepath.Join(d, "skills"))
			}
		}
		if *agent {
			fmt.Fprintf(errw, "dry run: agents would be written to %s\n", filepath.Join(skillDirs(false)[0], "agents"))
		}
		return 0
	}
	changed, err := hooks.Install(*settings, bin, false)
	if err != nil {
		fmt.Fprintf(errw, "install-hooks: %v\n", err)
		return 1
	}
	if changed {
		fmt.Fprintf(out, "hooks added to %s\n", *settings)
	} else {
		fmt.Fprintf(out, "hooks already present in %s\n", *settings)
	}
	if *skill || *skillAll {
		for _, d := range skillDirs(*skillAll) {
			if err := installSkill(d); err != nil {
				fmt.Fprintf(errw, "install-hooks: skill: %v\n", err)
				return 1
			}
			for _, n := range skills.Names() {
				fmt.Fprintf(out, "skill installed: %s\n", skillFile(d, n))
			}
		}
	}
	if *agent {
		d := skillDirs(false)[0]
		if err := installAgents(d); err != nil {
			fmt.Fprintf(errw, "install-hooks: agent: %v\n", err)
			return 1
		}
		for _, n := range agents.Names() {
			fmt.Fprintf(out, "agent installed: %s\n", agentFile(d, n))
		}
	}
	if !*useLaunchd {
		return 0
	}
	pp := plistPathDefault()
	if err := launchd.Write(pp, bin, *interval); err != nil {
		fmt.Fprintf(errw, "install-hooks: %v\n", err)
		return 1
	}
	fmt.Fprintf(out, "wrote %s\nto load it run:\n  launchctl bootstrap gui/$(id -u) %s\n", pp, filepath.Clean(pp))
	return 0
}

func skillFile(profileDir, name string) string {
	return filepath.Join(profileDir, "skills", name, "SKILL.md")
}

// skillDirs lists the profile directories that receive the skill: the own
// ~/.claude (resolved) and, with all, every directory under the profiles dir.
func skillDirs(all bool) []string {
	own := claudeDir()
	if r, err := filepath.EvalSymlinks(own); err == nil {
		own = r
	}
	dirs := []string{own}
	if all {
		if _, pdir := ownProfile(); pdir != "" {
			for _, p := range paths.ProfileDirs(pdir) {
				if p.Path != own {
					dirs = append(dirs, p.Path)
				}
			}
		}
	}
	return dirs
}

// installSkill writes every embedded skill into profileDir/skills.
func installSkill(profileDir string) error {
	for name, body := range skills.All() {
		f := skillFile(profileDir, name)
		if err := writeIfChanged(f, body); err != nil {
			return err
		}
	}
	return nil
}

func agentFile(profileDir, name string) string {
	return filepath.Join(profileDir, "agents", name+".md")
}

// installAgents writes every embedded agent into profileDir/agents.
func installAgents(profileDir string) error {
	for name, body := range agents.All() {
		f := agentFile(profileDir, name)
		if err := writeIfChanged(f, body); err != nil {
			return err
		}
	}
	return nil
}

// writeIfChanged writes body to f unless f already holds exactly body, so a
// repeated install leaves the files (and their sync state) untouched.
func writeIfChanged(f string, body []byte) error {
	if cur, err := os.ReadFile(f); err == nil && bytes.Equal(cur, body) {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
		return err
	}
	return os.WriteFile(f, body, 0o644)
}

// pluginSettingsFiles lists the settings files that can enable a plugin: the
// given user settings plus the project and local settings of the current directory.
func pluginSettingsFiles(user string) []string {
	files := []string{user}
	if wd, err := os.Getwd(); err == nil {
		files = append(files, filepath.Join(wd, ".claude", "settings.json"), filepath.Join(wd, ".claude", "settings.local.json"))
	}
	return files
}
