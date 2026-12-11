package main

import (
	"bytes"
	"image/png"
	"slices"
	"testing"

	"fyne.io/fyne/v2"
)

func TestTrayTracksOverlappingBackups(t *testing.T) {
	idle := fyne.NewStaticResource("idle", nil)
	first := fyne.NewStaticResource("frame-one", nil)
	second := fyne.NewStaticResource("frame-two", nil)
	var tooltips, icons []string
	tray := &backupTray{
		idle: idle, frames: []fyne.Resource{first, second}, frame: -1,
		setText: func(text string) { tooltips = append(tooltips, text) },
		setIcon: func(icon fyne.Resource) { icons = append(icons, icon.Name()) },
	}
	u := &desktopUI{tray: tray}
	tray.refresh()
	if len(tooltips)+len(icons) != 0 {
		t.Fatal("tray was used before it started")
	}
	tray.ready = true
	tray.refresh()
	u.setManualTrayBackup(true)
	tray.tick(0.75)
	tray.tick(0.9)
	tray.scheduled = true
	tray.refresh()
	u.setManualTrayBackup(false)
	if tray.text != trayBackupText {
		t.Fatal("finishing a manual backup reset the active scheduled backup")
	}
	tray.scheduled = false
	tray.refresh()
	tray.tick(0.75)
	if !slices.Equal(tooltips, []string{trayIdleText, trayBackupText, trayIdleText}) {
		t.Fatalf("unexpected tray tooltips: %v", tooltips)
	}
	if !slices.Equal(icons, []string{"frame-one", "frame-two", "idle"}) {
		t.Fatalf("unexpected tray frames: %v", icons)
	}
}

func TestTrayFramesKeepLogoAndRotateBadge(t *testing.T) {
	frames, err := buildTrayFrames(appIcon())
	if err != nil || len(frames) != trayFrameCount {
		t.Fatalf("build tray frames: %d frames, %v", len(frames), err)
	}
	first, err := png.Decode(bytes.NewReader(frames[0].Content()))
	if err != nil {
		t.Fatal(err)
	}
	for i, frame := range frames[1:] {
		content := frame.Content()
		if bytes.Equal(content, frames[i].Content()) {
			t.Fatalf("frames %d and %d are identical", i, i+1)
		}
		icon, err := png.Decode(bytes.NewReader(content))
		if err != nil {
			t.Fatal(err)
		}
		if icon.Bounds() != first.Bounds() || icon.At(24, 24) != first.At(24, 24) {
			t.Fatalf("frame %d changed the base logo or dimensions", i+1)
		}
	}
}
