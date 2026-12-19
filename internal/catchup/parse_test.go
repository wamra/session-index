package catchup

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestParsePmset(t *testing.T) {
	for _, c := range []struct {
		in      string
		battery bool
		ok      bool
	}{
		{"Now drawing from 'AC Power'\n -InternalBattery-0 (id=1)\t100%; charged; 0:00 remaining present: true\n", false, true},
		{"Now drawing from 'Battery Power'\n -InternalBattery-0 (id=1)\t80%; discharging\n", true, true},
		{"Now drawing from 'UPS Power'\n", true, true},
		{"", false, false},
		{"garbage", false, false},
	} {
		b, ok := ParsePmset(c.in)
		if b != c.battery || ok != c.ok {
			t.Errorf("%q: got %v %v", c.in, b, ok)
		}
	}
}

func TestParseHIDIdle(t *testing.T) {
	in := "+-o IOHIDSystem\n    {\n      \"HIDIdleTime\" = 4294967296\n      \"x\" = 1\n    }\n"
	d, ok := ParseHIDIdle(in)
	if !ok || d != 4294967296*time.Nanosecond {
		t.Fatalf("%v %v", d, ok)
	}
	if _, ok := ParseHIDIdle("nothing"); ok {
		t.Fatal("must be unreadable")
	}
}

func TestParseLoadAvg(t *testing.T) {
	if v, ok := ParseSysctlLoad("{ 2.50 1.10 0.90 }\n"); !ok || v != 2.5 {
		t.Fatalf("%v %v", v, ok)
	}
	if v, ok := ParseSysctlLoad("vm.loadavg: { 0.5 1 2 }"); !ok || v != 0.5 {
		t.Fatalf("%v %v", v, ok)
	}
	if v, ok := ParseProcLoad("0.75 0.50 0.25 1/200 1234\n"); !ok || v != 0.75 {
		t.Fatalf("%v %v", v, ok)
	}
	if _, ok := ParseProcLoad(""); ok {
		t.Fatal("empty")
	}
	if v := PerCPU(4.0, 8); v != 0.5 {
		t.Fatalf("%v", v)
	}
}

func mkSupply(t *testing.T, root, name, typ, online string) {
	t.Helper()
	d := filepath.Join(root, name)
	if err := os.MkdirAll(d, 0o755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(d, "type"), []byte(typ+"\n"), 0o644)
	if online != "" {
		os.WriteFile(filepath.Join(d, "online"), []byte(online+"\n"), 0o644)
	}
}

func TestLinuxOnBattery(t *testing.T) {
	root := t.TempDir()
	if _, ok := LinuxOnBattery(root); ok {
		t.Fatal("no supplies: unknown")
	}
	mkSupply(t, root, "BAT0", "Battery", "")
	if _, ok := LinuxOnBattery(root); ok {
		t.Fatal("battery only: unknown")
	}
	mkSupply(t, root, "AC", "Mains", "0")
	if b, ok := LinuxOnBattery(root); !ok || !b {
		t.Fatalf("mains offline: %v %v", b, ok)
	}
	os.WriteFile(filepath.Join(root, "AC", "online"), []byte("1\n"), 0o644)
	if b, ok := LinuxOnBattery(root); !ok || b {
		t.Fatalf("mains online: %v %v", b, ok)
	}
}

func TestWindowsACStatus(t *testing.T) {
	for _, c := range []struct {
		ac      byte
		battery bool
		ok      bool
	}{{1, false, true}, {0, true, true}, {255, false, false}} {
		b, ok := WindowsOnBattery(c.ac)
		if b != c.battery || ok != c.ok {
			t.Errorf("%d: %v %v", c.ac, b, ok)
		}
	}
}
