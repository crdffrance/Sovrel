//go:build windows

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
	sovrelapp "sovrel.local/sovrel/internal/app"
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
	return startElevatedProgram(program, args, windows.SW_HIDE)
}

func startElevatedProgram(program string, args []string, show int32) (windows.Handle, error) {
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
		verb: verb, file: file, parameters: parameters, directory: directory, show: show,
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

func ensureDesktopElevation(args []string) (bool, error) {
	if override := os.Getenv("SOVREL_CONFIG"); override != "" {
		programData, err := windows.KnownFolderPath(windows.FOLDERID_ProgramData, windows.KF_FLAG_DEFAULT)
		if err != nil {
			return false, err
		}
		absolute, err := filepath.Abs(override)
		if err != nil {
			return false, err
		}
		canonical := filepath.Join(programData, "Sovrel", "config.yaml")
		if !strings.EqualFold(filepath.Clean(absolute), filepath.Clean(canonical)) {
			if windows.GetCurrentProcessToken().IsElevated() {
				return false, errors.New("the elevated CRDF Sovrel desktop app cannot open a custom SOVREL_CONFIG profile")
			}
			return false, nil // A personal profile stays in its unprivileged process.
		}
	}
	installed, err := installedDesktopPath()
	if err != nil {
		return false, err
	}
	current, err := os.Executable()
	if err != nil {
		return false, err
	}
	if !strings.EqualFold(filepath.Clean(current), filepath.Clean(installed)) {
		return false, nil
	}
	prompt, err := desktopApproval(windows.GetCurrentProcessToken().IsElevated(), sovrelapp.ValidateWindowsDesktopProfile())
	if err != nil {
		if errors.Is(err, sovrelapp.ErrWindowsProfileACL) && windows.GetCurrentProcessToken().IsElevated() {
			return true, reviewWindowsProfile()
		}
		showDesktopAccessError("Cannot open the system backup profile.\n\n" + err.Error())
		return false, err
	}
	if !prompt {
		return false, nil
	}
	process, err := startElevatedProgram(installed, args, windows.SW_SHOWNORMAL)
	if err != nil {
		message := "Administrator approval is required to manage CRDF Sovrel system backups.\n\n" + err.Error()
		showDesktopAccessError(message)
		return false, fmt.Errorf("administrator approval is required to manage system backups: %w", err)
	}
	defer windows.CloseHandle(process)
	return true, nil
}

// Access denied is a reason to ask Windows for approval, never proof that a
// profile is safe. Recheck the entire profile after UAC, before creating a UI.
func desktopApproval(elevated bool, validation error) (bool, error) {
	if elevated {
		return false, validation
	}
	// Legacy, user-managed plans stay in the unprivileged process.
	return validation == nil || errors.Is(validation, os.ErrPermission), nil
}

func showDesktopAccessError(message string) {
	body, _ := windows.UTF16PtrFromString(message)
	title, _ := windows.UTF16PtrFromString("CRDF Sovrel")
	_, _ = windows.MessageBox(0, body, title, windows.MB_OK|windows.MB_ICONWARNING)
}
