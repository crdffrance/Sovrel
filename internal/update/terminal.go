package update

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"
)

// RunLinuxTerminal waits for the installation and its health checks. Linux
// can replace a running executable, so no worker or desktop restart is needed.
func (c *Client) RunLinuxTerminal(ctx context.Context, target string, candidate *Candidate, rollback bool, out io.Writer) (string, error) {
	if rollback != (candidate == nil) {
		return "", errors.New("invalid Linux update request")
	}
	targets, err := InstalledDesktopTargets()
	if err != nil {
		return "", err
	}
	if target != targets.CLI && target != dsmCLI {
		return "", errors.New("expected an installed Linux executable")
	}
	if target == dsmCLI || errors.Is(regularFile(targets.GUI), os.ErrNotExist) {
		if rollback {
			return Rollback(ctx, target)
		}
		if err := c.Apply(ctx, candidate, target); err != nil {
			return "", err
		}
		return candidate.Tag, nil
	}
	if os.Geteuid() != 0 {
		return "", errors.New("run the installed Sovrel update command as root")
	}
	if err := regularFile(targets.CLI); err != nil {
		return "", err
	}
	if err := regularFile(targets.GUI); err != nil {
		return "", err
	}
	return c.runTerminalPair(ctx, targets, candidate, rollback, out)
}

func (c *Client) runTerminalPair(ctx context.Context, targets DesktopTargets, candidate *Candidate, rollback bool, out io.Writer) (string, error) {
	lock, err := lockUpdate(targets.CLI)
	if err != nil {
		return "", err
	}
	defer unlockUpdate(lock)

	// Publish the result while holding the same lock as scheduled updates.
	// A running GUI can then recognize that an upgrade has already completed.
	var version string
	if rollback {
		version, err = rollbackDesktopPair(ctx, targets, nil)
	} else {
		version = candidate.Tag
		err = c.applyDesktopPair(ctx, candidate, targets, nil)
	}
	status := DesktopUpdateStatus{State: "complete", Version: version, Time: time.Now().UTC(), Message: "Sovrel was updated to " + version + "."}
	if rollback {
		status.Message = "Sovrel was restored to " + version + "."
	}
	if err != nil {
		status.State, status.Message = "failed", err.Error()
	}
	if statusErr := writeDesktopUpdateStatus(targets.CLI, status); statusErr != nil {
		fmt.Fprintf(out, "Could not save update status: %v\n", statusErr)
	}
	return version, err
}
