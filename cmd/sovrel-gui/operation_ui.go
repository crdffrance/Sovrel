package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"reflect"
	"slices"
	"strings"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
	"sovrel.local/sovrel/internal/app"
	"sovrel.local/sovrel/internal/engine"
	"sovrel.local/sovrel/internal/maint"
	"sovrel.local/sovrel/internal/store"
	"sovrel.local/sovrel/internal/vault"
)

const activityPreference = "desktop.recentOperations"
const activityLimit = 60
const needsAttentionOutcome = "Needs attention"

type activityResult struct {
	When      time.Time `json:"when"`
	Plan      string    `json:"plan"`
	Operation string    `json:"operation"`
	Outcome   string    `json:"outcome"`
	Detail    string    `json:"detail,omitempty"`
	PlanID    string    `json:"plan_id,omitempty"`
}

func decodeActivity(value string, results *[]activityResult) error {
	if value == "" {
		return nil
	}
	return json.Unmarshal([]byte(value), results)
}

func (u *desktopUI) operationBanner() fyne.CanvasObject {
	u.operationTitle = title("")
	u.progressText = newOutcomeLabel(readout(), theme.ColorNameForeground)
	u.transferText = readout()
	u.transferText.Hide()
	u.progress = u.bar(false)
	u.progress.Hide()
	u.indeterminate = u.bar(true)
	u.indeterminate.Hide()
	u.cancelButton = widget.NewButton(tr("Cancel"), u.requestOperationCancel)
	u.operationDetails = widget.NewButtonWithIcon(tr("Activity"), theme.ListIcon(), func() { u.tabs.SelectIndex(activityView) })
	u.operationDetails.Importance = widget.LowImportance
	u.dismissOperation = widget.NewButton(tr("Dismiss"), func() {
		u.operationPanel.Hide()
		u.status.SetText("")
		u.setManualAttention(false)
		u.shell.Refresh()
	})
	u.dismissOperation.Hide()
	u.fx.manual = newSpeedChart()
	u.fx.phaseIcon = widget.NewIcon(theme.MediaPlayIcon())
	lead := container.NewBorder(nil, nil, u.fx.phaseIcon, u.progress.percentage(), u.operationTitle)
	u.operationPanel = card(container.NewVBox(
		container.NewBorder(nil, nil, nil, container.NewCenter(container.NewHBox(u.cancelButton, u.operationDetails, u.dismissOperation)), container.NewVBox(lead, u.fx.phaseEnter.wrap(u.progressText.view), u.transferText)),
		progressTrack(u.progress, u.indeterminate), u.fx.manual.view,
	))
	u.operationPanel.Hide()
	return u.operationPanel
}

// Keep one progress banner so the same progress and cancel control follow
// a restore when the user changes tabs.
func (u *desktopUI) placeOperationBanner() {
	from, to := u.restore.footer, u.operationHeader
	if u.restoreOperation && u.tabs.SelectedIndex() == restoreView {
		from, to = to, from
	}
	if slices.Contains(from.Objects, fyne.CanvasObject(u.operationPanel)) {
		from.Remove(u.operationPanel)
		to.Add(u.operationPanel)
		u.shell.Refresh()
	}
}

func (u *desktopUI) requestOperationCancel() {
	if u.cancelRequested {
		return
	}
	if u.backupCancel != nil {
		u.backupCancel()
	} else if _, err := u.service.CancelOperation(); err != nil {
		u.status.SetText(err.Error())
		return
	}
	u.cancelRequested = true
	u.progressText.SetText(tr("Cancelling safely…"))
	u.showTransfer("")
	u.cancelButton.Disable()
	u.log(cancellationMessage)
	if u.tray != nil {
		u.tray.refresh()
	}
	u.shell.Refresh()
}

func (u *desktopUI) startBackup() {
	if u.busy || u.wizard != nil || u.recoveryWizard != nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	u.backupCancel = cancel
	u.action("Backup", func() (string, error) {
		defer cancel()
		return u.service.backupNow(ctx)
	})
}

func actionFailureHint(label string, err error) string {
	if label == installUpdateAction || label == rollbackUpdateAction {
		return tr("%s could not finish the update. Open Activity for details.", productName)
	}
	var networkError *net.OpError
	var requestError *url.Error
	var apiError interface{ ErrorCode() string }
	switch {
	case errors.Is(err, maint.ErrDrillMissing) && errors.Is(err, maint.ErrDrillPartial):
		return tr("Some sources have no restore point or only a partial one. Check Activity and back them up again.")
	case errors.Is(err, maint.ErrDrillMissing):
		return tr("A source has no restore point here. Check the destination and run a backup.")
	case errors.Is(err, maint.ErrDrillPartial):
		return tr("The latest restore point is incomplete. Review the omitted files in Restore and back up again.")
	case errors.Is(err, app.ErrDesktopRecoveryKit), errors.Is(err, app.ErrDesktopRecoveryNotFound),
		errors.Is(err, vault.ErrPhraseRecoveryUnavailable), errors.Is(err, vault.ErrRecoveryMismatch),
		errors.Is(err, vault.ErrRecoveryPrivateKey), errors.Is(err, vault.ErrRecoveryFingerprint), errors.Is(err, vault.ErrRecoveryEnvelope):
		return recoveryHelp(err, true)
	case errors.Is(err, app.ErrRepositoryBusy):
		return tr("Another operation is using this repository. Try again when it finishes.")
	case errors.Is(err, store.ErrSMBHostNotFound), errors.Is(err, store.ErrSMBLogon), errors.Is(err, store.ErrSMBShareNotFound):
		return destinationHelp(err)
	case errors.Is(err, engine.ErrSourceFileLocked):
		return tr("Another application locked a source file or folder. See Activity for its path, then close the application and retry.")
	case errors.Is(err, engine.ErrUnsupportedSourceType):
		return tr("A source contains an unsupported file type. Open Activity for the path to exclude from the backup.")
	case errors.As(err, &apiError):
		return destinationHelp(err)
	case errors.As(err, &networkError), errors.As(err, &requestError), errors.Is(err, context.DeadlineExceeded):
		return tr("The destination could not be reached. Check the connection and try again.")
	case errors.Is(err, os.ErrPermission):
		return tr("Access was denied. Check the folder or destination permissions.")
	case errors.Is(err, os.ErrNotExist):
		return tr("A required file or folder is missing. Check the source and destination.")
	case label == "Restore":
		return tr("The restore could not finish. Open Activity for details.")
	default:
		return tr("Open Activity for the error and try again after fixing it.")
	}
}

func (u *desktopUI) activityPage() fyne.CanvasObject {
	u.activityLog, u.activityDetail = readout(), readout()
	u.activityDetail.SetText(tr("Select an operation to see its result."))
	detailTitle := newOutcomeLabel(title(tr("Operation details")), theme.ColorNameForeground)
	detailMeta := caption("")
	detailTitle.SizeName = theme.SizeNameSubHeadingText
	detailMetadata := accentLabel(detailMeta, mutedTextColor)
	detailMetadata.Hide()
	openPlan := widget.NewButton(tr("Open plan"), nil)
	openPlan.Hide()
	reviewRestore := widget.NewButton(tr("Review restore points"), nil)
	reviewRestore.Hide()
	u.activityList = widget.NewList(func() int { return len(u.results) },
		func() fyne.CanvasObject { return newSummaryRow() },
		func(index int, object fyne.CanvasObject) {
			event := u.results[index]
			object.(*summaryRow).setOutcome(tr(event.Operation)+" · "+tr(event.Outcome), strings.Join(nonEmpty(dateTime(event.When), event.Plan), " · "), event.Outcome)
		},
	)
	u.activityList.OnSelected = func(index int) {
		event := u.results[index]
		detailTitle.setOutcome(tr(event.Operation)+" · "+tr(event.Outcome), event.Outcome)
		detailMeta.SetText(strings.Join(nonEmpty(dateTime(event.When), event.Plan), " · "))
		detailMetadata.Show()
		u.activityDetail.SetText(event.Detail)
		openPlan.Hide()
		reviewRestore.Hide()
		if event.PlanID != "" {
			openPlan.OnTapped = func() {
				if u.busy {
					return
				}
				u.selectPlan(event.PlanID)
				u.tabs.SelectIndex(plansView)
			}
			openPlan.Show()
			if event.Outcome == "Partial" {
				reviewRestore.OnTapped = func() {
					if u.busy {
						return
					}
					u.selectPlan(event.PlanID)
					u.tabs.SelectIndex(restoreView)
				}
				reviewRestore.Show()
			}
		}
	}
	details := container.NewVScroll(container.NewVBox(detailTitle.view, detailMetadata, container.NewHBox(openPlan, reviewRestore), u.activityDetail,
		widget.NewAccordion(widget.NewAccordionItem(tr("Session log"), u.activityLog))))
	body := container.NewHSplit(card(u.activityList), card(details))
	body.SetOffset(0.43)
	copyFeedback := caption("")
	u.copyLogsButton = widget.NewButtonWithIcon(tr("Copy logs"), theme.ContentCopyIcon(), func() {
		u.app.Clipboard().SetContent(u.activityReport())
		copyFeedback.SetText(tr("Logs copied"))
	})
	u.copyLogsButton.Importance = widget.LowImportance
	if len(u.results) == 0 && u.sessionLog.Len() == 0 {
		u.copyLogsButton.Disable()
	}
	heading := container.NewBorder(nil, nil, nil, container.NewHBox(copyFeedback, u.copyLogsButton), headline(tr("Recent operations")))
	return container.NewPadded(container.NewBorder(heading, nil, nil, nil, body))
}

func (u *desktopUI) recordActivity(event activityResult) {
	if slices.ContainsFunc(u.results, func(record activityResult) bool {
		return record.PlanID == event.PlanID && record.Operation == event.Operation && record.When.Equal(event.When)
	}) {
		return
	}
	if len(u.results) == activityLimit && event.When.Before(u.results[len(u.results)-1].When) {
		return
	}
	u.results = append([]activityResult{event}, u.results...)
	slices.SortStableFunc(u.results, func(a, b activityResult) int { return b.When.Compare(a.When) })
	if len(u.results) > activityLimit {
		u.results = u.results[:activityLimit]
	}
	if data, err := json.Marshal(u.results); err == nil {
		u.app.Preferences().SetString(activityPreference, string(data))
	}
	u.copyLogsButton.Enable()
	u.activityList.UnselectAll()
	u.activityList.Refresh()
	u.activityList.Select(0)
}

func (u *desktopUI) onAgentStatus(plan app.Plan, data app.DesktopPlanState) {
	u.dispatch(func() {
		for _, task := range []struct {
			label, id, problem string
			attempt, success   time.Time
		}{
			{"Scheduled backup", "backup", data.BackupError, data.LastAttempt, data.LastScheduledSuccess},
			{"Scheduled verification", "verify", data.VerifyError, data.LastVerify, data.VerifySuccess},
			{"Scheduled retention", "prune", data.PruneError, data.LastPrune, data.PruneSuccess},
		} {
			if task.id == data.ActiveTask || task.attempt.IsZero() {
				continue
			}
			event := activityResult{Plan: displayPlan(plan.Name, data.DisplayName), PlanID: plan.Name, Operation: task.label}
			switch {
			case !task.success.Before(task.attempt):
				event.When, event.Outcome = task.success, "Completed"
				if task.id == "backup" && data.SkippedLockedFiles+data.SkippedSourceEntries > 0 {
					if informativeOmissions(data) {
						event.Detail = omissionSuccess(data.SkippedSourceEntries)
					} else {
						event.Outcome = "Partial"
						event.Detail = (app.PartialBackupError{SkippedLockedFiles: data.SkippedLockedFiles, SkippedSourceEntries: data.SkippedSourceEntries}).Error()
					}
				}
			case !data.AgentRunning && task.problem == "":
				continue
			case task.problem != "":
				event.When, event.Outcome, event.Detail = task.attempt, needsAttentionOutcome, task.problem
			default:
				continue
			}
			if plan.Config == u.overview.Config && u.overview.ActiveTask == task.id && data.ActiveTask != task.id && event.Outcome == "Completed" {
				u.showResult(event, "")
			}
			u.recordActivity(event)
		}
		if u.tray != nil && !u.busy && data.ActiveTask == "backup" && data.BackupProgress != nil {
			u.tray.setDetail(displayPlan(plan.Name, data.DisplayName), data.BackupProgress.Operation(), data.BackupProgress.Speed.At(time.Now()), time.Now())
		}
		changedPlan := false
		problem := agentProblemText(data)
		for i := range u.lastPlans {
			if u.lastPlans[i].Name == plan.Name {
				info := &u.lastPlans[i]
				changedPlan = (info.LastError == "") != (problem == "") || info.Schedule != data.BackupInterval ||
					info.Running != data.AgentRunning || !info.NextBackup.Equal(data.NextBackup)
				info.LastError, info.Schedule, info.Running = problem, data.BackupInterval, data.AgentRunning
				info.NextBackup, info.LastSuccess = data.NextBackup, data.LastSuccess
				break
			}
		}
		if plan.Name == u.overview.Plan && plan.Config == u.overview.Config && !u.overview.NeedsSetup {
			if data.LastSuccess.After(u.overview.LastSuccess) {
				u.restore.loaded = false
			}
			previous := u.overview.DesktopPlanState
			u.overview.DesktopPlanState = data
			previous.BackupProgress, data.BackupProgress = nil, nil
			if changedPlan || !reflect.DeepEqual(previous, data) {
				u.renderOverview(u.overview)
			} else {
				u.renderScheduledBackup(u.overview.DesktopPlanState)
			}
		} else if changedPlan {
			u.renderPlans(u.lastPlans)
		}
	})
}

func (u *desktopUI) log(line string) {
	if line == "" || u.activityLog == nil {
		return
	}
	now := time.Now()
	fmt.Fprintf(&u.sessionLog, "%s  %s\n", now.Format(time.RFC3339), line)
	if extra := u.sessionLog.Len() - maxSessionLog; extra > 0 {
		u.sessionLog.Next(extra)
		u.sessionLogTrimmed = true
	}
	u.copyLogsButton.Enable()
	old := u.activityLog.Text
	if len(old) > 32<<10 {
		old = old[:32<<10]
	}
	u.activityLog.SetText(now.Format("15:04:05") + "  " + line + "\n" + old)
}

func (u *desktopUI) onOperationLine(line string) {
	u.dispatch(func() {
		u.log(cleanOperationLine(line))
		if u.busy && !u.cancelRequested && strings.Contains(line, "Connection interrupted. Reconnecting and retrying") {
			u.progressText.setOutcome(tr("Reconnecting…"), "Partial")
			u.fx.lastStep = ""
			u.fx.phaseIcon.SetResource(theme.ViewRefreshIcon())
			u.updateTaskbar(0, false, true)
			u.showTransfer("")
			setProgressBar(u.progress, u.indeterminate, 0, false)
			if u.tray != nil {
				u.tray.retrying = true
				u.tray.refresh()
			}
		}
	})
}

func (u *desktopUI) onOperationProgress(progress app.OperationProgress) {
	now := time.Now()
	u.dispatch(func() {
		if !u.busy {
			return
		}
		if progress.Notice != "" {
			u.log(progress.Notice)
			return
		}
		if progress.Snapshot.ID != "" {
			u.savedPoints++
			u.fx.completeFiles += progress.Stats.Files
			u.fx.completeBytes += progress.Stats.ProcessedBytes
			u.fx.reusedBytes += progress.Stats.ReusedBytes
			config := u.operationConfig
			if progress.Snapshot.Created.After(u.latest[config].Created) {
				u.latest[config] = progress.Snapshot
				u.latestObserved[config] = true
			}
			if progress.Snapshot.OmittedEntries() == 0 && progress.Snapshot.Created.After(u.lastComplete[config]) {
				u.lastComplete[config] = progress.Snapshot.Created
			}
		}
		if u.cancelRequested {
			return
		}
		u.presentProgress(progress, now)
	})
}

func (u *desktopUI) presentProgress(progress app.OperationProgress, now time.Time) {
	if u.tray != nil && u.tray.retrying {
		u.tray.retrying = false
		u.tray.refresh()
	}
	text, fraction, known := progressPresentation(progress)
	if key := string(progress.Phase) + "\x00" + progress.Job; key != u.fx.lastStep {
		u.fx.lastStep = key
		if u.fx.currentAction == "Test my restore" {
			u.log(tr("Test my restore") + " · " + text)
		}
		icon := theme.MediaPlayIcon()
		switch progress.Phase {
		case app.PhaseConnect, app.PhaseCache:
			icon = theme.StorageIcon()
		case app.PhasePrepare:
			icon = theme.FolderOpenIcon()
		case app.PhaseRestore:
			icon = theme.DownloadIcon()
		case app.PhaseBackup:
			icon = theme.UploadIcon()
		case app.PhaseSaved:
			icon = theme.ConfirmIcon()
		case app.PhaseCommit:
			icon = theme.DocumentSaveIcon()
		case app.PhaseVerify, app.PhaseRestoreCheck:
			icon = theme.SearchIcon()
		case app.PhaseCleanup:
			icon = theme.DeleteIcon()
		}
		u.fx.phaseIcon.SetResource(icon)
		u.fx.phaseEnter.play(u)
	}
	u.progressText.SetText(text)
	if progress.Phase == app.PhaseRestore {
		u.fx.completeFiles = progress.Done
		u.fx.completeBytes = progress.BytesDone
	}
	u.transfer.Update(progress, now)
	rate := u.transfer.Speed().At(now)
	u.showTransfer(transferDetails(progress, u.transfer.Speed(), now))
	u.fx.manual.update(progress, now, rate, true)
	u.updateTaskbar(fraction, known, true)
	if u.tray != nil {
		u.tray.setDetail(u.operationPlan, progress, rate, now)
	}
	setProgressBar(u.progress, u.indeterminate, fraction, known)
}

func setProgressBar(bar *motionBar, waiting *motionBar, fraction float64, known bool) {
	if known {
		waiting.Hide()
		bar.SetValue(fraction)
		bar.Show()
	} else {
		bar.Hide()
		waiting.Show()
	}
}

func (u *desktopUI) showTransfer(text string) {
	visible := text != ""
	wasVisible := !u.transferText.Hidden
	if visible {
		u.transferText.SetText(text)
		u.transferText.Show()
	} else {
		u.transferText.Hide()
	}
	if visible != wasVisible {
		u.shell.Refresh()
	}
}

func (u *desktopUI) watchTransfer(finished <-chan struct{}) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-finished:
			return
		case <-ticker.C:
			u.dispatch(func() {
				select {
				case <-finished:
					return
				default:
					now := time.Now()
					if u.fx.manual.phase != "" && u.transfer.Speed().At(now) == 0 && !u.fx.manual.view.Hidden {
						u.fx.manual.plot(now, 0)
						u.fx.manual.details.SetText("")
					}
					if !u.transferText.Hidden && u.transfer.Speed().At(now) == 0 {
						u.showTransfer("")
					}
				}
			})
		}
	}
}

func progressPresentation(progress app.OperationProgress) (string, float64, bool) {
	text := tr(string(progress.Phase))
	done, total := progress.Done, progress.Total
	if progress.Job != "" {
		text += " · " + snapshotJobLabel(progress.Job, nil)
	}
	switch progress.Phase {
	case app.PhaseBackup, app.PhaseSaved:
		if n := progress.Stats.SQLExportedBytes; n > 0 {
			text += " · " + tr("SQL export %s", displayBytes(n))
		} else {
			text += " · " + countLabel(progress.Stats.Files, "file") + " · " + displayBytes(progress.Stats.ProcessedBytes)
		}
		if progress.Estimated && progress.Total > 0 {
			text += " " + tr("of about %s", displayBytes(progress.Total))
		}
		if progress.Stats.UploadedBytes > 0 {
			text += " · " + tr("%s uploaded", displayBytes(progress.Stats.UploadedBytes))
		}
	case app.PhaseRestoreCheck, app.PhaseCache:
		if total > 0 {
			text += fmt.Sprintf(" · %d / %d", done, total)
		}
	case app.PhaseRestore, app.PhaseVerify:
		if progress.Total > 0 {
			unit := "file"
			if progress.Phase == app.PhaseVerify {
				unit = "pack"
			}
			text += fmt.Sprintf(" · %d / %s", progress.Done, countLabel(progress.Total, unit))
		}
		if progress.Phase == app.PhaseRestore && progress.BytesTotal > 0 {
			done, total = progress.BytesDone, progress.BytesTotal
			text += " · " + displayBytes(done) + " / " + displayBytes(total)
		}
	}
	if total <= 0 {
		return text, 0, false
	}
	// Completing a measurable phase does not imply the operation has succeeded.
	fraction := min(0.99, max(0, float64(done)/float64(total)))
	return text, fraction, true
}

func (u *desktopUI) action(label string, operation func() (string, error)) {
	u.actionWithCompletion(label, operation, nil)
}

func (u *desktopUI) actionWithCompletion(label string, operation func() (string, error), success func()) {
	u.actionForPlan(label, u.service.selectedPlan(), "", operation, success)
}

func (u *desktopUI) actionForPlan(label, planID, planLabel string, operation func() (string, error), success func()) {
	if u.busy || u.wizard != nil || u.recoveryWizard != nil {
		return
	}
	u.fx.notice.hide()
	u.fx.manual.reset()
	u.fx.completeFiles, u.fx.completeBytes, u.fx.reusedBytes = 0, 0, 0
	u.fx.started = time.Now()
	u.fx.lastStep = ""
	u.fx.phaseIcon.SetResource(theme.MediaPlayIcon())
	u.fx.currentAction = label
	u.busy, u.cancelRequested = true, false
	u.restoreOperation = label == "Restore"
	if u.restoreOperation {
		u.restore.openResult.Hide()
		u.restore.openResult.OnTapped = nil
		u.restore.replaySQL.Hide()
		u.restore.form.Hide()
	}
	u.placeOperationBanner()
	u.savedPoints = 0
	u.operationPlanID = planID
	u.operationConfig, _ = app.PlanConfigPath(app.DefaultConfigPath(), planID)
	if planLabel == "" && planID == u.overview.Plan {
		planLabel = u.overview.DisplayName
	}
	u.operationPlan = displayPlan(planID, planLabel)
	if label == "Backup" {
		u.setManualTrayBackup(true)
	}
	if label == "Restore" && u.restore.history.FromReplica {
		u.operationPlan = tr("Second copy")
		u.operationPlanID, u.operationConfig = "", u.restore.history.ConfigPath
	}
	if label == "Restore" && u.restore.recovery != nil {
		u.operationPlan = tr("Restore from an existing backup")
		u.operationPlanID, u.operationConfig = "", ""
	}
	if u.tray != nil {
		u.tray.setOperation(label)
	}
	u.refreshID++
	if u.healthCancel != nil {
		u.healthCancel()
	}
	u.newPlanButton.Disable()
	u.offlineButton.Disable()
	u.renderOverview(u.overview)
	u.restore.updateButtons()
	u.operationTitle.SetText(tr(label) + " · " + u.operationPlan)
	u.dismissOperation.Hide()
	u.progressText.SetText(tr("Preparing…"))
	u.transfer = app.TransferRate{}
	u.showTransfer("")
	u.progress.Hide()
	u.indeterminate.Show()
	u.indeterminate.Start()
	switch label {
	case "Backup", "Restore", "Test my restore", "Mount read-only", "Prepare SQL", quickVerification, fullVerification, "Retention preview", "Retention cleanup", "Sync replica":
		u.cancelButton.Show()
		u.cancelButton.Enable()
	default:
		u.cancelButton.Hide()
	}
	u.operationPanel.Show()
	u.status.SetText("")
	u.shell.Refresh()
	finished := make(chan struct{})
	if label == "Backup" || label == "Restore" {
		go u.watchTransfer(finished)
	}
	go func() {
		result, err := operation()
		close(finished)
		u.dispatch(func() { u.finishAction(label, result, err, success) })
	}()
}

func (u *desktopUI) finishAction(label, result string, err error, success func()) {
	updating := label == installUpdateAction || label == rollbackUpdateAction
	if updating && err == nil && success != nil {
		u.updateText.SetText(result)
		u.progressText.SetText(result)
		success()
		return
	}
	u.busy = false
	u.restore.form.Show()
	u.fx.currentAction = ""
	if u.tray != nil && u.tray.retrying {
		u.tray.retrying = false
	}
	if err != nil {
		u.fx.phaseIcon.SetResource(theme.WarningIcon())
	}
	u.updateTaskbar(0, false, false)
	if u.tray != nil {
		u.tray.setOperation("")
	}
	u.fx.manual.reset()
	if label == "Backup" {
		u.backupCancel = nil
		u.setManualTrayBackup(false)
	}
	u.cancelButton.Hide()
	u.indeterminate.Stop()
	u.indeterminate.Hide()
	u.progress.Hide()
	u.showTransfer("")
	u.newPlanButton.Enable()
	u.offlineButton.Enable()
	entry := activityResult{When: time.Now(), Plan: u.operationPlan, PlanID: u.operationPlanID, Operation: label, Outcome: "Completed"}
	partial, partialBackup := err.(app.PartialBackupError)
	partialFiles, partialRestore := err.(maint.PartialRestoreError)
	switch {
	case label == "Backup" && partialBackup && partial.Informational():
		entry.Detail = omissionSuccess(partial.OmittedEntries()) + " · " + tr("Open Restore to see the omissions.")
		_ = u.service.notifyFor("backup-success", "Backup completed", entry.Plan+" · "+entry.Detail)
		u.operationPanel.Hide()
		u.status.SetText(entry.Detail)
		if success != nil {
			success()
		}
		err = nil
	case err == nil:
		entry.Detail = friendlyOperationResult(result)
		if label == "Backup" {
			if u.savedPoints > 0 {
				entry.Detail = tr("%s saved", countLabel(int64(u.savedPoints), "restore point"))
			}
			_ = u.service.notifyFor("backup-success", "Backup completed", entry.Plan+" · "+tr("New restore point saved."))
		}
		u.operationPanel.Hide()
		u.status.SetText(tr("%s completed", tr(label)))
		if success != nil {
			success()
		}
	case errors.Is(err, context.Canceled) && (u.cancelRequested || updating):
		entry.Outcome = "Cancelled"
		entry.Detail = tr("%s stopped the operation.", productName)
	case partialBackup:
		entry.Outcome, entry.Detail = "Partial", partial.Error()
	case partialRestore:
		entry.Outcome, entry.Detail = "Partial", partialFiles.Error()
		if success != nil {
			success()
		}
	default:
		entry.Outcome = needsAttentionOutcome
		entry.Detail = app.DesktopErrorMessage(u.operationConfig, err)
		if label == "Test my restore" && errors.Is(err, vault.ErrRecoveryMismatch) {
			entry.Detail = recoveryHelp(err, true) + "\n" + entry.Detail
		}
		if updating {
			_ = u.service.notifyFor("update", "Update failed", "See Activity for details.")
		}
	}
	if err != nil {
		if updating {
			if entry.Outcome == "Cancelled" {
				u.updateText.SetText(tr("Update cancelled."))
			} else {
				u.updateText.SetText(tr("Update failed. Open Activity for details."))
			}
		}
		if u.savedPoints != 0 && !partialBackup {
			entry.Detail = tr("%s saved before the operation stopped.", countLabel(int64(u.savedPoints), "restore point")) + "\n" + entry.Detail
		}
		body := actionFailureHint(label, err)
		if entry.Outcome == "Cancelled" {
			body = tr("%s stopped the operation.", productName)
		}
		if partialBackup {
			body = tr("%s omitted when this point was saved.", countLabel(partial.OmittedEntries(), "source entry")) + " " + tr("Open Restore to see the omissions.")
			entry.Detail = body
		} else if partialRestore {
			var warnings []string
			if partialFiles.OmittedLinks > 0 {
				warnings = append(warnings, fmt.Sprintf("%s · %d", tr("Symbolic links skipped"), partialFiles.OmittedLinks))
			}
			if partialFiles.OmittedMetadata > 0 {
				warnings = append(warnings, fmt.Sprintf("%s · %d", tr("Metadata skipped"), partialFiles.OmittedMetadata))
			}
			entry.Detail = strings.Join(warnings, " · ")
			body = entry.Detail + " " + tr("Open Activity for details.")
		} else if u.savedPoints != 0 {
			body = tr("%s saved", countLabel(int64(u.savedPoints), "restore point")) + ". " + body
		}
		u.progressText.setOutcome(tr(entry.Outcome)+" · "+body, entry.Outcome)
		u.dismissOperation.Show()
		u.status.setOutcome(tr(label)+" · "+tr(entry.Outcome), entry.Outcome)
	}
	u.shell.Refresh()
	u.setManualAttention(entry.Outcome == needsAttentionOutcome)
	// Diagnostics are also available in the session log at full length.
	if len(entry.Detail) > 1000 {
		entry.Detail = strings.ToValidUTF8(entry.Detail[:1000], "") + "…"
	}
	u.recordActivity(entry)
	if err == nil && (label == "Backup" || label == "Restore" || label == fullVerification || label == quickVerification || label == "Retention cleanup") {
		u.showResult(entry, u.resultSummary())
	}
	if label == "Backup" || label == "Retention cleanup" {
		u.restore.loaded = false
	}
	u.renderOverview(u.overview)
	u.restore.updateButtons()
	u.refresh()
	u.maybeInstallUpdate()
}
