package app

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/sys/windows"
)

func uninstallWindows(args []string, keepData bool, out io.Writer) error {
	for _, arg := range args {
		if arg == "--help" || arg == "-h" {
			fmt.Fprintln(out, "Usage: sovrel uninstall [--keep-data]")
			return nil
		}
	}
	if !windows.GetCurrentProcessToken().IsElevated() {
		return errors.New("run uninstall from an elevated terminal")
	}
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	programFiles, err := windows.KnownFolderPath(windows.FOLDERID_ProgramFiles, windows.KF_FLAG_DEFAULT)
	if err != nil {
		return err
	}
	installed := filepath.Join(programFiles, "Sovrel", "sovrel.exe")
	if !strings.EqualFold(executable, installed) {
		return errors.New("uninstall requires the installed Sovrel executable")
	}
	if err := checkWindowsProgramPath(filepath.Dir(installed), true); err != nil {
		return err
	}
	if err := checkWindowsProgramPath(installed, false); err != nil {
		return err
	}
	installer := filepath.Join(filepath.Dir(installed), "unins000.exe")
	if info, err := os.Lstat(installer); err == nil && info.Mode().IsRegular() {
		if err := checkWindowsProgramPath(installer, false); err != nil {
			return err
		}
		arguments := []string{"/VERYSILENT", "/SUPPRESSMSGBOXES", "/NORESTART"}
		if keepData {
			arguments = append(arguments, "/KEEPDATA")
		}
		command := exec.Command(installer, arguments...)
		if err := command.Start(); err != nil {
			return err
		}
		if err := command.Process.Release(); err != nil {
			return err
		}
		fmt.Fprintln(out, "Uninstallation started. Local configuration and keys will be removed unless --keep-data was used.")
		return nil
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	helper := filepath.Join(filepath.Dir(installed), "uninstall.ps1")
	if err := checkWindowsProgramPath(helper, false); err != nil {
		return err
	}
	systemDir, err := windows.KnownFolderPath(windows.FOLDERID_System, windows.KF_FLAG_DEFAULT)
	if err != nil {
		return err
	}
	commandArgs := []string{"-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-File", helper, "-ParentPid", strconv.Itoa(os.Getpid())}
	if keepData {
		commandArgs = append(commandArgs, "-KeepData")
	}
	command := exec.Command(filepath.Join(systemDir, "WindowsPowerShell", "v1.0", "powershell.exe"), commandArgs...)
	if err := command.Start(); err != nil {
		return err
	}
	if err := command.Process.Release(); err != nil {
		return err
	}
	fmt.Fprintln(out, "Uninstallation started. Local configuration and keys will be removed unless --keep-data was used.")
	return nil
}
