package main

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"math"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/systray"
	imagedraw "golang.org/x/image/draw"
)

const (
	trayIdleText   = "Sovrel — No backup running"
	trayBackupText = "Sovrel — Backup in progress"
	trayFrameCount = 8
)

// The tray is updated on Fyne's event loop, even when the main window is hidden.
type backupTray struct {
	idle              fyne.Resource
	frames            []fyne.Resource
	setIcon           func(fyne.Resource)
	setText           func(string)
	animation         *fyne.Animation
	ready             bool
	manual, scheduled bool
	text              string
	frame             int
}

func (u *desktopUI) configureTray(desk desktop.App, icon fyne.Resource) {
	status := fyne.NewMenuItem(trayIdleText, nil)
	status.Disabled = true
	quit := fyne.NewMenuItem("Quit Sovrel", u.app.Quit)
	quit.IsQuit = true // Fyne otherwise appends its own localized Quit item.
	menu := fyne.NewMenu("Sovrel", status, fyne.NewMenuItemSeparator(),
		fyne.NewMenuItem("Open Sovrel", func() {
			u.windowHidden = false
			u.window.Show()
			u.window.RequestFocus()
		}),
		fyne.NewMenuItem("Back up now", u.backupNow),
		fyne.NewMenuItemSeparator(), quit,
	)
	frames, err := buildTrayFrames(icon.Content())
	if err != nil {
		fyne.LogError("Could not prepare the backup tray animation", err)
	}
	tray := &backupTray{idle: icon, frames: frames, setIcon: desk.SetSystemTrayIcon, frame: -1}
	tray.setText = func(text string) {
		systray.SetTooltip(text)
		if status.Label != text {
			status.Label = text
			menu.Refresh()
		}
	}
	if len(frames) > 1 {
		tray.animation = fyne.NewAnimation(1600*time.Millisecond, tray.tick)
		tray.animation.Curve = fyne.AnimationLinear
		tray.animation.RepeatCount = fyne.AnimationRepeatForever
	}
	u.tray = tray
	u.service.onBackupActivity = func(active bool) {
		u.dispatch(func() {
			tray.scheduled = active
			tray.refresh()
		})
	}
	desk.SetSystemTrayMenu(menu)
	u.app.Lifecycle().SetOnStarted(func() {
		tray.ready = true
		tray.refresh()
	})
}

func (u *desktopUI) setManualTrayBackup(active bool) {
	if u.tray != nil {
		u.tray.manual = active
		u.tray.refresh()
	}
}

func (t *backupTray) refresh() {
	if !t.ready {
		return
	}
	active := t.manual || t.scheduled
	text := trayIdleText
	if active {
		text = trayBackupText
	}
	if text == t.text {
		return
	}
	t.text = text
	t.setText(text)
	if len(t.frames) == 0 {
		return
	}
	if active {
		t.tick(0)
		if t.animation != nil && fyne.CurrentApp().Settings().ShowAnimations() {
			t.animation.Start()
		}
	} else if t.frame >= 0 {
		if t.animation != nil {
			t.animation.Stop()
		}
		t.frame = -1
		t.setIcon(t.idle)
	}
}

func (t *backupTray) tick(progress float32) {
	if t.text != trayBackupText {
		return
	}
	index := min(len(t.frames)-1, int(progress*float32(len(t.frames))))
	if index != t.frame {
		t.frame = index
		t.setIcon(t.frames[index])
	}
}

// Render one small rotating badge over the existing Sovrel logo. The fixed
// frames are reused for every cycle, including on Windows' native icon cache.
func buildTrayFrames(raw []byte) ([]fyne.Resource, error) {
	logo, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	const size = 64
	base := image.NewNRGBA(image.Rect(0, 0, size, size))
	imagedraw.CatmullRom.Scale(base, base.Bounds(), logo, logo.Bounds(), draw.Src, nil)

	frames := make([]fyne.Resource, 0, trayFrameCount)
	for frame := range trayFrameCount {
		icon := image.NewNRGBA(base.Bounds())
		copy(icon.Pix, base.Pix)
		start := float64(frame) * (2 * math.Pi / trayFrameCount)
		for y := 32; y < size; y++ {
			for x := 32; x < size; x++ {
				dx, dy := float64(x)-47.5, float64(y)-47.5
				distance := math.Hypot(dx, dy)
				if distance > 15.5 {
					continue
				}
				pixel := color.NRGBA{R: 18, G: 59, B: 53, A: 255}
				switch {
				case distance > 13.8:
					pixel = color.NRGBA{R: 245, G: 253, B: 250, A: 255}
				case distance >= 6.1 && distance <= 10.1:
					pixel = color.NRGBA{R: 78, G: 118, B: 107, A: 255}
					angle := math.Mod(math.Atan2(dy, dx)-start+4*math.Pi, 2*math.Pi)
					if angle < 0.8*math.Pi {
						pixel = color.NRGBA{R: 157, G: 229, B: 201, A: 255}
					}
				}
				icon.SetNRGBA(x, y, pixel)
			}
		}
		var encoded bytes.Buffer
		if err := png.Encode(&encoded, icon); err != nil {
			return nil, err
		}
		frames = append(frames, fyne.NewStaticResource(fmt.Sprintf("sovrel-tray-%d.png", frame), encoded.Bytes()))
	}
	return frames, nil
}
