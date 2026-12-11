package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fyne.io/fyne/v2/test"
	"sovrel.local/sovrel/internal/app"
	"sovrel.local/sovrel/internal/filelock"
)

func TestMonitorReportsScheduledBackupOnOtherPlan(t *testing.T) {
	root := t.TempDir()
	config := filepath.Join(root, "plans", "photos", "config.yaml")
	cache, vault := filepath.Join(root, "cache"), filepath.Join(root, "vault.json")
	secret, public := filepath.Join(root, "secret"), filepath.Join(root, "public.json")
	t.Setenv("SOVREL_CONFIG", filepath.Join(root, "config.yaml"))
	for _, dir := range []string{cache, filepath.Dir(config)} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	data := fmt.Sprintf("host: test\nrepository: {local_path: %q}\ncache_dir: %q\nlocal_vault: %q\nsecret_file: %q\nrecovery_public_key: %q\nverify_days: 30\nbackups: []\n",
		filepath.Join(root, "repository"), cache, vault, secret, public)
	for path, value := range map[string]string{config: data, vault: "{}", secret: "test", public: "{}", filepath.Join(cache, "daemon-state.json"): `{"running":"backup","pid":1}`} {
		if err := os.WriteFile(path, []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	lock, err := os.Create(filepath.Join(cache, "daemon.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := filelock.Lock(lock); err != nil {
		t.Fatal(err)
	}
	if state, err := app.ReadDesktopPlan(config); err != nil || !state.AgentRunning || state.ActiveTask != "backup" {
		t.Fatalf("test agent is not ready: %+v (%v)", state, err)
	}
	activity := make(chan bool, 2)
	service := &Service{onBackupActivity: func(active bool) { activity <- active }}
	ctx, cancel := context.WithCancel(t.Context())
	finished := make(chan struct{})
	go func() { defer close(finished); service.monitorAgent(ctx) }()
	defer func() { cancel(); <-finished }()
	await := func(want bool) {
		t.Helper()
		select {
		case got := <-activity:
			if got != want {
				t.Fatalf("expected backup active=%v, got %v", want, got)
			}
		case <-time.After(7 * time.Second):
			t.Fatalf("missing backup active=%v notification", want)
		}
	}
	await(true)
	if err := filelock.Unlock(lock); err != nil {
		t.Fatal(err)
	}
	await(false)
}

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
	if len(notices) != 2 || !strings.Contains(notices[1], "will be installed when Sovrel is idle") {
		t.Fatalf("automatic update did not announce the pending installation: %v", notices)
	}
	a.Preferences().SetBool(prefUpdateInstall, false)
	u.notifyAvailableUpdate(info, "preview")
	if len(notices) != 2 {
		t.Fatalf("changing installation mode repeated the availability alert: %v", notices)
	}
}

func TestAvailableUpdateStaysVisibleWhileWorkIsRunning(t *testing.T) {
	u := testDesktop(t)
	u.app.Preferences().SetBool(prefUpdateInstall, true)
	u.busy = true
	u.presentUpdateCheck(UpdateInfo{Available: true, Tag: "v0.1.39"}, "stable")
	if u.updateNotice.Hidden || u.updateNotice.Text != "Update v0.1.39" || u.updateInstall.Disabled() ||
		!strings.Contains(u.updateText.Text, "when Sovrel is idle") || u.app.Preferences().String(prefLastAutoUpdateAttempt) != "" {
		t.Fatalf("update was hidden or started during a desktop operation: %q, %q", u.updateNotice.Text, u.updateText.Text)
	}
	u.busy = false
	u.agentStateKnown = true
	u.agentTaskActive = true
	u.maybeInstallUpdate()
	if u.app.Preferences().String(prefLastAutoUpdateAttempt) != "" {
		t.Fatal("an agent operation should defer automatic installation")
	}
	u.agentTaskActive = false
	u.app.Preferences().SetString(prefLastAutoUpdateAttempt, "stable:v0.1.39")
	u.maybeInstallUpdate()
	if u.busy {
		t.Fatal("a previously declined or failed installation should not restart automatically")
	}
	u.presentUpdateCheck(UpdateInfo{Current: "v0.1.39"}, "stable")
	if !u.updateNotice.Hidden || !u.updateInstall.Disabled() {
		t.Fatal("an installed version should clear the update indicator")
	}
}
