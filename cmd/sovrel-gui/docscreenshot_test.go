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
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/theme"
	sovrelapp "sovrel.local/sovrel/internal/app"
)

type screenshotTheme struct {
	fyne.Theme
	variant fyne.ThemeVariant
}

func (s screenshotTheme) Color(name fyne.ThemeColorName, _ fyne.ThemeVariant) color.Color {
	return s.Theme.Color(name, s.variant)
}

// TestDocumentationScreenshots renders the actual native Fyne interface with sample data.
func TestDocumentationScreenshots(t *testing.T) {
	output := os.Getenv("SOVREL_SCREENSHOT_DIR")
	if output == "" {
		t.Skip("set SOVREL_SCREENSHOT_DIR to render native desktop screenshots")
	}
	if err := os.MkdirAll(output, 0700); err != nil {
		t.Fatal(err)
	}
	a := test.NewApp()
	previousVersion := sovrelapp.Version
	sovrelapp.Version = "v0.1.29"
	t.Cleanup(func() { sovrelapp.Version = previousVersion })
	previewVariant := theme.VariantLight
	if os.Getenv("SOVREL_SCREENSHOT_DARK") == "1" {
		previewVariant = theme.VariantDark
	}
	a.Settings().SetTheme(screenshotTheme{Theme: sovrelTheme{}, variant: previewVariant})
	defer a.Quit()
	window := a.NewWindow("Sovrel")
	u := newDesktopUI(a, window)
	window.SetContent(u.content())
	window.Resize(fyne.NewSize(1100, 760))
	u.status.SetText("Ready to back up")
	u.renderOverview(Overview{
		Plan:        "default",
		Destination: "s3://sovrel-backups/workstation-01",
		Status:      "last_complete_verification=2026-12-07T10:42:00Z integrity_failure=false cycle_overdue=false cycle_verified_packs=42",
		Agent:       "daemon=running pid=42\nnext_backup=2026-12-09T02:15:00Z\nlast_success=2026-12-08T10:42:00Z",
		Sources:     "BACKUP NAME\tPATH\nDocuments\t/Users/alex/Documents\nPhotos\t/Users/alex/Pictures",
		Databases:   "BACKUP NAME\tENGINE\tDATABASE\nProject DB\tMariaDB\tproject",
		Snapshots:   "2cb84fa23b81\t2026-12-08T10:42:00Z\tworkstation-01\tDocuments\n7d031930e5cb\t2026-12-08T10:38:00Z\tworkstation-01\tPhotos",
	})
	u.renderPlans([]sovrelapp.PlanInfo{
		{Name: "default", Destination: "s3://sovrel-backups/workstation-01", Sources: 2, Schedule: "daily", Running: true, LastSuccess: time.Date(2026, 12, 8, 10, 42, 0, 0, time.UTC)},
		{Name: "Photos", Destination: "//nas.local/photos/sovrel", Sources: 1, Schedule: "6h", Running: true, LastSuccess: time.Date(2026, 12, 8, 9, 30, 0, 0, time.UTC)},
	})
	u.databases.SetText(databaseSummary("BACKUP NAME\tENGINE\tDATABASE\nProject DB\tMariaDB\tproject"))
	u.snapshots.Options = []string{"Documents · 8 Dec 2026, 10:42 · workstation-01 · 2cb84fa23b81", "Photos · 8 Dec 2026, 10:38 · workstation-01 · 7d031930e5cb"}
	u.snapshots.Refresh()
	u.snapshots.SetSelected(u.snapshots.Options[0])
	u.updateText.SetText("Sovrel v0.1.29 is up to date. Signed release checksums verified during updates.")
	window.Show()
	for _, item := range []struct {
		name  string
		index int
	}{{"overview.png", 0}, {"sources.png", 1}, {"restore.png", 2}, {"schedule.png", 3}, {"maintenance.png", 4}, {"setup.png", 4}} {
		if item.name == "setup.png" {
			u.settingsIntro.Hide()
			u.setupAccordion.Open(0)
		} else {
			u.settingsIntro.Show()
			u.setupAccordion.Close(0)
		}
		u.tabs.SelectIndex(item.index)
		window.Canvas().Content().Refresh()
		img := window.Canvas().Capture()
		if img == nil {
			t.Fatalf("empty screenshot %s", item.name)
		}
		file, err := os.Create(filepath.Join(output, item.name))
		if err != nil {
			t.Fatal(err)
		}
		if err := png.Encode(file, img); err != nil {
			file.Close()
			t.Fatal(err)
		}
		if err := file.Close(); err != nil {
			t.Fatal(err)
		}
	}
	u.tabs.SelectIndex(0)
	u.operationPanel.Show()
	u.cancelButton.Enable()
	u.progressText.SetText("Backing up Documents · 8.4 GiB of about 18.9 GiB · 843 files · 120 MiB uploaded")
	u.progress.Show()
	u.progress.SetValue(0.45)
	window.Canvas().Content().Refresh()
	progress := window.Canvas().Capture()
	if progress == nil {
		t.Fatal("empty backup progress screenshot")
	}
	progressFile, err := os.Create(filepath.Join(output, "backup-progress.png"))
	if err != nil {
		t.Fatal(err)
	}
	if err := png.Encode(progressFile, progress); err != nil {
		progressFile.Close()
		t.Fatal(err)
	}
	if err := progressFile.Close(); err != nil {
		t.Fatal(err)
	}
	u.operationPanel.Hide()
	u.progress.Hide()
	u.tabs.SelectIndex(0)
	u.about()
	window.Canvas().Content().Refresh()
	about := window.Canvas().Capture()
	if about == nil {
		t.Fatal("empty About screenshot")
	}
	file, err := os.Create(filepath.Join(output, "about.png"))
	if err != nil {
		t.Fatal(err)
	}
	if err := png.Encode(file, about); err != nil {
		file.Close()
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
}
