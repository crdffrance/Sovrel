//go:build darwin && cgo && !ci

package main

import (
	"net/url"
	"os"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/test"
	"golang.org/x/text/unicode/norm"
	"sovrel.local/sovrel/cmd/sovrel-gui/internal/testpasteboard"
)

func TestMacFileService(t *testing.T) {
	if os.Getenv("SOVREL_TEST_FILE_SERVICE") != "1" {
		t.Skip("requires a native Mac desktop session")
	}
	if os.Getenv("SOVREL_BUNDLE_CHILD") != "1" {
		runMacTestChild(t)
		return
	}
	u := installedDesktop
	fyne.DoAndWait(func() { installFileService(u) })
	defer fileServiceUI.Store(nil)
	var checkFolder func(string)
	if os.Getenv("SOVREL_TEST_OPEN_FOLDER") == "1" {
		checkFolder = func(dir string) {
			fyne.DoAndWait(func() {
				app := &observedMacApp{App: u.app}
				u.app = app
				defer func() { u.app = app.App }()
				test.Tap(u.fx.notice.action)
				got, err := url.Parse(app.opened)
				if err != nil || got.Scheme != "file" || got.Host != "" || got.Fragment != "" || got.RawQuery != "" || got.Path != dir || app.err != nil {
					t.Errorf("unexpected Finder handoff %q (%v, %v)", app.opened, err, app.err)
				}
			})
			until := time.Now().Add(8 * time.Second)
			for time.Now().Before(until) {
				if testpasteboard.FinderActive() {
					t.Log("Finder active after opening the restored directory")
					return
				}
				time.Sleep(100 * time.Millisecond)
			}
			t.Error("Finder did not become active after the restore")
		}
	}
	fileCopyJourney(t, u, fyne.DoAndWait, func(file string) {
		fyne.DoAndWait(func() {
			u.privacy.locked = true
			if got := testpasteboard.Request(file, true); got != 0 {
				t.Errorf("expected a refusal for two files, got %d", got)
			}
			if got := testpasteboard.Request(file, false); got != 1 {
				t.Errorf("native request failed, got %d", got)
			}
		})
		waitInstalledDesktop(t, fyne.DoAndWait, func() bool { return u.pendingSource != "" })
		fyne.DoAndWait(func() {
			name := u.pendingSource
			if norm.NFC.String(name) != norm.NFC.String(file) || u.window.Canvas().Overlays().Top() != nil {
				t.Error("service lost a path or exposed a request while locked")
			}
			u.privacy.locked = false
			u.pendingSource = ""
			u.fileRequest(name)
		})
		if t.Failed() {
			t.FailNow()
		}
	}, checkFolder)
}

// Observe the URL while keeping the real desktop opener in the test path.
type observedMacApp struct {
	fyne.App
	opened string
	err    error
}

func (a *observedMacApp) OpenURL(location *url.URL) error {
	a.opened = location.String()
	a.err = a.App.OpenURL(location)
	return a.err
}
