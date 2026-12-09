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
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/widget"
	sovrelapp "sovrel.local/sovrel/internal/app"
)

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
	a := test.NewApp()
	defer a.Quit()
	window := a.NewWindow("Sovrel")
	u := newDesktopUI(a, window)
	window.SetContent(u.content())
	test.Tap(u.newPlanButton)
	if u.newPlanName.Text != "" || !u.newPlanName.Disabled() {
		t.Fatalf("new installation offered an unavailable named plan: %q", u.newPlanName.Text)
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
	controls := findSetupControls(u.setupAccordion.Items[0].Detail)
	entry := func(label string) *widget.Entry {
		t.Helper()
		field, ok := controls.fields[label].(*widget.Entry)
		if !ok {
			t.Fatalf("setup field %q is missing", label)
		}
		return field
	}
	entry("Computer name").SetText("mac-first-run")
	entry("Source folder").SetText(source)
	entry("Repository directory").SetText(filepath.Join(root, "repository"))
	entry("Secret phrase (24+ characters)").SetText("A long disposable test phrase for the Mac runner")
	entry("Confirm phrase").SetText("A long disposable test phrase for the Mac runner")
	for _, label := range []string{"Back up files", "Check integrity", "Clean old backups"} {
		cadence, ok := controls.fields[label].(*widget.SelectEntry)
		if !ok {
			t.Fatalf("setup cadence %q is missing", label)
		}
		cadence.SetText("off")
	}
	if controls.submit == nil {
		t.Fatal("initialize button is missing")
	}
	test.Tap(controls.submit)
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(u.status.Text, "failed") {
			t.Fatalf("installed desktop setup failed: %s", u.activity.Text)
		}
		if _, err := os.Stat(filepath.Join(filepath.Dir(config), "vault.json")); err == nil &&
			!u.busy && u.tabs.SelectedIndex() == 0 && u.protectionCard.Title == "Ready for the first backup" {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(config), "vault.json")); err != nil {
		t.Fatalf("installed desktop setup did not initialize a vault: %v; %s", err, u.activity.Text)
	}
	if u.busy || u.tabs.SelectedIndex() != 0 || u.protectionCard.Title != "Ready for the first backup" {
		t.Fatalf("installed desktop setup did not finish in Home: busy=%v tab=%d title=%q; %s", u.busy, u.tabs.SelectedIndex(), u.protectionCard.Title, u.activity.Text)
	}
	if _, err := os.Stat(config); err != nil {
		t.Fatalf("setup did not write the default config: %v", err)
	}
	if output, err := exec.Command("/usr/local/bin/sovrel", "--config", config, "status").CombinedOutput(); err != nil {
		t.Fatalf("installed CLI cannot read desktop configuration: %v\n%s", err, output)
	}
	if _, err := u.service.BackupNow(); err != nil {
		t.Fatalf("first backup: %v", err)
	}
	first := firstSnapshotID(t, u.service.Overview().Snapshots)
	if err := os.WriteFile(file, []byte("second version"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := u.service.BackupNow(); err != nil {
		t.Fatalf("second backup: %v", err)
	}
	if _, err := u.service.Verify(true); err != nil {
		t.Fatalf("full verification: %v", err)
	}
	second := firstSnapshotID(t, u.service.Overview().Snapshots)
	if second == first {
		t.Fatal("second backup did not create a new restore point")
	}
	for _, item := range []struct{ snapshot, destination, want string }{
		{first, filepath.Join(root, "restore-first"), "first version"},
		{second, filepath.Join(root, "restore-second"), "second version"},
	} {
		if _, err := u.service.Restore(item.snapshot, "", item.destination); err != nil {
			t.Fatalf("restore %s: %v", item.snapshot, err)
		}
		content, err := os.ReadFile(filepath.Join(item.destination, "source", "sample.txt"))
		if err != nil || string(content) != item.want {
			t.Fatalf("restored %s: %q, %v", item.snapshot, content, err)
		}
	}
	cliRestore := filepath.Join(root, "restore-cli")
	if output, err := exec.Command("/usr/local/bin/sovrel", "--config", config, "restore", second, "--to", cliRestore).CombinedOutput(); err != nil {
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

type setupControls struct {
	fields map[string]fyne.CanvasObject
	submit *widget.Button
}

func findSetupControls(root fyne.CanvasObject) setupControls {
	result := setupControls{fields: make(map[string]fyne.CanvasObject)}
	var visit func(fyne.CanvasObject)
	visit = func(object fyne.CanvasObject) {
		switch item := object.(type) {
		case *fyne.Container:
			for _, child := range item.Objects {
				visit(child)
			}
		case *widget.Card:
			if item.Content != nil {
				visit(item.Content)
			}
		case *widget.Form:
			for _, field := range item.Items {
				result.fields[field.Text] = field.Widget
			}
		case *widget.Accordion:
			for _, child := range item.Items {
				visit(child.Detail)
			}
		case *widget.Button:
			if item.Text == "Initialize repository" {
				result.submit = item
			}
		}
	}
	visit(root)
	return result
}

func firstSnapshotID(t *testing.T, listing string) string {
	t.Helper()
	for _, line := range strings.Split(listing, "\n") {
		fields := strings.Split(line, "\t")
		if len(fields) == 4 && len(fields[0]) == 64 {
			return fields[0]
		}
	}
	t.Fatalf("no snapshot in listing: %q", listing)
	return ""
}
