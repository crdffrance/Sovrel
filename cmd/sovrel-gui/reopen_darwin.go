package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

const macLaunchRequest = "SOVREL_LAUNCH_SERVICES_REQUEST"

// The waiting helper is the old executable, now named Sovrel.previous.
// Directly spawning its successor makes macOS attribute access to the old
// binary. Ask Launch Services to start the installed bundle independently.
func reopenUnixDesktop(gui string, args []string) error {
	if gui != macProtectedGUI {
		return errors.New("expected the installed Sovrel application")
	}
	return openUpdatedMacApp(args, false)
}

// Updaters through 0.1.57 start the new executable directly. Hand that first
// launch back to macOS before initializing the UI or touching any plan. A
// distinct result flag bounds this migration to one hop even if the system
// strips environment variables. New helpers keep --after-update so rolling
// back to an older GUI still reports the outcome and preserves background mode.
func handleUpdateArrival(args []string) (bool, error) {
	if len(args) >= 2 && args[1] != "" && os.Getenv(macLaunchRequest) == args[1] {
		return false, nil
	}
	return true, openUpdatedMacApp(args, true)
}

func macReopenArgs(args []string, legacy bool) ([]string, error) {
	background := len(args) == 3 && args[2] == "--background"
	if (len(args) != 2 && !background) || args[0] != "--after-update" ||
		len(args[1]) < 26 || len(args[1]) > 64 || strings.Trim(args[1], "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567") != "" {
		return nil, errors.New("invalid macOS update request")
	}
	open := []string{"-n"}
	if background {
		open = append(open, "-g")
	}
	mode := "--after-update"
	if legacy {
		mode = "--mac-update-result"
	} else {
		open = append(open, "--env", macLaunchRequest+"="+args[1])
	}
	open = append(open, macProtectedBundle, "--args", mode)
	return append(open, args[1:]...), nil
}

func openUpdatedMacApp(args []string, legacy bool) error {
	launch, err := macReopenArgs(args, legacy)
	if err != nil {
		return err
	}
	if err := trustedMacDesktopBundle(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if output, err := exec.CommandContext(ctx, "/usr/bin/open", launch...).CombinedOutput(); err != nil {
		return fmt.Errorf("reopen the installed Sovrel app via Launch Services: %w: %s", err, strings.TrimSpace(string(output)))
	}
	return nil
}
