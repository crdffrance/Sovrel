package update

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"sovrel.local/sovrel/internal/filelock"
)

// AgentProtocol is a read-only capability probe of the already verified,
// staged CLI. A regular Sovrel release without console support cannot replace
// an enrolled system agent through the scheduled updater.
const AgentProtocol = "sovrel-console-update-v1"

var ErrAgentIncompatible = errors.New("signed release lacks the required console agent protocol")

func (c *Client) preflight(ctx context.Context, staged string) error {
	if c.paired {
		probe, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		cmd := exec.CommandContext(probe, staged, "--console-protocol")
		hideUpdateConsole(cmd)
		if b, err := cmd.Output(); err != nil || strings.TrimSpace(string(b)) != AgentProtocol {
			return ErrAgentIncompatible
		}
	}
	if c.beforeInstall != nil {
		return c.beforeInstall()
	}
	return nil
}

// The updater already holds the installed CLI's inode lock at preflight.
// Also protect its replacement while the final health checks can still
// roll it back. A personal backup may open the new executable by then.
func (c *Client) guardSwap(ctx context.Context, staged string) (*os.File, error) {
	if err := c.preflight(ctx, staged); err != nil {
		return nil, err
	}
	if !c.paired || runtime.GOOS == "windows" {
		return nil, nil
	}
	f, err := os.Open(staged)
	if err != nil {
		return nil, err
	}
	if err := filelock.Lock(f); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// AgentPolicy checks installation, privileges and local policy without a network request.
func AgentPolicy(version string) (string, error) {
	targets, err := elevatedAutomaticTarget()
	if err != nil {
		return "", err
	}
	if _, err = orderInstalled(version); err != nil {
		return "", err
	}
	return readAutomaticPolicy(targets.CLI + ".update-policy")
}

// RunPairedAutomatic uses the same policy, client, verification, installation
// lock and recovery path as --scheduled. A nil check is a normal timer tick.
func RunPairedAutomatic(ctx context.Context, version string, out io.Writer, check func() error) (string, error) {
	c := NewClient()
	c.paired = true
	return c.runAutomatic(ctx, version, out, check)
}

func policyCheck(path, policy string, check func() error) func() error {
	return func() error {
		current, err := readAutomaticPolicy(path)
		if err != nil {
			return err
		}
		if current != policy {
			return errors.New("automatic update policy changed")
		}
		if check != nil {
			return check()
		}
		return nil
	}
}
