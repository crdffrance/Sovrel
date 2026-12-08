//go:build docscreenshot

package main

import (
	"image/png"
	"os"
	"path/filepath"
	"testing"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/theme"
	sovrelapp "sovrel.local/sovrel/internal/app"
)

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
	sovrelapp.Version = "v0.1.25"
	t.Cleanup(func() { sovrelapp.Version = previousVersion })
	a.Settings().SetTheme(theme.DarkTheme())
	defer a.Quit()
	window := a.NewWindow("Sovrel")
	u := newDesktopUI(a, window)
	window.SetContent(u.content())
	window.Resize(fyne.NewSize(1100, 760))
	u.status.SetText("Repository healthy")
	u.statusText.SetText("Repository healthy\nLast backup: 8 Dec 2026 at 10:42\nLast full verification: 7 Dec 2026\nStorage: S3-compatible")
	u.agentText.SetText("Running\nBackups: daily at 02:15\nIntegrity: every 7 days\nRetention: every 7 days")
	u.sources.SetText("BACKUP NAME\tPATH\nDocuments\t/Users/alex/Documents\nPhotos\t/Users/alex/Pictures")
	u.databases.SetText("BACKUP NAME\tENGINE\tDATABASE\nProject DB\tMariaDB\tproject")
	u.snapshots.Options = []string{"Documents · 8 Dec 2026, 10:42 · workstation-01 · 2cb84fa23b81", "Photos · 8 Dec 2026, 10:38 · workstation-01 · 7d031930e5cb"}
	u.snapshots.Refresh()
	u.snapshots.SetSelected(u.snapshots.Options[0])
	u.updateText.SetText("Sovrel v0.1.25 is up to date. Signed release checksums verified during updates.")
	window.Show()
	for _, item := range []struct {
		name  string
		index int
	}{{"overview.png", 0}, {"sources.png", 1}, {"restore.png", 2}, {"schedule.png", 3}, {"maintenance.png", 4}, {"setup.png", 5}} {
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
