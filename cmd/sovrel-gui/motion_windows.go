package main

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

func reduceMotion() bool {
	var enabled int32
	spi := windows.NewLazySystemDLL("user32.dll").NewProc("SystemParametersInfoW")
	ok, _, _ := spi.Call(0x1042, 0, uintptr(unsafe.Pointer(&enabled)), 0) // SPI_GETCLIENTAREAANIMATION
	return ok != 0 && enabled == 0
}
