package main

import (
	"testing"
	"time"

	"fyne.io/fyne/v2/test"
	"sovrel.local/sovrel/internal/app"
)

func TestAgentNotificationsRespectCategoriesAndChanges(t *testing.T) {
	var notices []string
	s := &Service{onNotify: func(title, body string) error {
		notices = append(notices, title+": "+body)
		return nil
	}}
	options := notificationOptions{Enabled: true, BackupFailures: true, MaintenanceFailures: true, BackupSuccess: true, Updates: true}
	s.setNotificationOptions(options)
	state := make(map[string]*agentNoticeState)
	initial := app.DesktopPlanState{AgentRunning: true, BackupError: "network unavailable", VerifyError: "object damaged", LastSuccess: time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)}
	s.handleAgentStatus("documents", initial, state)
	s.handleAgentStatus("documents", initial, state)
	if len(notices) != 2 {
		t.Fatalf("expected one alert per distinct failure, got %v", notices)
	}
	s.handleAgentStatus("documents", app.DesktopPlanState{DisplayName: "Work documents", AgentRunning: true, LastSuccess: initial.LastSuccess.Add(24 * time.Hour)}, state)
	if len(notices) != 3 || notices[2] != "Backup completed: Work documents · New restore point saved." {
		t.Fatalf("new scheduled backup was not reported: %v", notices)
	}
	options.Enabled = false
	s.setNotificationOptions(options)
	s.handleAgentStatus("documents", app.DesktopPlanState{BackupError: "network unavailable"}, state)
	if len(notices) != 3 {
		t.Fatalf("disabled notifications were delivered: %v", notices)
	}
	options.Enabled = true
	options.MaintenanceFailures = false
	s.setNotificationOptions(options)
	s.handleAgentStatus("documents", app.DesktopPlanState{BackupError: "network unavailable", PruneError: "cleanup failed"}, state)
	if len(notices) != 4 {
		t.Fatalf("backup failure was not delivered after re-enabling: %v", notices)
	}
	options.MaintenanceFailures = true
	s.setNotificationOptions(options)
	s.handleAgentStatus("documents", app.DesktopPlanState{BackupError: "network unavailable", PruneError: "cleanup failed"}, state)
	if len(notices) != 5 {
		t.Fatalf("maintenance failure was not delivered after re-enabling: %v", notices)
	}
}

func TestUpdateNotificationsAreDeduplicatedAndOptional(t *testing.T) {
	a := test.NewApp()
	defer a.Quit()
	u := newDesktopUI(a, a.NewWindow("Sovrel"))
	var notices []string
	u.service.onNotify = func(title, body string) error {
		notices = append(notices, title+": "+body)
		return nil
	}
	info := UpdateInfo{Available: true, Tag: "v0.1.27"}
	u.notifyAvailableUpdate(info, "stable")
	u.notifyAvailableUpdate(info, "stable")
	if len(notices) != 1 {
		t.Fatalf("update alert was not deduplicated: %v", notices)
	}
	a.Preferences().SetBool(prefNotifications, false)
	u.notifyAvailableUpdate(info, "preview")
	if len(notices) != 1 {
		t.Fatalf("disabled update alert was delivered: %v", notices)
	}
	a.Preferences().SetBool(prefNotifications, true)
	a.Preferences().SetBool(prefUpdateInstall, true)
	u.notifyAvailableUpdate(info, "preview")
	if len(notices) != 1 {
		t.Fatalf("automatic update generated an availability alert: %v", notices)
	}
	a.Preferences().SetBool(prefUpdateInstall, false)
	u.notifyAvailableUpdate(info, "preview")
	if len(notices) != 2 {
		t.Fatalf("preview update alert was not delivered: %v", notices)
	}
}
