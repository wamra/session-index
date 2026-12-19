package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/wamra/session-index/internal/schedule"
)

// Seams: tests replace them so no scheduler is ever called for real.
var (
	scheduleGOOS                       = runtime.GOOS
	scheduleRunner     schedule.Runner = schedule.ExecRunner{}
	scheduleExecutable                 = os.Executable
	scheduleUID                        = os.Getuid
)

// macCloudPath reports a path through ~/Library/CloudStorage or
// ~/Library/Mobile Documents, where a background process waits for a consent
// prompt (TCC) that nobody can answer.
func macCloudPath(path string) bool {
	p := path
	if r, err := filepath.EvalSymlinks(path); err == nil {
		p = r
	} else if r, err := filepath.EvalSymlinks(filepath.Dir(path)); err == nil {
		p = filepath.Join(r, filepath.Base(path))
	}
	parts := strings.FieldsFunc(p, func(r rune) bool { return r == '/' || r == '\\' })
	for i := 0; i+1 < len(parts); i++ {
		if parts[i] == "Library" && (parts[i+1] == "CloudStorage" || parts[i+1] == "Mobile Documents") {
			return true
		}
	}
	return false
}

func scheduleSpec(every time.Duration) (schedule.Spec, error) {
	exe, err := scheduleExecutable()
	if err != nil {
		return schedule.Spec{}, fmt.Errorf("cannot find this binary: %v", err)
	}
	if abs, err := filepath.Abs(exe); err == nil && !strings.HasPrefix(exe, "/") && !strings.Contains(exe, ":\\") {
		exe = abs
	}
	return schedule.Spec{OS: scheduleGOOS, Binary: exe, Home: homeDir(), UID: scheduleUID(), Every: every, LogDir: filepath.Dir(dbPath())}, nil
}

func cmdInstallSchedule(args []string, out, errw io.Writer) int {
	fs := newFlags("install-schedule", errw)
	every := fs.Duration("every", 30*time.Minute, "how often the scheduler starts catch-up (5m to 24h)")
	dry := fs.Bool("dry-run", false, "print the files and commands; change nothing")
	allowTemp := fs.Bool("allow-temp", false, "allow a binary in a temp or build folder")
	allowCloud := fs.Bool("allow-cloud-paths", false, "macOS: allow an archive or transcripts folder under CloudStorage or Mobile Documents")
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return 2
	}
	if len(pos) > 0 || *every < schedule.MinInterval || *every > schedule.MaxInterval {
		fmt.Fprintf(errw, "install-schedule: usage: install-schedule [--every 30m (%s to %s)] [--dry-run] [--allow-temp] [--allow-cloud-paths]\n", schedule.MinInterval, schedule.MaxInterval)
		return 2
	}
	spec, err := scheduleSpec(*every)
	if err != nil {
		fmt.Fprintf(errw, "install-schedule: %v\n", err)
		return 1
	}
	plan, err := schedule.Build(spec)
	if err != nil {
		fmt.Fprintf(errw, "install-schedule: %v\n", err)
		return 1
	}
	if schedule.LooksTemporary(spec.Binary, os.TempDir()) && !*allowTemp {
		fmt.Fprintf(errw, "install-schedule: %s looks like a temp or build folder; a scheduler entry pointing there breaks when it is cleaned. Install the binary first, or pass --allow-temp.\n", spec.Binary)
		return 1
	}
	if spec.OS == "darwin" && !*allowCloud {
		for _, p := range []string{dbPath(), defaultRoot()} {
			if macCloudPath(p) {
				fmt.Fprintf(errw, "install-schedule: %s is under a cloud-synced folder (Library/CloudStorage or Library/Mobile Documents). On macOS a background job that reads there waits on a consent prompt (TCC) that nobody can click, so it hangs. Move the archive and transcripts out of it, or pass --allow-cloud-paths if you have granted the binary access and accept the risk.\n", p)
				return 1
			}
		}
	}
	if *dry {
		fmt.Fprintf(out, "install-schedule (dry run: nothing is changed), every %s, running %s catch-up\n", *every, spec.Binary)
		schedule.Describe(plan, out)
		return 0
	}
	fmt.Fprintf(out, "about to schedule `%s catch-up` every %s (%s); it runs only when the idle gate is open\n", spec.Binary, *every, spec.OS)
	if spec.OS == "darwin" {
		_ = os.MkdirAll(spec.LogDir, 0o755)
	}
	if err := schedule.Install(plan, scheduleRunner, out); err != nil {
		fmt.Fprintf(errw, "install-schedule: %v\n", err)
		return 1
	}
	fmt.Fprintf(out, "done. Undo with `session-index remove-schedule`. If the binary moves (a plugin update changes its folder), run install-schedule again.\n")
	return 0
}

func cmdRemoveSchedule(args []string, out, errw io.Writer) int {
	fs := newFlags("remove-schedule", errw)
	dry := fs.Bool("dry-run", false, "print what would be removed; change nothing")
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return 2
	}
	if len(pos) > 0 {
		fmt.Fprintln(errw, "remove-schedule: usage: remove-schedule [--dry-run]")
		return 2
	}
	spec, err := scheduleSpec(30 * time.Minute)
	if err != nil {
		fmt.Fprintf(errw, "remove-schedule: %v\n", err)
		return 1
	}
	plan, err := schedule.Build(spec)
	if err != nil {
		fmt.Fprintf(errw, "remove-schedule: %v\n", err)
		return 1
	}
	if *dry {
		fmt.Fprintln(out, "remove-schedule (dry run: nothing is changed)")
		schedule.DescribeRemove(plan, out)
		return 0
	}
	if err := schedule.Remove(plan, scheduleRunner, out); err != nil {
		fmt.Fprintf(errw, "remove-schedule: %v\n", err)
		return 1
	}
	return 0
}

// registerCatchUp adds the catch-up commands (kept out of main.go's table).
func registerCatchUp(m map[string]command) {
	m["catch-up"] = command{cmdCatchUp, "catch-up [--budget 30m] [--max-load 0.7] [--force] [--dry-run]"}
	m["install-schedule"] = command{cmdInstallSchedule, "install-schedule [--every 30m] [--dry-run] [--allow-temp] [--allow-cloud-paths]"}
	m["remove-schedule"] = command{cmdRemoveSchedule, "remove-schedule [--dry-run]"}
}
