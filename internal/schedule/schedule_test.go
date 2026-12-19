package schedule

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type fakeRunner struct {
	calls []string
	fail  map[string]error
	out   map[string]string
}

func (f *fakeRunner) Run(name string, args ...string) (string, error) {
	c := name + " " + strings.Join(args, " ")
	f.calls = append(f.calls, c)
	for k, e := range f.fail {
		if strings.HasPrefix(c, k) {
			return f.out[k], e
		}
	}
	return "", nil
}

func spec(os_ string, home string) Spec {
	b := "/opt/si/session-index"
	if os_ == "windows" {
		b = `C:\Program Files\si\session-index.exe`
	}
	return Spec{OS: os_, Binary: b, Home: home, UID: 501, Every: 30 * time.Minute, LogDir: "/data/archive"}
}

func TestBuildDarwin(t *testing.T) {
	p, err := Build(spec("darwin", "/Users/x"))
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Files) != 1 || p.Files[0].Path != "/Users/x/Library/LaunchAgents/io.github.wamra.session-index.catchup.plist" {
		t.Fatalf("%+v", p.Files)
	}
	c := p.Files[0].Content
	for _, w := range []string{
		"<string>io.github.wamra.session-index.catchup</string>",
		"<string>/opt/si/session-index</string>", "<string>catch-up</string>",
		"<key>StartInterval</key>\n\t<integer>1800</integer>",
		"<key>ProcessType</key>\n\t<string>Background</string>",
		"<key>LowPriorityIO</key>\n\t<true/>",
		"<key>Nice</key>\n\t<integer>10</integer>",
		"<string>/data/archive/catchup.stdout</string>",
	} {
		if !strings.Contains(c, w) {
			t.Errorf("plist lacks %q:\n%s", w, c)
		}
	}
	if strings.Contains(c, "RunAtLoad") {
		t.Error("must not run at load")
	}
	want := []string{
		"launchctl bootout gui/501/io.github.wamra.session-index.catchup",
		"launchctl bootstrap gui/501 /Users/x/Library/LaunchAgents/io.github.wamra.session-index.catchup.plist",
	}
	for i, w := range want {
		if got := p.Install[i].String(); got != w {
			t.Errorf("install[%d] = %q, want %q", i, got, w)
		}
	}
	if !p.Install[0].IgnoreError || p.Install[1].IgnoreError {
		t.Error("bootout is best effort, bootstrap is not")
	}
}

func TestPlistEscapesPath(t *testing.T) {
	s := spec("darwin", "/Users/x")
	s.Binary = "/opt/a&b <c>/session-index"
	p, _ := Build(s)
	if !strings.Contains(p.Files[0].Content, "/opt/a&amp;b &lt;c&gt;/session-index") {
		t.Fatal(p.Files[0].Content)
	}
}

func TestBuildLinux(t *testing.T) {
	p, err := Build(spec("linux", "/home/x"))
	if err != nil {
		t.Fatal(err)
	}
	m := map[string]string{}
	for _, f := range p.Files {
		m[f.Path] = f.Content
	}
	svc := m["/home/x/.config/systemd/user/session-index-catchup.service"]
	tim := m["/home/x/.config/systemd/user/session-index-catchup.timer"]
	for _, w := range []string{"ExecStart=\"/opt/si/session-index\" catch-up", "Nice=10", "IOSchedulingClass=idle", "Type=oneshot"} {
		if !strings.Contains(svc, w) {
			t.Errorf("service lacks %q:\n%s", w, svc)
		}
	}
	for _, w := range []string{"OnBootSec=1800s", "OnUnitInactiveSec=1800s", "WantedBy=timers.target", "Persistent"} {
		if w == "Persistent" {
			if strings.Contains(tim, w) {
				t.Error("Persistent would run missed ticks at once")
			}
			continue
		}
		if !strings.Contains(tim, w) {
			t.Errorf("timer lacks %q:\n%s", w, tim)
		}
	}
	got := []string{}
	for _, c := range p.Install {
		got = append(got, c.String())
	}
	want := "systemctl --user daemon-reload|systemctl --user enable --now session-index-catchup.timer"
	if strings.Join(got, "|") != want {
		t.Fatalf("%v", got)
	}
	if p.Cron != "*/30 * * * * '/opt/si/session-index' catch-up" {
		t.Fatalf("cron %q", p.Cron)
	}
}

func TestBuildWindows(t *testing.T) {
	p, err := Build(spec("windows", `C:\Users\x`))
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Files) != 0 || len(p.Install) != 1 || len(p.Remove) != 1 {
		t.Fatalf("%+v", p)
	}
	a := p.Install[0].Args
	want := []string{"/Create", "/TN", "session-index-catchup", "/SC", "MINUTE", "/MO", "30", "/TR", `"C:\Program Files\si\session-index.exe" catch-up`, "/RL", "LIMITED", "/F"}
	if strings.Join(a, "\x00") != strings.Join(want, "\x00") || p.Install[0].Name != "schtasks" {
		t.Fatalf("%q", a)
	}
	if got := p.Remove[0].String(); got != "schtasks /Delete /TN session-index-catchup /F" {
		t.Fatal(got)
	}
}

func TestEveryBounds(t *testing.T) {
	for _, d := range []time.Duration{0, time.Minute, 4 * time.Minute, 25 * time.Hour} {
		s := spec("darwin", "/h")
		s.Every = d
		if _, err := Build(s); err == nil {
			t.Errorf("%s accepted", d)
		}
	}
	if _, err := Build(spec("plan9", "/h")); err == nil {
		t.Error("unknown os accepted")
	}
}

func TestInstallIdempotentAndRemoveCleansDarwin(t *testing.T) {
	home := t.TempDir()
	p, _ := Build(spec("darwin", home))
	r := &fakeRunner{}
	var out strings.Builder
	for i := 0; i < 2; i++ {
		if err := Install(p, r, &out); err != nil {
			t.Fatal(err)
		}
	}
	b, err := os.ReadFile(p.Files[0].Path)
	if err != nil || string(b) != p.Files[0].Content {
		t.Fatalf("plist not written: %v", err)
	}
	if n := strings.Count(strings.Join(r.calls, "\n"), "bootstrap"); n != 2 {
		t.Fatalf("each install bootstraps (after a bootout): %v", r.calls)
	}
	r.calls = nil
	out.Reset()
	if err := Remove(p, r, &out); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p.Files[0].Path); !os.IsNotExist(err) {
		t.Fatal("plist still there")
	}
	if !strings.Contains(out.String(), "removed "+filepath.FromSlash(p.Files[0].Path)) || len(r.calls) != 1 || !strings.HasPrefix(r.calls[0], "launchctl bootout") {
		t.Fatalf("%q %v", out.String(), r.calls)
	}
	out.Reset()
	Remove(p, r, &out)
	if !strings.Contains(out.String(), "nothing to remove") {
		t.Fatalf("second remove: %q", out.String())
	}
}

func TestInstallFailureOfRequiredCommandIsAnError(t *testing.T) {
	p, _ := Build(spec("darwin", t.TempDir()))
	r := &fakeRunner{fail: map[string]error{"launchctl bootstrap": errors.New("exit 5")}, out: map[string]string{"launchctl bootstrap": "Bootstrap failed"}}
	err := Install(p, r, &strings.Builder{})
	if err == nil || !strings.Contains(err.Error(), "Bootstrap failed") {
		t.Fatalf("%v", err)
	}
}

func TestLinuxInstallFallsBackToCronWithoutSystemd(t *testing.T) {
	home := t.TempDir()
	p, _ := Build(spec("linux", home))
	r := &fakeRunner{fail: map[string]error{"systemctl --user show-environment": errors.New("no bus")}}
	var out strings.Builder
	if err := Install(p, r, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), p.Cron) || !strings.Contains(out.String(), "nothing was changed") {
		t.Fatalf("%q", out.String())
	}
	if _, err := os.Stat(filepath.Join(home, ".config")); !os.IsNotExist(err) {
		t.Fatal("must change nothing")
	}
	if len(r.calls) != 1 {
		t.Fatalf("%v", r.calls)
	}
}

func TestLinuxInstallAndRemove(t *testing.T) {
	home := t.TempDir()
	p, _ := Build(spec("linux", home))
	r := &fakeRunner{}
	var out strings.Builder
	if err := Install(p, r, &out); err != nil {
		t.Fatal(err)
	}
	for _, f := range p.Files {
		if _, err := os.Stat(f.Path); err != nil {
			t.Fatal(err)
		}
	}
	r.calls = nil
	if err := Remove(p, r, &out); err != nil {
		t.Fatal(err)
	}
	for _, f := range p.Files {
		if _, err := os.Stat(f.Path); !os.IsNotExist(err) {
			t.Fatalf("%s left", f.Path)
		}
	}
	if r.calls[0] != "systemctl --user disable --now session-index-catchup.timer" || r.calls[len(r.calls)-1] != "systemctl --user daemon-reload" {
		t.Fatalf("%v", r.calls)
	}
}

func TestWindowsRemoveWhenTaskMissing(t *testing.T) {
	p, _ := Build(spec("windows", `C:\Users\x`))
	r := &fakeRunner{fail: map[string]error{"schtasks /Delete": errors.New("exit 1")}, out: map[string]string{"schtasks /Delete": "ERROR: The system cannot find the file specified."}}
	var out strings.Builder
	if err := Remove(p, r, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "nothing to remove") {
		t.Fatalf("%q", out.String())
	}
}

func TestTempBinary(t *testing.T) {
	for p, want := range map[string]bool{
		"/tmp/x/session-index": true, "/private/tmp/a/b": true, "/var/folders/ab/T/go-build123/b001/exe/x": true,
		"/Users/x/.claude/plugins/si/bin/session-index": false, "/usr/local/bin/session-index": false,
		`C:\Users\x\AppData\Local\Temp\go-build9\x.exe`: true,
	} {
		if got := LooksTemporary(p, "/var/folders/ab/T"); got != want {
			t.Errorf("%s: %v", p, got)
		}
	}
}

func TestCronEvery(t *testing.T) {
	for d, want := range map[time.Duration]string{15 * time.Minute: "*/15 * * * *", 2 * time.Hour: "0 */2 * * *"} {
		s := spec("linux", "/h")
		s.Every = d
		p, _ := Build(s)
		if !strings.HasPrefix(p.Cron, want) {
			t.Errorf("%s: %q", d, p.Cron)
		}
	}
}
