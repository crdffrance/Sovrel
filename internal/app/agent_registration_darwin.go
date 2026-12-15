package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

type macJob int

const (
	macUnknown macJob = iota
	macAbsent
	macRunning
	macSpawnFailed
)

// launchctl print succeeds for a KeepAlive job even if no process can start.
// Inspect only top-level fields. Resource coalitions have their own active
// counts and states, unrelated to whether a backup worker is running.
func (r macRegistration) jobState(text string) macJob {
	lines := strings.Split(text, "\n")
	if lines[0] != r.service()+" = {" {
		return macUnknown
	}
	fields := make(map[string]string)
	for _, line := range lines[1:] {
		if !strings.HasPrefix(line, "\t") || strings.HasPrefix(line, "\t\t") {
			continue
		}
		key, value, ok := strings.Cut(line[1:], " = ")
		if ok {
			fields[key] = value
		}
	}
	if fields["path"] != r.plist() {
		return macUnknown
	}
	pid, hasPID := fields["pid"]
	if hasPID {
		n, err := strconv.Atoi(pid)
		if err == nil && n > 0 && fields["state"] == "running" && fields["program"] == macProtectedCLI {
			return macRunning
		}
		return macUnknown
	}
	if r.config == macDesktopConfig && r.account != "" && r.account != "root" &&
		fields["username"] == r.account && fields["active count"] == "0" &&
		fields["state"] == "spawn scheduled" && fields["job state"] == "spawn failed" &&
		(fields["program"] == "/usr/local/bin/sovrel" || fields["program"] == macProtectedCLI) {
		return macSpawnFailed
	}
	return macUnknown
}

func (r macRegistration) inspect(ctx context.Context) (macJob, error) {
	out, err := exec.CommandContext(ctx, "/bin/launchctl", "print", r.service()).CombinedOutput()
	if err == nil {
		return r.jobState(string(out)), nil
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 113 { // service not found
		return macAbsent, nil
	}
	return macUnknown, fmt.Errorf("inspect the macOS backup agent: %w", err)
}

// Only reload our exact personal service (including the old presentation
// link). Never boot out a running, unknown or system job.
func (r macRegistration) canReload(existing, data []byte, job macJob) bool {
	if r.config != macDesktopConfig || job != macSpawnFailed {
		return false
	}
	legacy := bytes.Replace(data, []byte(macProtectedCLI), []byte("/usr/local/bin/sovrel"), 1)
	return bytes.Equal(existing, data) || bytes.Equal(existing, legacy)
}

func (r macRegistration) waitRunning(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	for {
		state, err := r.inspect(ctx)
		if err != nil {
			return err
		}
		switch state {
		case macRunning:
			return nil
		case macSpawnFailed:
			return errors.New("macOS could not start the registered backup agent. Check Login Items & Extensions in System Settings")
		}
		select {
		case <-ctx.Done():
			return errors.New("macOS has not confirmed that the backup agent is running")
		case <-time.After(250 * time.Millisecond):
		}
	}
}
