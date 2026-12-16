package main

import (
	"runtime"
	"testing"
)

func TestPrivacyHelloActivationWithoutPrompt(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	hr, _, _ := winRT.NewProc("RoInitialize").Call(1)
	if int32(hr) < 0 {
		t.Skipf("WinRT unavailable %x", hr)
	}
	defer winRT.NewProc("RoUninitialize").Call()
	factory := helloFactory()
	if factory == nil {
		t.Skip("no Hello interop on this Windows version")
	}
	factory.release()
}
