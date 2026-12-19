package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wamra/session-index/internal/schedule"
)

type recRunner struct {
	calls []string
	fail  string
}

func (r *recRunner) Run(name string, args ...string) (string, error) {
	c := name + " " + strings.Join(args, " ")
	r.calls = append(r.calls, c)
	if r.fail != "" && strings.HasPrefix(c, r.fail) {
		return "", errors.New("fake failure")
	}
	return "", nil
}

func givenScheduleSeams(t *testing.T, goos, bin string) (*recRunner, string) {
	t.Helper()
	home := t.TempDir()
	setHome(t, home)
	t.Setenv("SESSION_INDEX_DB", filepath.Join(home, "arch", "archive.sqlite"))
	t.Setenv("SESSION_INDEX_ROOT", filepath.Join(home, "proj"))
	rr := &recRunner{}
	oo, or, oe, ou := scheduleGOOS, scheduleRunner, scheduleExecutable, scheduleUID
	scheduleGOOS, scheduleRunner = goos, rr
	scheduleExecutable = func() (string, error) { return bin, nil }
	scheduleUID = func() int { return 501 }
	t.Cleanup(func() { scheduleGOOS, scheduleRunner, scheduleExecutable, scheduleUID = oo, or, oe, ou })
	return rr, home
}

func TestInstallScheduleDryRunPerOS(t *testing.T) {
	for goos, want := range map[string][]string{
		"darwin":  {"io.github.wamra.session-index.catchup.plist", "<integer>1800</integer>", "launchctl bootstrap gui/501"},
		"linux":   {"session-index-catchup.timer", "OnUnitInactiveSec=1800s", "IOSchedulingClass=idle", "systemctl --user enable --now session-index-catchup.timer", "crontab"},
		"windows": {"schtasks /Create /TN session-index-catchup /SC MINUTE /MO 30", "/RL LIMITED"},
	} {
		t.Run(goos, func(t *testing.T) {
			bin := "/opt/si/session-index"
			if goos == "windows" {
				bin = `C:\si\session-index.exe`
			}
			rr, home := givenScheduleSeams(t, goos, bin)
			code, out, e := runCLI(t, "install-schedule", "--dry-run")
			if code != 0 {
				t.Fatalf("%d %s %s", code, out, e)
			}
			for _, w := range want {
				if !strings.Contains(out, w) {
					t.Errorf("lacks %q:\n%s", w, out)
				}
			}
			if len(rr.calls) != 0 {
				t.Fatalf("dry run ran %v", rr.calls)
			}
			if es, _ := os.ReadDir(home); len(es) != 0 {
				t.Fatalf("dry run touched the home folder: %v", es)
			}
			t.Logf("---- install-schedule --dry-run (%s)\n%s", goos, out)
		})
	}
}

func TestInstallAndRemoveScheduleDarwin(t *testing.T) {
	rr, home := givenScheduleSeams(t, "darwin", "/opt/si/session-index")
	for i := 0; i < 2; i++ {
		code, out, e := runCLI(t, "install-schedule", "--every", "15m")
		if code != 0 || !strings.Contains(out, "about to") {
			t.Fatalf("%d %s %s", code, out, e)
		}
	}
	plist := filepath.Join(home, "Library", "LaunchAgents", schedule.Label+".plist")
	b, err := os.ReadFile(plist)
	if err != nil || !strings.Contains(string(b), "<integer>900</integer>") {
		t.Fatalf("%v %s", err, b)
	}
	code, out, _ := runCLI(t, "remove-schedule")
	if code != 0 || !strings.Contains(out, "removed "+plist) {
		t.Fatalf("%d %s", code, out)
	}
	if _, err := os.Stat(plist); !os.IsNotExist(err) {
		t.Fatal("plist left")
	}
	if len(rr.calls) == 0 || !strings.HasPrefix(rr.calls[0], "launchctl bootout") {
		t.Fatalf("%v", rr.calls)
	}
}

func TestInstallScheduleRefusesTempBinary(t *testing.T) {
	_, home := givenScheduleSeams(t, "darwin", "/private/tmp/build/session-index")
	code, _, e := runCLI(t, "install-schedule")
	if code != 1 || !strings.Contains(e, "--allow-temp") {
		t.Fatalf("%d %s", code, e)
	}
	if es, _ := os.ReadDir(home); len(es) != 0 {
		t.Fatalf("touched %v", es)
	}
	if code, _, _ := runCLI(t, "install-schedule", "--allow-temp", "--dry-run"); code != 0 {
		t.Fatal(code)
	}
}

func TestInstallScheduleRequiresFlagForCloudPathsOnMac(t *testing.T) {
	rr, home := givenScheduleSeams(t, "darwin", "/opt/si/session-index")
	cloud := filepath.Join(home, "Library", "CloudStorage", "OneDrive-X", "archive")
	t.Setenv("SESSION_INDEX_DB", filepath.Join(cloud, "archive.sqlite"))
	code, _, e := runCLI(t, "install-schedule")
	if code != 1 || !strings.Contains(e, "--allow-cloud-paths") || !strings.Contains(e, "consent") {
		t.Fatalf("%d %s", code, e)
	}
	if len(rr.calls) != 0 {
		t.Fatal(rr.calls)
	}
	if code, _, e := runCLI(t, "install-schedule", "--allow-cloud-paths", "--dry-run"); code != 0 {
		t.Fatalf("%d %s", code, e)
	}
	// the same path is no problem elsewhere
	scheduleGOOS = "linux"
	if code, _, e := runCLI(t, "install-schedule", "--dry-run"); code != 0 {
		t.Fatalf("%d %s", code, e)
	}
}

func TestInstallScheduleFailureIsAnError(t *testing.T) {
	rr, _ := givenScheduleSeams(t, "darwin", "/opt/si/session-index")
	rr.fail = "launchctl bootstrap"
	code, _, e := runCLI(t, "install-schedule")
	if code != 1 || !strings.Contains(e, "fake failure") {
		t.Fatalf("%d %s", code, e)
	}
}

func TestScheduleUsageErrors(t *testing.T) {
	givenScheduleSeams(t, "darwin", "/opt/si/session-index")
	for _, a := range [][]string{{"install-schedule", "x"}, {"install-schedule", "--every", "1m"}, {"remove-schedule", "x"}} {
		if code, _, _ := runCLI(t, a...); code != 2 {
			t.Errorf("%v: %d", a, code)
		}
	}
}
