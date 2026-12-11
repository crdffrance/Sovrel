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
		dialog.ShowConfirm("Install update?", "Sovrel will close and ask for administrator approval.", func(yes bool) {
			if yes {
				u.installDesktopUpdate(false, channel, false)
			}
		}, u.window)
	})
	u.updateRollback = widget.NewButton(rollbackUpdateAction, func() {
		message := "Sovrel will close and ask for administrator approval."
		if runtime.GOOS == "windows" {
			message = "Windows may request administrator approval. Sovrel will reopen when the previous version is ready."
		}
		dialog.ShowConfirm("Restore previous version?", message, func(yes bool) {
			if yes {
				u.installDesktopUpdate(true, "stable", false)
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
		showDock := widget.NewCheck("Show Sovrel in the Dock", nil)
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
	desktopControls.Add(container.NewHBox(widget.NewButton("About Sovrel", u.about)))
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
	checkAtStartup := widget.NewCheck("Check for updates when Sovrel opens", func(enabled bool) {
		u.app.Preferences().SetBool(prefUpdateStartup, enabled)
	})
	checkAtStartup.SetChecked(prefs.CheckAtStartup)
	autoInstall := widget.NewCheck("Install signed updates automatically", func(enabled bool) {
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
	alerts := container.NewVBox(notifications, backupFailures, maintenanceFailures, backupSuccess, updateAlerts,
		container.NewHBox(notificationTest))
	updates := container.NewVBox(
		widget.NewForm(formItem("Release channel", channel), formItem("Check regularly", interval)),
		checkAtStartup, autoInstall,
		accentLabel(caption("Regular checks run while Sovrel is open or in the system tray."), mutedTextColor), u.updateText,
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
				u.message("Update check", err)
				return
			}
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
			if info.Available && loadDesktopPreferences(u.app.Preferences()).AutoInstall {
				u.installDesktopUpdate(false, channel, u.startInBackground)
			}
		})
	}()
}

func (u *desktopUI) installDesktopUpdate(rollback bool, channel string, background bool) {
	if u.busy || u.wizard != nil || u.recoveryWizard != nil {
		return
	}
	label, message := installUpdateAction, "Preparing the signed update…"
	if rollback {
		label, message = rollbackUpdateAction, "Checking the previous version…"
	}
	u.updateText.SetText(message)
	u.actionWithCompletion(label, func() (string, error) {
		return u.service.InstallUpdate(rollback, channel, background)
	}, u.app.Quit)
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
	if u.service.notifyFor("update", "Update available", info.Tag+" is ready to install in Settings.") == nil {
		u.app.Preferences().SetString(prefLastNotifiedUpdate, key)
	}
}
func (u *desktopUI) about() {
	website, _ := url.Parse("https://www.crdf.fr/")
	releases, _ := url.Parse("https://github.com/crdffrance/Sovrel/releases")
	logo := canvas.NewImageFromResource(fyne.NewStaticResource("sovrel.png", appIcon()))
	logo.FillMode = canvas.ImageFillContain
	logo.SetMinSize(fyne.NewSquareSize(52))
	name := headline("Sovrel")
	version := caption("Version " + strings.TrimPrefix(sovrelapp.Version, "v"))
	identity := container.NewHBox(logo, container.NewVBox(name, accentLabel(version, mutedTextColor)))
	links := container.NewHBox(widget.NewHyperlink("www.crdf.fr", website), widget.NewHyperlink("Releases and source code", releases))
	dialog.NewCustom("About Sovrel", "Close", card(container.NewVBox(identity,
		widget.NewLabel("Incremental, verifiable backups for your computers and servers."),
		links, accentLabel(caption("Apache-2.0"), mutedTextColor))), u.window).Show()
}
