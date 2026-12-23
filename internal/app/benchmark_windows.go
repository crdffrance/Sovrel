package app

import (
	"time"

	"golang.org/x/sys/windows"
)

func processTime() time.Duration {
	var start, exit, k, u windows.Filetime
	if windows.GetProcessTimes(windows.CurrentProcess(), &start, &exit, &k, &u) != nil {
		return 0
	}
	value := func(f windows.Filetime) uint64 { return uint64(f.HighDateTime)<<32 | uint64(f.LowDateTime) }
	return time.Duration(value(k)+value(u)) * 100
}
