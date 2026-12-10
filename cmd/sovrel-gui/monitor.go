package main

import (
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
				data, err := app.ReadDesktopPlan(plan.Config)
				if err == nil {
					s.handleAgentStatus(plan.Name, data, last)
					if s.onAgentStatus != nil {
						s.onAgentStatus(plan, data)
					}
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
	lastSuccess       time.Time
	lastLogged        string
	backupNotice      string
	maintenanceNotice string
}

func (s *Service) handleAgentStatus(plan string, status app.DesktopPlanState, last map[string]*agentNoticeState) {
	state := last[plan]
	if state == nil {
		state = &agentNoticeState{}
		last[plan] = state
	}
	opts := s.currentNotificationOptions()
	problems := strings.Join(nonEmpty(status.BackupError, status.VerifyError, status.PruneError), "\n")
	if problems != state.lastLogged {
		if problems != "" && s.onLine != nil {
			s.onLine("Scheduled plan " + plan + ": " + problems)
		}
		state.lastLogged = problems
	}
	backupError := status.BackupError
	if backupError == "" {
		state.backupNotice = ""
	} else if backupError != state.backupNotice && opts.Enabled && opts.BackupFailures {
		if s.notify("Backup failed", plan+": the scheduled backup failed. Open Sovrel for details.") == nil {
			state.backupNotice = backupError
		}
	}
	maintenanceError := status.VerifyError + "\n" + status.PruneError
	if strings.TrimSpace(maintenanceError) == "" {
		state.maintenanceNotice = ""
	} else if maintenanceError != state.maintenanceNotice && opts.Enabled && opts.MaintenanceFailures {
		if s.notify("Backup maintenance failed", plan+": verification or retention failed. Open Sovrel for details.") == nil {
			state.maintenanceNotice = maintenanceError
		}
	}
	success := status.LastSuccess
	if state.seen && success.After(state.lastSuccess) && opts.Enabled && opts.BackupSuccess {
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
