package main

import (
	"os"
	"runtime/debug"
	"strconv"
	"strings"
)

// Leave room for non-Go memory (including kernel file metadata). The
// runtime's soft limit can be exceeded when the live set requires it.
// Never override an explicit operator budget or apply a host-wide setting.
func init() {
	if _, set := os.LookupEnv("GOMEMLIMIT"); set {
		return
	}
	raw, err := os.ReadFile("/sys/fs/cgroup/memory.max")
	if err != nil {
		return
	}
	limit, err := strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64)
	if err == nil && limit > 0 {
		if target := limit - limit/5; target < debug.SetMemoryLimit(-1) {
			debug.SetMemoryLimit(target)
		}
	}
}
