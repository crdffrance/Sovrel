//go:build windows

package update

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"
)

func moveDesktopFile(source, target string) error {
	from, err := windows.UTF16PtrFromString(source)
	if err != nil {
		return err
	}
	to, err := windows.UTF16PtrFromString(target)
	if err != nil {
		return err
	}
	if err := windows.MoveFileEx(from, to, 0); err != nil {
		return &os.LinkError{Op: "rename", Old: source, New: target, Err: err}
	}
	return nil
}

func replaceDesktopExecutable(source, target string) error {
	if _, err := os.Lstat(target); errors.Is(err, os.ErrNotExist) {
		return moveDesktopFile(source, target)
	} else if err != nil {
		return err
	}

	// Windows can still have an image mapped after its version check exits.
	// A mapped executable can be renamed, but overwriting it is denied.
	file, err := os.CreateTemp(filepath.Dir(target), ".sovrel-desktop-retired-")
	if err != nil {
		return err
	}
	retired := file.Name()
	if err := file.Close(); err != nil {
		_ = os.Remove(retired)
		return err
	}
	if err := os.Remove(retired); err != nil {
		return err
	}
	if err := moveDesktopFile(target, retired); err != nil {
		return err
	}
	if err := moveDesktopFile(source, target); err != nil {
		if restoreErr := moveDesktopFile(retired, target); restoreErr != nil {
			return errors.Join(err, fmt.Errorf("restore original from %s: %w", retired, restoreErr))
		}
		return err
	}
	if err := os.Remove(retired); err != nil {
		cleanupDesktopWorker(retired)
	}
	return nil
}
