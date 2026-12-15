package main

import (
	"context"
	"strings"
	"time"

	"fyne.io/fyne/v2"
	"sovrel.local/sovrel/internal/update"
)

const (
	prefUpdateStartup             = "updates.checkAtStartup"
	prefUpdateCadence             = "updates.checkInterval"
	prefUpdateChannel             = "updates.channel"
	prefUpdateInstall             = "updates.installAutomatically"
	prefShowDockIcon              = "desktop.showDockIcon"
	prefNotifications             = "desktop.notifications"
	prefNotifyBackupFailures      = "desktop.notifyBackupFailures"
	prefNotifyMaintenanceFailures = "desktop.notifyMaintenanceFailures"
	prefNotifyBackupSuccess       = "desktop.notifyBackupSuccess"
	prefNotifyUpdates             = "desktop.notifyUpdates"
	prefLastNotifiedUpdate        = "updates.lastNotifiedVersion"
	prefLastAutoUpdateAttempt     = "updates.lastAutomaticAttempt"
	prefLastUpdateCheck           = "updates.lastCheck"
)

type desktopPreferences struct {
	QuietHours                string
	CheckAtStartup            bool
	CheckInterval             time.Duration
	Channel                   string
	AutoInstall               bool
	Notifications             bool
	NotifyBackupFailures      bool
	NotifyMaintenanceFailures bool
	NotifyBackupSuccess       bool
	NotifyUpdates             bool
}

type notificationOptions struct {
	QuietHours          string
	Enabled             bool
	BackupFailures      bool
	MaintenanceFailures bool
	BackupSuccess       bool
	Updates             bool
}

func (p desktopPreferences) notificationOptions() notificationOptions {
	return notificationOptions{
		QuietHours: p.QuietHours, Enabled: p.Notifications, BackupFailures: p.NotifyBackupFailures,
		MaintenanceFailures: p.NotifyMaintenanceFailures, BackupSuccess: p.NotifyBackupSuccess,
		Updates: p.NotifyUpdates,
	}
}

func loadDesktopPreferences(p fyne.Preferences) desktopPreferences {
	interval := p.StringWithFallback(prefUpdateCadence, "24h")
	if interval != "off" && interval != "6h" && interval != "24h" && interval != "168h" {
		interval = "24h"
	}
	var duration time.Duration
	if interval != "off" {
		duration, _ = time.ParseDuration(interval)
	}
	channel := p.StringWithFallback(prefUpdateChannel, "stable")
	if channel != "stable" && channel != "preview" {
		channel = "stable"
	}
	return desktopPreferences{
		QuietHours: p.String("desktop.quietHours"), CheckAtStartup: p.BoolWithFallback(prefUpdateStartup, true),
		CheckInterval:             duration,
		Channel:                   channel,
		AutoInstall:               p.BoolWithFallback(prefUpdateInstall, true),
		Notifications:             p.BoolWithFallback(prefNotifications, true),
		NotifyBackupFailures:      p.BoolWithFallback(prefNotifyBackupFailures, true),
		NotifyMaintenanceFailures: p.BoolWithFallback(prefNotifyMaintenanceFailures, true),
		NotifyBackupSuccess:       p.BoolWithFallback(prefNotifyBackupSuccess, false),
		NotifyUpdates:             p.BoolWithFallback(prefNotifyUpdates, true),
	}
}

func (u *desktopUI) readUpdatePolicy() (string, error) {
	if u.policyReader != nil {
		return u.policyReader()
	}
	return update.ReadAutomaticPolicy()
}

func (u *desktopUI) updatePreferences() (desktopPreferences, bool) {
	prefs := loadDesktopPreferences(u.app.Preferences())
	policy, err := u.readUpdatePolicy()
	if err != nil || policy == "" {
		return prefs, false
	}
	prefs.AutoInstall = policy != "off"
	if prefs.AutoInstall {
		prefs.Channel = policy
	}
	return prefs, true
}

func updateIntervalLabel(value time.Duration) string {
	switch value {
	case 6 * time.Hour:
		return "Every 6 hours"
	case 7 * 24 * time.Hour:
		return "Weekly"
	case 0:
		return "Never"
	default:
		return "Daily"
	}
}

func updateIntervalValue(label string) string {
	switch label {
	case "Every 6 hours":
		return "6h"
	case "Weekly":
		return "168h"
	case "Never":
		return "off"
	default:
		return "24h"
	}
}

func (u *desktopUI) monitorUpdates(ctx context.Context, checkOnOpen bool) {
	startupDelay := time.NewTimer(5 * time.Second)
	defer startupDelay.Stop()
	select {
	case <-ctx.Done():
		return
	case <-startupDelay.C:
	}
	prefs, _ := u.updatePreferences()
	if checkOnOpen && prefs.CheckAtStartup {
		u.checkUpdate()
	}
	timer := time.NewTicker(time.Minute)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			u.dispatch(u.maybeInstallUpdate)
			prefs, _ = u.updatePreferences()
			if prefs.CheckInterval == 0 {
				continue
			}
			last, err := time.Parse(time.RFC3339, u.app.Preferences().String(prefLastUpdateCheck))
			if err != nil || time.Since(last) >= prefs.CheckInterval {
				u.checkUpdate()
			}
		}
	}
}

func updateChannelLabel(channel string) string {
	if strings.EqualFold(channel, "preview") {
		return "Preview"
	}
	return "Stable"
}
