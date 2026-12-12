//go:build windows

package main

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

func privilegedAgent(action string) (string, error) {
	if action != "enable" && action != "disable" {
		return "", errors.New("invalid agent action")
	}
	programFiles, err := windows.KnownFolderPath(windows.FOLDERID_ProgramFiles, windows.KF_FLAG_DEFAULT)
	if err != nil {
		return "", err
	}
	programData, err := windows.KnownFolderPath(windows.FOLDERID_ProgramData, windows.KF_FLAG_DEFAULT)
	if err != nil {
		return "", err
	}
	program := filepath.Join(programFiles, "Sovrel", "sovrel.exe")
	config := filepath.Join(programData, "Sovrel", "config.yaml")
	if err := runElevatedCLI(program, []string{"--config", config, "agent", action}); err != nil {
		return "", fmt.Errorf("could not %s the Sovrel agent: %w", action, err)
	}
	return "Sovrel agent " + action + "d.", nil
}

func runElevatedCLI(program string, args []string) error {
	process, err := startElevatedHiddenProgram(program, args)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(process)
	result, err := windows.WaitForSingleObject(process, windows.INFINITE)
	if err != nil {
		return fmt.Errorf("wait for the elevated Sovrel command: %w", err)
	}
	if result != windows.WAIT_OBJECT_0 {
		return fmt.Errorf("unexpected Windows process status %d", result)
	}
	var exitCode uint32
	if err := windows.GetExitCodeProcess(process, &exitCode); err != nil {
		return err
	}
	if exitCode != 0 {
		return fmt.Errorf("elevated Sovrel command failed (exit code %d)", exitCode)
	}
	return nil
}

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

func startElevatedHiddenProgram(program string, args []string) (windows.Handle, error) {
	file, err := windows.UTF16PtrFromString(program)
	if err != nil {
		return 0, err
	}
	parameters, err := windows.UTF16PtrFromString(windows.ComposeCommandLine(args))
	if err != nil {
		return 0, err
	}
	directory, err := windows.UTF16PtrFromString(filepath.Dir(program))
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
		return 0, callErr
	}
	if info.process == 0 {
		return 0, errors.New("Windows did not return an elevated process")
	}
	return info.process, nil
}
