//go:build windows

package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"sovrel.local/sovrel/internal/app"
	"sovrel.local/sovrel/internal/update"
)

type shellExecuteInfo struct {
	size, mask                        uint32
	window                            windows.Handle
	verb, file, parameters, directory *uint16
	show                              int32
	instance, idList                  windows.Handle
	class                             *uint16
	classKey                          windows.Handle
	hotKey                            uint32
	iconOrMonitor, process            windows.Handle
}

var shellExecuteEx = windows.NewLazySystemDLL("shell32.dll").NewProc("ShellExecuteExW")

func startElevatedUpdate(gui string, args []string) (windows.Handle, error) {
	file, err := windows.UTF16PtrFromString(gui)
	if err != nil {
		return 0, err
	}
	parameters, err := windows.UTF16PtrFromString(windows.ComposeCommandLine(args))
	if err != nil {
		return 0, err
	}
	directory, err := windows.UTF16PtrFromString(filepath.Dir(gui))
	if err != nil {
		return 0, err
	}
	verb, _ := windows.UTF16PtrFromString("runas")
	const (
		keepProcessHandle = 0x40  // SEE_MASK_NOCLOSEPROCESS
		waitForLaunch     = 0x100 // SEE_MASK_NOASYNC
		reportErrorsInApp = 0x400 // SEE_MASK_FLAG_NO_UI
		sFalse            = syscall.Errno(1)
	)
	info := shellExecuteInfo{
		size: uint32(unsafe.Sizeof(shellExecuteInfo{})), mask: keepProcessHandle | waitForLaunch | reportErrorsInApp,
		verb: verb, file: file, parameters: parameters, directory: directory, show: windows.SW_HIDE,
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := windows.CoInitializeEx(0, windows.COINIT_APARTMENTTHREADED|windows.COINIT_DISABLE_OLE1DDE); err != nil && err != sFalse {
		return 0, err
	}
	defer windows.CoUninitialize()
	result, _, callErr := shellExecuteEx.Call(uintptr(unsafe.Pointer(&info)))
	runtime.KeepAlive(&info)
	if result == 0 {
		if errors.Is(callErr, windows.ERROR_CANCELLED) {
			return 0, context.Canceled
		}
		return 0, fmt.Errorf("start the elevated desktop updater: %w", callErr)
	}
	if info.process == 0 {
		return 0, errors.New("Windows did not return an updater process")
	}
	return info.process, nil
}

func launchElevatedDesktopUpdate(cli string, rollback bool, pid int, channel string, background bool) error {
	gui := filepath.Join(filepath.Dir(cli), "Sovrel-GUI.exe")
	request := rand.Text()
	args := []string{"--desktop-update", request, strconv.Itoa(pid), channel, strconv.FormatBool(rollback)}
	process, err := startElevatedUpdate(gui, args)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(process)
	for {
		event, err := windows.WaitForSingleObject(process, 250)
		if err != nil {
			return err
		}
		status, _ := update.ReadDesktopUpdateStatus(cli)
		switch event {
		case windows.WAIT_OBJECT_0:
			if status.Request == request && status.State == "failed" {
				return errors.New(status.Message)
			}
			return errors.New("Sovrel could not prepare the update. Check that the installation is available and no other update is running.")
		case uint32(windows.WAIT_TIMEOUT):
			if status.Request == request && status.State == "ready" {
				return startUpdateReopener(gui, request, process, uint32(pid), background)
			}
		default:
			return fmt.Errorf("unexpected Windows update process status %d", event)
		}
	}
}

func startUpdateReopener(gui, request string, updater windows.Handle, pid uint32, background bool) error {
	// Give the original user's reopener only permission to wait for the
	// elevated process. It starts the new GUI using the original user token.
	var updateDone windows.Handle
	self := windows.CurrentProcess()
	if err := windows.DuplicateHandle(self, updater, self, &updateDone, windows.SYNCHRONIZE, true, 0); err != nil {
		return fmt.Errorf("prepare to reopen Sovrel: %w", err)
	}
	defer windows.CloseHandle(updateDone)
	parent, err := windows.OpenProcess(windows.SYNCHRONIZE, true, pid)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(parent)
	cmd := exec.Command(gui, "--desktop-update-reopen", request, strconv.FormatUint(uint64(updateDone), 10),
		strconv.FormatUint(uint64(parent), 10), strconv.FormatBool(background))
	cmd.Dir = filepath.Dir(gui)
	cmd.SysProcAttr = &syscall.SysProcAttr{AdditionalInheritedHandles: []syscall.Handle{syscall.Handle(updateDone), syscall.Handle(parent)}}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("prepare to reopen Sovrel: %w", err)
	}
	return cmd.Process.Release()
}

func runDesktopUpdateMode(args []string) (bool, error) {
	if len(args) == 0 || (args[0] != "--desktop-update" && args[0] != "--desktop-update-reopen") {
		return false, nil
	}
	if len(args) != 5 {
		return true, errors.New("invalid desktop update arguments")
	}
	request, first, second := args[1], args[2], args[3]
	mode, err := strconv.ParseBool(args[4])
	if err != nil {
		return true, err
	}
	if args[0] == "--desktop-update" {
		pid, err := strconv.ParseUint(first, 10, 32)
		if err != nil {
			return true, err
		}
		ctx, cancel := context.WithTimeout(context.Background(), 12*time.Minute)
		defer cancel()
		return true, update.RunWindowsDesktopUpdate(ctx, request, uint32(pid), mode, second, app.Version)
	}
	return true, reopenAfterUpdate(request, first, second, mode)
}

func reopenAfterUpdate(request, updaterHandle, parentHandle string, background bool) error {
	for _, value := range []string{updaterHandle, parentHandle} {
		id, err := strconv.ParseUint(value, 10, strconv.IntSize)
		if err != nil || id == 0 {
			return errors.New("invalid desktop update process handle")
		}
		handle := windows.Handle(id)
		event, err := windows.WaitForSingleObject(handle, windows.INFINITE)
		_ = windows.CloseHandle(handle)
		if err != nil {
			return fmt.Errorf("wait for desktop update process: %w", err)
		}
		if event != windows.WAIT_OBJECT_0 {
			return fmt.Errorf("unexpected desktop update wait result %d", event)
		}
	}
	targets, err := update.InstalledDesktopTargets()
	if err != nil {
		return err
	}
	args := []string{"--after-update", request}
	if background {
		args = append(args, "--background")
	}
	cmd := exec.Command(targets.GUI, args...)
	cmd.Dir = filepath.Dir(targets.GUI)
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}
