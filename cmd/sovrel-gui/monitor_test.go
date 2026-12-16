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
	for path, value := range map[string]string{config: data, vault: "{}", secret: "test", public: "{}", filepath.Join(cache, "daemon-state.json"): `{"running":"backup","pid":1,"backup_id":"FIRST"}`} {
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
	activity := make(chan []scheduledBackup, 3)
	attention := make(chan bool, 2)
	service := &Service{
		onBackupActivity: func(active []scheduledBackup) { activity <- active },
		onAgentAttention: func(active bool) { attention <- active },
	}
	ctx, cancel := context.WithCancel(t.Context())
	finished := make(chan struct{})
	go func() { defer close(finished); service.monitorAgent(ctx) }()
	defer func() { cancel(); <-finished }()
	await := func(want string) []scheduledBackup {
		t.Helper()
		select {
		case got := <-activity:
			if want == "" && len(got) == 0 {
				return nil
			}
			if len(got) != 1 || got[0].id != want || got[0].config != config {
				t.Fatalf("expected backup ID %q for the photos plan, got %+v", want, got)
			}
			return got
		case <-time.After(7 * time.Second):
			t.Fatalf("missing backup activity for ID %q", want)
			return nil
		}
	}
	u := testDesktop(t)
	u.tray = &backupTray{scheduled: await("FIRST")}
	u.dispatch(func() {
		cancel := u.trayBackupAction()
		if cancel.Label != trayCancelBackup || cancel.Action == nil {
			t.Fatalf("no cancellation action for the scheduled backup: %+v", cancel)
		}
		cancel.Action()
	})
	waitDesktop(t, u, func() bool { return u.status.Text == "Backup cancellation requested." })
	if _, err := os.Stat(filepath.Join(cache, "cancel-backup-FIRST")); err != nil {
		t.Fatalf("tray did not target the scheduled backup of the other plan: %v", err)
	}
	replacement := filepath.Join(cache, "next-state")
	if err := os.WriteFile(replacement, []byte(`{"running":"backup","pid":1,"backup_id":"SECOND","verify":{"last_error":"integrity check failed"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(replacement, filepath.Join(cache, "daemon-state.json")); err != nil {
		t.Fatal(err)
	}
	await("SECOND")
	awaitAttention := func(want bool) {
		t.Helper()
		select {
		case got := <-attention:
			if got != want {
				t.Fatalf("agent attention = %v, want %v", got, want)
			}
		case <-time.After(7 * time.Second):
			t.Fatalf("missing agent attention=%v", want)
		}
	}
	awaitAttention(true)
	if err := os.WriteFile(replacement, []byte(`{"running":"backup","pid":1,"backup_id":"SECOND"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(replacement, filepath.Join(cache, "daemon-state.json")); err != nil {
		t.Fatal(err)
	}
	awaitAttention(false)
	if err := filelock.Unlock(lock); err != nil {
		t.Fatal(err)
	}
	await("")
}

func TestAgentAttentionIncludesStoppedAndStalePlans(t *testing.T) {
	state := app.DesktopPlanState{BackupInterval: "6h", LastSuccess: time.Now().Add(-48 * time.Hour)}
	problem := agentProblemText(state)
	if !strings.Contains(problem, "not running") || !strings.Contains(problem, "No recent complete") {
		t.Fatal(problem)
	}
	state.AgentRunning = true
	state.ProtectionMaxAge = "off"
	if problem := agentProblemText(state); problem != "" {
		t.Fatal(problem)
	}
}

func TestAgentStartupAndOverdueNotices(t *testing.T) {
	now := time.Now()
	var notice agentNoticeState
	plan := app.DesktopPlanState{BackupInterval: "6h", LastSuccess: now}
	check := func(at time.Time, want string) {
		t.Helper()
		if got, _ := notice.backupProblem(plan, at); got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	}
	check(now, "")
	check(now.Add(19*time.Second), "")
	plan.AgentRunning = true
	check(now.Add(20*time.Second), "")
	plan.AgentRunning = false
	check(now.Add(21*time.Second), "")
	check(now.Add(42*time.Second), "Automatic backup agent is stopped")
	plan.PauseUntil = now.Add(time.Hour)
	check(now.Add(43*time.Second), "")
	if problem := agentProblemText(plan); problem != "" {
		t.Fatal(problem)
	}
	plan.PauseUntil = time.Time{}
	plan.AgentError = "service unavailable"
	check(now.Add(44*time.Second), "Background agent needs attention")
	plan.BackupError = "read failure"
	check(now.Add(45*time.Second), "Backup failed")
	plan.AgentError, plan.BackupError, plan.AgentRunning = "", "", true
	plan.LastSuccess = now.Add(-48 * time.Hour)
	check(now.Add(time.Minute), "Complete backup overdue")
	plan.LastComplete = now
	check(now.Add(time.Minute), "")
	for _, language := range desktopLanguages[1:] {
		catalog, err := loadDesktopMessages(language.code)
		if err != nil {
			t.Fatal(err)
		}
		for _, title := range []string{"Backup failed", "Background agent needs attention", "Automatic backup agent is stopped", "Complete backup overdue"} {
			if strings.TrimSpace(catalog[title]) == "" {
				t.Errorf("%s missing %s", language.code, title)
			}
		}
	}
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
	initial := app.DesktopPlanState{AgentRunning: true, BackupError: "network unavailable", VerifyError: "object damaged", LastScheduledSuccess: time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)}
	s.handleAgentStatus("documents", initial, state)
	s.handleAgentStatus("documents", initial, state)
	if len(notices) != 2 {
		t.Fatalf("expected one alert per distinct failure, got %v", notices)
	}
	s.handleAgentStatus("documents", app.DesktopPlanState{DisplayName: "Work documents", AgentRunning: true, LastScheduledSuccess: initial.LastScheduledSuccess.Add(24 * time.Hour)}, state)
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
	u := newDesktopUI(a, a.NewWindow(productName))
	u.policyReader = func() (string, error) { return "", nil }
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
	if len(notices) != 2 || !strings.Contains(notices[1], "will be installed when "+productName+" is idle") {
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
	u.policyReader = func() (string, error) { return "", nil }
	u.app.Preferences().SetBool(prefUpdateInstall, true)
	u.busy = true
	u.presentUpdateCheck(UpdateInfo{Available: true, Tag: "v0.1.39"}, "stable")
	if u.updateNotice.Hidden || u.updateNotice.Text != "Update v0.1.39" || u.updateInstall.Disabled() ||
		!strings.Contains(u.updateText.Text, "when "+productName+" is idle") || u.app.Preferences().String(prefLastAutoUpdateAttempt) != "" {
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
