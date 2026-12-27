package parallel

import (
	"os"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
)

// MemoryBudget is a conservative tuning hint, not an allocation guarantee.
// Respect an explicit Go memory limit and cgroup v2 on containerized Linux.
func MemoryBudget() uint64 {
	budget := uint64(debug.SetMemoryLimit(-1))
	if available := platformMemory(); available > 0 {
		budget = min(budget, available)
	}
	if runtime.GOOS == "linux" {
		data, _ := os.ReadFile("/proc/meminfo")
		for _, line := range strings.Split(string(data), "\n") {
			if fields := strings.Fields(line); len(fields) == 3 && fields[0] == "MemAvailable:" && fields[2] == "kB" {
				if kb, err := strconv.ParseUint(fields[1], 10, 52); err == nil {
					budget = min(budget, kb<<10)
				}
				break
			}
		}
		number := func(name string) (uint64, error) {
			b, err := os.ReadFile("/sys/fs/cgroup/memory." + name)
			if err != nil {
				return 0, err
			}
			return strconv.ParseUint(strings.TrimSpace(string(b)), 10, 64)
		}
		if cap, e := number("max"); e == nil {
			if used, e := number("current"); e == nil {
				free := cap - min(cap, used)
				// A long sequential walk can fill this cgroup with clean file
				// cache. Treating every cached page as live heap disables the
				// bounded read-ahead and compact catalog exactly on large jobs.
				if free < 4<<30 && used <= cap {
					if stat, err := os.ReadFile("/sys/fs/cgroup/memory.stat"); err == nil {
						free += cleanFileAllowance(stat, used, cap)
					}
				}
				budget = min(budget, free)
			}
		}
	}
	if budget == 1<<63-1 {
		return 512 << 20
	}
	return budget
}

// Only count half the inactive, clean, unmapped file cache. Keep at least
// two thirds of a full cgroup reserved. A missing or malformed counter
// never increases the estimate. MemAvailable and GOMEMLIMIT still win.
func cleanFileAllowance(data []byte, used, limit uint64) uint64 {
	if used > limit {
		return 0
	}
	var counters [6]uint64
	seen := 0
	for line := range strings.SplitSeq(string(data), "\n") {
		key, val, _ := strings.Cut(line, " ")
		var i int
		switch key {
		case "inactive_file":
			i = 0
		case "file":
			i = 1
		case "shmem":
			i = 2
		case "file_dirty":
			i = 3
		case "file_writeback":
			i = 4
		case "file_mapped":
			i = 5
		default:
			continue
		}
		n, err := strconv.ParseUint(val, 10, 64)
		if err != nil || n > used || seen&(1<<i) != 0 {
			return 0
		}
		seen |= 1 << i
		counters[i] = n
	}
	if seen != 63 || counters[0] > counters[1] {
		return 0
	}
	clean := counters[0]
	for _, n := range counters[2:] {
		if n >= clean {
			return 0
		}
		clean -= n
	}
	return min(limit/3, clean/2)
}
