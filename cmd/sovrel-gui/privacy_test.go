package main

import (
	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/widget"
	"testing"
	"time"
)

func TestPrivacyLock(t *testing.T) {
	const secret = "a sample test password"
	u := testDesktop(t)
	u.tray = &backupTray{}
	canvas := u.window.(*privateWindow).canvas.Canvas
	content := u.window.Content()
	u.lockDesktop()
	if content != u.window.Content() {
		t.Fatal("locked without opt-in")
	}
	record := privacyRecord(secret, false)
	if acceptsPassword("malformed", secret) || acceptsPassword(record+"x", secret) || privacyRecord(secret, false) == record {
		t.Fatal("invalid record handling")
	}
	u.app.Preferences().SetString(privacyKey, record)
	u.showPreferences()
	old := canvas.Overlays().Top()
	u.lockDesktop()
	if !u.privacy.locked || u.window.Content() == content || old == nil || canvas.Overlays().Top() != nil || !u.trayBackupAction().Disabled {
		t.Fatal("content remains accessible")
	}
	dialog.ShowInformation("private result", "backup name", u.window)
	if len(u.privacy.held) != 2 || canvas.Overlays().Top() != nil {
		t.Fatal("async result visible on lock screen")
	}
	result := make(chan func(), 1)
	u.dispatch = func(f func()) { result <- f }
	submit := func(v string) {
		e := u.privacy.entry
		e.SetText(v)
		e.OnSubmitted(e.Text)
	}
	wait := func() {
		select {
		case f := <-result:
			f()
		case <-time.After(10 * time.Second):
			t.Fatal("unlock timed out")
		}
	}
	submit("incorrect")
	wait()
	if !u.privacy.locked || u.privacy.entry.Text != "" {
		t.Fatal("incorrect password accepted or retained")
	}
	submit(secret)
	u.lockDesktop()
	wait()
	if !u.privacy.locked {
		t.Fatal("stale callback unlocked session")
	}
	submit(secret)
	wait()
	if u.privacy.locked || u.window.Content() != content || len(canvas.Overlays().List()) != 2 || canvas.Overlays().List()[0] != old || u.trayBackupAction().Disabled {
		t.Fatal("did not restore dialogs or tray")
	}
}
func TestPrivacySettings(t *testing.T) {
	u := testDesktop(t)
	u.showPreferences()
	q := make(chan func(), 1)
	u.dispatch = func(f func()) { q <- f }
	canvas := u.window.Canvas()
	const pass = "this is only a dummy"
	for i, label := range []string{"Set app password", "Remove app password", "Remove app password"} {
		button := journeyDialogButton(canvas, label)
		if button == nil {
			t.Fatal(label)
		}
		test.Tap(button)
		entries := map[*widget.Entry]bool{}
		journeyDialogObject(canvas, func(o fyne.CanvasObject) bool {
			if f, ok := o.(*widget.Form); ok {
				for _, item := range f.Items {
					if e, ok := item.Widget.(*widget.Entry); ok && e.Password {
						entries[e] = true
					}
				}
			}
			return false
		})
		if len(entries) == 0 {
			t.Fatal("missing input")
		}
		for e := range entries {
			if i == 1 {
				e.SetText("wrong")
			} else {
				e.SetText(pass)
			}
		}
		test.Tap(journeyDialogButton(canvas, label))
		select {
		case cb := <-q:
			cb()
		case <-time.After(10 * time.Second):
			t.Fatal(label)
		}
		if i == 1 {
			test.Tap(journeyDialogButton(canvas, "Cancel"))
		}
		if (u.app.Preferences().String(privacyKey) != "") != (i < 2) {
			t.Fatal(label)
		}
	}
}
