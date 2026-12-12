package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"sovrel.local/sovrel/internal/update"
)

// The Windows scheduled task restarts the agent after a nonzero exit.
var errAgentRestart = errors.New("agent restarting to load the updated executable")

// The service entry point stays at the default path after that plan is removed.
func agentEnableConfig(defaultConfig string) (Config, string, error) {
	if !PlanRemoved(defaultConfig) {
		c, err := readConfig(defaultConfig)
		return c, defaultConfig, err
	}
	plans, err := ListPlans(defaultConfig)
	if err != nil {
		return Config{}, "", err
	}
	for _, plan := range plans {
		c, err := readConfig(plan.Config)
		if err != nil || c.LocalVault == "" || validateAgentTasks(c) != nil || checkRegular(desktopSetupMarker(c.LocalVault)) == nil {
			continue
		}
		if _, err := os.Stat(c.LocalVault); err == nil {
			return c, plan.Config, nil
		}
	}
	return Config{}, "", nil // The supervisor can wait for a new plan.
}

type agentFailure struct {
	When   time.Time
	Detail string
}

func recordWindowsAgentFailure(config string, cause error) {
	if runtime.GOOS != "windows" {
		return
	}
	detail := "could not read the backup plan configuration"
	if c, err := readConfig(config); err == nil {
		journal := newRunLog(io.Discard)
		journal.protect(c)
		detail = journal.redact(cause.Error())
	}
	if len(detail) > 2048 {
		detail = detail[:2048] + "…"
	}
	data, err := json.Marshal(agentFailure{When: time.Now(), Detail: detail})
	if err == nil {
		// The cache itself may be the reason the agent could not start.
		_ = saveAgentRecord(filepath.Dir(config), config+".agent-error.json", data)
	}
}

func readWindowsAgentFailure(config string, since time.Time) string {
	if runtime.GOOS != "windows" {
		return ""
	}
	path := config + ".agent-error.json"
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 8192 {
		return ""
	}
	data, err := readDaemonStateFile(path)
	if err != nil {
		return ""
	}
	var report agentFailure
	if json.Unmarshal(data, &report) != nil || report.When.IsZero() || report.When.Before(since) {
		return ""
	}
	return report.Detail
}

// runPlanSupervisor keeps one scheduler per independent repository. Each
// scheduler owns its own state directory and lock; adding a plan starts it
// without restarting the installed OS service.
func runPlanSupervisor(ctx context.Context, defaultConfig string, out, log io.Writer) error {
	return runPlanSupervisorWithInterval(ctx, defaultConfig, out, log, time.Minute)
}

func runPlanSupervisorWithInterval(ctx context.Context, defaultConfig string, out, log io.Writer, interval time.Duration) error {
	type worker struct {
		cancel context.CancelFunc
		done   chan error
	}
	workers := make(map[string]worker)
	journal := newRunLog(log)
	executable, _ := os.Executable()
	initialBinary := agentBinaryInfo(executable)
	windowsInstalled := false
	if runtime.GOOS == "windows" {
		if targets, err := update.InstalledDesktopTargets(); err == nil {
			windowsInstalled = strings.EqualFold(filepath.Clean(executable), targets.CLI)
		}
	}
	drain := make(chan struct{})
	restarting := false
	defer func() {
		if !restarting {
			for _, w := range workers {
				w.cancel()
			}
		}
		for _, w := range workers {
			select {
			case <-w.done:
			case <-ctx.Done():
				w.cancel()
				<-w.done
			}
		}
	}()
	refresh := func() error {
		plans, err := ListPlans(defaultConfig)
		if err != nil {
			return err
		}
		active := make(map[string]bool, len(plans))
		for _, plan := range plans {
			if DesktopSetupPending(plan.Config) {
				continue
			}
			active[plan.Config] = true
			if _, ok := workers[plan.Config]; ok {
				continue
			}
			workerCtx, cancel := context.WithCancel(ctx)
			done := make(chan error, 1)
			workers[plan.Config] = worker{cancel: cancel, done: done}
			journal.info("Starting plan %s.", plan.Name)
			go func(plan Plan) {
				defer cancel()
				err := runDaemonUntilRestart(workerCtx, drain, plan.Config, out, log)
				if err != nil && workerCtx.Err() == nil {
					recordWindowsAgentFailure(plan.Config, err)
					journal.warn("Plan %s stopped: %s", plan.Name, DesktopErrorMessage(plan.Config, err))
				}
				done <- err
			}(plan)
		}
		for config, w := range workers {
			if active[config] {
				select {
				case <-w.done:
					delete(workers, config)
				default:
				}
				continue
			}
			w.cancel()
			<-w.done
			delete(workers, config)
		}
		return nil
	}
	if err := refresh(); err != nil {
		recordWindowsAgentFailure(defaultConfig, err)
		return err
	}
	if len(workers) == 0 && !PlanRemoved(defaultConfig) {
		return fmt.Errorf("no configured backup plans under %s", defaultConfig)
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			if (windowsInstalled || executable == "/usr/local/bin/sovrel") && agentBinaryReplaced(executable, initialBinary) {
				journal.info("Installed binary changed. Finishing active operations before restarting the agent.")
				restarting = true
				close(drain)
				if windowsInstalled {
					return errAgentRestart
				}
				return nil
			}
			if err := refresh(); err != nil {
				journal.warn("Could not refresh backup plans: %v", err)
			}
		}
	}
}

func agentBinaryInfo(executable string) os.FileInfo {
	file, err := os.Open(executable)
	if err != nil {
		return nil
	}
	defer file.Close()
	info, _ := file.Stat() // Capture the file ID before Windows renames the executable.
	return info
}

func agentBinaryReplaced(executable string, initial os.FileInfo) bool {
	if initial == nil {
		return false
	}
	current := agentBinaryInfo(executable)
	return current != nil && !os.SameFile(initial, current)
}
