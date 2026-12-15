package main

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"sovrel.local/sovrel/internal/app"
)

func (s *Service) monitorAgent(ctx context.Context) {
	timer := time.NewTicker(time.Second)
	defer timer.Stop()
	last := make(map[string]*agentNoticeState)
	allInterval := 45 * time.Second
	if s.onBackupActivity != nil || s.onAgentActivity != nil || s.onAgentAttention != nil {
		allInterval = 2 * time.Second
	}
	var backups []scheduledBackup
	var maintenance string
	var agentActive, agentObserved, needsAttention bool
	var nextAll time.Time
	poll := func(plan app.Plan) app.DesktopPlanState {
		if setup, _ := setupState(plan.Config); setup {
			return app.DesktopPlanState{}
		}
		data, err := app.ReadDesktopPlan(plan.Config)
		if err != nil && data.AgentError == "" {
			data.AgentError = "Cannot read background agent status."
		}
		s.handleAgentStatus(plan.Name, data, last)
		if s.onAgentStatus != nil {
			s.onAgentStatus(plan, data)
		}
		return data
	}
	for {
		if now := time.Now(); !now.Before(nextAll) {
			nextAll = now.Add(allInterval)
			if plans, err := s.Plans(); err == nil {
				var activeBackups []scheduledBackup
				var maintenanceTask string
				var anyTask, anyProblem bool
				for _, plan := range plans {
					data := poll(plan)
					anyProblem = anyProblem || agentProblemText(data) != ""
					if data.AgentRunning && data.ActiveTask == "backup" {
						activeBackups = append(activeBackups, scheduledBackup{
							config: plan.Config, id: data.BackupID, label: displayPlan(plan.Name, data.DisplayName),
						})
					}
					if data.AgentRunning {
						switch data.ActiveTask {
						case "verify":
							maintenanceTask = "Verify"
						case "prune":
							maintenanceTask = "Retention cleanup"
						}
					}
					anyTask = anyTask || data.AgentRunning && data.ActiveTask != ""
				}
				if s.onMaintenanceActivity != nil && maintenanceTask != maintenance {
					maintenance = maintenanceTask
					s.onMaintenanceActivity(maintenance)
				}
				if s.onBackupActivity != nil && !slices.Equal(backups, activeBackups) {
					backups = activeBackups
					s.onBackupActivity(activeBackups)
				}
				if s.onAgentAttention != nil && needsAttention != anyProblem {
					needsAttention = anyProblem
					s.onAgentAttention(anyProblem)
				}
				if s.onAgentActivity != nil && (!agentObserved || anyTask != agentActive) {
					agentObserved, agentActive = true, anyTask
					s.onAgentActivity(anyTask)
				}
			}
		} else {
			name := s.selectedPlan()
			if config, err := app.PlanConfigPath(app.DefaultConfigPath(), name); err == nil {
				poll(app.Plan{Name: name, Config: config})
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

func agentProblemText(state app.DesktopPlanState) string {
	missingAgent := ""
	if state.BackupInterval != "off" && state.BackupInterval != "" && !state.AgentRunning {
		missingAgent = "Automatic backups are enabled, but the background agent is not running."
	}
	partial := ""
	if state.SkippedLockedFiles+state.SkippedSourceEntries > 0 {
		partial = "The latest backup omitted files. Review its restore point."
	}
	stale := ""
	complete := state.LastComplete
	if complete.IsZero() && partial == "" {
		complete = state.LastSuccess
	}
	if !state.PauseUntil.After(time.Now()) && app.ProtectionOverdue(time.Now(), state.BackupInterval, state.ProtectionMaxAge, complete, state.ProtectionSince) {
		stale = "No recent complete restore point. Review the backup schedule and latest activity."
	}
	return strings.Join(nonEmpty(state.ChangeAlert, missingAgent, partial, stale, state.AgentError, state.BackupError, state.VerifyError, state.PruneError), "\n")
}

func (s *Service) handleAgentStatus(plan string, status app.DesktopPlanState, last map[string]*agentNoticeState) {
	state := last[plan]
	if state == nil {
		state = &agentNoticeState{}
		last[plan] = state
	}
	opts := s.currentNotificationOptions()
	planLabel := displayPlan(plan, status.DisplayName)
	problems := agentProblemText(status)
	if problems != state.lastLogged {
		if problems != "" && s.onLine != nil {
			s.onLine("Scheduled plan " + plan + ": " + problems)
		}
		state.lastLogged = problems
	}
	backupError := status.BackupError
	if backupError == "" && (status.AgentError != "" || status.BackupInterval != "" && status.BackupInterval != "off" && !status.AgentRunning || !status.PauseUntil.After(time.Now()) && app.ProtectionOverdue(time.Now(), status.BackupInterval, status.ProtectionMaxAge, status.LastComplete, status.ProtectionSince)) {
		backupError = problems
	}
	if backupError == "" {
		state.backupNotice = ""
	} else if backupError != state.backupNotice && opts.Enabled && opts.BackupFailures {
		if s.notify("Backup failed", planLabel+" · "+tr("See Activity for details.")) == nil {
			state.backupNotice = backupError
		}
	}
	maintenanceError := status.ChangeAlert + status.VerifyError + "\n" + status.PruneError
	if strings.TrimSpace(maintenanceError) == "" {
		state.maintenanceNotice = ""
	} else if maintenanceError != state.maintenanceNotice && opts.Enabled && opts.MaintenanceFailures {
		label := "Maintenance failed"
		if status.ChangeAlert != "" {
			label = "Unusual changes · Cleanup paused"
		}
		if s.notify(label, planLabel+" · "+tr("See Activity for details.")) == nil {
			state.maintenanceNotice = maintenanceError
		}
	}
	success := status.LastScheduledSuccess
	if state.seen && success.After(state.lastSuccess) && opts.Enabled {
		omitted := status.SkippedLockedFiles + status.SkippedSourceEntries
		if omitted > 0 && opts.BackupFailures {
			_ = s.notify("Partial backup saved", planLabel+" · "+tr("See Restore for omitted entries."))
		} else if omitted == 0 && opts.BackupSuccess {
			_ = s.notify("Backup completed", planLabel+" · "+tr("New restore point saved."))
		}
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

func quietNow(period string, h int) bool {
	switch period {
	case "20–08":
		return h >= 20 || h < 8
	case "22–07":
		return h >= 22 || h < 7
	case "23–06":
		return h >= 23 || h < 6
	}
	return false
}
func (s *Service) notify(title, body string) error {
	if title != "Test notification" && quietNow(s.currentNotificationOptions().QuietHours, time.Now().Hour()) {
		return nil
	}
	if s.onNotify == nil {
		return fmt.Errorf("system notifications are unavailable")
	}
	return s.onNotify(tr(title), tr(body))
}

func (s *Service) EnableNotifications() (string, error) {
	if err := s.notify("Test notification", "Backup and maintenance alerts will appear here."); err != nil {
		return "", fmt.Errorf("could not deliver a test notification: %w", err)
	}
	return tr("Test notification submitted. Check the operating system's notification settings if it does not appear."), nil
}

func (s *Service) StartupStatus() (bool, error) { return desktopStartupStatus() }

func (s *Service) SetStartup(enabled bool) (string, error) {
	if err := setDesktopStartup(enabled); err != nil {
		return "", err
	}
	if enabled {
		return productName + " will open in the system tray when you sign in.", nil
	}
	return productName + " will no longer open when you sign in. The scheduled backup agent is unchanged.", nil
}
