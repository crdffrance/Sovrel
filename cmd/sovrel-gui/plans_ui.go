package main

import (
	"context"
	"errors"
	"fmt"
	"image/color"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
	"sovrel.local/sovrel/internal/app"
)

const (
	quickVerification    = "Quick verification"
	fullVerification     = "Full verification"
	skipLockedFilesLabel = "Continue when a file or folder stays locked"
)

type planRow struct {
	widget.BaseWidget
	content fyne.CanvasObject
	onMenu  func(fyne.Position)
}

func (r *planRow) CreateRenderer() fyne.WidgetRenderer {
	return widget.NewSimpleRenderer(r.content)
}

func (r *planRow) TappedSecondary(event *fyne.PointEvent) {
	r.onMenu(event.AbsolutePosition)
}

type planRowButton struct {
	widget.Button
	onMenu func(fyne.Position)
}

func (b *planRowButton) TappedSecondary(event *fyne.PointEvent) {
	b.onMenu(event.AbsolutePosition)
}

func (u *desktopUI) plansPage() fyne.CanvasObject {
	u.planRows = container.NewVBox()
	u.newPlanButton = widget.NewButtonWithIcon("New plan", theme.ContentAddIcon(), u.startNewPlan)
	u.offlineButton = widget.NewButtonWithIcon("Restore from an existing backup", theme.FolderOpenIcon(), u.startOfflineRecovery)
	u.offlineButton.Importance = widget.LowImportance
	sidebar := container.NewBorder(container.NewVBox(title("Backup plans"), u.newPlanButton), nil, nil, nil, container.NewVScroll(u.planRows))

	u.planTitle, u.destination, u.sourceCount = headline("Backup plans"), readout(), caption("")
	u.sourceCount.Wrapping = fyne.TextWrapOff
	u.lastBackup, u.nextBackup, u.integrity = readout(), readout(), readout()
	for _, value := range []*widget.Label{u.lastBackup, u.nextBackup, u.integrity} {
		value.TextStyle.Bold = true
		value.SizeName = theme.SizeNameSubHeadingText
	}
	u.protectionDetail = readout()
	u.backupButton = widget.NewButtonWithIcon("Back up now", theme.MediaPlayIcon(), u.backupNow)
	u.backupButton.Importance = widget.HighImportance
	u.restorePlanButton = widget.NewButtonWithIcon("Restore files", theme.HistoryIcon(), func() { u.tabs.SelectIndex(restoreView) })
	u.editPlanButton = widget.NewButtonWithIcon("Edit plan", theme.SettingsIcon(), u.showPlanEditor)
	u.quickVerifyButton = widget.NewButton(quickVerification, func() { u.verifyPlan(false) })
	u.fullVerifyButton = widget.NewButton(fullVerification, func() { u.verifyPlan(true) })
	u.fixPlanButton = widget.NewButton("", nil)
	u.fixPlanButton.Hide()
	u.scheduledPhase, u.scheduledSpeed = readout(), readout()
	u.scheduledProgress = widget.NewProgressBar()
	u.scheduledProgress.TextFormatter = func() string { return "" }
	u.scheduledWaiting = widget.NewProgressBarInfinite()
	u.scheduledWaiting.Hide()
	u.scheduledPanel = card(container.NewVBox(iconTitle(theme.MediaPlayIcon(), "Scheduled backup in progress"), u.scheduledPhase, u.scheduledSpeed,
		progressTrack(u.scheduledProgress, u.scheduledWaiting)))
	u.scheduledPanel.Hide()
	verificationHelp := accentLabel(caption("Quick checks metadata and data due today. Full verifies all stored backup data."), mutedTextColor)
	metadata := container.NewBorder(nil, nil, widget.NewIcon(theme.StorageIcon()),
		container.NewHBox(widget.NewIcon(theme.FolderIcon()), u.sourceCount), u.destination)
	hero := container.NewThemeOverride(surface(inset(container.NewVBox(
		u.planTitle, metadata,
		inset(container.NewHBox(u.backupButton, u.restorePlanButton, u.editPlanButton), 4, 0),
	), 15, 19), heroSurfaceColor, 16, false), heroTheme{})
	backupDates := container.NewGridWithColumns(2,
		card(container.NewVBox(iconTitle(theme.HistoryIcon(), "Last successful backup"), u.lastBackup)),
		card(container.NewVBox(iconTitle(theme.CalendarIcon(), "Next backup"), u.nextBackup)),
	)
	u.planSummary = container.NewVBox(
		hero,
		u.scheduledPanel,
		backupDates,
		card(container.NewVBox(iconTitle(theme.ConfirmIcon(), "Integrity"), u.integrity,
			container.NewHBox(u.quickVerifyButton, u.fullVerifyButton, u.fixPlanButton), verificationHelp, u.protectionDetail)),
	)
	u.planSummary.Hide()
	u.firstPlanButton = widget.NewButtonWithIcon("Create a backup plan", theme.ContentAddIcon(), u.startNewPlan)
	u.firstPlanButton.Importance = widget.HighImportance
	u.firstPlan = card(container.NewVBox(
		headline("Back up your folders"),
		accentLabel(caption("Choose the folders to protect and where to store their backups."), mutedTextColor),
		container.NewHBox(u.firstPlanButton),
	))
	u.offline = container.NewHBox(u.offlineButton)
	content := container.NewVScroll(inset(container.NewVBox(u.firstPlan, u.planSummary, u.offline), 2, 4))
	width := canvas.NewRectangle(color.Transparent)
	width.SetMinSize(fyne.NewSize(225, 0))
	rail := card(container.NewStack(width, sidebar))
	return inset(container.NewBorder(nil, nil, rail, nil, content), 5, 4)
}

func (u *desktopUI) renderPlans(plans []app.PlanInfo) {
	u.planRows.Objects = nil
	for _, plan := range plans {
		state := "Automatic backups off"
		switch {
		case plan.NeedsSetup:
			state = "Setup required"
		case plan.Name == u.overview.Plan && u.overview.ActiveTask == "backup":
			state = "Backing up"
		case plan.LastError != "":
			state = "Needs attention"
		case plan.Running && plan.Schedule != "" && plan.Schedule != "off" && plan.NextBackup.IsZero():
			state = "Waiting for schedule"
		case plan.Running && plan.Schedule != "" && plan.Schedule != "off":
			state = "Next " + dateTime(plan.NextBackup)
		case plan.Schedule != "" && plan.Schedule != "off":
			state = "Agent not running"
		}
		showMenu := func(position fyne.Position) { u.showPlanMenu(plan, position) }
		label := &planRowButton{
			Button: widget.Button{Text: displayPlan(plan.Name, plan.DisplayName), OnTapped: func() { u.selectPlan(plan.Name) }},
			onMenu: showMenu,
		}
		label.ExtendBaseWidget(label)
		label.Alignment = widget.ButtonAlignLeading
		label.Importance = widget.LowImportance
		label.SetIcon(theme.FolderIcon())
		fill := surfaceColor
		if plan.Name == u.overview.Plan {
			fill = selectedSurfaceColor
			label.SetIcon(theme.ConfirmIcon())
		}
		if u.busy {
			label.Disable()
		}
		detail := caption(state)
		detail.Wrapping = fyne.TextWrapOff
		detail.Truncation = fyne.TextTruncateEllipsis
		location := caption(plan.DestinationLabel)
		location.Wrapping = fyne.TextWrapOff
		location.Truncation = fyne.TextTruncateEllipsis
		locationStyle := accentLabel(location, mutedTextColor)
		if plan.DestinationLabel == "" {
			locationStyle.Hide()
		}
		row := &planRow{
			content: surface(container.NewVBox(label, inset(container.NewVBox(locationStyle, accentLabel(detail, mutedTextColor)), 0, 7)), fill, 10, true),
			onMenu:  showMenu,
		}
		row.ExtendBaseWidget(row)
		u.planRows.Add(row)
	}
	u.planRows.Refresh()
}

func (u *desktopUI) showPlanMenu(plan app.PlanInfo, position fyne.Position) {
	if u.busy || u.wizard != nil {
		return
	}
	remove := fyne.NewMenuItem("Remove plan…", func() { u.confirmRemovePlan(plan) })
	remove.Icon = theme.DeleteIcon()
	widget.ShowPopUpMenuAtPosition(fyne.NewMenu("", remove), u.window.Canvas(), position)
}

func (u *desktopUI) confirmRemovePlan(plan app.PlanInfo) {
	name := displayPlan(plan.Name, plan.DisplayName)
	message := fmt.Sprintf("Remove %q from Sovrel and stop future scheduled runs? Existing backups and the recovery kit stay available.", name)
	confirm := dialog.NewConfirm("Remove backup plan?", message, func(yes bool) {
		if !yes {
			return
		}
		u.actionForPlan("Remove plan", plan.Name, plan.DisplayName, func() (string, error) {
			return u.service.RemovePlan(plan.Name)
		}, func() {
			u.lastPlans = slices.DeleteFunc(u.lastPlans, func(current app.PlanInfo) bool { return current.Name == plan.Name })
			delete(u.latest, u.operationConfig)
			delete(u.latestObserved, u.operationConfig)
			if u.overview.Plan == plan.Name {
				u.healthKnown, u.healthError = false, ""
				u.restore.resetPlan()
				u.overview = Overview{Plan: u.service.selectedPlan(), NeedsSetup: true}
			}
		})
	}, u.window)
	confirm.SetConfirmText("Remove plan")
	confirm.SetDismissText("Cancel")
	confirm.SetConfirmImportance(widget.DangerImportance)
	confirm.Show()
}

func (u *desktopUI) renderOverview(data Overview) {
	u.overview = data
	u.renderPlans(u.lastPlans)
	ready := data.Config != "" && !data.NeedsSetup
	u.renderScheduledBackup(data.DesktopPlanState)
	if data.Pending {
		u.firstPlanButton.SetText("Finish setting up this plan")
	} else if data.NeedsRecovery {
		u.firstPlanButton.SetText("Reconnect existing plan")
	} else {
		u.firstPlanButton.SetText("Create a backup plan")
	}
	if !ready {
		u.planSummary.Hide()
		u.firstPlan.Show()
		u.quickVerifyButton.Disable()
		u.fullVerifyButton.Disable()
		return
	}
	u.firstPlan.Hide()
	u.planSummary.Show()
	u.planTitle.SetText(displayPlan(data.Plan, data.DisplayName))
	u.destination.SetText(data.DestinationLabel)
	var sources []string
	if len(data.Sources) > 0 {
		sources = append(sources, countLabel(int64(len(data.Sources)), "folder"))
	}
	if len(data.Databases) > 0 {
		sources = append(sources, countLabel(int64(len(data.Databases)), "database"))
	}
	sourceCount := strings.Join(sources, " · ")
	if sourceCount == "" {
		sourceCount = "No sources configured"
	}
	if u.sourceCount.Text != sourceCount {
		u.sourceCount.SetText(sourceCount)
		u.planSummary.Refresh()
	}
	if u.busy || data.ActiveTask == "backup" || len(sources) == 0 {
		u.backupButton.Disable()
	} else {
		u.backupButton.Enable()
	}
	if u.busy {
		u.editPlanButton.Disable()
		u.fullVerifyButton.Disable()
	} else {
		u.editPlanButton.Enable()
		u.fullVerifyButton.Enable()
	}
	if u.busy || u.healthKnown && u.health.Failed {
		u.quickVerifyButton.Disable()
	} else {
		u.quickVerifyButton.Enable()
	}

	latest := data.LastSuccess
	skipped := data.SkippedLockedFiles + data.SkippedSourceEntries
	if snapshot := u.latest[data.Config]; snapshot.Created.After(latest) {
		latest = snapshot.Created
		skipped = snapshot.OmittedEntries()
	}
	switch {
	case !latest.IsZero() && skipped > 0:
		u.lastBackup.SetText(dateTime(latest) + " · Partial")
	case !latest.IsZero():
		u.lastBackup.SetText(dateTime(latest))
	case u.latestObserved[data.Config]:
		u.lastBackup.SetText("No restore point yet")
	default:
		u.lastBackup.SetText("Checking backup history…")
	}
	if data.BackupInterval == "off" {
		u.nextBackup.SetText("Automatic backups are paused for this plan")
	} else if data.AgentRunning && !data.NextBackup.IsZero() {
		u.nextBackup.SetText(dateTime(data.NextBackup))
	} else if data.AgentRunning {
		u.nextBackup.SetText("Waiting for the next scheduled run")
	} else {
		u.nextBackup.SetText("Background agent is off")
	}
	if data.ActiveTask == "backup" {
		u.nextBackup.SetText("Rescheduled after the current backup")
	} else if data.ActiveTask != "" {
		u.nextBackup.SetText("Background agent is running " + data.ActiveTask)
	}
	u.fixPlanButton.Hide()
	u.protectionDetail.SetText("")
	switch {
	case u.healthError != "":
		u.integrity.SetText("Destination unavailable")
		u.protectionDetail.SetText(u.healthError)
		u.fixPlanButton.SetText("Retry connection")
		u.fixPlanButton.OnTapped = u.refresh
		u.fixPlanButton.Show()
	case u.healthKnown && u.health.Failed:
		u.integrity.SetText("Integrity problem recorded")
		u.protectionDetail.SetText("Run a full verification to check the repository.")
	case u.healthKnown && u.health.Overdue:
		u.integrity.SetText("Verification overdue")
	case u.healthKnown && !u.health.LastComplete.IsZero():
		u.integrity.SetText("Verified " + dateTime(u.health.LastComplete))
	case u.healthKnown:
		u.integrity.SetText("Not yet fully verified")
	default:
		u.integrity.SetText("Checking destination…")
	}
	if problem := strings.Join(nonEmpty(data.Error, data.BackupError, data.VerifyError, data.PruneError), "\n"); problem != "" {
		u.protectionDetail.SetText(problem)
		if u.fixPlanButton.Hidden {
			u.fixPlanButton.SetText("See activity")
			u.fixPlanButton.OnTapped = func() { u.tabs.SelectIndex(activityView) }
			u.fixPlanButton.Show()
		}
	}
	if u.protectionDetail.Text == "" {
		u.protectionDetail.Hide()
	} else {
		u.protectionDetail.Show()
	}
}

func (u *desktopUI) renderScheduledBackup(state app.DesktopPlanState) {
	if state.ActiveTask != "backup" || !state.AgentRunning {
		if !u.scheduledPanel.Hidden {
			u.scheduledWaiting.Hide()
			u.scheduledPanel.Hide()
			u.planSummary.Refresh()
		}
		return
	}
	text, fraction, known := "Waiting for the agent to report progress…", 0.0, false
	speed := ""
	if sample := state.BackupProgress; sample != nil {
		progress := sample.Operation()
		text, fraction, known = progressPresentation(progress)
		speed = transferSummary(progress, sample.Speed.At(time.Now()))
	}
	if text != u.scheduledPhase.Text {
		u.scheduledPhase.SetText(text)
	}
	if speed != u.scheduledSpeed.Text {
		u.scheduledSpeed.SetText(speed)
	}
	hasSpeed := speed != ""
	wasDeterminate := !u.scheduledProgress.Hidden
	wasSpeedVisible := !u.scheduledSpeed.Hidden
	visibilityChanged := u.scheduledPanel.Hidden || wasDeterminate != known || wasSpeedVisible != hasSpeed
	if hasSpeed {
		u.scheduledSpeed.Show()
	} else {
		u.scheduledSpeed.Hide()
	}
	setProgressBar(u.scheduledProgress, u.scheduledWaiting, fraction, known)
	u.scheduledPanel.Show()
	if visibilityChanged {
		u.planSummary.Refresh()
	}
}

func (u *desktopUI) verifyPlan(full bool) {
	label := quickVerification
	if full {
		label = fullVerification
	}
	u.action(label, func() (string, error) { return u.service.Verify(full) })
}

func nonEmpty(values ...string) []string {
	var result []string
	for _, value := range values {
		if value != "" {
			result = append(result, value)
		}
	}
	return result
}

func (u *desktopUI) showPlanEditor() {
	if u.busy || u.overview.NeedsSetup || u.overview.Config == "" {
		return
	}
	data := u.overview
	var editor *dialog.CustomDialog
	closeEditor := func() { editor.Hide() }
	sources := container.NewVScroll(u.editSources(data, closeEditor))
	schedule := container.NewVScroll(u.editSchedule(data, closeEditor))
	tools := container.NewVScroll(u.planTools(data, closeEditor))
	tabs := container.NewAppTabs(container.NewTabItem("Sources", sources), container.NewTabItem("Schedule", schedule), container.NewTabItem("Maintenance", tools))
	editor = dialog.NewCustom("Edit "+displayPlan(data.Plan, data.DisplayName), "Done", tabs, u.window)
	size := u.window.Canvas().Size()
	editor.Resize(fyne.NewSize(min(size.Width-44, 680), min(size.Height-50, 600)))
	editor.Show()
}

func (u *desktopUI) editPlanFolders(data Overview) fyne.CanvasObject {
	rows := container.NewVBox()
	message := readout()
	message.Hide()
	add := widget.NewButtonWithIcon("Add folder…", theme.ContentAddIcon(), nil)
	var render func([]app.DesktopSource)
	change := func(label string, save func() (string, error)) {
		if u.busy || u.wizard != nil || u.recoveryWizard != nil {
			return
		}
		add.Disable()
		message.SetText("Saving folder changes…")
		message.Show()
		var sources []app.DesktopSource
		u.actionForPlan(label, data.Plan, data.DisplayName, func() (string, error) {
			result, err := save()
			if err == nil {
				state, readErr := app.ReadDesktopPlan(data.Config)
				sources = state.Sources
				if readErr != nil {
					err = fmt.Errorf("folder change saved. Could not reload the plan (%w)", readErr)
				}
			}
			if err != nil {
				detail := app.DesktopErrorMessage(data.Config, err)
				u.dispatch(func() {
					message.SetText(detail)
					add.Enable()
				})
			}
			return result, err
		}, func() {
			render(sources)
			message.Hide()
			add.Enable()
		})
	}
	render = func(sources []app.DesktopSource) {
		items := make([]fyne.CanvasObject, 0, max(1, len(sources)))
		for _, source := range sources {
			caption := readout()
			caption.SetText(source.Path)
			remove := widget.NewButtonWithIcon("Remove", theme.DeleteIcon(), func() {
				if u.busy {
					return
				}
				confirm := dialog.NewConfirm("Stop backing up this folder?", "Its existing restore points stay available.", func(yes bool) {
					if yes {
						change("Remove folder", func() (string, error) { return u.service.removeDirectoryAt(data.Config, source.Path) })
					}
				}, u.window)
				confirm.SetConfirmText("Remove folder")
				confirm.SetDismissText("Cancel")
				confirm.Show()
			})
			items = append(items, container.NewBorder(nil, nil, nil, remove, caption))
		}
		if len(sources) == 0 {
			items = append(items, widget.NewLabel("No folders added"))
		}
		rows.Objects = items
		rows.Refresh()
	}
	add.OnTapped = func() {
		u.chooseFolder(func(path string) {
			change("Add folder", func() (string, error) { return u.service.addDirectoryAt(data.Config, path) })
		})
	}
	render(data.Sources)
	return container.NewVBox(container.NewHBox(add), message, rows)
}

func (u *desktopUI) editSources(data Overview, closeEditor func()) fyne.CanvasObject {
	databases := container.NewVBox()
	for _, database := range data.Databases {
		remove := widget.NewButton("Remove", func() {
			dialog.ShowConfirm("Stop backing up this database?", "Its existing restore points stay available.", func(yes bool) {
				if yes {
					closeEditor()
					u.action("Remove database", func() (string, error) { return u.service.RemoveDatabase(database.Job) })
				}
			}, u.window)
		})
		databases.Add(container.NewBorder(nil, nil, nil, remove, widget.NewLabel(database.Job+" · "+database.Database)))
	}
	job, database, host, user, secret := field(""), field(""), field("localhost"), field(""), password()
	engine := widget.NewSelect([]string{"mariadb", "mysql"}, nil)
	engine.SetSelected("mariadb")
	addDatabase := widget.NewButton("Add database", func() {
		request := app.DesktopDatabase{Job: job.Text, Engine: engine.Selected, Database: database.Text, Host: host.Text, Username: user.Text, Password: secret.Text}
		secret.SetText("")
		closeEditor()
		u.action("Add database", func() (string, error) { return u.service.AddDatabase(request) })
	})
	databases.Add(widget.NewForm(formItem("Backup name", job), formItem("Engine", engine), formItem("Database", database), formItem("Host", host), formItem("User", user), formItem("Password", secret)))
	databases.Add(addDatabase)
	content := container.NewVBox(section("Folders", u.editPlanFolders(data)))
	if runtime.GOOS == "windows" {
		content.Add(u.lockedFileSettings(data, closeEditor))
	}
	content.Add(widget.NewAccordion(widget.NewAccordionItem("Databases", databases)))
	return inset(content, 4, 8)
}

func (u *desktopUI) lockedFileSettings(data Overview, closeEditor func()) fyne.CanvasObject {
	skip := widget.NewCheck(skipLockedFilesLabel, nil)
	skip.SetChecked(data.SkipLockedFiles)
	helper := readout()
	helper.SetText("Sovrel retries locked files and folders, then saves the available entries. Restore points with omissions are marked Partial.")
	save := widget.NewButton("Save file handling", func() {
		value := "off"
		if skip.Checked {
			value = "on"
		}
		closeEditor()
		u.action("Save file handling", func() (string, error) {
			return u.service.runAt(context.Background(), data.Config, "config", "skip-locked-files", value)
		})
	})
	return section("Files in use", container.NewVBox(skip, helper, container.NewHBox(save)))
}

func scheduleEntry(value string, choices ...string) *widget.SelectEntry {
	entry := widget.NewSelectEntry(choices)
	entry.SetText(value)
	return entry
}

func (u *desktopUI) editSchedule(data Overview, closeEditor func()) fyne.CanvasObject {
	automatic := widget.NewCheck("Back up this plan automatically", nil)
	automatic.SetChecked(data.BackupInterval != "off")
	interval := data.BackupInterval
	if interval == "off" || interval == "" {
		interval = "daily"
	}
	cadence := scheduleEntry(interval, "daily", "6h", "12h", "24h", "7d")
	clock := field(data.BackupTime)
	verify := scheduleEntry(data.VerifyInterval, "24h", "7d", "30d", "off")
	prune := scheduleEntry(data.PruneInterval, "24h", "7d", "30d", "off")
	toggle := func(enabled bool) {
		if enabled {
			cadence.Enable()
		} else {
			cadence.Disable()
		}
		if enabled && cadence.Text == "daily" {
			clock.Enable()
		} else {
			clock.Disable()
		}
	}
	automatic.OnChanged = toggle
	cadence.OnChanged = func(string) { toggle(automatic.Checked) }
	toggle(automatic.Checked)
	save := widget.NewButton("Save schedule", func() {
		every, timeOfDay, check, cleanup := cadence.Text, clock.Text, verify.Text, prune.Text
		enabled := automatic.Checked
		if !enabled {
			every = "off"
		}
		closeEditor()
		u.action("Save schedule", func() (string, error) {
			result, err := u.service.Schedule(every, check, cleanup, timeOfDay)
			if err == nil && enabled {
				err = u.ensureAgent(data.Config)
			}
			return result, err
		})
	})
	save.Importance = widget.HighImportance
	return container.NewPadded(container.NewVBox(automatic,
		widget.NewForm(formItem("Frequency", cadence), formItem("Daily at", clock)),
		widget.NewAccordion(widget.NewAccordionItem("Integrity and retention schedules", widget.NewForm(formItem("Verify", verify), formItem("Clean up", prune)))),
		container.NewHBox(save),
	))
}

func (u *desktopUI) ensureAgent(config string) error {
	state, _ := app.ReadDesktopPlan(config)
	if !state.AgentRunning {
		plans, _ := u.service.PlanInfo()
		running := false
		for _, plan := range plans {
			running = running || plan.Running
		}
		if !running {
			if _, err := u.service.AgentEnable(); err != nil {
				return fmt.Errorf("schedule saved. Sovrel could not start the background agent: %w", err)
			}
		}
	}
	// An existing supervisor discovers new plans on its next one-minute pass.
	for attempt := 0; attempt < 130; attempt++ {
		state, err := app.ReadDesktopPlan(config)
		if err == nil && state.AgentRunning && (!state.NextBackup.IsZero() || state.ActiveTask == "backup") {
			return nil
		}
		time.Sleep(500 * time.Millisecond)
	}
	return errors.New("schedule saved. The agent has not reported its next backup yet")
}

func (u *desktopUI) planTools(data Overview, closeEditor func()) fyne.CanvasObject {
	button := func(label string, work func() (string, error)) *widget.Button {
		return widget.NewButton(label, func() { closeEditor(); u.action(label, work) })
	}
	prune := widget.NewButton("Apply retention", func() {
		dialog.ShowConfirm("Delete expired restore points?", "Sovrel applies this plan's retention policy.", func(yes bool) {
			if yes {
				closeEditor()
				u.action("Retention cleanup", func() (string, error) { return u.service.Prune(true) })
			}
		}, u.window)
	})
	stop := widget.NewButton("Stop background agent…", func() {
		dialog.ShowConfirm("Stop the agent on this computer?", "This pauses automatic operations on all plans.", func(yes bool) {
			if yes {
				closeEditor()
				u.action("Stop background agent", u.service.AgentDisable)
			}
		}, u.window)
	})
	stop.Hidden = !data.AgentRunning
	location := readout()
	location.SetText(data.Destination)
	testDestination := button("Test destination", func() (string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if err := app.TestDesktopPlanDestination(ctx, data.Config); err != nil {
			return "", err
		}
		return "Destination access and repository identity verified.", nil
	})
	return container.NewPadded(container.NewVBox(
		section("Destination", container.NewVBox(location, container.NewHBox(testDestination))),
		section("Repository", container.NewHBox(button(fullVerification, func() (string, error) { return u.service.Verify(true) }), button("Sync replica", u.service.ReplicaSync))),
		section("Retention", container.NewVBox(u.retentionSettings(data, closeEditor), container.NewHBox(u.retentionPreview(data, closeEditor), prune))),
		section("Compression", u.compressionSettings(data, closeEditor)),
		container.NewHBox(stop),
	))
}

func folderLabel(path string) string {
	label := filepath.Base(filepath.Clean(path))
	if label == "." || label == string(filepath.Separator) || label == "" {
		return "Files"
	}
	return label
}
