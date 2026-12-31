package main

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"sovrel.local/sovrel/internal/app"
	"sovrel.local/sovrel/internal/model"
)

func TestBackupProgressPresentation(t *testing.T) {
	progress := app.OperationProgress{Phase: app.PhaseBackup, Job: "documents", Done: 45, Total: 100, Estimated: true, Stats: model.Stats{Files: 46, ProcessedBytes: 45}}
	if text, value, known := progressPresentation(progress); !known || value != .45 || !strings.Contains(text, "46 files") || !strings.Contains(text, "of about 100 B") {
		t.Fatalf("backup progress: %q %v %v", text, value, known)
	}
	if _, value, known := progressPresentation(app.OperationProgress{Phase: app.PhaseVerify, Done: 24, Total: 24}); !known || value >= 1 {
		t.Fatalf("phase completion showed total success: %v %v", value, known)
	}
	if _, _, known := progressPresentation(app.OperationProgress{Phase: app.PhaseRestore}); known {
		t.Fatal("unknown total showed a percentage")
	}
}

func TestRestoreCheckHasLocalizedProgress(t *testing.T) {
	previous := desktopMessages
	t.Cleanup(func() { desktopMessages = previous })
	for _, code := range []string{"en", "fr", "es", "it", "de", "pt", "nl", "sv", "pl", "uk"} {
		messages, err := loadDesktopMessages(code)
		if err != nil {
			t.Fatal(err)
		}
		desktopMessages = messages
		text, fraction, known := progressPresentation(app.OperationProgress{Phase: app.PhaseRestoreCheck, Done: 5, Total: 20})
		if !known || fraction != .25 || !strings.HasSuffix(text, " · 5 / 20") || code != "en" && strings.HasPrefix(text, string(app.PhaseRestoreCheck)) {
			t.Errorf("%s: %q, %v, %v", code, text, fraction, known)
		}
	}
}

func TestDrillProgressPanel(t *testing.T) {
	u := testDesktop(t)
	u.busy = true
	u.fx.currentAction = "Test my restore"
	u.operationPanel.Show()
	u.onOperationProgress(app.OperationProgress{Phase: "Loading restore points…"})
	fyne.DoAndWait(func() {})
	if !u.progress.Hidden || u.indeterminate.Hidden || !strings.Contains(u.progressText.Text, "Loading restore points") {
		t.Fatal(u.progressText.Text)
	}
	u.onOperationProgress(app.OperationProgress{Phase: app.PhaseRestore, Job: "Documents", Done: 1, Total: 3, BytesDone: 10, BytesTotal: 40})
	fyne.DoAndWait(func() {})
	if u.progress.Hidden || u.progress.Value != .25 || !strings.Contains(u.progressText.Text, "Documents") || !strings.Contains(u.sessionLog.String(), "Loading restore points") {
		t.Fatal(u.progressText.Text)
	}
	u.indeterminate.Stop()
}

func TestProgressPanelFollowsBackupAndVerification(t *testing.T) {
	u := testDesktop(t)
	u.busy = true
	u.operationPanel.Show()
	u.onOperationProgress(app.OperationProgress{Phase: app.PhaseBackup, Job: "documents", Done: 45, Total: 100})
	fyne.DoAndWait(func() {})
	if u.progress.Hidden || u.progress.Value != .45 || !u.indeterminate.Hidden {
		t.Fatal("backup progress bar did not update")
	}
	u.onOperationProgress(app.OperationProgress{Phase: app.PhaseVerify})
	fyne.DoAndWait(func() {})
	if !u.progress.Hidden || u.indeterminate.Hidden || !strings.Contains(u.progressText.Text, "Verifying repository") {
		t.Fatal("verification stage not reflected in panel")
	}
	u.indeterminate.Stop()
}

func TestProgressPanelShowsThroughputAndRemainingTime(t *testing.T) {
	u := testDesktop(t)
	start := time.Now()
	const MiB = 1 << 20
	u.dispatch(func() {
		backup := app.OperationProgress{Phase: app.PhaseBackup, Job: "documents", Total: 100 * MiB}
		u.presentProgress(backup, start)
		if !u.transferText.Hidden {
			t.Error("transfer speed shown before the first measurement")
		}
		backup.Done = 20 * MiB
		u.presentProgress(backup, start.Add(2*time.Second))
		if u.transferText.Hidden || u.transferText.Text != "10.0 MiB/s processed · About 8s left in this step" {
			t.Errorf("backup transfer details: %q", u.transferText.Text)
		}
		backup.Done = 110 * MiB
		u.presentProgress(backup, start.Add(3*time.Second))
		if u.transferText.Hidden || strings.Contains(u.transferText.Text, "left") {
			t.Errorf("old estimate should expire when the file set grows: %q", u.transferText.Text)
		}
		u.presentProgress(app.OperationProgress{Phase: app.PhaseCommit}, start.Add(4*time.Second))
		if !u.transferText.Hidden {
			t.Error("previous speed shown while saving the restore point")
		}

		restore := app.OperationProgress{Phase: app.PhaseRestore, Total: 1, BytesTotal: 120 * MiB}
		u.presentProgress(restore, start.Add(5*time.Second))
		restore.BytesDone = 30 * MiB
		u.presentProgress(restore, start.Add(7*time.Second))
		if u.transferText.Hidden || u.transferText.Text != "15.0 MiB/s written · About 6s left in this step" {
			t.Errorf("restore transfer details: %q", u.transferText.Text)
		}
		if u.progress.Hidden || u.progress.Value != .25 || !strings.Contains(u.progressText.Text, "0 / 1 file · 30.0 MiB / 120.0 MiB") {
			t.Errorf("progress inside the file: %v, %q", u.progress.Value, u.progressText.Text)
		}
		u.presentProgress(restore, start.Add(13*time.Second))
		if !u.transferText.Hidden {
			t.Error("stalled restore still showing old speed or ETA")
		}
	})
}

func TestRestoreProgressFollowsTheRestoreTab(t *testing.T) {
	t.Setenv("SOVREL_CONFIG", filepath.Join(t.TempDir(), "config.yaml"))
	u := testDesktop(t)
	finish := make(chan struct{})
	inRestore := func() bool {
		return slices.Contains(u.restore.footer.Objects, fyne.CanvasObject(u.operationPanel))
	}
	inHeader := func() bool {
		return slices.Contains(u.operationHeader.Objects, fyne.CanvasObject(u.operationPanel))
	}
	u.dispatch(func() {
		u.tabs.SelectIndex(restoreView)
		u.action("Restore", func() (string, error) {
			<-finish
			return "", nil
		})
		if !inRestore() || inHeader() || u.operationPanel.Hidden || u.indeterminate.Hidden {
			t.Error("restore preparation did not show an animated bar in the restore panel")
		}
		u.presentProgress(app.OperationProgress{Phase: app.PhaseRestore, BytesDone: 20, BytesTotal: 80}, time.Now())
		if u.progress.Hidden || !u.indeterminate.Hidden || u.progress.Value != .25 {
			t.Errorf("restore did not show its measured progress: %f", u.progress.Value)
		}
		u.tabs.SelectIndex(activityView)
		if inRestore() || !inHeader() || u.cancelButton.Hidden {
			t.Error("switching tabs did not keep the active restore and its cancel control visible")
		}
		u.tabs.SelectIndex(restoreView)
		if !inRestore() || inHeader() || u.progress.Value != .25 {
			t.Error("returning to Restore lost the operation's progress")
		}
	})
	close(finish)
	waitDesktop(t, u, func() bool { return !u.busy && u.operationPanel.Hidden })
}

func TestRestorePointLoadingIndicatorStopsOnErrorAndCancellation(t *testing.T) {
	u := testDesktop(t)
	r := u.restore
	u.overview.Config = filepath.Join(t.TempDir(), "missing-config.yaml")
	callbacks := make(chan func(), 1)
	u.dispatch = func(callback func()) { callbacks <- callback }
	complete := func() {
		t.Helper()
		select {
		case callback := <-callbacks:
			callback()
		case <-time.After(5 * time.Second):
			t.Fatal("restore point lookup did not return")
		}
	}
	start := func() {
		t.Helper()
		r.loadHistory()
		if !r.loading || r.historyIndicator.Hidden || !r.historyWait.Running() || !r.refresh.Disabled() {
			t.Fatal("restore point lookup did not show its animated indicator")
		}
	}
	assertStopped := func() {
		t.Helper()
		if r.loading || !r.historyIndicator.Hidden || r.historyWait.Running() || r.refresh.Disabled() {
			t.Fatal("restore point lookup left a loading indicator visible")
		}
	}
	start()
	complete()
	assertStopped()
	if !strings.Contains(r.message.Text, "Could not load restore points") {
		t.Error("lookup failure did not leave its error visible")
	}

	start()
	r.cancelReads()
	complete()
	assertStopped()
	if !r.message.Hidden {
		t.Error("cancelled lookup overwrote the current restore panel")
	}
}

func TestScheduledBackupProgressFollowsSelectedPlan(t *testing.T) {
	u := testDesktop(t)
	plan := app.Plan{Name: "work", Config: "work.yaml"}
	other := app.Plan{Name: "photos", Config: "photos.yaml"}
	state := app.DesktopPlanState{
		AgentRunning: true, ActiveTask: "backup", LastAttempt: time.Now(),
		Sources: []app.DesktopSource{{Job: "documents", Path: "Documents"}},
	}
	u.renderOverview(Overview{Plan: plan.Name, Config: plan.Config, DesktopPlanState: state})
	if u.scheduledPanel.Hidden || u.scheduledWaiting.Hidden || !u.backupButton.Disabled() {
		t.Fatal("an active scheduled backup should show indeterminate progress until it has a total")
	}
	const MiB = 1 << 20
	sample := app.AgentBackupProgress{
		Phase: app.PhaseBackup, Job: "documents", Done: 20 * MiB, Total: 100 * MiB, Estimated: true,
		Speed: app.TransferSpeed{BytesPerSecond: 10 * MiB, LastAdvance: time.Now()},
	}
	state.BackupProgress = &sample
	u.onAgentStatus(other, state)
	if !u.scheduledProgress.Hidden {
		t.Fatal("activity for a different plan changed the selected plan's progress")
	}
	u.busy = true // The user can restore while the agent is writing the backup.
	u.onAgentStatus(plan, state)
	if u.scheduledProgress.Hidden || !u.scheduledWaiting.Hidden || u.scheduledProgress.Value != .2 || u.scheduledSpeed.Hidden ||
		u.scheduledSpeed.Text != "10.0 MiB/s processed · About 8s left in this step" {
		t.Fatalf("scheduled progress: %v, %q", u.scheduledProgress.Value, u.scheduledSpeed.Text)
	}
	stale := sample
	stale.Speed.LastAdvance = time.Now().Add(-time.Minute)
	state.BackupProgress = &stale
	u.onAgentStatus(plan, state)
	if !u.scheduledSpeed.Hidden || u.scheduledProgress.Hidden {
		t.Fatal("old throughput should expire while progress stays visible")
	}
	u.busy = false
	state.ActiveTask, state.BackupProgress, state.LastSuccess = "", nil, time.Now()
	state.LastScheduledSuccess = state.LastSuccess
	u.onAgentStatus(plan, state)
	if !u.scheduledPanel.Hidden || u.backupButton.Disabled() || len(u.results) != 1 || u.results[0].Outcome != "Completed" {
		t.Fatal("completed scheduled backup should clear live progress and appear in Activity")
	}
}

func TestScheduledPlanOffersToStartTheAgent(t *testing.T) {
	u := testDesktop(t)
	data := Overview{Plan: "work", Config: "work.yaml", DesktopPlanState: app.DesktopPlanState{BackupInterval: "6h"}}
	u.renderOverview(data)
	if u.startAgentButton.Hidden || u.startAgentButton.Disabled() {
		t.Fatal("enabled schedule without an agent needs a visible start button")
	}

	u.startingScheduleAgent = true
	u.renderScheduleAgent()
	if !u.startAgentButton.Disabled() || u.nextBackup.Text != "Waiting for the background agent. Approve the system prompt if it appears." {
		t.Fatalf("agent startup should remain pending until confirmed: %q", u.nextBackup.Text)
	}

	u.startingScheduleAgent = false
	data.AgentRunning = true
	data.NextBackup = time.Now().Add(6 * time.Hour)
	u.renderOverview(data)
	if !u.startAgentButton.Hidden || u.nextBackup.Text == "Background agent is off" {
		t.Fatal("the running agent should show its next backup and hide the start button")
	}

	data.AgentRunning = false
	data.BackupInterval = "off"
	u.renderOverview(data)
	if !u.startAgentButton.Hidden {
		t.Fatal("a paused plan should not offer to start the agent")
	}
}

func TestLegacyWindowsAgentExplainsPausedBackupsAndRecovery(t *testing.T) {
	u := testDesktop(t)
	u.renderOverview(Overview{Plan: "work", Config: "work.yaml", LegacyAgent: true})
	message := u.protectionDetail.Text
	for _, required := range []string{
		"Automatic backups are paused", "administrator", "sovrel agent secure",
		"restart Windows", "sovrel agent enable --user root",
	} {
		if !strings.Contains(message, required) {
			t.Fatalf("legacy agent warning omits %q: %q", required, message)
		}
	}
	for _, language := range desktopLanguages[1:] {
		messages, err := loadDesktopMessages(language.code)
		if err != nil {
			t.Fatal(err)
		}
		translated := messages[legacyAgentRemediation]
		for _, command := range []string{"sovrel agent secure", "sovrel agent enable --user root"} {
			if !strings.Contains(translated, command) {
				t.Errorf("%s warning omits %q", language.code, command)
			}
		}
	}
}

func TestScheduledBackupWaitsForBusyRepository(t *testing.T) {
	u := testDesktop(t)
	now := time.Now()
	plan := app.Plan{Name: "work", Config: "work.yaml"}
	state := app.DesktopPlanState{
		AgentRunning: true, BackupInterval: "6h", LastAttempt: now, NextBackup: now.Add(15 * time.Minute),
		NextBackupIsRetry: true, BackupDeferred: "repository locked by restore on another computer",
	}
	if got := nextBackupText(state, now); !strings.HasPrefix(got, "Repository in use · Retry at ") {
		t.Fatalf("busy repository schedule: %q", got)
	}
	u.onAgentStatus(plan, state)
	if len(u.results) != 0 || agentProblemText(state) != "" {
		t.Fatal("repository contention was reported as a failed backup")
	}
}

func TestOverviewSummaries(t *testing.T) {
	if got := friendlyOperationResult("{\"Job\":\"documents\",\"Snapshot\":\"abc\",\"Stats\":{\"files\":1737,\"uploaded_content_bytes\":1048576}}\nINFO[0009] Backup completed successfully.\n"); got != "documents saved · 1737 files · 1.0 MiB uploaded" {
		t.Fatalf("backup result: %q", got)
	}
}

func TestSnapshotNamesUseFolderNames(t *testing.T) {
	sources := []app.DesktopSource{{Job: "fs-documents-a1b2c3d4", Path: "/home/alex/Documents"}, {Job: "fs-documents-12345678", Path: "/mnt/archive/Documents"}, {Job: "fs-photos-87654321", Path: "/home/alex/Photos"}}
	for job, want := range map[string]string{"fs-photos-87654321": "Photos", "fs-documents-a1b2c3d4": "/home/alex/Documents", "database": "database"} {
		if got := snapshotJobLabel(job, sources); got != want {
			t.Errorf("%q: %q != %q", job, got, want)
		}
	}
	if got := snapshotJobLabel("fs-photos-87654321", nil); got != "photos" {
		t.Fatalf("removed source: %q", got)
	}
}

func TestLocalizedBytes(t *testing.T) {
	for _, tc := range []struct {
		locale string
		value  int64
		want   string
	}{
		{"", 1536, "1.5 KiB"}, {"en", 0, "0 B"}, {"fr", 512, "512 o"}, {"fr", 1536, "1,5 Kio"},
		{"fr", 1 << 20, "1,0 Mio"}, {"fr", 1 << 30, "1,0 Gio"}, {"fr", 1 << 40, "1,0 Tio"},
		{"de", 1 << 20, "1,0 MiB"}, {"es", 1 << 50, "1024,0 TiB"},
	} {
		if got := localizedBytes(tc.value, tc.locale); got != tc.want {
			t.Errorf("%s %d: got %q, want %q", tc.locale, tc.value, got, tc.want)
		}
	}
}

func TestBackupFileSpeed(t *testing.T) {
	var m app.TransferRate
	now := time.Now()
	p := app.OperationProgress{Phase: app.PhaseBackup, Job: "docs"}
	m.Update(p, now)
	now = now.Add(2 * time.Second)
	p.Done, p.Stats.Files = 2048, 42
	m.Update(p, now)
	if got := transferDetails(p, m.Speed(), now); !strings.Contains(got, "21 files/s") {
		t.Fatal(got)
	}
	if got := transferDetails(p, m.Speed(), now.Add(10*time.Second)); got != "" {
		t.Fatal(got)
	}
	p.Job = "other"
	m.Update(p, now)
	if m.Speed().FilesPerSecond != 0 {
		t.Fatal(m.Speed())
	}
}
