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
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
	"sovrel.local/sovrel/internal/app"
)

const (
	quickVerification      = "Quick verification"
	fullVerification       = "Full verification"
	skipLockedFilesLabel   = "Continue when a file or folder stays locked"
	legacyAgentRemediation = "Automatic backups are paused. An administrator must review and secure the legacy Windows agent profile: run sovrel agent secure, restart Windows, then run sovrel agent enable --user root."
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
	ui    *desktopUI
	enter entrance
	widget.Button
	onMenu func(fyne.Position)
}

func (b *planRowButton) MouseIn(ev *desktop.MouseEvent) {
	b.Button.MouseIn(ev)
	if !b.Disabled() {
		b.enter.play(b.ui)
	}
}

func (b *planRowButton) TappedSecondary(event *fyne.PointEvent) {
	b.onMenu(event.AbsolutePosition)
}

func (u *desktopUI) plansPage() fyne.CanvasObject {
	u.planRows = container.NewVBox()
	u.recentDays = container.NewVBox()
	u.advancedInfo = caption("")
	u.drillButton = widget.NewButtonWithIcon(tr("Test my restore"), theme.HistoryIcon(), func() {
		data := u.overview
		if !u.busy && data.Config != "" {
			u.restoreTest(app.Plan{Name: data.Plan, Config: data.Config}, data.DesktopPlanState)
		}
	})
	u.newPlanButton = widget.NewButtonWithIcon(tr("New plan"), theme.ContentAddIcon(), u.startNewPlan)
	u.offlineButton = widget.NewButtonWithIcon(tr("Restore from an existing backup"), theme.FolderOpenIcon(), u.startOfflineRecovery)
	u.offlineButton.Importance = widget.LowImportance
	sidebar := container.NewBorder(container.NewVBox(title(tr("Backup plans")), u.newPlanButton), widget.NewButtonWithIcon(tr("Overview"), theme.ViewFullScreenIcon(), u.showOverview), nil, nil, container.NewVScroll(u.planRows))

	u.planTitle, u.destination, u.sourceCount = headline(tr("Backup plans")), readout(), caption("")
	u.sourceCount.Wrapping = fyne.TextWrapOff
	u.lastBackup, u.lastCompleteBackup, u.nextBackup, u.integrity = readout(), readout(), readout(), readout()
	for _, value := range []*widget.Label{u.lastBackup, u.lastCompleteBackup, u.nextBackup, u.integrity} {
		value.TextStyle.Bold = true
		value.SizeName = theme.SizeNameSubHeadingText
	}
	u.protectionDetail = readout()
	u.protectionStatus = caption("")
	u.latestBackupHeading = caption(tr("Latest restore point"))
	u.backupButton = widget.NewButtonWithIcon(tr("Back up now"), theme.MediaPlayIcon(), u.backupNow)
	u.backupButton.Importance = widget.HighImportance
	u.restorePlanButton = widget.NewButtonWithIcon(tr("Restore files"), theme.HistoryIcon(), func() { u.tabs.SelectIndex(restoreView) })
	u.editPlanButton = widget.NewButtonWithIcon(tr("Edit plan"), theme.SettingsIcon(), u.showPlanEditor)
	u.quickVerifyButton = widget.NewButton(tr(quickVerification), func() { u.verifyPlan(false) })
	u.fullVerifyButton = widget.NewButton(tr(fullVerification), func() { u.verifyPlan(true) })
	u.startAgentButton = widget.NewButton(tr("Start agent"), func() {
		u.startScheduleAgent(u.overview.Config)
	})
	u.startAgentButton.Hide()
	u.fixPlanButton = widget.NewButton("", nil)
	u.fixPlanButton.Hide()
	u.scheduledPhase, u.scheduledSpeed = readout(), readout()
	u.scheduledProgress = u.bar(false)
	u.scheduledWaiting = u.bar(true)
	u.scheduledWaiting.Hide()
	u.fx.scheduled = newSpeedChart()
	u.scheduledPanel = card(container.NewVBox(container.NewBorder(nil, nil, nil, u.scheduledProgress.percentage(), iconTitle(theme.MediaPlayIcon(), tr("Scheduled backup in progress"))), u.scheduledPhase, u.scheduledSpeed,
		progressTrack(u.scheduledProgress, u.scheduledWaiting), u.fx.scheduled.view))
	u.scheduledPanel.Hide()
	verificationHelp := accentLabel(caption(tr("Quick checks metadata and data due today. Full verifies all stored backup data.")), mutedTextColor)
	metadata := container.NewBorder(nil, nil, widget.NewIcon(theme.StorageIcon()),
		container.NewHBox(widget.NewIcon(theme.FolderIcon()), u.sourceCount), u.destination)
	u.fx.badge = newHealthBadge()
	u.fx.countdown = caption("")
	hero := container.NewThemeOverride(surface(inset(container.NewVBox(
		container.NewBorder(nil, nil, nil, container.NewCenter(u.fx.badge.icon), container.NewVBox(u.planTitle, u.protectionStatus)), metadata, u.advancedInfo,
		inset(actionRow(u.backupButton, u.restorePlanButton, u.editPlanButton), 4, 0),
	), 11, 15), heroSurfaceColor, 16, false), heroTheme{})
	// Let long translated headings wrap inside their own column instead of
	// widening the entire dashboard beyond the vertical scroll viewport.
	dateHeading := func(icon fyne.Resource, text string) fyne.CanvasObject {
		label := title(text)
		label.Wrapping = fyne.TextWrapWord
		return container.NewBorder(nil, nil, widget.NewIcon(icon), nil, label)
	}
	backupDates := container.NewGridWithColumns(2,
		planCard(container.NewVBox(dateHeading(theme.ConfirmIcon(), tr("Last complete point")), u.lastCompleteBackup,
			u.latestBackupHeading, u.lastBackup)),
		planCard(container.NewVBox(dateHeading(theme.CalendarIcon(), tr("Next backup")), u.nextBackup, accentLabel(u.fx.countdown, mutedTextColor), u.startAgentButton)),
	)
	u.planSummary = container.NewVBox(
		hero,
		u.scheduledPanel,
		backupDates,
		planCard(container.NewVBox(container.NewBorder(nil, nil, iconTitle(theme.ConfirmIcon(), tr("Integrity")), nil, u.integrity),
			actionRow(u.quickVerifyButton, u.fullVerifyButton, u.drillButton, u.fixPlanButton), verificationHelp, u.protectionDetail)),
		u.recentDays,
	)
	u.planSummary.Hide()
	u.firstPlanButton = widget.NewButtonWithIcon(tr("Create a backup plan"), theme.ContentAddIcon(), u.startNewPlan)
	u.firstPlanButton.Importance = widget.HighImportance
	u.firstPlan = card(container.NewVBox(
		headline(tr("Back up your folders")),
		accentLabel(caption(tr("Choose the folders to protect and where to store their backups.")), mutedTextColor),
		container.NewHBox(u.firstPlanButton),
	))
	u.offline = container.NewHBox(u.offlineButton)
	content := container.NewVScroll(inset(container.NewVBox(u.firstPlan, u.fx.planEnter.wrap(u.planSummary), u.offline), 2, 4))
	width := canvas.NewRectangle(color.Transparent)
	width.SetMinSize(fyne.NewSize(225, 0))
	rail := card(container.NewStack(width, sidebar))
	return inset(container.NewBorder(nil, nil, rail, nil, content), 5, 4)
}

func (u *desktopUI) renderPlans(plans []app.PlanInfo) {
	u.planRows.Objects = nil
	now := time.Now()
	for _, plan := range plans {
		state := "Automatic backups off"
		switch {
		case plan.NeedsSetup:
			state = "Setup required"
		case plan.Name == u.overview.Plan && u.overview.ActiveTask == "backup":
			state = "Backing up"
		case plan.LastError != "":
			state = needsAttentionOutcome
		case plan.Running && plan.Schedule != "" && plan.Schedule != "off" && plan.NextBackup.IsZero():
			state = "Waiting for schedule"
		case plan.Running && plan.Schedule != "" && plan.Schedule != "off" && !plan.NextBackup.After(now):
			state = "Due now"
		case plan.Running && plan.Schedule != "" && plan.Schedule != "off":
			state = tr("Next %s", dateTime(plan.NextBackup))
		case plan.Schedule != "" && plan.Schedule != "off":
			state = "Agent not running"
		}
		showMenu := func(position fyne.Position) { u.showPlanMenu(plan, position) }
		label := &planRowButton{ui: u,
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
		detail := caption(tr(state))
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
			content: surface(container.NewVBox(label.enter.wrap(label), inset(container.NewVBox(locationStyle, accentLabel(detail, outcomeColor(state, mutedTextColor))), 0, 7)), fill, 10, true),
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
	remove := fyne.NewMenuItem(tr("Remove plan…"), func() { u.confirmRemovePlan(plan) })
	remove.Icon = theme.DeleteIcon()
	items := []*fyne.MenuItem{remove}
	if !plan.NeedsSetup {
		retention := fmt.Sprintf("%s %d", tr("Days"), plan.RetentionDays)
		if tiers := plan.Retention; tiers != nil {
			retention = fmt.Sprintf("%s %d · %s %d · %s %d", tr("Days"), tiers.Daily, tr("Weeks"), tiers.Weekly, tr("Months"), tiers.Monthly)
		}
		items = append(items, fyne.NewMenuItemSeparator())
		for _, setting := range []struct{ label, value string }{
			{tr("Encryption"), encryptionLabel(plan.Encryption)},
			{tr("Compression"), tr(compressionLabel(plan.Compression))},
			{tr("Retention"), retention},
		} {
			info := fyne.NewMenuItem(setting.label+" · "+setting.value, nil)
			info.Disabled = true
			items = append(items, info)
		}
	}
	widget.ShowPopUpMenuAtPosition(fyne.NewMenu("", items...), u.window.Canvas(), position)
}

func (u *desktopUI) confirmRemovePlan(plan app.PlanInfo) {
	name := displayPlan(plan.Name, plan.DisplayName)
	message := tr("Remove %q from %s and stop future scheduled runs? Existing backups and the recovery kit stay available.", name, productName)
	confirm := newConfirmation(tr("Remove backup plan?"), message, func(yes bool) {
		if !yes {
			return
		}
		u.actionForPlan("Remove plan", plan.Name, plan.DisplayName, func() (string, error) {
			return u.service.RemovePlan(plan.Name)
		}, func() {
			u.lastPlans = slices.DeleteFunc(u.lastPlans, func(current app.PlanInfo) bool { return current.Name == plan.Name })
			delete(u.latest, u.operationConfig)
			delete(u.lastComplete, u.operationConfig)
			delete(u.latestObserved, u.operationConfig)
			delete(u.historyLoadedAt, u.operationConfig)
			if u.overview.Plan == plan.Name {
				u.healthKnown, u.healthError = false, ""
				u.restore.resetPlan()
				u.overview = Overview{Plan: u.service.selectedPlan(), NeedsSetup: true}
			}
		})
	}, u.window)
	confirm.SetConfirmText(tr("Remove plan"))
	confirm.SetDismissText(tr("Cancel"))
	confirm.SetConfirmImportance(widget.DangerImportance)
	confirm.Show()
}

func (u *desktopUI) renderOverview(data Overview) {
	u.overview = data
	u.renderPlans(u.lastPlans)
	ready := data.Config != "" && !data.NeedsSetup
	u.renderScheduledBackup(data.DesktopPlanState)
	if data.Pending {
		u.firstPlanButton.SetText(tr("Finish setting up this plan"))
	} else if data.NeedsRecovery {
		u.firstPlanButton.SetText(tr("Reconnect existing plan"))
	} else {
		u.firstPlanButton.SetText(tr("Create a backup plan"))
	}
	if !ready {
		u.planSummary.Hide()
		u.firstPlan.Show()
		u.quickVerifyButton.Disable()
		u.fullVerifyButton.Disable()
		return
	}
	u.firstPlan.Hide()
	appearing := u.planSummary.Hidden
	u.planSummary.Show()
	if appearing {
		u.fx.planEnter.play(u)
	}
	u.planTitle.SetText(displayPlan(data.Plan, data.DisplayName))
	u.renderAdvanced(data)
	u.renderProtectionStrip(data)
	if u.busy || data.ActiveTask != "" {
		u.drillButton.Disable()
	} else {
		u.drillButton.Enable()
	}
	u.destination.SetText(data.DestinationLabel)
	var sources []string
	if len(data.Sources) > 0 {
		sources = append(sources, countLabel(int64(len(data.Sources)), "folder"))
	}
	if len(data.Captures) > 0 {
		sources = append(sources, fmt.Sprintf("%s · %d", tr("System backups"), len(data.Captures)))
	}
	if len(data.Databases) > 0 {
		sources = append(sources, countLabel(int64(len(data.Databases)), "database"))
	}
	sourceCount := strings.Join(sources, " · ")
	if sourceCount == "" {
		sourceCount = tr("No sources configured")
	}
	if u.sourceCount.Text != sourceCount {
		u.sourceCount.SetText(sourceCount)
		u.planSummary.Refresh()
	}
	if u.busy || data.ActiveTask != "" || len(sources) == 0 {
		u.backupButton.Disable()
	} else {
		u.backupButton.Enable()
	}
	if u.busy || data.ActiveTask != "" {
		u.editPlanButton.Disable()
		u.fullVerifyButton.Disable()
	} else {
		u.editPlanButton.Enable()
		u.fullVerifyButton.Enable()
	}
	if u.busy || data.ActiveTask != "" || u.healthKnown && u.health.Failed {
		u.quickVerifyButton.Disable()
	} else {
		u.quickVerifyButton.Enable()
	}

	info := informativeOmissions(data.DesktopPlanState)
	latest := data.LastSuccess
	skipped := data.SkippedLockedFiles + data.SkippedSourceEntries
	complete := u.lastComplete[data.Config]
	if data.LastComplete.After(complete) && !u.latestObserved[data.Config] {
		complete = data.LastComplete
	}
	if complete.IsZero() && skipped == 0 && !data.LastSuccess.IsZero() {
		complete = data.LastSuccess
	}
	if snapshot := u.latest[data.Config]; snapshot.Created.After(latest) {
		info = false
		latest = snapshot.Created
		skipped = snapshot.OmittedEntries()
	}
	switch {
	case !latest.IsZero() && info:
		u.lastBackup.SetText(dateTime(latest))
	case !latest.IsZero() && skipped > 0:
		u.lastBackup.SetText(tr("%s · Partial", dateTime(latest)))
	case !latest.IsZero():
		u.lastBackup.SetText(dateTime(latest))
	case u.latestObserved[data.Config]:
		u.lastBackup.SetText(tr("No restore point yet"))
	default:
		u.lastBackup.SetText(tr("Checking backup history…"))
	}
	switch {
	case !complete.IsZero():
		u.lastCompleteBackup.SetText(dateTime(complete))
	case u.latestObserved[data.Config]:
		u.lastCompleteBackup.SetText(tr("No complete point yet"))
	default:
		u.lastCompleteBackup.SetText(tr("Checking backup history…"))
	}
	if !latest.IsZero() && (latest.After(complete) || skipped > 0) {
		u.latestBackupHeading.Show()
		u.lastBackup.Show()
	} else {
		u.latestBackupHeading.Hide()
		u.lastBackup.Hide()
	}
	u.renderScheduleAgent()
	u.fixPlanButton.Hide()
	if u.busy || data.ActiveTask != "" {
		u.fixPlanButton.Disable()
	} else {
		u.fixPlanButton.Enable()
	}
	u.protectionDetail.SetText("")
	switch {
	case u.healthError != "":
		u.integrity.SetText(tr("Destination unavailable"))
		u.protectionDetail.SetText(u.healthError)
		u.fixPlanButton.SetText(tr("Retry connection"))
		u.fixPlanButton.OnTapped = u.refresh
		u.fixPlanButton.Show()
	case u.healthKnown && u.health.Failed:
		u.integrity.SetText(tr("Integrity problem recorded"))
		u.protectionDetail.SetText(tr("Run a full verification to check the repository."))
		if data.HasReplica {
			u.fixPlanButton.SetText(tr("Repair from second copy"))
			u.fixPlanButton.OnTapped = func() { u.previewRepair(app.Plan{Name: data.Plan, Config: data.Config}, data.DesktopPlanState) }
			u.fixPlanButton.Show()
		}
	case u.healthKnown && u.health.Overdue:
		u.integrity.SetText(tr("Verification overdue"))
	case u.healthKnown && !u.health.LastComplete.IsZero():
		u.integrity.SetText(tr("Verified %s", dateTime(u.health.LastComplete)))
	case u.healthKnown:
		u.integrity.SetText(tr("Not yet fully verified"))
	default:
		u.integrity.SetText(tr("Checking destination…"))
	}
	agentNotice := ""
	if data.LegacyAgent {
		agentNotice = tr(legacyAgentRemediation)
	}
	staleNotice := ""
	if !data.PauseUntil.After(time.Now()) && app.ProtectionOverdue(time.Now(), data.BackupInterval, data.ProtectionMaxAge, complete, data.ProtectionSince) {
		staleNotice = tr("No recent complete restore point. Check the latest activity and omitted files.")
	}
	if problem := strings.Join(nonEmpty(tr(data.ChangeAlert), staleNotice, agentNotice, data.AgentError, data.Error, data.BackupDeferred, data.BackupError, data.VerifyError, data.PruneError), "\n"); problem != "" {
		u.protectionDetail.SetText(problem)
		if u.fixPlanButton.Hidden {
			u.fixPlanButton.SetText(tr("See activity"))
			u.fixPlanButton.OnTapped = func() { u.tabs.SelectIndex(activityView) }
			u.fixPlanButton.Show()
		}
	}
	switch {
	case data.ChangeAlert != "":
		u.protectionStatus.SetText(tr(data.ChangeAlert))
		u.fixPlanButton.SetText(tr("Review changes"))
		u.fixPlanButton.OnTapped = u.showOverview
		u.fixPlanButton.Show()
	case data.VerifyError != "" || data.PruneError != "" || u.healthError != "" || data.AgentError != "" || data.BackupError != "" || u.healthKnown && (u.health.Failed || u.health.Overdue):
		u.protectionStatus.SetText(tr("Needs attention · Open the details below"))
	case info && staleNotice == "" && (data.BackupInterval == "off" || data.AgentRunning):
		u.protectionStatus.SetText(omissionSuccess(skipped))
	case skipped > 0 && !info:
		u.protectionStatus.SetText(tr("Partial restore point · Some files were omitted"))
	case staleNotice != "":
		u.protectionStatus.SetText(tr("Needs attention · Open the details below"))
	case data.BackupInterval != "off" && !data.AgentRunning:
		u.protectionStatus.SetText(tr("Automatic backup agent is stopped"))
	case !complete.IsZero():
		u.protectionStatus.SetText(tr("A complete restore point is available"))
	default:
		u.protectionStatus.SetText(tr("Waiting for a complete restore point"))
	}
	badge := "pending"
	switch {
	case data.ChangeAlert != "" || u.healthError != "" || data.AgentError != "" || data.BackupError != "" || data.VerifyError != "" || data.PruneError != "" || u.healthKnown && u.health.Failed:
		badge = "error"
	case skipped > 0 && !info || staleNotice != "" || u.healthKnown && u.health.Overdue:
		badge = "partial"
	case data.ActiveTask != "" || u.busy && u.fx.currentAction != "":
		badge = "active"
	case data.PauseUntil.After(time.Now()) || data.BackupInterval == "off":
		badge = "paused"
	case !data.AgentRunning:
		badge = "error"
	case !complete.IsZero():
		badge = "ok"
	}
	u.fx.badge.set(u, badge)
	if skipped > 0 && u.fixPlanButton.Hidden {
		u.fixPlanButton.SetText(tr("Review omitted files"))
		u.fixPlanButton.OnTapped = func() { u.tabs.SelectIndex(restoreView) }
		u.fixPlanButton.Show()
	}
	if u.protectionDetail.Text == "" {
		u.protectionDetail.Hide()
	} else {
		u.protectionDetail.Show()
	}
}

func (u *desktopUI) renderScheduledBackup(state app.DesktopPlanState) {
	if u.fx.scheduledID != state.BackupID {
		u.fx.scheduledID = state.BackupID
		u.fx.scheduled.reset()
	}
	if state.ActiveTask != "backup" || !state.AgentRunning {
		if !u.scheduledPanel.Hidden {
			u.scheduledWaiting.Hide()
			u.scheduledProgress.Hide()
			u.fx.scheduled.reset()
			if !u.busy {
				u.updateTaskbar(0, false, false)
			}
			u.scheduledPanel.Hide()
			u.planSummary.Refresh()
		}
		return
	}
	text, fraction, known := tr("Waiting for the agent to report progress…"), 0.0, false
	speed := ""
	if sample := state.BackupProgress; sample != nil {
		progress := sample.Operation()
		text, fraction, known = progressPresentation(progress)
		now := time.Now()
		speed = transferDetails(progress, sample.Speed, now)
		u.fx.scheduled.update(progress, now, sample.Speed.At(now), false)
	} else {
		u.fx.scheduled.reset()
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
	if !u.busy {
		u.updateTaskbar(fraction, known, true)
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

func (u *desktopUI) renderScheduleAgent() {
	state := u.overview.DesktopPlanState
	u.nextBackup.SetText(nextBackupText(state, time.Now()))
	u.refreshCountdown(time.Now())
	if state.AgentRunning || !scheduled(state.BackupInterval, state.VerifyInterval, state.PruneInterval) {
		u.startAgentButton.Hide()
		return
	}
	u.startAgentButton.Show()
	if u.startingScheduleAgent {
		u.nextBackup.SetText(tr("Waiting for the background agent. Approve the system prompt if it appears."))
	}
	if u.busy || u.startingScheduleAgent {
		u.startAgentButton.Disable()
	} else {
		u.startAgentButton.Enable()
	}
}

func nextBackupText(state app.DesktopPlanState, now time.Time) string {
	if state.PauseUntil.After(now) {
		return tr("Paused until") + " " + dateTime(state.PauseUntil)
	}
	switch {
	case state.BackupInterval == "off":
		return tr("Automatic backups are paused for this plan")
	case state.ActiveTask == "backup":
		return tr("Rescheduled after the current backup")
	case !state.AgentRunning:
		return tr("Background agent is off")
	case state.NextBackup.IsZero():
		return tr("Waiting for the next scheduled run")
	case state.BackupDeferred != "" && state.NextBackup.After(now):
		return tr("Repository in use · Retry at %s", dateTime(state.NextBackup))
	case state.BackupDeferred != "":
		return tr("Repository in use · Retry due now")
	case state.NextBackupIsRetry && state.NextBackup.After(now):
		return tr("Retry at %s", dateTime(state.NextBackup))
	case state.NextBackup.After(now):
		return dateTime(state.NextBackup)
	case state.ActiveTask != "":
		return tr("Due after the current agent task")
	case state.NextBackupIsRetry:
		return tr("Retry due now")
	default:
		return tr("Due now")
	}
}

func (u *desktopUI) showPlanEditor() {
	if u.busy || u.overview.NeedsSetup || u.overview.Config == "" {
		return
	}
	data := u.overview
	var editor *dialog.CustomDialog
	closeEditor := func() { editor.Hide() }
	sources := container.NewVScroll(u.editSources(data, closeEditor))
	scheduleContent, flushSchedule := u.editSchedule(data)
	schedule := container.NewVScroll(scheduleContent)
	tools := container.NewVScroll(u.planTools(data, closeEditor))
	tabs := container.NewAppTabs(container.NewTabItem(tr("Sources"), sources), container.NewTabItem(tr("Schedule"), schedule), container.NewTabItem(tr("Maintenance"), tools))
	editor = dialog.NewCustom(tr("Edit %s", displayPlan(data.Plan, data.DisplayName)), tr("Done"), tabs, u.window)
	editor.SetOnClosed(flushSchedule)
	size := u.window.Canvas().Size()
	editor.Resize(fyne.NewSize(min(size.Width-44, 680), min(size.Height-50, 600)))
	editor.Show()
}

func (u *desktopUI) editPlanFolders(data Overview) fyne.CanvasObject {
	rows := container.NewVBox()
	message := readout()
	message.Hide()
	add := widget.NewButtonWithIcon(tr("Add folder…"), theme.ContentAddIcon(), nil)
	var render func([]app.DesktopSource)
	change := func(label string, save func() (string, error)) {
		if u.busy || u.wizard != nil || u.recoveryWizard != nil {
			return
		}
		add.Disable()
		message.SetText(tr("Saving folder changes…"))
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
			remove := widget.NewButtonWithIcon(tr("Remove"), theme.DeleteIcon(), func() {
				if u.busy {
					return
				}
				confirm := newConfirmation(tr("Stop backing up this folder?"), tr("Its existing restore points stay available."), func(yes bool) {
					if yes {
						change("Remove folder", func() (string, error) { return u.service.removeDirectoryAt(data.Config, source.Path) })
					}
				}, u.window)
				confirm.SetConfirmText(tr("Remove folder"))
				confirm.SetDismissText(tr("Cancel"))
				confirm.Show()
			})
			exclude := widget.NewButton(tr("Exclusions"), func() {
				if !u.busy {
					u.editExclusions(source, func(next []string) {
						change("Exclusions", func() (string, error) { return "", app.SaveSourceExclusions(data.Config, source, next) })
					})
				}
			})
			items = append(items, container.NewBorder(nil, nil, nil, container.NewHBox(exclude, remove), caption))
		}
		if len(sources) == 0 {
			items = append(items, widget.NewLabel(tr("No folders added")))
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
		remove := widget.NewButton(tr("Remove"), func() {
			showConfirmation(tr("Stop backing up this database?"), tr("Its existing restore points stay available."), func(yes bool) {
				if yes {
					closeEditor()
					u.action("Remove database", func() (string, error) { return u.service.RemoveDatabase(database.Job) })
				}
			}, u.window)
		})
		databases.Add(container.NewBorder(nil, nil, nil, remove, widget.NewLabel(database.Job+" · "+database.Database)))
	}
	job, database, host, user, secret := field(""), field(""), field("localhost"), field(""), password()
	table := field("")
	engine := widget.NewSelect([]string{"mariadb", "mysql", "postgresql"}, nil)
	engine.SetSelected("mariadb")
	direct := widget.NewForm(formItem(tr("Table (blank = whole database)"), table), formItem(tr("Host"), host), formItem(tr("User"), user), formItem(tr("Password"), secret))
	base, logs := field(""), field("")
	pickBase := widget.NewButton(tr("Choose file…"), func() {
		dialog.ShowFileOpen(func(f fyne.URIReadCloser, err error) {
			if err != nil {
				u.message(tr("Choose file…"), err)
				return
			}
			if f != nil {
				defer f.Close()
				base.SetText(f.URI().Path())
			}
		}, u.window)
	})
	pickLogs := widget.NewButton(tr("Choose folder"), func() { u.chooseFolder(logs.SetText) })
	warning := readout()
	warning.SetText(tr("Use a dedicated server. Closed logs include every database. The active log is excluded."))
	archive := container.NewVBox(warning, widget.NewForm(formItem(tr("Baseline SQL"), container.NewBorder(nil, nil, nil, pickBase, base)), formItem(tr("Binary logs"), container.NewBorder(nil, nil, nil, pickLogs, logs))))
	archive.Hide()
	history := widget.NewCheck(tr("Point-in-time recovery"), func(active bool) {
		if active {
			secret.SetText("")
			direct.Hide()
			archive.Show()
		} else {
			archive.Hide()
			direct.Show()
		}
	})
	engine.OnChanged = func(name string) {
		if name == "postgresql" {
			history.SetChecked(false)
			history.Hide()
		} else {
			history.Show()
		}
	}
	addDatabase := widget.NewButton(tr("Add database"), func() {
		request := app.DesktopDatabase{Table: table.Text, Job: job.Text, Engine: engine.Selected, Database: database.Text, Host: host.Text, Username: user.Text, Password: secret.Text}
		if history.Checked {
			if !filepath.IsAbs(base.Text) || !filepath.IsAbs(logs.Text) {
				u.message(tr("Point-in-time recovery"), errors.New(tr("Choose the baseline and binary logs.")))
				return
			}
			request = app.DesktopDatabase{Job: job.Text, Engine: engine.Selected, Database: database.Text, PITRBase: base.Text, BinlogDir: logs.Text}
		}
		secret.SetText("")
		closeEditor()
		u.action("Add database", func() (string, error) { return u.service.AddDatabase(request) })
	})
	databases.Add(widget.NewForm(formItem(tr("Backup name"), job), formItem(tr("Engine"), engine), formItem(tr("Database"), database)))
	databases.Add(history)
	databases.Add(direct)
	databases.Add(archive)
	databases.Add(addDatabase)
	content := container.NewVBox(section(tr("Folders"), u.editPlanFolders(data)))
	if runtime.GOOS == "windows" {
		content.Add(u.lockedFileSettings(data, closeEditor))
	}
	content.Add(widget.NewAccordion(widget.NewAccordionItem(tr("Databases"), databases)))
	content.Add(widget.NewAccordion(widget.NewAccordionItem(tr("System backups"), u.systemBackups(data))))
	return inset(content, 4, 8)
}

func (u *desktopUI) lockedFileSettings(data Overview, closeEditor func()) fyne.CanvasObject {
	skip := widget.NewCheck(tr(skipLockedFilesLabel), nil)
	skip.SetChecked(data.SkipLockedFiles)
	helper := readout()
	helper.SetText(tr("%s retries locked files and folders, then saves the available entries. Restore points with omissions are marked Partial.", productName))
	save := widget.NewButton(tr("Save file handling"), func() {
		value := "off"
		if skip.Checked {
			value = "on"
		}
		closeEditor()
		u.action("Save file handling", func() (string, error) {
			return u.service.runAt(context.Background(), data.Config, "config", "skip-locked-files", value)
		})
	})
	return section(tr("Files in use"), container.NewVBox(skip, helper, container.NewHBox(save)))
}

func (u *desktopUI) startAgentIfStopped(config string) error {
	state, _ := app.ReadDesktopPlan(config)
	if state.AgentRunning {
		return nil
	}
	plans, err := u.service.PlanInfo()
	if err != nil {
		return err
	}
	for _, plan := range plans {
		if plan.Running {
			return nil
		}
	}
	_, err = u.service.AgentEnable()
	return err
}

func (u *desktopUI) ensureAgent(config string) error {
	// Give the installed supervisor time to discover the new plan before
	// requesting administrator approval to register a service.
	if waitForPlanSchedule(config, 16) {
		return nil
	}
	if err := u.startAgentIfStopped(config); err != nil {
		return err
	}
	if !waitForPlanSchedule(config, 130) {
		return errors.New(tr("schedule saved. The agent has not reported its next backup yet"))
	}
	return nil
}

func waitForPlanSchedule(config string, attempts int) bool {
	for range attempts {
		state, err := app.ReadDesktopPlan(config)
		if err == nil && state.AgentRunning && (state.BackupInterval == "off" || !state.NextBackup.IsZero() || state.ActiveTask == "backup") {
			return true
		}
		time.Sleep(500 * time.Millisecond)
	}
	return false
}

func (u *desktopUI) planTools(data Overview, closeEditor func()) fyne.CanvasObject {
	button := func(label string, work func() (string, error)) *widget.Button {
		return widget.NewButton(label, func() { closeEditor(); u.action(label, work) })
	}
	prune := widget.NewButton(tr("Apply retention"), func() {
		showConfirmation(tr("Delete expired restore points?"), tr("%s applies this plan's retention policy.", productName), func(yes bool) {
			if yes {
				closeEditor()
				u.action("Retention cleanup", func() (string, error) { return u.service.Prune(true) })
			}
		}, u.window)
	})
	stop := widget.NewButton(tr("Stop background agent…"), func() {
		showConfirmation(tr("Stop background agent…"), tr("This pauses all plans managed by this agent."), func(yes bool) {
			if yes {
				closeEditor()
				u.action("Stop background agent", u.service.AgentDisable)
			}
		}, u.window)
	})
	stop.Hidden = !data.AgentRunning
	account := readout()
	account.Hidden = !data.AgentRunning || data.AgentAccount == ""
	account.SetText(tr("Agent account · %s", data.AgentAccount))
	location, encryption := readout(), readout()
	location.SetText(data.Destination)
	encryption.SetText(encryptionLabel(data.Encryption))
	testDestination := button("Test destination", func() (string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if err := app.TestDesktopPlanDestination(ctx, data.Config); err != nil {
			return "", err
		}
		return tr("Destination access and repository identity verified."), nil
	})
	reconnect := widget.NewButton(tr("Reconnect account…"), func() { u.reconnectDestination(data.Config) })
	if credentials, err := app.ReadDesktopDestinationCredentials(data.Config); err != nil || credentials.Kind == "" {
		reconnect.Hide()
	}
	return container.NewPadded(container.NewVBox(
		section(tr("Destination"), container.NewVBox(location, container.NewHBox(testDestination, reconnect))),
		section(tr("Encryption"), encryption),
		section(tr("Repository"), container.NewHBox(button(fullVerification, func() (string, error) { return u.service.Verify(true) }), button("Sync replica", u.service.ReplicaSync))),
		section(tr("Retention"), container.NewVBox(u.retentionSettings(data, closeEditor), container.NewHBox(u.retentionPreview(data, closeEditor), prune))),
		section(tr("Compression"), u.compressionSettings(data, closeEditor)),
		container.NewVBox(account, container.NewHBox(stop)),
	))
}

func (u *desktopUI) reconnectDestination(config string) {
	current, err := app.ReadDesktopDestinationCredentials(config)
	if err != nil {
		u.message(tr("Reconnect destination"), err)
		return
	}
	account, secret, domain := field(current.Username), password(), field(current.Domain)
	secret.SetPlaceHolder(tr("New password or secret key"))
	items := []*widget.FormItem{formItem(tr("Account or access key ID"), account), formItem(tr("New password or secret key"), secret)}
	if current.Kind == "smb" {
		items = append(items, formItem(tr("Domain (optional)"), domain))
	}
	help := readout()
	help.SetText(tr("The backup location stays the same. Sovrel tests access and verifies the repository identity before saving these credentials."))
	box := dialog.NewCustomConfirm(tr("Reconnect destination"), tr("Test and save"), tr("Cancel"), container.NewVBox(help, widget.NewForm(items...)), func(yes bool) {
		if !yes {
			return
		}
		updated := app.DesktopDestinationCredentials{Kind: current.Kind, Username: strings.TrimSpace(account.Text), Password: secret.Text, Domain: strings.TrimSpace(domain.Text)}
		u.action(tr("Reconnect destination"), func() (string, error) {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			if err := app.ReconnectDesktopDestination(ctx, config, updated); err != nil {
				return "", err
			}
			return tr("Destination credentials saved and repository identity verified."), nil
		})
	}, u.window)
	box.Resize(fyne.NewSize(min(u.window.Canvas().Size().Width-44, 560), 300))
	box.Show()
}

func folderLabel(path string) string {
	label := filepath.Base(filepath.Clean(path))
	if label == "." || label == string(filepath.Separator) || label == "" {
		return tr("Files")
	}
	return label
}

func planCard(content fyne.CanvasObject) *fyne.Container {
	return surface(inset(content, 6, 16), surfaceColor, 14, true)
}

// The strip uses local summaries only. Opening a plan must not query a NAS
// or trigger permission prompts for its source folders.
func (u *desktopUI) renderProtectionStrip(data Overview) {
	u.recentDays.RemoveAll()
	if len(data.Days) == 0 {
		u.recentDays.Hide()
		return
	}
	now := time.Now()
	days := map[string]app.DaySummary{}
	for _, d := range data.Days {
		days[d.Date] = d
	}
	const span = 14
	cells := container.NewGridWithColumns(span)
	for i := range span {
		date := now.AddDate(0, 0, i+1-span)
		d := days[date.Format(time.DateOnly)]
		fill := theme.ColorNameInputBorder
		switch dayImportance(d) {
		case widget.HighImportance:
			fill = theme.ColorNamePrimary
		case widget.WarningImportance:
			fill = theme.ColorNameWarning
		case widget.DangerImportance:
			fill = theme.ColorNameError
		}
		height := canvas.NewRectangle(color.Transparent)
		height.SetMinSize(fyne.NewSize(5, 9))
		cells.Add(surface(height, fill, 4, false))
	}
	sum, _ := rollup(data.Days, now, span)
	summary := fmt.Sprintf("%s · %d    %s · %d    %s · %d", tr("Restore points"), sum.Points, tr("Partial"), sum.Partial, tr("Failures"), sum.Failed)
	calendar := widget.NewButtonWithIcon(tr("Backup calendar"), theme.CalendarIcon(), func() {
		u.showBackupCalendar(data.Days, now)
	})
	calendar.Importance = widget.LowImportance
	u.recentDays.Add(planCard(container.NewVBox(container.NewBorder(nil, nil, title(tr("Last 14 days")), calendar, accentLabel(caption(summary), mutedTextColor)), inset(cells, 3, 7))))
	u.recentDays.Show()
}

const prefAdvanced = "desktop.advanced"

func (u *desktopUI) renderAdvanced(data Overview) {
	if !u.app.Preferences().Bool(prefAdvanced) {
		u.advancedInfo.Hide()
		return
	}
	lines := []string{tr("Encryption") + " · " + encryptionLabel(data.Encryption), tr("Compression") + " · " + tr(compressionLabel(data.Compression))}
	if data.Retention != nil {
		t := data.Retention
		lines = append(lines, fmt.Sprintf("%s · %d / %d / %d (%s / %s / %s)", tr("Retention"), t.Daily, t.Weekly, t.Monthly, tr("Days"), tr("Weeks"), tr("Months")))
	} else if data.RetentionDays > 0 {
		lines = append(lines, fmt.Sprintf("%s · %d %s", tr("Retention"), data.RetentionDays, tr("Days")))
	}
	u.advancedInfo.SetText(strings.Join(lines, "     "))
	u.advancedInfo.Show()
}
