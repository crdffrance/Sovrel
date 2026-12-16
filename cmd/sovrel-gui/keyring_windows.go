package main

import (
	"context"
	"golang.org/x/sys/windows"
	"runtime"
	"unsafe"
)

func nativeCredentials() recoveryCredentials { return systemCredentials{} }

var credDLL = windows.NewLazySystemDLL("advapi32.dll")

// CREDENTIALW, CRED_TYPE_GENERIC. Local machine persistence for the
// current logon user only. Never roam a repository passphrase.
type windowsCredential struct {
	flags, kind     uint32
	target, comment *uint16
	written         windows.Filetime
	size            uint32
	blob            *byte
	persist, attrs  uint32
	attributes      uintptr
	alias, user     *uint16
}

func credentialName(id string) *uint16 {
	p, _ := windows.UTF16PtrFromString("CRDF Sovrel/recovery/" + id)
	return p
}
func (systemCredentials) load(ctx context.Context, id string) (string, error) {
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	var cred *windowsCredential
	ok, _, _ := credDLL.NewProc("CredReadW").Call(uintptr(unsafe.Pointer(credentialName(id))), 1, 0, uintptr(unsafe.Pointer(&cred)))
	if ok == 0 || cred == nil {
		return "", errRecoveryKeyring
	}
	defer credDLL.NewProc("CredFree").Call(uintptr(unsafe.Pointer(cred)))
	if cred.size == 0 || cred.size > 2560 || cred.blob == nil {
		return "", errRecoveryKeyring
	}
	b := unsafe.Slice(cred.blob, cred.size)
	defer clear(b)
	return string(b), nil
}
func (systemCredentials) save(ctx context.Context, id, value string) error {
	if ctx.Err() != nil || len(value) == 0 || len(value) > 2560 {
		return errRecoveryKeyring
	}
	b := []byte(value)
	defer clear(b)
	user, _ := windows.UTF16PtrFromString("CRDF Sovrel")
	cred := windowsCredential{kind: 1, target: credentialName(id), user: user, size: uint32(len(b)), blob: &b[0], persist: 2}
	ok, _, _ := credDLL.NewProc("CredWriteW").Call(uintptr(unsafe.Pointer(&cred)), 0)
	runtime.KeepAlive(cred)
	if ok == 0 {
		return errRecoveryKeyring
	}
	return nil
}
func (systemCredentials) forget(ctx context.Context, id string) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	ok, _, _ := credDLL.NewProc("CredDeleteW").Call(uintptr(unsafe.Pointer(credentialName(id))), 1, 0)
	if ok == 0 {
		return errRecoveryKeyring
	}
	return nil
}
