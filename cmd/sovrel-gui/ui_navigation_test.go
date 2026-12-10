package main

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/test"
	"sovrel.local/sovrel/internal/app"
	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/vault"
)

func testDesktop(t *testing.T) *desktopUI {
	t.Helper()
	a := test.NewApp()
	t.Cleanup(a.Quit)
	window := a.NewWindow("Sovrel")
	ui := newDesktopUI(a, window)
	// The Fyne test driver invokes Do inline on the caller's goroutine.
	// Serialize callbacks and test observations as the desktop event loop does.
	var uiLock sync.Mutex
	ui.dispatch = func(callback func()) {
		uiLock.Lock()
		defer uiLock.Unlock()
		callback()
	}
	window.SetContent(ui.content())
	window.Resize(fyne.NewSize(1100, 760))
	return ui
}

func waitDesktop(t *testing.T, ui *desktopUI, predicate func() bool) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		var ready bool
		ui.dispatch(func() { ready = predicate() })
		if ready {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatal("desktop did not reach the expected state")
}

func TestFirstPlanButtonUsesDefaultWithoutConfiguration(t *testing.T) {
	root := t.TempDir()
	t.Setenv("SOVREL_CONFIG", filepath.Join(root, "config.yaml"))
	u := testDesktop(t)
	test.Tap(u.newPlanButton)
	w := u.wizard
	if w == nil || w.planName != "default" || w.step != 0 || u.tabs.SelectedIndex() != plansView {
		t.Fatal("first plan must open a dedicated wizard using the default configuration")
	}
	test.Tap(w.next)
	if w.step != 0 || w.message.Text == "" {
		t.Fatal("wizard accepted a plan with no sources")
	}
	source := filepath.Join(root, "Documents")
	destination := filepath.Join(root, "disk")
	for _, dir := range []string{source, destination} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	w.addFolder(source)
	w.addFolder(source)
	if w.name.Text != "Documents" || len(w.sources) != 1 {
		t.Fatalf("folder suggestion or duplicate handling: %q, %v", w.name.Text, w.sources)
	}
	test.Tap(w.next)
	w.destination.local.SetText(source)
	test.Tap(w.next)
	waitDesktop(t, u, func() bool { return !w.working })
	if w.step != 1 || !strings.Contains(w.message.Text, "outside") {
		t.Fatal("wizard accepted the source itself as a destination")
	}
	w.destination.local.SetText(destination)
	test.Tap(w.next)
	waitDesktop(t, u, func() bool { return w.step == 2 })
	if _, err := os.Stat(app.DefaultConfigPath()); !os.IsNotExist(err) {
		t.Fatal("checking a destination configured a repository")
	}
	w.dialog.Hide()
	if candidate := availablePlanName("Mes Photos", []app.Plan{{Name: "default"}, {Name: "MES-PHOTOS"}}); candidate != "mes-photos-2" {
		t.Fatalf("unexpected next plan name %q", candidate)
	}
}

func TestFirstPlanButtonOffersRecoveryForExistingVault(t *testing.T) {
	root := t.TempDir()
	t.Setenv("SOVREL_CONFIG", filepath.Join(root, "config.yaml"))
	if err := os.WriteFile(filepath.Join(root, "vault.json"), []byte("existing"), 0600); err != nil {
		t.Fatal(err)
	}
	u := testDesktop(t)
	test.Tap(u.newPlanButton)
	if u.wizard == nil || !u.wizard.replacement || u.wizard.planName != "default" {
		t.Fatal("existing vault did not open the first plan recovery path")
	}
	u.wizard.dialog.Hide()
}

func TestPlanSetupAndRestoreNavigation(t *testing.T) {
	u := testDesktop(t)
	if len(u.tabs.Items) != 3 || u.tabs.Items[plansView].Text != "Plans" || u.tabs.Items[restoreView].Text != "Restore" || u.tabs.Items[activityView].Text != "Activity" {
		t.Fatal("primary navigation must show plans, restore and activity")
	}
	data := Overview{Plan: "default", Config: filepath.Join(t.TempDir(), "config.yaml")}
	u.renderOverview(data)
	if !u.backupButton.Disabled() {
		t.Fatal("backup enabled before folders were added")
	}
	data.Sources = []app.DesktopSource{{Job: "documents", Path: t.TempDir()}}
	u.renderOverview(data)
	if u.backupButton.Disabled() {
		t.Fatal("backup stayed disabled after adding a folder")
	}
	if !u.restore.restore.Disabled() {
		t.Fatal("restore was enabled before loading a backup")
	}
	u.restore.selected = model.Snapshot{ID: "selected"}
	u.restore.entriesReady = true
	u.restore.destination.SetText(filepath.Join(t.TempDir(), "restored"))
	if u.restore.restore.Disabled() {
		t.Fatal("restore stayed disabled after choosing a backup and destination")
	}
	u.restore.destination.SetText("relative-folder")
	if !u.restore.restore.Disabled() {
		t.Fatal("restore accepted a relative destination")
	}
}

func TestSetupRequiredClearsPreviousPlanState(t *testing.T) {
	u := testDesktop(t)
	u.renderOverview(Overview{Plan: "default", Config: "config.yaml", DesktopPlanState: app.DesktopPlanState{
		Sources: []app.DesktopSource{{Job: "documents", Path: t.TempDir()}},
	}})
	u.renderOverview(Overview{Plan: "new-plan", NeedsSetup: true})
	if !u.planSummary.Hidden || u.firstPlan.Hidden {
		t.Fatal("an incomplete plan displayed previous plan protection state")
	}
}

func TestPlanSelectionStaysOnRunningPlan(t *testing.T) {
	u := testDesktop(t)
	u.busy = true
	u.selectPlan("photos")
	if u.service.selectedPlan() != "default" {
		t.Fatal("plan changed during an operation")
	}
}

func TestSetupEncryptionChoicesMatchRepositoryModes(t *testing.T) {
	for label, expected := range map[string]string{
		"AES-256-GCM": "aes-256-gcm", "XChaCha20-Poly1305": "xchacha20-poly1305", "Off (no file encryption)": "off",
	} {
		if got := encryptionMode(label); got != expected {
			t.Fatalf("%q selected %q, want %q", label, got, expected)
		}
		if _, err := vault.NormalizeEncryption(encryptionMode(label)); err != nil {
			t.Fatalf("%q: %v", label, err)
		}
	}
}

func TestRestoreTreeFiltersFileAndPreservesFolders(t *testing.T) {
	entries := []app.RestoreEntry{{Path: "docs", Kind: "dir"}, {Path: "docs/photos/holiday.jpg", Kind: "file"}, {Path: "docs/email.txt", Kind: "file"}}
	children, folders := restoreTree(entries, "HOLIDAY")
	if len(children[""]) != 1 || !folders["docs/photos"] || len(children["docs"]) != 1 || len(children["docs/photos"]) != 1 {
		t.Fatalf("wrong filtered tree, %#v, %#v", children, folders)
	}
	occupied := t.TempDir()
	if err := os.WriteFile(filepath.Join(occupied, "original"), []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := confirmEmptyFolder(occupied); err == nil {
		t.Fatal("accepted an occupied restore folder")
	}
}

func TestRestorePointsWithTheSameDateRemainDistinct(t *testing.T) {
	u := testDesktop(t)
	first := model.Snapshot{ID: "123456789", Job: "documents", Host: "laptop", Created: time.Unix(1, 200)}
	second := model.Snapshot{ID: "abcdefghi", Job: first.Job, Host: first.Host, Created: time.Unix(1, 400)}
	yesterday := model.Snapshot{ID: "yesterday", Job: first.Job, Host: first.Host, Created: first.Created.AddDate(0, 0, -1)}
	u.restore.setSnapshots([]model.Snapshot{second, first, yesterday})
	for _, point := range []model.Snapshot{first, second} {
		if label := u.restore.snapshotText(point); !strings.HasSuffix(label, " · "+point.ID[:8]) {
			t.Fatalf("restore point lost its distinguishing suffix: %q", label)
		}
	}
	if label := u.restore.snapshotText(yesterday); label != u.restore.snapshotLabel(yesterday) {
		t.Fatalf("unambiguous restore point has an extra suffix: %q", label)
	}
}
