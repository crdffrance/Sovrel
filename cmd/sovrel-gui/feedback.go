package main

import (
	"image"
	"strings"

	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
	"golang.org/x/image/vector"
)

type healthBadge struct {
	icon   *canvas.Raster
	tone   uint32
	symbol string
	tick   float32
	anim   *fyne.Animation
}

func newHealthBadge() *healthBadge {
	b := &healthBadge{symbol: "pending", tone: 0xb9d8d0}
	b.icon = canvas.NewRaster(b.paint)
	b.icon.SetMinSize(fyne.NewSize(42, 42))
	return b
}
func (b *healthBadge) paint(w, h int) image.Image {
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	if w < 1 || h < 1 {
		return dst
	}
	s := float32(min(w, h)) / 40
	path := vector.NewRasterizer(w, h)
	path.MoveTo(20*s, 2*s)
	path.LineTo(36*s, 8*s)
	path.QuadTo(37*s, 30*s, 20*s, 38*s)
	path.QuadTo(3*s, 30*s, 4*s, 8*s)
	path.ClosePath()
	path.Draw(dst, dst.Bounds(), image.NewUniform(rgb(b.tone)), image.Point{})
	path.Reset(w, h)
	line := func(x, y, x1, y1 float32) {
		dx, dy := x1-x, y1-y
		norm := float32(1.6) / max(1, max(absCoord(dx), absCoord(dy)))
		dx, dy = dx*norm, dy*norm
		path.MoveTo((x-dy)*s, (y+dx)*s)
		path.LineTo((x1-dy)*s, (y1+dx)*s)
		path.LineTo((x1+dy)*s, (y1-dx)*s)
		path.LineTo((x+dy)*s, (y-dx)*s)
		path.ClosePath()
	}
	switch b.symbol {
	case "ok":
		t := min(1, b.tick*3)
		line(12, 19, 12+6*t, 19+6*t)
		if b.tick > 1.0/3 {
			t = (b.tick - 1.0/3) * 1.5
			line(16.7, 25, 16.7+11*t, 25-12*t)
		}
	case "error", "partial":
		line(20, 10, 20, 22)
		line(20, 25, 20, 28)
	case "paused":
		line(16, 12, 16, 25)
		line(24, 12, 24, 25)
	case "active":
		line(20, 11, 20, 28)
		line(12, 19, 20, 11)
		line(20, 11, 28, 19)
	default:
		line(13, 19, 27, 19)
	}
	path.Draw(dst, dst.Bounds(), image.NewUniform(rgb(0x103631)), image.Point{})
	return dst
}
func absCoord(x float32) float32 {
	if x < 0 {
		return -x
	}
	return x
}
func (b *healthBadge) set(u *desktopUI, symbol string) {
	if b.symbol == symbol {
		return
	}
	if b.anim != nil {
		b.anim.Stop()
		b.anim = nil
	}
	b.symbol = symbol
	switch symbol {
	case "ok":
		b.tone = 0x94e6bb
	case "active":
		b.tone = 0x8bcfff
	case "error":
		b.tone = 0xff989b
	case "partial":
		b.tone = 0xffcc79
	default:
		b.tone = 0xb9d8d0
	}
	b.tick = 1
	if symbol == "ok" && u.level() == motionFluid {
		a := fyne.NewAnimation(260*time.Millisecond, nil)
		a.Tick = func(t float32) {
			if b.anim != a {
				return
			}
			if u.level() != motionFluid {
				t = 1
			}
			b.tick = t
			b.icon.Refresh()
			if t == 1 {
				b.anim = nil
			}
		}
		b.anim = a
		a.Start()
	} else {
		b.icon.Refresh()
	}
}

type resultNotice struct {
	view            *fyne.Container
	heading, detail *widget.Label
	mark            *healthBadge
	action          *widget.Button
	enter           entrance
	expires         *time.Timer
	generation      uint64
}

func (n *resultNotice) hide() {
	n.generation++
	if n.expires != nil {
		n.expires.Stop()
		n.expires = nil
	}
	n.view.Hide()
	n.action.OnTapped = nil
}
func (u *desktopUI) resultLayer() fyne.CanvasObject {
	n := &resultNotice{heading: title(""), detail: caption(""), mark: newHealthBadge()}
	u.fx.notice = n
	n.heading.Truncation = fyne.TextTruncateEllipsis
	n.detail.Wrapping = fyne.TextWrapOff
	n.detail.Truncation = fyne.TextTruncateEllipsis
	closeButton := widget.NewButtonWithIcon("", theme.CancelIcon(), n.hide)
	closeButton.Importance = widget.LowImportance
	n.action = widget.NewButton(tr("Activity"), nil)
	n.action.Importance = widget.LowImportance
	n.view = surface(inset(container.NewBorder(nil, nil, container.NewCenter(n.mark.icon), container.NewHBox(n.action, closeButton), container.NewVBox(n.heading, n.detail)), 8, 12), surfaceColor, 13, true)
	n.view.Hide()
	return container.New(noticeLayout{}, n.enter.wrap(n.view))
}

type noticeLayout struct{}

func (noticeLayout) MinSize([]fyne.CanvasObject) fyne.Size { return fyne.Size{} }
func (noticeLayout) Layout(o []fyne.CanvasObject, s fyne.Size) {
	w := max(0, min(s.Width-24, 575))
	h := o[0].MinSize().Height
	o[0].Resize(fyne.NewSize(w, h))
	o[0].Move(fyne.NewPos(s.Width-w-12, max(0, s.Height-h-12)))
}
func (u *desktopUI) showResult(event activityResult, details string) {
	n := u.fx.notice
	if n == nil || u.windowHidden || u.privacy.locked || u.busy || u.wizard != nil || u.recoveryWizard != nil {
		return
	}
	n.hide()
	// Capture the completed restore's folder even if the user later changes plans.
	label := "Activity"
	action := func() { u.tabs.SelectIndex(activityView) }
	if event.Operation == "Restore" && event.Outcome == "Completed" && !u.restore.openResult.Hidden && u.restore.openResult.OnTapped != nil {
		label, action = "Open folder", u.restore.openResult.OnTapped
	}
	n.action.SetText(tr(label))
	generation := n.generation
	n.action.OnTapped = func() {
		if generation != n.generation || u.privacy.locked || u.windowHidden {
			return
		}
		n.hide()
		action()
	}
	heading := tr(event.Operation) + " · " + tr(event.Outcome)
	if details == "" {
		details = event.Plan
	} else if event.Plan != "" {
		heading += " · " + event.Plan
	}
	n.heading.SetText(heading)
	n.detail.SetText(details)
	n.view.Show()
	n.mark.set(u, "pending")
	switch event.Outcome {
	case "Completed":
		n.mark.set(u, "ok")
	case "Partial":
		n.mark.set(u, "partial")
	default:
		n.mark.set(u, "error")
	}
	n.enter.play(u)
	if event.Outcome == "Completed" {
		n.expires = time.AfterFunc(5*time.Second, func() {
			u.dispatch(func() {
				if generation == n.generation {
					n.hide()
				}
			})
		})
	}
}
func (u *desktopUI) resultSummary() string {
	elapsed := time.Since(u.fx.started).Round(time.Second)
	duration := elapsed.String()
	if elapsed < time.Second {
		duration = "< 1 s"
	}
	parts := []string{duration}
	if u.fx.completeFiles > 0 {
		parts = append(parts, countLabel(u.fx.completeFiles, "file"))
	}
	if u.fx.completeBytes > 0 {
		parts = append(parts, displayBytes(u.fx.completeBytes))
	}
	if u.fx.reusedBytes > 0 {
		parts = append(parts, tr("%s reused", displayBytes(u.fx.reusedBytes)))
	}
	return strings.Join(parts, " · ")
}
