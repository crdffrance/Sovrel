//go:build darwin && cgo && !ci

package main

/*
#cgo LDFLAGS: -framework AppKit -framework UserNotifications
#include <stdbool.h>
#include <stdlib.h>
bool sovrelSendNotification(const char *title, const char *body);
*/
import "C"

import (
	"errors"
	"unsafe"

	"fyne.io/fyne/v2"
)

func sendDesktopNotification(_ fyne.App, title, body string) error {
	cTitle, cBody := C.CString(title), C.CString(body)
	defer C.free(unsafe.Pointer(cTitle))
	defer C.free(unsafe.Pointer(cBody))
	if !C.sovrelSendNotification(cTitle, cBody) {
		return errors.New("open Sovrel.app to send macOS notifications")
	}
	return nil
}
