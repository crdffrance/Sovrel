package main

import (
	"fmt"
	"image/color"
	"strings"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
	"sovrel.local/sovrel/internal/app"
)

type rateSample struct {
	second int64
	speed  float64
}
type rateHistory struct {
	samples [60]rateSample
	last    int64
}

func (h *rateHistory) push(t time.Time, rate float64) {
	sec := t.Unix()
	if sec < h.last {
		*h = rateHistory{}
	}
	h.last = sec
	h.samples[sec%60] = rateSample{sec, max(0, rate)}
}
func (h *rateHistory) window() (rates [60]float64, peak float64) {
	for i := range rates {
		sec := h.last - int64(59-i)
		if sec < 0 {
			continue
		}
		s := h.samples[sec%60]
		if s.second == sec {
			rates[i] = s.speed
			peak = max(peak, s.speed)
		}
	}
	return
}

type speedChart struct {
	history              rateHistory
	job                  string
	phase                app.OperationPhase
	rates                *fyne.Container
	details, legend      *widget.Label
	view                 *fyne.Container
	last, uploaded, read int64
	readSpeed            float64
	sampled              bool
	uploadAt             time.Time
	send                 float64
}
type ratesLayout struct{ h *rateHistory }

func (ratesLayout) MinSize([]fyne.CanvasObject) fyne.Size { return fyne.NewSize(120, 32) }
func (l ratesLayout) Layout(o []fyne.CanvasObject, s fyne.Size) {
	vals, maxRate := l.h.window()
	unit := s.Width / 60
	for i, obj := range o {
		height := float32(2)
		if maxRate > 0 {
			height += float32(vals[i]/maxRate) * (s.Height - 2)
		}
		obj.Move(fyne.NewPos(float32(i)*unit, s.Height-height))
		obj.Resize(fyne.NewSize(max(1, unit-2), height))
	}
}
func newSpeedChart() *speedChart {
	c := &speedChart{legend: caption(tr("Throughput · 60 s")), details: caption("")}
	c.legend.Wrapping = fyne.TextWrapOff
	c.rates = container.New(ratesLayout{&c.history})
	for range 60 {
		bar := canvas.NewRectangle(color.Transparent)
		bar.CornerRadius = 2
		c.rates.Add(bar)
	}
	c.view = container.NewVBox(c.rates, container.NewBorder(nil, nil, nil, accentLabel(c.legend, mutedTextColor), c.details))
	c.reset()
	return c
}
func (c *speedChart) reset() {
	c.job = ""
	c.phase = ""
	c.history = rateHistory{}
	c.uploadAt = time.Time{}
	c.send, c.readSpeed, c.read, c.sampled = 0, 0, 0, false
	c.last = 0
	c.uploaded = 0
	c.details.SetText("")
	c.view.Hide()
}
func (c *speedChart) plot(now time.Time, rate float64) {
	c.history.push(now, rate)
	vals, peak := c.history.window()
	if peak < 1 && c.view.Hidden {
		return
	}
	for i, speed := range vals {
		tone := theme.ColorNameSeparator
		if speed > 0 {
			tone = theme.ColorNamePrimary
		}
		ink := color.NRGBAModel.Convert(theme.Color(tone)).(color.NRGBA)
		if speed > 0 {
			ink.A = uint8(106 + i*149/59)
		}
		c.rates.Objects[i].(*canvas.Rectangle).FillColor = ink
	}
	c.rates.Refresh()
	c.view.Show()
}
func (c *speedChart) update(p app.OperationProgress, now time.Time, rate float64, manual bool) {
	if p.Phase != app.PhaseBackup && p.Phase != app.PhaseRestore {
		if c.phase != "" {
			c.reset()
		}
		return
	}
	done := p.Done
	if p.Phase == app.PhaseRestore {
		done = p.BytesDone
	}
	if c.phase != p.Phase || c.job != p.Job || done < c.last || p.Stats.UploadedBytes < c.uploaded {
		c.reset()
		c.phase, c.job = p.Phase, p.Job
		c.uploaded, c.uploadAt = p.Stats.UploadedBytes, now
		c.read = p.Stats.ReadBytes
	}
	c.last = done
	if d := now.Sub(c.uploadAt); d >= time.Second {
		c.sampled = true
		c.readSpeed = float64(max(0, p.Stats.ReadBytes-c.read)) / d.Seconds()
		c.read = p.Stats.ReadBytes
		c.send = float64(p.Stats.UploadedBytes-c.uploaded) / d.Seconds()
		c.uploaded, c.uploadAt = p.Stats.UploadedBytes, now
	}
	var info []string
	if p.Phase == app.PhaseBackup {
		if manual && c.sampled && p.Stats.ReadBytes > 0 {
			info = append(info, tr("%s/s read", displayBytes(int64(c.readSpeed))))
		}
		if c.sampled && p.Stats.UploadedBytes > 0 {
			info = append(info, tr("%s/s uploaded", displayBytes(int64(c.send))))
		}
		if p.Stats.SQLExportedBytes > 0 {
			info = append(info, tr("%s queued", displayBytes(p.Stats.SQLQueuedBytes())), tr("Compression saved %s", displayBytes(p.Stats.SavedBytes)))
		}
		if (manual || p.Stats.SQLExportedBytes > 0) && p.Stats.ReusedBytes > 0 {
			info = append(info, tr("%s reused", displayBytes(p.Stats.ReusedBytes)))
		}
	}
	if details := strings.Join(info, "   ·   "); details != c.details.Text {
		c.details.SetText(details)
	}
	if c.history.last != now.Unix() || c.view.Hidden {
		// A staged export can have queued data before its first transfer.
		if p.Stats.SQLExportedBytes > 0 && c.view.Hidden {
			c.view.Show()
		}
		c.plot(now, rate)
	}
}

func (u *desktopUI) refreshCountdown(now time.Time) {
	state := u.overview.DesktopPlanState
	text := ""
	if state.AgentRunning && state.BackupInterval != "off" && !state.NextBackup.IsZero() && state.ActiveTask != "backup" {
		d := state.NextBackup.Sub(now)
		if d > 0 {
			s := int(d.Seconds()) + 1
			text = tr("In %s", fmt.Sprintf("%02d:%02d:%02d", s/3600, s/60%60, s%60))
		} else if u.nextBackup.Text != nextBackupText(state, now) {
			u.nextBackup.SetText(nextBackupText(state, now))
		}
	}
	if u.fx.countdown.Text != text {
		u.fx.countdown.SetText(text)
	}
}
