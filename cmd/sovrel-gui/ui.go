package main

import (
	"bytes"
	"context"
	"fmt"
	"sync/atomic"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
	"sovrel.local/sovrel/internal/app"
	"sovrel.local/sovrel/internal/maint"
	"sovrel.local/sovrel/internal/model"
)

const productName = "CRDF Sovrel"

const (
	plansView = iota
	restoreView
	activityView
)

type desktopUI struct {
	pendingSource                 string
	pendingNewPlan                bool
	privacy                       privacyScreen
	policyReader                  func() (string, error)
	fx                            visualState
	app                           fyne.App
	window                        fyne.Window
	service                       *Service
	setDockIcon                   func(bool) error
	dispatch                      func(func())
	shell                         *fyne.Container
	tabs                          *container.AppTabs
	preferences                   *container.AppTabs
	updateText                    *widget.Label
	updateInstall, updateRollback *widget.Button
	updateNotice                  *widget.Button
	checkingUpdate                atomic.Bool
	availableUpdate               UpdateInfo
	updateChannel                 string
	agentStateKnown               bool
	startingScheduleAgent         bool
	agentTaskActive, windowHidden bool
	tray                          *backupTray
	stopTrayGuard                 context.CancelFunc

	planRows        *fyne.Container
	recentDays      *fyne.Container
	advancedInfo    *widget.Label
	drillButton     *widget.Button
	overview        Overview
	lastPlans       []app.PlanInfo
	health          maint.VerificationStatus
	healthKnown     bool
	healthError     string
	healthCancel    context.CancelFunc
	latest          map[string]model.Snapshot
	lastComplete    map[string]time.Time
	latestObserved  map[string]bool
	historyLoadedAt map[string]time.Time
	refreshID       uint64

	newPlanButton, offlineButton                                   *widget.Button
	firstPlanButton                                                *widget.Button
	planTitle, destination, sourceCount                            *widget.Label
	lastBackup, lastCompleteBackup, nextBackup, integrity          *widget.Label
	latestBackupHeading                                            *widget.Label
	protectionDetail                                               *widget.Label
	protectionStatus                                               *widget.Label
	backupButton, restorePlanButton, editPlanButton, fixPlanButton *widget.Button
	quickVerifyButton, fullVerifyButton, startAgentButton          *widget.Button
	scheduledPanel                                                 *fyne.Container
	scheduledPhase, scheduledSpeed                                 *widget.Label
	scheduledProgress                                              *motionBar
	scheduledWaiting                                               *motionBar
	offline, firstPlan, planSummary                                *fyne.Container
	wizard                                                         *setupWizard
	recoveryWizard                                                 *recoveryWizard
	restore                                                        *restoreViewState

	status                          *outcomeLabel
	progress                        *motionBar
	indeterminate                   *motionBar
	progressText                    *outcomeLabel
	transferText                    *widget.Label
	transfer                        app.TransferRate
	operationPanel, operationHeader *fyne.Container
	restoreOperation                bool
	operationTitle                  *widget.Label
	cancelButton, operationDetails  *widget.Button
	dismissOperation                *widget.Button
	busy, cancelRequested           bool
	backupCancel                    context.CancelFunc
	savedPoints                     int
	operationPlan                   string
	operationPlanID                 string
	operationConfig                 string
	activityLog, activityDetail     *widget.Label
	activityList                    *widget.List
	copyLogsButton                  *widget.Button
	sessionLog                      bytes.Buffer
	sessionLogTrimmed               bool
	results                         []activityResult
}

func newDesktopUI(a fyne.App, window fyne.Window) *desktopUI {
	ui := &desktopUI{
		app: a, window: window, service: &Service{}, dispatch: fyne.Do, latest: make(map[string]model.Snapshot), lastComplete: make(map[string]time.Time),
		latestObserved: make(map[string]bool), historyLoadedAt: make(map[string]time.Time),
	}
	ui.window = &privateWindow{window, &privateCanvas{window.Canvas(), &ui.privacy}}
	ui.fx.choice = motionPreference(a.Preferences())
	ui.fx.bars = make(map[*motionBar]bool)
	ui.service.setNotificationOptions(loadDesktopPreferences(a.Preferences()).notificationOptions())
	_ = decodeActivity(a.Preferences().String(activityPreference), &ui.results)
	return ui
}

func field(value string) *widget.Entry {
	entry := widget.NewEntry()
	entry.SetText(value)
	return entry
}

func password() *widget.Entry { return widget.NewPasswordEntry() }

func readout() *widget.Label {
	label := widget.NewLabel("")
	label.Wrapping = fyne.TextWrapWord
	return label
}

func title(text string) *widget.Label {
	return widget.NewLabelWithStyle(text, fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
}

func headline(text string) *widget.Label {
	label := title(text)
	label.SizeName = theme.SizeNameHeadingText
	label.Wrapping = fyne.TextWrapWord
	return label
}

func formItem(label string, object fyne.CanvasObject) *widget.FormItem {
	return widget.NewFormItem(label, object)
}

func section(label string, body fyne.CanvasObject) fyne.CanvasObject {
	return container.NewVBox(title(label), body, widget.NewSeparator())
}

func (u *desktopUI) content() fyne.CanvasObject {
	u.status = newOutcomeLabel(caption(""), mutedTextColor)
	u.updateText = readout()
	u.updateText.SetText(tr("Check for a newer signed release."))
	u.preferences = u.preferencesPage()
	plans := u.plansPage()
	restore := u.restorePage()
	activity := u.activityPage()
	u.tabs = container.NewAppTabs(
		container.NewTabItemWithIcon(tr("Plans"), theme.FolderIcon(), plans),
		container.NewTabItemWithIcon(tr("Restore"), theme.HistoryIcon(), restore),
		container.NewTabItemWithIcon(tr("Activity"), theme.ListIcon(), activity),
	)
	u.tabs.OnSelected = func(tab *container.TabItem) {
		if u.fx.notice != nil {
			u.fx.notice.hide()
		}
		u.placeOperationBanner()
		u.syncMotion()
		if tab != u.tabs.Items[restoreView] {
			u.restore.cancelReads()
		}
		switch tab {
		case u.tabs.Items[plansView]:
			if !u.busy {
				u.refresh()
			}
		case u.tabs.Items[restoreView]:
			u.restore.ensureHistory()
		}
	}
	brand := container.NewHBox(widget.NewIcon(fyne.NewStaticResource("sovrel.png", appIcon())), title(productName))
	about := widget.NewButtonWithIcon(tr("About"), theme.InfoIcon(), u.about)
	about.Importance = widget.LowImportance
	settings := widget.NewButtonWithIcon(tr("Settings"), theme.SettingsIcon(), u.showPreferences)
	settings.Importance = widget.LowImportance
	u.updateNotice = widget.NewButtonWithIcon(tr("Update available"), theme.DownloadIcon(), func() {
		u.preferences.SelectIndex(2)
		u.showPreferences()
	})
	u.updateNotice.Hide()
	header := surface(inset(container.NewBorder(nil, nil, brand, container.NewHBox(u.updateNotice, about, settings)), 5, 12), surfaceColor, 12, true)
	u.operationHeader = container.NewVBox(header, u.operationBanner())
	u.shell = container.NewBorder(u.operationHeader, u.status.view, nil, nil, u.tabs)
	return container.NewStack(container.NewPadded(u.shell), u.resultLayer())
}

func (u *desktopUI) showPreferences() {
	box := dialog.NewCustom(tr("Settings"), tr("Done"), u.preferences, u.window)
	box.SetOnClosed(u.maybeInstallUpdate)
	size := u.window.Canvas().Size()
	box.Resize(fyne.NewSize(min(size.Width-44, 660), min(size.Height-50, 500)))
	box.Show()
}

func (u *desktopUI) chooseFolder(selected func(string)) {
	chooser := dialog.NewFolderOpen(func(uri fyne.ListableURI, err error) {
		if err != nil {
			u.message(tr("Choose folder"), err)
		} else if uri != nil {
			selected(uri.Path())
		}
	}, u.window)
	chooser.SetTitleText(tr("Choose folder"))
	chooser.SetConfirmText(tr("Open"))
	chooser.SetDismissText(tr("Cancel"))
	chooser.Show()
}

func (u *desktopUI) message(label string, err error) {
	if err != nil {
		u.log(label + " · " + err.Error())
		failure := dialog.NewError(err, u.window)
		failure.SetDismissText(tr("Close"))
		failure.Show()
	}
}

func (u *desktopUI) refresh() {
	if u.busy {
		return
	}
	u.refreshID++
	requestID := u.refreshID
	if u.healthCancel != nil {
		u.healthCancel()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	u.healthCancel = cancel
	go func() {
		plans, planErr := u.service.PlanInfo()
		data := u.service.Overview()
		u.dispatch(func() {
			if requestID != u.refreshID || u.busy {
				return
			}
			if planErr != nil {
				u.status.SetText(tr("Could not read the backup plans · %s", planErr.Error()))
			} else {
				u.lastPlans = plans
			}
			u.renderOverview(data)
			if u.tabs.SelectedIndex() == restoreView && u.restore.recovery == nil {
				u.restore.ensureHistory()
			}
		})
		defer cancel()
		if data.NeedsSetup || data.Config == "" {
			return
		}
		health, err := u.service.Health(ctx, data.Config)
		u.dispatch(func() {
			if requestID != u.refreshID || u.busy {
				return
			}
			u.health, u.healthKnown = health, err == nil
			u.healthError = ""
			if err != nil {
				detail := app.DesktopErrorMessage(data.Config, err)
				u.healthError = actionFailureHint("Connect", err)
				u.log("Destination · " + detail)
			}
			u.renderOverview(u.overview)
		})
		if err == nil {
			// Local activity does not distinguish the last complete point from
			// a partial one. Read repository history once for that distinction.
			u.dispatch(func() {
				if requestID == u.refreshID && (!u.latestObserved[data.Config] || data.LastSuccess.After(u.historyLoadedAt[data.Config])) && !u.busy {
					u.lookupLatest(data)
				}
			})
		}
	}()
}

func (u *desktopUI) lookupLatest(data Overview) {
	u.latestObserved[data.Config] = true
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	go func() {
		defer cancel()
		points, err := (app.DesktopHistory{ConfigPath: data.Config}).Snapshots(ctx)
		u.dispatch(func() {
			if err != nil {
				// A failed read is retried when the user requests a refresh.
				delete(u.latestObserved, data.Config)
				return
			}
			u.historyLoadedAt[data.Config] = time.Now()
			if len(points) != 0 && points[0].Created.After(u.latest[data.Config].Created) {
				u.latest[data.Config] = points[0]
			}
			for _, point := range points {
				if point.OmittedEntries() == 0 && point.Created.After(u.lastComplete[data.Config]) {
					u.lastComplete[data.Config] = point.Created
				}
			}
			if data.Config == u.overview.Config {
				u.renderOverview(u.overview)
			}
		})
	}()
}

func (u *desktopUI) selectPlan(name string) {
	if u.busy || name == "" || name == u.service.selectedPlan() {
		return
	}
	if err := u.service.SelectPlan(name); err != nil {
		u.message(tr("Select plan"), err)
		return
	}
	u.healthKnown, u.healthError = false, ""
	u.restore.resetPlan()
	u.overview = Overview{Plan: name}
	u.renderOverview(u.overview)
	u.refresh()
}

func (u *desktopUI) backupNow() {
	if u.overview.Config == "" || u.overview.NeedsSetup || len(u.overview.Sources)+len(u.overview.Databases)+len(u.overview.Captures) == 0 {
		u.status.SetText(tr("Create a plan and add a source to back up."))
		return
	}
	if u.overview.ActiveTask == "backup" {
		u.status.SetText(tr("The background agent is already backing up this plan."))
		return
	}
	u.startBackup()
}

func dateTime(t time.Time) string {
	if t.IsZero() {
		return "—"
	}
	return shortDate(t.Local()) + t.Local().Format(", 15:04")
}

func displayPlan(name, label string) string {
	switch {
	case label != "":
		return label
	case name == "default":
		return tr("My backup")
	default:
		return name
	}
}

func countLabel(count int64, singular string) string {
	// These seven countable nouns use integer forms in the desktop catalogs.
	// Polish and Ukrainian use a separate form for 0, 5–20, 25–30, etc.
	locale := desktopMessages["@locale"]
	one := count == 1 || locale == "fr" && count == 0
	if locale == "pl" || locale == "uk" {
		tail, pair := count%10, count%100
		one = one || locale == "uk" && tail == 1 && pair != 11
		if !one && (tail < 2 || tail > 4 || pair >= 12 && pair <= 14) {
			return fmt.Sprintf("%d %s", count, tr(singular+" (many)"))
		}
	}
	if one {
		return fmt.Sprintf("%d %s", count, tr(singular))
	}
	plural := singular + "s"
	if singular == "source entry" {
		plural = "source entries"
	}
	return fmt.Sprintf("%d %s", count, tr(plural))
}
