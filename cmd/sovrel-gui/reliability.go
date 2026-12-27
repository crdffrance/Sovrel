package main

import (
	"context"
	"fmt"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
	"sovrel.local/sovrel/internal/app"
)

func (u *desktopUI) previewRepair(p app.Plan, st app.DesktopPlanState) {
	var count int
	u.actionForPlan("Repair preview", p.Name, st.DisplayName, func() (string, error) {
		result, err := u.service.runAt(context.Background(), p.Config, "verify", "--repair-preview")
		if err == nil {
			_, err = fmt.Sscanf(result, "repairable_objects=%d", &count)
		}
		return result, err
	}, func() {
		if count == 0 {
			dialog.ShowInformation(tr("Repair preview"), tr("No damaged objects found."), u.window)
			return
		}
		showConfirmation(tr("Repair from second copy"), tr("Objects to repair: %d. Sovrel will scan again, replace damaged data on the primary and verify it in full. The second copy stays read-only.", count), func(ok bool) {
			if ok {
				u.actionForPlan("Repair from second copy", p.Name, st.DisplayName, func() (string, error) {
					return u.service.runAt(context.Background(), p.Config, "verify", "--repair")
				}, nil)
			}
		}, u.window)
	})
}

func (u *desktopUI) recoveryChecks(plan app.Plan, i app.Insights) {
	repair := widget.NewCheck(tr("Repair automatically during scheduled verification"), nil)
	repair.SetChecked(i.AutoRepair)
	if i.Replica == "" {
		repair.Disable()
	}
	phrase := widget.NewCheck(tr("Check the recovery phrase during scheduled verification"), nil)
	phrase.SetChecked(i.CheckRecoveryPhrase)
	if !i.UsesPhrase {
		phrase.Disable()
	}
	content := container.NewVBox(phrase, caption(tr("Requires a phrase-based plan. Keep an offline copy.")), widget.NewSeparator(), repair,
		caption(tr("Requires a second copy. Repairs write to the primary and require a full verification. Network charges may apply.")))
	d := dialog.NewCustomConfirm(tr("Recovery checks"), tr("Save"), tr("Cancel"), container.NewVScroll(content), func(ok bool) {
		if ok {
			a, b := repair.Checked, phrase.Checked
			u.actionForPlan("Recovery checks", plan.Name, "", func() (string, error) { return "", app.SetRecoveryChecks(plan.Config, a, b) }, nil)
		}
	}, u.window)
	d.Resize(fyne.NewSize(min(620, u.window.Canvas().Size().Width-48), 340))
	d.Show()
}

func protectionCounts(rows []protectionRow, now time.Time) (ok, waiting, attention int) {
	for _, r := range rows {
		s := r.state
		switch {
		case r.err != nil || len(r.info.Alerts) > 0 || s.ChangeAlert != "" || s.AgentError != "" || s.BackupError != "" || s.VerifyError != "" || s.PruneError != "" || s.LegacyAgent || !informativeOmissions(s) && (s.LastPartial.After(s.LastComplete) && s.LastPartial.After(s.LastCompletedRun) || s.SkippedLockedFiles+s.SkippedSourceEntries > 0):
			attention++
		case s.PauseUntil.After(now) || s.BackupInterval == "off":
			waiting++
		case !s.AgentRunning || app.ProtectionOverdue(now, s.BackupInterval, s.ProtectionMaxAge, s.LastComplete, s.ProtectionSince):
			attention++
		case s.LastComplete.IsZero():
			waiting++
		default:
			ok++
		}
	}
	return
}

func protectionSummary(rows []protectionRow, now time.Time) fyne.CanvasObject {
	ready, waiting, attention := protectionCounts(rows, now)
	metric := func(key string, n int, color fyne.ThemeColorName) fyne.CanvasObject {
		if n == 0 {
			color = mutedTextColor
		}
		return card(container.NewVBox(accentLabel(headline(fmt.Sprint(n)), color), caption(tr(key))))
	}
	return container.NewGridWithColumns(3, metric("Up to date", ready, theme.ColorNamePrimary), metric("Paused or pending", waiting, mutedTextColor), metric("Needs attention", attention, theme.ColorNameError))
}

func dayImportance(d app.DaySummary) widget.Importance {
	switch {
	case d.Failed > 0 || d.Alerts > 0:
		return widget.DangerImportance
	case d.Partial > 0 && d.Partial != d.Informational:
		return widget.WarningImportance
	case d.Points > 0:
		return widget.HighImportance
	default:
		return widget.LowImportance
	}
}

func (u *desktopUI) showBackupCalendar(days []app.DaySummary, now time.Time) {
	body := protectionCalendar(days, now, 30)
	d := dialog.NewCustom(tr("Backup calendar"), tr("Done"), container.NewVScroll(body), u.window)
	size := u.window.Canvas().Size()
	d.Resize(fyne.NewSize(min(size.Width-48, 740), min(size.Height-62, body.MinSize().Height+120)))
	d.Show()
}

func protectionCalendar(days []app.DaySummary, now time.Time, n int) fyne.CanvasObject {
	first := now.AddDate(0, 0, 1-n)
	data := make(map[string]app.DaySummary, len(days))
	for _, d := range days {
		data[d.Date] = d
	}
	grid := container.NewGridWithColumns(7)
	detail := caption("")
	showDay := func(date time.Time) {
		d := data[date.Format(time.DateOnly)]
		detail.SetText(shortDate(date) + "    " + tr("Restore points") + " · " + fmt.Sprint(d.Points) + "    " + tr("Partial") + " · " + fmt.Sprint(d.Partial) + "    " + tr("Failures") + " · " + fmt.Sprint(d.Failed) + "    " + tr("Alerts") + " · " + fmt.Sprint(d.Alerts))
	}
	for _, day := range weekdayNames() {
		grid.Add(container.NewCenter(caption(day)))
	}
	for i := 0; i < (int(first.Weekday())+6)%7; i++ {
		grid.Add(caption(""))
	}
	var current *widget.Button
	selectDay := func(button *widget.Button, date time.Time) {
		if current != nil {
			current.SetIcon(nil)
		}
		current = button
		current.SetIcon(theme.ConfirmIcon())
		showDay(date)
	}
	for i := 0; i < n; i++ {
		date := first.AddDate(0, 0, i)
		label := date.Format("2")
		if date.Day() == 1 || i == 0 {
			label = date.Format("02/01")
		}
		button := widget.NewButton(label, nil)
		button.OnTapped = func() { selectDay(button, date) }
		if i == n-1 {
			selectDay(button, date)
		}
		button.Importance = dayImportance(data[date.Format(time.DateOnly)])
		grid.Add(button)
	}
	return container.NewVBox(grid, detail)
}
