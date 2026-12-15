package main

import (
	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/test"
	"sovrel.local/sovrel/internal/app"
	"testing"
	"time"
)

func TestOverviewPeriodAndQuietHours(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.Local)
	total, bars := rollup([]app.DaySummary{{Date: "2025-12-25", Points: 4}, {Date: "2025-12-26", Points: 2, Uploaded: 250}, {Date: "2026-01-01", Points: 1, Uploaded: 120}}, now, 7)
	if total.Points != 3 || bars[0] != 250 || bars[6] != 120 || !quietNow("22–07", 0) || quietNow("22–07", 7) || quietNow("", 23) {
		t.Fatal(total, bars)
	}
	a := test.NewApp()
	defer a.Quit()
	a.Settings().SetTheme(sovrelTheme{})
	w := a.NewWindow(productName)
	u := newDesktopUI(a, w)
	w.SetContent(u.content())
	w.Resize(fyne.NewSize(1100, 760))
	u.restore.calendar()
	if w.Canvas().Overlays().Top() == nil {
		t.Fatal("calendar hidden")
	}
	for _, content := range [][]byte{[]byte("test"), {0}} {
		if previewContent(content) == nil {
			t.Fatal("no preview")
		}
	}
}
