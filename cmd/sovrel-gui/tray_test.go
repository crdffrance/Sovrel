package main

import (
	"bytes"
	"context"
	"image/color"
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
		trayArtwork: trayArtwork{frames: []fyne.Resource{first, second}}, idle: idle, frame: -1,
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
	tray.scheduled = []scheduledBackup{{id: "SCHEDULED"}}
	tray.refresh()
	u.setManualTrayBackup(false)
	if tray.text != trayBackupText {
		t.Fatal("finishing a manual backup reset the active scheduled backup")
	}
	tray.scheduled = nil
	tray.refresh()
	tray.tick(0.75)
	if !slices.Equal(tooltips, []string{trayIdleText, trayBackupText, trayIdleText}) {
		t.Fatalf("unexpected tray tooltips: %v", tooltips)
	}
	if !slices.Equal(icons, []string{"frame-one", "frame-two", "idle"}) {
		t.Fatalf("unexpected tray frames: %v", icons)
	}
}

func TestTrayCancelActionTargetsTheActiveBackup(t *testing.T) {
	u := testDesktop(t)
	u.tray = &backupTray{}
	if got := u.trayBackupAction(); got.Label != trayStartBackup {
		t.Fatalf("idle action = %q", got.Label)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	u.backupCancel = cancel
	u.operationPlan = "Documents"
	u.setManualTrayBackup(true)
	manual := u.trayBackupAction()
	if manual.Label != trayCancelBackup || manual.Disabled || manual.ChildMenu != nil {
		t.Fatalf("manual backup action = %+v", manual)
	}
	u.tray.scheduled = []scheduledBackup{{label: "Photos", id: "SCHEDULED"}}
	multiple := u.trayBackupAction()
	if multiple.Label != trayCancelBackup || multiple.ChildMenu == nil || len(multiple.ChildMenu.Items) != 2 {
		t.Fatalf("overlapping backup action = %+v", multiple)
	}
	if multiple.ChildMenu.Items[0].Label != "Documents (manual)" || multiple.ChildMenu.Items[1].Label != "Photos (scheduled)" {
		t.Fatalf("backup choices = %+v", multiple.ChildMenu.Items)
	}
	multiple.ChildMenu.Items[0].Action()
	if ctx.Err() != context.Canceled || !u.cancelRequested {
		t.Fatal("the tray did not signal the manual backup context")
	}
	if !u.trayBackupAction().ChildMenu.Items[0].Disabled {
		t.Fatal("a pending cancellation still accepts clicks")
	}
	u.setManualTrayBackup(false)
	if got := u.trayBackupAction(); got.Label != trayCancelBackup || got.Disabled || got.Action == nil {
		t.Fatalf("scheduled backup action = %+v", got)
	}
	u.tray.scheduled = nil
	if got := u.trayBackupAction(); got.Label != trayStartBackup {
		t.Fatalf("the menu did not return to %q", trayStartBackup)
	}
	next, cancelNext := context.WithCancel(t.Context())
	defer cancelNext()
	u.backupCancel, u.cancelRequested = cancelNext, false
	u.setManualTrayBackup(true)
	manual.Action()
	if next.Err() != nil {
		t.Fatal("a stale menu action cancelled a new manual backup")
	}
}

func TestTrayFramesKeepLogoAndRotateBadge(t *testing.T) {
	artwork, err := buildTrayArtwork(appIcon())
	frames := artwork.frames
	if err != nil || len(frames) != trayFrameCount || len(artwork.attentionFrames) != trayFrameCount || artwork.attentionIcon == nil {
		t.Fatalf("build tray frames: %d normal frames, %d alert frames, %v", len(frames), len(artwork.attentionFrames), err)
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

func TestTrayAttentionBadgeRemainsVisibleDuringBackup(t *testing.T) {
	art, err := buildTrayArtwork(appIcon())
	if err != nil {
		t.Fatal(err)
	}
	icon, err := png.Decode(bytes.NewReader(art.attentionIcon.Content()))
	if err != nil {
		t.Fatal(err)
	}
	red := color.NRGBA{R: 190, G: 32, B: 51, A: 255}
	white := color.NRGBA{R: 255, G: 255, B: 255, A: 255}
	if icon.At(41, 14) != red || icon.At(47, 14) != white || icon.At(47, 23) != white {
		t.Fatal("the alert icon does not show the red badge and its exclamation mark")
	}
	var texts, icons []string
	tray := &backupTray{
		trayArtwork: art, idle: fyne.NewStaticResource("idle", nil), ready: true, frame: -1,
		setText: func(text string) { texts = append(texts, text) },
		setIcon: func(icon fyne.Resource) { icons = append(icons, icon.Name()) },
	}
	u := &desktopUI{tray: tray}
	tray.refresh()
	u.setManualAttention(true)
	u.setManualTrayBackup(true)
	tray.tick(0.75)
	tray.agentAttention = true
	u.setManualAttention(false)
	u.setManualTrayBackup(false)
	tray.agentAttention = false
	tray.refresh()
	if !slices.Equal(texts, []string{trayIdleText, trayAttentionText, trayBackupAttentionText, trayAttentionText, trayIdleText}) {
		t.Fatalf("unexpected tray states: %v", texts)
	}
	if !slices.Equal(icons, []string{art.attentionIcon.Name(), art.attentionFrames[0].Name(), art.attentionFrames[6].Name(), art.attentionIcon.Name(), "idle"}) {
		t.Fatalf("unexpected tray images: %v", icons)
	}
	fading, err := png.Decode(bytes.NewReader(art.attentionFrames[6].Content()))
	if err != nil || fading.At(41, 14) != red {
		t.Fatalf("the animation frame is missing its alert badge: %v", err)
	}
}
