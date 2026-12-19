package config

import (
	"bufio"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// cgroupRoot is where the cgroup files are; tests point it at a temp folder.
var cgroupRoot = "/sys/fs/cgroup"

// totalRAM is MemTotal from /proc/meminfo, lowered to the container's memory
// limit when a cgroup sets one; 0 when MemTotal cannot be read.
func totalRAM() uint64 {
	total := memTotal()
	if total == 0 {
		return 0
	}
	return min(total, memoryLimit(cgroupRoot, total))
}

func memTotal() uint64 {
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		return 0
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		rest, ok := strings.CutPrefix(sc.Text(), "MemTotal:")
		if !ok {
			continue
		}
		fields := strings.Fields(rest) // "16384256 kB"
		if len(fields) == 0 {
			return 0
		}
		kb, err := strconv.ParseUint(fields[0], 10, 64)
		if err != nil {
			return 0
		}
		return kb << 10
	}
	return 0
}

func readTrimmed(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// memoryLimit is the cgroup memory limit in bytes, or total when there is
// none: v2 memory.max when it is a number, else v1 memory.limit_in_bytes when
// it is below total (v1 reports a huge number for "no limit").
func memoryLimit(root string, total uint64) uint64 {
	if v := readTrimmed(filepath.Join(root, "memory.max")); v != "" {
		if n, err := strconv.ParseUint(v, 10, 64); err == nil {
			return n
		}
		return total // "max"
	}
	if n, err := strconv.ParseUint(readTrimmed(filepath.Join(root, "memory", "memory.limit_in_bytes")), 10, 64); err == nil && n < total {
		return n
	}
	return total
}

// cpuLimit is ceil(quota/period) from the cgroup CPU limit, or 0 when there is
// none: v2 cpu.max ("max" = none), else v1 cpu.cfs_quota_us / cpu.cfs_period_us (-1 = none).
func cpuLimit() int { return cpuLimitIn(cgroupRoot) }

func cpuLimitIn(root string) int {
	var quota, period int64
	if v := readTrimmed(filepath.Join(root, "cpu.max")); v != "" {
		f := strings.Fields(v)
		if len(f) != 2 || f[0] == "max" {
			return 0
		}
		q, err1 := strconv.ParseInt(f[0], 10, 64)
		p, err2 := strconv.ParseInt(f[1], 10, 64)
		if err1 != nil || err2 != nil {
			return 0
		}
		quota, period = q, p
	} else {
		q, err1 := strconv.ParseInt(readTrimmed(filepath.Join(root, "cpu", "cpu.cfs_quota_us")), 10, 64)
		p, err2 := strconv.ParseInt(readTrimmed(filepath.Join(root, "cpu", "cpu.cfs_period_us")), 10, 64)
		if err1 != nil || err2 != nil {
			return 0
		}
		quota, period = q, p
	}
	if quota <= 0 || period <= 0 {
		return 0
	}
	return int(math.Ceil(float64(quota) / float64(period)))
}
