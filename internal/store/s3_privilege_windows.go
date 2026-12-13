//go:build windows

package store

import (
	"errors"
	"unsafe"

	"golang.org/x/sys/windows"
)

func privilegedS3Process() (bool, error) {
	token := windows.GetCurrentProcessToken()
	user, err := token.GetTokenUser()
	if err != nil {
		return false, err
	}
	if user.User.Sid == nil {
		return false, errors.New("Windows token has no user SID")
	}
	if user.User.Sid.String() == "S-1-5-18" { // LocalSystem
		return true, nil
	}
	var elevated uint32
	var length uint32
	if err := windows.GetTokenInformation(token, windows.TokenElevation, (*byte)(unsafe.Pointer(&elevated)), uint32(unsafe.Sizeof(elevated)), &length); err != nil {
		return false, err
	}
	if length != uint32(unsafe.Sizeof(elevated)) {
		return false, errors.New("Windows token returned an invalid elevation status")
	}
	return elevated != 0, nil
}
