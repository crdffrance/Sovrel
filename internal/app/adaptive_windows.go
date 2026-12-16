package app

import (
	"context"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

func windowsBattery() bool {
	var status [12]byte
	ok, _, _ := windows.NewLazySystemDLL("kernel32.dll").NewProc("GetSystemPowerStatus").Call(uintptr(unsafe.Pointer(&status[0])))
	return ok != 0 && status[0] == 0
}
func windowsConstrained(ctx context.Context) bool {
	if windowsBattery() {
		return true
	}
	proc := windows.NewLazySystemDLL("kernel32.dll").NewProc("GetSystemTimes")
	sample := func() (uint64, uint64, bool) {
		var idle, kernel, user uint64
		ok, _, _ := proc.Call(uintptr(unsafe.Pointer(&idle)), uintptr(unsafe.Pointer(&kernel)), uintptr(unsafe.Pointer(&user)))
		return idle, kernel + user, ok != 0
	}
	idle, total, valid := sample()
	if !valid {
		return false
	}
	select {
	case <-ctx.Done():
		return true
	case <-time.After(150 * time.Millisecond):
	}
	idle2, total2, valid := sample()
	return valid && total2 > total && idle2 >= idle && (idle2-idle)*5 < total2-total
}
