package main

import (
	"testing"
	"time"

	"fyne.io/fyne/v2/test"
)

func TestDesktopPreferencesDefaultsAndPersistence(t *testing.T) {
	a := test.NewApp()
	defer a.Quit()
	p := a.Preferences()
	defaults := loadDesktopPreferences(p)
	if !defaults.CheckAtStartup || defaults.CheckInterval != 24*time.Hour || defaults.Channel != "stable" || !defaults.AutoInstall ||
		!defaults.Notifications || !defaults.NotifyBackupFailures || !defaults.NotifyMaintenanceFailures || defaults.NotifyBackupSuccess || !defaults.NotifyUpdates {
		t.Fatalf("unexpected defaults: %+v", defaults)
	}
	p.SetString(prefUpdateChannel, "preview")
	p.SetString(prefUpdateCadence, "168h")
	p.SetBool(prefUpdateInstall, false)
	p.SetBool(prefNotifications, false)
	p.SetBool(prefNotifyBackupSuccess, true)
	p.SetBool(prefNotifyMaintenanceFailures, false)
	got := loadDesktopPreferences(p)
	if got.Channel != "preview" || got.CheckInterval != 7*24*time.Hour || got.AutoInstall || got.Notifications || !got.NotifyBackupSuccess || got.NotifyMaintenanceFailures {
		t.Fatalf("preferences were not loaded: %+v", got)
	}
	p.SetString(prefUpdateChannel, "unknown")
	p.SetString(prefUpdateCadence, "unbounded")
	got = loadDesktopPreferences(p)
	if got.Channel != "stable" || got.CheckInterval != 24*time.Hour {
		t.Fatalf("invalid preferences were not normalized: %+v", got)
	}
}
