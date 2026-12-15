//go:build windows && cgo && !ci

package main

/*
#cgo LDFLAGS: -lole32 -luuid
#define COBJMACROS
#ifndef _WIN32_WINNT
#define _WIN32_WINNT 0x0601
#endif
#include <stdint.h>
#include <windows.h>
#include <shobjidl.h>

static void sovrelTaskbar(uintptr_t hwnd, int value, int state) {
 HRESULT init = CoInitializeEx(NULL,COINIT_APARTMENTTHREADED);
 if (FAILED(init) && init != RPC_E_CHANGED_MODE) return;
 ITaskbarList3 *bar = NULL;
 if (SUCCEEDED(CoCreateInstance(&CLSID_TaskbarList,NULL,CLSCTX_INPROC_SERVER,&IID_ITaskbarList3,(void**)&bar))) {
   if (SUCCEEDED(ITaskbarList3_HrInit(bar))) {
     ITaskbarList3_SetProgressState(bar,(HWND)hwnd,(TBPFLAG)state);
     if (state == TBPF_NORMAL) ITaskbarList3_SetProgressValue(bar,(HWND)hwnd,value,100);
   }
   ITaskbarList3_Release(bar);
 }
 if (SUCCEEDED(init)) CoUninitialize();
}
*/
import "C"
import (
	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/driver"
)

func displayTaskbar(window fyne.Window, p taskbarProgress) {
	w, ok := window.(driver.NativeWindow)
	if !ok {
		return
	}
	state := C.int(C.TBPF_NOPROGRESS)
	if p.active {
		state = C.int(C.TBPF_INDETERMINATE)
		if p.known {
			state = C.int(C.TBPF_NORMAL)
		}
	}
	w.RunNative(func(ctx any) {
		if native, ok := ctx.(driver.WindowsWindowContext); ok && native.HWND != 0 {
			C.sovrelTaskbar(C.uintptr_t(native.HWND), C.int(p.percent), state)
		}
	})
}
