package main

import (
	"net/url"
	"runtime"
	"strings"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
	sovrelapp "sovrel.local/sovrel/internal/app"
	"sovrel.local/sovrel/internal/update"
)

const installUpdateAction = "Install update"
const rollbackUpdateAction = "Restore previous version"

func (u *desktopUI) preferencesPage() *container.AppTabs {
	prefs := loadDesktopPreferences(u.app.Preferences())
	u.updateInstall = widget.NewButton(tr(installUpdateAction), func() {
		prefs, _ := u.updatePreferences()
		channel := prefs.Channel
		if runtime.GOOS == "windows" {
			u.installDesktopUpdate(false, channel, false)
			return
		}
		message := tr("%s will verify the downloaded update and reopen when it is installed. Your system may ask for administrator approval.", productName)
		if installerMigrationNeeded() {
			message = tr("%s will open a verified macOS installer for this one-time migration. Complete the installation, then reopen the app. Your backup plans will be kept.", productName)
		}
		showConfirmation(tr("Install update?"), message, func(yes bool) {
			if yes {
				u.installDesktopUpdate(false, channel, false)
			}
		}, u.window)
	})
	u.updateRollback = widget.NewButton(tr(rollbackUpdateAction), func() {
		message := tr("%s will reopen after restoring the previous version. Your system may ask for administrator approval.", productName)
		showConfirmation(tr("Restore previous version?"), message, func(yes bool) {
			if yes {
				u.installDesktopUpdate(true, "stable", false)
			}
		}, u.window)
	})
	u.updateInstall.Disable()
	u.updateRollback.Disable()
	startup := widget.NewCheck(tr("Open %s when I sign in", productName), nil)
	if enabled, err := u.service.StartupStatus(); err == nil {
		startup.SetChecked(enabled)
	} else {
		// Keep the visible switch aligned with an existing older launch agent
		// even when its automatic migration needs the user's attention.
		startup.SetChecked(enabled)
		u.log("Startup setting: " + err.Error())
	}
	var onStartupChanged func(bool)
	onStartupChanged = func(enabled bool) {
		startup.Disable()
		go func() {
			result, err := u.service.SetStartup(enabled)
			u.dispatch(func() {
				startup.Enable()
				if err != nil {
					startup.OnChanged = nil
					startup.SetChecked(!enabled)
					startup.OnChanged = onStartupChanged
					u.message(tr("Startup setting"), err)
					return
				}
				u.log(result)
			})
		}()
	}
	startup.OnChanged = onStartupChanged
	languageNotice := accentLabel(caption(tr("Quit and reopen Sovrel to apply the selected language.")), mutedTextColor)
	languageNotice.Hide()
	language := desktopLanguageSelect(u.app.Preferences(), languageNotice.Show)
	view := newLocalizedSelect([]string{"Simple", "Advanced"}, nil)
	view.SetSelectedIndex(0)
	if u.app.Preferences().Bool(prefAdvanced) {
		view.SetSelectedIndex(1)
	}
	view.setOnChanged(func(v string) {
		u.app.Preferences().SetBool(prefAdvanced, v == "Advanced")
		if u.advancedInfo != nil {
			u.renderAdvanced(u.overview)
		}
	})
	desktopControls := container.NewVBox(widget.NewForm(formItem(tr("Language"), language), formItem(tr("Plan view"), view.Select), formItem(tr("Animations"), u.motionSelect())), languageNotice, startup)
	if u.setDockIcon != nil {
		showDock := widget.NewCheck(tr("Show %s in the Dock", productName), nil)
		showDock.SetChecked(u.app.Preferences().Bool(prefShowDockIcon))
		showDock.OnChanged = func(visible bool) {
			if err := u.setDockIcon(visible); err != nil {
				// Synchronize the checkbox without retrying the failed change.
				onChanged := showDock.OnChanged
				showDock.OnChanged = nil
				showDock.SetChecked(!visible)
				showDock.OnChanged = onChanged
				u.message(tr("Dock icon"), err)
				return
			}
			u.app.Preferences().SetBool(prefShowDockIcon, visible)
		}
		desktopControls.Add(showDock)
	}
	desktopControls.Add(u.privacyControls())
	desktopControls.Add(container.NewHBox(widget.NewButton(tr("About %s", productName), u.about)))
	notifications := widget.NewCheck(tr("Enable system notifications"), nil)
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
	backupFailures := notificationSetting(tr("Backup or restore failures"), prefNotifyBackupFailures, prefs.NotifyBackupFailures)
	maintenanceFailures := notificationSetting(tr("Verification or cleanup failures"), prefNotifyMaintenanceFailures, prefs.NotifyMaintenanceFailures)
	backupSuccess := notificationSetting(tr("Successful backups"), prefNotifyBackupSuccess, prefs.NotifyBackupSuccess)
	updateAlerts := notificationSetting(tr("New version available"), prefNotifyUpdates, prefs.NotifyUpdates)
	notificationTest := widget.NewButton(tr("Send test notification"), func() {
		result, err := u.service.EnableNotifications()
		if err != nil {
			u.message(tr("Test notification"), err)
			return
		}
		u.log(result)
		u.status.SetText(tr("Test requested. Check your system notifications."))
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
	checkAtStartup := widget.NewCheck(tr("Check for updates when %s opens", productName), func(enabled bool) {
		u.app.Preferences().SetBool(prefUpdateStartup, enabled)
	})
	checkAtStartup.SetChecked(prefs.CheckAtStartup)
	updatePrefs, managed := u.updatePreferences()
	autoInstall := widget.NewCheck(tr("Install signed updates automatically"), nil)
	autoInstall.SetChecked(updatePrefs.AutoInstall)
	interval := newLocalizedSelect([]string{"Never", "Every 6 hours", "Daily", "Weekly"}, func(value string) {
		u.app.Preferences().SetString(prefUpdateCadence, updateIntervalValue(value))
	})
	interval.SetSelected(updateIntervalLabel(updatePrefs.CheckInterval))
	channel := newLocalizedSelect([]string{"Stable", "Preview"}, nil)
	channel.SetSelected(updateChannelLabel(updatePrefs.Channel))
	changingPolicy := false
	saveSettings := func(enabled bool, selected string) {
		if changingPolicy {
			return
		}
		save := func() {
			u.app.Preferences().SetBool(prefUpdateInstall, enabled)
			u.app.Preferences().SetString(prefUpdateChannel, selected)
			u.app.Preferences().SetString(prefLastAutoUpdateAttempt, "")
			u.availableUpdate = UpdateInfo{}
			u.updateNotice.Hide()
			u.updateInstall.Disable()
			u.updateText.SetText(tr("Checking for updates…"))
			u.checkUpdate()
		}
		policy := selected
		if !enabled {
			policy = "off"
		}
		if !managed || (!enabled && !updatePrefs.AutoInstall) {
			save()
			return
		}
		changingPolicy = true
		autoInstall.Disable()
		channel.Disable()
		go func() {
			err := changeAutomaticUpdatePolicy(policy)
			u.dispatch(func() {
				if err != nil {
					autoInstall.SetChecked(updatePrefs.AutoInstall)
					channel.SetSelected(updateChannelLabel(updatePrefs.Channel))
					u.message(tr("Automatic updates"), err)
				} else {
					updatePrefs.AutoInstall, updatePrefs.Channel = enabled, selected
					save()
				}
				changingPolicy = false
				autoInstall.Enable()
				channel.Enable()
			})
		}()
	}
	autoInstall.OnChanged = func(enabled bool) {
		saveSettings(enabled, strings.ToLower(channel.selectedKey()))
	}
	channel.setOnChanged(func(value string) { saveSettings(autoInstall.Checked, strings.ToLower(value)) })
	autoUpdateHint := "Automatic updates wait for %s to be idle. Your system may ask for administrator approval."
	if managed {
		autoUpdateHint = "The system checks for signed %s updates at startup and daily. Changing this policy requires administrator approval."
	}
	quiet := widget.NewSelect([]string{tr("Off"), "20–08", "22–07", "23–06"}, nil)
	quiet.SetSelected(tr("Off"))
	if prefs.QuietHours != "" {
		quiet.SetSelected(prefs.QuietHours)
	}
	quiet.OnChanged = func(v string) {
		if v == tr("Off") {
			v = ""
		}
		u.app.Preferences().SetString("desktop.quietHours", v)
		u.service.setNotificationOptions(loadDesktopPreferences(u.app.Preferences()).notificationOptions())
	}
	alerts := container.NewVBox(notifications, backupFailures, maintenanceFailures, backupSuccess, updateAlerts, widget.NewForm(formItem(tr("Quiet hours"), quiet)),
		container.NewHBox(notificationTest))
	updates := container.NewVBox(
		widget.NewForm(formItem(tr("Release channel"), channel.Select), formItem(tr("Check regularly"), interval.Select)),
		checkAtStartup, autoInstall,
		accentLabel(caption(tr(autoUpdateHint, productName)), mutedTextColor),
		accentLabel(caption(tr("Regular checks run while %s is open or in the system tray.", productName)), mutedTextColor), u.updateText,
		container.NewHBox(widget.NewButton(tr("Check now"), u.checkUpdate), u.updateInstall, u.updateRollback),
	)
	return container.NewAppTabs(
		container.NewTabItemWithIcon(tr("Desktop"), theme.ComputerIcon(), container.NewVScroll(inset(desktopControls, 10, 10))),
		container.NewTabItemWithIcon(tr("Notifications"), theme.InfoIcon(), container.NewVScroll(inset(alerts, 10, 10))),
		container.NewTabItemWithIcon(tr("Updates"), theme.DownloadIcon(), container.NewVScroll(inset(updates, 10, 10))),
	)
}

func (u *desktopUI) checkUpdate() {
	if !u.checkingUpdate.CompareAndSwap(false, true) {
		return
	}
	prefs, _ := u.updatePreferences()
	channel := prefs.Channel
	go func() {
		info, err := u.service.CheckUpdate(channel)
		u.dispatch(func() {
			u.checkingUpdate.Store(false)
			u.app.Preferences().SetString(prefLastUpdateCheck, time.Now().UTC().Format(time.RFC3339))
			prefs, _ := u.updatePreferences()
			if channel != prefs.Channel {
				u.checkUpdate()
				return
			}
			if err != nil {
				info.Error = err.Error()
			}
			u.presentUpdateCheck(info, channel)
		})
	}()
}

func (u *desktopUI) presentUpdateCheck(info UpdateInfo, channel string) {
	if info.Previous {
		u.updateRollback.Enable()
	} else {
		u.updateRollback.Disable()
	}
	if info.Error != "" {
		u.updateText.SetText(tr("Update check failed. %s", info.Error))
		u.log("Update check · " + info.Error)
		return
	}
	u.availableUpdate, u.updateChannel = info, channel
	if info.Available {
		u.updateText.SetText(tr("%s %s is available.", productName, info.Tag))
		u.updateNotice.SetText(tr("Update %s", info.Tag))
		u.updateNotice.Show()
		u.updateInstall.Enable()
	} else {
		if info.Status.Request == "" && info.Status.State == "complete" && update.NewerVersion(info.Status.Version, info.Current) {
			u.updateText.SetText(tr("Restart %s to use the installed version %s.", productName, info.Status.Version))
		} else {
			u.updateText.SetText(tr("%s %s is up to date.", productName, info.Current))
		}
		u.updateNotice.Hide()
		u.updateInstall.Disable()
	}
	u.notifyAvailableUpdate(info, channel)
	u.maybeInstallUpdate()
}

func (u *desktopUI) maybeInstallUpdate() {
	prefs, managed := u.updatePreferences()
	if managed {
		return
	}
	info := u.availableUpdate
	if !info.Available || !prefs.AutoInstall || prefs.Channel != u.updateChannel {
		return
	}
	if installerMigrationNeeded() {
		u.updateText.SetText(tr("A one-time macOS installer is required. Select Install update and approve it in Installer; automatic updates resume afterward."))
		return
	}
	key := u.updateChannel + ":" + info.Tag
	if key == u.app.Preferences().String(prefLastAutoUpdateAttempt) {
		return
	}
	if u.busy || !u.agentStateKnown || u.agentTaskActive || u.wizard != nil || u.recoveryWizard != nil || u.window.Canvas().Overlays().Top() != nil {
		u.updateText.SetText(tr("%s %s is available. Automatic installation will start when %s is idle.", productName, info.Tag, productName))
		return
	}
	// An unsuccessful or declined attempt leaves the manual action available.
	// Do not reopen an approval prompt at every poll for the same version.
	u.installDesktopUpdate(false, u.updateChannel, u.windowHidden)
}

func (u *desktopUI) installDesktopUpdate(rollback bool, channel string, background bool) {
	if u.busy || u.agentTaskActive || u.wizard != nil || u.recoveryWizard != nil {
		u.updateText.SetText(tr("An operation is running. Install the update once %s is idle.", productName))
		return
	}
	label, message := installUpdateAction, "Preparing the signed update…"
	installerMigration := installerMigrationNeeded() && !rollback
	if installerMigration {
		label, message = "Open macOS installer", "Downloading the verified macOS installer…"
	}
	if rollback {
		label, message = rollbackUpdateAction, "Checking the previous version…"
	} else if u.availableUpdate.Available && channel == u.updateChannel && loadDesktopPreferences(u.app.Preferences()).AutoInstall {
		u.app.Preferences().SetString(prefLastAutoUpdateAttempt, channel+":"+u.availableUpdate.Tag)
	}
	u.updateText.SetText(tr(message))
	onSuccess := u.app.Quit
	if installerMigration {
		onSuccess = func() {
			u.updateText.SetText(tr("Complete the installation in macOS Installer, then quit and reopen %s.", productName))
		}
	}
	u.actionWithCompletion(label, func() (string, error) {
		return u.service.InstallUpdate(rollback, channel, background)
	}, onSuccess)
}

func (u *desktopUI) notifyAvailableUpdate(info UpdateInfo, channel string) {
	prefs, managed := u.updatePreferences()
	if !info.Available || !prefs.Notifications || !prefs.NotifyUpdates {
		return
	}
	key := channel + ":" + info.Tag
	if u.app.Preferences().String(prefLastNotifiedUpdate) == key {
		return
	}
	message := tr("%s is ready to install in Settings.", info.Tag)
	if managed && prefs.AutoInstall {
		message = tr("The next scheduled update can install %s.", info.Tag)
	} else if prefs.AutoInstall {
		message = tr("%s will be installed when %s is idle.", info.Tag, productName)
	}
	if u.service.notifyFor("update", "Update available", message) == nil {
		u.app.Preferences().SetString(prefLastNotifiedUpdate, key)
	}
}
func (u *desktopUI) about() {
	website, _ := url.Parse("https://www.crdf.fr/")
	releases, _ := url.Parse("https://github.com/crdffrance/Sovrel/releases")
	logo := canvas.NewImageFromResource(fyne.NewStaticResource("sovrel.png", appIcon()))
	logo.FillMode = canvas.ImageFillContain
	logo.SetMinSize(fyne.NewSquareSize(52))
	name := headline(productName)
	version := caption(tr("Version %s", strings.TrimPrefix(sovrelapp.Version, "v")))
	identity := container.NewHBox(logo, container.NewVBox(name, accentLabel(version, mutedTextColor)))
	links := container.NewHBox(widget.NewHyperlink("www.crdf.fr", website), widget.NewHyperlink(tr("Releases and source code"), releases))
	dialog.NewCustom(tr("About %s", productName), tr("Close"), card(container.NewVBox(identity,
		widget.NewLabel(tr("Incremental, verifiable backups for your computers and servers.")),
		links, accentLabel(caption(tr("Apache-2.0")), mutedTextColor))), u.window).Show()
}
