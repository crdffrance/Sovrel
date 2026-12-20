package app

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"sovrel.local/sovrel/internal/update"
)

const (
	dsmCLI     = "/volume1/sovrel-admin/bin/sovrel"
	dsmConfig  = "/volume1/sovrel-admin/config.yaml"
	dsmService = "sovrel-dsm.service"
	dsmUnit    = "/etc/systemd/system/" + dsmService
)

// Task Scheduler and the Linux user service restart the agent after a nonzero exit.
var errAgentRestart = errors.New("agent restarting to load the updated executable")

// The service entry point stays at the default path after that plan is removed.
func agentEnableConfig(defaultConfig string) (Config, string, error) {
	plans, err := ListPlans(defaultConfig)
	if err != nil {
		return Config{}, "", err
	}
	for _, plan := range plans {
		c, ready, err := initializedAgentPlan(plan.Config)
		if err != nil {
			if plan.Config == defaultConfig {
				return Config{}, "", err
			}
			continue
		}
		if ready {
			return c, plan.Config, nil
		}
	}
	return Config{}, "", nil // The supervisor can wait for a new plan.
}

func initializedAgentPlan(config string) (Config, bool, error) {
	c, err := readConfig(config)
	if errors.Is(err, os.ErrNotExist) {
		return Config{}, false, nil
	}
	if err != nil {
		return Config{}, false, err
	}
	if c.LocalVault == "" || checkRegular(desktopSetupMarker(c.LocalVault)) == nil {
		return c, false, nil
	}
	if err := checkRegular(c.LocalVault); errors.Is(err, os.ErrNotExist) {
		return c, false, nil
	} else if err != nil {
		return Config{}, false, err
	}
	return c, true, validateAgentTasks(c)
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
	return runPlanSupervisorWithInterval(ctx, defaultConfig, out, log, 5*time.Second)
}

func runPlanSupervisorWithInterval(ctx context.Context, defaultConfig string, out, log io.Writer, interval time.Duration) error {
	ctx = context.WithValue(ctx, liveProfileKey{}, defaultConfig)
	type worker struct {
		cancel context.CancelFunc
		done   chan error
	}
	workers := make(map[string]worker)
	journal := newRunLog(log)
	executable, _ := os.Executable()
	initialBinary := agentBinaryInfo(executable)
	var unitPath string
	var initialUnit os.FileInfo
	if runtime.GOOS == "linux" && executable == "/usr/local/bin/sovrel" && defaultConfig == "/etc/sovrel/config.yaml" {
		unitPath = "/etc/systemd/system/sovrel-daemon.service"
	} else if runtime.GOOS == "linux" && executable == dsmCLI && defaultConfig == dsmConfig {
		unitPath = dsmUnit
	}
	if unitPath != "" {
		initialUnit = agentBinaryInfo(unitPath)
	}
	windowsInstalled := false
	linuxUserAgent := runtime.GOOS == "linux" && executable == "/usr/local/bin/sovrel-gui"
	if runtime.GOOS == "windows" {
		if targets, err := update.InstalledDesktopTargets(); err == nil {
			windowsInstalled = strings.EqualFold(filepath.Clean(executable), targets.CLI)
		}
	}
	slots := make(chan struct{}, 1) // One scheduled operation per supervisor, with parallel I/O inside each operation.
	drain := make(chan struct{})
	restarting := false
	// Keep reporting while workers drain, including their final state writes.
	watch, stop := context.WithCancel(ctx)
	defer stop()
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
		if err := checkSystemAgentPlanAccess(defaultConfig, ""); err != nil {
			return err
		}
		plans, err := ListPlans(defaultConfig)
		if err != nil {
			return err
		}
		active := make(map[string]bool, len(plans))
		for _, plan := range plans {
			if err := checkSystemAgentPlanAccess(defaultConfig, plan.Config); err != nil {
				recordWindowsAgentFailure(plan.Config, err)
				journal.warn("Could not start plan %s: %s", plan.Name, err)
				continue
			}
			if _, ok := workers[plan.Config]; ok {
				active[plan.Config] = true
				continue
			}
			_, ready, err := initializedAgentPlan(plan.Config)
			if err != nil {
				recordWindowsAgentFailure(plan.Config, err)
				journal.warn("Could not start plan %s: %s", plan.Name, DesktopErrorMessage(plan.Config, err))
			}
			if !ready || err != nil {
				continue
			}
			active[plan.Config] = true
			workerCtx, cancel := context.WithCancel(ctx)
			done := make(chan error, 1)
			workers[plan.Config] = worker{cancel: cancel, done: done}
			journal.info("Starting plan %s.", plan.Name)
			go func(plan Plan) {
				defer cancel()
				err := runDaemonUntilRestart(workerCtx, drain, slots, plan.Config, out, log)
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
	if len(workers) == 0 {
		journal.info("Waiting for a backup plan.")
	}
	watch = context.WithValue(watch, updateDrain{}, (<-chan struct{})(drain))
	go monitorConsole(context.WithValue(watch, updateSlots{}, slots), defaultConfig, log)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			if (windowsInstalled || linuxUserAgent || executable == "/usr/local/bin/sovrel" || unitPath == dsmUnit && initialUnit != nil || runtime.GOOS == "darwin" && executable == macProtectedCLI) && agentBinaryReplaced(executable, initialBinary) ||
				initialUnit != nil && agentBinaryReplaced(unitPath, initialUnit) {
				journal.info("Installed binary or service changed. Finishing active operations before restarting the agent.")
				restarting = true
				close(drain)
				// An update worker may still be health-checking the new
				// executables. Wait for the worker and its receipt before
				// the OS restarts this service and terminates its children.
				select {
				case slots <- struct{}{}:
					<-slots
				case <-ctx.Done():
				}
				if windowsInstalled || linuxUserAgent {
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
