//go:build docscreenshot

package main

import (
	"image/color"
	"image/png"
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
	variant := theme.VariantLight
	if os.Getenv("SOVREL_SCREENSHOT_DARK") == "1" {
		variant = theme.VariantDark
	}
	u := testDesktopWithTheme(t, screenshotTheme{Theme: sovrelTheme{}, variant: variant})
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
	u.renderOverview(data)
	capture("overview.png")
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
	u.restore.entries = []app.RestoreEntry{{Path: "Documents", Kind: "dir"}, {Path: "Documents/Reports", Kind: "dir"}, {Path: "Documents/Reports/December.pdf", Kind: "file"}, {Path: "Documents/Notes.txt", Kind: "file"}}
	u.restore.entriesReady = true
	u.restore.filterSnapshots()
	u.restore.renderTree()
	u.restore.tree.OpenBranch("Documents")
	u.restore.tree.OpenBranch("Documents/Reports")
	u.restore.tree.Select("Documents/Reports/December.pdf")
	u.restore.destination.SetText("/Users/alex/Restores/December report")
	capture("restore.png")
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
	dismiss()
	u.showWizard("", false)
	u.wizard.addFolder("/Users/alex/Documents")
	u.wizard.addFolder("/Users/alex/Projects")
	capture("setup.png")
	u.wizard.dialog.Hide()
	u.busy = true
	u.renderOverview(data)
	u.newPlanButton.Disable()
	u.operationPanel.Show()
	u.cancelButton.Enable()
	u.operationTitle.SetText("Backup · Work documents")
	sample := time.Now()
	backup := app.OperationProgress{Phase: app.PhaseBackup, Job: "documents", Total: 18000 << 20, Estimated: true}
	u.presentProgress(backup, sample)
	backup.Done = 8400 << 20
	backup.Stats = model.Stats{Files: 843, ProcessedBytes: backup.Done, UploadedBytes: 120 << 20}
	u.presentProgress(backup, sample.Add(54*time.Second))
	capture("backup-progress.png")
	u.busy = false
	u.operationPanel.Hide()
	u.about()
	capture("about.png")
}
