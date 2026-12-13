//go:build !windows

package app

import "errors"

func windowsProgramDataPath() (string, error) {
	return "", errors.New("Windows ProgramData is only available on Windows")
}
