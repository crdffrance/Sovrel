package main

import (
	"path/filepath"
	"testing"

	"fyne.io/fyne/v2/test"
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
