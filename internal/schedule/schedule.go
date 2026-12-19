// Package schedule builds and applies the OS scheduler entry that runs
// `session-index catch-up` periodically: a launchd agent (macOS), a systemd
// user timer (Linux) or a scheduled task (Windows). Nothing here runs by
// itself; the install and remove commands call it. Commands go through a
// Runner so tests never reach launchctl, systemctl or schtasks.
package schedule

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

const (
	Label       = "io.github.wamra.session-index.catchup"
	UnitName    = "session-index-catchup"
	TaskName    = "session-index-catchup"
	MinInterval = 5 * time.Minute
	MaxInterval = 24 * time.Hour
)

// Spec says what to schedule.
type Spec struct {
	OS     string // runtime.GOOS value
	Binary string // absolute path of the session-index binary
	Home   string
	UID    int
	Every  time.Duration
	LogDir string // where the scheduler sends the process's own output (macOS)
}

// File is a file the install creates.
type File struct{ Path, Content string }

// Command is an external command. IgnoreError marks a best-effort step.
type Command struct {
	Name        string
	Args        []string
	IgnoreError bool
}

func (c Command) String() string {
	parts := []string{c.Name}
	for _, a := range c.Args {
		if a == "" || strings.ContainsAny(a, " \t\"'") {
			a = `"` + strings.ReplaceAll(a, `"`, `\"`) + `"`
		}
		parts = append(parts, a)
	}
	return strings.Join(parts, " ")
}

// Plan is everything an install or a remove does.
type Plan struct {
	OS          string
	Files       []File
	Install     []Command // after the files are written
	Remove      []Command // before the files are deleted
	AfterRemove []Command // after the files are deleted
	Cron        string    // Linux fallback when systemd --user is unavailable
}

// Runner runs an external command and returns its combined output.
type Runner interface {
	Run(name string, args ...string) (string, error)
}

func xmlEscape(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(s)
}

func secs(d time.Duration) int { return int(d / time.Second) }

// Build turns a Spec into a Plan without touching anything.
func Build(s Spec) (Plan, error) {
	if s.Every < MinInterval || s.Every > MaxInterval {
		return Plan{}, fmt.Errorf("--every %s is out of range (%s to %s)", s.Every, MinInterval, MaxInterval)
	}
	if s.Binary == "" {
		return Plan{}, errors.New("no binary path")
	}
	p := Plan{OS: s.OS}
	switch s.OS {
	case "darwin":
		plistPath := path.Join(s.Home, "Library", "LaunchAgents", Label+".plist")
		out := path.Join(s.LogDir, "catchup.stdout")
		plist := `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>` + Label + `</string>
	<key>ProgramArguments</key>
	<array>
		<string>` + xmlEscape(s.Binary) + `</string>
		<string>catch-up</string>
	</array>
	<key>StartInterval</key>
	<integer>` + fmt.Sprint(secs(s.Every)) + `</integer>
	<key>ProcessType</key>
	<string>Background</string>
	<key>LowPriorityIO</key>
	<true/>
	<key>Nice</key>
	<integer>10</integer>
	<key>StandardOutPath</key>
	<string>` + xmlEscape(out) + `</string>
	<key>StandardErrorPath</key>
	<string>` + xmlEscape(out) + `</string>
</dict>
</plist>
`
		p.Files = []File{{plistPath, plist}}
		dom := fmt.Sprintf("gui/%d", s.UID)
		p.Install = []Command{
			{"launchctl", []string{"bootout", dom + "/" + Label}, true},
			{"launchctl", []string{"bootstrap", dom, plistPath}, false},
		}
		p.Remove = []Command{{"launchctl", []string{"bootout", dom + "/" + Label}, true}}
	case "linux":
		dir := path.Join(s.Home, ".config", "systemd", "user")
		service := `[Unit]
Description=session-index catch-up (embed and summarize while the machine is idle)

[Service]
Type=oneshot
ExecStart="` + s.Binary + `" catch-up
Nice=10
IOSchedulingClass=idle
`
		timer := fmt.Sprintf(`[Unit]
Description=Run session-index catch-up periodically

[Timer]
OnBootSec=%ds
OnUnitInactiveSec=%ds

[Install]
WantedBy=timers.target
`, secs(s.Every), secs(s.Every))
		p.Files = []File{
			{path.Join(dir, UnitName+".service"), service},
			{path.Join(dir, UnitName+".timer"), timer},
		}
		p.Install = []Command{
			{"systemctl", []string{"--user", "daemon-reload"}, false},
			{"systemctl", []string{"--user", "enable", "--now", UnitName + ".timer"}, false},
		}
		p.Remove = []Command{{"systemctl", []string{"--user", "disable", "--now", UnitName + ".timer"}, true}}
		p.AfterRemove = []Command{{"systemctl", []string{"--user", "daemon-reload"}, true}}
		m := int(s.Every / time.Minute)
		sched := fmt.Sprintf("*/%d * * * *", m)
		if m >= 60 {
			sched = fmt.Sprintf("0 */%d * * *", m/60)
		}
		p.Cron = sched + " '" + s.Binary + "' catch-up"
	case "windows":
		p.Install = []Command{{"schtasks", []string{
			"/Create", "/TN", TaskName, "/SC", "MINUTE", "/MO", fmt.Sprint(int(s.Every / time.Minute)),
			"/TR", `"` + s.Binary + `" catch-up`, "/RL", "LIMITED", "/F",
		}, false}}
		p.Remove = []Command{{"schtasks", []string{"/Delete", "/TN", TaskName, "/F"}, false}}
	default:
		return Plan{}, fmt.Errorf("no scheduler support for %s", s.OS)
	}
	return p, nil
}

// Describe prints exactly what Install would write and run.
func Describe(p Plan, w io.Writer) {
	for _, f := range p.Files {
		fmt.Fprintf(w, "--- file %s\n%s", f.Path, f.Content)
		if !strings.HasSuffix(f.Content, "\n") {
			fmt.Fprintln(w)
		}
	}
	for _, c := range p.Install {
		fmt.Fprintf(w, "--- run %s\n", c)
	}
	if p.Cron != "" {
		fmt.Fprintf(w, "--- without systemd --user, nothing is installed; add this line with `crontab -e` instead:\n%s\n", p.Cron)
	}
}

// DescribeRemove prints exactly what Remove would run and delete.
func DescribeRemove(p Plan, w io.Writer) {
	for _, c := range p.Remove {
		fmt.Fprintf(w, "--- run %s\n", c)
	}
	for _, f := range p.Files {
		fmt.Fprintf(w, "--- delete %s\n", f.Path)
	}
	for _, c := range p.AfterRemove {
		fmt.Fprintf(w, "--- run %s\n", c)
	}
}

func run(r Runner, c Command, w io.Writer) error {
	fmt.Fprintf(w, "running %s\n", c)
	out, err := r.Run(c.Name, c.Args...)
	if err != nil && !c.IgnoreError {
		return fmt.Errorf("%s: %v: %s", c, err, strings.TrimSpace(out))
	}
	return nil
}

// Install writes the files (only when they differ) and runs the commands.
// Running it again leaves the same state. On Linux without a working
// `systemctl --user` it prints the crontab line and changes nothing.
func Install(p Plan, r Runner, w io.Writer) error {
	if p.OS == "linux" {
		if out, err := r.Run("systemctl", "--user", "show-environment"); err != nil {
			fmt.Fprintf(w, "systemd --user is unavailable (%v %s); nothing was changed.\nAdd this line with `crontab -e` to schedule the catch-up:\n%s\n", err, strings.TrimSpace(out), p.Cron)
			return nil
		}
	}
	for _, f := range p.Files {
		hp := filepath.FromSlash(f.Path) // plans use their target OS's separators; the host path is made here
		if old, err := os.ReadFile(hp); err == nil && string(old) == f.Content {
			fmt.Fprintf(w, "unchanged %s\n", hp)
			continue
		}
		if err := os.MkdirAll(filepath.Dir(hp), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(hp, []byte(f.Content), 0o644); err != nil {
			return err
		}
		fmt.Fprintf(w, "wrote %s\n", hp)
	}
	for _, c := range p.Install {
		if err := run(r, c, w); err != nil {
			return err
		}
	}
	return nil
}

// Remove undoes Install and says what it removed.
func Remove(p Plan, r Runner, w io.Writer) error {
	removed := false
	for _, c := range p.Remove {
		fmt.Fprintf(w, "running %s\n", c)
		out, err := r.Run(c.Name, c.Args...)
		if p.OS == "windows" {
			if err == nil {
				fmt.Fprintf(w, "removed scheduled task %s\n", TaskName)
				removed = true
			} else {
				fmt.Fprintf(w, "scheduled task %s not deleted (%v: %s)\n", TaskName, err, strings.TrimSpace(out))
			}
		}
	}
	for _, f := range p.Files {
		hp := filepath.FromSlash(f.Path)
		if err := os.Remove(hp); err == nil {
			fmt.Fprintf(w, "removed %s\n", hp)
			removed = true
		} else if !os.IsNotExist(err) {
			return err
		}
	}
	for _, c := range p.AfterRemove {
		fmt.Fprintf(w, "running %s\n", c)
		r.Run(c.Name, c.Args...)
	}
	if !removed {
		fmt.Fprintln(w, "nothing to remove: no catch-up schedule entry of this tool was found")
	}
	return nil
}

// LooksTemporary reports a binary path in a temp or build-cache folder, which
// a scheduler entry must not point at (it disappears or is replaced).
func LooksTemporary(path, tmpDir string) bool {
	p := strings.ToLower(strings.ReplaceAll(path, `\`, "/"))
	for _, pre := range []string{"/tmp/", "/private/tmp/", "/var/tmp/", "/private/var/tmp/", "/var/folders/"} {
		if strings.HasPrefix(p, pre) {
			return true
		}
	}
	if t := strings.ToLower(strings.ReplaceAll(tmpDir, `\`, "/")); t != "" && strings.HasPrefix(p, strings.TrimSuffix(t, "/")+"/") {
		return true
	}
	return strings.Contains(p, "/go-build") || strings.Contains(p, "/appdata/local/temp/")
}
