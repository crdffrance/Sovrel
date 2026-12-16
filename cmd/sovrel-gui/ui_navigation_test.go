package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/lang"
	"fyne.io/fyne/v2/storage"
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/widget"
	"sovrel.local/sovrel/internal/app"
	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/vault"
)

func testDesktop(t *testing.T) *desktopUI {
	t.Helper()
	return testDesktopWithTheme(t, sovrelTheme{})
}

func testDesktopWithTheme(t *testing.T, desktopTheme fyne.Theme) *desktopUI {
	t.Helper()
	a := test.NewApp()
	a.Settings().SetTheme(desktopTheme)
	window := a.NewWindow(productName)
	ui := newDesktopUI(a, window)
	// The Fyne test driver invokes Do inline on the caller's goroutine.
	// Serialize callbacks and close the dispatcher before the next test's app starts.
	var uiLock sync.Mutex
	closed := false
	t.Cleanup(func() {
		uiLock.Lock()
		closed = true
		uiLock.Unlock()
		a.Quit()
	})
	ui.dispatch = func(callback func()) {
		uiLock.Lock()
		defer uiLock.Unlock()
		if !closed {
			callback()
		}
	}
	window.SetContent(ui.content())
	window.Resize(fyne.NewSize(1100, 760))
	return ui
}

func TestSettingsTabsKeepPreferencesAndUpdateActions(t *testing.T) {
	u := testDesktop(t)
	u.window.Resize(fyne.NewSize(800, 600))
	u.showPreferences()
	canvas := u.window.Canvas()
	if journeyDialogButton(canvas, "About "+productName) == nil {
		t.Fatal("Desktop settings should include About " + productName)
	}
	u.preferences.SelectIndex(1)
	control, ok := journeyDialogObject(canvas, func(object fyne.CanvasObject) bool {
		check, ok := object.(*widget.Check)
		return ok && check.Text == "Enable system notifications"
	}).(*widget.Check)
	if !ok || !control.Checked {
		t.Fatal("Notifications settings should show the enabled preference")
	}
	test.Tap(control)
	if loadDesktopPreferences(u.app.Preferences()).Notifications {
		t.Fatal("Notifications setting was not saved")
	}
	if button := journeyDialogButton(canvas, "Send test notification"); button == nil || !button.Disabled() {
		t.Fatal("Test notification should be disabled when notifications are off")
	}
	u.preferences.SelectIndex(2)
	for _, label := range []string{"Check now", installUpdateAction, rollbackUpdateAction} {
		if journeyDialogButton(canvas, label) == nil {
			t.Errorf("Updates settings should include %q", label)
		}
	}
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
	if w.step != 1 || !strings.Contains(w.destination.checkStatus.Text, "outside") {
		t.Fatal("wizard accepted the source itself as a destination")
	}
	w.destination.local.SetText(destination)
	if w.destination.checkStatus.Text != "" {
		t.Fatal("editing destination settings kept the old result")
	}
	test.Tap(w.next)
	waitDesktop(t, u, func() bool { return w.step == 2 })
	if _, err := os.Stat(app.DefaultConfigPath()); !os.IsNotExist(err) {
		t.Fatal("checking a destination configured a repository")
	}
	w.dialog.Hide()
	if candidate := availablePlanName("Mes Photos", []app.Plan{{Name: "default"}, {Name: "MES-PHOTOS"}}, app.DefaultConfigPath()); candidate != "mes-photos-2" {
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

func TestPlanScheduleSavesAutomatically(t *testing.T) {
	root := t.TempDir()
	config := filepath.Join(root, "config.yaml")
	t.Setenv("SOVREL_CONFIG", config)
	source, destination := filepath.Join(root, "Documents"), filepath.Join(root, "Backup disk")
	for _, path := range []string{source, destination} {
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := app.SetupDesktop(t.Context(), app.DesktopSetup{
		Host: "test", Source: source, RepositoryType: "local", LocalPath: destination, Encryption: vault.EncryptionOff,
		BackupInterval: "6h", BackupTime: "02:15", VerifyInterval: "30d", PruneInterval: "off",
	}); err != nil {
		t.Fatal(err)
	}
	u := testDesktop(t)
	u.renderOverview(u.service.Overview())
	test.Tap(u.editPlanButton)
	canvas := u.window.Canvas()
	editor := canvas.Overlays().Top()
	tabs, ok := journeyDialogObject(canvas, func(object fyne.CanvasObject) bool {
		_, ok := object.(*container.AppTabs)
		return ok
	}).(*container.AppTabs)
	if !ok {
		t.Fatal("plan editor tabs did not open")
	}
	tabs.SelectIndex(1)
	if journeyDialogButton(canvas, "Save schedule") != nil {
		t.Fatal("schedule still requires a Save button")
	}
	form := func(label string) *widget.Form {
		t.Helper()
		f, ok := journeyDialogObject(canvas, func(object fyne.CanvasObject) bool {
			f, ok := object.(*widget.Form)
			return ok && len(f.Items) > 0 && f.Items[0].Text == label
		}).(*widget.Form)
		if !ok {
			t.Fatalf("schedule is missing %q", label)
		}
		return f
	}
	cadence := form("Frequency").Items[0].Widget.(*widget.SelectEntry)
	clockForm := form("Daily at (local time)")
	clock := clockForm.Items[0].Widget.(*widget.Entry)
	if clockForm.Visible() {
		t.Fatal("a fixed-interval schedule shows a daily clock")
	}
	u.dispatch(func() {
		cadence.SetText("12h")
		cadence.SetText(tr("Every 7 days"))
	})
	waitDesktop(t, u, func() bool { return u.overview.BackupInterval == "7d" })
	u.dispatch(func() { cadence.SetText(tr("Daily")) })
	waitDesktop(t, u, func() bool { return u.overview.BackupInterval == "daily" })
	u.dispatch(func() {
		if canvas.Overlays().Top() != editor || !clockForm.Visible() {
			t.Fatal("schedule change closed the editor or failed to reveal the daily time")
		}
		clock.SetText("25:00")
	})
	waitDesktop(t, u, func() bool {
		return journeyDialogObject(canvas, func(object fyne.CanvasObject) bool {
			label, ok := object.(*widget.Label)
			return ok && strings.Contains(label.Text, "daily time must be HH:MM")
		}) != nil
	})
	if state, err := app.ReadDesktopPlan(config); err != nil || state.BackupTime != "02:15" {
		t.Fatalf("invalid time was saved: %q, %v", state.BackupTime, err)
	}
	u.dispatch(func() {
		clock.SetText("03:45")
		maintenance := journeyDialogObject(canvas, func(object fyne.CanvasObject) bool {
			_, ok := object.(*widget.Accordion)
			return ok
		}).(*widget.Accordion)
		maintenance.Open(0)
		verify := maintenance.Items[0].Detail.(*widget.Form).Items[0].Widget.(*widget.SelectEntry)
		verify.SetText(tr("Every 7 days"))
		test.Tap(journeyDialogButton(canvas, "Done"))
	})
	waitDesktop(t, u, func() bool { return u.overview.BackupTime == "03:45" && u.overview.VerifyInterval == "7d" })
}

func TestPlanEditorStaysOpenWhileEditingFolders(t *testing.T) {
	root := t.TempDir()
	config := filepath.Join(root, "config.yaml")
	t.Setenv("SOVREL_CONFIG", config)
	initial := filepath.Join(root, "Documents")
	photos := filepath.Join(root, "Photos")
	projects := filepath.Join(root, "Projects")
	repository := filepath.Join(root, "Backup disk")
	for _, path := range []string{initial, photos, projects} {
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := app.SetupDesktop(t.Context(), app.DesktopSetup{
		Host: "test", Source: initial, RepositoryType: "local", LocalPath: repository, Encryption: vault.EncryptionOff,
	}); err != nil {
		t.Fatal(err)
	}
	u := testDesktop(t)
	u.renderOverview(u.service.Overview())
	test.Tap(u.editPlanButton)
	canvas := u.window.Canvas()
	editor := canvas.Overlays().Top()
	if editor == nil {
		t.Fatal("plan editor did not open")
	}
	tap := func(label string) {
		t.Helper()
		button := journeyDialogButton(canvas, label)
		if button == nil || button.Disabled() {
			t.Fatalf("dialog button %q is unavailable", label)
		}
		test.Tap(button)
	}
	pick := func(path, button string) {
		t.Helper()
		u.dispatch(func() {
			// Start the real folder chooser at the desired path for each selection.
			u.app.Preferences().SetString("fyne:fileDialogLastFolder", storage.NewFileURI(path).String())
			tap("Add folder…")
			if canvas.Overlays().Top() == editor {
				t.Fatal("folder chooser did not open")
			}
			tap(lang.L(button))
		})
	}
	findLabel := func(text string) bool {
		return journeyDialogObject(canvas, func(object fyne.CanvasObject) bool {
			label, ok := object.(*widget.Label)
			return ok && label.Visible() && strings.Contains(label.Text, text)
		}) != nil
	}
	waitForChange := func(number, count int, operation, outcome string) {
		t.Helper()
		waitDesktop(t, u, func() bool {
			return !u.busy && len(u.results) == number && len(u.overview.Sources) == count
		})
		u.dispatch(func() {
			if canvas.Overlays().Top() != editor {
				t.Fatal("editing folders closed or replaced the plan editor")
			}
			if result := u.results[0]; result.Operation != operation || result.Outcome != outcome {
				t.Fatalf("unexpected folder operation result: %+v", result)
			}
		})
	}
	pick(photos, "Open")
	waitForChange(1, 2, "Add folder", "Completed")
	pick(repository, "Open")
	waitForChange(2, 2, "Add folder", "Needs attention")
	u.dispatch(func() {
		if !findLabel("source cannot be inside the local repository") {
			t.Fatal("the editor did not show the folder error")
		}
	})
	pick(projects, "Cancel")
	u.dispatch(func() {
		if canvas.Overlays().Top() != editor || u.busy || findLabel(projects) {
			t.Fatal("cancelling the folder picker changed the plan editor")
		}
	})
	pick(projects, "Open")
	waitForChange(3, 3, "Add folder", "Completed")
	u.dispatch(func() {
		if !findLabel(photos) || !findLabel(projects) {
			t.Fatal("both folders should be visible in the open editor")
		}
		tap("Remove")
		tap("Remove folder")
	})
	waitForChange(4, 2, "Remove folder", "Completed")
	u.dispatch(func() { tap("Done") })
	state, err := app.ReadDesktopPlan(config)
	if err != nil || len(state.Sources) != 2 || state.Sources[0].Path != photos || state.Sources[1].Path != projects {
		t.Fatalf("unexpected persisted folders: %+v (%v)", state.Sources, err)
	}
}

func TestDestinationCheckDiscardsResultAfterEdit(t *testing.T) {
	u := testDesktop(t)
	callbacks := make(chan func(), 1)
	u.dispatch = func(callback func()) { callbacks <- callback }
	form := u.destinationForm(false)
	form.local.SetText(t.TempDir())
	form.test.OnTapped()
	form.local.SetText(filepath.Join(t.TempDir(), "missing"))
	select {
	case finish := <-callbacks:
		finish()
	case <-time.After(5 * time.Second):
		t.Fatal("destination check did not finish")
	}
	if form.test.Disabled() || !strings.Contains(form.checkStatus.Text, "settings changed") {
		t.Fatalf("stale destination test result was shown: %q", form.checkStatus.Text)
	}
}

func TestPlanContextMenuRemovesPlanAndKeepsBackups(t *testing.T) {
	root := t.TempDir()
	config := filepath.Join(root, "config.yaml")
	t.Setenv("SOVREL_CONFIG", config)
	source := filepath.Join(root, "source")
	if err := os.Mkdir(source, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "sample.txt"), []byte("Keep this backup"), 0600); err != nil {
		t.Fatal(err)
	}
	setup := app.DesktopSetup{Host: "test", Source: source, RepositoryType: "local", Encryption: vault.EncryptionOff}
	for _, name := range []string{"default", "photos"} {
		setup.PlanName, setup.LocalPath = name, filepath.Join(root, "repo-"+name)
		if _, err := app.SetupDesktop(t.Context(), setup); err != nil {
			t.Fatal(err)
		}
	}
	if err := app.Run(t.Context(), []string{"--plan", "photos", "backup", "--all"}, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	u := testDesktop(t)
	plans, err := u.service.PlanInfo()
	if err != nil || len(plans) != 2 {
		t.Fatalf("expected two plans: %+v, %v", plans, err)
	}
	u.lastPlans = plans
	u.renderOverview(u.service.Overview())
	choose := func(index int, button string) {
		t.Helper()
		u.dispatch(func() {
			test.TapSecondary(u.planRows.Objects[index].(*planRow))
			menu, ok := u.window.Canvas().Focused().(*widget.PopUpMenu)
			if !ok {
				t.Error("right-click did not open a plan menu")
				return
			}
			menu.TypedKey(&fyne.KeyEvent{Name: fyne.KeyDown})
			menu.TypedKey(&fyne.KeyEvent{Name: fyne.KeyReturn})
			if confirm := journeyDialogButton(u.window.Canvas(), button); confirm != nil {
				test.Tap(confirm)
			} else {
				t.Errorf("missing confirmation button %q", button)
			}
		})
		if t.Failed() {
			t.FailNow()
		}
	}
	choose(0, "Cancel")
	if _, err := os.Stat(config); err != nil {
		t.Fatalf("cancelling removed the default plan: %v", err)
	}
	choose(1, "Remove plan")
	waitDesktop(t, u, func() bool { return !u.busy && len(u.lastPlans) == 1 })
	u.dispatch(func() {
		if u.service.selectedPlan() != "default" || len(u.results) == 0 || u.results[0].PlanID != "photos" {
			t.Error("the removed plan changed the selection or was recorded against a different plan")
		}
	})
	photos, err := app.PlanConfigPath(config, "photos")
	if err != nil || !app.PlanRemoved(photos) {
		t.Fatalf("the named plan was not removed: %v", err)
	}
	restored := filepath.Join(root, "restored")
	if err := app.Run(t.Context(), []string{"--config", photos + ".removed", "restore", "latest", "--to", restored}, io.Discard, io.Discard); err != nil {
		t.Fatalf("restore from removed plan: %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(restored, "source", "sample.txt")); err != nil || string(data) != "Keep this backup" {
		t.Fatalf("restored file differs: %q, %v", data, err)
	}
	choose(0, "Remove plan")
	waitDesktop(t, u, func() bool { return !u.busy && len(u.lastPlans) == 0 })
	u.dispatch(func() {
		test.Tap(u.newPlanButton)
		if u.wizard == nil || u.wizard.replacement || u.wizard.planName != "" {
			t.Error("removing the last plan prevented creating a new one")
		}
	})
	setup.PlanName = availablePlanName("Photos", nil, config)
	if setup.PlanName != "photos-2" {
		t.Fatalf("name of removed plan was reused: %s", setup.PlanName)
	}
	setup.LocalPath = filepath.Join(root, "replacement")
	if _, err := app.SetupDesktop(t.Context(), setup); err != nil {
		t.Fatalf("create a plan after removing the default: %v", err)
	}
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

func TestSetupPhraseValidationAndSchedulePosition(t *testing.T) {
	u := testDesktop(t)
	u.showWizard("", false)
	w := u.wizard
	defer w.dialog.Hide()
	w.render(2)
	y := w.automatic.Position().Y
	if y <= 0 {
		t.Fatal("automatic backup checkbox was not laid out")
	}
	for _, value := range []string{"é", strings.Repeat("界", 23), strings.Repeat("Aé", 20), ""} {
		w.phrase.SetText(value)
		w.confirm.SetText(value)
		if got := w.automatic.Position().Y; got != y {
			t.Fatalf("automatic checkbox moved from %.0f to %.0f", y, got)
		}
	}
	short := strings.Repeat("é", 12)
	w.phrase.SetText(short)
	w.confirm.SetText(short)
	w.submit()
	if w.working || !strings.Contains(w.message.Text, "24 characters") {
		t.Fatal("counted UTF-8 bytes as secret phrase characters")
	}
}

func TestAgentFailureKeepsRecoveryAndFirstBackup(t *testing.T) {
	t.Setenv("SOVREL_CONFIG", filepath.Join(t.TempDir(), "config.yaml"))
	u := testDesktop(t)
	u.showFirstBackup("default", false, desktopSessionError{})
	c := u.window.Canvas()
	for _, button := range []string{"Open recovery kit", "Back up now", "Not now"} {
		if b := journeyDialogButton(c, button); b == nil || b.Disabled() {
			t.Fatalf("missing first backup action %q", button)
		}
	}
	for _, fragment := range []string{"Linux user service", "save a recovery kit"} {
		if journeyDialogObject(c, func(obj fyne.CanvasObject) bool {
			label, ok := obj.(*widget.Label)
			return ok && strings.Contains(label.Text, fragment)
		}) == nil {
			t.Fatalf("setup feedback missing %q", fragment)
		}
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

func TestChooseInterruptedRestoreFolder(t *testing.T) {
	parent := t.TempDir()
	created := time.Now()
	dest := restoreFolderSuggestion(parent, created)
	if err := os.Mkdir(dest, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dest, ".sovrel-restore-v1"), make([]byte, 128), 0600); err != nil {
		t.Fatal(err)
	}
	if confirmEmptyFolder(dest) != nil || restoreFolderSuggestion(dest, created) != dest || restoreFolderSuggestion(parent, created) != dest {
		t.Fatal("interrupted restore was redirected to a new folder")
	}
}
