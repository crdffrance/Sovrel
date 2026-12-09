package main

import (
	"fmt"
	"net/url"
	"os"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
	sovrelapp "sovrel.local/sovrel/internal/app"
)

var percentLine = regexp.MustCompile(`(?i)(?:backup|restore|verify|verification|prune)[^\n]*?\b(\d{1,3})%`)

const emptyActivity = "No activity yet. Backup and verification details will appear here."

type desktopUI struct {
	app                fyne.App
	window             fyne.Window
	service            *Service
	planSelect         *widget.Select
	planRows           *fyne.Container
	newPlanButton      *widget.Button
	newPlanName        *widget.Entry
	planNameRow        *widget.Form
	setupPlanHint      *widget.Label
	setupAccordion     *widget.Accordion
	settingsIntro      *widget.Card
	setupRecover       *widget.Check
	recoveryOptions    *widget.Accordion
	setupContent       *fyne.Container
	setupCards         []fyne.CanvasObject
	setupSubmit        *widget.Button
	setupAdvanced      *widget.Accordion
	tabs               *container.AppTabs
	status             *widget.Label
	progress           *widget.ProgressBar
	indeterminate      *widget.ProgressBarInfinite
	progressText       *widget.Label
	operationPanel     *widget.Card
	lastBackup         *widget.Label
	nextBackup         *widget.Label
	integrity          *widget.Label
	sourceCount        *widget.Label
	protectionCard     *widget.Card
	protectionDetail   *widget.Label
	backupButton       *widget.Button
	activity           *widget.Label
	busy               bool
	sources            *widget.Label
	folderRows         *fyne.Container
	folderPath         *widget.Entry
	databases          *widget.Label
	snapshots          *widget.Select
	snapshotIDs        map[string]string
	restoreButton      *widget.Button
	restoreDestination *widget.Entry
	statusText         *widget.Label
	agentText          *widget.Label
	agentStatus        *widget.Label
	cancelButton       *widget.Button
	updateInfo         UpdateInfo
	updateText         *widget.Label
	updateInstall      *widget.Button
	updateRollback     *widget.Button
	checkingUpdate     atomic.Bool
	scheduleBackup     *widget.SelectEntry
	scheduleVerify     *widget.SelectEntry
	schedulePrune      *widget.SelectEntry
	scheduleTime       *widget.Entry
	scheduleLoaded     bool
	operationID        uint64
	lastProgress       int
	refreshID          uint64
	setupPromptedPlan  string
	lastOverviewError  string
}

func newDesktopUI(a fyne.App, window fyne.Window) *desktopUI {
	u := &desktopUI{app: a, window: window, service: &Service{}, snapshotIDs: make(map[string]string)}
	u.service.setNotificationOptions(loadDesktopPreferences(a.Preferences()).notificationOptions())
	return u
}

func field(value string) *widget.Entry { e := widget.NewEntry(); e.SetText(value); return e }
func password() *widget.Entry          { return widget.NewPasswordEntry() }
func readout() *widget.Label {
	label := widget.NewLabel("")
	label.Wrapping = fyne.TextWrapWord
	return label
}
func formItem(label string, object fyne.CanvasObject) *widget.FormItem {
	return widget.NewFormItem(label, object)
}
func section(title string, body fyne.CanvasObject) fyne.CanvasObject {
	return widget.NewCard(title, "", body)
}

func encryptionMode(label string) string {
	switch label {
	case "AES-256-GCM":
		return "aes-256-gcm"
	case "XChaCha20-Poly1305":
		return "xchacha20-poly1305"
	case "Off (no file encryption)":
		return "off"
	default:
		return label
	}
}

func nextPlanName(plans []sovrelapp.Plan, defaultReady bool) (string, bool) {
	existing := make(map[string]bool, len(plans))
	for _, plan := range plans {
		existing[plan.Name] = true
	}
	if !existing["default"] || !defaultReady {
		return "", false
	}
	for i := 2; ; i++ {
		candidate := fmt.Sprintf("plan-%d", i)
		if !existing[candidate] {
			return candidate, true
		}
	}
}

func (u *desktopUI) setSetupPlanName(name string, editable bool) {
	u.newPlanName.SetText(name)
	if editable {
		u.newPlanName.SetPlaceHolder("e.g. Documents")
		u.newPlanName.Enable()
		u.planNameRow.Show()
		u.setupPlanHint.SetText("This plan will have its own destination, schedule and restore points.")
	} else {
		u.newPlanName.SetPlaceHolder("First plan is created automatically")
		u.newPlanName.Disable()
		u.planNameRow.Hide()
		u.setupPlanHint.SetText("Your first backup plan is created automatically. Choose a folder and destination to continue.")
	}
}

func (u *desktopUI) configureRecovery(active bool) {
	if u.setupRecover.Checked != active {
		u.setupRecover.SetChecked(active)
	}
	if active {
		u.recoveryOptions.Open(0)
		u.setupContent.Objects = append(append([]fyne.CanvasObject(nil), u.setupCards...), u.recoveryOptions, u.setupSubmit, u.setupAdvanced)
	} else {
		u.recoveryOptions.Close(0)
		u.setupContent.Objects = append(append([]fyne.CanvasObject(nil), u.setupCards...), u.setupSubmit, u.setupAdvanced, u.recoveryOptions)
	}
	u.setupContent.Refresh()
}

func (u *desktopUI) content() fyne.CanvasObject {
	u.status = widget.NewLabel("Ready")
	u.progress = widget.NewProgressBar()
	u.progress.Hide()
	u.indeterminate = widget.NewProgressBarInfinite()
	u.indeterminate.Hide()
	u.progressText = widget.NewLabel("")
	u.progressText.Wrapping = fyne.TextWrapWord
	u.lastBackup, u.nextBackup, u.integrity, u.sourceCount = readout(), readout(), readout(), readout()
	u.lastBackup.SetText("No backups yet")
	u.nextBackup.SetText("Schedule not active")
	u.integrity.SetText("Not verified yet")
	u.sourceCount.SetText("No folders added")
	u.activity = readout()
	u.activity.SetText(emptyActivity)
	u.statusText, u.agentText, u.agentStatus, u.sources, u.databases = readout(), readout(), readout(), readout(), readout()
	u.agentStatus.SetText("Background agent status will appear here.")
	u.folderRows = container.NewVBox(widget.NewLabel("No folders added yet. Choose a folder below to protect it."))
	u.snapshots = widget.NewSelect(nil, nil)
	u.snapshots.PlaceHolder = "Select a restore point"
	u.updateText = widget.NewLabel("Check for a newer signed release.")
	u.updateText.Wrapping = fyne.TextWrapWord

	u.tabs = container.NewAppTabs(
		container.NewTabItemWithIcon("Home", theme.HomeIcon(), u.overviewPage()),
		container.NewTabItemWithIcon("Folders", theme.FolderIcon(), u.sourcesPage()),
		container.NewTabItemWithIcon("Restore", theme.HistoryIcon(), u.restorePage()),
		container.NewTabItemWithIcon("Schedule", theme.SettingsIcon(), u.schedulePage()),
		container.NewTabItemWithIcon("Settings", theme.SettingsIcon(), u.settingsPage()),
		container.NewTabItemWithIcon("Activity", theme.ListIcon(), u.activityPage()),
	)
	u.tabs.SetTabLocation(container.TabLocationLeading)
	u.cancelButton = widget.NewButton("Cancel operation", func() {
		if result, err := u.service.CancelOperation(); err != nil {
			u.message("Cancellation", err)
		} else {
			u.log(result)
		}
	})
	u.cancelButton.Disable()
	u.operationPanel = widget.NewCard("Operation in progress", "", container.NewVBox(
		container.NewBorder(nil, nil, nil, u.cancelButton, u.progressText),
		u.progress, u.indeterminate,
	))
	u.operationPanel.Hide()
	brand := container.NewHBox(widget.NewIcon(fyne.NewStaticResource("sovrel.png", appIcon())),
		widget.NewLabelWithStyle("Sovrel", fyne.TextAlignLeading, fyne.TextStyle{Bold: true}))
	u.planSelect = widget.NewSelect([]string{"default"}, u.selectPlan)
	u.planSelect.SetSelected("default")
	u.newPlanButton = widget.NewButtonWithIcon("New plan", theme.ContentAddIcon(), func() {
		plans, err := u.service.Plans()
		if err != nil {
			u.message("New plan", err)
			return
		}
		needsSetup, needsRecovery := setupState(sovrelapp.DefaultConfigPath())
		name, editable := nextPlanName(plans, !needsSetup)
		u.setSetupPlanName(name, editable)
		u.configureRecovery(needsRecovery)
		u.showSetup()
		if editable {
			u.window.Canvas().Focus(u.newPlanName)
		}
	})
	header := container.NewBorder(nil, nil, brand, container.NewHBox(widget.NewLabel("Plan"), u.planSelect, u.newPlanButton, widget.NewButtonWithIcon("Refresh", theme.ViewRefreshIcon(), u.refresh), widget.NewButton("About", u.about)))
	top := container.NewVBox(header, widget.NewSeparator(), u.operationPanel)
	footer := container.NewVBox(widget.NewSeparator(), container.NewPadded(u.status))
	return container.NewBorder(top, footer, nil, nil, u.tabs)
}

func (u *desktopUI) showSetup() {
	u.tabs.SelectIndex(4)
	u.setupAccordion.Open(0)
}

func (u *desktopUI) showSetupForPlan(name string) {
	if u.setupPromptedPlan != name {
		u.setupPromptedPlan = name
		if name == "default" {
			u.setSetupPlanName("", false)
		} else {
			u.setSetupPlanName(name, true)
		}
		u.showSetup()
	}
}

func (u *desktopUI) settingsPage() fyne.CanvasObject {
	u.setupAccordion = widget.NewAccordion(widget.NewAccordionItem("Create or reconnect a backup plan", u.setupPage()))
	details := widget.NewAccordion(widget.NewAccordionItem("Current plan details", container.NewVBox(u.statusText, u.agentText)))
	u.settingsIntro = widget.NewCard("Settings", "Desktop and update preferences apply to this computer. Maintenance uses the selected plan.", nil)
	return container.NewVScroll(container.NewVBox(
		u.settingsIntro,
		u.setupAccordion,
		u.maintenancePage(),
		details,
	))
}

func (u *desktopUI) activityPage() fyne.CanvasObject {
	return container.NewBorder(container.NewHBox(widget.NewLabelWithStyle("Recent activity", fyne.TextAlignLeading, fyne.TextStyle{Bold: true}), widget.NewButton("Clear", func() { u.activity.SetText(emptyActivity) })), nil, nil, nil, container.NewVScroll(u.activity))
}

func (u *desktopUI) overviewPage() fyne.CanvasObject {
	u.planRows = container.NewVBox(widget.NewLabel("Create your first backup plan to get started."))
	u.protectionDetail = readout()
	u.protectionDetail.SetText("Your backup status will appear here.")
	u.backupButton = widget.NewButtonWithIcon("Back up now", theme.MediaPlayIcon(), u.backupNow)
	u.backupButton.Importance = widget.HighImportance
	add := widget.NewButton("Add a folder", func() { u.tabs.SelectIndex(1) })
	restore := widget.NewButton("Restore files", func() { u.tabs.SelectIndex(2) })
	u.protectionCard = widget.NewCard("Checking protection…", "", container.NewVBox(
		u.protectionDetail,
		container.NewHBox(u.backupButton, add, restore),
	))
	return container.NewVScroll(container.NewVBox(
		u.protectionCard,
		container.NewGridWithColumns(3,
			section("Latest backup", u.lastBackup),
			section("Next backup", u.nextBackup),
			section("Integrity", u.integrity),
		),
		section("Backup plans", u.planRows),
	))
}

func (u *desktopUI) selectPlan(name string) {
	if u.busy {
		current := u.service.selectedPlan()
		if u.planSelect.Selected != current {
			u.planSelect.SetSelected(current)
		}
		return
	}
	if name == "" || name == u.service.selectedPlan() {
		return
	}
	if err := u.service.SelectPlan(name); err != nil {
		u.message("Select plan", err)
		return
	}
	u.scheduleLoaded = false
	u.snapshots.ClearSelected()
	u.folderPath.SetText("")
	if u.planSelect.Selected != name {
		u.planSelect.SetSelected(name)
	}
	u.status.SetText("Viewing " + name)
	u.refresh()
}

func (u *desktopUI) renderPlans(plans []sovrelapp.PlanInfo) {
	u.planRows.RemoveAll()
	if len(plans) == 0 {
		u.planRows.Add(widget.NewButton("Create a backup plan", u.showSetup))
	}
	for _, plan := range plans {
		name := plan.Name
		state := "Agent stopped"
		switch {
		case plan.NeedsSetup:
			state = "Needs setup"
		case plan.LastError != "":
			state = "Needs attention"
		case plan.Schedule == "off":
			state = "Automatic backups off"
		case plan.Running:
			state = "Scheduled"
		}
		last := "Not run yet"
		if !plan.LastSuccess.IsZero() {
			last = "Last run " + plan.LastSuccess.Local().Format("2 Jan, 15:04")
		}
		details := fmt.Sprintf("%s  ·  %d source%s  ·  %s  ·  %s", state, plan.Sources, plural(plan.Sources), plan.Schedule, last)
		var action fyne.CanvasObject = widget.NewButton("View", func() { u.selectPlan(name) })
		if name == u.service.selectedPlan() {
			action = widget.NewLabel("Selected")
		}
		info := widget.NewLabel(details)
		info.Wrapping = fyne.TextWrapWord
		title := widget.NewLabelWithStyle(name+"  ·  "+plan.Destination, fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
		title.Wrapping = fyne.TextWrapWord
		u.planRows.Add(widget.NewCard("", "", container.NewBorder(nil, nil, nil, container.NewCenter(action),
			container.NewVBox(title, info))))
	}
	u.planRows.Refresh()
}

func (u *desktopUI) sourcesPage() fyne.CanvasObject {
	path := field("")
	path.SetPlaceHolder("Choose a folder to back up")
	u.folderPath = path
	choose := widget.NewButton("Choose folder…", func() { u.chooseFolder(func(selected string) { path.SetText(selected) }) })
	add := widget.NewButton("Add folder", func() {
		u.action("Add folder", func() (string, error) { return u.service.AddDirectory(strings.TrimSpace(path.Text)) })
	})
	add.Importance = widget.HighImportance
	remove := widget.NewButton("Remove folder", func() {
		selected := strings.TrimSpace(path.Text)
		dialog.ShowConfirm("Stop backing up this folder?", "Existing restore points remain available.", func(yes bool) {
			if yes {
				u.action("Remove folder", func() (string, error) { return u.service.RemoveDirectory(selected) })
			}
		}, u.window)
	})
	job, engine, database, host, user, secret := field(""), widget.NewSelect([]string{"mariadb", "mysql"}, nil), field(""), field("localhost"), field(""), password()
	engine.SetSelected("mariadb")
	addDatabase := widget.NewButton("Add database", func() {
		request := sovrelapp.DesktopDatabase{Job: job.Text, Engine: engine.Selected, Database: database.Text, Host: host.Text, Username: user.Text, Password: secret.Text}
		secret.SetText("")
		u.action("Add database", func() (string, error) {
			result, err := u.service.AddDatabase(request)
			request.Password = ""
			return result, err
		})
	})
	removeDatabase := widget.NewButton("Remove database", func() {
		name := strings.TrimSpace(job.Text)
		dialog.ShowConfirm("Stop backing up this database?", "Existing restore points remain available.", func(yes bool) {
			if yes {
				u.action("Remove database", func() (string, error) { return u.service.RemoveDatabase(name) })
			}
		}, u.window)
	})
	databaseOptions := widget.NewAccordion(widget.NewAccordionItem("Database backups", container.NewVBox(
		u.databases,
		widget.NewForm(formItem("Backup name", job), formItem("Engine", engine), formItem("Database", database), formItem("Host", host), formItem("User", user), formItem("Password", secret)),
		container.NewHBox(addDatabase, removeDatabase),
	)))
	return container.NewVScroll(container.NewVBox(
		widget.NewCard("Folders", "Choose a folder to include in future backups. Select a saved folder to remove it.",
			container.NewVBox(u.folderRows, widget.NewSeparator(), container.NewBorder(nil, nil, nil, choose, path), container.NewHBox(add, remove))),
		databaseOptions,
	))
}

func (u *desktopUI) restorePage() fyne.CanvasObject {
	selectedPath := field("")
	selectedPath.SetPlaceHolder("Optional path within the snapshot")
	destination := field("")
	destination.SetPlaceHolder("Choose a new, empty destination")
	u.restoreDestination = destination
	choose := widget.NewButton("Choose destination…", func() { u.chooseFolder(func(path string) { destination.SetText(path) }) })
	restore := widget.NewButton("Restore selected snapshot", func() {
		id := u.snapshotIDs[u.snapshots.Selected]
		if id == "" {
			u.message("Restore", fmt.Errorf("select a restore point"))
			return
		}
		path := strings.TrimSpace(destination.Text)
		dialog.ShowConfirm("Restore this snapshot?", "Sovrel restores into a fresh destination and will not overwrite existing files.", func(yes bool) {
			if yes {
				u.action("Restore", func() (string, error) { return u.service.Restore(id, strings.TrimSpace(selectedPath.Text), path) })
			}
		}, u.window)
	})
	restore.Importance = widget.HighImportance
	u.restoreButton = restore
	destination.OnChanged = func(string) { u.updateRestoreButton() }
	u.snapshots.OnChanged = func(string) { u.updateRestoreButton() }
	u.updateRestoreButton()
	return container.NewVScroll(container.NewVBox(
		widget.NewCard("Restore point", "Choose the date and files you want to recover.",
			container.NewVBox(u.snapshots, widget.NewForm(formItem("Only this path (optional)", selectedPath)))),
		widget.NewCard("Destination", "Files are restored into a new folder. Existing files are left untouched.",
			container.NewVBox(container.NewBorder(nil, nil, nil, choose, destination), restore)),
	))
}

func (u *desktopUI) updateRestoreButton() {
	if u.restoreButton == nil || u.restoreDestination == nil {
		return
	}
	if u.snapshotIDs[u.snapshots.Selected] == "" || strings.TrimSpace(u.restoreDestination.Text) == "" {
		u.restoreButton.Disable()
	} else {
		u.restoreButton.Enable()
	}
}

func (u *desktopUI) schedulePage() fyne.CanvasObject {
	backup := widget.NewSelectEntry([]string{"daily", "6h", "12h", "24h", "7d", "off"})
	verify := widget.NewSelectEntry([]string{"24h", "7d", "30d", "off"})
	prune := widget.NewSelectEntry([]string{"24h", "7d", "30d", "off"})
	clock := field("02:15")
	backup.SetText("daily")
	backupEnabled := widget.NewCheck("Back up this plan automatically", nil)
	backupEnabled.SetChecked(true)
	backupEnabled.OnChanged = func(enabled bool) {
		if !enabled {
			backup.SetText("off")
		} else if backup.Text == "off" {
			backup.SetText("daily")
		}
	}
	backup.OnChanged = func(value string) { backupEnabled.SetChecked(value != "off") }
	verify.SetText("7d")
	prune.SetText("7d")
	u.scheduleBackup, u.scheduleVerify, u.schedulePrune, u.scheduleTime = backup, verify, prune, clock
	save := widget.NewButton("Save schedule", func() {
		u.action("Save schedule", func() (string, error) { return u.service.Schedule(backup.Text, verify.Text, prune.Text, clock.Text) })
	})
	save.Importance = widget.HighImportance
	return container.NewVScroll(container.NewVBox(
		widget.NewCard("Automatic protection", "Set how often Sovrel runs each task. Choose a preset or type an interval such as 3h or 14d.",
			container.NewVBox(backupEnabled, widget.NewForm(
				formItem("Back up files", backup),
				formItem("Daily time", clock),
				formItem("Check integrity", verify),
				formItem("Clean old backups", prune),
			), save)),
		widget.NewCard("Background agent", "Runs your schedule even when this window is closed.",
			container.NewVBox(u.agentStatus, container.NewHBox(widget.NewButton("Enable agent", func() { u.action("Enable agent", u.service.AgentEnable) }), widget.NewButton("Pause agent", func() { u.action("Disable agent", u.service.AgentDisable) })))),
	))
}

func (u *desktopUI) maintenancePage() fyne.CanvasObject {
	prefs := loadDesktopPreferences(u.app.Preferences())
	u.updateInstall = widget.NewButton("Install update", func() {
		dialog.ShowConfirm("Install update?", "Sovrel will close and ask for administrator approval.", func(yes bool) {
			if yes {
				channel := loadDesktopPreferences(u.app.Preferences()).Channel
				u.action("Install update", func() (string, error) { return u.service.InstallUpdate(false, channel) })
			}
		}, u.window)
	})
	u.updateRollback = widget.NewButton("Restore previous version", func() {
		dialog.ShowConfirm("Restore previous version?", "Sovrel will close and ask for administrator approval.", func(yes bool) {
			if yes {
				u.action("Restore previous version", func() (string, error) { return u.service.InstallUpdate(true, "stable") })
			}
		}, u.window)
	})
	u.updateInstall.Disable()
	u.updateRollback.Disable()
	startup := widget.NewCheck("Open Sovrel when I sign in", nil)
	if enabled, err := u.service.StartupStatus(); err == nil {
		startup.SetChecked(enabled)
	}
	var onStartupChanged func(bool)
	onStartupChanged = func(enabled bool) {
		startup.Disable()
		go func() {
			result, err := u.service.SetStartup(enabled)
			fyne.Do(func() {
				startup.Enable()
				if err != nil {
					startup.OnChanged = nil
					startup.SetChecked(!enabled)
					startup.OnChanged = onStartupChanged
					u.message("Startup setting", err)
					return
				}
				u.log(result)
			})
		}()
	}
	startup.OnChanged = onStartupChanged
	notifications := widget.NewCheck("Enable system notifications", nil)
	notifications.SetChecked(prefs.Notifications)
	notificationSetting := func(label, key string, enabled bool) *widget.Check {
		check := widget.NewCheck(label, nil)
		check.SetChecked(enabled)
		check.OnChanged = func(value bool) {
			u.app.Preferences().SetBool(key, value)
			u.service.setNotificationOptions(loadDesktopPreferences(u.app.Preferences()).notificationOptions())
		}
		return check
	}
	backupFailures := notificationSetting("Backup or restore failures", prefNotifyBackupFailures, prefs.NotifyBackupFailures)
	maintenanceFailures := notificationSetting("Verification or cleanup failures", prefNotifyMaintenanceFailures, prefs.NotifyMaintenanceFailures)
	backupSuccess := notificationSetting("Successful backups", prefNotifyBackupSuccess, prefs.NotifyBackupSuccess)
	updateAlerts := notificationSetting("New version available", prefNotifyUpdates, prefs.NotifyUpdates)
	notificationTest := widget.NewButton("Send test notification", func() {
		result, err := u.service.EnableNotifications()
		if err != nil {
			u.message("Test notification", err)
			return
		}
		u.log(result)
		u.status.SetText("Test notification sent")
	})
	notificationControls := []*widget.Check{backupFailures, maintenanceFailures, backupSuccess, updateAlerts}
	setNotificationControls := func(enabled bool) {
		for _, check := range notificationControls {
			if enabled {
				check.Enable()
			} else {
				check.Disable()
			}
		}
		if enabled {
			notificationTest.Enable()
		} else {
			notificationTest.Disable()
		}
	}
	setNotificationControls(prefs.Notifications)
	notifications.OnChanged = func(enabled bool) {
		u.app.Preferences().SetBool(prefNotifications, enabled)
		u.service.setNotificationOptions(loadDesktopPreferences(u.app.Preferences()).notificationOptions())
		setNotificationControls(enabled)
	}
	checkAtStartup := widget.NewCheck("Check for updates when Sovrel opens", func(enabled bool) {
		u.app.Preferences().SetBool(prefUpdateStartup, enabled)
	})
	checkAtStartup.SetChecked(prefs.CheckAtStartup)
	autoInstall := widget.NewCheck("Install signed updates automatically (administrator approval may be requested)", func(enabled bool) {
		u.app.Preferences().SetBool(prefUpdateInstall, enabled)
	})
	autoInstall.SetChecked(prefs.AutoInstall)
	interval := widget.NewSelect([]string{"Never", "Every 6 hours", "Daily", "Weekly"}, func(value string) {
		u.app.Preferences().SetString(prefUpdateCadence, updateIntervalValue(value))
	})
	interval.SetSelected(updateIntervalLabel(prefs.CheckInterval))
	channel := widget.NewSelect([]string{"Stable", "Preview"}, nil)
	channel.SetSelected(updateChannelLabel(prefs.Channel))
	channel.OnChanged = func(value string) {
		u.app.Preferences().SetString(prefUpdateChannel, strings.ToLower(value))
		u.updateInstall.Disable()
		u.updateText.SetText("Checking the " + strings.ToLower(value) + " channel…")
		u.checkUpdate()
	}
	return container.NewVBox(
		section("Desktop integration", startup),
		section("Notifications", container.NewVBox(notifications,
			container.NewGridWithColumns(2, backupFailures, maintenanceFailures, backupSuccess, updateAlerts),
			notificationTest)),
		section("Updates", container.NewVBox(
			widget.NewForm(formItem("Release channel", channel), formItem("Check regularly", interval)),
			checkAtStartup, autoInstall,
			widget.NewLabel("Regular checks run while Sovrel is open or in the system tray."), u.updateText,
			container.NewHBox(widget.NewButton("Check now", u.checkUpdate), u.updateInstall, u.updateRollback))),
		widget.NewAccordion(widget.NewAccordionItem("Advanced maintenance", container.NewVBox(
			section("Repository integrity", container.NewVBox(widget.NewLabel("Read and authenticate repository data."), widget.NewButton("Full verification", func() { u.action("Full verification", func() (string, error) { return u.service.Verify(true) }) }))),
			section("Retention", container.NewHBox(widget.NewButton("Preview", func() { u.action("Retention preview", func() (string, error) { return u.service.Prune(false) }) }), widget.NewButton("Apply retention", func() {
				dialog.ShowConfirm("Delete expired snapshots?", "This permanently removes snapshots outside retention.", func(yes bool) {
					if yes {
						u.action("Retention cleanup", func() (string, error) { return u.service.Prune(true) })
					}
				}, u.window)
			}))),
			section("Replica", widget.NewButton("Sync replica", func() { u.action("Replica sync", u.service.ReplicaSync) })),
		))),
	)
}

func (u *desktopUI) setupPage() fyne.CanvasObject {
	host, _ := os.Hostname()
	if host == "" {
		host = "backup-host"
	}
	hostField, source := field(host), field("")
	u.newPlanName = field("")
	u.newPlanName.SetPlaceHolder("First plan is created automatically")
	u.newPlanName.Disable()
	u.planNameRow = widget.NewForm(formItem("Plan name", u.newPlanName))
	u.planNameRow.Hide()
	u.setupPlanHint = readout()
	u.setupPlanHint.SetText("Your first backup plan is created automatically. Choose a folder and destination to continue.")
	backendOptions := []string{"s3", "local"}
	if runtime.GOOS != "linux" {
		backendOptions = []string{"s3", "smb", "local"}
	}
	typeField := widget.NewSelect(backendOptions, nil)
	typeField.SetSelected("local")
	bucket, region, endpoint, access, accessSecret := field(""), field("eu-central-1"), field(""), field(""), password()
	localPath, share, user, smbPassword, domain := field(""), field(""), field(""), password(), field("")
	encryption := widget.NewSelect([]string{"AES-256-GCM", "XChaCha20-Poly1305", "Off (no file encryption)"}, nil)
	protectionHint := readout()
	encryption.OnChanged = func(value string) {
		if encryptionMode(value) == "off" {
			protectionHint.SetText("Backup contents are readable at the destination. The phrase is still required to verify integrity and restore this repository. Keep it and the recovery kit safe.")
		} else {
			protectionHint.SetText("Keep your phrase and recovery kit outside this computer so you can restore after a failure.")
		}
	}
	encryption.SetSelected("AES-256-GCM")
	phrase, confirm := password(), password()
	retention := field("30")
	backupCadence := widget.NewSelectEntry([]string{"daily", "6h", "12h", "24h", "7d", "off"})
	backupCadence.SetText("daily")
	backupClock := field("02:15")
	verifyCadence := widget.NewSelectEntry([]string{"24h", "7d", "30d", "off"})
	verifyCadence.SetText("7d")
	pruneCadence := widget.NewSelectEntry([]string{"24h", "7d", "30d", "off"})
	pruneCadence.SetText("7d")
	recover := widget.NewCheck("Reconnect an existing repository", nil)
	u.setupRecover = recover
	kit, prefix := field(""), field("")
	selectSource := widget.NewButton("Choose source folder…", func() { u.chooseFolder(func(path string) { source.SetText(path) }) })
	selectLocal := widget.NewButton("Choose local repository…", func() { u.chooseFolder(func(path string) { localPath.SetText(path) }) })
	selectKit := widget.NewButton("Choose recovery kit…", func() { u.chooseFolder(func(path string) { kit.SetText(path) }) })
	shares := widget.NewSelect(nil, func(value string) { share.SetText(value) })
	discover := widget.NewButton("Find connected SMB shares", func() {
		values, err := u.service.DiscoverShares()
		if err != nil {
			u.message("SMB discovery", err)
			return
		}
		if len(values) == 0 {
			u.message("SMB discovery", fmt.Errorf("no connected shares found; enter a share address manually"))
			return
		}
		shares.Options = values
		shares.Refresh()
		shares.SetSelected(values[0])
	})
	s3Form := widget.NewForm(formItem("Bucket", bucket), formItem("Region", region), formItem("Endpoint", endpoint), formItem("Access key ID", access), formItem("Secret access key", accessSecret))
	smbForm := widget.NewForm(formItem("Share", share), formItem("Connected shares", shares), formItem("User", user), formItem("Password", smbPassword), formItem("Domain", domain))
	localForm := container.NewVBox(widget.NewForm(formItem("Repository directory", localPath)), selectLocal)
	backend := container.NewStack(s3Form, smbForm, localForm)
	showBackend := func(value string) {
		s3Form.Hide()
		smbForm.Hide()
		localForm.Hide()
		switch value {
		case "s3":
			s3Form.Show()
		case "smb":
			smbForm.Show()
		case "local":
			localForm.Show()
		}
		discover.Hidden = value != "smb"
		discover.Refresh()
		backend.Refresh()
	}
	typeField.OnChanged = showBackend
	showBackend(typeField.Selected)
	submit := widget.NewButton("Initialize repository", func() {
		if phrase.Text != confirm.Text || len(phrase.Text) < 24 {
			u.message("Setup", fmt.Errorf("enter the same secret phrase twice, at least 24 characters"))
			return
		}
		days, err := strconv.Atoi(retention.Text)
		if err != nil {
			u.message("Setup", fmt.Errorf("retention must be a number of days"))
			return
		}
		request := sovrelapp.DesktopSetup{PlanName: strings.TrimSpace(u.newPlanName.Text), Host: hostField.Text, Source: source.Text, RepositoryType: typeField.Selected, Bucket: bucket.Text, Region: region.Text, Endpoint: endpoint.Text, AccessKeyID: access.Text, SecretAccessKey: accessSecret.Text, LocalPath: localPath.Text, SMBShare: share.Text, SMBUser: user.Text, SMBPassword: smbPassword.Text, SMBDomain: domain.Text, Encryption: encryptionMode(encryption.Selected), Phrase: phrase.Text, BackupInterval: backupCadence.Text, BackupTime: backupClock.Text, VerifyInterval: verifyCadence.Text, PruneInterval: pruneCadence.Text, RetentionDays: days, Recover: recover.Checked, RecoveryKit: kit.Text, Prefix: prefix.Text}
		u.action("Repository setup", func() (string, error) {
			result, err := u.service.Setup(request)
			request.Phrase, request.SecretAccessKey, request.SMBPassword = "", "", ""
			if err == nil {
				fyne.Do(func() {
					phrase.SetText("")
					confirm.SetText("")
					accessSecret.SetText("")
					smbPassword.SetText("")
				})
			}
			return result, err
		})
	})
	submit.Importance = widget.HighImportance
	u.recoveryOptions = widget.NewAccordion(widget.NewAccordionItem("Reconnect an existing repository", container.NewVBox(
		recover, widget.NewForm(formItem("Repository prefix", prefix), formItem("Recovery kit", kit)), selectKit,
	)))
	u.setupAdvanced = widget.NewAccordion(widget.NewAccordionItem("Advanced plan settings", widget.NewForm(
		formItem("Computer name", hostField), formItem("Retention days", retention),
		formItem("Back up files", backupCadence), formItem("Daily time", backupClock),
		formItem("Check integrity", verifyCadence), formItem("Clean old backups", pruneCadence),
	)))
	u.setupSubmit = submit
	u.setupCards = []fyne.CanvasObject{
		widget.NewCard("1. Folder", "",
			container.NewVBox(u.setupPlanHint, u.planNameRow, widget.NewForm(formItem("Source folder", source)), selectSource)),
		widget.NewCard("2. Destination", "",
			container.NewVBox(widget.NewForm(formItem("Storage destination", typeField)), backend, discover)),
		widget.NewCard("3. Protection", "",
			container.NewVBox(widget.NewForm(formItem("Encryption", encryption), formItem("Secret phrase (24+ characters)", phrase), formItem("Confirm phrase", confirm)), protectionHint)),
	}
	u.setupContent = container.NewVBox(append(append([]fyne.CanvasObject(nil), u.setupCards...), submit, u.setupAdvanced, u.recoveryOptions)...)
	recover.OnChanged = u.configureRecovery
	return u.setupContent
}

func (u *desktopUI) chooseFolder(selected func(string)) {
	dialog.ShowFolderOpen(func(uri fyne.ListableURI, err error) {
		if err != nil {
			u.message("Choose folder", err)
		} else if uri != nil {
			selected(uri.Path())
		}
	}, u.window)
}

func (u *desktopUI) log(line string) {
	if line == "" {
		return
	}
	old := u.activity.Text
	if old == emptyActivity {
		old = ""
	}
	if len(old) > 32<<10 {
		old = old[:32<<10]
	}
	u.activity.SetText(time.Now().Format("15:04:05") + "  " + line + "\n" + old)
}
func (u *desktopUI) message(title string, err error) {
	if err != nil {
		u.log(title + ": " + err.Error())
		dialog.ShowError(err, u.window)
	}
}
func (u *desktopUI) onOperationLine(line string) {
	fyne.Do(func() {
		message := cleanOperationLine(line)
		if !u.busy {
			u.log(message)
			return
		}
		u.progressText.SetText(message)
		if found := percentLine.FindStringSubmatch(line); len(found) == 2 {
			if value, err := strconv.Atoi(found[1]); err == nil {
				u.indeterminate.Stop()
				u.indeterminate.Hide()
				u.progress.Show()
				u.progress.SetValue(float64(min(value, 100)) / 100)
				if value == 100 || value/10 > u.lastProgress/10 || value < u.lastProgress {
					u.log(message)
				}
				u.lastProgress = value
			}
		} else {
			u.progress.Hide()
			u.indeterminate.Show()
			u.indeterminate.Start()
			u.log(message)
		}
	})
}
func (u *desktopUI) action(label string, operation func() (string, error)) {
	if u.busy {
		return
	}
	u.busy = true
	u.backupButton.Disable()
	u.operationID++
	operationID := u.operationID
	u.lastProgress = -1
	u.status.SetText(label + "…")
	u.progressText.SetText(label + ": preparing…")
	if label == "Enable agent" && runtime.GOOS == "darwin" {
		u.progressText.SetText("Waiting for macOS administrator approval…")
	}
	u.operationPanel.SetTitle("Operation in progress")
	u.operationPanel.Show()
	switch label {
	case "Backup", "Restore", "Full verification", "Retention preview", "Retention cleanup", "Replica sync":
		u.cancelButton.Enable()
	default:
		u.cancelButton.Disable()
	}
	u.progress.SetValue(0)
	u.progress.Hide()
	u.indeterminate.Show()
	u.indeterminate.Start()
	go func() {
		result, err := operation()
		fyne.Do(func() {
			u.busy = false
			u.cancelButton.Disable()
			u.indeterminate.Stop()
			u.indeterminate.Hide()
			if err != nil {
				u.operationPanel.SetTitle("Operation failed")
				u.status.SetText(label + " failed")
				u.progressText.SetText(label + " failed. See Activity for details.")
				u.message(label, err)
				switch label {
				case "Install update":
					_ = u.service.notifyFor("update", "Sovrel update failed", "Open Sovrel to review the update error.")
				}
			} else {
				u.operationPanel.SetTitle("Operation complete")
				u.status.SetText(label + " complete")
				u.progress.SetValue(1)
				u.progress.Show()
				u.progressText.SetText(label + " complete. Your result is in Activity.")
				u.log(label + ": " + friendlyOperationResult(result))
				if label == "Backup" {
					_ = u.service.notifyFor("backup-success", "Backup completed", "A new restore point is available.")
				}
				if label == "Repository setup" {
					u.setupAccordion.Close(0)
					u.tabs.SelectIndex(0)
				}
			}
			u.refresh()
			time.AfterFunc(12*time.Second, func() {
				fyne.Do(func() {
					if u.operationID == operationID && !u.busy {
						u.operationPanel.Hide()
						u.progress.Hide()
					}
				})
			})
		})
	}()
}
func (u *desktopUI) backupNow() { u.action("Backup", u.service.BackupNow) }
func (u *desktopUI) refresh() {
	u.refreshID++
	refreshID := u.refreshID
	go func() {
		plans, planErr := u.service.PlanInfo()
		data := u.service.Overview()
		fyne.Do(func() {
			if refreshID != u.refreshID || data.Plan != u.service.selectedPlan() {
				return
			}
			if planErr == nil {
				options := []string{}
				for _, plan := range plans {
					options = append(options, plan.Name)
				}
				if len(options) == 0 {
					options = []string{"default"}
				}
				u.planSelect.Options = options
				u.planSelect.Refresh()
				if u.planSelect.Selected != data.Plan {
					u.scheduleLoaded = false
					u.snapshots.ClearSelected()
					u.folderPath.SetText("")
					u.planSelect.SetSelected(data.Plan)
				}
			}
			if planErr == nil {
				u.renderPlans(plans)
			}
			if data.NeedsSetup {
				u.settingsIntro.Hide()
				u.renderSetupRequired(data.Plan)
				if data.NeedsRecovery {
					u.protectionDetail.SetText("An existing repository was found. Reconnect it with the original recovery kit and repository prefix.")
					u.configureRecovery(true)
				}
				u.snapshotIDs = make(map[string]string)
				u.snapshots.Options = nil
				u.snapshots.ClearSelected()
				u.snapshots.Refresh()
				u.updateRestoreButton()
				u.showSetupForPlan(data.Plan)
				if !u.busy {
					u.status.SetText("Complete setup to start backing up")
				}
				return
			}
			u.settingsIntro.Show()
			u.setupPromptedPlan = ""
			u.renderOverview(data)
			u.databases.SetText(databaseSummary(data.Databases))
			options := []string{}
			u.snapshotIDs = make(map[string]string)
			for _, line := range strings.Split(data.Snapshots, "\n") {
				parts := strings.Split(line, "\t")
				if len(parts) < 4 {
					continue
				}
				timestamp := parts[1]
				if parsed, err := time.Parse(time.RFC3339, timestamp); err == nil {
					timestamp = parsed.Local().Format("2 Jan 2006, 15:04:05")
				}
				label := snapshotJobLabel(parts[3], data.Sources) + " · " + timestamp + " · " + parts[2] + " · " + parts[0][:min(12, len(parts[0]))]
				options = append(options, label)
				u.snapshotIDs[label] = parts[0]
			}
			u.snapshots.Options = options
			u.snapshots.Refresh()
			if len(options) > 0 && u.snapshotIDs[u.snapshots.Selected] == "" {
				u.snapshots.SetSelected(options[0])
			}
			u.updateRestoreButton()
			errorKey := ""
			if data.Error != "" {
				errorKey = data.Plan + ": " + data.Error
			}
			if errorKey != u.lastOverviewError {
				if data.Error != "" {
					u.log("Plan " + errorKey)
				}
				u.lastOverviewError = errorKey
			}
			if data.Error != "" && !u.busy {
				u.status.SetText(data.Error)
			}
		})
	}()
}
func (u *desktopUI) checkUpdate() {
	if !u.checkingUpdate.CompareAndSwap(false, true) {
		return
	}
	channel := loadDesktopPreferences(u.app.Preferences()).Channel
	go func() {
		info, err := u.service.CheckUpdate(channel)
		fyne.Do(func() {
			u.checkingUpdate.Store(false)
			u.app.Preferences().SetString(prefLastUpdateCheck, time.Now().UTC().Format(time.RFC3339))
			if channel != loadDesktopPreferences(u.app.Preferences()).Channel {
				u.checkUpdate()
				return
			}
			if err != nil {
				u.message("Update check", err)
				return
			}
			u.updateInfo = info
			if info.Error != "" {
				u.updateText.SetText(info.Error)
			} else if info.Available {
				u.updateText.SetText("Sovrel " + info.Tag + " is available.")
			} else {
				u.updateText.SetText("Sovrel " + info.Current + " is up to date.")
			}
			if info.Available {
				u.updateInstall.Enable()
			} else {
				u.updateInstall.Disable()
			}
			if info.Previous {
				u.updateRollback.Enable()
			} else {
				u.updateRollback.Disable()
			}
			u.notifyAvailableUpdate(info, channel)
			if info.Available && loadDesktopPreferences(u.app.Preferences()).AutoInstall && !u.busy {
				u.action("Install update", func() (string, error) { return u.service.InstallUpdate(false, channel) })
			}
		})
	}()
}

func (u *desktopUI) notifyAvailableUpdate(info UpdateInfo, channel string) {
	prefs := loadDesktopPreferences(u.app.Preferences())
	if !info.Available || prefs.AutoInstall || !prefs.Notifications || !prefs.NotifyUpdates {
		return
	}
	key := channel + ":" + info.Tag
	if u.app.Preferences().String(prefLastNotifiedUpdate) == key {
		return
	}
	if u.service.notifyFor("update", "Sovrel update available", "Sovrel "+info.Tag+" is ready to install from Settings.") == nil {
		u.app.Preferences().SetString(prefLastNotifiedUpdate, key)
	}
}
func (u *desktopUI) about() {
	website, _ := url.Parse("https://www.crdf.fr/")
	releases, _ := url.Parse("https://github.com/crdffrance/Sovrel/releases")
	dialog.NewCustom("About Sovrel", "Close", container.NewVBox(
		widget.NewLabelWithStyle("Sovrel", fyne.TextAlignCenter, fyne.TextStyle{Bold: true}),
		widget.NewLabelWithStyle("Version "+sovrelapp.Version, fyne.TextAlignCenter, fyne.TextStyle{}),
		widget.NewLabel("Incremental, verifiable backups for your computers and servers."),
		widget.NewHyperlink("www.crdf.fr", website),
		widget.NewHyperlink("Releases and source code", releases),
		widget.NewLabel("Apache-2.0"),
	), u.window).Show()
}
