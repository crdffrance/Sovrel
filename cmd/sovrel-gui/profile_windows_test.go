//go:build windows

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/widget"
	"golang.org/x/sys/windows"
	"sovrel.local/sovrel/internal/app"
	"sovrel.local/sovrel/internal/privatefile"
	"sovrel.local/sovrel/internal/update"
	"time"
)

func TestWindowsPlanApprovalBeforeWizard(t *testing.T) {
	if windows.GetCurrentProcessToken().IsElevated() {
		t.Skip("requires a standard desktop token")
	}
	t.Setenv("SOVREL_CONFIG", "")
	u := testDesktop(t)
	for _, open := range []func(){func() { test.Tap(u.newPlanButton) }, func() { u.protectRestoredFolder(t.TempDir()) }} {
		open()
		cancel := journeyDialogButton(u.window.Canvas(), "Cancel")
		if u.wizard != nil || cancel == nil || journeyDialogButton(u.window.Canvas(), "Continue") == nil {
			t.Fatal("system plan wizard must ask before collecting data")
		}
		test.Tap(cancel)
		if u.wizard != nil {
			t.Fatal("cancel opened the wizard")
		}
	}
	if _, err := app.SetupDesktop(context.Background(), app.DesktopSetup{}); !errors.Is(err, privatefile.ErrProfileApproval) {
		t.Fatalf("setup: %v", err)
	}
	if _, err := app.ResumeDesktopSetup(context.Background(), "default"); !errors.Is(err, privatefile.ErrProfileApproval) {
		t.Fatalf("resume: %v", err)
	}
	t.Setenv("SOVREL_CONFIG", filepath.Join(filepath.Dir(app.DefaultConfigPath()), "plans", "example", "config.yaml"))
	if !errors.Is(app.CheckDesktopSetupAccess(), privatefile.ErrProfileApproval) {
		t.Fatal("nested profile accepted")
	}
	t.Setenv("SOVREL_CONFIG", filepath.Join(t.TempDir(), "config.yaml"))
	if err := app.CheckDesktopSetupAccess(); err != nil {
		t.Fatalf("personal profile: %v", err)
	}
	test.Tap(u.newPlanButton)
	if u.wizard == nil || u.wizard.step != 0 {
		t.Fatal("personal profile blocked")
	}
	u.wizard.dialog.Hide()
}

func TestWindowsPlanApprovalTranslated(t *testing.T) {
	old := desktopMessages
	t.Cleanup(func() { desktopMessages = old })
	var err error
	desktopMessages, err = loadDesktopMessages("fr")
	if err != nil {
		t.Fatal(err)
	}
	msg := destinationError(app.DesktopSetup{}, fmt.Errorf("setup: %w", privatefile.ErrProfileApproval))
	if !strings.Contains(msg, "administrateur") || strings.Contains(msg, "approval") {
		t.Fatal(msg)
	}
	if destinationError(app.DesktopSetup{}, os.ErrPermission) != os.ErrPermission.Error() {
		t.Fatal("destination permissions were mistaken for UAC")
	}
}

func TestWindowsPlanApprovalLegacyFixture(t *testing.T) {
	if os.Getenv("SOVREL_TEST_LEGACY_PROFILE") != "1" {
		t.Skip("requires disposable Windows installation")
	}
	t.Setenv("SOVREL_CONFIG", "")
	if !errors.Is(app.ValidateWindowsDesktopProfile(), app.ErrWindowsProfileACL) {
		t.Fatal("legacy profile was not detected")
	}
	if _, err := update.TrustedWindowsDesktopTargets(); err != nil {
		t.Fatal(err)
	}
}

func TestWindowsPlanApprovalReview(t *testing.T) {
	for _, success := range []bool{false, true} {
		t.Run(fmt.Sprint(success), func(t *testing.T) {
			u := testDesktop(t)
			done := make(chan func(), 1)
			called := make(chan struct{}, 1)
			content := profileReviewContent(u.window, func(f func()) { done <- f }, func() (string, error) {
				called <- struct{}{}
				if success {
					return "Verified test plan", nil
				}
				return "", errors.New("old task is present")
			})
			d := dialog.NewCustomWithoutButtons("Review", content, u.window)
			d.Show()
			if len(called) != 0 {
				t.Fatal("migration ran without consent")
			}
			approve := journeyDialogButton(u.window.Canvas(), "Secure profile")
			if approve == nil {
				t.Fatal("missing explicit migration approval")
			}
			test.Tap(approve)
			if !approve.Disabled() {
				t.Fatal("can start two migrations")
			}
			select {
			case f := <-done:
				f()
			case <-time.After(5 * time.Second):
				t.Fatal("review did not finish")
			}
			check := func(s string) bool {
				return journeyDialogObject(u.window.Canvas(), func(o fyne.CanvasObject) bool {
					label, ok := o.(*widget.Label)
					return ok && strings.Contains(label.Text, s)
				}) != nil
			}
			if len(called) != 1 || approve.Visible() || check("agent enable") != success || check("old task is present") == success || check("Verified test plan") != success {
				t.Fatal("incorrect review result or approval advice")
			}
			d.Hide()
		})
	}
}
