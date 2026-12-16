package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/widget"
	"sovrel.local/sovrel/internal/app"
)

func TestFileCopyJourney(t *testing.T) {
	u := testDesktop(t)
	fileCopyJourney(t, u, u.dispatch, func(file string) { u.dispatch(func() { u.fileRequest(file) }) }, nil)
}

func fileCopyJourney(t *testing.T, u *desktopUI, onUI func(func()), request func(string), checkFolder func(string)) {
	t.Helper()
	root := t.TempDir()
	// Go creates the numbered test folder with 0777 masked by the process
	// umask. Keep this recovery profile private even in permissive containers.
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(root, "config.yaml")
	t.Setenv("SOVREL_CONFIG", config)
	if app.DefaultConfigPath() != config {
		t.Fatal("requires disposable profile")
	}
	source := filepath.Join(root, "Données #1")
	output := filepath.Join(root, "Recovered #2 été %")
	for _, dir := range []string{source, output} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	_, err := app.SetupDesktop(t.Context(), app.DesktopSetup{
		PlanName: "default", Host: "file-journey", Source: source,
		RepositoryType: "local", LocalPath: filepath.Join(root, "versions"),
		Phrase:         "Disposable phrase for a local file manager test",
		BackupInterval: "off", VerifyInterval: "off", PruneInterval: "off",
	})
	if err != nil {
		t.Fatal(err)
	}
	const name = "Résumé été #1.txt"
	file := filepath.Join(source, name)
	for _, text := range []string{"older", "newest edition"} {
		if err := os.WriteFile(file, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := (&Service{}).BackupNow(); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := (&Service{}).Verify(true); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(output, name), []byte("existing"), 0600); err != nil {
		t.Fatal(err)
	}
	wait := func(step string, ready func() bool) {
		t.Helper()
		until := time.Now().Add(15 * time.Second)
		for time.Now().Before(until) {
			var ok bool
			onUI(func() { ok = ready() })
			if ok {
				return
			}
			time.Sleep(25 * time.Millisecond)
		}
		t.Fatalf("did not reach %s", step)
	}
	canvas := u.window.Canvas()
	for i, button := range []string{"Cancel", "Save"} {
		request(file)
		var list *widget.List
		wait("two versions", func() bool {
			list, _ = journeyDialogObject(canvas, func(o fyne.CanvasObject) bool { _, ok := o.(*widget.List); return ok }).(*widget.List)
			return list != nil && list.Length() == 2
		})
		onUI(func() {
			list.Select(1)
			save := journeyDialogButton(canvas, tr("Save"))
			get := func(empty bool) *widget.Entry {
				obj := journeyDialogObject(canvas, func(o fyne.CanvasObject) bool { e, ok := o.(*widget.Entry); return ok && (e.Text == "") == empty })
				e, _ := obj.(*widget.Entry)
				return e
			}
			folder, filename := get(true), get(false)
			if save == nil || folder == nil || filename == nil || !save.Disabled() {
				t.Error("missing fields or enabled before folder choice")
				return
			}
			folder.SetText(output)
			filename.SetText("../elsewhere")
			if !save.Disabled() {
				t.Error("unsafe output filename accepted")
				return
			}
			filename.SetText(name)
			if save.Disabled() {
				t.Error("valid output filename rejected")
				return
			}
			test.Tap(journeyDialogButton(canvas, tr(button)))
		})
		if t.Failed() {
			t.FailNow()
		}
		if i == 0 {
			if got, err := os.ReadDir(output); err != nil || len(got) != 1 {
				t.Fatal("cancel wrote a file", got, err)
			}
			continue
		}
		wait("single file recovery", func() bool { return !u.busy && len(u.results) > 0 && u.results[0].Operation == "Restore" })
		onUI(func() {
			if u.results[0].Outcome != "Completed" {
				t.Error(u.results[0])
			}
			n := u.fx.notice
			if n.view.Hidden || n.action.Text != tr("Open folder") || n.action.OnTapped == nil {
				t.Error("file restore did not offer to open its folder")
			}
		})
	}
	if !t.Failed() && checkFolder != nil {
		checkFolder(output)
	}
	for file, want := range map[string]string{file: "newest edition", filepath.Join(output, name): "existing", filepath.Join(output, "Résumé été #1 (restored 1).txt"): "older"} {
		if got, err := os.ReadFile(file); err != nil || string(got) != want {
			t.Errorf("%s contents=%q, %v", file, got, err)
		}
	}
}
