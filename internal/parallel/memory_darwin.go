package parallel

import "golang.org/x/sys/unix"

func platformMemory() uint64 { total, _ := unix.SysctlUint64("hw.memsize"); return total / 2 }
