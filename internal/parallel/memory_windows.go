package parallel

import (
	"golang.org/x/sys/windows"
	"unsafe"
)

func platformMemory() uint64 {
	var status struct {
		Length, Load     uint32
		Total, Available uint64
		Other            [5]uint64
	}
	status.Length = uint32(unsafe.Sizeof(status))
	ok, _, _ := windows.NewLazySystemDLL("kernel32.dll").NewProc("GlobalMemoryStatusEx").Call(uintptr(unsafe.Pointer(&status)))
	if ok == 0 {
		return 0
	}
	return status.Available
}
