package main

import (
	"context"
	"errors"
	"fmt"
	"image/color"
	"io"
	"os"
	"strconv"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
	"sovrel.local/sovrel/internal/app"
)

func (u *desktopUI) panel(name string, body fyne.CanvasObject) *dialog.CustomDialog {
	box := dialog.NewCustom(tr(name), tr("Done"), body, u.window)
	size := u.window.Canvas().Size()
	box.Resize(fyne.NewSize(min(size.Width-48, 810), min(size.Height-62, 610)))
	box.Show()
	return box
}
func rollup(days []app.DaySummary, now time.Time, n int) (app.DaySummary, []int64) {
	var total app.DaySummary
	bars := make([]int64, n)
	byDate := map[string]app.DaySummary{}
	for _, d := range days {
		byDate[d.Date] = d
	}
	for i := range bars {
		d := byDate[now.AddDate(0, 0, i+1-n).Format(time.DateOnly)]
		bars[i] = d.Uploaded
		total.Points += d.Points
		total.Files += d.Files
		total.Alerts += d.Alerts
		total.Logical += d.Logical
		total.Verified += d.Verified
		total.UploadTime += d.UploadTime
		total.Partial += d.Partial
		total.Uploaded += d.Uploaded
		total.Compressed += d.Compressed
		total.Reused += d.Reused
	}
	return total, bars
}
func volumeGraph(bars []int64) fyne.CanvasObject {
	var peak int64 = 1
	for _, b := range bars {
		peak = max(peak, b)
	}
	fg, bg := theme.Color(theme.ColorNamePrimary), theme.Color(theme.ColorNameInputBackground)
	graph := canvas.NewRasterWithPixels(func(x, y, w, h int) color.Color {
		if w <= 0 || h <= 0 || len(bars) == 0 {
			return bg
		}
		idx := min(len(bars)-1, x*len(bars)/w)
		if x*len(bars)%w < w/8 || float64(h-y) > float64(h)*float64(bars[idx])/float64(peak) {
			return bg
		}
		return fg
	})
	graph.SetMinSize(fyne.NewSize(220, 56))
	return graph
}

func (u *desktopUI) showOverview() {
	list := container.NewVBox()
	period := widget.NewSelect([]string{"7", "30", "90"}, nil)
	period.SetSelected("30")
	box := u.panel("Overview", container.NewBorder(container.NewBorder(nil, nil, title(tr("Protection history")), widget.NewForm(formItem(tr("Days"), period))), nil, nil, nil, container.NewVScroll(list)))
	var request int
	load := func(value string) {
		request++
		id := request
		n, _ := strconv.Atoi(value)
		list.RemoveAll()
		list.Add(caption(tr("Loading…")))
		type row struct {
			plan  app.Plan
			state app.DesktopPlanState
			info  app.Insights
			err   error
		}
		go func() {
			plans, err := u.service.Plans()
			var rows []row
			for _, plan := range plans {
				st, e := app.ReadDesktopPlan(plan.Config)
				info, e2 := app.ReadInsights(plan.Config)
				rows = append(rows, row{plan, st, info, errors.Join(e, e2)})
			}
			u.dispatch(func() {
				if request != id {
					return
				}
				list.RemoveAll()
				if err != nil {
					list.Add(caption(err.Error()))
					return
				}
				if len(rows) == 0 {
					list.Add(caption(tr("Create a plan and add a source to back up.")))
				}
				for _, r := range rows {
					plan, st, i := r.plan, r.state, r.info
					body := container.NewVBox(title(displayPlan(plan.Name, st.DisplayName)))
					list.Add(card(body))
					if r.err != nil {
						body.Add(caption(app.DesktopErrorMessage(plan.Config, r.err)))
						continue
					}
					total, bars := rollup(i.Days, time.Now(), n)
					body.Add(caption(tr("Next backup") + " · " + nextBackupText(st, time.Now())))
					if problem := agentProblemText(st); problem != "" {
						body.Add(accentLabel(caption(tr(problem)), theme.ColorNameError))
					}
					body.Add(volumeGraph(bars))
					if total.Logical > 0 {
						body.Add(caption(tr("Data processed") + " · " + displayBytes(total.Logical) + "    " + tr("Files") + " · " + fmt.Sprint(total.Files) + "    " + tr("Verified") + " · " + displayBytes(total.Verified)))
					}
					if total.UploadTime > 0 {
						body.Add(caption(tr("Average upload speed") + " · " + displayBytes(int64(float64(total.Uploaded)/total.UploadTime.Seconds())) + "/s"))
					}
					if len(i.Pinned) > 0 {
						body.Add(caption(tr("Pinned restore points") + " · " + fmt.Sprint(len(i.Pinned))))
					}
					if i.CleanupPaused {
						body.Add(accentLabel(caption(tr("Emergency hold active")), theme.ColorNameError))
					}
					body.Add(caption(tr("Restore points") + " · " + fmt.Sprint(total.Points) + "   /   " + tr("Partial") + " · " + fmt.Sprint(total.Partial)))
					body.Add(caption(tr("Uploaded") + " · " + displayBytes(total.Uploaded) + "    " + tr("Reused") + " · " + displayBytes(total.Reused) + "    " + tr("Compression savings") + " · " + displayBytes(total.Compressed)))
					if len(i.Tests) > 0 {
						test := i.Tests[0]
						body.Add(caption(tr("Last successful test") + " · " + tr(test.Kind) + " · " + test.Job + " · " + dateTime(test.At)))
					}
					if !i.Independent.IsZero() {
						body.Add(caption(tr("Recovery without local vault") + " · " + dateTime(i.Independent)))
					}
					for snapshot, warning := range i.Alerts {
						body.Add(accentLabel(caption(warning+" · "+snapshot), theme.ColorNameError))
						body.Add(widget.NewButton(tr("Review changes"), func() {
							newConfirmation(tr("Resume cleanup?"), tr("Only confirm if you recognize these changes. The previous complete point without an alert will be pinned if available. Verify it before relying on it.")+"\n"+warning+"\n"+snapshot, func(ok bool) {
								if ok {
									box.Hide()
									u.actionForPlan("Review changes", plan.Name, st.DisplayName, func() (string, error) {
										return u.service.runAt(context.Background(), plan.Config, "retention", "acknowledge", snapshot)
									}, nil)
								}
							}, u.window).Show()
						}))
					}
					if i.Replica != "" {
						text := tr("Second copy") + " · " + i.Replica
						if i.LockDays > 0 {
							text += fmt.Sprintf(" · Object Lock %s · %d d", i.LockMode, i.LockDays)
						}
						body.Add(caption(text))
					}
					actions := []fyne.CanvasObject{
						widget.NewButton(tr("Automation"), func() { box.Hide(); u.automation(plan, i.Controls, i.Timing) }),
						widget.NewButton(tr("Diagnostics"), func() { box.Hide(); u.diagnose(plan, st) }),
						widget.NewButton(tr("Schedule template"), func() { box.Hide(); u.editTemplate(plan) }),
						widget.NewButton(tr("External alerts"), func() { box.Hide(); u.editAlerts(plan) }),
						widget.NewButton(tr("Test my restore"), func() { box.Hide(); u.restoreTest(plan, st) }),
					}
					label, action := tr("Pause cleanup"), "pause"
					if i.CleanupPaused {
						label, action = tr("Resume cleanup"), "resume"
					}
					actions = append(actions, widget.NewButton(label, func() {
						newConfirmation(label, tr("This affects future cleanup for this plan. Backups and verification continue. Existing alerts and pins stay in effect."), func(ok bool) {
							if ok {
								box.Hide()
								u.actionForPlan("Automation", plan.Name, st.DisplayName, func() (string, error) { return u.service.runAt(context.Background(), plan.Config, "retention", action) }, nil)
							}
						}, u.window).Show()
					}))
					if st.BackupInterval != "off" && !st.AgentRunning && !u.busy {
						actions = append(actions, widget.NewButton(tr("Start background agent"), func() { box.Hide(); u.startScheduleAgent(plan.Config) }))
					}
					body.Add(actionRow(actions...))
					if i.Replica == "" {
						body.Add(actionRow(widget.NewButton(tr("Add a second copy"), func() { box.Hide(); u.addReplica(plan) })))
					} else {
						body.Add(actionRow(widget.NewButton(tr("Verify second copy"), func() {
							box.Hide()
							u.actionForPlan("Verify second copy", plan.Name, st.DisplayName, func() (string, error) { return u.service.runAt(context.Background(), plan.Config, "replica", "verify") }, nil)
						}), widget.NewButton(tr("Restore from second copy"), func() { box.Hide(); u.restore.openReplica(plan.Config) })))
					}
				}
			})
		}()
	}
	period.OnChanged = load
	load(period.Selected)
	box.SetOnClosed(func() { request++ })
}
func (u *desktopUI) automation(plan app.Plan, c app.PlanControls, timing app.TimingControls) {
	battery := widget.NewCheck(tr("Pause scheduled tasks on battery"), nil)
	battery.SetChecked(timing.PauseOnBattery)
	hours := field(timing.RateHours)
	hours.SetPlaceHolder("08:00-18:00")
	reconnect := widget.NewCheck(tr("Back up when the local destination returns"), nil)
	reconnect.SetChecked(c.OnReconnect)
	changes := widget.NewCheck(tr("Watch folders between scheduled scans"), nil)
	changes.SetChecked(c.WatchChanges)
	adaptive := widget.NewCheck(tr("Reduce parallel work on battery or under load"), nil)
	adaptive.SetChecked(c.Adaptive)
	rate := field(strconv.Itoa(c.RateMiB))
	pause := widget.NewSelect([]string{tr("Keep current setting"), tr("Resume now"), "1 h", "4 h", "24 h"}, nil)
	pause.SetSelectedIndex(0)
	form := widget.NewForm(formItem(tr("Pause scheduled tasks"), pause), formItem(tr("MiB/s · 0 = unlimited"), rate), formItem(tr("Limit hours (blank = all day)"), hours))
	content := container.NewVBox(form, adaptive, battery, reconnect, changes, caption(tr("Change monitoring can request folder access. Scheduled scans continue even if monitoring is unavailable.")))
	dialog.NewCustomConfirm(tr("Automation"), tr("Save"), tr("Cancel"), content, func(ok bool) {
		if !ok {
			return
		}
		n, e := strconv.Atoi(rate.Text)
		if e != nil || n < 0 || n > 10000 {
			u.message("Automation", errors.New(tr("Enter a number from 0 to 10000.")))
			return
		}
		timing.PauseOnBattery = battery.Checked
		timing.RateHours = hours.Text
		c.RateMiB = n
		c.OnReconnect = reconnect.Checked
		c.WatchChanges = changes.Checked
		c.Adaptive = adaptive.Checked
		switch idx := pause.SelectedIndex(); idx {
		case 1:
			c.PauseUntil = time.Time{}
		case 2, 3, 4:
			c.PauseUntil = time.Now().Add(time.Duration([]int{1, 4, 24}[idx-2]) * time.Hour)
		}
		u.actionForPlan("Automation", plan.Name, "", func() (string, error) { return "", app.SaveAutomation(plan.Config, c, &timing) }, nil)
	}, u.window).Show()
}
func (u *desktopUI) diagnose(p app.Plan, st app.DesktopPlanState) {
	u.actionForPlan("Diagnostics", p.Name, st.DisplayName, func() (string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()
		var problems []error
		for _, source := range st.Sources {
			st, e := os.Stat(source.Path)
			if e != nil {
				problems = append(problems, e)
				continue
			}
			if !st.IsDir() {
				problems = append(problems, fmt.Errorf("%s: expected a source directory", source.Path))
				continue
			}
			f, e := os.Open(source.Path)
			if e == nil {
				_, e = f.Readdirnames(1)
				f.Close()
				if errors.Is(e, io.EOF) {
					e = nil
				}
			}
			if e != nil {
				problems = append(problems, fmt.Errorf("%s: %w", source.Path, e))
			}
		}
		if e := app.TestDesktopPlanDestination(ctx, p.Config); e != nil {
			problems = append(problems, e)
		}
		return "", errors.Join(problems...)
	}, nil)
}
func (u *desktopUI) restoreTest(p app.Plan, st app.DesktopPlanState) {
	phrase := widget.NewPasswordEntry()
	kit := field("")
	browse := widget.NewButton(tr("Choose folder…"), func() { u.chooseFolder(kit.SetText) })
	method := widget.NewSelect([]string{tr("Secret phrase"), tr("Recovery kit"), tr("Local vault")}, nil)
	row := container.NewBorder(nil, nil, nil, browse, kit)
	method.OnChanged = func(string) {
		phrase.Hide()
		row.Hide()
		switch method.SelectedIndex() {
		case 0:
			phrase.Show()
		case 1:
			row.Show()
		}
	}
	method.SetSelectedIndex(0)
	content := container.NewVBox(caption(tr("The latest complete backup of each source will be restored to temporary storage and removed. Allow enough free space. A partial or missing latest point fails the test.")), method, phrase, row)
	d := dialog.NewCustomConfirm(tr("Test my restore"), tr("Start test"), tr("Cancel"), content, func(ok bool) {
		secret, folder := phrase.Text, kit.Text
		phrase.SetText("")
		if !ok {
			return
		}
		mode := method.SelectedIndex()
		if mode != 0 {
			secret = ""
		}
		if mode != 1 {
			folder = ""
		}
		u.actionForPlan("Test my restore", p.Name, st.DisplayName, func() (string, error) {
			if mode == 2 {
				return u.service.runAt(context.Background(), p.Config, "verify", "--restore-drill")
			}
			ctx, finish := u.service.operationContext(context.Background())
			defer finish()
			return "", app.TestIndependentRestore(ctx, p.Config, secret, folder)
		}, nil)
	}, u.window)
	d.Resize(fyne.NewSize(540, 320))
	d.Show()
}
