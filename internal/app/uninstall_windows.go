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
	installed := filepath.Join(os.Getenv("ProgramFiles"), "Sovrel", "sovrel.exe")
	if !strings.EqualFold(executable, installed) {
		return errors.New("uninstall requires the installed Sovrel executable")
	}
	installer := filepath.Join(filepath.Dir(installed), "unins000.exe")
	if info, err := os.Stat(installer); err == nil && info.Mode().IsRegular() {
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
	data, err := os.ReadFile(helper)
	if err != nil {
		return err
	}
	staged, err := os.CreateTemp("", "sovrel-uninstall-*.ps1")
	if err != nil {
		return err
	}
	if _, err := staged.Write(data); err != nil {
		staged.Close()
		os.Remove(staged.Name())
		return err
	}
	if err := staged.Close(); err != nil {
		os.Remove(staged.Name())
		return err
	}
	commandArgs := []string{"-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-File", staged.Name(), "-ParentPid", strconv.Itoa(os.Getpid())}
	if keepData {
		commandArgs = append(commandArgs, "-KeepData")
	}
	command := exec.Command("powershell.exe", commandArgs...)
	if err := command.Start(); err != nil {
		os.Remove(staged.Name())
		return err
	}
	if err := command.Process.Release(); err != nil {
		return err
	}
	fmt.Fprintln(out, "Uninstallation started. Local configuration and keys will be removed unless --keep-data was used.")
	return nil
}
