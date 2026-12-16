package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	fyneapp "fyne.io/fyne/v2/app"
	"fyne.io/fyne/v2/test"
	sovrelapp "sovrel.local/sovrel/internal/app"
)

var installedDesktop *desktopUI

func TestMain(m *testing.M) {
	if os.Getenv("SOVREL_BUNDLE_CHILD") != "1" && (os.Getenv("SOVREL_INSTALLED_JOURNEY") != "1" || os.Getenv("SOVREL_INSTALLED_NATIVE") != "1") {
		os.Exit(m.Run())
	}
	a := fyneapp.NewWithID("fr.crdf.sovrel.installed-test")
	a.Settings().SetTheme(sovrelTheme{})
	a.Preferences().RemoveValue(activityPreference)
	window := a.NewWindow("Sovrel installation test")
	installedDesktop = newDesktopUI(a, window)
	installedDesktop.service.onLine = installedDesktop.onOperationLine
	installedDesktop.service.onProgress = installedDesktop.onOperationProgress
	window.SetContent(installedDesktop.content())
	window.Resize(fyne.NewSize(1100, 760))
	window.Show()
	result := make(chan int, 1)
	go func() {
		result <- m.Run()
		fyne.Do(a.Quit)
	}()
	a.Run()
	os.Exit(<-result)
}

func waitInstalledDesktop(t *testing.T, onUI func(func()), condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		var ready bool
		onUI(func() { ready = condition() })
		if ready {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatal("installed macOS window did not reach the expected state")
}

// Run only on a disposable macOS runner after installing the real package.
func TestInstalledMacFirstRunJourney(t *testing.T) {
	if os.Getenv("SOVREL_INSTALLED_JOURNEY") != "1" {
		t.Skip("requires an installed package on a disposable macOS runner")
	}
	config := "/Library/Application Support/Sovrel/config.yaml"
	if _, err := os.Stat(config); !os.IsNotExist(err) {
		t.Fatalf("expected an unconfigured installation, config stat: %v", err)
	}
	if _, err := os.Stat(filepath.Join(os.Getenv("HOME"), "Sovrel-Recovery-Kit", "private.json")); err != nil {
		t.Fatalf("installer did not prepare the recovery kit: %v", err)
	}
	runMacFirstRunJourney(t, config, macProtectedCLI)
}

// Drive the real Fyne window in a scratch profile without touching the
// installed profile, launch daemon or recovery identity.
func TestMacBundleFirstRun(t *testing.T) {
	binary := os.Getenv("SOVREL_TEST_BUNDLE_CLI")
	if binary == "" {
		t.Skip("requires a disposable native window and extracted package CLI")
	}
	if !filepath.IsAbs(binary) || os.Getenv("SOVREL_INSTALLED_JOURNEY") == "1" {
		t.Fatal("choose an absolute CLI path and an isolated profile")
	}
	// Fyne watches settings files until process exit. Have the parent
	// own cleanup so those watchers never see a partially removed profile.
	if os.Getenv("SOVREL_BUNDLE_CHILD") != "1" {
		runMacTestChild(t)
		return
	}
	if installedDesktop == nil || os.Getenv("SOVREL_CONFIG") == "" {
		t.Fatal("missing test window or CLI")
	}
	runMacFirstRunJourney(t, os.Getenv("SOVREL_CONFIG"), binary)
}

func runMacFirstRunJourney(t *testing.T, config, binary string) {
	u := installedDesktop
	onUI := fyne.DoAndWait
	if u == nil {
		u = testDesktop(t)
		onUI = u.dispatch
	}
	var w *setupWizard
	onUI(func() {
		test.Tap(u.newPlanButton)
		w = u.wizard
	})
	if w == nil || w.planName != "default" {
		t.Fatal("installed app did not create its first plan by default")
	}
	if _, err := sovrelapp.SetupDesktop(context.Background(), sovrelapp.DesktopSetup{PlanName: "plan-2"}); err == nil || !strings.Contains(err.Error(), "create the first backup plan") || strings.Contains(err.Error(), "config.yaml") {
		t.Fatalf("named plan before first setup returned an unclear error: %v", err)
	}

	root := os.Getenv("SOVREL_INSTALLED_FIXTURE")
	if root == "" {
		root = t.TempDir()
	}
	source := filepath.Join(root, "source")
	if err := os.Mkdir(source, 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(source, "sample.txt")
	if err := os.WriteFile(file, []byte("first version"), 0600); err != nil {
		t.Fatal(err)
	}
	repository := filepath.Join(root, "repository")
	if err := os.Mkdir(repository, 0700); err != nil {
		t.Fatal(err)
	}
	onUI(func() {
		w.host.SetText("mac-first-run")
		w.addFolder(source)
		test.Tap(w.next)
		w.destination.local.SetText(repository)
		test.Tap(w.next)
	})
	waitInstalledDesktop(t, onUI, func() bool { return w.step == 2 })
	onUI(func() {
		w.phrase.SetText("A long disposable test phrase for the Mac runner")
		w.confirm.SetText("A long disposable test phrase for the Mac runner")
		if !w.automatic.Checked {
			t.Error("new installed plans should enable automatic backups by default")
		}
		// The package test exercises launchd separately. This journey keeps
		// the schedule off while testing explicit GUI backups and restores.
		w.automatic.SetChecked(false)
		w.verify.SetText("off")
		w.prune.SetText("off")
		test.Tap(w.next)
	})
	waitInstalledDesktop(t, onUI, func() bool { return u.wizard == nil && !u.planSummary.Hidden && !u.backupButton.Disabled() })
	vault, _, _ := sovrelapp.DesktopSetupFiles(config)
	if _, err := os.Stat(vault); err != nil {
		t.Fatalf("desktop did not initialize a vault: %v", err)
	}
	if _, err := os.Stat(config); err != nil {
		t.Fatalf("setup did not write the default config: %v", err)
	}
	if output, err := exec.Command(binary, "--config", config, "status").CombinedOutput(); err != nil {
		t.Fatalf("installed CLI cannot read desktop configuration: %v\n%s", err, output)
	}
	canvas := u.window.Canvas()
	onUI(func() {
		if popup := canvas.Overlays().Top(); popup != nil {
			canvas.Overlays().Remove(popup)
		}
	})
	backup := func(count int) {
		t.Helper()
		onUI(func() { test.Tap(u.backupButton) })
		waitInstalledDesktop(t, onUI, func() bool {
			return !u.busy && len(u.results) == count && u.results[0].Operation == "Backup" && u.results[0].Outcome == "Completed"
		})
	}
	backup(1)
	first := firstSnapshotID(t, config)
	if err := os.WriteFile(file, []byte("second version"), 0600); err != nil {
		t.Fatal(err)
	}
	backup(2)
	if _, err := u.service.Verify(true); err != nil {
		t.Fatalf("full verification: %v", err)
	}
	second := firstSnapshotID(t, config)
	if second == first {
		t.Fatal("second backup did not create a new restore point")
	}
	onUI(func() { u.tabs.SelectIndex(restoreView) })
	waitInstalledDesktop(t, onUI, func() bool { return u.restore.loaded && len(u.restore.filtered) == 2 })
	for index, item := range []struct{ snapshot, destination, want string }{
		{first, filepath.Join(root, "restore-first"), "first version"},
		{second, filepath.Join(root, "restore-second"), "second version"},
	} {
		onUI(func() {
			for i, point := range u.restore.filtered {
				if point.ID == item.snapshot {
					u.restore.timeline.Select(i)
					break
				}
			}
		})
		waitInstalledDesktop(t, onUI, func() bool { return u.restore.selected.ID == item.snapshot && u.restore.entriesReady })
		onUI(func() {
			u.restore.destination.SetText(item.destination)
			test.Tap(u.restore.restore)
			confirm := journeyDialogButton(canvas, "Restore")
			if confirm == nil {
				t.Error("restore confirmation is missing")
				return
			}
			test.Tap(confirm)
		})
		if t.Failed() {
			t.FailNow()
		}
		waitInstalledDesktop(t, onUI, func() bool {
			return !u.busy && len(u.results) == index+3 && u.results[0].Operation == "Restore" && u.results[0].Outcome == "Completed"
		})
		content, err := os.ReadFile(filepath.Join(item.destination, "source", "sample.txt"))
		if err != nil || string(content) != item.want {
			t.Fatalf("restored %s: %q, %v", item.snapshot, content, err)
		}
	}
	cliRestore := filepath.Join(root, "restore-cli")
	if output, err := exec.Command(binary, "--config", config, "restore", second, "--to", cliRestore).CombinedOutput(); err != nil {
		t.Fatalf("installed CLI restore: %v\n%s", err, output)
	}
	if content, err := os.ReadFile(filepath.Join(cliRestore, "source", "sample.txt")); err != nil || string(content) != "second version" {
		t.Fatalf("installed CLI restored %q: %v", content, err)
	}
	if _, err := sovrelapp.SetupDesktop(t.Context(), sovrelapp.DesktopSetup{
		PlanName: "secondary", Host: "mac-first-run", Source: source,
		RepositoryType: "local", LocalPath: filepath.Join(root, "secondary-repository"),
		Phrase:         "A distinct disposable phrase for the secondary plan",
		BackupInterval: "off", VerifyInterval: "7d", PruneInterval: "off",
	}); err != nil {
		t.Fatalf("create a second installed plan: %v", err)
	}
}

func firstSnapshotID(t *testing.T, config string) string {
	t.Helper()
	points, err := (sovrelapp.DesktopHistory{ConfigPath: config}).Snapshots(t.Context())
	if err != nil || len(points) == 0 {
		t.Fatalf("no snapshot: %v", err)
	}
	return points[0].ID
}

func runMacTestChild(t *testing.T) {
	t.Helper()
	home := t.TempDir()
	for _, name := range []string{"Caches", "Preferences", "Application Support"} {
		if err := os.MkdirAll(filepath.Join(home, "Library", name), 0700); err != nil {
			t.Fatal(err)
		}
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), self, "-test.run=^"+t.Name()+"$", "-test.v", "-test.timeout=90s")
	cmd.Env = append(os.Environ(), "HOME="+home, "SOVREL_BUNDLE_CHILD=1", "SOVREL_CONFIG="+filepath.Join(home, "config.yaml"), "SOVREL_INSTALLED_FIXTURE=")
	output, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(output), "--- PASS: "+t.Name()) {
		t.Fatalf("native journey failed: %v\n%s", err, output)
	}
	t.Log(string(output))
}
