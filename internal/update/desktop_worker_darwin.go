//go:build darwin

package update

import (
	"context"
	"errors"
	"os"
	"syscall"
	"time"
)

func requireDesktopElevation() error {
	if os.Geteuid() != 0 {
		return errors.New("desktop updates require administrator approval")
	}
	return nil
}

func desktopProgramFiles() (string, error) {
	return "", errors.New("Windows Program Files is unavailable on macOS")
}

func waitForDesktopProcess(ctx context.Context, pid int) error {
	deadline := time.NewTimer(2 * time.Minute)
	defer deadline.Stop()
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		err := syscall.Kill(pid, 0)
		if errors.Is(err, syscall.ESRCH) {
			return nil
		}
		if err != nil && !errors.Is(err, syscall.EPERM) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline.C:
			return errors.New("Sovrel desktop did not close before the update")
		case <-ticker.C:
		}
	}
}

func cleanupDesktopWorker(path string) { _ = os.Remove(path) }
