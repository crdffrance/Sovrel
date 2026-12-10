//go:build windows

package update

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/windows"
)

func hideUpdateConsole(command *exec.Cmd) {
	command.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW}
}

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
	return waitForDesktopHandle(ctx, handle)
}

func waitForDesktopHandle(ctx context.Context, handle windows.Handle) error {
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

// RunWindowsDesktopUpdate is the elevated, windowless entry point of the
// installed desktop executable. It stages the update while the app stays open.
func RunWindowsDesktopUpdate(ctx context.Context, request string, pid uint32, rollback bool, channel, currentVersion string) (err error) {
	if err := requireDesktopElevation(); err != nil {
		return err
	}
	if len(request) < 26 || len(request) > 64 || pid == 0 || (channel != "stable" && channel != "preview") {
		return errors.New("invalid desktop update request")
	}
	targets, err := InstalledDesktopTargets()
	if err != nil {
		return err
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	if !strings.EqualFold(filepath.Clean(self), targets.GUI) {
		return errors.New("start the update from the installed Sovrel desktop app")
	}
	lock, err := lockUpdate(targets.CLI)
	if err != nil {
		return err
	}
	defer unlockUpdate(lock)
	report := func(state, message string) error {
		return writeDesktopUpdateStatus(targets.CLI, DesktopUpdateStatus{
			Request: request, State: state, Version: currentVersion, Message: message, Time: time.Now().UTC(),
		})
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, report("failed", err.Error()))
		} else {
			message := "Sovrel was updated to " + currentVersion + "."
			if rollback {
				message = "Sovrel was restored to " + currentVersion + "."
			}
			err = report("complete", message)
		}
	}()
	parent, err := windows.OpenProcess(windows.SYNCHRONIZE, false, pid)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(parent)
	beforeSwap := func() error {
		if err := report("ready", "Verified files are ready. Sovrel will restart to finish installation."); err != nil {
			return err
		}
		return waitForDesktopHandle(ctx, parent)
	}
	if rollback {
		version, err := rollbackDesktopPair(ctx, targets, beforeSwap)
		if err == nil {
			currentVersion = version
		}
		return err
	}
	client := NewClient()
	candidate, err := client.CheckForPlatformChannel(ctx, currentVersion, "windows", runtime.GOARCH, channel)
	if err != nil {
		return err
	}
	if candidate == nil {
		return errors.New("no newer desktop release is available on the selected channel")
	}
	if err := client.applyDesktopPair(ctx, candidate, targets, beforeSwap); err != nil {
		return err
	}
	currentVersion = candidate.Tag
	return nil
}

func cleanupDesktopWorker(path string) {
	name, err := windows.UTF16PtrFromString(path)
	if err == nil {
		_ = windows.MoveFileEx(name, nil, windows.MOVEFILE_DELAY_UNTIL_REBOOT)
	}
}
