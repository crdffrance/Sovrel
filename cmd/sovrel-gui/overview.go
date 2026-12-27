package main

import (
	"context"
	"errors"
	"fmt"
	"image/color"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
	"sovrel.local/sovrel/internal/app"
	"sovrel.local/sovrel/internal/vault"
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
		total.Informational += d.Informational
		total.Failed += d.Failed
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

type protectionRow struct {
	plan  app.Plan
	state app.DesktopPlanState
	info  app.Insights
	err   error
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
		go func() {
			plans, err := u.service.Plans()
			var rows []protectionRow
			for _, plan := range plans {
				st, e := app.ReadDesktopPlan(plan.Config)
				info, e2 := app.ReadInsights(plan.Config)
				rows = append(rows, protectionRow{plan, st, info, errors.Join(e, e2)})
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
				if len(rows) > 0 {
					list.Add(protectionSummary(rows, time.Now()))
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
					body.Add(widget.NewAccordion(widget.NewAccordionItem(tr("Backup calendar"), protectionCalendar(i.Days, time.Now(), n))))
					body.Add(accentLabel(caption(tr("Uploaded")), mutedTextColor))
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
					if total.Informational > 0 {
						body.Add(caption(tr("Including transient omissions only") + " · " + fmt.Sprint(total.Informational)))
					}
					if total.Logical > 0 {
						body.Add(caption(tr("Reused") + " · " + fmt.Sprintf("%.1f%%", 100*float64(total.Reused)/float64(total.Logical))))
					}
					body.Add(caption(tr("Uploaded") + " · " + displayBytes(total.Uploaded) + "    " + tr("Reused") + " · " + displayBytes(total.Reused) + "    " + tr("Compression savings") + " · " + displayBytes(total.Compressed)))
					if len(i.Tests) > 0 {
						test := i.Tests[0]
						body.Add(caption(tr("Last successful test") + " · " + tr(test.Kind) + " · " + test.Job + " · " + dateTime(test.At)))
					}
					if !i.PhraseTest.IsZero() {
						body.Add(caption(tr("Recovery phrase checked") + " · " + dateTime(i.PhraseTest)))
					}
					if !i.ReplicaTest.IsZero() {
						body.Add(caption(tr("Second copy tested") + " · " + dateTime(i.ReplicaTest)))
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
						widget.NewButton(tr("Recovery checks"), func() { box.Hide(); u.recoveryChecks(plan, i) }),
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
						body.Add(actionRow(widget.NewButton(tr("Repair from second copy"), func() { box.Hide(); u.previewRepair(plan, st) }), widget.NewButton(tr("Verify second copy"), func() {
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
	watched := widget.NewMultiLineEntry()
	watched.SetMinRowsVisible(2)
	watched.SetText(strings.Join(timing.WatchPaths, "\n"))
	addPath := func(p string) {
		if strings.ContainsAny(p, "\n\r") {
			return
		}
		if watched.Text != "" {
			p = watched.Text + "\n" + p
		}
		watched.SetText(p)
		changes.SetChecked(true)
	}
	choose := widget.NewButton(tr("Choose file…"), func() {
		dialog.ShowFileOpen(func(f fyne.URIReadCloser, err error) {
			if err != nil {
				u.message(tr("Choose file…"), err)
				return
			}
			if f != nil {
				defer f.Close()
				addPath(f.URI().Path())
			}
		}, u.window)
	})
	filter := widget.NewAccordion(widget.NewAccordionItem(tr("Watch selected files or folders"), container.NewVBox(caption(tr("One path per line. Leave empty to watch all sources. Each trigger backs up the whole plan.")), watched, actionRow(choose, widget.NewButton(tr("Choose folder…"), func() { u.chooseFolder(addPath) })))))

	adaptive := widget.NewCheck(tr("Reduce parallel work on battery or under load"), nil)
	adaptive.SetChecked(c.Adaptive)
	quiet := widget.NewCheck(tr("Quiet scheduled backups during limit hours"), nil)
	quiet.SetChecked(c.QuietBackup)
	rate := field(strconv.Itoa(c.RateMiB))
	pause := widget.NewSelect([]string{tr("Keep current setting"), tr("Resume now"), "1 h", "4 h", "24 h"}, nil)
	pause.SetSelectedIndex(0)
	form := widget.NewForm(formItem(tr("Pause scheduled tasks"), pause), formItem(tr("MiB/s · 0 = unlimited"), rate), formItem(tr("Limit hours (blank = all day)"), hours))
	content := container.NewVBox(form, quiet, adaptive, battery, reconnect, changes, filter, caption(tr("Change monitoring can request folder access. Scheduled scans continue even if monitoring is unavailable.")))
	d := dialog.NewCustomConfirm(tr("Automation"), tr("Save"), tr("Cancel"), container.NewVScroll(content), func(ok bool) {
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
		timing.WatchPaths = nil
		for _, p := range strings.Split(watched.Text, "\n") {
			if p != "" {
				timing.WatchPaths = append(timing.WatchPaths, p)
			}
		}
		c.RateMiB = n
		c.OnReconnect = reconnect.Checked
		c.WatchChanges = changes.Checked
		c.Adaptive = adaptive.Checked
		c.QuietBackup = quiet.Checked
		switch idx := pause.SelectedIndex(); idx {
		case 1:
			c.PauseUntil = time.Time{}
		case 2, 3, 4:
			c.PauseUntil = time.Now().Add(time.Duration([]int{1, 4, 24}[idx-2]) * time.Hour)
		}
		u.actionForPlan("Automation", plan.Name, "", func() (string, error) { return "", app.SaveAutomation(plan.Config, c, &timing) }, nil)
	}, u.window)
	size := u.window.Canvas().Size()
	d.Resize(fyne.NewSize(min(size.Width-48, 660), min(size.Height-62, 560)))
	d.Show()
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

// Keep translated labels separate from the method being tested. In particular,
// a replica drill must never fall back to the primary's local vault.
type restoreCheckForm struct {
	method      *localizedSelect
	phrase, kit *widget.Entry
	second      *widget.Check
	start       *widget.Button
	hint        *widget.Label
	content     fyne.CanvasObject
}

func (u *desktopUI) newRestoreCheckForm(hasReplica bool) *restoreCheckForm {
	f := &restoreCheckForm{
		method: newLocalizedSelect([]string{"Secret phrase", "Recovery kit", "Local vault"}, nil),
		phrase: password(), kit: field(""), hint: caption(""),
		start: widget.NewButton(tr("Start test"), nil),
	}
	f.start.Importance = widget.HighImportance
	f.phrase.SetPlaceHolder(tr("At least 24 characters"))
	f.kit.SetPlaceHolder(tr("Folder containing private.json and fingerprint.txt"))
	browse := widget.NewButton(tr("Choose folder…"), func() { u.chooseFolder(f.kit.SetText) })
	row := container.NewBorder(nil, nil, nil, browse, f.kit)
	f.second = widget.NewCheck(tr("Test from the second copy only"), func(enable bool) {
		if enable && f.method.selectedKey() == "Local vault" {
			f.method.SetSelected("Secret phrase")
		}
		limit := len(f.method.keys)
		if enable {
			limit--
		}
		options := make([]string, limit)
		for i, k := range f.method.keys[:limit] {
			options[i] = tr(k)
		}
		f.method.SetOptions(options)
		f.validate()
	})
	if !hasReplica {
		f.second.Hide()
	}
	f.method.setOnChanged(func(mode string) {
		if mode == "Secret phrase" {
			f.phrase.Show()
		} else {
			f.phrase.Hide()
			f.phrase.SetText("")
		}
		if mode == "Recovery kit" {
			row.Show()
		} else {
			row.Hide()
			f.kit.SetText("")
		}
		f.validate()
	})
	f.phrase.OnChanged = func(string) { f.validate() }
	f.kit.OnChanged = func(string) { f.validate() }
	f.method.SetSelected("Secret phrase")
	f.content = container.NewVBox(caption(tr("The latest complete backup of each source will be restored to temporary storage and removed. Allow enough free space. A partial or missing latest point fails the test.")), f.second, f.method.Select, f.phrase, row, f.hint)
	return f
}

func (f *restoreCheckForm) validate() bool {
	valid := false
	switch f.method.selectedKey() {
	case "Secret phrase":
		valid = vault.ValidatePassphrase([]byte(f.phrase.Text)) == nil
		f.hint.SetText(tr("Enter the original secret phrase. For older backups without phrase recovery, use the recovery kit instead."))
	case "Recovery kit":
		valid = filepath.IsAbs(f.kit.Text) && !strings.ContainsAny(f.kit.Text, "\x00\r\n")
		f.hint.SetText(tr("Choose the folder containing private.json and fingerprint.txt."))
	case "Local vault":
		valid = !f.second.Checked
		f.hint.SetText(tr("This tests recovery on this computer. To test recovery on another computer, use your phrase or kit."))
	}
	if valid {
		f.start.Enable()
	} else {
		f.start.Disable()
	}
	return valid
}

func (u *desktopUI) restoreTest(p app.Plan, st app.DesktopPlanState) {
	f := u.newRestoreCheckForm(st.HasReplica)
	if st.PreferRecoveryKit {
		f.method.SetSelected("Recovery kit")
	}
	d := dialog.NewCustomWithoutButtons(tr("Test my restore"), container.NewVScroll(f.content), u.window)
	d.SetOnClosed(func() { f.phrase.SetText(""); f.kit.SetText("") })
	f.start.OnTapped = func() {
		if !f.validate() || u.busy || u.privacy.locked {
			return
		}
		mode, fromCopy := f.method.selectedKey(), f.second.Checked
		var secret, folder string
		switch mode {
		case "Secret phrase":
			secret = f.phrase.Text
		case "Recovery kit":
			folder = f.kit.Text
		}
		d.Hide()
		u.actionForPlan("Test my restore", p.Name, st.DisplayName, func() (string, error) {
			if mode == "Local vault" {
				return u.service.runAt(context.Background(), p.Config, "verify", "--restore-drill")
			}
			ctx, finish := u.service.operationContext(context.Background())
			defer finish()
			return "", app.TestIndependentCopy(ctx, p.Config, secret, folder, fromCopy)
		}, nil)
	}
	d.SetButtons([]fyne.CanvasObject{widget.NewButton(tr("Cancel"), d.Hide), f.start})
	size := u.window.Canvas().Size()
	height := float32(350)
	if st.HasReplica {
		height += 40
	}
	d.Resize(fyne.NewSize(min(size.Width-44, 580), min(size.Height-50, height)))
	d.Show()
}
