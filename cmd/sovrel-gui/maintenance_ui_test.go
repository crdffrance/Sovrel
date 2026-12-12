package main

import (
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/widget"
	"sovrel.local/sovrel/internal/app"
	"sovrel.local/sovrel/internal/vault"
)

func TestPlanMenusShowRepositoryEncryption(t *testing.T) {
	for _, mode := range []struct{ cipher, label string }{
		{vault.EncryptionAES, "AES-256-GCM"},
		{vault.EncryptionXChaCha, "XChaCha20-Poly1305"},
		{vault.EncryptionOff, "Off (no file encryption)"},
	} {
		t.Run(mode.cipher, func(t *testing.T) {
			root := t.TempDir()
			config := filepath.Join(root, "config.yaml")
			t.Setenv("SOVREL_CONFIG", config)
			if _, err := app.SetupDesktop(t.Context(), app.DesktopSetup{
				Host: "test", Source: t.TempDir(), RepositoryType: "local", LocalPath: filepath.Join(root, "repository"),
				Encryption: mode.cipher, Phrase: "Disposable phrase for testing plan details",
			}); err != nil {
				t.Fatal(err)
			}
			u := testDesktop(t)
			plans, err := u.service.PlanInfo()
			if err != nil || len(plans) != 1 {
				t.Fatalf("plan list: %v, %v", plans, err)
			}
			u.lastPlans = plans
			u.renderOverview(u.service.Overview())
			test.TapSecondary(u.planRows.Objects[0].(*planRow))
			popup, ok := u.window.Canvas().Focused().(*widget.PopUpMenu)
			if !ok {
				t.Fatal("plan context menu did not open")
			}
			labels := map[string]bool{}
			for _, row := range popup.Items {
				item, ok := row.(fyne.Widget)
				if !ok {
					continue
				}
				for _, object := range test.WidgetRenderer(item).Objects() {
					if label, ok := object.(*canvas.Text); ok {
						labels[label.Text] = true
					}
				}
			}
			for _, label := range []string{"Encryption · " + mode.label, "Compression · Fast (default)", "Retention · Days 30"} {
				if !labels[label] {
					t.Errorf("missing plan menu item %q", label)
				}
			}
			popup.Hide()

			u.showPlanEditor()
			tabs, ok := journeyDialogObject(u.window.Canvas(), func(object fyne.CanvasObject) bool {
				_, ok := object.(*container.AppTabs)
				return ok
			}).(*container.AppTabs)
			if !ok {
				t.Fatal("plan editor did not open")
			}
			tabs.SelectIndex(2)
			if label := journeyDialogObject(u.window.Canvas(), func(object fyne.CanvasObject) bool {
				value, ok := object.(*widget.Label)
				return ok && value.Text == mode.label
			}); label == nil {
				t.Errorf("maintenance did not show %q", mode.label)
			}
		})
	}
}

func TestPlanMaintenanceCanSaveAndPreviewRetention(t *testing.T) {
	root := t.TempDir()
	config := filepath.Join(root, "config.yaml")
	t.Setenv("SOVREL_CONFIG", config)
	source := filepath.Join(root, "source")
	if err := os.Mkdir(source, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "sample.txt"), []byte("keep this"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := app.SetupDesktop(t.Context(), app.DesktopSetup{
		Host: "test", Source: source, RepositoryType: "local", LocalPath: filepath.Join(root, "repository"),
		Encryption: vault.EncryptionOff,
	}); err != nil {
		t.Fatal(err)
	}
	if err := app.Run(t.Context(), []string{"--config", config, "backup", "--all"}, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	u := testDesktop(t)
	canvas := u.window.Canvas()
	openMaintenance := func() {
		t.Helper()
		u.renderOverview(u.service.Overview())
		u.showPlanEditor()
		tabs, ok := journeyDialogObject(canvas, func(object fyne.CanvasObject) bool {
			_, ok := object.(*container.AppTabs)
			return ok
		}).(*container.AppTabs)
		if !ok {
			t.Fatal("plan editor tabs were not shown")
		}
		tabs.SelectIndex(2)
	}
	change := func(option, apply string) {
		t.Helper()
		openMaintenance()
		control := journeyDialogObject(canvas, func(object fyne.CanvasObject) bool {
			selectField, ok := object.(*widget.Select)
			return ok && slices.Contains(selectField.Options, option)
		}).(*widget.Select)
		control.SetSelected(option)
		test.Tap(journeyDialogButton(canvas, apply))
	}
	u.dispatch(func() {
		change("Daily, weekly and monthly", "Save retention")
	})
	waitDesktop(t, u, func() bool { return !u.busy })
	u.dispatch(func() {
		change("Balanced", "Save compression")
	})
	waitDesktop(t, u, func() bool { return !u.busy })
	state, err := app.ReadDesktopPlan(config)
	if err != nil || state.Retention == nil || state.Retention.Daily != 7 || state.Retention.Weekly != 4 ||
		state.Retention.Monthly != 12 || state.Compression != "balanced" {
		t.Fatalf("unexpected saved maintenance settings: %+v, %v", state, err)
	}
	u.dispatch(func() {
		openMaintenance()
		test.Tap(journeyDialogButton(canvas, "Retention preview"))
	})
	waitDesktop(t, u, func() bool { return !u.busy })
	u.dispatch(func() {
		preview := journeyDialogObject(canvas, func(object fyne.CanvasObject) bool {
			label, ok := object.(*widget.Label)
			return ok && strings.Contains(label.Text, "keep snapshot") && strings.Contains(label.Text, "expired_snapshots=0")
		})
		if preview == nil {
			t.Fatal("the preview did not display the retention result")
		}
	})
}
