//go:build windows

package update

import (
	"context"
	"errors"
	"fmt"

	"golang.org/x/sys/windows"
)

func requireDesktopElevation() error {
	if !windows.GetCurrentProcessToken().IsElevated() {
		return errors.New("desktop updates require administrator approval")
	}
	return nil
}

func desktopProgramFiles() (string, error) {
	return windows.KnownFolderPath(windows.FOLDERID_ProgramFiles, windows.KF_FLAG_DEFAULT)
}

func waitForDesktopProcess(ctx context.Context, pid int) error {
	handle, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid))
	if errors.Is(err, windows.ERROR_INVALID_PARAMETER) {
		return nil
	}
	if err != nil {
		return err
	}
	defer windows.CloseHandle(handle)
	for range 120 {
		event, err := windows.WaitForSingleObject(handle, 1000)
		if err != nil {
			return err
		}
		if event == windows.WAIT_OBJECT_0 {
			return nil
		}
		if event != uint32(windows.WAIT_TIMEOUT) {
			return fmt.Errorf("unexpected desktop wait result %d", event)
		}
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	return errors.New("Sovrel desktop did not close before the update")
}

func cleanupDesktopWorker(path string) {
	name, err := windows.UTF16PtrFromString(path)
	if err == nil {
		_ = windows.MoveFileEx(name, nil, windows.MOVEFILE_DELAY_UNTIL_REBOOT)
	}
}
