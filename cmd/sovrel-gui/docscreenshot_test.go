//go:build docscreenshot

package main

import (
	"fmt"
	"image/color"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
	"sovrel.local/sovrel/internal/app"
	"sovrel.local/sovrel/internal/maint"
	"sovrel.local/sovrel/internal/model"
)

type screenshotTheme struct {
	fyne.Theme
	variant fyne.ThemeVariant
}

func (s screenshotTheme) Color(name fyne.ThemeColorName, _ fyne.ThemeVariant) color.Color {
	return s.Theme.Color(name, s.variant)
}

// TestDocumentationScreenshots renders the native Fyne interface with sample data.
func TestDocumentationScreenshots(t *testing.T) {
	output := os.Getenv("SOVREL_SCREENSHOT_DIR")
	if output == "" {
		t.Skip("set SOVREL_SCREENSHOT_DIR to render native desktop screenshots")
	}
	if err := os.MkdirAll(output, 0700); err != nil {
		t.Fatal(err)
	}
	artwork, err := buildTrayArtwork(appIcon())
	if err != nil {
		t.Fatal(err)
	}
	for name, icon := range map[string]fyne.Resource{"tray-backup.png": artwork.frames[0], "tray-attention.png": artwork.attentionIcon} {
		if err := os.WriteFile(filepath.Join(output, name), icon.Content(), 0644); err != nil {
			t.Fatal(err)
		}
	}
	language := os.Getenv("SOVREL_SCREENSHOT_LANGUAGE")
	if language == "" && os.Getenv("SOVREL_SCREENSHOT_FR") == "1" {
		language = "fr"
	}
	if language != "" {
		old := desktopMessages
		desktopMessages, err = loadDesktopMessages(language)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { desktopMessages = old }()
	}
	variant := theme.VariantLight
	if os.Getenv("SOVREL_SCREENSHOT_DARK") == "1" {
		variant = theme.VariantDark
	}
	u := testDesktopWithTheme(t, screenshotTheme{Theme: sovrelTheme{}, variant: variant})
	if language != "" {
		u.app.Preferences().SetString(prefLanguage, language)
		u.preferences = u.preferencesPage()
	}
	u.tabs.OnSelected = nil
	if os.Getenv("SOVREL_SCREENSHOT_COMPACT") == "1" {
		u.window.Resize(fyne.NewSize(800, 600))
	}
	u.window.Show()
	canvas := u.window.Canvas()
	capture := func(name string) {
		t.Helper()
		canvas.Content().Refresh()
		img := canvas.Capture()
		if img == nil {
			t.Fatalf("empty screenshot %s", name)
		}
		file, err := os.Create(filepath.Join(output, name))
		if err != nil {
			t.Fatal(err)
		}
		err = png.Encode(file, img)
		closeErr := file.Close()
		if err != nil {
			t.Fatal(err)
		}
		if closeErr != nil {
			t.Fatal(closeErr)
		}
	}
	dismiss := func() {
		if top := canvas.Overlays().Top(); top != nil {
			canvas.Overlays().Remove(top)
		}
	}
	now := time.Now()
	next := time.Date(now.Year(), now.Month(), now.Day(), 2, 15, 0, 0, now.Location())
	if !next.After(now) {
		next = next.AddDate(0, 0, 1)
	}
	last := next.AddDate(0, 0, -1)
	lastPhotos := now.Add(-4 * time.Hour)
	config := filepath.Join(t.TempDir(), "config.yaml")
	data := Overview{Plan: "default", Config: config, DesktopPlanState: app.DesktopPlanState{
		DisplayName: "Work documents", Destination: "s3://sovrel-backups/workstation-01", DestinationLabel: "S3 · sovrel-backups", BackupInterval: "daily", BackupTime: "02:15",
		VerifyInterval: "7d", PruneInterval: "7d", AgentRunning: true, NextBackup: next, LastSuccess: last,
		Sources: []app.DesktopSource{{Job: "documents", Path: "/Users/alex/Documents"}, {Job: "projects", Path: "/Users/alex/Projects"}},
	}}
	u.healthKnown = true
	u.health = maint.VerificationStatus{LastComplete: last.AddDate(0, 0, -1)}
	u.lastPlans = []app.PlanInfo{
		{Name: "default", DisplayName: "Work documents", Destination: data.Destination, DestinationLabel: data.DestinationLabel, Sources: 2, Schedule: "daily", Running: true, NextBackup: next, LastSuccess: last},
		{Name: "photos", DisplayName: "Photos", Destination: "//nas.local/photos/sovrel", DestinationLabel: "//nas.local/photos", Sources: 1, Schedule: "6h", Running: true, NextBackup: lastPhotos.Add(6 * time.Hour), LastSuccess: lastPhotos},
	}
	for n := range 14 {
		if n != 3 && n != 8 {
			data.Days = append(data.Days, app.DaySummary{Date: now.AddDate(0, 0, -n).Format(time.DateOnly), Points: 2})
		}
	}
	data.Encryption = "aes-256-gcm"
	data.Compression = "auto"
	data.RetentionDays = 30
	data.LastComplete = last
	u.renderOverview(data)
	capture("overview.png")
	u.restoreTest(app.Plan{Name: data.Plan, Config: config}, data.DesktopPlanState)
	capture("check-restore.png")
	dismiss()
	if os.Getenv("SOVREL_SCREENSHOT_DRILL_ONLY") == "1" {
		return
	}
	u.app.Preferences().SetBool(prefAdvanced, true)
	u.renderAdvanced(data)
	capture("advanced.png")
	u.app.Preferences().SetBool(prefAdvanced, false)
	u.renderAdvanced(data)
	u.showBackupCalendar(data.Days, now)
	capture("calendar.png")
	dismiss()
	u.showPlanEditor()
	capture("sources.png")
	editor, ok := journeyDialogObject(canvas, func(object fyne.CanvasObject) bool {
		_, ok := object.(*container.AppTabs)
		return ok
	}).(*container.AppTabs)
	if !ok {
		t.Fatal("plan editor tabs were not rendered")
	}
	editor.SelectIndex(1)
	maintenance, ok := journeyDialogObject(canvas, func(object fyne.CanvasObject) bool {
		_, ok := object.(*widget.Accordion)
		return ok
	}).(*widget.Accordion)
	if !ok {
		t.Fatal("maintenance schedules were not rendered")
	}
	maintenance.Open(0)
	capture("schedule.png")
	dismiss()
	u.tabs.SelectIndex(restoreView)
	u.restore.selected = model.Snapshot{ID: "docs-v2", Job: "documents", Host: "workstation-01", Created: last}
	u.restore.setSnapshots([]model.Snapshot{u.restore.selected, {ID: "docs-v1", Job: "documents", Host: "workstation-01", Created: last.AddDate(0, 0, -1)}})
	u.restore.entries = []app.RestoreEntry{{Path: "Documents", Kind: "dir"}, {Path: "Documents/Reports", Kind: "dir"}, {Path: "Documents/Reports/December.pdf", Kind: "file", Size: 3210200}, {Path: "Documents/Notes.txt", Kind: "file"}}
	u.restore.entriesReady = true
	u.restore.filterSnapshots()
	u.restore.renderTree()
	u.restore.tree.OpenBranch("Documents")
	u.restore.tree.OpenBranch("Documents/Reports")
	u.restore.tree.Select("Documents/Reports/December.pdf")
	u.restore.destination.SetText("/Users/alex/Restores/December report")
	capture("restore.png")
	u.saveFileCopy(app.RestoreSearchResult{Plan: "default", Snapshot: u.restore.selected, Path: "Documents/Reports/December.pdf"}, config)
	capture("save-copy.png")
	dismiss()
	u.tabs.SelectIndex(activityView)
	u.recordActivity(activityResult{When: last, Plan: "Work documents", Operation: "Backup", Outcome: "Completed", Detail: "1 restore point saved"})
	u.recordActivity(activityResult{When: last.Add(-time.Hour), Plan: "Photos", Operation: "Scheduled backup", Outcome: "Partial", Detail: "1 file was in use. All other files were saved."})
	u.recordActivity(activityResult{When: last.Add(-24 * time.Hour), Plan: "Work documents", Operation: "Full verification", Outcome: "Completed", Detail: "All stored backup data verified."})
	u.recordActivity(activityResult{When: now.Add(-5 * time.Minute), Plan: "Photos", Operation: "Scheduled backup", Outcome: needsAttentionOutcome, Detail: "The repository is busy with a restore."})
	capture("activity.png")
	u.tabs.SelectIndex(plansView)
	u.updateText.SetText(productName + " v" + app.Version + " is up to date.")
	u.preferences.SelectIndex(2)
	u.showPreferences()
	capture("maintenance.png")
	u.preferences.SelectIndex(0)
	capture("motion.png")
	dismiss()
	u.showWizard("", false)
	u.wizard.addFolder("/Users/alex/Documents")
	u.wizard.addFolder("/Users/alex/Projects")
	capture("setup.png")
	u.wizard.render(1)
	capture("destination.png")
	u.wizard.dialog.Hide()
	u.fx.currentAction = "Backup"
	u.busy = true
	u.renderOverview(data)
	u.newPlanButton.Disable()
	u.operationPanel.Show()
	u.cancelButton.Enable()
	u.operationTitle.SetText(tr("Backup") + " · Work documents")
	sample := time.Now()
	backup := app.OperationProgress{Phase: app.PhaseBackup, Job: "documents", Total: 18000 << 20, Estimated: true}
	u.presentProgress(backup, sample)
	for i := 1; i < 54; i++ {
		backup.Done += int64(100+(i*29)%110) << 20
		backup.Stats = model.Stats{Files: int64(i * 15), ProcessedBytes: backup.Done, ReadBytes: int64(i*50) << 20, UploadedBytes: int64(i*2) << 20}
		u.presentProgress(backup, sample.Add(time.Duration(i)*time.Second))
	}
	backup.Done = 8400 << 20
	backup.Stats = model.Stats{Files: 843, ProcessedBytes: backup.Done, UploadedBytes: 120 << 20, ReadBytes: 2700 << 20, ReusedBytes: 5700 << 20}
	u.presentProgress(backup, sample.Add(54*time.Second))
	capture("backup-progress.png")
	// Optional real widget frames with a synthetic clock and fixture counters.
	if os.Getenv("SOVREL_SCREENSHOT_FRAMES") == "1" {
		u.fx.manual.reset()
		u.transfer = app.TransferRate{}
		var done int64
		const total = 12000 << 20
		for i := 0; i <= 100; i++ {
			if i < 90 {
				done += int64(123+25*math.Sin(float64(i)/4)+17*math.Sin(float64(i)/7)) << 20
				p := app.OperationProgress{Phase: app.PhaseBackup, Job: "documents", Total: total, Estimated: true, Done: done,
					Stats: model.Stats{Files: int64(11 * i), ProcessedBytes: done, UploadedBytes: done / 12, ReadBytes: done / 3, ReusedBytes: done * 2 / 3}}
				u.presentProgress(p, sample.Add(time.Duration(i)*time.Second))
				if u.progress.loop != nil {
					u.progress.loop.Tick(float32(i%32) / 32)
				}
			} else {
				u.presentProgress(app.OperationProgress{Phase: app.PhaseCommit, Job: "documents"}, sample.Add(time.Duration(i)*time.Second))
				if u.indeterminate.loop != nil {
					u.indeterminate.loop.Tick(float32(i-90) / 14)
				}
			}
			capture(fmt.Sprintf("frame-%03d.png", i))
		}
		backup.Done = done
		backup.Stats = model.Stats{Files: 979, ProcessedBytes: done, ReusedBytes: done * 2 / 3}
		u.indeterminate.Hide()
	}
	u.progress.Hide()
	u.busy = false
	u.operationPanel.Hide()
	u.fx.currentAction = ""
	u.renderOverview(data)
	u.fx.started = time.Now().Add(-54 * time.Second)
	if os.Getenv("SOVREL_SCREENSHOT_FRAMES") == "1" {
		u.fx.started = time.Now().Add(-100 * time.Second)
	}
	u.fx.completeFiles, u.fx.completeBytes, u.fx.reusedBytes = backup.Stats.Files, backup.Done, backup.Stats.ReusedBytes
	u.showResult(activityResult{Operation: "Backup", Plan: "Work documents", Outcome: "Completed"}, u.resultSummary())
	capture("success.png")
	u.fx.notice.hide()
	u.about()
	capture("about.png")
}
