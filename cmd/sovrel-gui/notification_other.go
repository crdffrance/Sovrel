//go:build !darwin || !cgo || ci

package main

import "fyne.io/fyne/v2"

func sendDesktopNotification(a fyne.App, title, body string) error {
	a.SendNotification(fyne.NewNotification(title, body))
	return nil
}
