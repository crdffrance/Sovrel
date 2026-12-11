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
)

const installUpdateAction = "Install update"
const rollbackUpdateAction = "Restore previous version"

func (u *desktopUI) preferencesPage() *container.AppTabs {
	prefs := loadDesktopPreferences(u.app.Preferences())
	u.updateInstall = widget.NewButton(installUpdateAction, func() {
		channel := loadDesktopPreferences(u.app.Preferences()).Channel
		if runtime.GOOS == "windows" {
			u.installDesktopUpdate(false, channel, false)
			return
		}
		dialog.ShowConfirm("Install update?", productName+" will verify the downloaded update and reopen when it is installed. Your system may ask for administrator approval.", func(yes bool) {
			if yes {
				u.installDesktopUpdate(false, channel, false)
			}
		}, u.window)
	})
	u.updateRollback = widget.NewButton(rollbackUpdateAction, func() {
		message := productName + " will reopen after restoring the previous version. Your system may ask for administrator approval."
		dialog.ShowConfirm("Restore previous version?", message, func(yes bool) {
			if yes {
				u.installDesktopUpdate(true, "stable", false)
			}
		}, u.window)
	})
	u.updateInstall.Disable()
	u.updateRollback.Disable()
	startup := widget.NewCheck("Open "+productName+" when I sign in", nil)
	if enabled, err := u.service.StartupStatus(); err == nil {
		startup.SetChecked(enabled)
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
					u.message("Startup setting", err)
					return
				}
				u.log(result)
			})
		}()
	}
	startup.OnChanged = onStartupChanged
	desktopControls := container.NewVBox(startup)
	if u.setDockIcon != nil {
		showDock := widget.NewCheck("Show "+productName+" in the Dock", nil)
		showDock.SetChecked(u.app.Preferences().Bool(prefShowDockIcon))
		showDock.OnChanged = func(visible bool) {
			if err := u.setDockIcon(visible); err != nil {
				// Synchronize the checkbox without retrying the failed change.
				onChanged := showDock.OnChanged
				showDock.OnChanged = nil
				showDock.SetChecked(!visible)
				showDock.OnChanged = onChanged
				u.message("Dock icon", err)
				return
			}
			u.app.Preferences().SetBool(prefShowDockIcon, visible)
		}
		desktopControls.Add(showDock)
	}
	desktopControls.Add(container.NewHBox(widget.NewButton("About "+productName, u.about)))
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
		u.status.SetText("Test requested. Check your system notifications.")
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
	checkAtStartup := widget.NewCheck("Check for updates when "+productName+" opens", func(enabled bool) {
		u.app.Preferences().SetBool(prefUpdateStartup, enabled)
	})
	checkAtStartup.SetChecked(prefs.CheckAtStartup)
	autoInstall := widget.NewCheck("Install signed updates automatically", func(enabled bool) {
		u.app.Preferences().SetBool(prefUpdateInstall, enabled)
		if enabled {
			u.app.Preferences().SetString(prefLastAutoUpdateAttempt, "")
			if u.availableUpdate.Available {
				u.maybeInstallUpdate()
			} else {
				u.checkUpdate()
			}
		} else if u.availableUpdate.Available && !u.busy {
			u.updateText.SetText(productName + " " + u.availableUpdate.Tag + " is available.")
		}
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
		u.availableUpdate = UpdateInfo{}
		u.updateNotice.Hide()
		u.updateInstall.Disable()
		u.updateText.SetText("Checking the " + strings.ToLower(value) + " channel…")
		u.checkUpdate()
	}
	alerts := container.NewVBox(notifications, backupFailures, maintenanceFailures, backupSuccess, updateAlerts,
		container.NewHBox(notificationTest))
	updates := container.NewVBox(
		widget.NewForm(formItem("Release channel", channel), formItem("Check regularly", interval)),
		checkAtStartup, autoInstall,
		accentLabel(caption("Automatic updates wait for "+productName+" to be idle. Your system may ask for administrator approval."), mutedTextColor),
		accentLabel(caption("Regular checks run while "+productName+" is open or in the system tray."), mutedTextColor), u.updateText,
		container.NewHBox(widget.NewButton("Check now", u.checkUpdate), u.updateInstall, u.updateRollback),
	)
	return container.NewAppTabs(
		container.NewTabItemWithIcon("Desktop", theme.ComputerIcon(), container.NewVScroll(inset(desktopControls, 10, 10))),
		container.NewTabItemWithIcon("Notifications", theme.InfoIcon(), container.NewVScroll(inset(alerts, 10, 10))),
		container.NewTabItemWithIcon("Updates", theme.DownloadIcon(), container.NewVScroll(inset(updates, 10, 10))),
	)
}

func (u *desktopUI) checkUpdate() {
	if !u.checkingUpdate.CompareAndSwap(false, true) {
		return
	}
	channel := loadDesktopPreferences(u.app.Preferences()).Channel
	go func() {
		info, err := u.service.CheckUpdate(channel)
		u.dispatch(func() {
			u.checkingUpdate.Store(false)
			u.app.Preferences().SetString(prefLastUpdateCheck, time.Now().UTC().Format(time.RFC3339))
			if channel != loadDesktopPreferences(u.app.Preferences()).Channel {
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
		u.updateText.SetText("Update check failed. " + info.Error)
		u.log("Update check · " + info.Error)
		return
	}
	u.availableUpdate, u.updateChannel = info, channel
	if info.Available {
		u.updateText.SetText(productName + " " + info.Tag + " is available.")
		u.updateNotice.SetText("Update " + info.Tag)
		u.updateNotice.Show()
		u.updateInstall.Enable()
	} else {
		u.updateText.SetText(productName + " " + info.Current + " is up to date.")
		u.updateNotice.Hide()
		u.updateInstall.Disable()
	}
	u.notifyAvailableUpdate(info, channel)
	u.maybeInstallUpdate()
}

func (u *desktopUI) maybeInstallUpdate() {
	prefs := loadDesktopPreferences(u.app.Preferences())
	info := u.availableUpdate
	if !info.Available || !prefs.AutoInstall || prefs.Channel != u.updateChannel {
		return
	}
	key := u.updateChannel + ":" + info.Tag
	if key == u.app.Preferences().String(prefLastAutoUpdateAttempt) {
		return
	}
	if u.busy || !u.agentStateKnown || u.agentTaskActive || u.wizard != nil || u.recoveryWizard != nil || u.window.Canvas().Overlays().Top() != nil {
		u.updateText.SetText(productName + " " + info.Tag + " is available. Automatic installation will start when " + productName + " is idle.")
		return
	}
	// An unsuccessful or declined attempt leaves the manual action available.
	// Do not reopen an approval prompt at every poll for the same version.
	u.installDesktopUpdate(false, u.updateChannel, u.windowHidden)
}

func (u *desktopUI) installDesktopUpdate(rollback bool, channel string, background bool) {
	if u.busy || u.agentTaskActive || u.wizard != nil || u.recoveryWizard != nil {
		u.updateText.SetText("An operation is running. Install the update once " + productName + " is idle.")
		return
	}
	label, message := installUpdateAction, "Preparing the signed update…"
	if rollback {
		label, message = rollbackUpdateAction, "Checking the previous version…"
	} else if u.availableUpdate.Available && channel == u.updateChannel && loadDesktopPreferences(u.app.Preferences()).AutoInstall {
		u.app.Preferences().SetString(prefLastAutoUpdateAttempt, channel+":"+u.availableUpdate.Tag)
	}
	u.updateText.SetText(message)
	u.actionWithCompletion(label, func() (string, error) {
		return u.service.InstallUpdate(rollback, channel, background)
	}, u.app.Quit)
}

func (u *desktopUI) notifyAvailableUpdate(info UpdateInfo, channel string) {
	prefs := loadDesktopPreferences(u.app.Preferences())
	if !info.Available || !prefs.Notifications || !prefs.NotifyUpdates {
		return
	}
	key := channel + ":" + info.Tag
	if u.app.Preferences().String(prefLastNotifiedUpdate) == key {
		return
	}
	message := info.Tag + " is ready to install in Settings."
	if prefs.AutoInstall {
		message = info.Tag + " will be installed when " + productName + " is idle."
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
	version := caption("Version " + strings.TrimPrefix(sovrelapp.Version, "v"))
	identity := container.NewHBox(logo, container.NewVBox(name, accentLabel(version, mutedTextColor)))
	links := container.NewHBox(widget.NewHyperlink("www.crdf.fr", website), widget.NewHyperlink("Releases and source code", releases))
	dialog.NewCustom("About "+productName, "Close", card(container.NewVBox(identity,
		widget.NewLabel("Incremental, verifiable backups for your computers and servers."),
		links, accentLabel(caption("Apache-2.0"), mutedTextColor))), u.window).Show()
}
