//go:build darwin && cgo && !ci

package main

// void sovrelRegisterService(void);
import "C"

import "sync/atomic"

var fileServiceUI atomic.Pointer[desktopUI]

func installFileService(ui *desktopUI) {
	fileServiceUI.Store(ui)
	C.sovrelRegisterService()
}

//export sovrelRequestFile
func sovrelRequestFile(path *C.char) {
	if u := fileServiceUI.Load(); u != nil && path != nil {
		name := C.GoString(path)
		go u.dispatch(func() { u.fileRequest(name) })
	}
}
