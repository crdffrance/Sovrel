package main

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/godbus/dbus/v5"
)

// Fyne exposes the tray API even when no desktop component displays the icon.
// Query the same session connection used by fyne.io/systray.
func trayReachable(ctx context.Context) bool {
	bus, err := dbus.SessionBus()
	if err != nil {
		return false
	}
	query, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	const watcher = "org.kde.StatusNotifierWatcher"
	obj := bus.Object(watcher, "/StatusNotifierWatcher")
	var props map[string]dbus.Variant
	if err := obj.CallWithContext(query, "org.freedesktop.DBus.Properties.GetAll", dbus.FlagNoAutoStart, watcher).Store(&props); err != nil {
		return false
	}
	host, _ := props["IsStatusNotifierHostRegistered"].Value().(bool)
	items, _ := props["RegisteredStatusNotifierItems"].Value().([]string)
	return host && hasTrayItem(bus.Names(), items)
}

func hasTrayItem(names, items []string) bool {
	for _, item := range items {
		owner, path, _ := strings.Cut(item, "/")
		if owner != "" && (path == "" || path == "StatusNotifierItem") && slices.Contains(names, owner) {
			return true
		}
	}
	return false
}

// An explicit close can quit an idle desktop. Losing the panel or signing
// in without one must never quit the application or interrupt a restore.
func (u *desktopUI) guardHiddenWindow(parent context.Context, closing bool) {
	if u.stopTrayGuard != nil {
		u.stopTrayGuard()
	}
	ctx, cancel := context.WithCancel(parent)
	u.stopTrayGuard = cancel
	// A fast operation can finish during the registration check. Keep its
	// result available if it was in progress when the user closed the window.
	mayQuit := closing && u.trayIdle()
	go func() {
		delay := 12 * time.Second // allow session autostart and tray registration
		if closing {
			delay = 0
		}
		timer := time.NewTimer(delay)
		defer timer.Stop()
		misses := 0
		for {
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
			}
			if trayReachable(ctx) {
				mayQuit = false
				misses = 0
				timer.Reset(20 * time.Second)
				continue
			}
			misses++
			if misses == 1 {
				timer.Reset(1500 * time.Millisecond)
				continue
			}
			if ctx.Err() == nil {
				u.dispatch(func() {
					if ctx.Err() == nil && u.windowHidden {
						u.trayUnavailable(mayQuit, u.app.Quit)
					}
				})
			}
			return
		}
	}()
}

func (u *desktopUI) trayIdle() bool {
	return !u.busy && !u.startingScheduleAgent && u.wizard == nil && u.recoveryWizard == nil
}

func (u *desktopUI) trayUnavailable(mayQuit bool, quit func()) {
	if mayQuit && u.trayIdle() {
		quit()
		return
	}
	u.showDesktopWindow()
	u.status.SetText(tr("The system tray is unavailable. Minimize this window to keep the app running."))
}
