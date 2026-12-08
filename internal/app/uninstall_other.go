//go:build !windows

package app

import (
	"errors"
	"io"
)

func uninstallWindows(_ []string, _ bool, _ io.Writer) error {
	return errors.New("Windows uninstaller is unavailable on this platform")
}
