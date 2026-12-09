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
	last := make(map[string]*agentNoticeState)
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
					s.handleAgentStatus(plan.Name, output.String(), last)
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

type agentNoticeState struct {
	seen              bool
	lastSuccess       string
	lastLogged        string
	backupNotice      string
	maintenanceNotice string
}

func (s *Service) handleAgentStatus(plan, status string, last map[string]*agentNoticeState) {
	state := last[plan]
	if state == nil {
		state = &agentNoticeState{}
		last[plan] = state
	}
	fields := statusFields(status)
	opts := s.currentNotificationOptions()
	problems := agentErrors(status)
	if problems != state.lastLogged {
		if problems != "" && s.onLine != nil {
			s.onLine("Scheduled plan " + plan + ": " + problems)
		}
		state.lastLogged = problems
	}
	backupError := fields["last_error"]
	if backupError == "" {
		state.backupNotice = ""
	} else if backupError != state.backupNotice && opts.Enabled && opts.BackupFailures {
		if s.notify("Backup failed", plan+": the scheduled backup failed. Open Sovrel for details.") == nil {
			state.backupNotice = backupError
		}
	}
	maintenanceError := fields["last_verify_error"] + "\n" + fields["last_prune_error"]
	if strings.TrimSpace(maintenanceError) == "" {
		state.maintenanceNotice = ""
	} else if maintenanceError != state.maintenanceNotice && opts.Enabled && opts.MaintenanceFailures {
		if s.notify("Backup maintenance failed", plan+": verification or retention failed. Open Sovrel for details.") == nil {
			state.maintenanceNotice = maintenanceError
		}
	}
	success := fields["last_success"]
	if state.seen && success != "" && success != state.lastSuccess && opts.Enabled && opts.BackupSuccess {
		_ = s.notify("Backup completed", plan+": a new restore point is available.")
	}
	state.lastSuccess, state.seen = success, true
}

func (s *Service) setNotificationOptions(options notificationOptions) {
	s.notificationOptions.Store(&options)
}

func (s *Service) currentNotificationOptions() notificationOptions {
	if options := s.notificationOptions.Load(); options != nil {
		return *options
	}
	return notificationOptions{Enabled: true, BackupFailures: true, MaintenanceFailures: true, Updates: true}
}

func (s *Service) notifyFor(kind, title, body string) error {
	options := s.currentNotificationOptions()
	if !options.Enabled {
		return nil
	}
	switch kind {
	case "backup-failure":
		if !options.BackupFailures {
			return nil
		}
	case "maintenance-failure":
		if !options.MaintenanceFailures {
			return nil
		}
	case "backup-success":
		if !options.BackupSuccess {
			return nil
		}
	case "update":
		if !options.Updates {
			return nil
		}
	default:
		return fmt.Errorf("unsupported notification category")
	}
	return s.notify(title, body)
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
	if err := s.notify("Sovrel notifications are working", "Alerts selected in Settings will appear while Sovrel is running."); err != nil {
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
