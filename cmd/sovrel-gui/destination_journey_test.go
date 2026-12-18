package main

import (
	"bytes"
	"crypto/sha256"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/widget"
	"gopkg.in/yaml.v3"
	"sovrel.local/sovrel/internal/app"
	"sovrel.local/sovrel/internal/store"
)

// Test the desktop controls with the real repository engine. Remote cases
// require a dedicated S3 bucket or SMB share for disposable integration data.
func TestDesktopDestinationJourney(t *testing.T) {
	cases := []struct{ name, destination, cipher string }{
		{"local-aes", localDestination, "AES-256-GCM"},
		{"local-xchacha", localDestination, "XChaCha20-Poly1305"},
		{"local-unencrypted", localDestination, "Off (no file encryption)"},
		{"s3", s3Destination, "XChaCha20-Poly1305"},
		{"s3-unencrypted", s3Destination, "Off (no file encryption)"},
		{"smb", smbDestination, "AES-256-GCM"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.destination == s3Destination && os.Getenv("SOVREL_TEST_GUI_S3_ENDPOINT") == "" {
				t.Skip("requires an isolated HTTPS S3 endpoint")
			}
			if tc.destination == smbDestination && (runtime.GOOS == "linux" || os.Getenv("SOVREL_TEST_SMB_SHARE") == "") {
				t.Skip("requires an isolated SMB share on Windows or macOS")
			}
			testDestinationJourney(t, tc.destination, tc.cipher)
		})
	}
}

func TestDesktopSMBDestinationFeedback(t *testing.T) {
	address := os.Getenv("SOVREL_TEST_SMB_SHARE")
	readOnly := os.Getenv("SOVREL_TEST_SMB_READ_ONLY")
	if address == "" || readOnly == "" || runtime.GOOS == "linux" {
		t.Skip("requires writable and read-only shares on an isolated SMB server")
	}
	share, _, err := store.ParseSMBPath(address)
	if err != nil {
		t.Fatal(err)
	}
	user, pass := os.Getenv("SOVREL_TEST_SMB_USER"), os.Getenv("SOVREL_TEST_SMB_PASSWORD")
	u := testDesktop(t)
	for _, tc := range []struct {
		name, path, password, message string
		recovering                    bool
	}{
		{"wrong password", address, "Deliberately incorrect test password", "The SMB server rejected the sign-in.", false},
		{"unknown share", share + "-missing", pass, "The server could not find this SMB share.", false},
		{"read-only backup destination", readOnly, pass, "This SMB folder did not accept writing and deleting backup data.", false},
		{"read-only recovery", readOnly, pass, "Destination is reachable and readable.", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var form *destinationForm
			u.dispatch(func() {
				form = u.destinationForm(tc.recovering)
				form.kind.SetSelected(smbDestination)
				form.share.SetText(tc.path)
				form.user.SetText(user)
				form.smbPassword.SetText(tc.password)
				test.Tap(form.test)
			})
			waitDesktop(t, u, func() bool { return form.cancelCheck == nil })
			u.dispatch(func() {
				if !strings.HasPrefix(form.checkStatus.Text, tc.message) {
					t.Errorf("unexpected result %q (activity: %s)", form.checkStatus.Text, u.activityLog.Text)
				}
				if strings.Contains(u.activityLog.Text, tc.password) {
					t.Error("destination activity exposed the SMB password")
				}
			})
		})
	}
}

func testDestinationJourney(t *testing.T, destination, cipher string) {
	root := t.TempDir()
	path := func(name string) string { return filepath.Join(root, name) }
	write := func(name, value string) {
		t.Helper()
		if err := os.WriteFile(path(name), []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	read := func(name, want string) {
		t.Helper()
		if got, err := os.ReadFile(path(name)); err != nil || sha256.Sum256(got) != sha256.Sum256([]byte(want)) {
			t.Fatalf("%s: got %q, want %q (%v)", name, got, want, err)
		}
	}
	const folder = "révisions [2026] 📁"
	const file = "note [#] 📝.txt"
	const archivePath = "source/" + folder + "/" + file
	for _, dir := range []string{"source", "source/" + folder, "repository", "occupied", "occupied/source", "occupied/source/" + folder} {
		if err := os.Mkdir(path(dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	write(archivePath, "first version")
	write("source/"+folder+"/été.txt", "same file in both snapshots")
	write("source/removed.txt", "deleted after first snapshot")
	write("source/empty", "")
	write("occupied/"+archivePath, "must survive")
	config := path("config.yaml")
	t.Setenv("SOVREL_CONFIG", config)
	u := testDesktop(t)
	u.service.onProgress = u.onOperationProgress
	u.dispatch(func() {
		test.Tap(u.newPlanButton)
		w := u.wizard
		w.host.SetText("desktop-journey")
		w.addFolder(path("source"))
		test.Tap(w.next)
		form := w.destination
		form.kind.SetSelected(destination)
		switch destination {
		case localDestination:
			form.local.SetText(path("repository"))
		case s3Destination:
			form.bucket.SetText(os.Getenv("SOVREL_TEST_S3_BUCKET"))
			form.region.SetText(os.Getenv("AWS_REGION"))
			form.endpoint.SetText(os.Getenv("SOVREL_TEST_GUI_S3_ENDPOINT"))
			form.access.SetText(os.Getenv("AWS_ACCESS_KEY_ID"))
			form.secret.SetText(os.Getenv("AWS_SECRET_ACCESS_KEY"))
		case smbDestination:
			form.share.SetText(os.Getenv("SOVREL_TEST_SMB_SHARE"))
			form.user.SetText(os.Getenv("SOVREL_TEST_SMB_USER"))
			form.smbPassword.SetText(os.Getenv("SOVREL_TEST_SMB_PASSWORD"))
		}
		test.Tap(form.test)
	})
	waitDesktop(t, u, func() bool { return !u.wizard.working })
	if _, err := os.Stat(config); !os.IsNotExist(err) {
		t.Fatalf("test destination changed the plan configuration: %v", err)
	}
	u.dispatch(func() {
		w := u.wizard
		wantStatus := "Destination is reachable and readable."
		if destination == smbDestination {
			wantStatus = productName + " can read and write to this SMB folder."
		}
		if w.step != 1 || w.destination.checkStatus.Text != wantStatus {
			t.Errorf("unexpected explicit test result: %s", w.destination.checkStatus.Text)
			return
		}
		test.Tap(w.next)
	})
	waitDesktop(t, u, func() bool { return !u.wizard.working })
	u.dispatch(func() {
		w := u.wizard
		if w.step != 2 {
			t.Errorf("destination was rejected: %s", w.destination.checkStatus.Text)
			return
		}
		w.cipher.SetSelected(cipher)
		if encryptionMode(cipher) != "off" {
			w.phrase.SetText("Disposable desktop journey passphrase")
			w.confirm.SetText("Disposable desktop journey passphrase")
		}
		if !w.automatic.Checked {
			t.Error("new plans should schedule backups by default")
		}
		// This journey runs manual backups against a disposable, uninstalled profile.
		w.automatic.SetChecked(false)
		w.verify.SetText("off")
		w.prune.SetText("off")
		test.Tap(w.next)
	})
	if t.Failed() {
		return
	}
	waitDesktop(t, u, func() bool {
		return u.wizard == nil && u.overview.Config == config && !u.backupButton.Disabled() || u.wizard != nil && !u.wizard.working
	})
	u.dispatch(func() {
		if u.wizard != nil {
			t.Errorf("plan setup failed: %s", u.wizard.message.Text)
		}
	})
	if t.Failed() {
		return
	}
	if err := app.TestDesktopPlanDestination(t.Context(), config); err != nil {
		t.Fatalf("test configured destination: %v", err)
	}
	canvas := u.window.Canvas()
	tapDialog := func(label string) {
		if button := journeyDialogButton(canvas, label); button != nil {
			test.Tap(button)
		} else {
			t.Errorf("dialog button %q is missing", label)
		}
	}
	waitAction := func(operation, outcome string) {
		t.Helper()
		waitDesktop(t, u, func() bool { return !u.busy && len(u.results) > 0 && u.results[0].Operation == operation })
		u.dispatch(func() {
			if result := u.results[0]; result.Outcome != outcome {
				t.Errorf("%s ended with %s: %s", operation, result.Outcome, result.Detail)
			}
		})
		if t.Failed() {
			t.FailNow()
		}
	}
	u.dispatch(func() { tapDialog("Back up now") })
	waitAction("Backup", "Completed")
	// The result can arrive before the first plan overview has refreshed.
	waitDesktop(t, u, func() bool { return u.overview.Config == config && !u.quickVerifyButton.Disabled() })
	u.dispatch(func() { test.Tap(u.quickVerifyButton) })
	waitAction(quickVerification, "Completed")
	if destination == localDestination {
		kit, err := app.DesktopRecoveryKit("default")
		if err != nil {
			t.Fatal(err)
		}
		u.dispatch(func() {
			test.Tap(u.drillButton)
			method, ok := journeyDialogObject(canvas, func(o fyne.CanvasObject) bool { _, ok := o.(*widget.Select); return ok }).(*widget.Select)
			if !ok {
				t.Error("missing recovery method")
				return
			}
			switch encryptionMode(cipher) {
			case "off":
				if method.Selected != "Recovery kit" {
					t.Error("a plan without a phrase should start with the kit")
					return
				}
			case "xchacha20-poly1305":
				method.SetSelected("Local vault")
			}
			if method.Selected != "Local vault" {
				entry, ok := journeyDialogObject(canvas, func(o fyne.CanvasObject) bool {
					e, ok := o.(*widget.Entry)
					return ok && e.Password == (method.Selected == "Secret phrase")
				}).(*widget.Entry)
				if !ok {
					t.Error("missing credentials field")
					return
				}
				if entry.Password {
					entry.SetText("Disposable desktop journey passphrase")
				} else {
					entry.SetText(kit)
				}
				defer func() {
					if entry.Text != "" {
						t.Error("credential remained in the closed form")
					}
				}()
			}
			tapDialog("Start test")
			if !u.busy || !u.cancelButton.Visible() {
				t.Error("restore test did not launch with cancellation available")
			}
		})
		if t.Failed() {
			return
		}
		waitAction("Test my restore", "Completed")
	}
	history := app.DesktopHistory{ConfigPath: config}
	points, err := history.Snapshots(t.Context())
	if err != nil || len(points) != 1 {
		t.Fatalf("history after GUI backup: %d points, %v", len(points), err)
	}
	first := points[0].ID
	run := func(args ...string) error {
		return app.Run(t.Context(), append([]string{"--config", config}, args...), io.Discard, io.Discard)
	}
	write(archivePath, "second version")
	if err := os.Remove(path("source/removed.txt")); err != nil {
		t.Fatal(err)
	}
	if err := run("backup", "--all"); err != nil {
		t.Fatal(err)
	}
	if err := run("restore", "latest", "--to", path("occupied")); err == nil {
		t.Fatal("CLI overwrote an existing target file")
	}
	read("occupied/"+archivePath, "must survive")

	u.dispatch(func() { u.tabs.SelectIndex(restoreView) })
	waitDesktop(t, u, func() bool { return u.restore.loaded && len(u.restore.filtered) == 2 })
	u.dispatch(func() {
		if !u.restore.historyIndicator.Hidden || u.restore.historyWait.Running() {
			t.Error("successful lookup left the restore point loading indicator visible")
		}
	})
	u.dispatch(func() { u.restore.dateFilter.SetText(first) })
	waitDesktop(t, u, func() bool { return u.restore.selected.ID == first && u.restore.entriesReady })
	restoreFolder := "old"
	if runtime.GOOS != "windows" {
		restoreFolder += " "
	}
	u.dispatch(func() {
		u.restore.fileFilter.SetText(file)
		u.restore.tree.Select(archivePath)
		u.restore.destination.SetText(path("occupied"))
		test.Tap(u.restore.restore)
		if !strings.Contains(u.restore.message.Text, "already contains files") || u.busy {
			t.Error("GUI accepted an occupied destination")
		}
		u.restore.destination.SetText(path(restoreFolder))
		test.Tap(u.restore.restore)
		tapDialog("Restore")
	})
	waitAction("Restore", "Completed")
	read(restoreFolder+"/"+archivePath, "first version")
	if _, err := os.Stat(path(restoreFolder + "/source/removed.txt")); !os.IsNotExist(err) {
		t.Fatalf("selective restore recovered unselected files: %v", err)
	}
	if err := run("restore", "latest", "--to", path("latest")); err != nil {
		t.Fatal(err)
	}
	read("latest/"+archivePath, "second version")
	read("latest/source/"+folder+"/été.txt", "same file in both snapshots")
	read("latest/source/empty", "")
	if _, err := os.Stat(path("latest/source/removed.txt")); !os.IsNotExist(err) {
		t.Fatalf("latest snapshot restored a deleted file: %v", err)
	}
	if err := run("verify", "--full"); err != nil {
		t.Fatal(err)
	}
	testExistingBackupRecovery(t, u, config, path("recovered"), destination == localDestination && cipher == "AES-256-GCM", first, archivePath)
	checkDesktopCorruption(t, u, config, run)
}

func journeyDialogButton(canvas fyne.Canvas, label string) *widget.Button {
	object := journeyDialogObject(canvas, func(object fyne.CanvasObject) bool {
		button, ok := object.(*widget.Button)
		return ok && button.Text == label
	})
	button, _ := object.(*widget.Button)
	return button
}

func journeyDialogObject(canvas fyne.Canvas, matches func(fyne.CanvasObject) bool) fyne.CanvasObject {
	overlay, ok := canvas.Overlays().Top().(fyne.Widget)
	if !ok {
		return nil
	}
	var find func(fyne.CanvasObject) fyne.CanvasObject
	find = func(item fyne.CanvasObject) fyne.CanvasObject {
		if item == nil {
			return nil
		}
		if matches(item) {
			return item
		}
		switch obj := item.(type) {
		case *widget.PopUp:
			return find(obj.Content)
		case *container.Scroll:
			return find(obj.Content)
		case *container.AppTabs:
			if tab := obj.Selected(); tab != nil {
				return find(tab.Content)
			}
		case *fyne.Container:
			for _, child := range obj.Objects {
				if found := find(child); found != nil {
					return found
				}
			}
		}
		return nil
	}
	for _, item := range test.WidgetRenderer(overlay).Objects() {
		if object := find(item); object != nil {
			return object
		}
	}
	return nil
}

func checkDesktopCorruption(t *testing.T, u *desktopUI, config string, run func(...string) error) {
	t.Helper()
	data, err := os.ReadFile(config)
	if err != nil {
		t.Fatal(err)
	}
	var saved app.Config
	if err := yaml.Unmarshal(data, &saved); err != nil {
		t.Fatal(err)
	}
	repo, err := store.OpenExisting(t.Context(), saved.Repository)
	if err != nil {
		t.Fatal(err)
	}
	if closer, ok := repo.(io.Closer); ok {
		t.Cleanup(func() { _ = closer.Close() })
	}
	packs, err := repo.List(t.Context(), "packs/")
	if err != nil || len(packs) == 0 {
		t.Fatalf("find a test pack: %v", err)
	}
	key := packs[0]
	original, err := repo.Get(t.Context(), key)
	if err != nil || len(original) == 0 {
		t.Fatalf("read test pack: %v", err)
	}
	bad := bytes.Clone(original)
	bad[len(bad)-1] ^= 1
	cas := repo.(store.CASStore)
	if err := cas.Replace(t.Context(), key, original, bad); err != nil {
		t.Fatal(err)
	}
	u.dispatch(func() {
		u.tabs.SelectIndex(plansView)
		test.Tap(u.fullVerifyButton)
	})
	waitDesktop(t, u, func() bool { return !u.busy && u.results[0].Operation == fullVerification })
	u.dispatch(func() {
		if result := u.results[0]; result.Outcome != "Needs attention" {
			t.Errorf("GUI verification accepted a corrupted pack: %+v", result)
		}
	})
	waitDesktop(t, u, func() bool { return u.healthKnown && u.health.Failed && u.quickVerifyButton.Disabled() })
	if err := run("verify", "--full"); err == nil {
		t.Error("CLI verification accepted a corrupted pack")
	}
	if err := run("prune", "--apply"); err == nil {
		t.Error("retention cleanup accepted a corrupted pack")
	}
	if err := cas.Replace(t.Context(), key, bad, original); err != nil {
		t.Fatal(err)
	}
	u.dispatch(func() { test.Tap(u.fullVerifyButton) })
	waitDesktop(t, u, func() bool {
		return !u.busy && u.results[0].Operation == fullVerification && u.results[0].Outcome == "Completed"
	})
	waitDesktop(t, u, func() bool { return u.healthKnown && !u.health.Failed && !u.quickVerifyButton.Disabled() })
}
