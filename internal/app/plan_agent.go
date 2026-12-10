package app

import (
	"context"
	"fmt"
	"io"
	"os"
	"time"
)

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
	initialBinary, _ := os.Stat(executable)
	defer func() {
		for _, w := range workers {
			w.cancel()
		}
		for _, w := range workers {
			<-w.done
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
			go func(config string) { done <- runDaemon(workerCtx, config, out, log) }(plan.Config)
		}
		for config, w := range workers {
			if active[config] {
				select {
				case err := <-w.done:
					delete(workers, config)
					if err != nil && ctx.Err() == nil {
						journal.warn("Plan %s stopped: %v", config, err)
					}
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
			if executable == "/usr/local/bin/sovrel" && initialBinary != nil {
				if current, err := os.Stat(executable); err == nil && !os.SameFile(initialBinary, current) {
					journal.info("Installed binary changed; restarting the agent.")
					return nil
				}
			}
			if err := refresh(); err != nil {
				journal.warn("Could not refresh backup plans: %v", err)
			}
		}
	}
}
