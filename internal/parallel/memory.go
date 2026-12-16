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
				budget = min(budget, cap-min(cap, used))
			}
		}
	}
	if budget == 1<<63-1 {
		return 512 << 20
	}
	return budget
}
