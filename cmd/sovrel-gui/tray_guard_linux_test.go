package main

import (
	"context"
	"testing"
)

func TestTrayItemRegistration(t *testing.T) {
	names := []string{":1.1", "org.kde.StatusNotifierItem-123-1"}
	for _, tc := range []struct {
		item string
		want bool
	}{
		{":1.1/StatusNotifierItem", true},
		{"org.kde.StatusNotifierItem-123-1/StatusNotifierItem", true},
		{"org.kde.StatusNotifierItem-123-1", true},
		{":1.10/StatusNotifierItem", false},
		{":1.1/AnotherItem", false},
		{"", false},
	} {
		if got := hasTrayItem(names, []string{":1.2/StatusNotifierItem", tc.item}); got != tc.want {
			t.Errorf("%q matched=%t", tc.item, got)
		}
	}
}

func TestTrayUnavailable(t *testing.T) {
	u := testDesktop(t)
	count := 0
	quit := func() { count++ }
	u.busy = true
	mayQuit := u.trayIdle()
	u.busy = false
	u.windowHidden = true
	u.trayUnavailable(mayQuit, quit)
	if count != 0 || u.windowHidden {
		t.Fatal("lost the result of an operation that completed while checking the tray")
	}
	for _, tc := range []struct{ closing, busy, starting, quit bool }{
		{false, false, false, false},
		{true, true, false, false},
		{true, false, true, false},
		{true, false, false, true},
	} {
		u.windowHidden, u.busy, u.startingScheduleAgent = true, tc.busy, tc.starting
		guard, cancel := context.WithCancel(t.Context())
		u.stopTrayGuard = cancel
		u.trayUnavailable(tc.closing, quit)
		if tc.quit {
			if count != 1 {
				t.Error("idle close without a tray should quit")
			}
		} else if count != 0 || u.windowHidden || guard.Err() == nil || u.status.Text == "" {
			t.Errorf("no visible fallback for %+v", tc)
		}
		cancel()
	}
}
