package engine

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

func pressureOver(data []byte, kind string, limit float64) bool {
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 || fields[0] != kind || !strings.HasPrefix(fields[1], "avg10=") {
			continue
		}
		value, err := strconv.ParseFloat(strings.TrimPrefix(fields[1], "avg10="), 64)
		return err == nil && value >= limit
	}
	return false
}
func (r *resourceSample) sample(now time.Time, dir string) (bool, int64) {
	if r.dev == "" {
		r.dev = "-"
		var st unix.Stat_t
		if dir != "" && unix.Stat(dir, &st) == nil {
			dev := uint64(st.Dev)
			r.dev = fmt.Sprintf("/sys/dev/block/%d:%d/stat", unix.Major(dev), unix.Minor(dev))
		}
	}
	var busy int64
	if r.dev != "-" {
		raw, _ := os.ReadFile(r.dev)
		if f := strings.Fields(string(raw)); len(f) >= 10 {
			if ticks, err := strconv.ParseUint(f[9], 10, 64); err == nil {
				busy = r.activity(now, ticks)
			}
		}
	}
	io, _ := os.ReadFile("/proc/pressure/io")
	cpu, _ := os.ReadFile("/proc/pressure/cpu")
	mem, _ := os.ReadFile("/proc/pressure/memory")
	r.ioPressure = pressureOver(io, "full", 15)
	r.memoryPressure = pressureOver(mem, "full", 3)
	return r.ioPressure || pressureOver(cpu, "some", 60) || r.memoryPressure, busy
}
