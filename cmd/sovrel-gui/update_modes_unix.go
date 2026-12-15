//go:build darwin || linux

package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"sovrel.local/sovrel/internal/update"
)

func launchUnixDesktopUpdate(cli string, rollback bool, pid int, channel string, background bool, approve func([]string) error) error {
	request := rand.Text()
	args := []string{"update", "--desktop", "--wait-pid", strconv.Itoa(pid), "--channel", channel, "--desktop-request", request}
	if rollback {
		args = append(args, "--rollback")
	} else {
		args = append(args, "--yes")
	}
	if err := approve(args); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Minute)
	defer cancel()
	if err := waitUnixDesktopUpdate(ctx, cli, request, "ready", 0); err != nil {
		return fmt.Errorf("prepare the signed desktop update: %w", err)
	}
	targets, err := update.InstalledDesktopTargets()
	if err != nil {
		return err
	}
	return startUnixDesktop(targets.GUI, "--desktop-update-reopen", request, strconv.Itoa(pid), strconv.FormatBool(background))
}

func runDesktopUpdateMode(args []string) (bool, error) {
	if len(args) > 0 && args[0] == "--after-update" {
		return handleUpdateArrival(args)
	}
	if len(args) == 0 || args[0] != "--desktop-update-reopen" {
		return false, nil
	}
	if len(args) != 4 {
		return true, errors.New("invalid desktop reopen arguments")
	}
	pid, err := strconv.Atoi(args[2])
	if err != nil || pid <= 0 {
		return true, errors.New("invalid desktop process ID")
	}
	background, err := strconv.ParseBool(args[3])
	if err != nil {
		return true, err
	}
	targets, err := update.InstalledDesktopTargets()
	if err != nil {
		return true, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	if err := waitUnixDesktopUpdate(ctx, targets.CLI, args[1], "complete", pid); err != nil && !desktopProcessExited(pid) {
		return true, err
	}
	reopen := []string{"--after-update", args[1]}
	if background {
		reopen = append(reopen, "--background")
	}
	return true, reopenUnixDesktop(targets.GUI, reopen)
}

// Reopen after either outcome once the original app has exited. A failed stage
// leaves the current app open, so the preparation wait reports that error directly.
func waitUnixDesktopUpdate(ctx context.Context, cli, request, want string, parentPID int) error {
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	startDeadline := time.Now().Add(10 * time.Second)
	for {
		status, err := update.ReadDesktopUpdateStatus(cli)
		matched := err == nil && status.Request == request
		if matched && desktopProcessExited(parentPID) {
			if status.State == want || want == "complete" && status.State == "failed" {
				return nil
			}
			if status.State == "failed" {
				return errors.New(status.Message)
			}
		}
		if want == "ready" && !matched && time.Now().After(startDeadline) {
			return errors.New("the update worker did not start or another update is running")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

func desktopProcessExited(pid int) bool {
	return pid == 0 || errors.Is(syscall.Kill(pid, 0), syscall.ESRCH)
}

func startUnixDesktop(gui string, args ...string) error {
	cmd := exec.Command(gui, args...)
	cmd.Dir = filepath.Dir(gui)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("reopen Sovrel: %w", err)
	}
	return cmd.Process.Release()
}
