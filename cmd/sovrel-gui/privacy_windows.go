package main

import (
	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/driver"
	"golang.org/x/sys/windows"
	"runtime"
	"syscall"
	"time"
	"unsafe"
)

const nativeUnlockSupported = true

// Obtain the HWND on the window thread. WinRT verification itself runs on
// a separate, pinned MTA thread. Never launch a prompt without an explicit tap.
func nativeUnlock(w fyne.Window, reason string) func() bool {
	var hwnd uintptr
	if n, ok := w.(driver.NativeWindow); ok {
		n.RunNative(func(ctx any) {
			if win, ok := ctx.(driver.WindowsWindowContext); ok {
				hwnd = win.HWND
			}
		})
	}
	return func() bool { return hwnd != 0 && helloVerify(hwnd, reason) }
}

var winRT = windows.NewLazySystemDLL("combase.dll")

type consentObject struct{ table *[10]uintptr }

func (o *consentObject) release() { syscall.SyscallN(o.table[2], uintptr(unsafe.Pointer(o))) }
func helloString(s string) uintptr {
	units, err := windows.UTF16FromString(s)
	if err != nil {
		return 0
	}
	var h uintptr
	code, _, _ := winRT.NewProc("WindowsCreateString").Call(uintptr(unsafe.Pointer(&units[0])), uintptr(len(units)-1), uintptr(unsafe.Pointer(&h)))
	if code != 0 {
		return 0
	}
	return h
}
func helloFactory() *consentObject {
	name := helloString("Windows.Security.Credentials.UI.UserConsentVerifier")
	if name == 0 {
		return nil
	}
	defer winRT.NewProc("WindowsDeleteString").Call(name)
	iid, _ := windows.GUIDFromString("{39e050c3-4e74-441a-8dc0-b81104df949c}")
	var f *consentObject
	code, _, _ := winRT.NewProc("RoGetActivationFactory").Call(name, uintptr(unsafe.Pointer(&iid)), uintptr(unsafe.Pointer(&f)))
	if code != 0 {
		return nil
	}
	return f
}
func helloVerify(hwnd uintptr, reason string) bool {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	init := winRT.NewProc("RoInitialize")
	if init.Find() != nil {
		return false
	}
	hr, _, _ := init.Call(1)
	if int32(hr) < 0 {
		return false
	}
	defer winRT.NewProc("RoUninitialize").Call()
	f := helloFactory()
	if f == nil {
		return false
	}
	defer f.release()
	message := helloString(reason)
	if message == 0 {
		return false
	}
	defer winRT.NewProc("WindowsDeleteString").Call(message)
	// IUserConsentVerifierInterop::RequestVerificationForWindowAsync
	// IAsyncOperation<UserConsentVerificationResult>
	resultIID, _ := windows.GUIDFromString("{fd596ffd-2318-558f-9dbe-d21df43764a5}")
	var op *consentObject
	hr, _, _ = syscall.SyscallN(f.table[6], uintptr(unsafe.Pointer(f)), hwnd, message, uintptr(unsafe.Pointer(&resultIID)), uintptr(unsafe.Pointer(&op)))
	if hr != 0 || op == nil {
		return false
	}
	defer op.release()
	infoIID, _ := windows.GUIDFromString("{00000036-0000-0000-c000-000000000046}")
	var info *consentObject
	hr, _, _ = syscall.SyscallN(op.table[0], uintptr(unsafe.Pointer(op)), uintptr(unsafe.Pointer(&infoIID)), uintptr(unsafe.Pointer(&info)))
	if hr != 0 || info == nil {
		return false
	}
	defer info.release()
	deadline := time.Now().Add(time.Minute)
	for time.Now().Before(deadline) {
		// IAsyncInfo::get_Status. Only Completed may return a result.
		status := int32(-1)
		hr, _, _ = syscall.SyscallN(info.table[7], uintptr(unsafe.Pointer(info)), uintptr(unsafe.Pointer(&status)))
		if hr != 0 || (status != 0 && status != 1) {
			return false
		}
		if status == 1 {
			result := int32(-1)
			hr, _, _ = syscall.SyscallN(op.table[8], uintptr(unsafe.Pointer(op)), uintptr(unsafe.Pointer(&result)))
			return hr == 0 && result == 0
		}
		time.Sleep(100 * time.Millisecond)
	}
	syscall.SyscallN(info.table[9], uintptr(unsafe.Pointer(info))) // Cancel
	return false
}
