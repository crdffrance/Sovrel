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
	tasks           map[string][2][]fyne.Resource
}

// The tray is updated on Fyne's event loop, even when the main window is hidden.
type backupTray struct {
	trayArtwork
	idle                         fyne.Resource
	setIcon                      func(fyne.Resource)
	setText                      func(string)
	refreshMenu                  func()
	animation                    *fyne.Animation
	ready, manual                bool
	manualAttention              bool
	agentAttention               bool
	manualGeneration             uint64
	scheduled                    []scheduledBackup
	cancelling                   map[scheduledBackup]bool
	text                         string
	frame                        int
	operation, maintenance, kind string
	still, animating, retrying   bool
	detailAt                     time.Time
}

func (u *desktopUI) showDesktopWindow() {
	if u.stopTrayGuard != nil {
		u.stopTrayGuard()
		u.stopTrayGuard = nil
	}
	u.windowHidden = false
	u.syncMotion()
	u.window.Show()
}

func (u *desktopUI) configureTray(desk desktop.App, icon fyne.Resource) {
	status := fyne.NewMenuItem(tr(trayIdleText), nil)
	status.Disabled = true
	backup := fyne.NewMenuItem(tr(trayStartBackup), nil)
	quit := fyne.NewMenuItem(tr("Quit %s", productName), u.app.Quit)
	quit.IsQuit = true // Fyne otherwise appends its own localized Quit item.
	menu := fyne.NewMenu(productName, status, fyne.NewMenuItemSeparator(),
		fyne.NewMenuItem(tr("Open %s", productName), func() {
			u.showDesktopWindow()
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
	u.syncMotion()
	u.service.onMaintenanceActivity = func(task string) { u.dispatch(func() { tray.maintenance = task; tray.refresh() }) }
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
	if u.privacy.locked {
		return &fyne.MenuItem{Label: tr("Unlock Sovrel"), Disabled: true}
	}
	t := u.tray
	var choices []*fyne.MenuItem
	if t.manual {
		generation := t.manualGeneration
		item := fyne.NewMenuItem(tr("%s (manual)", displayPlan(u.operationPlanID, u.operationPlan)), func() {
			if !u.privacy.locked && t.manual && t.manualGeneration == generation {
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
			if !u.privacy.locked && !t.manual && len(t.scheduled) == 0 {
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
	if u.privacy.locked || t.cancelling[backup] || !slices.Contains(t.scheduled, backup) {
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
	kind := t.operation
	if kind == "" && !active {
		kind = t.maintenance
	}
	if t.retrying {
		kind = "Reconnecting…"
	}
	if kind != "" {
		text = productName + " — " + tr(kind)
		if attention {
			text += " · " + tr(needsAttentionOutcome)
		}
	}
	t.kind = kind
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
	t.detailAt = time.Time{}
	t.frame = -1
	if (active || kind != "") && len(t.frames) != 0 {
		t.tick(0)
		t.animate(!t.still)
		return
	}
	t.animate(false)
	switch {
	case attention && t.attentionIcon != nil:
		t.setIcon(t.attentionIcon)
	case previous != "":
		t.setIcon(t.idle)
	}
}

func (t *backupTray) tick(progress float32) {
	frames := t.frames
	if pair, ok := t.tasks[t.kind]; ok {
		frames = pair[0]
		if t.manualAttention || t.agentAttention {
			frames = pair[1]
		}
	} else {
		switch t.text {
		case trayBackupAttentionText:
			frames = t.attentionFrames
		case trayBackupText:
		default:
			return
		}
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
	art.tasks = make(map[string][2][]fyne.Resource)
	for _, kind := range []string{"Restore", "Verify", installUpdateAction, "Reconnecting…", "Retention cleanup"} {
		var pair [2][]fyne.Resource
		for i := range trayFrameCount {
			copy(icon.Pix, base.Pix)
			frame := i
			if kind == "Restore" {
				frame = trayFrameCount - i
			}
			drawTrayProgressBadge(icon, frame)
			drawTaskGlyph(icon, kind, i)
			for attention := range 2 {
				if attention == 1 {
					drawTrayAttentionBadge(icon)
				}
				graphic, err := encodeTrayIcon(fmt.Sprintf("task-%s-%d-%d.png", kind, i, attention), icon)
				if err != nil {
					return trayArtwork{}, err
				}
				pair[attention] = append(pair[attention], graphic)
			}
		}
		art.tasks[kind] = pair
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

func (t *backupTray) animate(on bool) {
	if t.animation == nil || on == t.animating {
		return
	}
	t.animating = on
	if on {
		t.animation.Start()
	} else {
		t.animation.Stop()
	}
}
func (t *backupTray) setMotion(on bool) {
	t.still = !on
	if !t.ready {
		return
	}
	t.animate(on && (t.kind != "" || t.manual || len(t.scheduled) > 0))
	if !on {
		t.tick(0)
	}
}
func (t *backupTray) setOperation(label string) {
	t.operation = ""
	t.retrying = false
	switch label {
	case quickVerification, fullVerification:
		t.operation = "Verify"
	case "Restore", installUpdateAction, "Retention cleanup":
		t.operation = label
	}
	t.refresh()
}
func (t *backupTray) setDetail(plan string, p app.OperationProgress, speed float64, now time.Time) {
	if !t.ready || t.setText == nil || t.retrying || now.Sub(t.detailAt) < time.Second {
		return
	}
	if t.kind == "" && !t.manual && len(t.scheduled) == 0 {
		return
	}
	_, f, known := progressPresentation(p)
	line := plan
	if known {
		line += fmt.Sprintf(" · %d%%", int(f*100))
	}
	if speed > 0 {
		line += " · " + transferSummary(p, speed)
	}
	tooltip := []rune(tr(t.text) + "\n" + line)
	if len(tooltip) > 120 {
		tooltip = append(tooltip[:119], '…')
	}
	t.setText(string(tooltip))
	t.detailAt = now
}

func drawTaskGlyph(img *image.NRGBA, kind string, frame int) {
	ink := color.NRGBA{230, 255, 247, 255}
	for y := -5; y <= 5; y++ {
		for x := -5; x <= 5; x++ {
			mark := false
			switch kind {
			case "Restore":
				mark = (x <= 0 && absInt(x+4-absInt(y)) <= 1) || absInt(y) <= 1
			case "Verify":
				mark = (x < 0 && absInt(y-x-4) <= 1) || (x >= 0 && absInt(y+x-2) <= 1)
			case "Reconnecting…":
				mark = absInt(y) <= 2 && absInt(x) == 3
				ink = color.NRGBA{255, byte(140 + frame*12), 71, 255}
			case installUpdateAction:
				mark = absInt(x) <= 1 || (y >= 0 && absInt(absInt(x)+y-4) <= 1)
			default:
				mark = absInt(y) <= 1
			}
			if mark {
				img.SetNRGBA(48+x, 48+y, ink)
			}
		}
	}
}
func absInt(v int) int { return max(-v, v) }
