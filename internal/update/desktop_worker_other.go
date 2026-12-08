//go:build !darwin && !windows && !linux

package update

import (
	"context"
	"errors"
)

func requireDesktopElevation() error                   { return errors.New("desktop updates require Windows or macOS") }
func desktopProgramFiles() (string, error)             { return "", requireDesktopElevation() }
func waitForDesktopProcess(context.Context, int) error { return requireDesktopElevation() }
func cleanupDesktopWorker(string)                      {}
