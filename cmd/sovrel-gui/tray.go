package main

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"math"
	"slices"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/systray"
	imagedraw "golang.org/x/image/draw"
	"sovrel.local/sovrel/internal/app"
)

const (
	trayIdleText            = productName + " — No backup running"
	trayBackupText          = productName + " — Backup in progress"
	trayAttentionText       = productName + " — Needs attention"
	trayBackupAttentionText = productName + " — Backup in progress · Needs attention"
	trayFrameCount          = 8
	trayStartBackup         = "Back up now"
	trayCancelBackup        = "Cancel backup"
)

type scheduledBackup struct {
	config, id, label string
}

type trayArtwork struct {
	frames          []fyne.Resource
	attentionFrames []fyne.Resource
	attentionIcon   fyne.Resource
}

// The tray is updated on Fyne's event loop, even when the main window is hidden.
type backupTray struct {
	trayArtwork
	idle             fyne.Resource
	setIcon          func(fyne.Resource)
	setText          func(string)
	refreshMenu      func()
	animation        *fyne.Animation
	ready, manual    bool
	manualAttention  bool
	agentAttention   bool
	manualGeneration uint64
	scheduled        []scheduledBackup
	cancelling       map[scheduledBackup]bool
	text             string
	frame            int
}

func (u *desktopUI) configureTray(desk desktop.App, icon fyne.Resource) {
	status := fyne.NewMenuItem(tr(trayIdleText), nil)
	status.Disabled = true
	backup := fyne.NewMenuItem(tr(trayStartBackup), nil)
	quit := fyne.NewMenuItem(tr("Quit %s", productName), u.app.Quit)
	quit.IsQuit = true // Fyne otherwise appends its own localized Quit item.
	menu := fyne.NewMenu(productName, status, fyne.NewMenuItemSeparator(),
		fyne.NewMenuItem(tr("Open %s", productName), func() {
			u.windowHidden = false
			u.window.Show()
			u.window.RequestFocus()
		}),
		backup,
		fyne.NewMenuItemSeparator(), quit,
	)
	artwork, err := buildTrayArtwork(icon.Content())
	if err != nil {
		fyne.LogError("Could not prepare the backup tray icons", err)
	}
	tray := &backupTray{trayArtwork: artwork, idle: icon, setIcon: desk.SetSystemTrayIcon, setText: systray.SetTooltip, frame: -1}
	tray.refreshMenu = func() {
		status.Label = tr(tray.text)
		*backup = *u.trayBackupAction()
		menu.Refresh()
	}
	if len(tray.frames) > 1 {
		tray.animation = fyne.NewAnimation(1600*time.Millisecond, tray.tick)
		tray.animation.Curve = fyne.AnimationLinear
		tray.animation.RepeatCount = fyne.AnimationRepeatForever
	}
	u.tray = tray
	*backup = *u.trayBackupAction()
	u.service.onBackupActivity = func(active []scheduledBackup) {
		u.dispatch(func() {
			tray.scheduled = active
			for backup := range tray.cancelling {
				if !slices.Contains(active, backup) {
					delete(tray.cancelling, backup)
				}
			}
			tray.refresh()
		})
	}
	u.service.onAgentAttention = func(active bool) {
		u.dispatch(func() {
			tray.agentAttention = active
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
		if active {
			u.tray.manualGeneration++
		}
		u.tray.manual = active
		u.tray.refresh()
	}
}

func (u *desktopUI) setManualAttention(active bool) {
	if u.tray != nil && u.tray.manualAttention != active {
		u.tray.manualAttention = active
		u.tray.refresh()
	}
}

func (u *desktopUI) trayBackupAction() *fyne.MenuItem {
	t := u.tray
	var choices []*fyne.MenuItem
	if t.manual {
		generation := t.manualGeneration
		item := fyne.NewMenuItem(tr("%s (manual)", displayPlan(u.operationPlanID, u.operationPlan)), func() {
			if t.manual && t.manualGeneration == generation {
				u.requestOperationCancel()
			}
		})
		item.Disabled = u.cancelRequested
		choices = append(choices, item)
	}
	for _, backup := range t.scheduled {
		item := fyne.NewMenuItem(tr("%s (scheduled)", backup.label), func() { u.cancelTrayScheduledBackup(backup) })
		item.Disabled = t.cancelling[backup]
		choices = append(choices, item)
	}
	switch len(choices) {
	case 0:
		return fyne.NewMenuItem(tr(trayStartBackup), func() {
			if !t.manual && len(t.scheduled) == 0 {
				u.backupNow()
			}
		})
	case 1:
		item := choices[0]
		item.Label = tr(trayCancelBackup)
		if item.Disabled {
			item.Label = tr("Cancelling backup…")
		}
		return item
	default:
		item := fyne.NewMenuItem(tr(trayCancelBackup), nil)
		item.ChildMenu = fyne.NewMenu("", choices...)
		return item
	}
}

func (u *desktopUI) cancelTrayScheduledBackup(backup scheduledBackup) {
	t := u.tray
	if t.cancelling[backup] || !slices.Contains(t.scheduled, backup) {
		return
	}
	if t.cancelling == nil {
		t.cancelling = make(map[scheduledBackup]bool)
	}
	t.cancelling[backup] = true
	u.status.SetText(tr("Requesting backup cancellation…"))
	t.refresh()
	go func() {
		err := app.RequestScheduledBackupCancellation(backup.config, backup.id)
		u.dispatch(func() {
			if err != nil {
				delete(t.cancelling, backup)
				u.status.SetText(tr("Could not cancel backup. %s", err.Error()))
				t.refresh()
				return
			}
			u.status.SetText(tr("Backup cancellation requested."))
			u.log(backup.label + " · " + cancellationMessage)
		})
	}()
}

func (t *backupTray) refresh() {
	if !t.ready {
		return
	}
	active := t.manual || len(t.scheduled) > 0
	attention := t.manualAttention || t.agentAttention
	text := trayIdleText
	switch {
	case active && attention:
		text = trayBackupAttentionText
	case active:
		text = trayBackupText
	case attention:
		text = trayAttentionText
	}
	previous := t.text
	if text != previous {
		t.text = text
		t.setText(tr(text))
	}
	if t.refreshMenu != nil {
		t.refreshMenu()
	}
	if text == previous {
		return
	}
	wasActive := previous == trayBackupText || previous == trayBackupAttentionText
	t.frame = -1
	if active && len(t.frames) != 0 {
		t.tick(0)
		if !wasActive && t.animation != nil && fyne.CurrentApp().Settings().ShowAnimations() {
			t.animation.Start()
		}
		return
	}
	if wasActive && t.animation != nil {
		t.animation.Stop()
	}
	switch {
	case attention && t.attentionIcon != nil:
		t.setIcon(t.attentionIcon)
	case previous != "":
		t.setIcon(t.idle)
	}
}

func (t *backupTray) tick(progress float32) {
	frames := t.frames
	switch t.text {
	case trayBackupAttentionText:
		frames = t.attentionFrames
	case trayBackupText:
	default:
		return
	}
	if len(frames) == 0 {
		return
	}
	index := min(len(frames)-1, int(progress*float32(len(frames))))
	if index != t.frame {
		t.frame = index
		t.setIcon(frames[index])
	}
}

// Build both versions of the rotating badge so attention remains visible during
// a backup. Reuse the artwork for every cycle, including on Windows.
func buildTrayArtwork(raw []byte) (trayArtwork, error) {
	logo, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		return trayArtwork{}, err
	}
	const size = 64
	base := image.NewNRGBA(image.Rect(0, 0, size, size))
	imagedraw.CatmullRom.Scale(base, base.Bounds(), logo, logo.Bounds(), draw.Src, nil)

	art := trayArtwork{
		frames: make([]fyne.Resource, 0, trayFrameCount), attentionFrames: make([]fyne.Resource, 0, trayFrameCount),
	}
	icon := image.NewNRGBA(base.Bounds())
	copy(icon.Pix, base.Pix)
	drawTrayAttentionBadge(icon)
	art.attentionIcon, err = encodeTrayIcon("sovrel-tray-attention.png", icon)
	if err != nil {
		return trayArtwork{}, err
	}
	for frame := range trayFrameCount {
		copy(icon.Pix, base.Pix)
		drawTrayProgressBadge(icon, frame)
		running, err := encodeTrayIcon(fmt.Sprintf("sovrel-tray-%d.png", frame), icon)
		if err != nil {
			return trayArtwork{}, err
		}
		art.frames = append(art.frames, running)

		drawTrayAttentionBadge(icon)
		withAttention, err := encodeTrayIcon(fmt.Sprintf("sovrel-tray-attention-%d.png", frame), icon)
		if err != nil {
			return trayArtwork{}, err
		}
		art.attentionFrames = append(art.attentionFrames, withAttention)
	}
	return art, nil
}

func encodeTrayIcon(name string, icon *image.NRGBA) (fyne.Resource, error) {
	var encoded bytes.Buffer
	if err := png.Encode(&encoded, icon); err != nil {
		return nil, err
	}
	return fyne.NewStaticResource(name, encoded.Bytes()), nil
}

func drawTrayProgressBadge(icon *image.NRGBA, frame int) {
	start := float64(frame) * (2 * math.Pi / trayFrameCount)
	for y := 32; y < 64; y++ {
		for x := 32; x < 64; x++ {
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
}

func drawTrayAttentionBadge(icon *image.NRGBA) {
	red := color.NRGBA{R: 190, G: 32, B: 51, A: 255}
	white := color.NRGBA{R: 255, G: 255, B: 255, A: 255}
	for y := 0; y < 32; y++ {
		for x := 32; x < 64; x++ {
			distance := math.Hypot(float64(x)-47.5, float64(y)-15.5)
			if distance > 15.5 {
				continue
			}
			mark := x >= 45 && x <= 50 && (y >= 7 && y <= 17 || y >= 21 && y <= 25)
			pixel := red
			if distance > 13.4 || mark {
				pixel = white
			}
			icon.SetNRGBA(x, y, pixel)
		}
	}
}
