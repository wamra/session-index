package config

import (
	"os"
	"path/filepath"
	"testing"
)

func cg(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, body := range files {
		p := filepath.Join(root, name)
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(body+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func TestCgroupMemoryLimit(t *testing.T) {
	const total = 64 * gib
	for _, c := range []struct {
		name  string
		files map[string]string
		want  uint64
	}{
		{"v2 limited", map[string]string{"memory.max": "8589934592"}, 8 * gib},
		{"v2 max", map[string]string{"memory.max": "max"}, total},
		{"v1 limited", map[string]string{"memory/memory.limit_in_bytes": "4294967296"}, 4 * gib},
		{"v1 unlimited", map[string]string{"memory/memory.limit_in_bytes": "9223372036854771712"}, total},
		{"no files", nil, total},
	} {
		if got := memoryLimit(cg(t, c.files), total); got != c.want {
			t.Errorf("%s: %d, want %d", c.name, got, c.want)
		}
	}
}

func TestCgroupCPULimit(t *testing.T) {
	for _, c := range []struct {
		name  string
		files map[string]string
		want  int
	}{
		{"v2 limited", map[string]string{"cpu.max": "250000 100000"}, 3},
		{"v2 max", map[string]string{"cpu.max": "max 100000"}, 0},
		{"v1 limited", map[string]string{"cpu/cpu.cfs_quota_us": "200000", "cpu/cpu.cfs_period_us": "100000"}, 2},
		{"v1 unlimited", map[string]string{"cpu/cpu.cfs_quota_us": "-1", "cpu/cpu.cfs_period_us": "100000"}, 0},
		{"no files", nil, 0},
	} {
		if got := cpuLimitIn(cg(t, c.files)); got != c.want {
			t.Errorf("%s: %d, want %d", c.name, got, c.want)
		}
	}
}

func TestLinuxTotalRAMHonoursCgroupRoot(t *testing.T) {
	host := memTotal()
	if host == 0 {
		t.Skip("no /proc/meminfo")
	}
	old := cgroupRoot
	t.Cleanup(func() { cgroupRoot = old })
	cgroupRoot = cg(t, map[string]string{"memory.max": "134217728"})
	if got := totalRAM(); got != min(host, 128<<20) {
		t.Fatalf("totalRAM = %d", got)
	}
}
