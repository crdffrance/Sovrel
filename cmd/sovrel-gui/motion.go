package main

import (
	"image/color"
	"math"
	"strconv"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

const prefMotion = "desktop.motion"

type motionLevel int

const (
	motionFluid motionLevel = iota
	motionReduced
	motionOff
)

var motionKeys = []string{"fluid", "reduced", "off"}

func motionPreference(p fyne.Preferences) motionLevel {
	for i, key := range motionKeys {
		if p.String(prefMotion) == key {
			return motionLevel(i)
		}
	}
	return motionFluid
}

type visualState struct {
	completeFiles, completeBytes, reusedBytes int64
	scheduledID                               string
	planEnter                                 entrance
	choice                                    motionLevel
	systemReduced                             bool
	bars                                      map[*motionBar]bool
	manual, scheduled                         *speedChart
	notice                                    *resultNotice
	badge                                     *healthBadge
	countdown                                 *widget.Label
	started                                   time.Time
	lastStep                                  string
	phaseEnter                                entrance
	phaseIcon                                 *widget.Icon
	currentAction                             string
	taskbarState                              taskbarProgress
}

func (u *desktopUI) level() motionLevel {
	if u.windowHidden || !u.app.Settings().ShowAnimations() || u.fx.systemReduced {
		return motionOff
	}
	return u.fx.choice
}

func (u *desktopUI) syncMotion() {
	if u.fx.taskbarState.active {
		u.paintTaskbar()
	}
	quietControls.Store(u.fx.choice != motionFluid || u.fx.systemReduced)
	for b := range u.fx.bars {
		b.sync()
	}
	if u.tray != nil {
		u.tray.setMotion(u.fx.choice == motionFluid && !u.fx.systemReduced && u.app.Settings().ShowAnimations())
	}
}
func (u *desktopUI) motionSelect() *widget.Select {
	control := widget.NewSelect([]string{tr("Fluid"), tr("Reduced"), tr("Off")}, nil)
	control.SetSelectedIndex(int(u.fx.choice))
	control.OnChanged = func(string) {
		i := control.SelectedIndex()
		if i < 0 {
			return
		}
		u.fx.choice = motionLevel(i)
		u.app.Preferences().SetString(prefMotion, motionKeys[i])
		u.syncMotion()
	}
	return control
}

// Widgets keep the true value even while the visible fill catches up.
type motionBar struct {
	widget.BaseWidget
	ui                      *desktopUI
	Value                   float64
	counter                 *widget.Label
	waiting, running, plain bool
	shown, wave             float32
	loop, tween             *fyne.Animation
	track, fill, light      *canvas.Rectangle
}

func (u *desktopUI) bar(waiting bool) *motionBar {
	b := &motionBar{ui: u, waiting: waiting, track: canvas.NewRectangle(color.Transparent), fill: canvas.NewRectangle(color.Transparent), light: canvas.NewRectangle(color.NRGBA{255, 255, 255, 90})}
	b.ExtendBaseWidget(b)
	for _, r := range []*canvas.Rectangle{b.track, b.fill, b.light} {
		r.CornerRadius = 4
	}
	b.Hide()
	return b
}

type barLayout struct{ b *motionBar }

func (barLayout) MinSize([]fyne.CanvasObject) fyne.Size { return fyne.NewSize(6, 8) }
func (l barLayout) Layout(_ []fyne.CanvasObject, s fyne.Size) {
	b := l.b
	b.track.Resize(s)
	width := b.shown * s.Width
	x := float32(0)
	if b.waiting {
		width = s.Width * .26
		x = (s.Width - width) * float32(.5-.5*math.Cos(float64(b.wave)*2*math.Pi))
	}
	b.fill.Move(fyne.NewPos(x, 0))
	b.fill.Resize(fyne.NewSize(width, s.Height))
	shine := float32(0)
	if b.loop != nil && !b.waiting && width > 30 {
		shine = min(54, width*.3)
	}
	b.light.Move(fyne.NewPos((width-shine)*b.wave, 0))
	b.light.Resize(fyne.NewSize(shine, s.Height))
}
func (b *motionBar) CreateRenderer() fyne.WidgetRenderer {
	b.track.FillColor = theme.Color(theme.ColorNameSeparator)
	b.fill.FillColor = theme.Color(theme.ColorNamePrimary)
	return widget.NewSimpleRenderer(container.New(barLayout{b}, b.track, b.fill, b.light))
}
func (b *motionBar) Refresh() {
	b.track.FillColor = theme.Color(theme.ColorNameSeparator)
	b.fill.FillColor = theme.Color(theme.ColorNamePrimary)
	b.BaseWidget.Refresh()
}
func (b *motionBar) percentage() fyne.CanvasObject {
	b.counter = title("0%")
	b.counter.SizeName = theme.SizeNameSubHeadingText
	b.counter.Alignment = fyne.TextAlignTrailing
	b.counter.Hide()
	return accentLabel(b.counter, theme.ColorNamePrimary)
}
func (b *motionBar) paint() {
	if b.counter != nil && !b.Hidden {
		text := strconv.Itoa(int(b.shown*100+.0001)) + "%"
		if b.counter.Text != text {
			b.counter.SetText(text)
		}
	}
	barLayout{b}.Layout(nil, b.Size())
	canvas.Refresh(b)
}
func (b *motionBar) Start() {
	if b.running || b.Hidden {
		return
	}
	b.running = true
	b.ui.fx.bars[b] = true
	b.sync()
}
func (b *motionBar) Running() bool { return b.running }
func (b *motionBar) Stop() {
	b.running = false
	delete(b.ui.fx.bars, b)
	b.sync()
}
func (b *motionBar) Hide() {
	if b.Hidden {
		return
	}
	b.BaseWidget.Hide()
	if b.counter != nil {
		b.counter.Hide()
	}
	b.Stop()
}
func (b *motionBar) Show() {
	b.BaseWidget.Show()
	if b.counter != nil {
		b.counter.Show()
	}
	b.Start()
}
func (b *motionBar) sync() {
	u := b.ui
	active := b.running && u.level() != motionOff
	if b == u.scheduledWaiting || b == u.scheduledProgress {
		active = active && u.tabs != nil && u.tabs.SelectedIndex() == plansView
	}
	if !active {
		if b.tween != nil {
			b.tween.Stop()
			b.tween = nil
		}
		b.shown = float32(b.Value)
	}
	if !active || b.plain || u.level() != motionFluid {
		if b.loop != nil {
			b.loop.Stop()
			b.loop = nil
		}
		b.wave = .25
	} else if b.loop == nil {
		a := fyne.NewAnimation(1800*time.Millisecond, nil)
		a.Curve = fyne.AnimationLinear
		a.RepeatCount = fyne.AnimationRepeatForever
		a.Tick = func(t float32) {
			if b.loop != a {
				return
			}
			b.wave = t
			b.paint()
		}
		b.loop = a
		a.Start()
	}
	b.paint()
}
func (b *motionBar) SetValue(v float64) {
	v = min(1, max(0, v))
	if b.Value == v {
		return
	}
	b.Value = v
	if b.tween != nil {
		b.tween.Stop()
		b.tween = nil
	}
	goal := float32(v)
	if !b.running || b.ui.level() == motionOff || goal < b.shown || b == b.ui.scheduledProgress && b.ui.tabs.SelectedIndex() != plansView {
		b.shown = goal
		b.paint()
		return
	}
	start := b.shown
	a := fyne.NewAnimation(180*time.Millisecond, nil)
	a.Curve = fyne.AnimationEaseOut
	a.Tick = func(t float32) {
		if b.tween != a {
			return
		}
		b.shown = start + (goal-start)*t
		b.paint()
		if t == 1 {
			b.tween = nil
		}
	}
	b.tween = a
	a.Start()
}

// Keep the movement inside the original bounds to avoid covering adjacent controls.
type entrance struct {
	offset float32
	anim   *fyne.Animation
	view   *fyne.Container
}

func (e *entrance) MinSize(o []fyne.CanvasObject) fyne.Size {
	if !o[0].Visible() {
		return fyne.Size{}
	}
	return o[0].MinSize()
}
func (e *entrance) Layout(o []fyne.CanvasObject, s fyne.Size) {
	o[0].Move(fyne.NewPos(e.offset, 0))
	o[0].Resize(fyne.NewSize(max(0, s.Width-e.offset), s.Height))
}
func (e *entrance) wrap(child fyne.CanvasObject) fyne.CanvasObject {
	e.view = container.New(e, child)
	return e.view
}
func (e *entrance) play(u *desktopUI) {
	if e.view == nil {
		return
	}
	if e.anim != nil {
		e.anim.Stop()
		e.anim = nil
	}
	if u.level() != motionFluid {
		e.offset = 0
		e.view.Refresh()
		return
	}
	a := fyne.NewAnimation(185*time.Millisecond, nil)
	a.Curve = fyne.AnimationEaseOut
	a.Tick = func(t float32) {
		if e.anim != a {
			return
		}
		if u.level() != motionFluid {
			t = 1
		}
		e.offset = (1 - t) * 10
		e.Layout(e.view.Objects, e.view.Size())
		canvas.Refresh(e.view)
		if t == 1 {
			e.anim = nil
		}
	}
	e.anim = a
	a.Start()
}
