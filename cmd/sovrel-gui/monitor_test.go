package main

import (
	"testing"

	"fyne.io/fyne/v2/test"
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
	initial := "daemon=running\nlast_error=network unavailable\nlast_verify_error=object damaged\nlast_success=2026-12-08T10:00:00Z"
	s.handleAgentStatus("documents", initial, state)
	s.handleAgentStatus("documents", initial, state)
	if len(notices) != 2 {
		t.Fatalf("expected one alert per distinct failure, got %v", notices)
	}
	s.handleAgentStatus("documents", "daemon=running\nlast_success=2026-12-09T10:00:00Z", state)
	if len(notices) != 3 || notices[2] != "Backup completed: documents: a new restore point is available." {
		t.Fatalf("new scheduled backup was not reported: %v", notices)
	}
	options.Enabled = false
	s.setNotificationOptions(options)
	s.handleAgentStatus("documents", "last_error=network unavailable", state)
	if len(notices) != 3 {
		t.Fatalf("disabled notifications were delivered: %v", notices)
	}
	options.Enabled = true
	options.MaintenanceFailures = false
	s.setNotificationOptions(options)
	s.handleAgentStatus("documents", "last_error=network unavailable\nlast_prune_error=cleanup failed", state)
	if len(notices) != 4 {
		t.Fatalf("backup failure was not delivered after re-enabling: %v", notices)
	}
	options.MaintenanceFailures = true
	s.setNotificationOptions(options)
	s.handleAgentStatus("documents", "last_error=network unavailable\nlast_prune_error=cleanup failed", state)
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
