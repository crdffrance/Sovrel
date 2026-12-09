package main

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"time"

	"sovrel.local/sovrel/internal/app"
)

func (s *Service) monitorAgent(ctx context.Context) {
	timer := time.NewTicker(45 * time.Second)
	defer timer.Stop()
	last := make(map[string]string)
	for {
		plans, err := s.Plans()
		if err == nil {
			for _, plan := range plans {
				if setup, _ := setupState(plan.Config); setup {
					continue
				}
				var output, logs bytes.Buffer
				err := app.Run(ctx, []string{"--config", plan.Config, "agent", "status"}, &output, &logs)
				if err == nil {
					problems := agentErrors(output.String())
					if problems != "" && problems != last[plan.Name] {
						if s.notificationsEnabled.Load() {
							_ = s.notify("Backup plan needs attention", plan.Name+": open Sovrel to review the agent error.")
						}
						if s.onLine != nil {
							s.onLine("Scheduled plan " + plan.Name + ": " + problems)
						}
					}
					last[plan.Name] = problems
				}
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
	}
}

func agentErrors(status string) string {
	var found []string
	for _, line := range strings.Split(status, "\n") {
		if strings.HasPrefix(line, "last_error=") || strings.HasPrefix(line, "last_verify_error=") || strings.HasPrefix(line, "last_prune_error=") {
			found = append(found, line)
		}
	}
	return strings.Join(found, "\n")
}

func (s *Service) notify(title, body string) error {
	if s.onNotify == nil {
		return fmt.Errorf("system notifications are unavailable")
	}
	return s.onNotify(title, body)
}

func (s *Service) EnableNotifications() (string, error) {
	if err := s.notify("Sovrel alerts enabled", "Backup failures will appear here while Sovrel is running in the tray."); err != nil {
		return "", fmt.Errorf("could not deliver a test notification: %w", err)
	}
	return "Test notification submitted. Check the operating system's notification settings if it does not appear.", nil
}

func (s *Service) StartupStatus() (bool, error) { return desktopStartupStatus() }

func (s *Service) SetStartup(enabled bool) (string, error) {
	if err := setDesktopStartup(enabled); err != nil {
		return "", err
	}
	if enabled {
		return "Sovrel will open in the system tray when you sign in.", nil
	}
	return "Sovrel will no longer open when you sign in. The scheduled backup agent is unchanged.", nil
}
