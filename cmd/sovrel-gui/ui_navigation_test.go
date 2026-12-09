package main

import (
	"path/filepath"
	"testing"

	"fyne.io/fyne/v2/test"
	"sovrel.local/sovrel/internal/vault"
)

func TestPlanSetupAndRestoreNavigation(t *testing.T) {
	a := test.NewApp()
	defer a.Quit()
	window := a.NewWindow("Sovrel")
	u := newDesktopUI(a, window)
	window.SetContent(u.content())
	u.renderOverview(Overview{})
	if !u.backupButton.Disabled() {
		t.Fatal("backup was enabled before a folder or database was added")
	}
	u.renderOverview(Overview{Sources: "documents\t" + t.TempDir()})
	if u.backupButton.Disabled() {
		t.Fatal("backup stayed disabled after adding a folder")
	}

	u.showSetup()
	if u.tabs.SelectedIndex() != 4 || !u.setupAccordion.Items[0].Open {
		t.Fatal("creating a plan did not reveal the setup form")
	}
	if !u.restoreButton.Disabled() {
		t.Fatal("restore was enabled without a restore point or destination")
	}
	u.snapshotIDs["sample restore point"] = "snapshot-id"
	u.snapshots.Options = []string{"sample restore point"}
	u.snapshots.Refresh()
	u.snapshots.SetSelected("sample restore point")
	u.restoreDestination.SetText(filepath.Join(t.TempDir(), "restored"))
	if u.restoreButton.Disabled() {
		t.Fatal("restore stayed disabled after choosing a point and destination")
	}
	u.restoreDestination.SetText(" ")
	if !u.restoreButton.Disabled() {
		t.Fatal("restore remained enabled after clearing the destination")
	}
}

func TestSetupPromptDoesNotReopenAfterUserNavigatesAway(t *testing.T) {
	a := test.NewApp()
	defer a.Quit()
	window := a.NewWindow("Sovrel")
	u := newDesktopUI(a, window)
	window.SetContent(u.content())
	u.showSetupForPlan("default")
	if u.tabs.SelectedIndex() != 4 {
		t.Fatal("first-time setup did not open")
	}
	u.tabs.SelectIndex(0)
	u.showSetupForPlan("default")
	if u.tabs.SelectedIndex() != 0 {
		t.Fatal("refresh interrupted navigation by reopening setup")
	}
	u.showSetupForPlan("photos")
	if u.tabs.SelectedIndex() != 4 {
		t.Fatal("setup for a different plan did not open")
	}
}

func TestSetupRequiredClearsPreviousPlanState(t *testing.T) {
	a := test.NewApp()
	defer a.Quit()
	window := a.NewWindow("Sovrel")
	u := newDesktopUI(a, window)
	window.SetContent(u.content())
	u.renderOverview(Overview{Sources: "Documents\t" + t.TempDir(), Snapshots: "id\t2026-12-09T12:00:00Z\thost\tDocuments"})
	u.renderSetupRequired("new-plan")
	if !u.backupButton.Disabled() || u.lastBackup.Text != "No backups yet" || u.sourceCount.Text != "No folders added" || u.protectionCard.Title != "Complete setup to protect this plan" {
		t.Fatal("an incomplete plan displayed previous plan protection state")
	}
}

func TestPlanSelectionStaysOnRunningPlan(t *testing.T) {
	a := test.NewApp()
	defer a.Quit()
	window := a.NewWindow("Sovrel")
	u := newDesktopUI(a, window)
	window.SetContent(u.content())
	u.planSelect.Options = []string{"default", "photos"}
	u.planSelect.Refresh()
	u.busy = true
	u.planSelect.SetSelected("photos")
	if u.planSelect.Selected != "default" || u.service.selectedPlan() != "default" {
		t.Fatal("plan picker showed another plan while an operation was still running")
	}
}

func TestSetupEncryptionChoicesMatchRepositoryModes(t *testing.T) {
	for label, expected := range map[string]string{
		"AES-256-GCM":              "aes-256-gcm",
		"XChaCha20-Poly1305":       "xchacha20-poly1305",
		"Off (no file encryption)": "off",
	} {
		if got := encryptionMode(label); got != expected {
			t.Fatalf("%q selected %q, want %q", label, got, expected)
		}
		if _, err := vault.NormalizeEncryption(encryptionMode(label)); err != nil {
			t.Fatalf("%q is rejected by the repository: %v", label, err)
		}
	}
}
